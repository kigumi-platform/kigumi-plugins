package main

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
)

// viewer is who calls the plugin's API, with what they may do beyond
// their own.
type viewer struct {
	identity
	raw    string
	groups bool // may change their groups' settings (without a permission plugin, yes)
	all    access
}

// access is what one may do with everyone's, by area.
type access struct {
	Deliveries grant `json:"deliveries"`
	Groups     grant `json:"groups"`
	Silences   grant `json:"silences"`
}

type grant struct {
	Read   bool `json:"read"`
	Manage bool `json:"manage"`
}

// viewer answers the person calling, or writes why there is none. Guests
// and service accounts have no notifications to choose about.
func (s *server) viewer(w http.ResponseWriter, r *http.Request) (viewer, bool) {
	raw := r.Header.Get(identityHeader)
	if raw == "" {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "sign in to change your notifications")
		return viewer{}, false
	}
	id, err := s.verifier.Verify(r.Context(), raw)
	switch {
	case errors.Is(err, errKeysUnavailable):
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
		return viewer{identity: id, raw: raw, groups: true}, true
	}
	g := func(i int) grant { return grant{Read: allow[1+2*i] || allow[2+2*i], Manage: allow[2+2*i]} }
	// In the order of areas, as TestAreas checks.
	return viewer{identity: id, raw: raw, groups: allow[0], all: access{g(0), g(1), g(2)}}, true
}

// mayGroup reports whether v may change group's settings.
func (v viewer) mayGroup(group string) bool {
	return v.all.Groups.Manage || v.groups && slices.Contains(v.Groups, group)
}

// maySilenceGroup reports whether v may make and end group's silences:
// their own groups', or any with admin.silences.manage.
func (v viewer) maySilenceGroup(group string) bool {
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
	case what == "groups" && strings.Count(rest, "/") == 2 && r.Method == http.MethodPut:
		s.putGroup(w, r, v, "group:"+rest[1:])
	case what == "silences" && rest == "" && get:
		s.listSilences(w, r, v)
	case what == "silences" && rest == "" && r.Method == http.MethodPost:
		s.createSilence(w, r, v)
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
	p, _ := s.prefs.get(v.Sub)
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
	if err := s.prefs.set(v.Sub, p, len(p.Topics) == 0 && len(p.Groups) == 0); err != nil {
		slog.ErrorContext(r.Context(), "cannot save preferences", "err", err)
		writeError(w, http.StatusServiceUnavailable, "unavailable", "cannot save your choices now")
		return
	}
	writeJSON(w, http.StatusOK, p)
}

// ---- groups ----

type groupItem struct {
	Ref      string        `json:"ref"`
	Settings groupSettings `json:"settings"`
	MayEdit  bool          `json:"mayEdit"`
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

// listGroups answers the settings of the viewer's groups or, with
// scope=all for those who may see them, of every group with settings, with the
// settings of those without.
func (s *server) listGroups(w http.ResponseWriter, r *http.Request, v viewer) {
	all, ok := scope(w, r, v.all.Groups.Read)
	if !ok {
		return
	}
	refs := map[string]bool{}
	if !all {
		for _, g := range v.Groups {
			if isGroupRef(g) {
				refs[g] = true
			}
		}
	} else {
		s.groups.mu.RLock()
		for g := range s.groups.m {
			refs[g] = true
		}
		s.groups.mu.RUnlock()
	}
	items := []groupItem{}
	for g := range refs {
		gs, ok := s.groups.get(g)
		if !ok {
			gs = s.config().GroupDefaults
		}
		items = append(items, groupItem{g, gs, v.mayGroup(g)})
	}
	slices.SortFunc(items, func(a, b groupItem) int { return strings.Compare(a.Ref, b.Ref) })
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "defaults": s.config().GroupDefaults})
}

func (s *server) putGroup(w http.ResponseWriter, r *http.Request, v viewer, ref string) {
	if !isGroupRef(ref) {
		writeError(w, http.StatusNotFound, "not_found", "not a group")
		return
	}
	if !v.mayGroup(ref) {
		writeError(w, http.StatusForbidden, "forbidden", "you may change only your own groups' notifications")
		return
	}
	var gs groupSettings
	if !readBody(w, r, &gs) {
		return
	}
	if err := gs.check(); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	gs.UpdatedBy, gs.Updated = v.Sub, s.now().UTC().Truncate(time.Second)
	if err := s.groups.set(ref, gs, false); err != nil {
		slog.ErrorContext(r.Context(), "cannot save group settings", "err", err)
		writeError(w, http.StatusServiceUnavailable, "unavailable", "cannot save the group's choices now")
		return
	}
	slog.InfoContext(r.Context(), "group notification settings changed", "audit", true, "group", ref, "by", v.Sub,
		"inbox", gs.Inbox, "minSeverity", gs.MinSeverity, "topics", gs.Topics, "email", gs.Email, "destinations", gs.Destinations)
	writeJSON(w, http.StatusOK, groupItem{ref, gs, true})
}

// ---- silences ----

type silenceItem struct {
	silence
	State  string `json:"state"`
	MayEnd bool   `json:"mayEnd"`
}

// mayEnd reports whether v may end (or, owning it, see) silence x: their
// own, their groups' when they may change them, any with admin.silences.manage.
func (v viewer) mayEnd(x *silence) bool {
	switch {
	case v.all.Silences.Manage:
		return true
	case x.Scope == scopeUser:
		return x.Owner == v.Sub
	case x.Scope == scopeGroup:
		return v.maySilenceGroup(x.Owner)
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
	now := s.now()
	items := []silenceItem{}
	for _, x := range s.silences.visible(func(x *silence) bool { return all || v.sees(x) }) {
		items = append(items, silenceItem{x, x.state(now), v.mayEnd(&x) && x.state(now) != "expired"})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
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
		if !isGroupRef(x.Owner) || !v.maySilenceGroup(x.Owner) {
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
	if err := s.silences.add(x); err != nil {
		slog.ErrorContext(r.Context(), "cannot save silences", "err", err)
		writeError(w, http.StatusServiceUnavailable, "unavailable", "cannot save the silence now")
		return
	}
	slog.InfoContext(r.Context(), "silence created", "audit", true, "silence", x.ID, "scope", x.Scope, "owner", x.Owner, "by", v.Sub,
		"startsAt", x.Starts, "endsAt", x.Ends, "matchers", x.Matchers, "comment", x.Comment)
	s.tellSilenced(r.Context(), mountPrefix(r), x)
	writeJSON(w, http.StatusCreated, silenceItem{*x, x.state(now), true})
}

func (s *server) endSilence(w http.ResponseWriter, r *http.Request, v viewer, id string) {
	now := s.now().UTC().Truncate(time.Second)
	x, err := s.silences.end(id, v.Sub, now, v.mayEnd)
	switch {
	case errors.Is(err, errNotFound):
		writeError(w, http.StatusNotFound, "not_found", "no such silence")
		return
	case errors.Is(err, errEnded):
		writeError(w, http.StatusConflict, "ended", "the silence has ended already")
		return
	case err != nil:
		slog.ErrorContext(r.Context(), "cannot save silences", "err", err)
		writeError(w, http.StatusServiceUnavailable, "unavailable", "cannot end the silence now")
		return
	}
	slog.InfoContext(r.Context(), "silence ended", "audit", true, "silence", id, "by", v.Sub)
	writeJSON(w, http.StatusOK, silenceItem{x, x.state(now), false})
}

// ---- the delivery record ----

const maxDeliveryPage = 200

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
	limit := 50
	if l := q.Get("limit"); l != "" {
		n, err := strconv.Atoi(l)
		if err != nil || n < 1 || n > maxDeliveryPage {
			writeError(w, http.StatusBadRequest, "bad_request", "limit is 1 to "+strconv.Itoa(maxDeliveryPage))
			return
		}
		limit = n
	}
	status, ch, to, note := q.Get("status"), q.Get("channel"), q.Get("to"), q.Get("notification")
	items, next := s.deliveries.page(func(d *delivery) bool {
		return (all || v.own(d)) && (status == "" || d.Status == status) && (ch == "" || d.Channel == ch) && (to == "" || d.To.Ref == to) && (note == "" || d.Payload.ID == note)
	}, q.Get("after"), limit)
	out := make([]deliveryItem, len(items))
	for i, d := range items {
		out[i] = v.item(d)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out, "next": next})
}

// previewDelivery answers the message a delivery's channel sends for it.
func (s *server) previewDelivery(w http.ResponseWriter, r *http.Request, v viewer, id string) {
	d, ok := s.deliveries.get(id)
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

func (s *server) retryDelivery(w http.ResponseWriter, r *http.Request, v viewer, id string) {
	now := s.now()
	var wrong, hidden, refused bool
	d, err := s.deliveries.update(id, func(d *delivery) {
		switch {
		case !v.seesDelivery(d):
			hidden = true
			return
		case !v.mayRetry(d):
			refused = true
			return
		}
		if d.Status != statusFailed || d.Provider == "" {
			wrong = true
			return
		}
		d.Status, d.Attempts, d.Next, d.Updated = statusPending, 0, now, now
	})
	switch {
	case errors.Is(err, errNotFound), hidden:
		writeError(w, http.StatusNotFound, "not_found", "no such delivery")
	case err != nil:
		writeError(w, http.StatusServiceUnavailable, "unavailable", "cannot save the delivery record now")
	case refused:
		writeError(w, http.StatusForbidden, "forbidden", "only administrators retry other people's deliveries")
	case wrong:
		writeError(w, http.StatusConflict, "not_failed", "only a failed delivery to a channel can be tried again")
	default:
		slog.InfoContext(r.Context(), "delivery retried", "audit", true, "delivery", id, "by", v.Sub)
		writeJSON(w, http.StatusOK, v.item(d))
	}
}
