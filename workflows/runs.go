package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Runs are seen through every workflow.v1 engine. The plugin asks them all
// as the user, merges what they answer and passes the rest of the run calls
// to the engine that owns the run. It decides nothing itself: each engine
// checks the user's permission on the entity and that the run is the
// entity's.

const (
	// engineTimeout is how long an engine has to answer one call before it
	// is told as not answering, so one slow engine does not hold the rest.
	engineTimeout = 5 * time.Second
	// presenceTimeout is shorter: the catalog waits for presence about a
	// second.
	presenceTimeout = 900 * time.Millisecond

	defaultRunsLimit = 20
	maxRunsLimit     = 100
	// maxCursor bounds the cursor this plugin makes and takes. It holds one
	// engine cursor (at most 1024 characters) for each engine.
	maxCursor     = 8192
	maxEngineCur  = 1024
	maxCursorKeep = 64 // engines a cursor names
)

var (
	// runIDRE is workflow.v1's RunId.
	runIDRE = regexp.MustCompile(`^[A-Za-z0-9_.:~-]{1,256}$`)
	// engineCursorRE is what an engine's cursor may hold; the engine checks
	// its own cursors, this only keeps the plugin's from carrying junk.
	engineCursorRE = regexp.MustCompile(`^[\x21-\x7e]*$`)
	// stepRE is a step's id as a path segment: anything printable, as
	// engines make their own.
	stepRE = regexp.MustCompile(`^[^\x00-\x1f\x7f]{1,256}$`)
)

// provider is a workflow.v1 engine as core lists it.
type provider struct {
	Name  string `json:"name"`
	Title string `json:"title"`
}

func (p provider) title() string {
	if p.Title != "" {
		return p.Title
	}
	return p.Name
}

// engines lists the workflow.v1 providers, in the order core gives them.
func (s *server) engines(ctx context.Context, identity string) ([]provider, error) {
	code, body, err := s.coreCall(ctx, http.MethodGet, identity, "/_kigumi/providers/workflow.v1", nil)
	if err != nil {
		return nil, err
	}
	var ans struct {
		Items []provider `json:"items"`
	}
	if code != http.StatusOK || json.Unmarshal(body, &ans) != nil {
		return nil, errBadProviders
	}
	out := ans.Items[:0]
	for _, p := range ans.Items {
		if nameRE.MatchString(p.Name) {
			out = append(out, p)
		}
	}
	return out, nil
}

var errBadProviders = errors.New("core cannot list the workflow engines")

// refresh is workflow.v1's Refresh: seconds between polls.
type refresh struct {
	Idle    int `json:"idle"`
	Running int `json:"running"`
}

// engineState is where one engine's runs are read from: the engine's cursor
// of the page being read, and how many of that page's runs are already
// given.
type engineState struct {
	C    string `json:"c,omitempty"`
	Skip int    `json:"skip,omitempty"`
}

// runsCursor is the cursor this plugin answers: opaque to callers, base64url
// of this JSON. It holds no more than a request needs to carry on, so paging
// keeps nothing here. A forged one can only make the plugin ask the engines
// for other pages, which they check for themselves.
type runsCursor struct {
	E map[string]engineState `json:"e,omitempty"` // engines with runs left, by plugin name
	D []string               `json:"d,omitempty"` // engines that have none left
}

func (c *runsCursor) encode() string {
	b, err := json.Marshal(c)
	if err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// decodeCursor reads a cursor; "" is the first page.
func decodeCursor(s string) (*runsCursor, bool) {
	c := &runsCursor{}
	if s == "" {
		return c, true
	}
	if len(s) > maxCursor {
		return nil, false
	}
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if dec.Decode(c) != nil || dec.More() || len(c.E)+len(c.D) > maxCursorKeep {
		return nil, false
	}
	for name, st := range c.E {
		if !nameRE.MatchString(name) || len(st.C) > maxEngineCur || !engineCursorRE.MatchString(st.C) || st.Skip < 0 || st.Skip >= maxRunsLimit {
			return nil, false
		}
	}
	for _, name := range c.D {
		if !nameRE.MatchString(name) {
			return nil, false
		}
	}
	return c, true
}

// infoFields are the fields of workflow.v1's RunInfo; the rest an engine
// might add is left out.
var infoFields = []string{"id", "status", "statusLabel", "title", "workflow", "queuedAt", "startedAt", "finishedAt", "startedBy", "trigger", "labels", "href", "actions", "waits"}

// runStatuses are workflow.v1's RunStatus values, which the status filter takes.
var runStatuses = []string{"queued", "waiting", "running", "succeeded", "failed", "cancelled"}

// enginePage is what one engine answered for the page asked.
type enginePage struct {
	eng     provider
	asked   engineState
	items   []map[string]any // after the ones already given
	more    bool             // the engine has runs after this page
	next    string
	refresh *refresh
	none    bool // the engine has no runs to show, which is not a failure
	down    bool
	pos     int // items given so far
}

// listEngine asks one engine for its page: from state's cursor, past the
// runs already given, enough for limit more; with statuses, only runs in
// them.
func (s *server) listEngine(ctx context.Context, identity string, eng provider, entity string, statuses []string, limit int, st engineState, timeout time.Duration) *enginePage {
	p := &enginePage{eng: eng, asked: st}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	q := url.Values{"entity": {entity}, "limit": {strconv.Itoa(min(maxRunsLimit, st.Skip+limit))}}
	if st.C != "" {
		q.Set("cursor", st.C)
	}
	for _, v := range statuses {
		q.Add("status", v)
	}
	code, body, err := s.coreCall(ctx, http.MethodGet, identity, "/_kigumi/cap/workflow.v1@"+eng.Name+"/runs?"+q.Encode(), nil)
	switch {
	case err == nil && (code == http.StatusNotFound || code == http.StatusForbidden):
		// The operation is optional: an engine without runs to show leaves
		// it out. And one that refuses the user has none for them.
		p.none = true
		return p
	case err != nil || code != http.StatusOK:
		slog.WarnContext(ctx, "workflow engine did not list runs", "engine", eng.Name, "status", code, "err", err)
		p.down = true
		return p
	}
	var ans struct {
		Items      []map[string]json.RawMessage `json:"items"`
		NextCursor string                       `json:"nextCursor"`
		Refresh    *refresh                     `json:"refresh"`
	}
	if json.Unmarshal(body, &ans) != nil {
		slog.WarnContext(ctx, "malformed runs from a workflow engine", "engine", eng.Name)
		p.down = true
		return p
	}
	// Runs without a proper id are left out before the ones already given
	// are skipped, so the count is the same on every ask.
	var all []map[string]any
	for _, raw := range ans.Items {
		it := map[string]any{}
		for _, k := range infoFields {
			var v any
			if b, ok := raw[k]; ok && json.Unmarshal(b, &v) == nil {
				it[k] = v
			}
		}
		if id, _ := it["id"].(string); !runIDRE.MatchString(id) {
			continue
		}
		// An engine that doesn't filter answers every run: filtered again.
		if st, _ := it["status"].(string); len(statuses) > 0 && !slices.Contains(statuses, st) {
			continue
		}
		decorate(it, eng)
		all = append(all, it)
	}
	if st.Skip < len(all) {
		p.items = all[st.Skip:]
	}
	if ans.NextCursor != "" && len(ans.NextCursor) <= maxEngineCur && engineCursorRE.MatchString(ans.NextCursor) && len(ans.Items) > 0 {
		p.more, p.next = true, ans.NextCursor
	}
	if r := ans.Refresh; r != nil && r.Idle > 0 && r.Running > 0 {
		p.refresh = r
	}
	return p
}

// decorate says which engine a run is of, and keeps href to a web address:
// never javascript: or the like.
func decorate(it map[string]any, eng provider) {
	it["engine"] = eng.Name
	it["engineTitle"] = eng.title()
	if h, ok := it["href"].(string); ok {
		if u, err := url.Parse(h); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || len(h) > 2048 {
			delete(it, "href")
		}
	}
}

// when is the time a run is placed by: when it started, else when it was
// queued.
func when(it map[string]any) (time.Time, bool) {
	for _, k := range []string{"startedAt", "queuedAt"} {
		if s, ok := it[k].(string); ok {
			if t, err := time.Parse(time.RFC3339, s); err == nil {
				return t, true
			}
		}
	}
	return time.Time{}, false
}

// newer says a is placed before b, newest first: a run with a time is
// before one without, and runs with none keep the order they came in.
func newer(a, b map[string]any) bool {
	ta, oka := when(a)
	tb, okb := when(b)
	switch {
	case oka && okb:
		return ta.After(tb)
	default:
		return oka && !okb
	}
}

// fanout asks every engine for its page, in parallel, of runs in statuses
// (all with none). A cursor's engines that are done are not asked.
func (s *server) fanout(ctx context.Context, identity string, engs []provider, entity string, statuses []string, limit int, cur *runsCursor, timeout time.Duration) []*enginePage {
	pages := make([]*enginePage, len(engs))
	var wg sync.WaitGroup
	for i, eng := range engs {
		if slices.Contains(cur.D, eng.Name) {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			pages[i] = s.listEngine(ctx, identity, eng, entity, statuses, limit, cur.E[eng.Name], timeout)
		}()
	}
	wg.Wait()
	return slices.DeleteFunc(pages, func(p *enginePage) bool { return p == nil })
}

// mergeRuns takes up to limit runs, newest first, from the engines' pages,
// and says where each engine stands afterwards. It stops where an engine's
// page is used up while it has more: its next run could be newer than the
// others'.
func mergeRuns(pages []*enginePage, limit int) []map[string]any {
	out := []map[string]any{}
	for len(out) < limit {
		best := -1
		blocked := false
		for i, p := range pages {
			if p.none || p.down {
				continue
			}
			if p.pos >= len(p.items) {
				if p.more {
					blocked = true
					break
				}
				continue
			}
			if best < 0 || newer(p.items[p.pos], pages[best].items[pages[best].pos]) {
				best = i
			}
		}
		if blocked || best < 0 {
			break
		}
		p := pages[best]
		out = append(out, p.items[p.pos])
		p.pos++
	}
	return out
}

// nextCursor is the cursor for the page after the one merged, or "" when no
// engine has runs left.
func nextCursor(pages []*enginePage, cur *runsCursor) string {
	next := &runsCursor{E: map[string]engineState{}}
	more := false
	for _, name := range cur.D {
		next.D = append(next.D, name)
	}
	for _, p := range pages {
		switch {
		case p.none:
			next.D = append(next.D, p.eng.Name)
		case p.down:
			// Kept where it was, so a later page asks it again.
			next.E[p.eng.Name] = p.asked
		case p.pos >= len(p.items) && !p.more:
			next.D = append(next.D, p.eng.Name)
		case p.pos >= len(p.items):
			next.E[p.eng.Name] = engineState{C: p.next}
			more = true
		default:
			next.E[p.eng.Name] = engineState{C: p.asked.C, Skip: p.asked.Skip + p.pos}
			more = true
		}
	}
	if !more {
		return ""
	}
	return next.encode()
}

// smallest is the shortest wait the engines ask for, or nil when none asks.
func smallest(pages []*enginePage) *refresh {
	var out *refresh
	for _, p := range pages {
		if p.refresh == nil {
			continue
		}
		if out == nil {
			r := *p.refresh
			out = &r
			continue
		}
		out.Idle = min(out.Idle, p.refresh.Idle)
		out.Running = min(out.Running, p.refresh.Running)
	}
	return out
}

// validEntity says ref is kind:namespace/name.
func validEntity(ref string) bool {
	_, _, _, ok := splitRef(ref)
	return ok
}

// handleRuns answers the runs of an entity from every engine, merged.
func (s *server) handleRuns(w http.ResponseWriter, r *http.Request, identity string) {
	q := r.URL.Query()
	entity := q.Get("entity")
	if !validEntity(entity) {
		writeError(w, http.StatusBadRequest, "bad_entity", "entity must be kind:namespace/name")
		return
	}
	limit := defaultRunsLimit
	if l := q.Get("limit"); l != "" {
		n, err := strconv.Atoi(l)
		if err != nil || n < 1 || n > maxRunsLimit {
			writeError(w, http.StatusBadRequest, "bad_limit", "limit must be 1 to "+strconv.Itoa(maxRunsLimit))
			return
		}
		limit = n
	}
	cur, ok := decodeCursor(q.Get("cursor"))
	if !ok {
		writeError(w, http.StatusBadRequest, "bad_cursor", "malformed cursor")
		return
	}
	statuses := q["status"]
	for _, v := range statuses {
		if !slices.Contains(runStatuses, v) {
			writeError(w, http.StatusBadRequest, "bad_status", "status is one of "+strings.Join(runStatuses, ", "))
			return
		}
	}
	engs, err := s.engines(r.Context(), identity)
	if err != nil {
		slog.WarnContext(r.Context(), "cannot list the workflow engines", "err", err)
		writeError(w, http.StatusBadGateway, "engine_error", "the workflow engines couldn't be listed")
		return
	}
	pages := s.fanout(r.Context(), identity, engs, entity, statuses, limit, cur, s.engineTimeout)
	ans := map[string]any{"items": mergeRuns(pages, limit)}
	if c := nextCursor(pages, cur); c != "" {
		ans["nextCursor"] = c
	}
	var down []map[string]string
	for _, p := range pages {
		if p.down {
			down = append(down, map[string]string{"engine": p.eng.Name, "title": p.eng.title()})
		}
	}
	if len(down) > 0 {
		ans["unavailable"] = down
	}
	if h := smallest(pages); h != nil {
		ans["refresh"] = h
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, ans)
}

// runsPresent says whether some engine has a run of the entity. ok is false
// when that is not known: an engine did not answer and none had a run, or
// the engines cannot be listed.
func (s *server) runsPresent(ctx context.Context, identity, entity string) (present, ok bool) {
	engs, err := s.engines(ctx, identity)
	if err != nil {
		return false, false
	}
	pages := s.fanout(ctx, identity, engs, entity, nil, 1, &runsCursor{}, s.presenceTimeout)
	ok = true
	for _, p := range pages {
		if len(p.items) > 0 {
			return true, true
		}
		if p.down {
			ok = false
		}
	}
	return false, ok
}

// serveRuns answers the calls under /api<mount>/runs.
func (s *server) serveRuns(w http.ResponseWriter, r *http.Request, identity, rest string) {
	segs := strings.Split(strings.Trim(rest, "/"), "/")
	get := r.Method == http.MethodGet
	switch {
	case rest == "" && get:
		s.handleRuns(w, r, identity)
	case len(segs) == 2 && get:
		s.runCall(w, r, identity, segs[0], segs[1], "", false)
	case len(segs) == 3 && segs[2] == "log" && get:
		s.runCall(w, r, identity, segs[0], segs[1], "/log", false)
	case len(segs) == 4 && segs[2] == "log" && segs[3] == "file" && get:
		s.runCall(w, r, identity, segs[0], segs[1], "/log/file", true)
	case len(segs) == 5 && segs[2] == "steps" && segs[4] == "outputs" && get:
		if !stepRE.MatchString(segs[3]) {
			writeError(w, http.StatusBadRequest, "bad_step", "malformed step")
			return
		}
		s.runCall(w, r, identity, segs[0], segs[1], "/steps/"+url.PathEscape(segs[3])+"/outputs", false)
	case len(segs) == 3 && segs[2] == "actions" && r.Method == http.MethodPost:
		s.handleAction(w, r, identity, segs[0], segs[1], "/actions")
	case len(segs) == 4 && segs[2] == "waits" && r.Method == http.MethodPost:
		if !stepRE.MatchString(segs[3]) {
			writeError(w, http.StatusBadRequest, "bad_step", "malformed step")
			return
		}
		s.handleAction(w, r, identity, segs[0], segs[1], "/waits/"+url.PathEscape(segs[3]))
	default:
		writeError(w, http.StatusNotFound, "not_found", "no such endpoint")
	}
}

// engineOf finds the engine, which must be a workflow.v1 provider now, and
// checks the run's id, or writes the error.
func (s *server) engineOf(w http.ResponseWriter, r *http.Request, identity, name, id string) (provider, bool) {
	if !runIDRE.MatchString(id) {
		writeError(w, http.StatusBadRequest, "bad_run", "malformed run id")
		return provider{}, false
	}
	engs, err := s.engines(r.Context(), identity)
	if err != nil {
		slog.WarnContext(r.Context(), "cannot list the workflow engines", "err", err)
		writeError(w, http.StatusBadGateway, "engine_error", "the workflow engines couldn't be listed")
		return provider{}, false
	}
	i := slices.IndexFunc(engs, func(p provider) bool { return p.Name == name })
	if i < 0 {
		writeError(w, http.StatusNotFound, "not_found", "no such workflow engine")
		return provider{}, false
	}
	return engs[i], true
}

// runQuery is the query of a run call: the entity, which is required, and
// what the call takes of step, stream and offset. The engine checks them
// too; here only what is not a plain value is refused.
func runQuery(w http.ResponseWriter, r *http.Request, file bool) (url.Values, bool) {
	in := r.URL.Query()
	entity := in.Get("entity")
	if !validEntity(entity) {
		writeError(w, http.StatusBadRequest, "bad_entity", "entity must be kind:namespace/name")
		return nil, false
	}
	out := url.Values{"entity": {entity}}
	if v := in.Get("step"); v != "" {
		if !stepRE.MatchString(v) {
			writeError(w, http.StatusBadRequest, "bad_step", "malformed step")
			return nil, false
		}
		out.Set("step", v)
	}
	if v := in.Get("stream"); v != "" {
		if v != "stdout" && v != "stderr" {
			writeError(w, http.StatusBadRequest, "bad_stream", "stream is stdout or stderr")
			return nil, false
		}
		out.Set("stream", v)
	}
	if v := in.Get("offset"); v != "" && !file {
		if n, err := strconv.Atoi(v); err != nil || n < 0 {
			writeError(w, http.StatusBadRequest, "bad_offset", "offset is a line number from 0")
			return nil, false
		}
		out.Set("offset", v)
	}
	return out, true
}

// runCall passes a read of a run to its engine and gives the answer as it is:
// status and body. A run's own answers say which engine they are of.
func (s *server) runCall(w http.ResponseWriter, r *http.Request, identity, engine, id, sub string, file bool) {
	eng, ok := s.engineOf(w, r, identity, engine, id)
	if !ok {
		return
	}
	q, ok := runQuery(w, r, file)
	if !ok {
		return
	}
	path := "/_kigumi/cap/workflow.v1@" + eng.Name + "/runs/" + url.PathEscape(id) + sub + "?" + q.Encode()
	w.Header().Set("Cache-Control", "no-store")
	if file {
		s.streamLog(w, r, identity, path)
		return
	}
	code, body, err := s.coreCall(r.Context(), http.MethodGet, identity, path, nil)
	if err != nil {
		slog.WarnContext(r.Context(), "workflow engine is unreachable", "engine", eng.Name, "err", err)
		writeError(w, http.StatusBadGateway, "engine_error", "the workflow engine is unreachable")
		return
	}
	if sub == "" {
		body = decorated(code, body, eng)
	}
	pass(w, code, body)
}

// decorated says which engine a run answer is of; anything but a run is as it
// was.
func decorated(code int, body []byte, eng provider) []byte {
	if code < 200 || code > 299 || code == http.StatusNoContent {
		return body
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var it map[string]any
	if dec.Decode(&it) != nil || it == nil {
		return body
	}
	decorate(it, eng)
	b, err := json.Marshal(it)
	if err != nil {
		return body
	}
	return b
}

// pass gives an engine's answer as it is, its status and its JSON body. A
// body that is not JSON, such as a plain 404 of a plugin without the
// operation, becomes an error of that status.
func pass(w http.ResponseWriter, code int, body []byte) {
	switch {
	case code == http.StatusNoContent:
		w.WriteHeader(code)
	case json.Valid(body):
		relay(w, code, body)
	default:
		msg := http.StatusText(code)
		if msg == "" {
			msg = "the workflow engine answered " + strconv.Itoa(code)
		}
		writeError(w, code, "engine_error", strings.ToLower(msg))
	}
}

// streamLog gives the log file as it arrives: a log can be larger than
// anything worth holding. Only the answer's success is the engine's text;
// an error is passed like any other.
func (s *server) streamLog(w http.ResponseWriter, r *http.Request, identity, path string) {
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, s.core+path, nil)
	if err != nil {
		writeError(w, http.StatusBadGateway, "engine_error", "the workflow engine is unreachable")
		return
	}
	req.Header.Set("Authorization", "Bearer "+s.coreToken)
	req.Header.Set("X-Kigumi-Identity", identity)
	resp, err := s.streamClient.Do(req)
	if err != nil {
		slog.WarnContext(r.Context(), "workflow engine is unreachable", "err", err)
		writeError(w, http.StatusBadGateway, "engine_error", "the workflow engine is unreachable")
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
		pass(w, resp.StatusCode, body)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("X-Content-Type-Options", "nosniff")
	disp := resp.Header.Get("Content-Disposition")
	if !strings.HasPrefix(disp, "attachment") || len(disp) > 300 {
		disp = `attachment; filename="run.log"`
	}
	h.Set("Content-Disposition", disp)
	w.WriteHeader(http.StatusOK)
	io.Copy(w, resp.Body)
}

// requireJSON reads a JSON body, the only kind a form on another site cannot
// send, or writes the error.
func requireJSON(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	if t, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); t != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, "bad_content_type", "the body must be JSON")
		return nil, false
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxStart))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "the body cannot be read")
		return nil, false
	}
	return body, true
}

// handleAction hands an action on a run, or a decision about a step it
// waits at (sub /waits/<step>), to its engine, which checks the user, the
// run and records the decision. Its answer, the run as it is now, says
// which engine it is of.
func (s *server) handleAction(w http.ResponseWriter, r *http.Request, identity, engine, id, sub string) {
	body, ok := requireJSON(w, r)
	if !ok {
		return
	}
	eng, ok := s.engineOf(w, r, identity, engine, id)
	if !ok {
		return
	}
	code, ans, err := s.coreCall(r.Context(), http.MethodPost, identity, "/_kigumi/cap/workflow.v1@"+eng.Name+"/runs/"+url.PathEscape(id)+sub, body)
	if err != nil {
		slog.WarnContext(r.Context(), "workflow engine is unreachable", "engine", eng.Name, "err", err)
		writeError(w, http.StatusBadGateway, "engine_error", "the workflow engine is unreachable")
		return
	}
	pass(w, code, decorated(code, ans, eng))
}

// runPage is where a run is shown: the runs tab of an entity, at a fragment
// the tab opens the run from. It is "" when no catalog page can show it.
func (s *server) runPage(ctx context.Context, identity, engine, runID, entity string) string {
	st := s.settings.Load()
	if st == nil || st.runs == nil {
		return ""
	}
	kind, ns, name, ok := splitRef(entity)
	if !ok {
		return ""
	}
	// The user sees the run there only if the page has the tab and the
	// engine shows the run through that entity.
	code, body, err := s.coreCall(ctx, http.MethodGet, identity, "/_kigumi/cap/catalog.v1/entities/"+url.PathEscape(kind)+"/"+url.PathEscape(ns)+"/"+url.PathEscape(name), nil)
	var t target
	if err != nil || code != http.StatusOK || json.Unmarshal(body, &t) != nil || !matches(st.runs, &t) {
		return ""
	}
	q := url.Values{"entity": {entity}}
	code, _, err = s.coreCall(ctx, http.MethodGet, identity, "/_kigumi/cap/workflow.v1@"+engine+"/runs/"+url.PathEscape(runID)+"?"+q.Encode(), nil)
	if err != nil || code != http.StatusOK {
		return ""
	}
	code, body, err = s.coreCall(ctx, http.MethodGet, identity, "/_kigumi/providers/catalog.v1", nil)
	var ans struct {
		Items []struct {
			Mount string `json:"mount"`
		} `json:"items"`
	}
	if err != nil || code != http.StatusOK || json.Unmarshal(body, &ans) != nil || len(ans.Items) == 0 || ans.Items[0].Mount == "" {
		return ""
	}
	return strings.TrimRight(ans.Items[0].Mount, "/") + "/" + strings.ToLower(kind) + "/" + url.PathEscape(ns) + "/" + url.PathEscape(name) +
		"/-/" + s.name + "/" + runsTabID + "#run=" + url.PathEscape(engine) + "/" + url.PathEscape(runID)
}
