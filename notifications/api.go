package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/identity"
)

// viewer is who calls the plugin's API, with what they may do beyond
// their own.
type viewer struct {
	identity.Identity
	raw    string
	groups bool // may silence for their groups and see what went to them (without a permission plugin, yes)
	all    access
}

// access is what one may do with everyone's, by area.
type access struct {
	Deliveries grant `json:"deliveries"`
	Silences   grant `json:"silences"`
}

type grant struct {
	Read   bool `json:"read"`
	Manage bool `json:"manage"`
}

// viewer answers the person calling, or writes why there is none. Guests
// and service accounts have no notifications to choose about.
func (s *server) viewer(w http.ResponseWriter, r *http.Request) (viewer, bool) {
	raw := r.Header.Get(identity.Header)
	if raw == "" {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "sign in to change your notifications")
		return viewer{}, false
	}
	id, err := s.verifier.Verify(r.Context(), raw)
	switch {
	case errors.Is(err, identity.ErrUnavailable):
		writeError(w, http.StatusServiceUnavailable, "unavailable", "cannot check who you are now; try again shortly")
		return viewer{}, false
	case err != nil:
		writeError(w, http.StatusUnauthorized, "unauthenticated", "invalid identity")
		return viewer{}, false
	case id.Guest || !strings.HasPrefix(id.Sub, "user:"):
		writeError(w, http.StatusForbidden, "forbidden", "only signed-in people have notification settings")
		return viewer{}, false
	}
	checks := []authz.Check{{Permission: s.myGroupsPermission()}}
	for _, a := range areas {
		checks = append(checks, authz.Check{Permission: s.adminPermission(a.id, "read")}, authz.Check{Permission: s.adminPermission(a.id, "manage")})
	}
	allow, enforced, err := s.authz.Authorize(r.Context(), raw, checks)
	if err != nil {
		slog.WarnContext(r.Context(), "permission check failed", "err", err)
		writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "cannot check your permissions now; try again shortly")
		return viewer{}, false
	}
	if !enforced {
		// Without a permission plugin members change their groups, and
		// nobody has everyone's.
		return viewer{Identity: id, raw: raw, groups: true}, true
	}
	g := func(i int) grant { return grant{Read: allow[1+2*i] || allow[2+2*i], Manage: allow[2+2*i]} }
	// In the order of areas, as TestAreas checks.
	return viewer{Identity: id, raw: raw, groups: allow[0], all: access{g(0), g(1)}}, true
}

// canSilenceGroup reports whether v can make and end group's silences:
// their own groups', or any with admin.silences.manage.
func (v viewer) canSilenceGroup(group string) bool {
	return v.all.Silences.Manage || v.groups && slices.Contains(v.Groups, group)
}

// serveSettings answers /api<mount>/<what>[/...] for preferences,
// groups, silences, deliveries and channels.
func (s *server) serveSettings(w http.ResponseWriter, r *http.Request, what, rest string) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead && !sameOrigin(r) {
		writeError(w, http.StatusForbidden, "cross_origin", "requests from other sites are refused")
		return
	}
	v, ok := s.viewer(w, r)
	if !ok {
		return
	}
	get := r.Method == http.MethodGet || r.Method == http.MethodHead
	switch {
	case what == "preferences" && rest == "" && get:
		s.getPrefs(w, r, v)
	case what == "preferences" && rest == "" && r.Method == http.MethodPut:
		s.putPrefs(w, r, v)
	case what == "groups" && rest == "" && get:
		s.listGroups(w, r, v)
	case what == "silences" && rest == "" && get:
		s.listSilences(w, r, v)
	case what == "silences" && rest == "" && r.Method == http.MethodPost:
		s.createSilence(w, r, v)
	case what == "silences" && strings.Count(rest, "/") == 1 && r.Method == http.MethodPut:
		s.changeSilence(w, r, v, rest[1:])
	case what == "silences" && strings.Count(rest, "/") == 1 && r.Method == http.MethodDelete:
		s.endSilence(w, r, v, rest[1:])
	case what == "deliveries" && rest == "" && get:
		s.listDeliveries(w, r, v)
	case what == "deliveries" && strings.HasSuffix(rest, "/preview") && strings.Count(rest, "/") == 2 && get:
		s.previewDelivery(w, r, v, strings.TrimSuffix(rest[1:], "/preview"))
	case what == "deliveries" && strings.HasSuffix(rest, "/retry") && strings.Count(rest, "/") == 2 && r.Method == http.MethodPost:
		s.retryDelivery(w, r, v, strings.TrimSuffix(rest[1:], "/retry"))
	case what == "channels" && rest == "" && get:
		writeJSON(w, http.StatusOK, map[string]any{"items": orEmpty(s.channels.all(r.Context()))})
	default:
		writeError(w, http.StatusNotFound, "not_found", "not found")
	}
}

func orEmpty[T any](l []T) []T {
	if l == nil {
		return []T{}
	}
	return l
}

func readBody(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(io.LimitReader(r.Body, maxBodyBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "malformed body: "+err.Error())
		return false
	}
	return true
}

// ---- preferences ----

type topicChoice struct {
	topic
	Key   string `json:"key"`
	Inbox bool   `json:"inbox"`
	Email bool   `json:"email"`
}

func (s *server) getPrefs(w http.ResponseWriter, r *http.Request, v viewer) {
	p, err := s.prefs.get(r.Context(), v.Sub)
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	cfg := s.config()
	all, err := s.topics.all(r.Context())
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "unavailable", "cannot list the topics now; try again shortly")
		return
	}
	topics := []topicChoice{}
	for k, t := range all {
		topics = append(topics, topicChoice{t, k, t.Required || p.inbox(k), t.Required || p.email(k, cfg.PersonalEmail)})
	}
	slices.SortFunc(topics, func(a, b topicChoice) int { return strings.Compare(a.Key, b.Key) })
	groups := map[string]groupPref{}
	for _, g := range v.Groups {
		if isGroupRef(g) {
			groups[g] = p.Groups[g]
		}
	}
	_, email := byAddress(s.channels.all(r.Context()), "email")
	writeJSON(w, http.StatusOK, map[string]any{"topics": topics, "groups": groups, "email": email, "emailDefault": cfg.PersonalEmail, "saved": p,
		"access": v.all})
}

func (s *server) putPrefs(w http.ResponseWriter, r *http.Request, v viewer) {
	var p prefs
	if !readBody(w, r, &p) {
		return
	}
	if err := p.check(); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if err := s.prefs.set(r.Context(), v.Sub, p); err != nil {
		writeStoreError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

// ---- groups ----

// groupItem is a group's routing, as the preferences page shows it.
type groupItem struct {
	Ref    string  `json:"ref"`
	Policy *policy `json:"policy"`
	// Email is the group's own address, for a policy with an email
	// route, when the viewer may read the group in the catalog.
	Email string `json:"email,omitempty"`
	// CanSilence is whether the viewer may make silences for the group.
	CanSilence bool `json:"canSilence"`
}

// scope reads ?scope=: false for "mine" (the default), true for "all",
// which only those may ask for who may; or writes why not.
func scope(w http.ResponseWriter, r *http.Request, may bool) (all, ok bool) {
	switch r.URL.Query().Get("scope") {
	case "", "mine":
		return false, true
	case "all":
		if !may {
			writeError(w, http.StatusForbidden, "forbidden", "only administrators see everyone's")
			return false, false
		}
		return true, true
	}
	writeError(w, http.StatusBadRequest, "bad_request", "scope is mine or all")
	return false, false
}

// listGroups answers the routing of the viewer's groups or, with
// scope=all for administrators, every group with a policy. Policies are
// read as the viewer, so they see only those the catalog lets them, and
// fresh, with what is wrong with them as the channels are now.
func (s *server) listGroups(w http.ResponseWriter, r *http.Request, v viewer) {
	all, ok := scope(w, r, v.all.Deliveries.Read || v.all.Silences.Read)
	if !ok {
		return
	}
	ps, complete, err := s.fetchPolicies(r.Context(), v.raw)
	if err != nil {
		slog.WarnContext(r.Context(), "cannot read notification policies", "err", err)
		writeError(w, http.StatusServiceUnavailable, "unavailable", "the catalog is unavailable right now, so notification policies can't be read")
		return
	}
	cfg := s.config()
	chs := s.channels.all(r.Context())
	_, email := byAddress(chs, "email")
	have := byGroup(ps)
	items := []groupItem{}
	sched := s.schedules.lookup(r.Context())
	_, schedComplete := s.schedules.Load(r.Context())
	now := s.now()
	add := func(ref string, p *policy) {
		cp := p.withNow(now, sched)
		cp.problems(chs, email, sched)
		item := groupItem{Ref: ref, Policy: cp, CanSilence: v.canSilenceGroup(ref)}
		if slices.ContainsFunc(cp.Routes, func(rt route) bool { return rt.To == routeEmail }) {
			item.Email = s.groupEmail(r.Context(), ref, v.raw)
		}
		items = append(items, item)
	}
	if all {
		for ref, p := range have {
			add(ref, p)
		}
	} else {
		for _, g := range v.Groups {
			if !isGroupRef(g) {
				continue
			}
			if p := have[g]; p != nil {
				add(g, p)
			} else {
				add(g, defaultPolicy(g, cfg.GroupDefaults))
			}
		}
	}
	slices.SortFunc(items, func(a, b groupItem) int { return strings.Compare(a.Ref, b.Ref) })
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "defaults": cfg.GroupDefaults, "complete": complete && schedComplete})
}

// groupEmail answers group's profile.email as the person whose identity
// raw is sees it in the catalog: "" when they may not read the group, or
// it has none.
func (s *server) groupEmail(ctx context.Context, group, raw string) string {
	var e struct {
		Spec struct {
			Profile struct {
				Email string `json:"email"`
			} `json:"profile"`
		} `json:"spec"`
	}
	ns, name, _ := strings.Cut(strings.TrimPrefix(group, "group:"), "/")
	if err := s.coreGetAs(ctx, "/_kigumi/cap/catalog.v1/entities/group/"+ns+"/"+name, raw, &e); err != nil {
		return ""
	}
	return e.Spec.Profile.Email
}

// ---- silences ----

type silenceItem struct {
	silence
	State  string `json:"state"`
	CanEnd bool   `json:"canEnd"`
}

// canEnd reports whether v can change and end (or, owning it, see) silence x: their
// own, their groups' when they may change them, any with admin.silences.manage.
func (v viewer) canEnd(x *silence) bool {
	switch {
	case v.all.Silences.Manage:
		return true
	case x.Scope == scopeUser:
		return x.Owner == v.Sub
	case x.Scope == scopeGroup:
		return v.canSilenceGroup(x.Owner)
	}
	return false
}

// sees reports whether silence x is v's: their own, their groups' and
// every global one, so all know what is held back.
func (v viewer) sees(x *silence) bool {
	switch x.Scope {
	case scopeUser:
		return x.Owner == v.Sub
	case scopeGroup:
		return slices.Contains(v.Groups, x.Owner)
	}
	return true
}

// listSilences answers the viewer's silences, or with scope=all for those
// who may see them, everyone's.
func (s *server) listSilences(w http.ResponseWriter, r *http.Request, v viewer) {
	all, ok := scope(w, r, v.all.Silences.Read)
	if !ok {
		return
	}
	q := r.URL.Query()
	state := q.Get("state")
	if state != "" && state != "current" && state != "expired" {
		writeError(w, http.StatusBadRequest, "bad_request", "state is current or expired")
		return
	}
	limit, skip, ok := page(w, q, 0)
	if !ok {
		return
	}
	now := s.now()
	items := []silenceItem{}
	visible, err := s.silences.visible(r.Context(), state, now, func(x *silence) bool { return all || v.sees(x) })
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	total := len(visible)
	visible = visible[min(skip, total):]
	if limit > 0 {
		visible = visible[:min(limit, len(visible))]
	}
	for _, x := range visible {
		items = append(items, silenceItem{x, x.state(now), v.canEnd(&x) && x.state(now) != "expired"})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "total": total})
}

// page reads limit, def when it is left out, and offset; or writes what is
// wrong with them.
func page(w http.ResponseWriter, q url.Values, def int) (limit, skip int, ok bool) {
	limit = def
	if l := q.Get("limit"); l != "" {
		n, err := strconv.Atoi(l)
		if err != nil || n < 1 || n > maxPage {
			writeError(w, http.StatusBadRequest, "bad_request", "limit is 1 to "+strconv.Itoa(maxPage))
			return 0, 0, false
		}
		limit = n
	}
	if o := q.Get("offset"); o != "" {
		n, err := strconv.Atoi(o)
		if err != nil || n < 0 {
			writeError(w, http.StatusBadRequest, "bad_request", "offset is a number from 0")
			return 0, 0, false
		}
		skip = n
	}
	return limit, skip, true
}

func (s *server) createSilence(w http.ResponseWriter, r *http.Request, v viewer) {
	var in struct {
		Scope    string    `json:"scope"`
		Owner    string    `json:"owner"`
		Matchers []matcher `json:"matchers"`
		Starts   time.Time `json:"startsAt"`
		Ends     time.Time `json:"endsAt"`
		Comment  string    `json:"comment"`
	}
	if !readBody(w, r, &in) {
		return
	}
	now := s.now().UTC().Truncate(time.Second)
	if in.Starts.IsZero() || in.Starts.Before(now) {
		in.Starts = now
	}
	x := &silence{ID: newID(), Scope: in.Scope, Owner: in.Owner, Matchers: in.Matchers, Starts: in.Starts.UTC(), Ends: in.Ends.UTC(),
		Comment: strings.TrimSpace(in.Comment), By: v.Sub, Created: now}
	switch in.Scope {
	case scopeUser:
		// Someone else's, made by an administrator, is theirs to see and
		// end too.
		switch {
		case x.Owner == "" || x.Owner == v.Sub:
			x.Owner = v.Sub
		case !v.all.Silences.Manage:
			writeError(w, http.StatusForbidden, "forbidden", "only administrators silence for someone else")
			return
		case !strings.HasPrefix(x.Owner, "user:"):
			writeError(w, http.StatusBadRequest, "bad_request", "owner is a user, such as user:default/alice")
			return
		}
	case scopeGroup:
		if !isGroupRef(x.Owner) || !v.canSilenceGroup(x.Owner) {
			writeError(w, http.StatusForbidden, "forbidden", "you may silence only for groups you are in and may change")
			return
		}
	case scopeGlobal:
		if !v.all.Silences.Manage {
			writeError(w, http.StatusForbidden, "forbidden", "only administrators silence for everyone")
			return
		}
		x.Owner = ""
	default:
		writeError(w, http.StatusBadRequest, "bad_request", "scope is user, group or global")
		return
	}
	if err := x.check(now); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if err := s.silences.add(r.Context(), x); err != nil {
		writeStoreError(w, r, err)
		return
	}
	slog.InfoContext(r.Context(), "silence created", "audit", true, "silence", x.ID, "scope", x.Scope, "owner", x.Owner, "by", v.Sub,
		"startsAt", x.Starts, "endsAt", x.Ends, "matchers", x.Matchers, "comment", x.Comment)
	s.tellSilenced(r.Context(), mountPrefix(r), x, nil, v.Sub)
	writeJSON(w, http.StatusCreated, silenceItem{*x, x.state(now), true})
}

// changeSilence changes a silence in force or to come. Whose it is stays:
// for someone else, one makes a new silence.
func (s *server) changeSilence(w http.ResponseWriter, r *http.Request, v viewer, id string) {
	var in struct {
		Matchers []matcher `json:"matchers"`
		Starts   time.Time `json:"startsAt"`
		Ends     time.Time `json:"endsAt"`
		Comment  string    `json:"comment"`
		Revision *int      `json:"revision"`
	}
	if !readBody(w, r, &in) {
		return
	}
	if in.Revision == nil {
		writeError(w, http.StatusBadRequest, "bad_request", "revision is that of the silence you changed")
		return
	}
	now := s.now().UTC().Truncate(time.Second)
	was, x, err := s.silences.change(r.Context(), id, newID(), v.Sub, silenceChange{Matchers: in.Matchers, Starts: in.Starts.UTC(), Ends: in.Ends.UTC(),
		Comment: strings.TrimSpace(in.Comment), Revision: *in.Revision}, now, v.canEnd)
	var invalid invalidSilence
	switch {
	case errors.As(err, &invalid):
		writeError(w, http.StatusBadRequest, "bad_request", invalid.Error())
		return
	case errors.Is(err, errNotFound):
		writeError(w, http.StatusNotFound, "not_found", "no such silence")
		return
	case errors.Is(err, errEnded):
		writeError(w, http.StatusConflict, "ended", "This silence has ended. Make a new one.")
		return
	case errors.Is(err, errChanged):
		writeError(w, http.StatusConflict, "changed", "This silence was changed. Reload to see it.")
		return
	case err != nil:
		writeStoreError(w, r, err)
		return
	}
	slog.InfoContext(r.Context(), "silence changed", "audit", true, "silence", id, "scope", x.Scope, "owner", x.Owner, "by", v.Sub,
		"startsAt", x.Starts, "endsAt", x.Ends, "matchers", x.Matchers, "comment", x.Comment,
		"oldStartsAt", was.Starts, "oldEndsAt", was.Ends, "oldMatchers", was.Matchers, "oldComment", was.Comment, "newSilence", newOf(x.ID, id))
	s.tellSilenced(r.Context(), mountPrefix(r), &x, &was, v.Sub)
	writeJSON(w, http.StatusOK, silenceItem{x, x.state(now), true})
}

// newOf is the silence that took over from id, "" when it is still id.
func newOf(now, id string) string {
	if now == id {
		return ""
	}
	return now
}

func (s *server) endSilence(w http.ResponseWriter, r *http.Request, v viewer, id string) {
	now := s.now().UTC().Truncate(time.Second)
	x, err := s.silences.end(r.Context(), id, v.Sub, now, v.canEnd)
	switch {
	case errors.Is(err, errNotFound):
		writeError(w, http.StatusNotFound, "not_found", "no such silence")
		return
	case errors.Is(err, errEnded):
		writeError(w, http.StatusConflict, "ended", "the silence has ended already")
		return
	case err != nil:
		writeStoreError(w, r, err)
		return
	}
	slog.InfoContext(r.Context(), "silence ended", "audit", true, "silence", id, "by", v.Sub)
	writeJSON(w, http.StatusOK, silenceItem{x, x.state(now), false})
}

// ---- the delivery record ----

// maxPage is the most a page of deliveries or silences holds.
const maxPage = 200

// Whose a delivery is, to the viewer.
const (
	relationSelf  = "self"  // to them: their own email, or their inbox copy
	relationGroup = "group" // to a group they are in, at the group's own address
)

// relation answers whose d is to v: theirs, their group's, or "" for
// someone else's.
func (v viewer) relation(d *delivery) string {
	switch {
	case d.To.Ref == v.Sub:
		return relationSelf
	case isGroupRef(d.To.Ref) && slices.Contains(v.Groups, d.To.Ref):
		return relationGroup
	}
	return ""
}

// own reports whether d is v's to see and try again without the record:
// theirs, or their group's when they may change its settings.
func (v viewer) own(d *delivery) bool {
	switch v.relation(d) {
	case relationSelf:
		return true
	case relationGroup:
		return v.groups
	}
	return false
}

// ownRecipients are those whose deliveries own says are v's.
func (v viewer) ownRecipients() []string {
	out := []string{v.Sub}
	if v.groups {
		for _, g := range v.Groups {
			if isGroupRef(g) {
				out = append(out, g)
			}
		}
	}
	return out
}

func (v viewer) seesDelivery(d *delivery) bool { return v.all.Deliveries.Read || v.own(d) }

func (v viewer) mayRetry(d *delivery) bool { return v.all.Deliveries.Manage || v.own(d) }

// deliveryItem is a delivery as the viewer gets it.
type deliveryItem struct {
	delivery
	Relation string `json:"relation,omitempty"`
	CanRetry bool   `json:"canRetry"`
}

func (v viewer) item(d delivery) deliveryItem {
	return deliveryItem{d, v.relation(&d), d.Status == statusFailed && d.Provider != "" && v.mayRetry(&d)}
}

// listDeliveries answers the viewer's own deliveries and their groups',
// or with scope=all and the record permission every delivery.
func (s *server) listDeliveries(w http.ResponseWriter, r *http.Request, v viewer) {
	all, ok := scope(w, r, v.all.Deliveries.Read)
	if !ok {
		return
	}
	q := r.URL.Query()
	limit, skip, ok := page(w, q, 50)
	if !ok {
		return
	}
	if q.Get("offset") != "" && q.Get("after") != "" {
		writeError(w, http.StatusBadRequest, "bad_request", "give after or offset, not both")
		return
	}
	f := deliveryFilter{Status: q.Get("status"), Channel: q.Get("channel"), To: q.Get("to"), Notification: q.Get("notification")}
	if !all {
		f.Recipients = v.ownRecipients()
	}
	items, next, total, err := s.deliveries.page(r.Context(), f, q.Get("after"), skip, limit)
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	out := make([]deliveryItem, len(items))
	for i, d := range items {
		out[i] = v.item(d)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out, "next": next, "total": total})
}

// previewDelivery answers the message a delivery's channel sends for it.
func (s *server) previewDelivery(w http.ResponseWriter, r *http.Request, v viewer, id string) {
	d, ok, err := s.deliveries.get(r.Context(), id)
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	if !ok || !v.seesDelivery(&d) {
		writeError(w, http.StatusNotFound, "not_found", "no such delivery")
		return
	}
	if d.Provider == "" {
		writeError(w, http.StatusNotFound, "no_preview", "it went to no channel plugin")
		return
	}
	m, err := s.preview(r.Context(), d)
	switch {
	case err != nil:
		slog.WarnContext(r.Context(), "cannot preview a delivery", "delivery", id, "err", err)
		writeError(w, http.StatusServiceUnavailable, "unavailable", "the channel cannot show it now")
	case m == nil:
		writeError(w, http.StatusNotFound, "no_preview", "the channel does not show its messages")
	default:
		w.Header().Set("Content-Type", "application/json")
		w.Write(m)
	}
}

var (
	errRefused   = errors.New("refused")
	errNotFailed = errors.New("it did not fail")
)

func (s *server) retryDelivery(w http.ResponseWriter, r *http.Request, v viewer, id string) {
	now := s.now()
	d, err := s.deliveries.update(r.Context(), id, func(d *delivery) error {
		switch {
		case !v.seesDelivery(d):
			return errNotFound
		case !v.mayRetry(d):
			return errRefused
		case d.Status != statusFailed || d.Provider == "":
			return errNotFailed
		}
		d.Status, d.Attempts, d.Next, d.Updated = statusPending, 0, now, now
		return nil
	})
	switch {
	case errors.Is(err, errNotFound):
		writeError(w, http.StatusNotFound, "not_found", "no such delivery")
	case errors.Is(err, errRefused):
		writeError(w, http.StatusForbidden, "forbidden", "only administrators retry other people's deliveries")
	case errors.Is(err, errNotFailed):
		writeError(w, http.StatusConflict, "not_failed", "only a failed delivery to a channel can be tried again")
	case err != nil:
		writeStoreError(w, r, err)
	default:
		slog.InfoContext(r.Context(), "delivery retried", "audit", true, "delivery", id, "by", v.Sub)
		writeJSON(w, http.StatusOK, v.item(d))
	}
}
