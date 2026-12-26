package main

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/audit"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/identity"
	specaudit "kigumi.sadman.xyz/kigumi/spec/audit"
)

// The API, under /api<mount>, which the Audit page, the Audit tab and
// kigumi audit call as the signed-in user. Readers (audit.event.read) see
// every event; everyone else signed in sees what they did themselves, and
// the Audit tab of the entities they may (audit.entity.read). Reading
// others' events and exporting are recorded in the trail.

const (
	defaultLimit = 100
	maxLimit     = 500
	// readEvery is how often the same reader's same query is recorded:
	// once, not at every refresh of a live page.
	readEvery = 10 * time.Minute
	// maxBundle is the longest time range a bundle covers.
	maxBundle = 366 * 24 * time.Hour
)

var (
	refRE      = regexp.MustCompile(`^[a-z][a-z0-9-]*:[A-Za-z0-9][A-Za-z0-9._-]{0,127}/[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	instanceRE = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
	outcomes   = []string{"success", "failure", "denied", "unknown"}
	severities = []string{"info", "low", "medium", "high", "critical"}
	activities = specaudit.Activities
)

// caller is the signed-in person asking, and what they may read.
type caller struct {
	identity string
	sub      string
	all      bool // audit.event.read
	export   bool // audit.export.create
	restrict bool // audit.restriction.manage
}

// caller checks who asks, with GET. On failure it has answered.
func (s *server) caller(w http.ResponseWriter, r *http.Request) (*caller, bool) {
	return s.callerFor(w, r, http.MethodGet)
}

// callerFor checks who asks, with one of methods (GET takes HEAD too). On
// failure it has answered.
func (s *server) callerFor(w http.ResponseWriter, r *http.Request, methods ...string) (*caller, bool) {
	m := r.Method
	if m == http.MethodHead {
		m = http.MethodGet
	}
	if !slices.Contains(methods, m) {
		w.Header().Set("Allow", strings.Join(methods, ", "))
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use "+strings.Join(methods, " or "))
		return nil, false
	}
	tok := r.Header.Get(identity.Header)
	if tok == "" || s.verifier == nil {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "sign in first")
		return nil, false
	}
	id, err := s.verifier.Verify(r.Context(), tok)
	switch {
	case errors.Is(err, identity.ErrUnavailable):
		writeError(w, http.StatusServiceUnavailable, "identity_unavailable", "who you are can't be checked right now; try again")
		return nil, false
	case err != nil:
		writeError(w, http.StatusUnauthorized, "unauthenticated", "sign in first")
		return nil, false
	case id.Guest:
		writeError(w, http.StatusForbidden, "forbidden", "guests have no audit trail to read; sign in")
		return nil, false
	}
	allow, err := s.authz.AllowedBatch(r.Context(), tok, []authz.Check{{Permission: s.permRead()}, {Permission: s.permExport()}, {Permission: s.permRestrict()}})
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "permissions can't be checked right now; try again")
		return nil, false
	}
	return &caller{identity: tok, sub: id.Sub, all: allow[0], export: allow[1], restrict: allow[2]}, true
}

// mayReadEntity says whether the user may read the Audit tab of ref.
func (s *server) mayReadEntity(ctx context.Context, tok, ref string) (bool, error) {
	allow, err := s.authz.AllowedBatch(ctx, tok, []authz.Check{
		{Permission: s.permRead()},
		{Permission: s.permEntityRead(), Resource: &authz.Resource{Type: "catalog-entity", Ref: ref}},
	})
	if err != nil {
		return false, err
	}
	return allow[0] || allow[1], nil
}

// parseFilter reads the filters of a query string.
func parseFilter(q url.Values, now time.Time) (filter, error) {
	f := filter{Limit: defaultLimit}
	for k, vs := range q {
		for _, v := range vs {
			if len(v) > 512 {
				return f, fmt.Errorf("%s is longer than 512 characters", k)
			}
		}
	}
	for _, t := range q["type"] {
		for _, one := range strings.Split(t, ",") {
			if one = strings.TrimSpace(one); one != "" {
				f.Types = append(f.Types, one)
			}
		}
	}
	if len(f.Types) > 20 {
		return f, errors.New("at most 20 types")
	}
	f.Actor, f.Group, f.Resource = q.Get("actor"), q.Get("group"), q.Get("resource")
	f.Plugin, f.Trace, f.Request = q.Get("plugin"), q.Get("trace"), q.Get("request")
	f.Outcome, f.Severity, f.Entity, f.Instance = q.Get("outcome"), q.Get("severity"), q.Get("entity"), q.Get("instance")
	f.Activity, f.Owner, f.Correlation = q.Get("activity"), q.Get("owner"), q.Get("correlation")
	switch {
	case f.Activity != "" && !slices.Contains(activities, f.Activity):
		return f, fmt.Errorf("activity is one of %s", strings.Join(activities, ", "))
	case f.Outcome != "" && !slices.Contains(outcomes, f.Outcome):
		return f, fmt.Errorf("outcome is one of %s", strings.Join(outcomes, ", "))
	case f.Severity != "" && !slices.Contains(severities, f.Severity):
		return f, fmt.Errorf("severity is one of %s", strings.Join(severities, ", "))
	case f.Entity != "" && !refRE.MatchString(f.Entity):
		return f, errors.New("entity is kind:namespace/name")
	case f.Instance != "" && !instanceRE.MatchString(f.Instance):
		return f, errors.New("instance is not an instance name")
	}
	var err error
	if v := q.Get("since"); v != "" {
		d, perr := time.ParseDuration(v)
		if perr != nil || d <= 0 {
			return f, errors.New("since is a duration, such as 1h or 30m")
		}
		f.From = now.Add(-d)
	}
	if v := q.Get("from"); v != "" {
		if f.From, err = time.Parse(time.RFC3339, v); err != nil {
			return f, errors.New("from is a time, RFC 3339, such as 2026-12-01T00:00:00Z")
		}
	}
	if v := q.Get("to"); v != "" {
		if f.To, err = time.Parse(time.RFC3339, v); err != nil {
			return f, errors.New("to is a time, RFC 3339")
		}
	}
	if v := q.Get("before"); v != "" {
		if f.Before, err = parseCursor(v); err != nil {
			return f, errors.New("before is a cursor of a page before")
		}
	}
	if v := q.Get("after"); v != "" {
		if f.After, err = strconv.ParseInt(v, 10, 64); err != nil || f.After < 0 {
			return f, errors.New("after is the last of a page before")
		}
		f.Tail = true
	}
	if f.Before != nil && f.Tail {
		return f, errors.New("before and after do not go together")
	}
	if v := q.Get("offset"); v != "" {
		if f.Offset, err = strconv.Atoi(v); err != nil || f.Offset < 0 || f.Offset > countCap {
			return f, fmt.Errorf("offset is 0 to %d", countCap)
		}
		if f.Before != nil || f.Tail {
			return f, errors.New("offset goes with neither before nor after")
		}
	}
	if v := q.Get("limit"); v != "" {
		if f.Limit, err = strconv.Atoi(v); err != nil || f.Limit < 1 || f.Limit > maxLimit {
			return f, fmt.Errorf("limit is 1 to %d", maxLimit)
		}
	}
	return f, nil
}

// queryKey is the filters of q without paging, to record a reader's query
// once however often it is refreshed or paged.
func queryKey(q url.Values) string {
	c := url.Values{}
	for k, v := range q {
		switch k {
		case "before", "after", "offset", "limit", "format":
		default:
			c[k] = v
		}
	}
	return c.Encode()
}

// scope decides what the caller sees of f, narrowing it to their own events
// unless they may read others'. On failure it has answered.
func (s *server) scope(w http.ResponseWriter, r *http.Request, c *caller, f *filter) (string, bool) {
	switch {
	case f.Entity != "":
		ok, err := s.mayReadEntity(r.Context(), c.identity, f.Entity)
		if err != nil {
			writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "permissions can't be checked right now; try again")
			return "", false
		}
		if !ok {
			writeError(w, http.StatusForbidden, "forbidden", "you don't have permission to read the audit of "+f.Entity)
			return "", false
		}
		return "entity", true
	case c.all:
		return "all", true
	}
	f.onlyActor = c.sub
	return "own", true
}

// recordRead records that c read others' events with q, once in readEvery.
func (s *server) recordRead(r *http.Request, c *caller, scope string, q url.Values) {
	if scope == "own" {
		return
	}
	key := queryKey(q)
	now := s.now()
	s.readsMu.Lock()
	last, seen := s.reads[c.sub+"\n"+key]
	if !seen || now.Sub(last) >= readEvery {
		s.reads[c.sub+"\n"+key] = now
	}
	if len(s.reads) > 10000 {
		for k, t := range s.reads {
			if now.Sub(t) >= readEvery {
				delete(s.reads, k)
			}
		}
	}
	s.readsMu.Unlock()
	if seen && now.Sub(last) < readEvery {
		return
	}
	// What was read: an entity's events name the entity, so the read shows
	// on its Audit tab too; else the scope, all.
	data := map[string]any{"query": key, "scope": scope}
	id := scope
	if e := q.Get("entity"); e != "" {
		data["entity"], id = e, e
	}
	s.audit.Report(r.Context(), r, audit.Event{Type: s.typeRead(), Outcome: audit.Success,
		Resource: &audit.Resource{Type: "audit", ID: id}, Data: data})
}

// item is an event as the API answers it.
type item struct {
	N        int64           `json:"n"`
	Instance string          `json:"instance"`
	Seq      uint64          `json:"seq"`
	Event    json.RawMessage `json:"event"`
	Chain    chainItem       `json:"chain"`
	// Retention, in one event's details: until when the store keeps it,
	// and the legal holds that keep it longer.
	KeptUntil string    `json:"keptUntil,omitempty"`
	Holds     []holdRef `json:"holds,omitempty"`
	// Restricted says a restricted person's values are hidden in Event.
	Restricted bool `json:"restricted,omitempty"`
}

type chainItem struct {
	OK      bool   `json:"ok"`
	Problem string `json:"problem,omitempty"`
	Signed  bool   `json:"signed"`
}

// itemFor is r as c is answered it: with what restrictions hide from them
// hidden.
func (s *server) itemFor(c *caller, r row) item {
	hid := s.mask(c.sub, &r)
	it := itemOf(r)
	it.Restricted = hid
	return it
}

func itemOf(r row) item {
	return item{N: r.N, Instance: r.Instance, Seq: r.Seq, Event: json.RawMessage(r.Raw), Chain: chainItem{OK: r.Chain == "", Problem: r.Chain, Signed: r.Signed}}
}

// handleEvents serves GET /api<mount>/events: a page of events, newest
// first; with after, those stored since, oldest first.
func (s *server) handleEvents(w http.ResponseWriter, r *http.Request) {
	c, ok := s.caller(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	f, err := parseFilter(q, s.now())
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	scope, ok := s.scope(w, r, c, &f)
	if !ok {
		return
	}
	s.restrictFilter(c.sub, &f)
	start := time.Now()
	rows, next, last, err := s.store.query(r.Context(), f)
	var total int64
	var capped bool
	if err == nil && !f.Tail {
		total, capped, err = s.store.count(r.Context(), f)
	}
	if err == nil {
		err = s.freshMasks(r.Context())
	}
	s.m.queries.WithLabelValues("events").Observe(time.Since(start).Seconds())
	if err != nil {
		writeStoreError(w, r, err, "the events cannot be read")
		return
	}
	s.recordRead(r, c, scope, q)
	items := make([]item, 0, len(rows))
	for _, row := range rows {
		items = append(items, s.itemFor(c, row))
	}
	ans := map[string]any{"scope": scope, "items": items}
	if next != nil {
		ans["next"] = next.String()
	}
	ans["last"] = last
	if !f.Tail {
		ans["total"] = total
		if capped {
			ans["totalCapped"] = true
		}
	}
	writeJSON(w, http.StatusOK, ans)
}

// handleEvent serves GET /api<mount>/events/{instance}/{seq}.
func (s *server) handleEvent(w http.ResponseWriter, r *http.Request, instance, seqText string) {
	c, ok := s.caller(w, r)
	if !ok {
		return
	}
	seq, err := strconv.ParseUint(seqText, 10, 64)
	if err != nil || seq == 0 || !instanceRE.MatchString(instance) {
		writeError(w, http.StatusBadRequest, "bad_request", "an event is /events/<instance>/<seq>")
		return
	}
	q := r.URL.Query()
	f := filter{Instance: instance, SeqFrom: seq, SeqTo: seq, Limit: 1, Entity: q.Get("entity")}
	if f.Entity != "" && !refRE.MatchString(f.Entity) {
		writeError(w, http.StatusBadRequest, "bad_request", "entity is kind:namespace/name")
		return
	}
	scope, ok := s.scope(w, r, c, &f)
	if !ok {
		return
	}
	s.restrictFilter(c.sub, &f)
	rows, _, _, err := s.store.query(r.Context(), f)
	if err == nil {
		err = s.freshMasks(r.Context())
	}
	if err != nil {
		writeStoreError(w, r, err, "the event cannot be read")
		return
	}
	if len(rows) == 0 {
		writeError(w, http.StatusNotFound, "not_found", "no such event, or not one you may read")
		return
	}
	s.recordRead(r, c, scope, url.Values{"instance": {instance}, "seq": {seqText}, "entity": q["entity"]})
	it := s.itemFor(c, rows[0])
	var e struct {
		Time     time.Time `json:"time"`
		Type     string    `json:"type"`
		Class    string    `json:"class"`
		Severity string    `json:"severity"`
	}
	if st := s.settings.Load(); st != nil && json.Unmarshal(it.Event, &e) == nil {
		it.KeptUntil = e.Time.AddDate(0, 0, st.retention.daysFor(e.Type, e.Class, e.Severity)).UTC().Format(time.RFC3339)
	}
	// A hold's reason may name a case: only those who see the holds see
	// which keep an event.
	if c.all {
		if it.Holds, err = s.store.holdsOn(r.Context(), rows[0].Instance, rows[0].Seq); err != nil {
			writeStoreError(w, r, err, "the event's holds cannot be read")
			return
		}
	}
	writeJSON(w, http.StatusOK, it)
}

// handleAccess serves GET /api<mount>/access: what the user may do here.
func (s *server) handleAccess(w http.ResponseWriter, r *http.Request) {
	c, ok := s.caller(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"user": c.sub, "readAll": c.all, "export": c.export, "restrict": c.restrict})
}

// handleTypes serves GET /api<mount>/types: the event types the store
// holds, for the page's filter.
func (s *server) handleTypes(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.caller(w, r); !ok {
		return
	}
	types, err := s.store.types(r.Context())
	if err != nil {
		writeStoreError(w, r, err, "the types cannot be read")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": types})
}

// handleStatus serves GET /api<mount>/status: per core instance, how much
// of its chain the store holds and how far it is signed.
func (s *server) handleStatus(w http.ResponseWriter, r *http.Request) {
	c, ok := s.caller(w, r)
	if !ok {
		return
	}
	if !c.all {
		writeError(w, http.StatusForbidden, "forbidden", "you don't have permission to read the whole audit trail ("+s.permRead()+")")
		return
	}
	instances, err := s.store.status(r.Context())
	if err != nil {
		writeStoreError(w, r, err, "the status cannot be read")
		return
	}
	if instances == nil {
		instances = []instanceStatus{}
	}
	events, size, err := s.store.size(r.Context())
	if err != nil {
		writeStoreError(w, r, err, "the status cannot be read")
		return
	}
	st := s.settings.Load()
	days, rules := defaultRetentionDays, []retentionRule{}
	if st != nil && len(st.retention.rules) > 0 {
		rules = st.retention.rules
	}
	if st != nil {
		days = st.retention.days
	}
	holds, err := s.store.activeHolds(r.Context())
	if err != nil {
		writeStoreError(w, r, err, "the status cannot be read")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"instances": instances, "events": events, "bytes": size,
		"retentionDays": days, "retentionRules": rules, "holds": holds})
}

// exporting checks the caller may export and records that they do, before
// anything is sent: an export the trail does not hold is not made. scope is
// all, or own: everyone signed in may export what they did themselves
// (GDPR Art. 15), the rest needs audit.export.create. On failure it has
// answered.
func (s *server) exporting(w http.ResponseWriter, r *http.Request, c *caller, format, scope string) bool {
	if scope != "own" && !c.export {
		writeError(w, http.StatusForbidden, "forbidden", "you don't have permission to export the audit trail ("+s.permExport()+")")
		return false
	}
	err := s.audit.Record(r.Context(), r, audit.Event{Type: s.typeExport(), Outcome: audit.Success,
		Resource: &audit.Resource{Type: "audit", ID: format}, Data: map[string]any{"query": queryKey(r.URL.Query()), "format": format, "scope": scope}})
	if err != nil {
		slog.ErrorContext(r.Context(), "audit export refused: the trail did not record it", "err", err)
		writeError(w, http.StatusServiceUnavailable, "audit_unavailable", "the export cannot be recorded in the audit trail now, so it is not made; try again")
		return false
	}
	return true
}

// handleExport serves GET /api<mount>/export: the events f picks, as JSON
// lines exactly as core wrote them, as OCSF events in JSON lines, or CSV.
func (s *server) handleExport(w http.ResponseWriter, r *http.Request) {
	c, ok := s.caller(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	format := q.Get("format")
	if format == "" {
		format = "jsonl"
	}
	if format != "jsonl" && format != "csv" && format != "ocsf" {
		writeError(w, http.StatusBadRequest, "bad_request", "format is jsonl, ocsf or csv")
		return
	}
	f, err := parseFilter(q, s.now())
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	f.Before, f.After, f.Tail, f.Limit, f.Offset = nil, 0, false, 0, 0
	// mine, or no audit.export.create: what the caller did themselves.
	scope := "all"
	if q.Get("mine") == "true" || !c.export {
		scope, f.onlyActor = "own", c.sub
	}
	if !s.exporting(w, r, c, format, scope) {
		return
	}
	s.restrictFilter(c.sub, &f)
	contentType, begin, write, end := "application/x-ndjson", func() {}, func(row) error { return nil }, func() error { return nil }
	switch format {
	case "jsonl", "ocsf":
		write = func(row row) error {
			line := []byte(row.Raw)
			if format == "ocsf" {
				// Every stored event has a class OCSF output knows: core
				// validated it.
				var err error
				if line, err = specaudit.ToOCSF(line); err != nil {
					return err
				}
			}
			_, err := w.Write(append(line, '\n'))
			return err
		}
	case "csv":
		contentType = "text/csv; charset=utf-8"
		cw := csv.NewWriter(w)
		begin = func() { cw.Write(csvHeader) }
		write = func(row row) error { return cw.Write(csvLine(row)) }
		end = func() error { cw.Flush(); return cw.Error() }
	}
	name := "kigumi-audit-" + s.now().UTC().Format("20060102T150405Z") + map[string]string{"jsonl": ".jsonl", "ocsf": ".ocsf.jsonl", "csv": ".csv"}[format]
	start := time.Now()
	defer func() { s.m.queries.WithLabelValues("export").Observe(time.Since(start).Seconds()) }()
	started := false
	begun := func() {
		if started {
			return
		}
		started = true
		h := w.Header()
		h.Set("Content-Type", contentType)
		h.Set("Content-Disposition", `attachment; filename="`+name+`"`)
		h.Set("Cache-Control", "no-store")
		begin()
	}
	err = s.store.pages(r.Context(), f, func(rows []row) error {
		if err := s.freshMasks(r.Context()); err != nil {
			return err
		}
		begun()
		for _, row := range rows {
			s.mask(c.sub, &row)
			if err := write(row); err != nil {
				return err
			}
		}
		return nil
	})
	switch {
	case err != nil && !started:
		writeStoreError(w, r, err, "the events cannot be read")
		return
	case err == nil:
		begun() // also when no event matched
		err = end()
	}
	if err != nil {
		// The answer is cut off, so that nobody takes a part of the events
		// for all of them.
		slog.ErrorContext(r.Context(), "audit export cut off", "err", err)
		panic(http.ErrAbortHandler)
	}
}

var csvHeader = []string{"time", "instance", "seq", "id", "type", "activity", "outcome", "severity", "reason", "actor", "via", "resource", "owner",
	"changes", "ip", "request", "trace", "status", "correlation", "chain"}

func csvLine(row row) []string {
	var e specaudit.Event
	json.Unmarshal([]byte(row.Raw), &e)
	cols := columnsOf(&e)
	status := ""
	if e.Request != nil && e.Request.Status != 0 {
		status = strconv.Itoa(e.Request.Status)
	}
	var changed []string
	for _, c := range e.Changes {
		changed = append(changed, c.Field)
	}
	return csvSafe([]string{e.Time.UTC().Format(time.RFC3339Nano), row.Instance, strconv.FormatUint(row.Seq, 10), e.ID, e.Type,
		e.Activity, e.Outcome, e.Severity, e.Reason, cols.actor, cols.plugin, cols.resource, cols.owner, strings.Join(changed, " "),
		cols.ip, cols.requestID, cols.traceID, status, e.CorrelationID, row.Chain})
}

// csvSafe keeps a spreadsheet from taking a cell for a formula.
func csvSafe(cells []string) []string {
	for i, c := range cells {
		if c != "" && strings.ContainsRune("=+-@\t\r", rune(c[0])) {
			cells[i] = "'" + c
		}
	}
	return cells
}

// handleBundle serves GET /api<mount>/bundle?from=&to=: a gzipped tar of
// every event between from and to, on to the next checkpoint so they are
// signed, as an audit directory with the public keys: kigumi audit verify
// checks it as it would core's own.
func (s *server) handleBundle(w http.ResponseWriter, r *http.Request) {
	c, ok := s.caller(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	f, err := parseFilter(url.Values{"from": q["from"], "to": q["to"], "since": q["since"]}, s.now())
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if f.From.IsZero() {
		writeError(w, http.StatusBadRequest, "bad_request", "a bundle needs from or since")
		return
	}
	if f.To.IsZero() {
		f.To = s.now()
	}
	if !f.To.After(f.From) || f.To.Sub(f.From) > maxBundle {
		writeError(w, http.StatusBadRequest, "bad_request", "to must be after from, at most 366 days")
		return
	}
	spans, err := s.store.spans(r.Context(), f.From, f.To)
	if err != nil {
		writeStoreError(w, r, err, "the events cannot be read")
		return
	}
	keys, err := s.store.publicKeys(r.Context())
	if err != nil {
		writeStoreError(w, r, err, "the keys cannot be read")
		return
	}
	// Each instance's events go to a file first: a tar entry's size comes
	// before its content.
	type part struct {
		name, path string
		size       int64
		sum        string
		span       span
	}
	var parts []part
	defer func() {
		for _, p := range parts {
			os.Remove(p.path)
		}
	}()
	for _, sp := range spans {
		tmp, err := os.CreateTemp("", "kigumi-audit-bundle-*")
		if err != nil {
			writeStoreError(w, r, err, "the bundle cannot be made")
			return
		}
		hash := sha256.New()
		out := io.MultiWriter(tmp, hash)
		var size int64
		err = s.store.pages(r.Context(), filter{Instance: sp.Instance, SeqFrom: sp.First, SeqTo: sp.Last}, func(rows []row) error {
			for _, row := range rows {
				n, err := io.WriteString(out, row.Raw+"\n")
				size += int64(n)
				if err != nil {
					return err
				}
			}
			return nil
		})
		tmp.Close()
		parts = append(parts, part{name: fmt.Sprintf("audit/%s/%020d.jsonl", sp.Instance, sp.First), path: tmp.Name(), size: size, sum: hex.EncodeToString(hash.Sum(nil)), span: sp})
		if err != nil {
			writeStoreError(w, r, err, "the bundle cannot be made")
			return
		}
	}
	// The bundle is the evidence the law keeps the trail for: as core
	// signed it, restricted people included, for those who may export.
	if !s.exporting(w, r, c, "bundle", "all") {
		return
	}
	now := s.now().UTC()
	manifest := map[string]any{
		"kind": "kigumi-audit-bundle", "version": 1,
		"exportedAt": now.Format(time.RFC3339), "exportedBy": c.sub,
		"from": f.From.UTC().Format(time.RFC3339), "to": f.To.UTC().Format(time.RFC3339),
		"verify": "kigumi audit verify --key <a public key you trust> audit/<instance>",
	}
	var files []map[string]any
	for _, p := range parts {
		files = append(files, map[string]any{"path": p.name, "instance": p.span.Instance, "first": p.span.First, "last": p.span.Last, "bytes": p.size, "sha256": p.sum})
	}
	manifest["files"] = files
	h := w.Header()
	h.Set("Content-Type", "application/gzip")
	h.Set("Content-Disposition", `attachment; filename="kigumi-audit-bundle-`+now.Format("20060102T150405Z")+`.tar.gz"`)
	h.Set("Cache-Control", "no-store")
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	add := func(name string, body []byte) {
		tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), ModTime: now})
		tw.Write(body)
	}
	mb, _ := json.MarshalIndent(manifest, "", "  ")
	add("MANIFEST.json", append(mb, '\n'))
	add("README.txt", []byte(bundleReadme))
	for kid, pem := range keys {
		add("audit/keys/"+kid+".pem", []byte(pem))
	}
	for _, p := range parts {
		tw.WriteHeader(&tar.Header{Name: p.name, Mode: 0o644, Size: p.size, ModTime: now})
		if fh, err := os.Open(p.path); err == nil {
			io.Copy(tw, fh)
			fh.Close()
		}
	}
	tw.Close()
	gz.Close()
}

const bundleReadme = `kigumi audit bundle

audit/ is an audit directory as kigumi keeps it: the events of each core
instance in audit/<instance>, one JSON object per line, exactly as core
wrote them, and in audit/keys the public keys of the checkpoints that sign
them.

Check an instance's events against the public keys you got from the
operator yourself:

    kigumi audit verify --key <public key> audit/<instance>

Given audit/ itself, verify also trusts the keys in audit/keys, which come
with the bundle: that shows the events were not changed since they were
signed, not who signed them.

MANIFEST.json says who exported the bundle, when, the time range, and the
SHA-256 of each file.
`
