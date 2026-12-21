package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

func parseTrigger(t *testing.T, raw string) *catalogspec.Trigger {
	t.Helper()
	var spec map[string]any
	if err := json.Unmarshal([]byte(`{"triggers": [`+raw+`]}`), &spec); err != nil {
		t.Fatal(err)
	}
	ts, probs := catalogspec.ParseTriggers(spec)
	if len(ts) != 1 {
		t.Fatalf("%s: %v", raw, probs)
	}
	return &ts[0]
}

func TestMatch(t *testing.T) {
	push := `{"name": "p", "serviceAccount": "ci", "repository": {"ref": "acme", "push": {"branches": {"include": ["main", "release/*"]}, "paths": {"include": ["services/**"], "exclude": ["**/*.md"]}}}}`
	pr := `{"name": "p", "serviceAccount": "ci", "repository": {"ref": "acme", "pullRequest": {"branches": {"include": ["main"]}}}}`
	files := func(paths ...string) string {
		var fs []string
		for _, p := range paths {
			fs = append(fs, `{"path": "`+p+`", "change": "modified"}`)
		}
		return `"files": [` + strings.Join(fs, ",") + `], "filesComplete": true`
	}
	for _, c := range []struct {
		name, trigger, typ, change, reason string
		files                              []string
	}{
		{"push matches", push, eventPush, `{"ref": "refs/heads/main", ` + files("services/a/x.go", "README.md") + `}`, reasonStarted, []string{"services/a/x.go"}},
		{"release branch", push, eventPush, `{"ref": "refs/heads/release/1", ` + files("services/a/x.go") + `}`, reasonStarted, []string{"services/a/x.go"}},
		{"other branch", push, eventPush, `{"ref": "refs/heads/dev", ` + files("services/a/x.go") + `}`, reasonBranch, nil},
		{"docs only", push, eventPush, `{"ref": "refs/heads/main", ` + files("services/a/README.md", "docs/x") + `}`, reasonPaths, nil},
		{"renamed into", push, eventPush, `{"ref": "refs/heads/main", "files": [{"path": "old/x.go", "oldPath": "services/x.go", "change": "renamed"}], "filesComplete": true}`, reasonStarted, []string{"services/x.go"}},
		{"deleted", push, eventPush, `{"ref": "refs/heads/main", "deleted": true}`, reasonDeleted, nil},
		{"skip marker", push, eventPush, `{"ref": "refs/heads/main", "skip": {"markers": ["[skip ci]"]}, ` + files("services/x") + `}`, reasonSkipMarker, nil},
		{"own markers only", strings.Replace(push, `"push"`, `"skipMarkers": {"markers": ["[no build]"]}, "push"`, 1), eventPush, `{"ref": "refs/heads/main", "skip": {"markers": ["[skip ci]"]}, ` + files("services/x") + `}`, reasonStarted, []string{"services/x"}},
		{"unknown paths run", push, eventPush, `{"ref": "refs/heads/main", "filesComplete": false}`, reasonStarted, nil},
		{"unknown paths skip", strings.Replace(push, `"push"`, `"onUnknownPaths": "skip", "push"`, 1), eventPush, `{"ref": "refs/heads/main", "filesComplete": false}`, reasonUnknownPaths, nil},
		{"push trigger, a tag", push, eventTag, `{"ref": "refs/tags/v1"}`, reasonNotListening, nil},
		{"no paths, no files", strings.Replace(pr, `"pullRequest": {`, `"push": {}, "pullRequest": {`, 1), eventPush, `{"ref": "refs/heads/x", "created": true, "filesComplete": true}`, reasonStarted, nil},
		{"pull request", pr, eventPullRequest, `{"ref": "refs/heads/main", "pullRequest": {"number": 3, "action": "opened"}, ` + files("a") + `}`, reasonStarted, []string{"a"}},
		{"closed", pr, eventPullRequest, `{"ref": "refs/heads/main", "pullRequest": {"number": 3, "action": "closed"}, ` + files("a") + `}`, reasonAction, nil},
		{"draft", pr, eventPullRequest, `{"ref": "refs/heads/main", "pullRequest": {"number": 3, "action": "opened", "draft": true}, ` + files("a") + `}`, reasonDraft, nil},
		{"fork", pr, eventPullRequest, `{"ref": "refs/heads/main", "pullRequest": {"number": 3, "action": "opened", "fork": true}, ` + files("a") + `}`, reasonFork, nil},
		{"fork to approve", strings.Replace(pr, `"pullRequest": {`, `"pullRequest": {"forks": "approve", `, 1), eventPullRequest, `{"ref": "refs/heads/main", "pullRequest": {"number": 3, "action": "opened", "fork": true}, ` + files("a") + `}`, reasonForkApproval, nil},
		{"into another branch", pr, eventPullRequest, `{"ref": "refs/heads/dev", "pullRequest": {"number": 3, "action": "opened"}, ` + files("a") + `}`, reasonBranch, nil},
		{"tag", `{"name": "t", "serviceAccount": "ci", "repository": {"ref": "acme", "tag": {"tags": {"include": ["v*"]}}}}`, eventTag, `{"ref": "refs/tags/v1.2"}`, reasonStarted, nil},
		{"other tag", `{"name": "t", "serviceAccount": "ci", "repository": {"ref": "acme", "tag": {"tags": {"include": ["v*"]}}}}`, eventTag, `{"ref": "refs/tags/nightly"}`, reasonTag, nil},
	} {
		var ch change
		if err := json.Unmarshal([]byte(c.change), &ch); err != nil {
			t.Fatal(c.name, err)
		}
		reason, files, _ := match(parseTrigger(t, c.trigger), c.typ, &ch)
		if reason != c.reason || !slices.Equal(files, c.files) {
			t.Errorf("%s: %s %v, want %s %v", c.name, reason, files, c.reason, c.files)
		}
	}
}

// The README lists every reason, in order.
func TestReasonsDocumented(t *testing.T) {
	b, _ := os.ReadFile("README.md")
	s := string(b)
	i, j := strings.Index(s, "<!-- reasons:"), strings.Index(s, "<!-- /reasons -->")
	var got []string
	for _, line := range strings.Split(s[i:j], "\n") {
		if strings.HasPrefix(line, "| `") {
			cells := strings.Split(line, "|")
			reason := strings.Trim(strings.TrimSpace(cells[1]), "`")
			got = append(got, reason)
			if res := strings.TrimSpace(cells[2]); res != resultOf(reason) {
				t.Errorf("%s: README says %s, the plugin %s", reason, res, resultOf(reason))
			}
		}
	}
	if !slices.Equal(got, reasons) {
		t.Errorf("README reasons %v, want %v", got, reasons)
	}
}

// trigWorld is core, the catalog, the scm plugin and an engine, faked.
type trigWorld struct {
	t  *testing.T
	s  *server
	ev *evaluator

	mu       sync.Mutex
	events   []string // the scm log, JSON
	gone     bool     // the cursor is older than the log keeps
	workflow string   // the Workflow, JSON
	// accounts: sub → owner; notAssumable are refused (403).
	accounts     map[string]string
	notAssumable []string
	assumed      []string // sub for, each time
	lookups      []string // the paths of each lookup, joined
	lookupItems  string   // its entities, JSON
	readableRepo bool
	startCodes   []int // the engine's answers to starts, in turn; then 201
	starts       []map[string]any
	startedAs    []string
}

const triggeredWorkflow = `{"kind": "Workflow", "metadata": {"name": "build", "namespace": "default"},
 "relations": [{"type": "ownedBy", "targetRef": "group:default/dev"}],
 "spec": {"engine": "workflow-dagu", "workflow": "build", "targets": [{"kinds": ["component"]}], "triggers": [%s]}}`

func newTrigWorld(t *testing.T, triggers string) *trigWorld {
	tw := &trigWorld{t: t, workflow: fmt.Sprintf(triggeredWorkflow, triggers), accounts: map[string]string{"serviceaccount:default/ci": "group:default/dev"},
		readableRepo: true}
	core := httptest.NewServer(http.HandlerFunc(tw.serve))
	t.Cleanup(core.Close)
	tw.s = newServer(testToken)
	tw.s.core = core.URL
	ev, err := newEvaluator(tw.s, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ev.retries = []time.Duration{time.Millisecond, time.Millisecond}
	tw.s.evaluator, tw.ev = ev, ev
	return tw
}

func (tw *trigWorld) serve(w http.ResponseWriter, r *http.Request) {
	tw.mu.Lock()
	defer tw.mu.Unlock()
	id := r.Header.Get("X-Kigumi-Identity")
	switch {
	case r.URL.Path == scmEventsPath:
		if id != "" {
			tw.t.Errorf("scm events read as %q", id)
		}
		if tw.gone {
			w.WriteHeader(http.StatusGone)
			return
		}
		from, _ := strconv.Atoi(r.URL.Query().Get("cursor"))
		to := min(len(tw.events), from+2) // two a page
		fmt.Fprintf(w, `{"items": [%s], "nextCursor": "%d"}`, strings.Join(tw.events[from:to], ","), to)
	case r.URL.Path == "/_kigumi/cap/catalog.v1/entities" && r.URL.Query().Get("kind") == "workflow":
		fmt.Fprintf(w, `{"items": [%s], "total": 1, "complete": true}`, tw.workflow)
	case r.URL.Path == "/_kigumi/service-identities":
		var in struct{ Sub, For string }
		json.NewDecoder(r.Body).Decode(&in)
		tw.assumed = append(tw.assumed, in.Sub+" "+in.For)
		owner, ok := tw.accounts[in.Sub]
		switch {
		case slices.Contains(tw.notAssumable, in.Sub):
			w.WriteHeader(http.StatusForbidden)
		case !ok:
			w.WriteHeader(http.StatusNotFound)
		default:
			fmt.Fprintf(w, `{"identity": "as-%s", "expiresAt": %q, "account": {"sub": %q, "owner": %q, "groups": []}}`,
				strings.TrimPrefix(in.Sub, "serviceaccount:default/"), time.Now().Add(5*time.Minute).UTC().Format(time.RFC3339), in.Sub, owner)
		}
	case r.URL.Path == "/_kigumi/cap/catalog.v1/repositories/lookup":
		var in struct{ Paths []string }
		json.NewDecoder(r.Body).Decode(&in)
		tw.lookups = append(tw.lookups, id+": "+strings.Join(in.Paths, ","))
		fmt.Fprintf(w, `{"identity": "github.com/acme/platform", "repositories": [], "entities": [%s], "complete": true}`, tw.lookupItems)
	case r.URL.Path == "/_kigumi/cap/catalog.v1/entities/repository/default/acme":
		if !tw.readableRepo || id != "as-ci" {
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"error": {"code": "not_found", "message": "no"}}`))
			return
		}
		w.Write([]byte(`{"kind": "Repository", "metadata": {"name": "acme", "namespace": "default"}, "spec": {}}`))
	case r.URL.Path == "/_kigumi/cap/workflow.v1@workflow-dagu/workflows/default/build":
		w.Write([]byte(`{"fields": [{"name": "BRANCH", "type": "string"}, {"name": "PR", "type": "integer"}, {"name": "SERVICE", "type": "string"}], "canStart": true}`))
	case r.URL.Path == "/_kigumi/cap/workflow.v1@workflow-dagu/workflows/default/build/runs" && r.Method == http.MethodPost:
		var b map[string]any
		json.NewDecoder(r.Body).Decode(&b)
		code := http.StatusCreated
		if len(tw.startCodes) > 0 {
			code, tw.startCodes = tw.startCodes[0], tw.startCodes[1:]
		}
		w.WriteHeader(code)
		if code != http.StatusCreated {
			fmt.Fprintf(w, `{"error": {"code": "x", "message": "engine said %d"}}`, code)
			return
		}
		tw.starts = append(tw.starts, b)
		tw.startedAs = append(tw.startedAs, id)
		w.Write([]byte(`{"id": "r"}`))
	default:
		tw.t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		http.NotFound(w, r)
	}
}

func (tw *trigWorld) push(typ, data string) {
	tw.mu.Lock()
	defer tw.mu.Unlock()
	n := len(tw.events) + 1
	tw.events = append(tw.events, fmt.Sprintf(`{"id": "ev-%d", "type": %q, "time": %q, "subject": "github.com/acme/platform", "data": %s}`,
		n, typ, time.Now().UTC().Format(time.RFC3339), data))
}

func (tw *trigWorld) decisions() []decision {
	items, _ := tw.ev.log.list("workflow:default/build", 0, 200)
	slices.Reverse(items)
	return items
}

const mainPush = `{"host": "github", "url": "https://github.com/acme/platform", "repositories": ["repository:default/acme"], "ref": "refs/heads/main",
 "after": "abc123", "before": "000111", "actor": {"login": "octo"}, "deliveryId": "d", "files": [{"path": "services/pay/x.go", "change": "modified"}, {"path": "services/bill/y.go", "change": "modified"}, {"path": "docs/z.md", "change": "modified"}], "filesComplete": true}`

const buildOnMain = `{"name": "build-on-main", "serviceAccount": "ci", "repository": {"ref": "acme", "push": {"branches": {"include": ["main"]}}},
 "with": {"BRANCH": "{trigger.ref}", "PR": "7", "SERVICE": "{name}"}}`

// The first read begins after the newest change; a change after it starts
// a run as the trigger's account, which is assumed for the Workflow, once,
// however often it is read.
func TestTriggerStartsRun(t *testing.T) {
	tw := newTrigWorld(t, buildOnMain+`, {"name": "dev", "serviceAccount": "ci", "repository": {"ref": "acme", "push": {"branches": {"include": ["dev"]}}}}`)
	ctx := context.Background()
	tw.push(eventPush, mainPush) // from before triggers were on
	tw.push(eventPush, mainPush)
	tw.push(eventPush, mainPush)
	tw.ev.catchUp(ctx)
	if len(tw.starts) != 0 || tw.ev.cursor != "3" {
		t.Fatalf("old changes started %d runs; cursor %q", len(tw.starts), tw.ev.cursor)
	}
	tw.push(eventPush, mainPush)
	tw.push(eventPush, strings.Replace(mainPush, `"repository:default/acme"`, `"repository:default/other"`, 1))
	tw.ev.catchUp(ctx)
	if len(tw.starts) != 1 {
		t.Fatalf("%d runs started: %v", len(tw.starts), tw.starts)
	}
	b := tw.starts[0]
	data := b["triggerData"].(map[string]any)
	values, _ := json.Marshal(b["values"])
	if tw.startedAs[0] != "as-ci" || b["trigger"] != "build-on-main" || b["cause"] != "ev-4" || b["entity"] != nil ||
		data["ref"] != "main" || data["sha"] != "abc123" || data["repository"] != "repository:default/acme" || data["actor"] != "octo" ||
		data["filesMatchedTotal"] != 3.0 || string(values) != `{"BRANCH":"main","PR":7}` || !strings.HasPrefix(b["id"].(string), "trg-") {
		t.Errorf("as %s: %v values %s", tw.startedAs[0], b, values)
	}
	if tw.assumed[0] != "serviceaccount:default/ci workflow:default/build" {
		t.Errorf("assumed %v", tw.assumed)
	}
	ds := tw.decisions()
	if len(ds) != 2 || ds[0].Reason != reasonStarted || ds[0].Run != b["id"] || ds[0].Result != resultStarted || ds[1].Trigger != "dev" || ds[1].Reason != reasonBranch {
		t.Errorf("decisions %+v", ds)
	}
	// The cursor is kept: a new evaluator goes on from it; read again from
	// before, the run's id is the same.
	if got, _ := os.ReadFile(filepath.Join(tw.ev.dir, cursorFile)); string(got) != "5" {
		t.Errorf("cursor file %q", got)
	}
	tw.ev.setCursor("3")
	tw.ev.catchUp(ctx)
	if len(tw.starts) != 2 || tw.starts[1]["id"] != b["id"] {
		t.Errorf("read again: %v", tw.starts)
	}
	again, err := newEvaluator(tw.s, tw.ev.dir)
	if err != nil || again.cursor != "5" || len(again.log.all) != len(tw.ev.log.all) {
		t.Errorf("reopened: %q, %d decisions, %v", again.cursor, len(again.log.all), err)
	}
}

// matchedEntities starts a run for each entity the Workflow targets whose
// folder holds a matched file, asked as the account; over fanOut.max, none.
func TestTriggerMatchedEntities(t *testing.T) {
	tw := newTrigWorld(t, `{"name": "svc", "serviceAccount": "ci", "target": "matchedEntities", "fanOut": {"max": 2},
	 "repository": {"ref": "acme", "push": {"paths": {"include": ["services/**"]}}}, "with": {"SERVICE": "{name}", "BRANCH": "{trigger.ref|uppercase}"}}`)
	tw.lookupItems = `{"entity": {"kind": "Component", "metadata": {"name": "pay", "namespace": "default"}}, "repository": "repository:default/acme", "path": "services/pay"},
	 {"entity": {"kind": "Component", "metadata": {"name": "bill"}}, "repository": "repository:default/acme", "path": "services/bill"},
	 {"entity": {"kind": "API", "metadata": {"name": "pay-api", "namespace": "default"}}, "repository": "repository:default/acme", "path": "services/pay/api"},
	 {"entity": {"kind": "Component", "metadata": {"name": "elsewhere", "namespace": "default"}}, "repository": "repository:default/other", "path": "services"}`
	ctx := context.Background()
	tw.ev.setCursor("0")
	tw.push(eventPush, mainPush)
	tw.ev.catchUp(ctx)
	if len(tw.lookups) != 1 || tw.lookups[0] != "as-ci: services/pay/x.go,services/bill/y.go" {
		t.Errorf("lookups %v", tw.lookups)
	}
	var got []string
	for _, b := range tw.starts {
		v := b["values"].(map[string]any)
		got = append(got, fmt.Sprint(b["entity"], " ", v["SERVICE"], " ", v["BRANCH"]))
	}
	if !slices.Equal(got, []string{"component:default/pay pay MAIN", "component:default/bill bill MAIN"}) || tw.starts[0]["id"] == tw.starts[1]["id"] {
		t.Errorf("runs %v", got)
	}
	tw.lookupItems += `, {"entity": {"kind": "Component", "metadata": {"name": "third", "namespace": "default"}}, "repository": "repository:default/acme", "path": "services/third"}`
	tw.push(eventPush, mainPush)
	tw.ev.catchUp(ctx)
	ds := tw.decisions()
	if len(tw.starts) != 2 || ds[len(ds)-1].Reason != reasonFanOut || ds[len(ds)-1].Result != resultFailed {
		t.Errorf("over fanOut: %d runs, %+v", len(tw.starts), ds[len(ds)-1])
	}
	if c := triggersCondition(tw.ev.problemsOf("workflow:default/build")); c.Status != "False" || !strings.Contains(c.Message, "fanOut.max 2") {
		t.Errorf("condition %+v", c)
	}
}

func (e *evaluator) problemsOf(ref string) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return maps2str(e.problems[ref])
}

// A run starts only as an account the plugin may assume and that the
// Workflow's owner owns; the engine's refusal is kept, and the engine away
// is tried again.
func TestTriggerAccount(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		setup  func(*trigWorld)
		reason string
		runs   int
	}{
		"not assumable":         {func(tw *trigWorld) { tw.notAssumable = []string{"serviceaccount:default/ci"} }, reasonAccount, 0},
		"no account":            {func(tw *trigWorld) { delete(tw.accounts, "serviceaccount:default/ci") }, reasonAccount, 0},
		"another team's":        {func(tw *trigWorld) { tw.accounts["serviceaccount:default/ci"] = "group:default/ops" }, reasonAccount, 0},
		"repository unreadable": {func(tw *trigWorld) { tw.readableRepo = false }, reasonRepository, 0},
		"denied":                {func(tw *trigWorld) { tw.startCodes = []int{http.StatusForbidden} }, reasonDenied, 0},
		"engine back":           {func(tw *trigWorld) { tw.startCodes = []int{http.StatusServiceUnavailable, http.StatusBadGateway} }, reasonStarted, 1},
		"engine away":           {func(tw *trigWorld) { tw.startCodes = []int{503, 503, 503} }, reasonStartFailed, 0},
		"suspended": {func(tw *trigWorld) {
			tw.workflow = strings.Replace(tw.workflow, `"engine":`, `"suspend": {"enabled": true}, "engine":`, 1)
		}, reasonSuspended, 0},
	} {
		tw := newTrigWorld(t, buildOnMain)
		c.setup(tw)
		tw.ev.setCursor("0")
		tw.push(eventPush, mainPush)
		tw.ev.catchUp(ctx)
		ds := tw.decisions()
		if len(ds) != 1 || ds[0].Reason != c.reason || len(tw.starts) != c.runs {
			t.Errorf("%s: %d runs, %+v", name, len(tw.starts), ds)
		}
	}
}

// Changes the scm plugin no longer keeps are counted as missed, and the
// read goes on from the newest.
func TestTriggerEventsMissed(t *testing.T) {
	tw := newTrigWorld(t, buildOnMain)
	tw.ev.setCursor("5")
	tw.gone = true
	tw.ev.catchUp(context.Background())
	if c, _ := tw.s.health.Get(condTriggers); c.Status != "False" || c.Reason != "EventsMissed" || tw.ev.cursor != "" {
		t.Errorf("condition %+v, cursor %q", c, tw.ev.cursor)
	}
	tw.push(eventPush, mainPush) // kept from before: starts nothing
	tw.gone = false
	tw.ev.catchUp(context.Background())
	if c, _ := tw.s.health.Get(condTriggers); c.Status != "True" || tw.ev.cursor != "1" || len(tw.starts) != 0 {
		t.Errorf("condition %+v, cursor %q", c, tw.ev.cursor)
	}
	if !strings.Contains(scrape(t, tw.s), "workflows_trigger_events_missed_total 1") {
		t.Error("missed not counted")
	}
}

func scrape(t *testing.T, s *server) string {
	rec := httptest.NewRecorder()
	s.metrics.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/_kigumi/metrics", nil))
	return rec.Body.String()
}

// A Workflow's trigger activity, for whoever may read it, page by page.
func TestTriggerActivity(t *testing.T) {
	wd := newWorld(t)
	path := apiPath + "/default/new-service/triggers/activity"
	if rec := wd.call("GET", path, "", ""); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("no evaluator: %d", rec.Code)
	}
	ev, err := newEvaluator(wd.s, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	wd.s.evaluator = ev
	for i := range 3 {
		ev.log.add(decision{Time: time.Now().UTC(), Workflow: "workflow:default/new-service", Trigger: "t", Event: "ev-" + strconv.Itoa(i), Type: "push", Ref: "main", Result: resultSkipped, Reason: reasonBranch})
	}
	ev.log.add(decision{Time: time.Now().UTC(), Workflow: "workflow:default/other", Trigger: "t", Event: "x", Type: "push", Ref: "main", Result: resultSkipped, Reason: reasonBranch})
	rec := wd.call("GET", path+"?limit=2", "", "")
	var ans struct {
		Items      []decision
		NextCursor string
	}
	json.Unmarshal(rec.Body.Bytes(), &ans)
	if rec.Code != 200 || len(ans.Items) != 2 || ans.Items[0].Event != "ev-2" || ans.NextCursor == "" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	rec = wd.call("GET", path+"?limit=2&cursor="+ans.NextCursor, "", "")
	ans.NextCursor = ""
	json.Unmarshal(rec.Body.Bytes(), &ans)
	if len(ans.Items) != 1 || ans.Items[0].Event != "ev-0" || ans.NextCursor != "" {
		t.Errorf("second page %s", rec.Body)
	}
	for _, q := range []string{"?limit=0", "?cursor=x"} {
		if rec := wd.call("GET", path+q, "", ""); rec.Code != 400 {
			t.Errorf("%s: %d", q, rec.Code)
		}
	}
	if rec := wd.call("GET", apiPath+"/default/nope/triggers/activity", "", ""); rec.Code != 404 {
		t.Errorf("no such workflow: %d", rec.Code)
	}
}

// Decisions older than a week are dropped when the log is read again.
func TestDecisionsKeptAWeek(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	l, err := openDecisionLog(dir, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	l.add(decision{Time: now.Add(-8 * 24 * time.Hour), Workflow: "w", Event: "old"})
	l.add(decision{Time: now, Workflow: "w", Event: "new"})
	l, err = openDecisionLog(dir, func() time.Time { return now })
	if items, _ := l.list("w", 0, 10); err != nil || len(items) != 1 || items[0].Event != "new" || items[0].Seq != 2 {
		t.Errorf("%+v %v", items, err)
	}
	if fi, err := os.Stat(filepath.Join(dir, decisionsFile)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("file %v %v", fi, err)
	}
}
