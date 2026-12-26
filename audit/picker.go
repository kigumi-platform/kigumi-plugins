package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/identity"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/picker"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/timezone"
)

// The pickers of the Audit page's filters (picker.v1): what the store holds,
// of the events the user may read, so one picks from what is there rather
// than typing an id. Only the events of pickWindow are offered, newest
// first; anything older can still be typed.
const pickWindow = 30 * 24 * time.Hour

// pickTraces is how many events the traces offered come from.
const pickTraces = 10000

// pickColumns are the pickers, by id: the column each offers and its label.
var pickColumns = map[string]struct {
	column, label, description string
}{
	"type":     {"type", "Audit event type", "The types of the events in the audit trail"},
	"actor":    {"actor", "Audit actor", "Who did what the audit trail holds: users, service accounts, plugins, core"},
	"resource": {"resource", "Audit resource", "What the audit trail holds events about"},
	"trace":    {"trace_id", "Audit trace", "The traces of the requests the audit trail holds, newest first"},
}

var pickOrder = []string{"type", "actor", "resource", "trace"}

func (s *server) handlePickers(w http.ResponseWriter, r *http.Request) {
	var items []picker.Picker
	for _, id := range pickOrder {
		c := pickColumns[id]
		items = append(items, picker.Picker{ID: id, Label: c.label, Description: c.description})
	}
	writeJSON(w, http.StatusOK, picker.Listing{Items: items})
}

// pickCaller is the user a picker call is for (self), and whose events
// alone it may offer: "" for every event. A guest has none to offer
// (none), which picker.v1 answers as an empty list. On failure it has
// answered.
func (s *server) pickCaller(w http.ResponseWriter, r *http.Request) (self, onlyActor string, none, ok bool) {
	tok, ok := picker.RequireIdentity(w, r)
	if !ok {
		return "", "", false, false
	}
	if s.verifier == nil {
		picker.WriteError(w, http.StatusServiceUnavailable, "unavailable", "who you are can't be checked right now")
		return "", "", false, false
	}
	id, err := s.verifier.Verify(r.Context(), tok)
	switch {
	case errors.Is(err, identity.ErrUnavailable):
		picker.WriteError(w, http.StatusServiceUnavailable, "unavailable", "who you are can't be checked right now")
		return "", "", false, false
	case err != nil:
		picker.WriteError(w, http.StatusUnauthorized, "unauthenticated", "sign in first")
		return "", "", false, false
	case id.Guest:
		return "", "", true, true
	}
	allow, err := s.authz.AllowedBatch(r.Context(), tok, []authz.Check{{Permission: s.permRead()}})
	if err != nil {
		picker.WriteError(w, http.StatusServiceUnavailable, "unavailable", "permissions can't be checked right now")
		return "", "", false, false
	}
	if allow[0] {
		return id.Sub, "", false, true
	}
	return id.Sub, id.Sub, false, true
}

func (s *server) handleSuggest(w http.ResponseWriter, r *http.Request) {
	col, ok := pickColumns[r.PathValue("id")]
	if !ok {
		picker.WriteError(w, http.StatusNotFound, "picker_not_found", "no such picker")
		return
	}
	req, err := picker.ParseSuggest(r)
	if err != nil {
		picker.Reject(w, err)
		return
	}
	for name := range req.Params {
		picker.WriteError(w, http.StatusBadRequest, "bad_param", "the picker takes no parameter "+name)
		return
	}
	self, only, none, ok := s.pickCaller(w, r)
	if !ok {
		return
	}
	if none {
		writeJSON(w, http.StatusOK, picker.SuggestPage{})
		return
	}
	vals, err := s.store.distinct(r.Context(), col.column, req.Q, nil, self, only, s.now().Add(-pickWindow), req.Limit)
	if err != nil {
		picker.WriteError(w, http.StatusServiceUnavailable, "store_unavailable", "the audit store can't be read right now")
		return
	}
	page := picker.SuggestPage{}
	for _, v := range vals {
		page.Items = append(page.Items, s.suggestion(r.PathValue("id"), v))
	}
	writeJSON(w, http.StatusOK, page)
}

func (s *server) handleLookup(w http.ResponseWriter, r *http.Request) {
	col, ok := pickColumns[r.PathValue("id")]
	if !ok {
		picker.WriteError(w, http.StatusNotFound, "picker_not_found", "no such picker")
		return
	}
	req, err := picker.ParseLookup(r)
	if err != nil {
		picker.Reject(w, err)
		return
	}
	self, only, none, ok := s.pickCaller(w, r)
	if !ok {
		return
	}
	if none {
		page := picker.LookupPage{}
		for _, v := range req.Values {
			page.Items = append(page.Items, picker.Missing(v))
		}
		writeJSON(w, http.StatusOK, page)
		return
	}
	// Any time kept: a value set by a shared link may be older than the
	// window suggestions come from.
	vals, err := s.store.distinct(r.Context(), col.column, "", req.Values, self, only, time.Time{}, len(req.Values))
	if err != nil {
		picker.WriteError(w, http.StatusServiceUnavailable, "store_unavailable", "the audit store can't be read right now")
		return
	}
	found := map[string]distinctValue{}
	for _, v := range vals {
		found[v.value] = v
	}
	page := picker.LookupPage{}
	for _, v := range req.Values {
		if d, ok := found[v]; ok {
			page.Items = append(page.Items, picker.Found(s.suggestion(r.PathValue("id"), d)))
		} else {
			page.Items = append(page.Items, picker.Missing(v))
		}
	}
	writeJSON(w, http.StatusOK, page)
}

// suggestion is a value as the picker shows it: grouped by what kind of
// thing it is, with how many events and the latest.
func (s *server) suggestion(id string, v distinctValue) picker.Suggestion {
	sg := picker.Suggestion{Value: v.value, Label: v.value,
		Description: fmt.Sprintf("%d %s · %s", v.count, plural(v.count, "event"), timezone.Format(v.latest, timezone.Org()))}
	switch id {
	case "type":
		sg.Group, _, _ = strings.Cut(v.value, ".")
	case "actor", "resource":
		if kind, rest, ok := strings.Cut(v.value, ":"); ok && refRE.MatchString(v.value) {
			sg.Group = kind
			if kind != "plugin" {
				sg.Href = "/catalog/" + kind + "/" + rest
			}
		}
	case "trace":
		sg.Description = v.sample + " · " + sg.Description
	}
	return sg
}

func plural(n int64, word string) string {
	if n == 1 {
		return word
	}
	return word + "s"
}

// distinctValue is a value of a column the store holds, with how many
// events have it and when the latest was.
type distinctValue struct {
	value  string
	count  int64
	latest time.Time
	sample string // the type of the latest event with it
}

// distinct lists the values of column in events since from (any time when
// zero), of onlyActor's events when set, containing q or, with values, only
// those; newest first. A person restricted from self is not offered from
// the events their restriction hides.
func (st *store) distinct(ctx context.Context, column, q string, values []string, self, onlyActor string, from time.Time, limit int) ([]distinctValue, error) {
	switch column {
	case "type", "actor", "resource", "trace_id":
	default:
		return nil, fmt.Errorf("no column %q", column)
	}
	conds := []string{column + " <> ''"}
	var args []any
	if column == "actor" || column == "resource" {
		conds = append(conds, "NOT "+hiddenSQL(column))
		args = append(args, self)
	}
	if !from.IsZero() {
		conds = append(conds, "time >= ?")
		args = append(args, from.UnixNano())
	}
	if onlyActor != "" {
		conds = append(conds, "actor = ?")
		args = append(args, onlyActor)
	}
	if q != "" {
		conds = append(conds, `LOWER(`+column+`) LIKE ? ESCAPE '\'`)
		args = append(args, "%"+escapeLike(strings.ToLower(q))+"%")
	}
	if len(values) > 0 {
		conds = append(conds, column+" IN ("+strings.TrimSuffix(strings.Repeat("?,", len(values)), ",")+")")
		for _, v := range values {
			args = append(args, v)
		}
	}
	source := `events WHERE ` + strings.Join(conds, " AND ")
	if column == "trace_id" {
		// Nearly each event has a trace of its own: the newest are enough.
		source = `(SELECT trace_id, time FROM ` + source + ` ORDER BY time DESC LIMIT ` + strconv.Itoa(pickTraces) + `) t`
	}
	var out []distinctValue
	err := st.db.Each(ctx, `SELECT v, c, latest, COALESCE((SELECT e.type FROM events e WHERE e.`+column+` = v AND e.`+column+` <> '' ORDER BY e.time DESC LIMIT 1), '')
		FROM (SELECT `+column+` AS v, COUNT(*) AS c, MAX(time) AS latest FROM `+source+` GROUP BY `+column+` ORDER BY latest DESC, v LIMIT ?) found
		ORDER BY latest DESC, v`, append(args, limit), func(scan func(...any) error) error {
		var d distinctValue
		var t int64
		err := scan(&d.value, &d.count, &t, &d.sample)
		d.latest = time.Unix(0, t)
		out = append(out, d)
		return err
	})
	return out, err
}
