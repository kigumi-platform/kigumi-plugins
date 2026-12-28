package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/audit"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/workflowruns"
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

// docs/triggers.md lists every reason, in order.
func TestReasonsDocumented(t *testing.T) {
	b, err := os.ReadFile("docs/triggers.md")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	i, j := strings.Index(s, "<!-- reasons:"), strings.Index(s, "<!-- /reasons -->")
	if i < 0 || j < i {
		t.Fatal("docs/triggers.md has no reasons table")
	}
	var got []string
	for _, line := range strings.Split(s[i:j], "\n") {
		if strings.HasPrefix(line, "| `") {
			cells := strings.Split(line, "|")
			reason := strings.Trim(strings.TrimSpace(cells[1]), "`")
			got = append(got, reason)
			if res := strings.TrimSpace(cells[2]); res != resultOf(reason) {
				t.Errorf("%s: docs/triggers.md says %s, the plugin %s", reason, res, resultOf(reason))
			}
		}
	}
	if !slices.Equal(got, reasons) {
		t.Errorf("docs/triggers.md reasons %v, want %v", got, reasons)
	}
}

// trigWorld is core, the catalog, the scm plugin and an engine, faked.
type trigWorld struct {
	t  *testing.T
	s  *server
	ev *evaluator

	mu       sync.Mutex
	events   []string // the scm log, JSON
	images   []string // the registry log, JSON; nil while no registry plugin is installed
	sent     []string // the delivery events, JSON; nil while no cdevents.v1 plugin is installed
	gone     bool     // the cursor is older than the log keeps
	listened []string // the types of each event list asked for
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
	runStatus    map[string]string // by run id; newStatus when not set
	newStatus    string            // running when not set
	seenThrough  []string          // the entity of each run read or acted on
	runList      []map[string]any  // the engine's newest runs, newest first
	engineDown   bool
	pageMost     int    // the most delivery events of a page that isn't too large; 0 is any
	stopAt       string // the delivery event whose entity's reading stops the plugin, by its entity
	stop         context.CancelFunc
	cancelCode   int // the engine's answer to cancel; 0 is done
	cancelled    []string
	statuses     []string // commit statuses reported
	mayApprove   bool
	denied       []string // permissions refused even with mayApprove
	auditDown    bool
	audited      []string
	notified     []map[string]any // notify.v1's notifications
	unreadable   []string         // the entities the caller can't read
	incomplete   bool             // the catalog hasn't read every source: no Workflows yet
}

const triggeredWorkflow = `{"kind": "Workflow", "metadata": {"name": "build", "namespace": "default"},
 "relations": [{"type": "ownedBy", "targetRef": "group:default/dev"}],
 "spec": {"engine": "workflow-dagu", "workflow": "build", "targets": [{"kinds": ["component"]}], "triggers": [%s]}}`

func newTrigWorld(t *testing.T, triggers string) *trigWorld {
	tw := &trigWorld{t: t, workflow: fmt.Sprintf(triggeredWorkflow, triggers), accounts: map[string]string{"serviceaccount:default/ci": "group:default/dev"},
		readableRepo: true, runStatus: map[string]string{}}
	core := httptest.NewServer(http.HandlerFunc(tw.serve))
	t.Cleanup(core.Close)
	tw.s = newServer(testToken, testDB(t, t.TempDir()))
	tw.s.core = core.URL
	tw.s.authz.Core = core.URL
	tw.s.audit = audit.New(core.URL, testToken)
	tw.s.baseURL = "https://kigumi.example"
	ev := leading(t, tw.s)
	ev.retries = []time.Duration{time.Millisecond, time.Millisecond}
	tw.s.evaluator, tw.ev = ev, ev
	t.Cleanup(ev.bg.Wait) // before the database closes, which was registered first
	return tw
}

// leading is an evaluator of s that has read what is kept, as the replica
// that runs the triggers.
func leading(t *testing.T, s *server) *evaluator {
	t.Helper()
	ev := newEvaluator(s)
	if err := ev.loadState(t.Context()); err != nil {
		t.Fatal(err)
	}
	ev.leading.Store(true)
	return ev
}

// approvals are those waiting.
func (tw *trigWorld) approvals() []approval {
	tw.t.Helper()
	got, err := tw.ev.approvalsOf(context.Background(), "workflow:default/build")
	if err != nil {
		tw.t.Fatal(err)
	}
	return got
}

func (tw *trigWorld) serve(w http.ResponseWriter, r *http.Request) {
	tw.mu.Lock()
	defer tw.mu.Unlock()
	id := r.Header.Get("X-Kigumi-Identity")
	switch {
	case r.URL.Path == "/_kigumi/events" && r.Method == http.MethodGet:
		// As core does: a plugin hears only the types its manifest
		// subscribes to.
		subscribed, _ := tw.s.manifest()["events"].(map[string]any)["subscribes"].([]string)
		for _, typ := range strings.Split(r.URL.Query().Get("types"), ",") {
			if typ != "" && !slices.Contains(subscribed, typ) {
				tw.t.Errorf("listens to %s, which the manifest does not subscribe to", typ)
				w.WriteHeader(http.StatusForbidden)
				return
			}
		}
		tw.listened = append(tw.listened, r.URL.Query().Get("types"))
		w.Header().Set("X-Kigumi-Events-Version", "1")
		w.Write([]byte(`{"items": []}`))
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
	case r.URL.Path == registryEventsPath:
		if tw.images == nil {
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"error": {"code": "capability_not_found", "message": "no provider of registry.v1"}}`))
			return
		}
		from, _ := strconv.Atoi(r.URL.Query().Get("cursor"))
		to := min(len(tw.images), from+2)
		fmt.Fprintf(w, `{"items": [%s], "nextCursor": "%d"}`, strings.Join(tw.images[from:to], ","), to)
	case r.URL.Path == deliveryEventsPath:
		if id != "" {
			tw.t.Errorf("delivery events read as %q", id)
		}
		if tw.sent == nil {
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"error": {"code": "capability_not_found", "message": "no provider of cdevents.v1"}}`))
			return
		}
		from, _ := strconv.Atoi(r.URL.Query().Get("cursor"))
		to := min(len(tw.sent), from+2)
		if limit, _ := strconv.Atoi(r.URL.Query().Get("limit")); tw.pageMost > 0 && limit > tw.pageMost {
			w.Write([]byte(`{"items": [], "nextCursor": "` + strings.Repeat("9", maxAnswer) + `"}`))
			return
		}
		fmt.Fprintf(w, `{"items": [%s], "nextCursor": "%d"}`, strings.Join(tw.sent[from:to], ","), to)
	case r.URL.Path == "/_kigumi/cap/catalog.v1/entities" && r.URL.Query().Get("kind") == "workflow":
		if tw.incomplete {
			w.Write([]byte(`{"items": [], "total": 0, "complete": false}`))
			return
		}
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
	case strings.HasPrefix(r.URL.Path, "/_kigumi/cap/catalog.v1/entities/component/default/"):
		name := strings.TrimPrefix(r.URL.Path, "/_kigumi/cap/catalog.v1/entities/component/default/")
		if tw.stop != nil && tw.stopAt == name {
			tw.stop()
		}
		if slices.Contains(tw.unreadable, "component:default/"+name) {
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"error": {"code": "not_found", "message": "no"}}`))
			return
		}
		fmt.Fprintf(w, `{"kind": "Component", "metadata": {"name": %q, "namespace": "default"}, "spec": {}}`, name)
	case r.URL.Path == "/_kigumi/cap/catalog.v1/entities/repository/default/acme":
		if !tw.readableRepo || id != "as-ci" {
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"error": {"code": "not_found", "message": "no"}}`))
			return
		}
		w.Write([]byte(`{"kind": "Repository", "metadata": {"name": "acme", "namespace": "default"}, "spec": {}}`))
	case strings.HasPrefix(r.URL.Path, "/_kigumi/cap/workflow.v1@workflow-dagu/workflows/") && tw.engineDown:
		w.WriteHeader(http.StatusBadGateway)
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
		// As workflow-dagu answers: the id asked for, and the run's own.
		fmt.Fprintf(w, `{"id": %q, "runId": "dag~%s"}`, b["id"], b["id"])
	case r.URL.Path == "/_kigumi/cap/workflow.v1@workflow-dagu/runs" && r.Method == http.MethodGet:
		json.NewEncoder(w).Encode(map[string]any{"items": tw.runList})
	case strings.HasPrefix(r.URL.Path, "/_kigumi/cap/workflow.v1@workflow-dagu/runs/") && strings.HasSuffix(r.URL.Path, "/actions"):
		run := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/_kigumi/cap/workflow.v1@workflow-dagu/runs/"), "/actions")
		if tw.cancelCode != 0 {
			w.WriteHeader(tw.cancelCode)
			w.Write([]byte(`{"error": {"code": "conflict", "message": "can't"}}`))
			return
		}
		// As workflow.v1 says: the entity is in the body, stop is for a run
		// that runs, cancel for a queued one.
		var b struct{ Entity, Action string }
		json.NewDecoder(r.Body).Decode(&b)
		if b.Entity == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if want := map[string]string{"running": "stop", "queued": "cancel"}[cmp.Or(tw.runStatus[run], tw.newStatus, "running")]; b.Action != want {
			w.WriteHeader(http.StatusConflict)
			return
		}
		tw.seenThrough = append(tw.seenThrough, b.Entity)
		tw.cancelled = append(tw.cancelled, run)
		w.Write([]byte(`{}`))
	case strings.HasPrefix(r.URL.Path, "/_kigumi/cap/workflow.v1@workflow-dagu/runs/"):
		run := strings.TrimPrefix(r.URL.Path, "/_kigumi/cap/workflow.v1@workflow-dagu/runs/")
		if strings.HasPrefix(run, "trg-") {
			w.WriteHeader(http.StatusNotFound) // the id asked for, not the run's
			return
		}
		if r.URL.Query().Get("entity") == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		tw.seenThrough = append(tw.seenThrough, r.URL.Query().Get("entity"))
		fmt.Fprintf(w, `{"id": %q, "status": %q}`, run, cmp.Or(tw.runStatus[run], "running"))
	case r.URL.Path == "/_kigumi/cap/scm.v1/repositories/default/acme/statuses":
		var b map[string]any
		json.NewDecoder(r.Body).Decode(&b)
		tw.statuses = append(tw.statuses, fmt.Sprint(b["state"], " ", b["context"], " ", b["sha"], " as ", id))
		w.WriteHeader(http.StatusCreated)
	case r.URL.Path == "/_kigumi/cap/catalog.v1/entities/workflow/default/build":
		w.Write([]byte(tw.workflow))
	case r.URL.Path == "/_kigumi/cap/permission.v1/authorize":
		var in struct{ Checks []map[string]any }
		json.NewDecoder(r.Body).Decode(&in)
		results := make([]map[string]bool, len(in.Checks))
		for i, c := range in.Checks {
			p, _ := c["permission"].(string)
			results[i] = map[string]bool{"allow": tw.mayApprove && !slices.Contains(tw.denied, p)}
		}
		json.NewEncoder(w).Encode(map[string]any{"results": results})
	case r.URL.Path == "/_kigumi/providers/catalog.v1":
		w.Write([]byte(`{"items": [{"name": "catalog", "mount": "/catalog", "status": "ready"}]}`))
	case r.URL.Path == "/_kigumi/cap/notify.v1/notifications" && r.Method == http.MethodPost:
		var n map[string]any
		json.NewDecoder(r.Body).Decode(&n)
		tw.notified = append(tw.notified, n)
		w.WriteHeader(http.StatusAccepted)
	case strings.HasPrefix(r.URL.Path, "/_kigumi/cap/entity-status.v1/entities/"):
		w.WriteHeader(http.StatusNoContent)
	case r.URL.Path == "/_kigumi/audit":
		var b struct{ Events []map[string]any }
		json.NewDecoder(r.Body).Decode(&b)
		if tw.auditDown {
			w.WriteHeader(http.StatusBadRequest)
			w.Write([]byte(`{"error": {"code": "bad", "message": "no"}}`))
			return
		}
		for _, e := range b.Events {
			if why := tw.auditInvalid(e); why != "" {
				// As core does: an event that isn't its declared type's is
				// refused, and the plugin's action with it.
				tw.t.Errorf("audit event %v: %s", e["type"], why)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			tw.audited = append(tw.audited, fmt.Sprint(e["type"]))
		}
		w.Write([]byte(`{}`))
	default:
		if !strings.Contains(r.URL.Path, "-gone.v1/") { // a plugin that is not installed
			tw.t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		http.NotFound(w, r)
	}
}

func (tw *trigWorld) push(typ, data string) { tw.pushAt(typ, data, time.Now()) }

// pushAt adds a change made at when to the scm log.
func (tw *trigWorld) pushAt(typ, data string, when time.Time) {
	tw.mu.Lock()
	defer tw.mu.Unlock()
	n := len(tw.events) + 1
	tw.events = append(tw.events, fmt.Sprintf(`{"id": "ev-%d", "type": %q, "time": %q, "subject": "github.com/acme/platform", "data": %s}`,
		n, typ, when.UTC().Format(time.RFC3339), data))
}

// pushImage adds a registry push to the registry log.
func (tw *trigWorld) pushImage(tag, digest string) {
	tw.mu.Lock()
	defer tw.mu.Unlock()
	n := len(tw.images) + 1
	data := fmt.Sprintf(`{"registry": "harbor", "url": "oci://harbor.example.com/acme/api", "repositories": ["repository:default/acme"], "tag": %q, "digest": %q, "actor": {"login": "robot"}, "deliveryId": "d-%d"}`, tag, digest, n)
	tw.images = append(tw.images, fmt.Sprintf(`{"id": "img-%d", "type": %q, "time": %q, "subject": "harbor.example.com/acme/api", "data": %s}`,
		n, eventImage, time.Now().UTC().Format(time.RFC3339), data))
}

func (tw *trigWorld) decisions() []decision {
	items, _, err := tw.ev.log.list(context.Background(), "workflow:default/build", 0, 1000, nil, "")
	if err != nil {
		tw.t.Fatal(err)
	}
	slices.Reverse(items)
	return items
}

const mainPush = `{"host": "github", "url": "https://github.com/acme/platform", "repositories": ["repository:default/acme"], "ref": "refs/heads/main",
 "after": "abc123", "before": "000111", "actor": {"login": "octo"}, "deliveryId": "d", "files": [{"path": "services/pay/x.go", "change": "modified"}, {"path": "services/bill/y.go", "change": "modified"}, {"path": "docs/z.md", "change": "modified"}], "filesComplete": true}`

const buildOnMain = `{"name": "build-on-main", "serviceAccount": "ci", "repository": {"ref": "acme", "push": {"branches": {"include": ["main"]}}},
 "with": {"BRANCH": "{trigger.ref}", "PR": "7", "SERVICE": "{name}"}}`

// Changes from before triggers were on start nothing; a change after starts
// a run as the trigger's account, which is assumed for the Workflow, once,
// however often it is read.
func TestTriggerStartsRun(t *testing.T) {
	tw := newTrigWorld(t, buildOnMain+`, {"name": "dev", "serviceAccount": "ci", "repository": {"ref": "acme", "push": {"branches": {"include": ["dev"]}}}}`)
	ctx := context.Background()
	before := time.Now().Add(-time.Hour) // from before triggers were on
	tw.pushAt(eventPush, mainPush, before)
	tw.pushAt(eventPush, mainPush, before)
	tw.pushAt(eventPush, mainPush, before)
	tw.ev.catchUp(ctx)
	if len(tw.starts) != 0 || tw.ev.scm.cursor != "3" {
		t.Fatalf("old changes started %d runs; cursor %q", len(tw.starts), tw.ev.scm.cursor)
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
	if len(ds) != 2 || ds[0].Reason != reasonStarted || ds[0].Run != "dag~"+b["id"].(string) || ds[0].Result != resultStarted || ds[1].Trigger != "dev" || ds[1].Reason != reasonBranch {
		t.Errorf("decisions %+v", ds)
	}
	// The cursor is kept: a new evaluator goes on from it; read again from
	// before, the run's id is the same.
	tw.ev.setCursor(tw.ev.scm, "3")
	tw.ev.catchUp(ctx)
	if len(tw.starts) != 2 || tw.starts[1]["id"] != b["id"] {
		t.Errorf("read again: %v", tw.starts)
	}
	if again := leading(t, tw.s); again.scm.cursor != "5" {
		t.Errorf("reopened: %q", again.scm.cursor)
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
	tw.ev.setCursor(tw.ev.scm, "0")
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

// settle has what waits for another try tried until nothing does.
func (tw *trigWorld) settle() {
	tw.t.Helper()
	for range 500 {
		tw.ev.retryWaiting(context.Background())
		tw.ev.releaseDue(context.Background())
		tw.ev.mu.Lock()
		left := len(tw.ev.state.Waiting) + len(tw.ev.state.Queued)
		tw.ev.mu.Unlock()
		if left == 0 {
			return
		}
		time.Sleep(time.Millisecond)
	}
	tw.t.Fatal("something still waits")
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
		"owner hidden": {func(tw *trigWorld) {
			tw.workflow = strings.Replace(tw.workflow, `"type": "ownedBy"`, `"type": "hidden"`, 1)
		}, reasonAccount, 0},
		// A closed catalog hides a ref to an entity the plugin can't read.
		"account hidden": {func(tw *trigWorld) {
			tw.workflow = strings.Replace(tw.workflow, `"serviceAccount": "ci", `, "", 1)
		}, reasonAccount, 0},
		"suspended": {func(tw *trigWorld) {
			tw.workflow = strings.Replace(tw.workflow, `"engine":`, `"suspend": {"enabled": true}, "engine":`, 1)
		}, reasonSuspended, 0},
	} {
		tw := newTrigWorld(t, buildOnMain)
		c.setup(tw)
		tw.ev.setCursor(tw.ev.scm, "0")
		tw.push(eventPush, mainPush)
		tw.ev.catchUp(ctx)
		tw.settle()
		ds := tw.decisions()
		if len(ds) != 1 || ds[0].Reason != c.reason || len(tw.starts) != c.runs {
			t.Errorf("%s: %d runs, %+v", name, len(tw.starts), ds)
		}
	}
}

// The first read is not where triggers came on: a change after the plugin
// started, read first only once the catalog has every source, starts its
// run. (A smoke run on fresh data lost its first push this way.)
func TestTriggerFirstReadLate(t *testing.T) {
	tw := newTrigWorld(t, buildOnMain)
	tw.ev.scm.since = time.Now().Add(-time.Minute) // started a minute ago, nothing read yet
	tw.pushAt(eventPush, mainPush, time.Now().Add(-time.Hour))
	tw.push(eventPush, mainPush)
	tw.ev.catchUp(context.Background())
	if len(tw.starts) != 1 || tw.starts[0]["cause"] != "ev-2" || tw.ev.scm.cursor != "2" {
		t.Fatalf("runs %v, cursor %q: want the change after the start's", tw.starts, tw.ev.scm.cursor)
	}
}

// Changes the scm plugin no longer keeps are counted as missed, and the
// read goes on from the newest.
func TestTriggerEventsMissed(t *testing.T) {
	tw := newTrigWorld(t, buildOnMain)
	tw.ev.setCursor(tw.ev.scm, "5")
	tw.gone = true
	tw.ev.catchUp(context.Background())
	if c, _ := tw.s.health.Get(condTriggers); c.Status != "False" || c.Reason != "EventsMissed" || tw.ev.scm.cursor != "" {
		t.Errorf("condition %+v, cursor %q", c, tw.ev.scm.cursor)
	}
	tw.pushAt(eventPush, mainPush, time.Now().Add(-time.Hour)) // kept from before: starts nothing
	tw.gone = false
	tw.ev.catchUp(context.Background())
	if c, _ := tw.s.health.Get(condTriggers); c.Status != "True" || tw.ev.scm.cursor != "1" || len(tw.starts) != 0 {
		t.Errorf("condition %+v, cursor %q", c, tw.ev.scm.cursor)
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
	ev := newEvaluator(wd.s)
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

// queue: a change while an older one's run goes waits; of several waiting,
// the newest runs once the older ends, and reports its commit status.
func TestTriggerQueue(t *testing.T) {
	tw := newTrigWorld(t, strings.Replace(buildOnMain, `"with":`, `"reportStatus": {"enabled": true}, "with":`, 1))
	ctx := context.Background()
	tw.ev.setCursor(tw.ev.scm, "0")
	// Commit statuses take shas of 7 or more.
	tw.push(eventPush, strings.Replace(mainPush, "abc123", "abc1230", 1))
	tw.push(eventPush, strings.Replace(mainPush, "abc123", "def4560", 1))
	tw.push(eventPush, strings.Replace(mainPush, "abc123", "fed7890", 1))
	tw.ev.catchUp(ctx)
	if len(tw.starts) != 1 {
		t.Fatalf("%d runs started", len(tw.starts))
	}
	first := "dag~" + tw.starts[0]["id"].(string)
	var got []string
	for _, d := range tw.decisions() {
		got = append(got, d.Event+" "+d.Reason+" "+d.Result)
	}
	want := []string{"ev-1 Started started", "ev-2 Queued waiting", "ev-2 Superseded skipped", "ev-3 Queued waiting"}
	if !slices.Equal(got, want) {
		t.Errorf("decisions %v, want %v", got, want)
	}
	tw.ev.sweep(ctx) // still running
	if len(tw.starts) != 1 {
		t.Fatal("started while the older runs")
	}
	tw.runStatus[first] = "succeeded"
	tw.ev.sweep(ctx)
	if len(tw.starts) != 2 || tw.starts[1]["cause"] != "ev-3" {
		t.Fatalf("after the older ended: %v", tw.starts)
	}
	wantStatuses := []string{"pending kigumi/build-on-main abc1230 as as-ci", "success kigumi/build-on-main abc1230 as as-ci", "pending kigumi/build-on-main fed7890 as as-ci"}
	if !slices.Equal(tw.statuses, wantStatuses) {
		t.Errorf("statuses %v", tw.statuses)
	}
	// Kept: a new evaluator follows the newest run.
	if again := leading(t, tw.s); len(again.state.Active) != 1 || again.state.Active[0].Event != "ev-3" || len(again.state.Queued) != 0 {
		t.Errorf("reopened %+v", again.state)
	}
}

// cancelPrevious stops the older run; an engine that can't makes the
// newer wait. allow starts both.
func TestTriggerCancelPrevious(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		policy     string
		cancelCode int
		starts     int
		cancelled  int
	}{
		{"cancelPrevious", 0, 2, 1},
		{"cancelPrevious", http.StatusConflict, 1, 0},
		{"allow", 0, 2, 0},
	} {
		tw := newTrigWorld(t, strings.Replace(buildOnMain, `"with":`, `"concurrency": {"policy": "`+c.policy+`"}, "with":`, 1))
		tw.cancelCode = c.cancelCode
		tw.ev.setCursor(tw.ev.scm, "0")
		tw.push(eventPush, mainPush)
		tw.push(eventPush, strings.Replace(mainPush, "abc123", "def456", 1))
		tw.ev.catchUp(ctx)
		if len(tw.starts) != c.starts || len(tw.cancelled) != c.cancelled {
			t.Errorf("%s %d: %d started, cancelled %v", c.policy, c.cancelCode, len(tw.starts), tw.cancelled)
		}
	}
}

// A run its engine still has in its queue is cancelled, not stopped.
func TestTriggerCancelPreviousQueued(t *testing.T) {
	tw := newTrigWorld(t, strings.Replace(buildOnMain, `"with":`, `"concurrency": {"policy": "cancelPrevious"}, "with":`, 1))
	tw.newStatus = "queued"
	tw.ev.setCursor(tw.ev.scm, "0")
	tw.push(eventPush, mainPush)
	tw.push(eventPush, strings.Replace(mainPush, "abc123", "def456", 1))
	tw.ev.catchUp(context.Background())
	if len(tw.starts) != 2 || len(tw.cancelled) != 1 {
		t.Errorf("%d started, cancelled %v", len(tw.starts), tw.cancelled)
	}
}

// A run for no entity is read and stopped through its Workflow, so its end
// is seen and its key is freed.
func TestTriggerRunWithoutEntity(t *testing.T) {
	ctx := context.Background()
	tw := newTrigWorld(t, buildOnMain)
	a := activeRun{ID: "dag~1", Engine: "workflow-dagu", Workflow: "workflow:default/build", Account: "serviceaccount:default/ci", Key: "k", Started: tw.s.now()}
	if !tw.ev.stopRun(ctx, a, "tok") {
		t.Error("not stopped")
	}
	tw.runStatus["dag~1"] = "succeeded"
	if status, code := tw.ev.runStatus(ctx, a, "tok"); status != "succeeded" || code != http.StatusOK {
		t.Errorf("status %q, %d", status, code)
	}
	if want := []string{"workflow:default/build", "workflow:default/build"}; !slices.Equal(tw.seenThrough, want) {
		t.Errorf("seen through %v, want %v", tw.seenThrough, want)
	}
}

// A fork's pull request waits for someone who may approve it; the decision
// is audited first, and approved, the runs start as the trigger's account.
func TestTriggerForkApproval(t *testing.T) {
	tw := newTrigWorld(t, `{"name": "pr", "serviceAccount": "ci", "repository": {"ref": "acme", "pullRequest": {"forks": "approve"}}}`)
	ctx := context.Background()
	tw.ev.setCursor(tw.ev.scm, "0")
	fork := strings.Replace(mainPush, `"filesComplete": true`, `"filesComplete": true, "pullRequest": {"number": 9, "action": "opened", "fork": true, "title": "Fix"}`, 1)
	tw.push(eventPullRequest, fork)
	tw.push(eventPullRequest, strings.Replace(fork, "abc123", "def456", 1)) // a newer commit
	tw.ev.catchUp(ctx)
	if len(tw.starts) != 0 || len(tw.approvals()) != 1 || tw.approvals()[0].SHA != "def456" {
		t.Fatalf("%d started, approvals %+v", len(tw.starts), tw.approvals())
	}
	tw.ev.workflows.Load(ctx)
	base := apiPath + "/default/build/triggers/approvals"
	rec := tw.call("GET", base, "")
	var list struct {
		Items      []map[string]any
		CanApprove bool
	}
	json.Unmarshal(rec.Body.Bytes(), &list)
	if rec.Code != 200 || len(list.Items) != 1 || list.CanApprove || list.Items[0]["event"] != nil {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	id := list.Items[0]["id"].(string)
	if rec := tw.call("POST", base+"/"+id, `{"approve": true}`); rec.Code != 403 {
		t.Errorf("not allowed: %d %s", rec.Code, rec.Body)
	}
	tw.mayApprove, tw.auditDown = true, true
	if rec := tw.call("POST", base+"/"+id, `{"approve": true}`); rec.Code != 503 || len(tw.approvals()) != 1 {
		t.Errorf("audit down: %d %s", rec.Code, rec.Body)
	}
	tw.auditDown = false
	for _, body := range []string{`{}`, `{"approve": "yes"}`} {
		if rec := tw.call("POST", base+"/"+id, body); rec.Code != 400 {
			t.Errorf("%s: %d", body, rec.Code)
		}
	}
	if rec := tw.call("POST", base+"/0123456789abcdef", `{"approve": true}`); rec.Code != 404 {
		t.Errorf("no such approval: %d", rec.Code)
	}
	if rec := tw.call("POST", base+"/"+id, `{"approve": true, "reason": "read it"}`); rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if len(tw.approvals()) != 0 || len(tw.starts) != 0 {
		t.Errorf("%d waiting, %d started before the replica that runs the triggers looked", len(tw.approvals()), len(tw.starts))
	}
	tw.ev.startApproved(ctx)
	tw.ev.startApproved(ctx) // once
	tw.mu.Lock()
	defer tw.mu.Unlock()
	if len(tw.starts) != 1 || tw.startedAs[0] != "as-ci" || tw.starts[0]["cause"] != "ev-2" || !slices.Equal(tw.audited, []string{"workflows.fork_pull_request.approve"}) {
		t.Errorf("started %v as %v, audited %v", tw.starts, tw.startedAs, tw.audited)
	}
}

// A refused approval starts nothing; one whose pull request closes is
// withdrawn. Neither expires.
func TestTriggerForkRefusedAndWithdrawn(t *testing.T) {
	tw := newTrigWorld(t, `{"name": "pr", "serviceAccount": "ci", "repository": {"ref": "acme", "pullRequest": {"forks": "approve"}}}`)
	tw.mayApprove = true
	ctx := context.Background()
	tw.ev.setCursor(tw.ev.scm, "0")
	fork := strings.Replace(mainPush, `"filesComplete": true`, `"filesComplete": true, "pullRequest": {"number": 9, "action": "opened", "fork": true}`, 1)
	ten := strings.Replace(strings.Replace(fork, `"number": 9`, `"number": 10`, 1), "abc123", "def456", 1)
	tw.push(eventPullRequest, fork)
	tw.push(eventPullRequest, ten)
	tw.ev.catchUp(ctx)
	id := tw.approvals()[0].ID
	if rec := tw.call("POST", apiPath+"/default/build/triggers/approvals/"+id, `{"approve": false, "reason": "unknown author"}`); rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	refused := tw.decisions()
	// A month on, it still waits: nothing expires.
	now := time.Now()
	tw.s.now = func() time.Time { return now.Add(30 * 24 * time.Hour) }
	tw.ev.sweep(ctx)
	tw.ev.withdrawStale(ctx)
	if n := len(tw.approvals()); n != 1 {
		t.Fatalf("%d waiting a month on", n)
	}
	tw.push(eventPullRequest, strings.Replace(ten, `"action": "opened"`, `"action": "closed"`, 1))
	tw.ev.catchUp(ctx)
	var got []string
	for _, d := range append(refused, tw.decisions()...) {
		got = append(got, fmt.Sprint(d.PullRequest, " ", d.Reason))
	}
	if !slices.Contains(got, "10 Withdrawn") || !slices.Contains(got, "9 ApprovalRefused") || len(tw.starts) != 0 ||
		len(tw.approvals()) != 0 || !slices.Equal(tw.audited, []string{"workflows.fork_pull_request.deny"}) {
		t.Errorf("decisions %v, %d runs, audited %v", got, len(tw.starts), tw.audited)
	}
}

func (tw *trigWorld) call(method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("X-Kigumi-Identity", "user-token")
	req.Header.Set("X-Forwarded-Prefix", "/workflows")
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	contracts.Handler(tw.s).ServeHTTP(rec, req)
	return rec
}

func TestLabelsMatch(t *testing.T) {
	g := catalogspec.Globs{Include: []string{"ci:*"}, Exclude: []string{"do-not-build"}}
	for _, c := range []struct {
		labels []string
		want   bool
	}{
		{[]string{"ci:full"}, true}, {[]string{"bug", "ci:fast"}, true}, {nil, false}, {[]string{"bug"}, false},
		{[]string{"ci:full", "do-not-build"}, false},
	} {
		if got := labelsMatch(g, c.labels); got != c.want {
			t.Errorf("%v: %v", c.labels, got)
		}
	}
	if !labelsMatch(catalogspec.Globs{}, nil) || labelsMatch(catalogspec.Globs{Exclude: []string{"wip"}}, []string{"wip"}) {
		t.Error("no include, or exclude only")
	}
}

func (tw *trigWorld) reasons() []string {
	var out []string
	for _, d := range tw.decisions() {
		out = append(out, d.Event+" "+d.Reason)
	}
	return out
}

// when decides after the rest: false skips, one that fails says why.
func TestTriggerWhen(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct{ when, want string }{
		{`trigger.actor == "octo" && trigger.files.exists(f, f.startsWith("services/"))`, "Started"},
		{`trigger.actor.endsWith("[bot]")`, "Condition"},
		{`entity.spec.nope == "x"`, "ConditionFailed"},
	} {
		tw := newTrigWorld(t, strings.Replace(buildOnMain, `"with":`, `"when": `+strconv.Quote(c.when)+`, "with":`, 1))
		tw.ev.setCursor(tw.ev.scm, "0")
		tw.push(eventPush, mainPush)
		tw.ev.catchUp(ctx)
		if got := tw.reasons(); !slices.Equal(got, []string{"ev-1 " + c.want}) {
			t.Errorf("%s: %v", c.when, got)
		}
	}
	if _, err := compileWhen(`trigger.ref +`); err == nil {
		t.Error("a broken when compiled")
	}
	if _, err := compileWhen(`trigger.ref`); err != nil {
		t.Errorf("dyn when: %v", err)
	}
}

// debounce: a burst of changes starts one run, the newest's, once the
// window has passed.
func TestTriggerDebounce(t *testing.T) {
	tw := newTrigWorld(t, strings.Replace(buildOnMain, `"with":`, `"debounce": "30s", "with":`, 1))
	ctx := context.Background()
	now := time.Now()
	tw.s.now = func() time.Time { return now }
	tw.ev.setCursor(tw.ev.scm, "0")
	tw.push(eventPush, mainPush)
	tw.push(eventPush, strings.Replace(mainPush, "abc123", "def456", 1))
	tw.ev.catchUp(ctx)
	tw.ev.releaseDue(ctx)
	if len(tw.starts) != 0 {
		t.Fatal("started within the window")
	}
	now = now.Add(31 * time.Second)
	tw.ev.releaseDue(ctx)
	if len(tw.starts) != 1 || tw.starts[0]["cause"] != "ev-2" {
		t.Fatalf("after the window: %v", tw.starts)
	}
	want := []string{"ev-1 Debounced", "ev-1 Superseded", "ev-2 Debounced", "ev-2 Started"}
	if got := tw.reasons(); !slices.Equal(got, want) {
		t.Errorf("decisions %v, want %v", got, want)
	}
}

// rateLimit: past it, a change starts nothing and the Workflow says why.
func TestTriggerRateLimit(t *testing.T) {
	tw := newTrigWorld(t, strings.Replace(buildOnMain, `"with":`, `"rateLimit": {"perMinute": 1}, "concurrency": {"policy": "allow"}, "with":`, 1))
	ctx := context.Background()
	tw.ev.setCursor(tw.ev.scm, "0")
	tw.push(eventPush, mainPush)
	tw.push(eventPush, strings.Replace(mainPush, "abc123", "def456", 1))
	tw.ev.catchUp(ctx)
	if got := tw.reasons(); !slices.Equal(got, []string{"ev-1 Started", "ev-2 RateLimited"}) || len(tw.starts) != 1 {
		t.Errorf("%v, %d runs", got, len(tw.starts))
	}
	if p := tw.ev.problemsOf("workflow:default/build"); !strings.Contains(p, "rateLimit") {
		t.Errorf("problems %q", p)
	}
}

func waitFor(t *testing.T, mu *sync.Mutex, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		mu.Lock()
		done := ok()
		mu.Unlock()
		if done {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// workflowRun: when a followed run ends as its statuses say, the trigger
// starts a run, once, as its account.
func TestTriggerWorkflowRun(t *testing.T) {
	tw := newTrigWorld(t, `{"name": "after-build", "serviceAccount": "ci", "workflowRun": {"workflow": "build", "statuses": ["succeeded"]}, "with": {"BRANCH": "{trigger.run}"}}`)
	ctx := context.Background()
	tw.ev.workflows.Load(ctx)
	hint := func(run string) {
		tw.ev.followRun(ctx, runChange{run: run, workflows: []string{"workflow:default/build"}})
	}
	hint("up-1") // still running: nothing yet
	tw.runStatus["up-1"] = "succeeded"
	hint("up-1")
	hint("up-1") // heard twice
	tw.runStatus["up-2"] = "failed"
	hint("up-2")
	if len(tw.starts) != 1 || tw.starts[0]["cause"] != "up-1" || tw.startedAs[0] != "as-ci" {
		t.Fatalf("starts %v as %v", tw.starts, tw.startedAs)
	}
	data, _ := tw.starts[0]["triggerData"].(map[string]any)
	if data["event"] != "workflowRun" || data["status"] != "succeeded" || data["workflow"] != "workflow:default/build" {
		t.Errorf("trigger data %v", data)
	}
	if got := tw.reasons(); !slices.Equal(got, []string{"up-1 Started", "up-2 RunStatus"}) {
		t.Errorf("decisions %v", got)
	}
}

// No feed's plugin has to be installed: without it there is nothing to
// read, which is no problem to report.
func TestFeedsNotInstalled(t *testing.T) {
	tw := newTrigWorld(t, `{"name": "ci", "serviceAccount": "ci", "repository": {"ref": "acme", "push": {}}}`)
	for _, f := range tw.ev.feeds() {
		f.path = "/_kigumi/cap/" + f.name + "-gone.v1/events"
		tw.ev.catchUpFeed(context.Background(), f)
		if c, _ := tw.s.health.Get(f.cond); c.Status != "True" || c.Reason != "NotInstalled" {
			t.Errorf("no %s plugin: %+v", f.name, c)
		}
	}
}

// An image trigger starts a run for a tag pushed that its tags take, with
// the tag and digest; another tag starts nothing. Without a registry
// plugin, the image feed reads nothing and says so.
func TestTriggerImage(t *testing.T) {
	tw := newTrigWorld(t, `{"name": "deploy", "serviceAccount": "ci", "repository": {"ref": "acme", "image": {"tags": {"include": ["v*"]}}},
		"with": {"IMAGE": "{trigger.image}@{trigger.digest}", "TAG": "{trigger.tag}"}}`)
	ctx := context.Background()
	tw.ev.catchUp(ctx)
	if c, _ := tw.s.health.Get(condImages); c.Status != "True" || c.Reason != "NotInstalled" {
		t.Errorf("no registry plugin: %+v", c)
	}
	tw.mu.Lock()
	tw.images = []string{}
	tw.mu.Unlock()
	tw.ev.catchUp(ctx) // the first read begins after the newest
	const digest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	tw.pushImage("v1.2.0", digest)
	tw.pushImage("latest", digest)
	tw.ev.catchUp(ctx)
	if len(tw.starts) != 1 {
		t.Fatalf("%d runs: %v", len(tw.starts), tw.starts)
	}
	values, _ := tw.starts[0]["values"].(map[string]any)
	if values["IMAGE"] != "oci://harbor.example.com/acme/api@"+digest || values["TAG"] != "v1.2.0" {
		t.Errorf("values %v", values)
	}
	data, _ := tw.starts[0]["triggerData"].(map[string]any)
	if data["event"] != "image" || data["tag"] != "v1.2.0" || data["digest"] != digest || data["sha"] != nil {
		t.Errorf("triggerData %v", data)
	}
	ds := tw.decisions()
	if len(ds) != 2 || ds[0].Reason != reasonStarted || ds[0].Ref != "v1.2.0" || ds[1].Reason != reasonTag {
		t.Errorf("decisions %+v", ds)
	}
	if c, _ := tw.s.health.Get(condImages); c.Status != "True" || c.Reason != "Reading" {
		t.Errorf("reading: %+v", c)
	}
}

// Everything the evaluator listens to, the catalog's changes, scm's and
// registry's events and runs', is in the manifest's subscribes: core
// refuses the rest, and the plugin would hear of changes only at its
// polls.
func TestListensSubscribed(t *testing.T) {
	tw := newTrigWorld(t, `[]`)
	tw.images, tw.sent = []string{}, []string{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { tw.ev.run(ctx); close(done) }()
	defer func() { cancel(); <-done }() // before the database closes
	deadline := time.Now().Add(5 * time.Second)
	for {
		tw.mu.Lock()
		got := strings.Join(tw.listened, ",")
		tw.mu.Unlock()
		if strings.Contains(got, catalog.EntityChanged) && strings.Contains(got, "registry.push.v1") && strings.Contains(got, "cdevents.service.deployed.v1") && strings.Contains(got, workflowruns.RunChanged) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("listened to %s", got)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A trigger whose service account or Repository the catalog hides from the
// plugin says so on its Workflow's status, before any change comes.
func TestTriggerRefsHidden(t *testing.T) {
	tw := newTrigWorld(t, `{"name": "no-account", "repository": {"ref": "acme", "push": {}}},
		{"name": "no-repo", "serviceAccount": "ci", "repository": {"push": {}}}`)
	tw.ev.workflows.Load(context.Background())
	tw.ev.mu.Lock()
	probs := tw.ev.problems["workflow:default/build"]
	tw.ev.mu.Unlock()
	if !strings.Contains(probs["no-account"], "can't read its service account") || !strings.Contains(probs["no-repo"], "can't read its Repository") {
		t.Errorf("problems %v", probs)
	}
}

// The activity and approval APIs document every kind of change a decision
// is about: each scm and registry event's, and a followed run's.
func TestDecisionTypesDocumented(t *testing.T) {
	kinds := []string{eventWorkflowRun}
	for _, typ := range append(slices.Clone(scmEvents), registryEvents...) {
		if k := eventKind(typ); k == "" {
			t.Errorf("%s has no kind", typ)
		} else {
			kinds = append(kinds, k)
		}
	}
	for _, typ := range deliveryEvents {
		kinds = append(kinds, deliveryKind(typ))
	}
	doc, _ := os.ReadFile("openapi.yml")
	enums := 0
	for _, line := range strings.Split(string(doc), "\n") {
		if !strings.Contains(line, "type: { type: string, enum: [push") {
			continue
		}
		enums++
		list := line[strings.Index(line, "enum: [")+7:]
		list = list[:strings.Index(list, "]")]
		got := strings.Split(strings.ReplaceAll(list, " ", ""), ",")
		slices.Sort(got)
		want := slices.Clone(kinds)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("openapi.yml lists %v, the plugin makes %v", got, want)
		}
	}
	if enums != 1 {
		t.Errorf("%d type enums in openapi.yml, want TriggerDecision's", enums)
	}
}

// What the plugin asks scm.v1 for a trigger's service account, a commit
// status, its manifest delegates: else core withholds it.
func TestDelegatesStatus(t *testing.T) {
	d, _ := newWorld(t).s.manifest()["delegation"].(map[string][]string)
	if !slices.Contains(d["scm.v1"], "scm.status.create") {
		t.Errorf("delegation %v", d)
	}
}

// auditInvalid is why the event's data isn't what the manifest declares
// for its type, "" when it is: each field declared, of its type, never
// null.
func (tw *trigWorld) auditInvalid(e map[string]any) string {
	types, _ := tw.s.manifest()["audit"].(map[string]any)["types"].([]map[string]any)
	for _, t := range types {
		if t["type"] != e["type"] {
			continue
		}
		props, _ := t["schema"].(map[string]any)["properties"].(map[string]any)
		data, _ := e["data"].(map[string]any)
		for k, v := range data {
			p, ok := props[k].(map[string]any)
			if !ok {
				return k + " is not declared"
			}
			want := map[string]string{"string": "string", "integer": "float64", "boolean": "bool", "array": "[]interface {}"}[fmt.Sprint(p["type"])]
			if got := fmt.Sprintf("%T", v); got != want {
				return fmt.Sprintf("%s is %s, want %s", k, got, p["type"])
			}
		}
		return ""
	}
	return "an undeclared type"
}

// A run's trigger is one of workflowruns.Triggers, which the API lists.
func TestRunTriggersDocumented(t *testing.T) {
	doc, _ := os.ReadFile("openapi.yml")
	want := make([]string, len(workflowruns.Triggers))
	for i, tr := range workflowruns.Triggers {
		want[i] = string(tr)
	}
	line := "trigger: { type: string, enum: [" + strings.Join(want, ", ") + "] }"
	if !strings.Contains(string(doc), line) {
		t.Errorf("openapi.yml has no %q", line)
	}
}

// Runs whose ends weren't heard of are found by looking: a workflowRun
// trigger starts once for each that ended since it last looked, and not for
// those that ended before it was first heard of.
func TestTriggerChainCatchUp(t *testing.T) {
	tw := newTrigWorld(t, `{"name": "after-build", "serviceAccount": "ci", "workflowRun": {"workflow": "build", "statuses": ["succeeded"]}, "with": {"BRANCH": "{trigger.run}"}}`)
	ctx := context.Background()
	tw.ev.workflows.Load(ctx)
	ended := func(id string, at time.Time) map[string]any {
		tw.runStatus[id] = "succeeded"
		return map[string]any{"id": id, "status": "succeeded", "finishedAt": at.UTC().Format(time.RFC3339Nano)}
	}
	tw.mu.Lock()
	tw.runList = []map[string]any{ended("dag~before", time.Now().Add(-time.Hour))}
	tw.mu.Unlock()
	tw.ev.catchUpChains(ctx) // first heard of: it begins now
	tw.ev.catchUpChains(ctx)
	if len(tw.starts) != 0 {
		t.Fatalf("a run that ended before: %v", tw.starts)
	}
	tw.mu.Lock()
	tw.runList = append([]map[string]any{ended("dag~after", time.Now().Add(time.Second))}, tw.runList...)
	tw.mu.Unlock()
	tw.ev.catchUpChains(ctx)
	tw.ev.catchUpChains(ctx) // looked at already
	if len(tw.starts) != 1 || tw.starts[0]["cause"] != "dag~after" {
		t.Fatalf("starts %v", tw.starts)
	}
}

// Every reason reads to people, and the result filter takes every result
// the API documents.
func TestReasonTextAndResults(t *testing.T) {
	if got := slices.Sorted(maps.Keys(reasonText)); !slices.Equal(got, slices.Sorted(slices.Values(reasons))) {
		t.Errorf("reasonText has %v, reasons are %v", got, reasons)
	}
	doc, _ := os.ReadFile("openapi.yml")
	if line := "items: { type: string, enum: [" + strings.Join(results, ", ") + "] }"; !strings.Contains(string(doc), line) {
		t.Errorf("openapi.yml has no %q", line)
	}
}

// What starts a trigger's runs, said in a line, for every kind of change.
func TestDescribeTrigger(t *testing.T) {
	for want, spec := range map[string]string{
		"On pushes to main but docs/* in the targets' repositories": `{"name": "a", "repository": {"fromTargets": true, "push": {"branches": {"include": ["main"], "exclude": ["docs/*"]}}}}`,
		"On pull requests into any branch in acme":                  `{"name": "a", "repository": {"ref": "acme", "pullRequest": {}}}`,
		"On tags v* in acme":                `{"name": "a", "repository": {"ref": "acme", "tag": {"tags": {"include": ["v*"]}}}}`,
		"On image tags v* but *-rc* in img": `{"name": "a", "repository": {"ref": "img", "image": {"tags": {"include": ["v*"], "exclude": ["*-rc*"]}}}}`,
		"When a service is deployed, or an incident is detected, for the entities the trigger selects": `{"name": "a", "event": {"types": ["service.deployed", "incident.detected"], "entities": {"kinds": ["component"]}}}`,
		"When a change is merged, for the workflow's entities":                                         `{"name": "a", "target": "matchedEntities", "event": {"types": ["change.merged"]}}`,
		"When a run of build ends: succeeded":                                                          `{"name": "a", "workflowRun": {"workflow": "build", "statuses": ["succeeded"]}}`,
	} {
		var tr catalogspec.Trigger
		if err := json.Unmarshal([]byte(spec), &tr); err != nil {
			t.Fatal(err)
		}
		if got := describeTrigger(tr); got != want {
			t.Errorf("%s: %q, want %q", spec, got, want)
		}
		if len(triggerOn(tr)) != 1 {
			t.Errorf("%s: on %v", spec, triggerOn(tr))
		}
	}
}

// The Workflow's owners hear of a fork's pull request waiting for their
// approval, with a link to its Triggers tab.
func TestApprovalNotifications(t *testing.T) {
	tw := newTrigWorld(t, `{"name": "pr", "serviceAccount": "ci", "repository": {"ref": "acme", "pullRequest": {"forks": "approve"}}}`)
	ctx := context.Background()
	tw.ev.setCursor(tw.ev.scm, "0")
	tw.push(eventPullRequest, strings.Replace(mainPush, `"filesComplete": true`, `"filesComplete": true, "pullRequest": {"number": 9, "action": "opened", "fork": true}`, 1))
	tw.ev.catchUp(ctx)
	waitFor(t, &tw.mu, func() bool { return len(tw.notified) == 1 })
	tw.mu.Lock()
	defer tw.mu.Unlock()
	if n := tw.notified[0]; n["topic"] != topicForkWaiting || fmt.Sprint(n["to"]) != "[group:default/dev]" || n["link"] != "/catalog/workflow/default/build/-/workflows/triggers" {
		t.Errorf("notification: %v", n)
	}
}

// Every topic the plugin sends is in its manifest.
func TestNotifyTopicsDeclared(t *testing.T) {
	declared := map[string]bool{}
	for _, tp := range notifyTopics {
		declared[tp["id"].(string)] = true
	}
	for _, topic := range []string{topicForkWaiting} {
		if !declared[topic] {
			t.Errorf("%s is not declared", topic)
		}
	}
}

// A reader is answered no entity they can't read: the decision says one
// was there, and the catalog keeps which.
func TestActivityHidesUnreadable(t *testing.T) {
	tw := newTrigWorld(t, buildOnMain)
	tw.unreadable = []string{"component:default/secret"}
	for _, e := range []string{"component:default/pay", "component:default/secret"} {
		tw.ev.log.add(decision{Workflow: "workflow:default/build", Trigger: "build-on-main", Type: "push", Entity: e, Reason: reasonStarted, Result: resultStarted})
	}
	tw.ev.log.add(decision{Workflow: "workflow:default/build", Trigger: "build-on-main", Type: "tag", Reason: reasonTag, Result: resultSkipped})
	var ans struct{ Items []map[string]any }
	json.Unmarshal(tw.call("GET", apiPath+"/default/build/triggers/activity?result=started", "").Body.Bytes(), &ans)
	if len(ans.Items) != 2 || ans.Items[0]["entity"] != nil || ans.Items[0]["entityHidden"] != true || ans.Items[1]["entity"] != "component:default/pay" {
		t.Errorf("items %v", ans.Items)
	}
	json.Unmarshal(tw.call("GET", apiPath+"/default/build/triggers/activity?result=skipped", "").Body.Bytes(), &ans)
	if len(ans.Items) != 1 || ans.Items[0]["message"] != reasonText[reasonTag] {
		t.Errorf("skipped %v", ans.Items)
	}
	if rec := tw.call("GET", apiPath+"/default/build/triggers/activity?result=bogus", ""); rec.Code != 400 {
		t.Errorf("bad result: %d", rec.Code)
	}
}

// Each kind of trigger is in the API and has a label on the tab, and a
// trigger that takes several kinds of change has them all.
func TestTriggerKinds(t *testing.T) {
	doc, _ := os.ReadFile("openapi.yml")
	if line := "enum: [" + strings.Join(triggerKinds, ", ") + "] }"; !strings.Contains(string(doc), line) {
		t.Errorf("openapi.yml has no %q", line)
	}
	js, _ := os.ReadFile("web/triggers.js")
	_, labels, _ := strings.Cut(string(js), "const triggerLabels = {")
	labels, _, _ = strings.Cut(labels, "};")
	for _, k := range append([]string{"cron"}, triggerKinds...) {
		if !strings.Contains(labels, " "+k+": \"") {
			t.Errorf("%s has no label", k)
		}
	}
	both := parseTrigger(t, `{"name": "a", "serviceAccount": "ci", "repository": {"ref": "acme", "push": {}, "tag": {}}}`)
	if got := triggerOn(*both); !slices.Equal(got, []string{"push", "tag"}) {
		t.Errorf("on %v", got)
	}
}

// An approval given while the catalog isn't all read is not lost as if its
// Workflow were gone: it waits on.
func TestApproveCatalogIncomplete(t *testing.T) {
	tw := newTrigWorld(t, `{"name": "pr", "serviceAccount": "ci", "repository": {"ref": "acme", "pullRequest": {"forks": "approve"}}}`)
	tw.incomplete, tw.mayApprove = true, true
	a := approval{ID: "0123456789abcdef", Workflow: "workflow:default/build", Trigger: "pr", PullRequest: 9}
	if _, _, err := tw.ev.addApproval(t.Context(), a); err != nil {
		t.Fatal(err)
	}
	rec := tw.call("POST", apiPath+"/default/build/triggers/approvals/"+a.ID, `{"approve": true}`)
	if rec.Code != 503 || !strings.Contains(rec.Body.String(), "catalog_unavailable") || len(tw.approvals()) != 1 {
		t.Errorf("%d %s, %d waiting", rec.Code, rec.Body, len(tw.approvals()))
	}
	if tw.ev.approve(context.Background(), a, "user:default/alice") || len(tw.starts) != 0 {
		t.Errorf("decided, %d started", len(tw.starts))
	}
}

// A run that ends while the catalog isn't all read is caught up on.
func TestChainCatalogIncomplete(t *testing.T) {
	tw := newTrigWorld(t, buildOnMain)
	defer func(d time.Duration) { chainRetry = d }(chainRetry)
	chainRetry = time.Millisecond
	tw.incomplete = true
	tw.ev.followRun(context.Background(), runChange{run: "r1", workflows: []string{"workflow:default/build"}})
	select {
	case <-tw.ev.chainRelist:
	case <-time.After(5 * time.Second):
		t.Error("the run is not caught up on")
	}
}
