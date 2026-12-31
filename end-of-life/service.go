package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/permissions"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/software"
)

// One component, instance or resource, for a person who may read it: its
// card, and all the software in its images.

// name is the software with the release people know it by.
func (l *line) name() string { return strings.TrimSpace(l.Title + " " + cmp.Or(l.Release, l.Version)) }

// left says how long it is supported, without a date.
func (l *line) left() string {
	days := func(n int) string {
		if n == 1 {
			return "1 day"
		}
		return strconv.Itoa(n) + " days"
	}
	switch d := l.Days; {
	case l.State == stateEnded && d == nil:
		return "Support has ended"
	case l.State == stateEnded:
		return "Support ended " + days(-*d) + " ago"
	case d == nil:
		return "No end of support announced"
	case *d == 0:
		return "Support ends today"
	default:
		return "Support ends in " + days(*d)
	}
}

// urgency orders lines: what ended first, then what ends next.
func urgency(a, b *line) int {
	days := func(l *line) int {
		if l.Days == nil {
			return 1 << 30
		}
		return *l.Days
	}
	return cmp.Or(slices.Index(worse, b.State)-slices.Index(worse, a.State), cmp.Compare(days(a), days(b)),
		strings.Compare(a.Title, b.Title), strings.Compare(a.Version, b.Version))
}

// worst is the line that counts and is the most urgent, nil without one.
func (st *standing) worst() *line {
	var out *line
	for i := range st.images {
		for j := range st.images[i].lines {
			if l := &st.images[i].lines[j]; l.counts() && (out == nil || urgency(l, out) < 0) {
				out = l
			}
		}
	}
	return out
}

type companyJSON struct {
	Reason string `json:"reason"`
	Link   string `json:"link,omitempty"`
}

type lineJSON struct {
	Software    string       `json:"software"`
	Title       string       `json:"title"`
	Category    string       `json:"category"`
	Version     string       `json:"version,omitempty"`
	Release     string       `json:"release,omitempty"`
	State       string       `json:"state"`
	Until       string       `json:"until,omitempty"`
	Days        *int         `json:"days,omitempty"`
	VendorUntil string       `json:"vendorUntil,omitempty"`
	VendorEnded bool         `json:"vendorEnded,omitempty"`
	Extended    string       `json:"extendedUntil,omitempty"`
	Company     *companyJSON `json:"company,omitempty"`
	MoveTo      string       `json:"moveTo,omitempty"`
	LeftOut     string       `json:"leftOut,omitempty"`
}

func (l *line) json() lineJSON {
	out := lineJSON{Software: l.Software, Title: l.Title, Category: l.Category, Version: l.Version, Release: l.Release, State: l.State, Until: l.Until, Days: l.Days,
		VendorUntil: l.Vendor, VendorEnded: l.VendorEnded, Extended: l.Extended, MoveTo: l.MoveTo, LeftOut: l.LeftOut}
	if c := l.Company; c != nil {
		out.Company = &companyJSON{c.Reason, webURL(c.Link)}
	}
	return out
}

// whyUnknown is why the software of i isn't known, "" when it is.
func (i *standingImage) whyUnknown() string {
	switch {
	case i.known:
		return ""
	case i.reported != nil:
		return cmp.Or(i.reported.Message, software.Reasons[software.NoSoftware])
	case i.Digest == "":
		return "No registry that kigumi reads has " + i.Image + "."
	case i.kept == nil:
		return "What it contains is still being looked up."
	}
	return cmp.Or(i.kept.message, software.Reasons[software.NoSoftware])
}

// why is why not all of st's software is known, "" when it is.
func (st *standing) why() string {
	if st.known {
		return ""
	}
	if st.waiting {
		return "It hasn't been looked at yet."
	}
	for i := range st.images {
		if m := st.images[i].whyUnknown(); m != "" {
			return m
		}
	}
	return cmp.Or(st.message, "What one of its instances runs isn't known.")
}

// standingFor reads the entity that the parameter names as the person asks
// for it, or writes why it can't. st is nil for one that isn't looked at.
func (s *server) standingFor(w http.ResponseWriter, r *http.Request, param string) (st *standing, v *view, ref string, ok bool) {
	identity := r.Header.Get("X-Kigumi-Identity")
	if identity == "" {
		writeError(w, http.StatusUnauthorized, "unauthorized", "sign in to see how long software is supported")
		return nil, nil, "", false
	}
	ref = r.URL.Query().Get(param)
	kind, rest, ok1 := strings.Cut(ref, ":")
	ns, name, ok2 := strings.Cut(rest, "/")
	if !ok1 || !ok2 || kind == "" || ns == "" || name == "" || strings.Contains(name, "/") {
		writeError(w, http.StatusBadRequest, "bad_request", param+" is required: an entity's full ref, such as component:default/payments")
		return nil, nil, "", false
	}
	b, err := s.catalog.ReadAs(r.Context(), ref, identity)
	var e *entity
	if err == nil {
		e, err = readEntity(b)
	}
	if errors.Is(err, catalog.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "no entity "+ref)
		return nil, nil, "", false
	}
	if err != nil {
		s.catalogError(w, r, err)
		return nil, nil, "", false
	}
	if v, ok = s.viewFor(w, r); !ok {
		return nil, nil, "", false
	}
	ref = e.ref()
	return v.entities[ref], v, ref, true
}

func (s *server) catalogError(w http.ResponseWriter, r *http.Request, err error) {
	slog.WarnContext(r.Context(), "cannot tell what the person can read", "err", err)
	writeError(w, http.StatusServiceUnavailable, "unavailable", "the catalog can't be read right now")
}

// viewFor is how everything stands, or writes why that can't be told.
func (s *server) viewFor(w http.ResponseWriter, r *http.Request) (*view, bool) {
	v, err := s.current(r.Context())
	if err != nil {
		slog.WarnContext(r.Context(), "cannot tell how long software is supported", "err", err)
		msg := "The results can't be read right now."
		if errors.Is(err, errNotReady) {
			msg = "The support dates haven't been read yet."
		}
		writeError(w, http.StatusServiceUnavailable, "unavailable", msg)
	}
	return v, err == nil
}

// readableInside are the instances of ref the person can read.
func (s *server) readableInside(ctx context.Context, identity, ref string) (map[string]bool, error) {
	out, cursor := map[string]bool{ref: true}, ""
	for {
		page, err := s.catalog.QueryEntities(ctx, identity, catalog.Select{Selector: entitymatch.Match{Kinds: []string{"instance"}, Within: []string{ref}}, Limit: 100, Cursor: cursor})
		if err != nil {
			return nil, err
		}
		for _, b := range page.Items {
			if e, err := readEntity(b); err == nil {
				out[e.ref()] = true
			}
		}
		if cursor = page.NextCursor; cursor == "" {
			return out, nil
		}
	}
}

// environmentName is the name of an environment's ref.
func environmentName(ref string) string { return ref[strings.LastIndexByte(ref, '/')+1:] }

// handleEntity answers the card.
func (s *server) handleEntity(w http.ResponseWriter, r *http.Request) {
	st, v, ref, ok := s.standingFor(w, r, "ref")
	if !ok {
		return
	}
	if st == nil {
		writeError(w, http.StatusNotFound, "not_found", "how long its software is supported isn't followed")
		return
	}
	identity := r.Header.Get("X-Kigumi-Identity")
	// Where something runs is told of the instances the person can read.
	seen := map[string]bool{ref: true}
	if slices.ContainsFunc(st.images, func(i standingImage) bool { return i.entity != ref }) {
		var err error
		if seen, err = s.readableInside(r.Context(), identity, ref); err != nil {
			s.catalogError(w, r, err)
			return
		}
	}
	where := func(i *standingImage) string {
		if in := v.entities[i.entity]; seen[i.entity] && in != nil && in.environment != "" {
			return environmentName(in.environment)
		}
		return ""
	}
	type item struct {
		lineJSON
		Environments []string `json:"environments"`
	}
	type imageJSON struct {
		Image        string     `json:"image"`
		Digest       string     `json:"digest,omitempty"`
		Environments []string   `json:"environments"`
		Known        bool       `json:"known"`
		Message      string     `json:"message,omitempty"`
		Parts        int        `json:"parts,omitempty"`
		Dated        int        `json:"dated,omitempty"`
		Method       string     `json:"method,omitempty"`
		Tool         string     `json:"tool,omitempty"`
		SentBy       string     `json:"sentBy,omitempty"`
		ObservedAt   *time.Time `json:"observedAt,omitempty"`
	}
	type reportedJSON struct {
		Environments []string   `json:"environments"`
		Known        bool       `json:"known"`
		Message      string     `json:"message,omitempty"`
		Parts        int        `json:"parts,omitempty"`
		Dated        int        `json:"dated,omitempty"`
		Method       string     `json:"method,omitempty"`
		Tool         string     `json:"tool,omitempty"`
		SentBy       string     `json:"sentBy,omitempty"`
		ObservedAt   *time.Time `json:"observedAt,omitempty"`
	}
	noted := func(in []string, name string) []string {
		if name == "" || slices.Contains(in, name) {
			return in
		}
		in = append(in, name)
		slices.Sort(in)
		return in
	}
	type entry struct {
		l  *line
		in []string
	}
	var lines []*entry
	images, reports := []*imageJSON{}, []*reportedJSON{}
	for n := range st.images {
		i := &st.images[n]
		env := where(i)
		at := slices.IndexFunc(images, func(o *imageJSON) bool { return o.Image == i.Image && o.Digest == i.Digest })
		if r := i.reported; r != nil {
			j := &reportedJSON{Environments: noted([]string{}, env), Known: i.known, Message: i.whyUnknown()}
			if i.known {
				seen := r.Observed.UTC()
				j.Parts, j.Dated, j.Method, j.Tool, j.SentBy, j.ObservedAt = r.Parts, len(i.lines), r.Method, r.Tool, r.SentBy, &seen
			}
			reports = append(reports, j)
		} else if at < 0 {
			at = len(images)
			j := &imageJSON{Image: i.Image, Digest: i.Digest, Environments: []string{}, Known: i.known, Message: i.whyUnknown()}
			if i.known {
				seen := i.kept.observed.UTC()
				j.Parts, j.Dated, j.Method, j.Tool, j.SentBy, j.ObservedAt = i.kept.parts, len(i.lines), i.kept.method, i.kept.tool, i.kept.sentBy, &seen
			}
			images = append(images, j)
		}
		if i.reported == nil {
			images[at].Environments = noted(images[at].Environments, env)
		}
		for k := range i.lines {
			l := &i.lines[k]
			at := slices.IndexFunc(lines, func(o *entry) bool {
				return o.l.Software == l.Software && o.l.Version == l.Version && o.l.LeftOut == l.LeftOut
			})
			if at < 0 {
				at = len(lines)
				lines = append(lines, &entry{l, []string{}})
			}
			lines[at].in = noted(lines[at].in, env)
		}
	}
	slices.SortFunc(lines, func(a, b *entry) int {
		return cmp.Or(cmp.Compare(bit(!a.l.counts()), bit(!b.l.counts())), urgency(a.l, b.l))
	})
	items := []item{}
	for _, e := range lines {
		items = append(items, item{e.l.json(), e.in})
	}
	can := false
	if len(images) > 0 {
		var err error
		if can, err = s.mayList(r.Context(), identity, ref); err != nil { // the card is still one without its button
			slog.WarnContext(r.Context(), "can't check a permission", "permission", permissions.SoftwareSourceSoftwareRead, "err", err)
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"entity": ref, "state": st.state, "known": st.known, "message": st.why(), "running": st.how == howDeployed,
		"items": items, "images": images, "reported": reports, "canListSoftware": can})
}

// mayList says whether the person can see all the software in ref.
func (s *server) mayList(ctx context.Context, identity, ref string) (bool, error) {
	return s.authz.Allowed(ctx, identity, authz.Check{Permission: permissions.SoftwareSourceSoftwareRead, Resource: &authz.Resource{Type: "catalog-entity", Ref: ref}})
}

type partJSON struct {
	Name      string   `json:"name"`
	Version   string   `json:"version,omitempty"`
	Type      string   `json:"type,omitempty"`
	Locations []string `json:"locations,omitempty"`
}

// purlType is the kind of package a purl is of, such as npm.
func purlType(purl string) string {
	rest, ok := strings.CutPrefix(purl, "pkg:")
	if !ok {
		return ""
	}
	t, _, _ := strings.Cut(strings.TrimLeft(rest, "/"), "/")
	return strings.ToLower(t)
}

// handleSoftware answers all the software in one of an entity's images. It
// asks for it again, since only what has a date is kept.
func (s *server) handleSoftware(w http.ResponseWriter, r *http.Request) {
	st, _, ref, ok := s.standingFor(w, r, "ref")
	if !ok {
		return
	}
	switch can, err := s.mayList(r.Context(), r.Header.Get("X-Kigumi-Identity"), ref); {
	case err != nil:
		slog.WarnContext(r.Context(), "can't check a permission", "permission", permissions.SoftwareSourceSoftwareRead, "err", err)
		writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "Your permissions can't be checked right now. Try again.")
		return
	case !can:
		writeError(w, http.StatusForbidden, "forbidden", "You don't have permission to see all the software in this. Ask an administrator.")
		return
	}
	q := r.URL.Query()
	page, limit, problem := paging(q)
	text := strings.ToLower(strings.TrimSpace(q.Get("q")))
	if problem == "" && len(text) > maxSearch {
		problem = fmt.Sprintf("q is at most %d characters", maxSearch)
	}
	if problem != "" {
		writeError(w, http.StatusBadRequest, "bad_request", problem)
		return
	}
	at := -1
	if st != nil {
		at = slices.IndexFunc(st.images, func(i standingImage) bool { return i.Digest != "" && i.Digest == q.Get("digest") })
	}
	if at < 0 {
		writeError(w, http.StatusNotFound, "not_found", "it runs no image with this digest")
		return
	}
	image := st.images[at].Pinned()
	sources, err := s.finder().Providers(r.Context(), software.Capability)
	if err != nil {
		slog.WarnContext(r.Context(), "can't tell which plugins know software", "err", err)
		writeError(w, http.StatusServiceUnavailable, "unavailable", "What the image contains can't be read right now. Try again.")
		return
	}
	got, failed := s.contentsOf(r.Context(), sources, aboutImages, []string{image})
	c := got[image]
	if c == nil {
		writeError(w, http.StatusServiceUnavailable, "unavailable", failed[image].Message)
		return
	}
	parts := []partJSON{}
	for _, p := range c.Software {
		j := partJSON{p.Name, p.Version, purlType(p.Purl), p.Locations}
		if text == "" || strings.Contains(strings.ToLower(j.Name+" "+j.Version+" "+j.Type), text) {
			parts = append(parts, j)
		}
	}
	slices.SortStableFunc(parts, func(a, b partJSON) int {
		return cmp.Or(strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)), strings.Compare(a.Version, b.Version))
	})
	from := min((page-1)*limit, len(parts))
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"items": parts[from:min(from+limit, len(parts))], "total": len(parts), "all": len(c.Software), "truncated": c.Truncated,
		"tool": c.Tool, "observedAt": c.ObservedAt.UTC()})
}

// paging reads page and limit.
func paging(q url.Values) (page, limit int, problem string) {
	page, limit = 1, defRows
	for _, n := range []struct {
		name string
		to   *int
		most int
	}{{"page", &page, 1 << 20}, {"limit", &limit, maxRows}} {
		if v := q.Get(n.name); v != "" {
			x, err := strconv.Atoi(v)
			if err != nil || x < 1 || x > n.most {
				return 0, 0, n.name + " is 1 to " + strconv.Itoa(n.most)
			}
			*n.to = x
		}
	}
	return page, limit, ""
}
