package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	sdkcatalog "kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
)

// The catalog keeps what plugins observe about entities (entity-status.v1):
// each plugin's conditions of each entity, as a Kubernetes object's
// status, shown on the entity's page. They live in memory: the plugins
// report again as they reconcile, and an entity's go with it.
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

type statusStore struct {
	mu sync.RWMutex
	m  map[string]map[string]*entityStatus // ref -> plugin -> status
	n  int
}

func newStatusStore() *statusStore {
	return &statusStore{m: map[string]map[string]*entityStatus{}}
}

// set keeps plugin's conditions of ref, the entity's print, as of now;
// a condition's transition time moves only when its status does. It
// answers whether anything changed, and an error past the limits.
func (st *statusStore) set(ref, plugin string, conds []statusCondition, print [sha256.Size]byte, now time.Time) (bool, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	by := st.m[ref]
	old := by[plugin]
	if old == nil {
		if len(by) >= maxReportersEach {
			return false, fmt.Errorf("at most %d plugins report on one entity", maxReportersEach)
		}
		if st.n >= maxStatuses {
			return false, fmt.Errorf("the catalog keeps at most %d statuses", maxStatuses)
		}
	}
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
		return false, nil
	}
	if by == nil {
		by = map[string]*entityStatus{}
		st.m[ref] = by
	}
	if old == nil {
		st.n++
	}
	by[plugin] = &entityStatus{Plugin: plugin, Conditions: conds, Updated: now.UTC(), print: print}
	return true, nil
}

func (st *statusStore) clear(ref, plugin string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if _, ok := st.m[ref][plugin]; ok {
		delete(st.m[ref], plugin)
		st.n--
		if len(st.m[ref]) == 0 {
			delete(st.m, ref)
		}
	}
}

// of answers ref's statuses by plugin name, each stale when the entity's
// print is not the one it was reported against.
func (st *statusStore) of(ref string, print [sha256.Size]byte) []entityStatus {
	st.mu.RLock()
	defer st.mu.RUnlock()
	out := make([]entityStatus, 0, len(st.m[ref]))
	for _, s := range st.m[ref] {
		c := *s
		c.Conditions = slices.Clone(s.Conditions)
		c.Stale = s.print != print
		out = append(out, c)
	}
	slices.SortFunc(out, func(a, b entityStatus) int { return strings.Compare(a.Plugin, b.Plugin) })
	return out
}

// prune forgets the statuses of entities x does not have.
func (st *statusStore) prune(x *index) {
	st.mu.Lock()
	defer st.mu.Unlock()
	for ref, by := range st.m {
		if x.get(ref) == nil {
			st.n -= len(by)
			delete(st.m, ref)
		}
	}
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
	if _, err := s.statuses.set(e.key(), plugin, conds, x.prints()[e.key()], s.now()); err != nil {
		writeError(w, http.StatusBadRequest, "too_many_statuses", err.Error())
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
	s.statuses.clear(x.refOf(r.PathValue("kind"), r.PathValue("namespace"), r.PathValue("name")), plugin)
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
	writeJSON(w, http.StatusOK, map[string]any{"items": s.statuses.of(e.key(), x.prints()[e.key()])})
}

// statusView is an entity's statuses on its page.
type statusView struct {
	Items []entityStatus
	// Failing counts the conditions that are problems: False, and not of
	// severity Info; tone is the worst one's, danger or warning.
	Failing int
	tone    string
}

func (v *statusView) Tone() string {
	if v.tone == "" {
		return "ok"
	}
	return v.tone
}

func (v *statusView) Summary() string {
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
func (s *server) statusOf(x *index, e *Entity) *statusView {
	items := s.statuses.of(e.key(), x.prints()[e.key()])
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
