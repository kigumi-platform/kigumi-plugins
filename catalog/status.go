package main

import (
	"context"
	"crypto/sha256"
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
	"sync"
	"time"
	"unicode/utf8"

	sdkcatalog "kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

// The catalog keeps what plugins observe about entities (entity-status.v1):
// each plugin's conditions of each entity, as a Kubernetes object's
// status, shown on the entity's page. The plugins report again as they
// reconcile, and an entity's go with it.
const (
	statusCapability    = "entity-status.v1"
	maxStatusConditions = 16
	maxStatusMessage    = 500
	maxReportersEach    = 32     // plugins reporting on one entity
	maxStatuses         = 200000 // statuses in all
	coreCaller          = "kigumi"
)

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

var camelRE = regexp.MustCompile(`^[A-Z][A-Za-z0-9]{0,63}$`)

// statusCondition is a condition as the catalog keeps it.
type statusCondition struct {
	Type               string    `json:"type"`
	Status             string    `json:"status"`
	Reason             string    `json:"reason,omitempty"`
	Message            string    `json:"message,omitempty"`
	Severity           string    `json:"severity,omitempty"` // of a False one: Error (""), Warning or Info
	LastTransitionTime time.Time `json:"lastTransitionTime"`
}

// problem is how bad c is on the entity's page: "" for none, else
// "danger" or "warning".
func (c *statusCondition) problem() string {
	if c.Status != "False" {
		return ""
	}
	switch c.Severity {
	case sdkcatalog.SeverityInfo:
		return ""
	case sdkcatalog.SeverityWarning:
		return "warning"
	}
	return "danger"
}

// Tone is the badge's tone on the entity's page.
func (c statusCondition) Tone() string {
	switch {
	case c.Status == "True":
		return "ok"
	case c.Status == "False" && c.problem() != "":
		return c.problem()
	}
	return "info"
}

// entityStatus is one plugin's status of one entity.
type entityStatus struct {
	Plugin     string            `json:"plugin"`
	Conditions []statusCondition `json:"conditions"`
	Updated    time.Time         `json:"updated"`
	Stale      bool              `json:"stale"`
	print      [sha256.Size]byte // the entity's, when reported
}

// statusStore keeps the statuses: in the database, where every replica of
// the catalog sees them, or without one in memory.
type statusStore struct {
	db *store.DB

	mu     sync.RWMutex
	m      map[string]map[string]*entityStatus // ref -> plugin -> status, without a database
	n      int                                 // how many there are; with a database, as last counted
	pruned time.Time                           // when prune last looked
}

const (
	// pruneEvery is how often the statuses of entities that are gone are
	// looked for in the database, and pruneAfter how old one must be: another
	// replica may have an entity this one has not read yet.
	pruneEvery = 5 * time.Minute
	pruneAfter = 15 * time.Minute
)

var errTooManyStatuses = errors.New("too many statuses")

func newStatusStore(db *store.DB) *statusStore {
	return &statusStore{db: db, m: map[string]map[string]*entityStatus{}}
}

// room says whether one more plugin may report on an entity that has n, and
// st.mu is held.
func (st *statusStore) room(n int) error {
	if n >= maxReportersEach {
		return fmt.Errorf("%w: at most %d plugins report on one entity", errTooManyStatuses, maxReportersEach)
	}
	if st.n >= maxStatuses {
		return fmt.Errorf("%w: the catalog keeps at most %d", errTooManyStatuses, maxStatuses)
	}
	return nil
}

// next is what a report of conds as of now makes of old, nil when nothing
// changes; a condition's transition time moves only when its status does.
func (old *entityStatus) next(plugin string, conds []statusCondition, print [sha256.Size]byte, now time.Time) *entityStatus {
	conds = slices.Clone(conds)
	for i := range conds {
		conds[i].LastTransitionTime = now.UTC()
		if old == nil {
			continue
		}
		if j := slices.IndexFunc(old.Conditions, func(c statusCondition) bool { return c.Type == conds[i].Type }); j >= 0 && old.Conditions[j].Status == conds[i].Status {
			conds[i].LastTransitionTime = old.Conditions[j].LastTransitionTime
		}
	}
	if old != nil && old.print == print && slices.Equal(old.Conditions, conds) {
		return nil
	}
	return &entityStatus{Plugin: plugin, Conditions: conds, Updated: now.UTC(), print: print}
}

// set keeps plugin's conditions of ref, the entity's print, as of now. It
// answers whether anything changed, and errTooManyStatuses past the limits.
func (st *statusStore) set(ctx context.Context, ref, plugin string, conds []statusCondition, print [sha256.Size]byte, now time.Time) (bool, error) {
	if st.db != nil {
		return st.setDB(ctx, ref, plugin, conds, print, now)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	by := st.m[ref]
	old := by[plugin]
	if old == nil {
		if err := st.room(len(by)); err != nil {
			return false, err
		}
	}
	e := old.next(plugin, conds, print, now)
	if e == nil {
		return false, nil
	}
	if by == nil {
		by = map[string]*entityStatus{}
		st.m[ref] = by
	}
	if old == nil {
		st.n++
	}
	by[plugin] = e
	return true, nil
}

func (st *statusStore) setDB(ctx context.Context, ref, plugin string, conds []statusCondition, print [sha256.Size]byte, now time.Time) (changed bool, err error) {
	added := false
	err = st.db.Tx(ctx, func(tx *store.Tx) error {
		changed, added = false, false
		var old *entityStatus
		n := 0
		err := tx.Each(`SELECT plugin, conditions, updated, print FROM statuses WHERE entity = ?`, []any{ref}, func(scan func(...any) error) error {
			e, err := scanStatus(scan)
			if n++; err == nil && e.Plugin == plugin {
				old = e
			}
			return err
		})
		if err != nil {
			return err
		}
		if old == nil {
			st.mu.RLock()
			err = st.room(n)
			st.mu.RUnlock()
			if err != nil {
				return err
			}
		}
		e := old.next(plugin, conds, print, now)
		if e == nil {
			return nil
		}
		b, err := json.Marshal(e.Conditions)
		if err != nil {
			return err
		}
		changed, added = true, old == nil
		_, err = tx.Exec(`INSERT INTO statuses (entity, plugin, conditions, updated, print) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT (entity, plugin) DO UPDATE SET conditions = excluded.conditions, updated = excluded.updated, print = excluded.print`,
			ref, plugin, store.Text(string(b)), store.Nanos(e.Updated), hex.EncodeToString(print[:]))
		return err
	})
	if err != nil {
		return false, err
	}
	if added {
		st.mu.Lock()
		st.n++
		st.mu.Unlock()
	}
	return changed, nil
}

// scanStatus reads plugin, conditions, updated and print.
func scanStatus(scan func(...any) error) (*entityStatus, error) {
	var e entityStatus
	var conds, print string
	var updated int64
	if err := scan(&e.Plugin, &conds, &updated, &print); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(conds), &e.Conditions); err != nil {
		return nil, fmt.Errorf("conditions of %s: %w", e.Plugin, err)
	}
	e.Updated = store.Time(updated).UTC()
	hex.Decode(e.print[:], []byte(print)) // one of another length never matches: stale
	return &e, nil
}

func (st *statusStore) clear(ctx context.Context, ref, plugin string) error {
	if st.db != nil {
		n, err := st.db.Exec(ctx, `DELETE FROM statuses WHERE entity = ? AND plugin = ?`, ref, plugin)
		st.mu.Lock()
		st.n -= int(n)
		st.mu.Unlock()
		return err
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if _, ok := st.m[ref][plugin]; ok {
		delete(st.m[ref], plugin)
		st.n--
		if len(st.m[ref]) == 0 {
			delete(st.m, ref)
		}
	}
	return nil
}

// of answers ref's statuses by plugin name, each stale when the entity's
// print is not the one it was reported against.
func (st *statusStore) of(ctx context.Context, ref string, print [sha256.Size]byte) ([]entityStatus, error) {
	out := []entityStatus{}
	if st.db != nil {
		if err := st.db.Each(ctx, `SELECT plugin, conditions, updated, print FROM statuses WHERE entity = ?`, []any{ref}, func(scan func(...any) error) error {
			e, err := scanStatus(scan)
			if err == nil {
				out = append(out, *e)
			}
			return err
		}); err != nil {
			return nil, err
		}
	} else {
		st.mu.RLock()
		for _, s := range st.m[ref] {
			c := *s
			c.Conditions = slices.Clone(s.Conditions)
			out = append(out, c)
		}
		st.mu.RUnlock()
	}
	for i := range out {
		out[i].Stale = out[i].print != print
	}
	slices.SortFunc(out, func(a, b entityStatus) int { return strings.Compare(a.Plugin, b.Plugin) })
	return out, nil
}

// prune forgets the statuses of entities x does not have.
func (st *statusStore) prune(ctx context.Context, x *index, now time.Time) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.db == nil {
		for ref, by := range st.m {
			if x.get(ref) == nil {
				st.n -= len(by)
				delete(st.m, ref)
			}
		}
		return nil
	}
	// What a source not read yet has is not gone.
	if !x.complete || now.Sub(st.pruned) < pruneEvery {
		return nil
	}
	var gone []string
	n := 0
	err := st.db.Each(ctx, `SELECT entity, COUNT(*), MAX(updated) FROM statuses GROUP BY entity`, nil, func(scan func(...any) error) error {
		var ref string
		var each int
		var updated int64
		err := scan(&ref, &each, &updated)
		n += each
		if err == nil && x.get(ref) == nil && now.Sub(store.Time(updated)) > pruneAfter {
			gone = append(gone, ref)
		}
		return err
	})
	if err != nil {
		return err
	}
	for part := range slices.Chunk(gone, 500) {
		args := make([]any, len(part))
		for i, ref := range part {
			args[i] = ref
		}
		m, err := st.db.Exec(ctx, `DELETE FROM statuses WHERE entity IN (?`+strings.Repeat(", ?", len(part)-1)+`)`, args...)
		if err != nil {
			return err
		}
		n -= int(m)
	}
	st.n, st.pruned = n, now
	return nil
}

// statusesFailed answers a call whose statuses could not be read or kept.
func statusesFailed(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, store.ErrUnavailable) {
		w.Header().Set("Retry-After", "5")
		writeError(w, http.StatusServiceUnavailable, "store_unavailable", "the statuses can't be reached right now; try again shortly")
		return
	}
	slog.ErrorContext(r.Context(), "cannot read or keep a status", "err", err)
	writeError(w, http.StatusInternalServerError, "store_error", "the statuses can't be read or kept; the plugin's log has the details")
}

// statusEntity is the entity a status call names, or nil after writing
// the answer: 503 while the catalog may yet load it.
func (s *server) statusEntity(w http.ResponseWriter, r *http.Request) (*index, *Entity) {
	x := s.ready(w)
	if x == nil {
		return nil, nil
	}
	ref := x.refOf(r.PathValue("kind"), r.PathValue("namespace"), r.PathValue("name"))
	e := x.get(ref)
	switch {
	case e == nil && !x.complete:
		w.Header().Set("Retry-After", retryAfterIncomplete)
		writeError(w, http.StatusServiceUnavailable, "not_complete", "no entity "+ref+" yet: the catalog has not read every source")
		return nil, nil
	case e == nil:
		writeError(w, http.StatusNotFound, "entity_not_found", "no entity "+ref)
		return nil, nil
	}
	return x, e
}

// reporter is the plugin a status write is from, or "" after writing the
// answer: plugins report as themselves, never for a person, and core
// reports nothing.
func reporter(w http.ResponseWriter, r *http.Request) string {
	if callerIdentity(r) != "" {
		writeError(w, http.StatusForbidden, "forbidden", "statuses are reported by plugins, not for people")
		return ""
	}
	p := r.Header.Get("X-Kigumi-Caller")
	if p == "" || p == coreCaller {
		writeError(w, http.StatusForbidden, "forbidden", "statuses are reported by plugins, through core")
		return ""
	}
	return p
}

func (s *server) handleSetStatus(w http.ResponseWriter, r *http.Request) {
	plugin := reporter(w, r)
	if plugin == "" {
		return
	}
	x, e := s.statusEntity(w, r)
	if e == nil {
		return
	}
	var in struct {
		Conditions []json.RawMessage `json:"conditions"`
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, maxBodyBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		badRequest(w, "body: "+err.Error())
		return
	}
	conds, err := readConditions(in.Conditions)
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	if _, err := s.statuses.set(r.Context(), e.key(), plugin, conds, x.prints()[e.key()], s.now()); errors.Is(err, errTooManyStatuses) {
		writeError(w, http.StatusBadRequest, "too_many_statuses", err.Error())
		return
	} else if err != nil {
		statusesFailed(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// readConditions checks a report's conditions: 1 to 16, each type once.
func readConditions(raw []json.RawMessage) ([]statusCondition, error) {
	if len(raw) == 0 || len(raw) > maxStatusConditions {
		return nil, fmt.Errorf("conditions: 1 to %d", maxStatusConditions)
	}
	out := make([]statusCondition, 0, len(raw))
	for i, b := range raw {
		var c statusCondition
		dec := json.NewDecoder(strings.NewReader(string(b)))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&c); err != nil {
			return nil, fmt.Errorf("conditions[%d]: %v", i, err)
		}
		switch {
		case !camelRE.MatchString(c.Type):
			return nil, fmt.Errorf("conditions[%d].type: CamelCase, such as Ready", i)
		case c.Status != "True" && c.Status != "False" && c.Status != "Unknown":
			return nil, fmt.Errorf("conditions[%d].status: True, False or Unknown", i)
		case c.Reason != "" && !camelRE.MatchString(c.Reason):
			return nil, fmt.Errorf("conditions[%d].reason: CamelCase", i)
		case c.Severity != "" && !slices.Contains([]string{sdkcatalog.SeverityError, sdkcatalog.SeverityWarning, sdkcatalog.SeverityInfo}, c.Severity):
			return nil, fmt.Errorf("conditions[%d].severity: Error, Warning or Info", i)
		case utf8.RuneCountInString(c.Message) > maxStatusMessage:
			return nil, fmt.Errorf("conditions[%d].message: at most %d characters", i, maxStatusMessage)
		case slices.ContainsFunc(out, func(o statusCondition) bool { return o.Type == c.Type }):
			return nil, fmt.Errorf("conditions[%d].type: %s twice", i, c.Type)
		}
		c.LastTransitionTime = time.Time{}
		out = append(out, c)
	}
	return out, nil
}

func (s *server) handleClearStatus(w http.ResponseWriter, r *http.Request) {
	plugin := reporter(w, r)
	if plugin == "" {
		return
	}
	x := s.ready(w)
	if x == nil {
		return
	}
	if err := s.statuses.clear(r.Context(), x.refOf(r.PathValue("kind"), r.PathValue("namespace"), r.PathValue("name")), plugin); err != nil {
		statusesFailed(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) handleListStatus(w http.ResponseWriter, r *http.Request) {
	x, e := s.statusEntity(w, r)
	if e == nil {
		return
	}
	if id := callerIdentity(r); id != "" {
		rs, err := s.readable(r.Context(), id, x, []*Entity{e}, "")
		if err != nil {
			permissionUnavailable(w)
			return
		}
		if !rs.can(e) {
			writeError(w, http.StatusNotFound, "entity_not_found", "no entity "+e.key())
			return
		}
	}
	items, err := s.statuses.of(r.Context(), e.key(), x.prints()[e.key()])
	if err != nil {
		statusesFailed(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// statusView is an entity's statuses on its page.
type statusView struct {
	Items []entityStatus
	// Unavailable is when they could not be read.
	Unavailable bool
	// Failing counts the conditions that are problems: False, and not of
	// severity Info; tone is the worst one's, danger or warning.
	Failing int
	tone    string
}

func (v *statusView) Tone() string {
	if v.Unavailable {
		return "warning"
	}
	if v.tone == "" {
		return "ok"
	}
	return v.tone
}

func (v *statusView) Summary() string {
	if v.Unavailable {
		return "Unavailable"
	}
	n := len(v.Items)
	who := "1 plugin reports"
	if n != 1 {
		who = fmt.Sprintf("%d plugins report", n)
	}
	if v.Failing == 0 {
		return who + " all is well"
	}
	if v.Failing == 1 {
		return who + " 1 problem"
	}
	return fmt.Sprintf("%s %d problems", who, v.Failing)
}

// statusOf is e's statuses for its page, nil for none.
func (s *server) statusOf(ctx context.Context, x *index, e *Entity) *statusView {
	items, err := s.statuses.of(ctx, e.key(), x.prints()[e.key()])
	if err != nil {
		slog.ErrorContext(ctx, "cannot read an entity's statuses", "entity", e.key(), "err", err)
		return &statusView{Unavailable: true}
	}
	if len(items) == 0 {
		return nil
	}
	v := &statusView{Items: items}
	for i := range items {
		// Ready, each plugin's summary, comes first.
		slices.SortStableFunc(items[i].Conditions, func(a, b statusCondition) int {
			return boolInt(b.Type == sdkcatalog.ConditionReady) - boolInt(a.Type == sdkcatalog.ConditionReady)
		})
	}
	for _, it := range items {
		for _, c := range it.Conditions {
			switch c.problem() {
			case "danger":
				v.Failing++
				v.tone = "danger"
			case "warning":
				v.Failing++
				if v.tone == "" {
					v.tone = "warning"
				}
			}
		}
	}
	return v
}
