package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeEngine is a workflow.v1 provider as core would route to it: it keeps
// runs and pages them with a cursor of its own, "c<index>".
type fakeEngine struct {
	title  string
	runs   []map[string]any
	status int           // answered to listRuns instead of the runs, when set
	delay  time.Duration // how long listRuns takes
	// other answers the calls below /runs, by path; unset, 404.
	other func(w http.ResponseWriter, r *http.Request, rest string)

	mu    sync.Mutex
	asked []string // the queries of listRuns
	hits  int      // calls below /runs
}

// set changes the engine while a late request of an earlier call may still
// be reading it.
func (e *fakeEngine) set(f func(*fakeEngine)) {
	e.mu.Lock()
	defer e.mu.Unlock()
	f(e)
}

func (e *fakeEngine) serve(w http.ResponseWriter, r *http.Request, rest string) {
	if rest != "/runs" || r.Method != http.MethodGet {
		e.mu.Lock()
		e.hits++
		e.mu.Unlock()
		if e.other == nil {
			http.NotFound(w, r)
			return
		}
		e.other(w, r, rest)
		return
	}
	e.mu.Lock()
	e.asked = append(e.asked, r.URL.RawQuery)
	status, delay := e.status, e.delay
	e.mu.Unlock()
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-r.Context().Done():
			return
		}
	}
	if status != 0 {
		w.WriteHeader(status)
		w.Write([]byte(`{"error": {"code": "nope", "message": "no"}}`))
		return
	}
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	from := 0
	if c := q.Get("cursor"); c != "" {
		from, _ = strconv.Atoi(strings.TrimPrefix(c, "c"))
	}
	to := min(len(e.runs), from+limit)
	ans := map[string]any{"items": e.runs[from:to], "refresh": map[string]int{"idle": 30, "running": 5}}
	if to < len(e.runs) {
		ans["nextCursor"] = "c" + strconv.Itoa(to)
	}
	json.NewEncoder(w).Encode(ans)
}

var base = time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC)

// run is a run of the engine, started at minutes after base; a negative
// minutes has no time at all.
func run(id string, minutes int) map[string]any {
	r := map[string]any{"id": id, "status": "succeeded", "title": "Deploy " + id, "actions": []string{"rerun"}}
	if minutes >= 0 {
		r["startedAt"] = base.Add(time.Duration(minutes) * time.Minute).Format(time.RFC3339)
	}
	return r
}

type runsWorld struct {
	*world
	engines map[string]*fakeEngine
	order   []string
	// catalogMount is the catalog provider's mount; "" lists none.
	catalogMount string
	// ghosts counts calls to plugins that are not engines.
	ghosts atomic.Int32
}

const runsEntity = "component:default/receipts"

func newRunsWorld(t *testing.T, engines ...string) *runsWorld {
	t.Helper()
	rw := &runsWorld{world: &world{}, engines: map[string]*fakeEngine{}, order: engines, catalogMount: "/catalog"}
	for _, n := range engines {
		rw.engines[n] = &fakeEngine{title: strings.ToUpper(n)}
	}
	core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Kigumi-Identity") != "user-token" {
			t.Errorf("%s not called as the user", r.URL.Path)
		}
		p := r.URL.Path
		switch {
		case p == "/_kigumi/providers/workflow.v1":
			var items []string
			for _, n := range rw.order {
				items = append(items, fmt.Sprintf(`{"name": %q, "title": %q, "status": "ready"}`, n, rw.engines[n].title))
			}
			fmt.Fprintf(w, `{"items": [%s]}`, strings.Join(items, ","))
		case p == "/_kigumi/providers/catalog.v1":
			fmt.Fprintf(w, `{"items": [{"name": "catalog", "mount": %q}]}`, rw.catalogMount)
		case p == "/_kigumi/cap/catalog.v1/entities/component/default/receipts":
			w.Write([]byte(serviceEntity))
		case p == "/_kigumi/cap/catalog.v1/entities/component/default/other":
			w.Write([]byte(`{"kind": "Component", "metadata": {"name": "other", "namespace": "default"}, "spec": {"type": "service"}}`))
		case p == "/_kigumi/cap/catalog.v1/entities/library/default/lib":
			w.Write([]byte(`{"kind": "Library", "metadata": {"name": "lib", "namespace": "default"}, "spec": {}}`))
		case p == "/_kigumi/cap/catalog.v1/entities/api/default/lib":
			w.Write([]byte(`{"kind": "API", "metadata": {"name": "lib", "namespace": "default"}, "spec": {}}`))
		case p == "/_kigumi/cap/catalog.v1/entities/workflow/default/new-service":
			w.Write([]byte(workflowEntity))
		case strings.HasPrefix(p, "/_kigumi/cap/workflow.v1@"):
			name, rest, _ := strings.Cut(strings.TrimPrefix(p, "/_kigumi/cap/workflow.v1@"), "/")
			e, ok := rw.engines[name]
			if !ok {
				rw.ghosts.Add(1)
				http.NotFound(w, r)
				return
			}
			e.serve(w, r, "/"+rest)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(core.Close)
	rw.s = newServer(testToken, testDB(t, t.TempDir()))
	rw.s.core = core.URL
	if err := rw.s.applyConfig([]byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	return rw
}

const runsPath = "/api/workflows/runs"

// page reads one page of runs and returns the ids, the cursor and the rest.
func (rw *runsWorld) page(t *testing.T, query string) (ids []string, ans map[string]any) {
	t.Helper()
	rec := rw.call("GET", runsPath+"?entity="+runsEntity+query, "", "")
	if rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &ans); err != nil {
		t.Fatal(err)
	}
	for _, it := range ans["items"].([]any) {
		ids = append(ids, it.(map[string]any)["id"].(string))
	}
	return ids, ans
}

// all pages through every run with limit, returning the ids in order.
func (rw *runsWorld) all(t *testing.T, limit int) (ids []string, pages int) {
	t.Helper()
	cursor := ""
	for {
		q := "&limit=" + strconv.Itoa(limit)
		if cursor != "" {
			q += "&cursor=" + cursor
		}
		got, ans := rw.page(t, q)
		ids = append(ids, got...)
		pages++
		cursor, _ = ans["nextCursor"].(string)
		if cursor == "" {
			return ids, pages
		}
		if pages > 50 {
			t.Fatalf("no end: %v", ids)
		}
	}
}

func TestRunsMergeNewestFirst(t *testing.T) {
	rw := newRunsWorld(t, "a", "b")
	rw.engines["a"].runs = []map[string]any{run("a1", 50), run("a2", 40), run("a3", 10)}
	rw.engines["b"].runs = []map[string]any{run("b1", 45), run("b2", 30), run("b3", 5)}
	ids, ans := rw.page(t, "")
	if want := []string{"a1", "b1", "a2", "b2", "a3", "b3"}; !slices.Equal(ids, want) {
		t.Errorf("%v, want %v", ids, want)
	}
	first := ans["items"].([]any)[0].(map[string]any)
	if first["engine"] != "a" || first["engineTitle"] != "A" {
		t.Errorf("the engine is not said: %v", first)
	}
	if ans["refresh"] == nil {
		t.Errorf("no refresh: %v", ans)
	}
}

// A run is placed by when it started, else when it was queued; one with
// neither comes last, in the order engines gave them.
func TestRunsMergeQueuedAndUntimed(t *testing.T) {
	rw := newRunsWorld(t, "a", "b")
	queued := run("a-q", -1)
	queued["queuedAt"] = base.Add(20 * time.Minute).Format(time.RFC3339)
	rw.engines["a"].runs = []map[string]any{run("a-none", -1), queued}
	rw.engines["b"].runs = []map[string]any{run("b-none", -1), run("b1", 30), run("b2", 10)}
	ids, _ := rw.page(t, "")
	// Each engine's own order holds: an untimed run holds back the engine's
	// later ones, which is why the merge cannot place them above it.
	if len(ids) != 5 || ids[len(ids)-1] == "" {
		t.Fatalf("%v", ids)
	}
	idx := func(id string) int { return slices.Index(ids, id) }
	if !(idx("a-none") < idx("a-q")) || !(idx("b-none") < idx("b1") && idx("b1") < idx("b2")) {
		t.Errorf("an engine's order is kept: %v", ids)
	}
	// With the untimed ones at the end of both lists, they come last.
	rw.engines["a"].runs = []map[string]any{queued, run("a-none", -1)}
	rw.engines["b"].runs = []map[string]any{run("b1", 30), run("b-none", -1)}
	ids, _ = rw.page(t, "")
	if want := []string{"b1", "a-q", "a-none", "b-none"}; !slices.Equal(ids, want) {
		t.Errorf("%v, want %v", ids, want)
	}
}

// Paging asks nothing of the plugin but the cursor: no run comes twice and
// none is missed, whatever the limit, with two engines whose runs
// interleave.
func TestRunsCursorPaging(t *testing.T) {
	rw := newRunsWorld(t, "a", "b")
	var want []string
	// a has 13 runs at even minutes, b 9 at the odd ones, and a few at the
	// same minute.
	for i := 0; i < 13; i++ {
		rw.engines["a"].runs = append(rw.engines["a"].runs, run(fmt.Sprintf("a%02d", i), 120-i*4))
	}
	for i := 0; i < 9; i++ {
		rw.engines["b"].runs = append(rw.engines["b"].runs, run(fmt.Sprintf("b%02d", i), 119-i*5))
	}
	ids, _ := rw.all(t, 100)
	want = ids // one page: the order the merge gives
	if len(want) != 22 {
		t.Fatalf("%d runs", len(want))
	}
	for _, limit := range []int{1, 2, 3, 4, 5, 7, 21, 22} {
		got, pages := rw.all(t, limit)
		if !slices.Equal(got, want) {
			t.Errorf("limit %d: %v, want %v", limit, got, want)
		}
		if limit == 5 && pages < 3 {
			t.Errorf("limit 5 took %d pages", pages)
		}
	}
	// The last page of a limit that divides the runs has no cursor.
	_, ans := rw.page(t, "&limit=22")
	if ans["nextCursor"] != nil {
		t.Errorf("a cursor past the end: %v", ans["nextCursor"])
	}
}

// With more runs than an engine's page, and runs given from the middle of one.
func TestRunsCursorBigPages(t *testing.T) {
	rw := newRunsWorld(t, "a", "b")
	for i := 0; i < 250; i++ {
		rw.engines["a"].runs = append(rw.engines["a"].runs, run(fmt.Sprintf("a%03d", i), 1000-i*2))
	}
	for i := 0; i < 40; i++ {
		rw.engines["b"].runs = append(rw.engines["b"].runs, run(fmt.Sprintf("b%03d", i), 999-i*20))
	}
	want, _ := rw.all(t, 100)
	if len(want) != 290 || len(slices.Compact(slices.Clone(want))) != 290 {
		t.Fatalf("%d runs", len(want))
	}
	got, _ := rw.all(t, 60)
	if !slices.Equal(got, want) {
		t.Errorf("limit 60 differs")
	}
}

func TestRunsCursorCarriesNoRunsOfItsOwn(t *testing.T) {
	rw := newRunsWorld(t, "a")
	rw.engines["a"].runs = []map[string]any{run("a1", 3), run("a2", 2), run("a3", 1)}
	_, ans := rw.page(t, "&limit=2")
	raw, err := base64.RawURLEncoding.DecodeString(ans["nextCursor"].(string))
	if err != nil || !strings.Contains(string(raw), `"a"`) || strings.Contains(string(raw), "Deploy") {
		t.Errorf("%s %v", raw, err)
	}
}

func TestRunsBadCursor(t *testing.T) {
	rw := newRunsWorld(t, "a")
	enc := func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
	for name, c := range map[string]string{
		"not base64":      "!!!",
		"not JSON":        enc("nope"),
		"unknown field":   enc(`{"x": 1}`),
		"negative skip":   enc(`{"e": {"a": {"skip": -1}}}`),
		"skip too big":    enc(`{"e": {"a": {"skip": 100}}}`),
		"bad engine name": enc(`{"d": ["a/b"]}`),
		"junk cursor":     enc(`{"e": {"a": {"c": "a b"}}}`),
		"trailing":        enc(`{} {}`),
		"too long":        strings.Repeat("A", maxCursor+1),
	} {
		rec := rw.call("GET", runsPath+"?entity="+runsEntity+"&cursor="+c, "", "")
		if rec.Code != 400 || !strings.Contains(rec.Body.String(), "bad_cursor") {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	// A cursor that names an engine there is not is harmless: it is not
	// asked.
	rec := rw.call("GET", runsPath+"?entity="+runsEntity+"&cursor="+enc(`{"e": {"ghost": {"c": "x"}}}`), "", "")
	if rec.Code != 200 {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}

func TestRunsQueryErrors(t *testing.T) {
	rw := newRunsWorld(t, "a")
	for path, code := range map[string]int{
		runsPath:                  400,
		runsPath + "?entity=nope": 400,
		runsPath + "?entity=" + runsEntity + "&limit=0":   400,
		runsPath + "?entity=" + runsEntity + "&limit=101": 400,
		runsPath + "?entity=" + runsEntity + "&limit=x":   400,
		runsPath + "?entity=" + runsEntity + "&limit=100": 200,
		runsPath + "x":  404,
		runsPath + "/a": 404,
	} {
		if rec := rw.call("GET", path, "", ""); rec.Code != code {
			t.Errorf("%s: %d %s", path, rec.Code, rec.Body)
		}
	}
	req := httptest.NewRequest("GET", runsPath+"?entity="+runsEntity, nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("X-Forwarded-Prefix", "/workflows")
	rec := httptest.NewRecorder()
	contracts.Handler(rw.s).ServeHTTP(rec, req)
	if rec.Code != 401 {
		t.Errorf("no user: %d", rec.Code)
	}
}

// An engine without the operation (404) has no runs: that is not a failure.
// One that refuses the user has none for them either.
func TestRunsEngineWithoutRuns(t *testing.T) {
	rw := newRunsWorld(t, "a", "none", "refuses")
	rw.engines["a"].runs = []map[string]any{run("a1", 1)}
	rw.engines["none"].status = 404
	rw.engines["refuses"].status = 403
	ids, ans := rw.page(t, "")
	if !slices.Equal(ids, []string{"a1"}) || ans["unavailable"] != nil || ans["nextCursor"] != nil {
		t.Errorf("%v %v", ids, ans)
	}
}

// Engines that fail or are too slow are named, the rest is shown, and the
// answer does not wait for them.
func TestRunsUnavailableEngines(t *testing.T) {
	rw := newRunsWorld(t, "a", "broken", "slow", "b")
	rw.engines["a"].runs = []map[string]any{run("a1", 9), run("a2", 1)}
	rw.engines["b"].runs = []map[string]any{run("b1", 5)}
	rw.engines["broken"].status = 500
	rw.engines["slow"].delay = 10 * time.Second
	rw.s.engineTimeout = 150 * time.Millisecond
	start := time.Now()
	ids, ans := rw.page(t, "")
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("waited %v", took)
	}
	if !slices.Equal(ids, []string{"a1", "b1", "a2"}) {
		t.Errorf("%v", ids)
	}
	var names []string
	for _, u := range ans["unavailable"].([]any) {
		m := u.(map[string]any)
		names = append(names, m["engine"].(string)+"="+m["title"].(string))
	}
	if !slices.Equal(names, []string{"broken=BROKEN", "slow=SLOW"}) {
		t.Errorf("%v", names)
	}
}

// An engine that did not answer is asked again from where it was, not from
// its start, so its runs are not lost from later pages.
func TestRunsUnavailableEngineComesBack(t *testing.T) {
	rw := newRunsWorld(t, "a", "flaky")
	for i := 0; i < 6; i++ {
		rw.engines["a"].runs = append(rw.engines["a"].runs, run(fmt.Sprintf("a%d", i), 100-i*10))
	}
	rw.engines["flaky"].runs = []map[string]any{run("f0", 95), run("f1", 55)}
	rw.engines["flaky"].status = 500
	ids, ans := rw.page(t, "&limit=2")
	if !slices.Equal(ids, []string{"a0", "a1"}) || ans["unavailable"] == nil {
		t.Fatalf("%v %v", ids, ans)
	}
	rw.engines["flaky"].status = 0
	got, _ := rw.page(t, "&limit=10&cursor="+ans["nextCursor"].(string))
	if want := []string{"f0", "a2", "a3", "a4", "f1", "a5"}; !slices.Equal(got, want) {
		t.Errorf("%v, want %v", got, want)
	}
	// Only an engine that fails has nothing to page: no cursor to ask for
	// nothing with.
	rw2 := newRunsWorld(t, "x")
	rw2.engines["x"].status = 500
	if _, ans := rw2.page(t, ""); ans["nextCursor"] != nil || ans["unavailable"] == nil {
		t.Errorf("%v", ans)
	}
}

// Only what workflow.v1 documents is passed on, and a link only if it is a
// web address.
func TestRunsItemsAreChecked(t *testing.T) {
	rw := newRunsWorld(t, "a")
	good := run("a1", 3)
	good["href"] = "https://dagu.example.com/run/a1"
	bad := run("a2", 2)
	bad["href"] = "javascript:alert(1)"
	bad["secret"] = "x"
	rw.engines["a"].runs = []map[string]any{good, bad, {"id": "bad id", "title": "x"}}
	_, ans := rw.page(t, "")
	items := ans["items"].([]any)
	if len(items) != 2 || items[0].(map[string]any)["href"] != good["href"] {
		t.Fatalf("%v", items)
	}
	if b := items[1].(map[string]any); b["href"] != nil || b["secret"] != nil {
		t.Errorf("%v", b)
	}
}

func TestRunsNoEngines(t *testing.T) {
	rw := newRunsWorld(t)
	ids, ans := rw.page(t, "")
	if len(ids) != 0 || ans["nextCursor"] != nil {
		t.Errorf("%v", ans)
	}
}

// What an engine answers to a call on a run is passed on, its status and
// its error, and the engine is said.
func TestRunPassThrough(t *testing.T) {
	rw := newRunsWorld(t, "a")
	e := rw.engines["a"]
	var seen string
	e.other = func(w http.ResponseWriter, r *http.Request, rest string) {
		seen = r.Method + " " + rest + "?" + r.URL.RawQuery
		switch {
		case rest == "/runs/gone":
			w.WriteHeader(404)
			w.Write([]byte(`{"error": {"code": "not_found", "message": "no such run"}}`))
		case rest == "/runs/busy/actions":
			w.WriteHeader(409)
			w.Write([]byte(`{"error": {"code": "fields_unresolved", "message": "cannot read the fields"}}`))
		case rest == "/runs/plain":
			w.WriteHeader(502)
			w.Write([]byte("bad gateway"))
		case rest == "/runs/r1":
			w.Write([]byte(`{"id": "r1", "status": "failed", "title": "T", "actions": ["retry"], "href": "ftp://x", 
			 "steps": [{"id": "s1", "name": "S", "status": "failed", "retryCount": 2, "detail": [{"label": "Command", "value": "ls", "format": "code"}]}], "logs": {"run": true, "steps": true}}`))
		case rest == "/runs/r1/log":
			w.Write([]byte(`{"from": 0, "lines": ["a"], "total": 1}`))
		case rest == "/runs/r1/steps/s 1/outputs":
			w.Write([]byte(`{"outputs": {"k": "v"}}`))
		case rest == "/runs/r1/actions" && r.Method == "POST":
			b, _ := io.ReadAll(r.Body)
			seen += " " + string(b)
			if strings.Contains(string(b), "delete") {
				w.WriteHeader(204)
				return
			}
			w.Write([]byte(`{"id": "r2", "status": "queued", "title": "T", "actions": ["cancel"]}`))
		default:
			http.NotFound(w, r)
		}
	}
	get := func(path string) *httptest.ResponseRecorder {
		return rw.call("GET", runsPath+path, "", "")
	}
	rec := get("/a/gone?entity=" + runsEntity)
	if rec.Code != 404 || !strings.Contains(rec.Body.String(), "no such run") {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	if rec := get("/a/plain?entity=" + runsEntity); rec.Code != 503 || !strings.Contains(rec.Body.String(), "engine_error") {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	rec = get("/a/r1?entity=" + runsEntity)
	var d map[string]any
	json.Unmarshal(rec.Body.Bytes(), &d)
	if rec.Code != 200 || d["engine"] != "a" || d["engineTitle"] != "A" || d["href"] != nil || seen != "GET /runs/r1?entity="+url.QueryEscape(runsEntity) {
		t.Errorf("%d %s (%s)", rec.Code, rec.Body, seen)
	}
	if rec := get("/a/r1/log?entity=" + runsEntity + "&step=s1&stream=stderr&offset=0"); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"lines"`) || !strings.Contains(seen, "offset=0") || !strings.Contains(seen, "stream=stderr") || !strings.Contains(seen, "step=s1") {
		t.Errorf("%d %s (%s)", rec.Code, rec.Body, seen)
	}
	if rec := get("/a/r1/steps/s%201/outputs?entity=" + runsEntity); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"k": "v"`) {
		t.Errorf("%d %s (%s)", rec.Code, rec.Body, seen)
	}
	act := func(id, body string) *httptest.ResponseRecorder {
		return rw.call("POST", runsPath+"/a/"+id+"/actions", body, "application/json")
	}
	rec = act("r1", `{"entity": "`+runsEntity+`", "action": "retry"}`)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"engine":"a"`) || !strings.Contains(seen, `"action": "retry"`) {
		t.Errorf("%d %s (%s)", rec.Code, rec.Body, seen)
	}
	if rec := act("r1", `{"entity": "`+runsEntity+`", "action": "delete"}`); rec.Code != 204 || rec.Body.Len() != 0 {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	if rec := act("busy", `{}`); rec.Code != 409 || !strings.Contains(rec.Body.String(), "fields_unresolved") {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}

func TestRunCallErrors(t *testing.T) {
	rw := newRunsWorld(t, "a")
	e := rw.engines["a"]
	e.other = func(w http.ResponseWriter, r *http.Request, rest string) {
		w.Write([]byte(`{"id": "r1", "status": "running", "title": "T", "actions": []}`))
	}
	for path, code := range map[string]int{
		"/nope/r1?entity=" + runsEntity:                            404, // not an engine
		"/a/r1?entity=" + runsEntity:                               200,
		"/a/bad%20id?entity=" + runsEntity:                         400,
		"/a/" + strings.Repeat("x", 257) + "?entity=" + runsEntity: 400,
		"/a/r1":             400,
		"/a/r1?entity=nope": 400,
		"/a/r1/log?entity=" + runsEntity + "&stream=other": 400,
		"/a/r1/log?entity=" + runsEntity + "&offset=-1":    400,
		"/a/r1/log?entity=" + runsEntity + "&offset=x":     400,
		"/a/r1/steps/%00/outputs?entity=" + runsEntity:     400,
		"/a/r1/other?entity=" + runsEntity:                 404,
	} {
		if rec := rw.call("GET", runsPath+path, "", ""); rec.Code != code {
			t.Errorf("%s: %d %s", path, rec.Code, rec.Body)
		}
	}
	// An engine that is not asked is not called for a bad run, and a plugin
	// that is not an engine is not called at all.
	if e.hits != 1 || rw.ghosts.Load() != 0 {
		t.Errorf("%d calls reached the engine, %d a plugin that is none", e.hits, rw.ghosts.Load())
	}
}

// The log file is passed on as it comes, as an attachment of plain text.
func TestRunLogFile(t *testing.T) {
	rw := newRunsWorld(t, "a")
	rw.engines["a"].other = func(w http.ResponseWriter, r *http.Request, rest string) {
		switch rest {
		case "/runs/r1/log/file":
			w.Header().Set("Content-Type", "text/html")
			w.Header().Set("Content-Disposition", `attachment; filename="r1.log"`)
			io.WriteString(w, "line 1\nline 2\n")
		case "/runs/r2/log/file":
			w.Header().Set("Content-Disposition", "inline")
			io.WriteString(w, "x")
		default:
			w.WriteHeader(404)
			w.Write([]byte(`{"error": {"code": "not_found", "message": "no log"}}`))
		}
	}
	rec := rw.call("GET", runsPath+"/a/r1/log/file?entity="+runsEntity, "", "")
	h := rec.Header()
	if rec.Code != 200 || rec.Body.String() != "line 1\nline 2\n" || !strings.HasPrefix(h.Get("Content-Type"), "text/plain") ||
		h.Get("Content-Disposition") != `attachment; filename="r1.log"` || h.Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("%d %q %v", rec.Code, rec.Body, h)
	}
	if rec := rw.call("GET", runsPath+"/a/r2/log/file?entity="+runsEntity, "", ""); !strings.HasPrefix(rec.Header().Get("Content-Disposition"), "attachment") {
		t.Errorf("not an attachment: %v", rec.Header())
	}
	if rec := rw.call("GET", runsPath+"/a/r3/log/file?entity="+runsEntity, "", ""); rec.Code != 404 || !strings.Contains(rec.Body.String(), "no log") {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}

// An action is taken only with a JSON body, which a form on another site
// cannot send; the engine is not asked otherwise.
func TestRunActionNeedsJSON(t *testing.T) {
	rw := newRunsWorld(t, "a")
	rw.engines["a"].other = func(w http.ResponseWriter, r *http.Request, rest string) { w.WriteHeader(204) }
	body := `{"entity": "` + runsEntity + `", "action": "delete"}`
	for _, ctype := range []string{"", "text/plain", "application/x-www-form-urlencoded", "multipart/form-data"} {
		if rec := rw.call("POST", runsPath+"/a/r1/actions", body, ctype); rec.Code != 415 || !strings.Contains(rec.Body.String(), "bad_content_type") {
			t.Errorf("%q: %d %s", ctype, rec.Code, rec.Body)
		}
	}
	if hits := rw.engines["a"].hits; hits != 0 {
		t.Errorf("the engine was called %d times", hits)
	}
	if rec := rw.call("POST", runsPath+"/a/r1/actions", body, "application/json; charset=utf-8"); rec.Code != 204 {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	if rec := rw.call("POST", runsPath+"/nope/r1/actions", body, "application/json"); rec.Code != 404 || rw.ghosts.Load() != 0 {
		t.Errorf("an unknown engine: %d, %d calls", rec.Code, rw.ghosts.Load())
	}
	if rec := rw.call("POST", runsPath+"/a/bad%20id/actions", body, "application/json"); rec.Code != 400 {
		t.Errorf("a bad id: %d", rec.Code)
	}
}

func TestRunsPresence(t *testing.T) {
	rw := newRunsWorld(t, "a", "b")
	const path = "/_kigumi/cap/catalog-entity-ui.v1/presence?entity="
	ask := func(ref string) string {
		rec := rw.call("GET", path+ref, "", "")
		if rec.Code != 200 {
			t.Fatalf("%s: %d %s", ref, rec.Code, rec.Body)
		}
		return strings.TrimSpace(rec.Body.String())
	}
	both := `{"items":{"runs":{"present":%t},"runs-card":{"present":%t}}}`
	// No run anywhere.
	if got := ask(runsEntity); got != fmt.Sprintf(both, false, false) {
		t.Errorf("none: %s", got)
	}
	// Any engine's run does it, and one is asked for.
	rw.engines["b"].runs = []map[string]any{run("b1", 1), run("b2", 2)}
	if got := ask(runsEntity); got != fmt.Sprintf(both, true, true) {
		t.Errorf("one: %s", got)
	}
	if asked := rw.engines["b"].asked; len(asked) == 0 || !strings.Contains(asked[len(asked)-1], "limit=1") {
		t.Errorf("not asked for one: %v", asked)
	}
	// An engine that does not answer, with none found, leaves it unknown, so
	// the catalog shows the tab; with a run found it does not matter.
	rw.engines["b"].runs = nil
	rw.engines["a"].set(func(e *fakeEngine) { e.status = 500 })
	if got := ask(runsEntity); got != `{"items":{}}` {
		t.Errorf("unknown: %s", got)
	}
	rw.engines["b"].runs = []map[string]any{run("b1", 1)}
	if got := ask(runsEntity); got != fmt.Sprintf(both, true, true) {
		t.Errorf("found, one down: %s", got)
	}
	// A slow one is not waited for.
	rw.engines["a"].set(func(e *fakeEngine) { e.status, e.delay = 0, 10*time.Second })
	rw.s.presenceTimeout = 100 * time.Millisecond
	start := time.Now()
	ask(runsEntity)
	if time.Since(start) > 3*time.Second {
		t.Errorf("waited %v", time.Since(start))
	}
	// An engine without runs, and an entity the runs match leaves out.
	rw.engines["a"].set(func(e *fakeEngine) { e.delay, e.status = 0, 404 })
	rw.engines["b"].set(func(e *fakeEngine) { e.status = 404 })
	if got := ask(runsEntity); got != fmt.Sprintf(both, false, false) {
		t.Errorf("none have runs: %s", got)
	}
	if got := ask("library:default/lib"); got != `{"items":{}}` {
		t.Errorf("not matched: %s", got)
	}
}

func TestRunsMatchConfig(t *testing.T) {
	rw := newRunsWorld(t, "a")
	rw.engines["a"].runs = []map[string]any{run("a1", 1)}
	const path = "/_kigumi/cap/catalog-entity-ui.v1/"
	if rec := rw.call("GET", path+"extensions", "", ""); !strings.Contains(rec.Body.String(), `"kinds":["component","workflow"]`) ||
		!strings.Contains(rec.Body.String(), `"element":"workflows-runs-tab"`) || !strings.Contains(rec.Body.String(), `"element":"workflows-runs-card"`) {
		t.Errorf("default: %s", rec.Body)
	}
	if err := rw.s.applyConfig([]byte(`{"runs": {"match": {"kinds": ["api"]}}}`)); err != nil {
		t.Fatal(err)
	}
	rec := rw.call("GET", path+"extensions", "", "")
	if strings.Contains(rec.Body.String(), `"component"`) || !strings.Contains(rec.Body.String(), `"kinds":["api"]`) {
		t.Errorf("configured: %s", rec.Body)
	}
	if rec := rw.call("GET", path+"presence?entity=api:default/lib", "", ""); !strings.Contains(rec.Body.String(), `"runs":{"present":true}`) {
		t.Errorf("%s", rec.Body)
	}
	if rec := rw.call("GET", path+"presence?entity="+runsEntity, "", ""); strings.Contains(rec.Body.String(), "runs") {
		t.Errorf("an entity not matched: %s", rec.Body)
	}
	for bad, want := range map[string]string{
		`{"runs": {}}`:                                                         "runs: a match is required",
		`{"runs": {"match": {"not": [{}]}}}`:                                   "runs.match.not[0]",
		`{"runs": {"match": {}, "nope": 1}}`:                                   "nope",
		`{"runs": {"match": {"kinds": ["a"]}, "x": 1}}`:                        "x",
		`{"runs": {"match": {"kinds": ["policy"]}}}`:                           `runs.match.kinds[0]: "policy" is not a built-in kind`,
		`{"entityTab": {"match": {"not": [{"kinds": ["component.kigumi"]}]}}}`: "entityTab.match.not[0].kinds[0]: a built-in kind is written without its group",
	} {
		if err := rw.s.applyConfig([]byte(bad)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", bad, err)
		}
	}
	// A match with not goes only to a catalog that applies it, and the other
	// extensions are left alone.
	rw.s.applyConfig([]byte(`{"entityTab": {"match": {"kinds": ["component"]}}, "runs": {"match": {"kinds": ["component"], "not": [{"types": ["library"]}]}}}`))
	rec = rw.call("GET", path+"extensions", "", "")
	if strings.Contains(rec.Body.String(), "workflows-runs") || !strings.Contains(rec.Body.String(), "workflows-tab") {
		t.Errorf("without not: %s", rec.Body)
	}
}

// startRun's answer links to the run's page here, on the entity it was started
// for, when the engine shows it there; else on the Workflow; else it is the
// engine's.
func TestStartLinksToRunPage(t *testing.T) {
	rw := newRunsWorld(t, "workflow-dagu")
	e := rw.engines["workflow-dagu"]
	started := `{"id": "run-1", "href": "https://dagu.example.com/x", "external": true, "runId": "dag~run-1"}`
	visible := map[string]bool{}
	e.other = func(w http.ResponseWriter, r *http.Request, rest string) {
		switch {
		case rest == "/workflows/default/new-service/runs" && r.Method == "POST":
			w.WriteHeader(201)
			io.WriteString(w, started)
		case rest == "/runs/dag~run-1":
			if !visible[r.URL.Query().Get("entity")] {
				http.NotFound(w, r)
				return
			}
			io.WriteString(w, `{"id": "dag~run-1"}`)
		default:
			http.NotFound(w, r)
		}
	}
	start := func(entity string) map[string]any {
		t.Helper()
		body := `{"id": "run-1", "values": {}}`
		if entity != "" {
			body = `{"id": "run-1", "values": {}, "entity": "` + entity + `"}`
		}
		rec := rw.call("POST", apiPath+"/default/new-service/runs", body, "application/json")
		if rec.Code != 201 {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		var ans map[string]any
		json.Unmarshal(rec.Body.Bytes(), &ans)
		return ans
	}
	const engineHref = "https://dagu.example.com/x"
	const onWorkflow = "/catalog/workflow/default/new-service/-/workflows/runs#run=workflow-dagu/dag~run-1"
	const onEntity = "/catalog/component/default/receipts/-/workflows/runs#run=workflow-dagu/dag~run-1"

	// Nothing shows the run: the engine's link.
	if ans := start(runsEntity); ans["href"] != engineHref || ans["external"] != true {
		t.Errorf("not visible: %v", ans)
	}
	visible["workflow:default/new-service"] = true
	if ans := start(""); ans["href"] != onWorkflow || ans["external"] != false || ans["runId"] != "dag~run-1" {
		t.Errorf("workflow: %v", ans)
	}
	// Started for an entity that does not show it: the Workflow does.
	if ans := start(runsEntity); ans["href"] != onWorkflow {
		t.Errorf("entity without the run: %v", ans)
	}
	visible[runsEntity] = true
	if ans := start(runsEntity); ans["href"] != onEntity || ans["external"] != false {
		t.Errorf("entity: %v", ans)
	}
	// An entity the runs tab is not on does not get the link.
	visible["library:default/lib"] = true
	if ans := start("library:default/lib"); ans["href"] != onWorkflow {
		t.Errorf("no tab there: %v", ans)
	}
	// No catalog page to link to.
	rw.catalogMount = ""
	if ans := start(""); ans["href"] != engineHref {
		t.Errorf("no catalog: %v", ans)
	}
	rw.catalogMount = "/catalog"
	// An engine that gives no runId has no page here.
	started = `{"id": "run-1", "href": "https://dagu.example.com/x", "external": true}`
	if ans := start(""); ans["href"] != engineHref || ans["runId"] != nil {
		t.Errorf("no runId: %v", ans)
	}
	started = `{"id": "run-1", "href": "/x", "external": false, "runId": "bad id"}`
	if ans := start(""); ans["href"] != "/x" || ans["runId"] != nil {
		t.Errorf("bad runId: %v", ans)
	}
}

// The runs tab's badge: how many of the entity's latest runs are going, in
// every engine, else that the latest failed, else none.
func TestRunsBadge(t *testing.T) {
	rw := newRunsWorld(t, "a", "b")
	const path = "/_kigumi/cap/badge.v1/badges"
	ask := func(q string) string {
		rec := rw.call("GET", path+q, "", "")
		if rec.Code != 200 {
			t.Fatalf("%s: %d %s", q, rec.Code, rec.Body)
		}
		return strings.TrimSpace(rec.Body.String())
	}
	with := func(r map[string]any, status string) map[string]any { r["status"] = status; return r }
	if got := ask(""); got != `{"items":{}}` {
		t.Errorf("no global badges: %s", got)
	}
	if got := ask("?entity=" + runsEntity); got != `{"items":{}}` {
		t.Errorf("no runs: %s", got)
	}
	rw.engines["a"].runs = []map[string]any{with(run("a1", 5), "running"), run("a2", 1)}
	rw.engines["b"].runs = []map[string]any{with(run("b1", 4), "queued"), with(run("b2", 3), "failed")}
	if got := ask("?entity=" + runsEntity); got != `{"items":{"runs":{"count":2,"icon":"rocket","label":"2 runs in progress","subject":"Workflow runs","tone":"info"}}}` {
		t.Errorf("going: %s", got)
	}
	if asked := rw.engines["b"].asked; !strings.Contains(asked[len(asked)-1], "limit=20") {
		t.Errorf("not asked for the latest 20: %v", asked)
	}
	rw.engines["a"].runs = []map[string]any{run("a1", 1)}
	rw.engines["b"].runs = []map[string]any{with(run("b2", 3), "failed")}
	if got := ask("?entity=" + runsEntity); got != `{"items":{"runs":{"icon":"rocket","label":"The latest run failed","subject":"Workflow runs","text":"Failed","tone":"danger"}}}` {
		t.Errorf("failed: %s", got)
	}
	rw.engines["a"].runs = []map[string]any{run("a1", 9)}
	if got := ask("?entity=" + runsEntity); got != `{"items":{}}` {
		t.Errorf("a later success: %s", got)
	}
	if got := ask("?entity=library:default/lib"); got != `{"items":{}}` {
		t.Errorf("not matched: %s", got)
	}
	if rec := rw.call("GET", path+"?entity=bad", "", ""); rec.Code != 400 {
		t.Errorf("bad entity: %d", rec.Code)
	}
}

// Runs waiting for a person: listed apart with status, decided through
// their engine, and counted first by the badge, only where the user can
// decide.
func TestRunWaits(t *testing.T) {
	rw := newRunsWorld(t, "a")
	waiting := run("a2", 2)
	waiting["status"], waiting["waits"] = "waiting", []map[string]any{{"step": "plan", "decisions": []string{"approve", "reject"}, "canDecide": true, "prompt": "Apply?"}}
	rw.engines["a"].runs = []map[string]any{run("a1", 1), waiting}
	rec := rw.call("GET", runsPath+"?entity="+runsEntity+"&status=waiting", "", "")
	var ans struct{ Items []map[string]any }
	json.Unmarshal(rec.Body.Bytes(), &ans)
	// The fake engine doesn't filter: the plugin filters again.
	if rec.Code != 200 || len(ans.Items) != 1 || ans.Items[0]["id"] != "a2" || ans.Items[0]["waits"] == nil {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if asked := rw.engines["a"].asked; !strings.Contains(asked[len(asked)-1], "status=waiting") {
		t.Errorf("the engine wasn't asked for waiting runs: %v", asked)
	}
	if rec := rw.call("GET", runsPath+"?entity="+runsEntity+"&status=paused", "", ""); rec.Code != 400 || !strings.Contains(rec.Body.String(), "bad_status") {
		t.Errorf("bad status: %d %s", rec.Code, rec.Body)
	}
	var sent, path string
	rw.engines["a"].other = func(w http.ResponseWriter, r *http.Request, rest string) {
		b, _ := io.ReadAll(r.Body)
		sent, path = string(b), r.Method+" "+rest
		w.Write([]byte(`{"id": "a2", "status": "running", "title": "T", "actions": []}`))
	}
	body := `{"entity": "` + runsEntity + `", "decision": "approve", "inputs": {"ticket": "CHG-1"}}`
	if rec := rw.call("POST", runsPath+"/a/a2/waits/plan", body, "application/json"); rec.Code != 200 || sent != body || path != "POST /runs/a2/waits/plan" ||
		!strings.Contains(rec.Body.String(), `"engine":"a"`) {
		t.Errorf("%d %s, sent %s to %s", rec.Code, rec.Body, sent, path)
	}
	if rec := rw.call("POST", runsPath+"/a/a2/waits/plan", body, "text/plain"); rec.Code != 415 {
		t.Errorf("not JSON: %d", rec.Code)
	}
	if rec := rw.call("POST", runsPath+"/a/a2/waits/"+strings.Repeat("x", 300), body, "application/json"); rec.Code != 400 {
		t.Errorf("bad step: %d", rec.Code)
	}
	badge := func() string {
		return strings.TrimSpace(rw.call("GET", "/_kigumi/cap/badge.v1/badges?entity="+runsEntity, "", "").Body.String())
	}
	if got := badge(); got != `{"items":{"runs":{"count":1,"icon":"rocket","label":"1 run waiting for your approval","subject":"Workflow runs","tone":"warning"}}}` {
		t.Errorf("badge: %s", got)
	}
	waiting["waits"] = []map[string]any{{"step": "plan", "decisions": []string{"approve"}, "canDecide": false}}
	if got := badge(); got != `{"items":{"runs":{"count":1,"icon":"rocket","label":"1 run in progress","subject":"Workflow runs","tone":"info"}}}` {
		t.Errorf("badge without the permission: %s", got)
	}
}
