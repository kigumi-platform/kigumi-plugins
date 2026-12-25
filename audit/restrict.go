package main

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/audit"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	specaudit "kigumi.sadman.xyz/kigumi/spec/audit"
)

// A restriction limits how a person's events are used (GDPR Art. 18), such
// as when they ask for them to be erased while the law has the trail kept
// (Art. 17(3)). Nothing is changed or deleted: the store, core's log and
// the sinks stay as core signed them, and retention deletes them in time.
// What the store answers hides the person instead: their id, sessions,
// addresses and tokens show as a pseudonym or "restricted" in every event
// up to the restriction's cutoff, and searching for them finds none of
// those events. The signed bundle for auditors keeps the originals: it is
// the evidence the law keeps them for. Restrictions are lifted, never
// deleted; placing and lifting are recorded in the trail, naming the
// person only by the pseudonym.

const (
	maxRestrictions = 1000
	// restrictedValue stands in for a restricted person's sessions,
	// addresses, tokens and browsers.
	restrictedValue = "restricted"
)

// subjectRE is who may be restricted: people, by their user ref.
var subjectRE = regexp.MustCompile(`^user:[a-z0-9][a-z0-9-]{0,62}/[A-Za-z0-9][A-Za-z0-9._@+-]{0,253}$`)

// restriction is one as the API answers it.
type restriction struct {
	ID         string     `json:"id"`
	Subject    string     `json:"subject"`
	Pseudonym  string     `json:"pseudonym"`
	Cutoff     time.Time  `json:"cutoff"`
	Reason     string     `json:"reason"`
	Created    time.Time  `json:"created"`
	CreatedBy  string     `json:"createdBy"`
	Lifted     *time.Time `json:"lifted,omitempty"`
	LiftedBy   string     `json:"liftedBy,omitempty"`
	LiftReason string     `json:"liftReason,omitempty"`
	// Replaces is the lost restriction this one was placed again for.
	Replaces string `json:"replaces,omitempty"`
}

// lostRestriction is one the trail records and the store lost: what its
// event tells of it. It names nobody.
type lostRestriction struct {
	ID        string    `json:"id"`
	Pseudonym string    `json:"pseudonym"`
	Cutoff    time.Time `json:"cutoff"`
	Reason    string    `json:"reason"`
	Created   time.Time `json:"created"`
	CreatedBy string    `json:"createdBy"`
}

// masked is an active restriction as reads apply it.
type masked struct {
	subject, pseudonym string
	cutoff             int64
	// sub matches the person's ref inside any text of an event.
	sub *regexp.Regexp
	// values are their sessions, addresses and tokens, as JSON strings,
	// hidden wherever an event holds one; own are their browsers, hidden
	// in the events they did.
	values, own []string
}

// pseudonymOf is subject's pseudonym: the same for the same person, so
// their events can still be followed, and unguessable without the store's
// key.
func pseudonymOf(key []byte, subject string) string {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(subject))
	return "pseudo:" + hex.EncodeToString(m.Sum(nil))[:16]
}

// subjectKey is the store's key for pseudonyms, made the first time.
func (s *store) subjectKey(ctx context.Context) ([]byte, error) {
	var key []byte
	err := s.db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = 'subject-key'`).Scan(&key)
	if err == nil {
		return key, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	key = make([]byte, 32)
	rand.Read(key)
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO meta (key, value) VALUES ('subject-key', ?)`, key); err != nil {
		return nil, err
	}
	err = s.db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = 'subject-key'`).Scan(&key)
	return key, err
}

const restrictionColumns = `id, subject, pseudonym, cutoff, reason, created, created_by, lifted, lifted_by, lift_reason, replaces`

func scanRestriction(sc interface{ Scan(...any) error }) (restriction, error) {
	var x restriction
	var cutoff, created, lifted int64
	err := sc.Scan(&x.ID, &x.Subject, &x.Pseudonym, &cutoff, &x.Reason, &created, &x.CreatedBy, &lifted, &x.LiftedBy, &x.LiftReason, &x.Replaces)
	x.Cutoff, x.Created, x.Lifted = time.Unix(0, cutoff).UTC(), time.Unix(0, created).UTC(), timeOf(lifted)
	return x, err
}

func timeOf(n int64) *time.Time {
	if n == 0 {
		return nil
	}
	t := time.Unix(0, n).UTC()
	return &t
}

// restrictions lists them, active first, each newest first.
func (s *store) restrictions(ctx context.Context) ([]restriction, error) {
	rs, err := s.db.QueryContext(ctx, `SELECT `+restrictionColumns+` FROM restrictions ORDER BY lifted != 0, created DESC`)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	out := []restriction{}
	for rs.Next() {
		x, err := scanRestriction(rs)
		if err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rs.Err()
}

// subjectCounts are how many events up to cutoff subject did, and how
// many others did on them or on what they owned.
func (s *store) subjectCounts(ctx context.Context, subject string, cutoff time.Time) (did, about int64, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT
		COALESCE(SUM(actor = ?), 0),
		COALESCE(SUM(actor != ? AND (resource = ? OR owner = ?)), 0)
		FROM events WHERE time <= ? AND (actor = ? OR resource = ? OR owner = ?)`,
		subject, subject, subject, subject, cutoff.UnixNano(), subject, subject, subject).Scan(&did, &about)
	return did, about, err
}

// masks are the active restrictions as reads apply them, with the values
// the store holds of each person.
func (s *store) masks(ctx context.Context) ([]masked, error) {
	rs, err := s.db.QueryContext(ctx, `SELECT subject, pseudonym, cutoff FROM restrictions WHERE lifted = 0`)
	if err != nil {
		return nil, err
	}
	var out []masked
	for rs.Next() {
		var m masked
		if err := rs.Scan(&m.subject, &m.pseudonym, &m.cutoff); err != nil {
			rs.Close()
			return nil, err
		}
		inner := strings.Trim(jsonString(m.subject), `"`)
		m.sub = regexp.MustCompile(`(^|[^A-Za-z0-9._@+/:-])` + regexp.QuoteMeta(inner) + `($|[^A-Za-z0-9._@+-])`)
		out = append(out, m)
	}
	rs.Close()
	if err := rs.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		m := &out[i]
		vs, err := s.db.QueryContext(ctx, `SELECT DISTINCT
			COALESCE(json_extract(raw, '$.actor.session'), ''),
			COALESCE(json_extract(raw, '$.actor.credential.id'), ''),
			COALESCE(json_extract(raw, '$.source.ip'), ''),
			COALESCE(json_extract(raw, '$.source.userAgent'), '')
			FROM events WHERE actor = ? AND time <= ?`, m.subject, m.cutoff)
		if err != nil {
			return nil, err
		}
		for vs.Next() {
			var session, cred, ip, ua string
			if err := vs.Scan(&session, &cred, &ip, &ua); err != nil {
				vs.Close()
				return nil, err
			}
			for _, v := range []string{session, cred, ip} {
				if v != "" && !slices.Contains(m.values, jsonString(v)) {
					m.values = append(m.values, jsonString(v))
				}
			}
			if ua != "" && !slices.Contains(m.own, jsonString(ua)) {
				m.own = append(m.own, jsonString(ua))
			}
		}
		vs.Close()
		if err := vs.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func jsonString(v string) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// reloadMasks reads the active restrictions again, after one changed or
// events of a restricted person came in.
func (s *server) reloadMasks(ctx context.Context) error {
	if s.store == nil {
		return nil
	}
	ms, err := s.store.masks(ctx)
	if err != nil {
		return err
	}
	s.masks.Store(&ms)
	return nil
}

// activeMasks are the restrictions hiding someone from self: a person's
// own restriction does not hide them from themselves.
func (s *server) activeMasks(self string) []masked {
	p := s.masks.Load()
	if p == nil {
		return nil
	}
	var out []masked
	for _, m := range *p {
		if m.subject != self {
			out = append(out, m)
		}
	}
	return out
}

// mask hides in r what restrictions hide from self, and reports whether
// it hid anything. It changes only what is answered, never the store.
func (s *server) mask(self string, r *row) bool {
	ms := s.activeMasks(self)
	if len(ms) == 0 {
		return false
	}
	var e struct {
		Time  time.Time `json:"time"`
		Actor struct {
			Sub string `json:"sub"`
		} `json:"actor"`
	}
	if json.Unmarshal([]byte(r.Raw), &e) != nil {
		return false
	}
	raw, hid := r.Raw, false
	for _, m := range ms {
		if e.Time.UnixNano() > m.cutoff {
			continue
		}
		pseudo := strings.Trim(jsonString(m.pseudonym), `"`)
		next := m.sub.ReplaceAllString(raw, "${1}"+pseudo+"${2}")
		for _, v := range m.values {
			next = strings.ReplaceAll(next, v, jsonString(restrictedValue))
		}
		if e.Actor.Sub == m.subject {
			for _, v := range m.own {
				next = strings.ReplaceAll(next, v, jsonString(restrictedValue))
			}
		}
		if next, ok := maskResource(next, m); ok || next != raw {
			raw, hid = next, true
		}
	}
	r.Raw = raw
	return hid
}

// maskResource hides the person in an event's resource when the resource
// is them: its name and id, which name them apart from any ref.
func maskResource(raw string, m masked) (string, bool) {
	start, end, ok := topLevel(raw, "resource")
	if !ok {
		return raw, false
	}
	var res specaudit.Resource
	if json.Unmarshal([]byte(raw[start:end]), &res) != nil || specaudit.ResourceRef(&res) != m.subject && res.ID != m.subject {
		return raw, false
	}
	if res.Name != "" {
		res.Name = m.pseudonym
	}
	if res.ID != "" {
		res.ID = m.pseudonym
	}
	b, err := json.Marshal(res)
	if err != nil {
		return raw, false
	}
	return raw[:start] + string(b) + raw[end:], true
}

// topLevel is where the value of an object's top-level key is in raw.
func topLevel(raw, key string) (start, end int, ok bool) {
	dec := json.NewDecoder(strings.NewReader(raw))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return 0, 0, false
	}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return 0, 0, false
		}
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return 0, 0, false
		}
		if t == key {
			end = int(dec.InputOffset())
			return end - len(v), end, true
		}
	}
	return 0, 0, false
}

// restrictFilter makes f find what a reader sees: searching for a
// restricted person finds only their events after the cutoff, and
// searching for their pseudonym finds those up to it.
func (s *server) restrictFilter(self string, f *filter) {
	for _, m := range s.activeMasks(self) {
		for _, v := range []*string{&f.Actor, &f.Resource, &f.Owner, &f.Entity} {
			switch *v {
			case m.subject:
				f.after = append(f.after, m.cutoff)
			case m.pseudonym:
				*v = m.subject
				f.upTo = append(f.upTo, m.cutoff)
			}
		}
	}
}

// hiddenSQL is SQL true when an event's column names a person restricted
// from self, up to the cutoff, for what lists values such as the pickers.
func hiddenSQL(column string) string {
	return `EXISTS (SELECT 1 FROM restrictions x WHERE x.lifted = 0 AND x.subject != ? AND events.time <= x.cutoff AND events.` + column + ` = x.subject)`
}

func (s *server) permRestrict() string { return s.name + ".restriction.manage" }
func (s *server) typeRestrict() string { return s.name + ".restriction.create" }
func (s *server) typeLift() string     { return s.name + ".restriction.lift" }

// restrictCaller is a caller who may manage restrictions. On failure it
// has answered.
func (s *server) restrictCaller(w http.ResponseWriter, r *http.Request, methods ...string) (*caller, bool) {
	c, ok := s.callerFor(w, r, methods...)
	if !ok {
		return nil, false
	}
	if !c.restrict {
		writeError(w, http.StatusForbidden, "forbidden", "you don't have permission to restrict people's events ("+s.permRestrict()+")")
		return nil, false
	}
	return c, true
}

// handleRestrictions serves /api<mount>/restrictions: GET lists them, POST
// places one.
func (s *server) handleRestrictions(w http.ResponseWriter, r *http.Request) {
	c, ok := s.restrictCaller(w, r, http.MethodGet, http.MethodPost)
	if !ok {
		return
	}
	if r.Method == http.MethodPost {
		s.placeRestriction(w, r, c)
		return
	}
	items, err := s.store.restrictions(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "store_error", "the restrictions cannot be read")
		return
	}
	lost, err := s.lostRestrictions(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "store_error", "the restrictions cannot be checked against the audit trail")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "lost": lost})
}

// handleRestrictionPreview serves GET /api<mount>/restrictions/preview:
// what restricting someone would hide.
func (s *server) handleRestrictionPreview(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.restrictCaller(w, r, http.MethodGet); !ok {
		return
	}
	q := r.URL.Query()
	subject := q.Get("subject")
	if !subjectRE.MatchString(subject) {
		writeError(w, http.StatusBadRequest, "bad_request", "subject is a person's ref, such as user:default/bob")
		return
	}
	cutoff, err := s.cutoffOf(q.Get("cutoff"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	did, about, err := s.store.subjectCounts(r.Context(), subject, cutoff)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "store_error", "the events cannot be counted")
		return
	}
	key, err := s.store.subjectKey(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "store_error", "the pseudonym cannot be made")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"subject": subject, "pseudonym": pseudonymOf(key, subject),
		"cutoff": cutoff.Format(time.RFC3339), "did": did, "about": about})
}

// cutoffOf reads a cutoff: RFC 3339 or a date, the end of which it is;
// none is now. A cutoff is never later than now.
func (s *server) cutoffOf(v string) (time.Time, error) {
	now := s.now().UTC()
	if v == "" {
		return now, nil
	}
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		d, derr := time.Parse(time.DateOnly, v)
		if derr != nil {
			return time.Time{}, fmt.Errorf("cutoff %q is not RFC 3339 or a date such as 2026-12-31", v)
		}
		t = d.Add(24*time.Hour - time.Nanosecond)
	}
	if t.After(now) {
		return time.Time{}, errors.New("the cutoff is later than now: a restriction covers events already written")
	}
	return t.UTC(), nil
}

func readBody(r *http.Request, v any) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, 16<<10))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

func checkReason(reason string) error {
	if strings.TrimSpace(reason) == "" || utf8.RuneCountInString(reason) > 500 || strings.ContainsAny(reason, "\r\n") {
		return errors.New("a reason is one line of 1 to 500 characters, such as the request's ticket")
	}
	return nil
}

func (s *server) placeRestriction(w http.ResponseWriter, r *http.Request, c *caller) {
	var req struct {
		Subject  string `json:"subject"`
		Reason   string `json:"reason"`
		Cutoff   string `json:"cutoff"`
		Confirm  string `json:"confirm"`
		Replaces string `json:"replaces"`
	}
	if err := readBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "the request is not a restriction as the API describes it: "+err.Error())
		return
	}
	switch {
	case !subjectRE.MatchString(req.Subject):
		writeError(w, http.StatusBadRequest, "bad_request", "subject is a person's ref, such as user:default/bob")
		return
	case req.Confirm != req.Subject:
		writeError(w, http.StatusBadRequest, "confirm_mismatch", "confirm must repeat the subject exactly")
		return
	case req.Subject == c.sub:
		// Nobody hides their own actions from those who review them.
		writeError(w, http.StatusForbidden, "own_events", "you don't have permission to restrict your own events; ask someone else who can")
		return
	}
	if err := checkReason(req.Reason); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	cutoff, err := s.cutoffOf(req.Cutoff)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	ctx := r.Context()
	if req.Replaces != "" {
		lost, err := s.lostRestrictions(ctx)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "store_error", "the restrictions cannot be checked against the audit trail")
			return
		}
		i := slices.IndexFunc(lost, func(l lostRestriction) bool { return l.ID == req.Replaces })
		if i < 0 {
			writeError(w, http.StatusConflict, "not_lost", "no lost restriction has the id in replaces; it may have been placed again already")
			return
		}
		if req.Cutoff == "" { // as it was: the person showed after it before, too
			cutoff = lost[i].Cutoff
		}
	}
	key, err := s.store.subjectKey(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "store_error", "the pseudonym cannot be made")
		return
	}
	x := restriction{ID: newRestrictionID(), Subject: req.Subject, Pseudonym: pseudonymOf(key, req.Subject), Cutoff: cutoff,
		Reason: req.Reason, Created: s.now().UTC().Truncate(time.Second), CreatedBy: c.sub, Replaces: req.Replaces}
	did, about, err := s.store.subjectCounts(ctx, x.Subject, cutoff)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "store_error", "the events cannot be counted")
		return
	}
	data := map[string]any{"id": x.ID, "pseudonym": x.Pseudonym, "cutoff": cutoff.Format(time.RFC3339),
		"reason": x.Reason, "events": did + about}
	if x.Replaces != "" {
		data["replaces"] = x.Replaces
	}
	err = s.store.addRestriction(ctx, x, func() error {
		// Recorded first, naming the person only by the pseudonym: a
		// restriction the trail does not hold is not made.
		return s.audit.Record(ctx, r, audit.Event{Type: s.typeRestrict(), Outcome: audit.Success,
			Resource: &audit.Resource{Type: "audit-restriction", ID: x.ID},
			Data:     data})
	})
	switch {
	case errors.Is(err, errActiveRestriction):
		writeError(w, http.StatusConflict, "already_restricted", "this person's events are already restricted; lift that restriction first to change it")
		return
	case errors.Is(err, errTooManyRestrictions):
		writeError(w, http.StatusConflict, "too_many_restrictions", err.Error())
		return
	case errors.Is(err, errNotRecorded):
		writeError(w, http.StatusServiceUnavailable, "audit_unavailable", "the restriction cannot be recorded in the audit trail now, so it is not made; try again")
		return
	case err != nil:
		writeError(w, http.StatusInternalServerError, "store_error", "the restriction cannot be kept")
		return
	}
	if err := s.reloadMasks(ctx); err != nil {
		s.masks.Store(nil) // read again before the next answer
		slog.ErrorContext(ctx, "restrictions not reloaded", "err", err)
	}
	writeJSON(w, http.StatusCreated, x)
}

// handleLift serves POST /api<mount>/restrictions/{id}/lift.
func (s *server) handleLift(w http.ResponseWriter, r *http.Request, id string) {
	c, ok := s.restrictCaller(w, r, http.MethodPost)
	if !ok {
		return
	}
	var req struct {
		Reason string `json:"reason"`
	}
	if err := readBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "the request is not a lift as the API describes it: "+err.Error())
		return
	}
	if err := checkReason(req.Reason); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	ctx := r.Context()
	x, err := s.store.liftRestriction(ctx, id, c.sub, req.Reason, s.now().UTC().Truncate(time.Second), func(x restriction) error {
		return s.audit.Record(ctx, r, audit.Event{Type: s.typeLift(), Outcome: audit.Success,
			Resource: &audit.Resource{Type: "audit-restriction", ID: x.ID},
			Data:     map[string]any{"id": x.ID, "pseudonym": x.Pseudonym, "reason": req.Reason}})
	})
	switch {
	case errors.Is(err, errNoRestriction):
		writeError(w, http.StatusNotFound, "not_found", "no active restriction with that id")
		return
	case errors.Is(err, errNotRecorded):
		writeError(w, http.StatusServiceUnavailable, "audit_unavailable", "the lift cannot be recorded in the audit trail now, so it is not made; try again")
		return
	case err != nil:
		writeError(w, http.StatusInternalServerError, "store_error", "the restriction cannot be lifted")
		return
	}
	if err := s.reloadMasks(ctx); err != nil {
		s.masks.Store(nil) // read again before the next answer
		slog.ErrorContext(ctx, "restrictions not reloaded", "err", err)
	}
	writeJSON(w, http.StatusOK, x)
}

var (
	errActiveRestriction   = errors.New("the person's events are already restricted")
	errTooManyRestrictions = fmt.Errorf("at most %d restrictions are kept, lifted ones included", maxRestrictions)
	errNoRestriction       = errors.New("no such active restriction")
	errNotRecorded         = errors.New("not recorded in the audit trail")
)

func newRestrictionID() string {
	b := make([]byte, 8)
	rand.Read(b)
	return "restriction-" + hex.EncodeToString(b)
}

// restrictionGrace is how long a restriction's event may be in the store
// before the restriction: it is recorded before it is kept.
const restrictionGrace = time.Minute

// lostRestrictions are the restrictions the trail records, in an event of
// type placed older than before, that the store does not keep, newest
// first. One that was lifted, or placed again as another that replaces it,
// is not lost.
func (s *store) lostRestrictions(ctx context.Context, placed, lifted string, before time.Time) ([]lostRestriction, error) {
	rows, err := s.db.QueryContext(ctx, `
		WITH trail AS (
			SELECT type, time, actor, json_extract(raw, '$.data.id') AS id, json_extract(raw, '$.data.replaces') AS replaces,
				json_extract(raw, '$.data.pseudonym') AS pseudonym, json_extract(raw, '$.data.cutoff') AS cutoff, json_extract(raw, '$.data.reason') AS reason
			FROM events WHERE type IN (?1, ?2) AND outcome = 'success')
		SELECT id, COALESCE(pseudonym, ''), COALESCE(cutoff, ''), COALESCE(reason, ''), MIN(time), actor FROM trail
		WHERE type = ?1 AND time < ?3 AND id IS NOT NULL
			AND id NOT IN (SELECT id FROM restrictions)
			AND id NOT IN (SELECT replaces FROM restrictions)
			AND id NOT IN (SELECT id FROM trail WHERE type = ?2 AND id IS NOT NULL)
			AND id NOT IN (SELECT replaces FROM trail WHERE replaces IS NOT NULL)
		GROUP BY id ORDER BY MIN(time) DESC, id`, placed, lifted, before.UnixNano())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []lostRestriction{}
	for rows.Next() {
		var x lostRestriction
		var cutoff string
		var at int64
		if err := rows.Scan(&x.ID, &x.Pseudonym, &cutoff, &x.Reason, &at, &x.CreatedBy); err != nil {
			return nil, err
		}
		x.Created = time.Unix(0, at).UTC()
		if x.Cutoff, err = time.Parse(time.RFC3339, cutoff); err != nil {
			x.Cutoff = x.Created // the latest it can have been
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// lostRestrictions are the restrictions the store lost as of now.
func (s *server) lostRestrictions(ctx context.Context) ([]lostRestriction, error) {
	return s.store.lostRestrictions(ctx, s.typeRestrict(), s.typeLift(), s.now().Add(-restrictionGrace))
}

// checkRestrictions sets RestrictionsKept: a restriction the trail records
// but the store lost, as when audit.db was lost and filled again, can no
// longer mask its person, who is named only by a pseudonym in the trail. It
// is true again once each is placed again (replaces) or the store restored.
func (s *server) checkRestrictions(ctx context.Context) {
	if s.store == nil {
		return
	}
	lost, err := s.lostRestrictions(ctx)
	switch {
	case err != nil:
		slog.ErrorContext(ctx, "restrictions not checked against the trail", "err", err)
	case len(lost) > 0:
		s.health.SetStatus(condRestrictions, health.False, "Lost", fmt.Sprintf(
			"%d restrictions the audit trail records are not in the store, such as %s: their people's events show unmasked. "+
				"Restore audit.db from a backup, or place them again under Restrictions on the Audit page", len(lost), lost[0].ID))
	default:
		s.health.SetStatus(condRestrictions, health.True, "AllKept", "")
	}
}

// addRestriction keeps x if record, which records it in the trail,
// succeeds.
func (s *store) addRestriction(ctx context.Context, x restriction, record func() error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var active, all int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(lifted = 0 AND subject = ?), 0), COUNT(*) FROM restrictions`, x.Subject).Scan(&active, &all); err != nil {
		return err
	}
	switch {
	case active > 0:
		return errActiveRestriction
	case all >= maxRestrictions:
		return errTooManyRestrictions
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO restrictions (`+restrictionColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, 0, '', '', ?)`,
		x.ID, x.Subject, x.Pseudonym, x.Cutoff.UnixNano(), x.Reason, x.Created.UnixNano(), x.CreatedBy, x.Replaces); err != nil {
		return err
	}
	if err := record(); err != nil {
		return fmt.Errorf("%w: %v", errNotRecorded, err)
	}
	return tx.Commit()
}

// liftRestriction lifts the active restriction id if record succeeds.
func (s *store) liftRestriction(ctx context.Context, id, by, reason string, at time.Time, record func(restriction) error) (restriction, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return restriction{}, err
	}
	defer tx.Rollback()
	x, err := scanRestriction(tx.QueryRowContext(ctx, `SELECT `+restrictionColumns+` FROM restrictions WHERE id = ? AND lifted = 0`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return restriction{}, errNoRestriction
	}
	if err != nil {
		return restriction{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE restrictions SET lifted = ?, lifted_by = ?, lift_reason = ? WHERE id = ?`, at.UnixNano(), by, reason, id); err != nil {
		return restriction{}, err
	}
	if err := record(x); err != nil {
		return restriction{}, fmt.Errorf("%w: %v", errNotRecorded, err)
	}
	x.Lifted, x.LiftedBy, x.LiftReason = &at, by, reason
	return x, tx.Commit()
}
