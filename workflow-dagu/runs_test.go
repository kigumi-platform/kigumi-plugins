package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/workflowruns"
)

const (
	runsPath = "/_kigumi/cap/workflow.v1/runs"
	rcptRef  = "component:default/receipts"
	rcpt     = "entity=" + rcptRef
)

// fakeRun is a run in the fake Dagu, newest first as Dagu lists them.
type fakeRun struct {
	name, id, status, trigger string
	labels                    []string
}

// fakeDagu is Dagu's runs API over what a test sets: the runs it lists by
// label, name and id, the answers it gives to reads by path after
// /api/v1/dag-runs/, the logs it pages, and the actions it is asked for.
type fakeDagu struct {
	runs    []fakeRun
	reads   map[string]string
	missing map[string]int // by path as reads, how many more reads are not found
	// logs are lines by path after /api/v1/dag-runs/ and "|" and the stream.
	logs map[string][]string
	seen []*http.Request
	// acted is each action asked of it, "METHOD path body".
	acted []string
	// slow is a Dagu that answers a rerun's id before its lists have it.
	slow bool
	// refuse is the status an action's path suffix is answered with.
	refuse map[string]int
	// unlisted is how many more times the list leaves its runs out.
	unlisted int
	// failList is a status the list is answered with when set.
	failList int
}

// receiptsLabels are the labels of a run of receipts, as workflow-dagu
// gives them.
var receiptsLabels = []string{"service=receipts", "env=prod", "started-by=default/alice", "kigumi-workflow=default/new-service"}

func newFakeDagu() *fakeDagu {
	d := &fakeDagu{refuse: map[string]int{}, logs: map[string][]string{}}
	for _, r := range []fakeRun{
		{"deploy-receipts", "r1", "succeeded", "manual", receiptsLabels},
		{"deploy-receipts", "r2", "running", "scheduler", receiptsLabels},
		{"deploy-receipts", "q1", "queued", "retry", receiptsLabels},
		{"deploy-receipts", "f1", "failed", "webhook", receiptsLabels},
		{"deploy-receipts", "p1", "partially_succeeded", "unheard-of", receiptsLabels},
		{"deploy-receipts", "a1", "aborted", "", receiptsLabels},
		{"deploy-receipts", "w1", "waiting", "manual", receiptsLabels},
		{"bad name", "z1", "succeeded", "manual", receiptsLabels},
		{"deploy-other", "o1", "succeeded", "manual", []string{"service=other"}},
		{"create-service", "wf1", "succeeded", "manual", []string{"workflow=new-service", "started-by=default/alice"}},
	} {
		d.runs = append(d.runs, r)
	}
	d.reads = map[string]string{
		"deploy-receipts/r1": `{"dagRunDetails": {"name": "deploy-receipts", "dagRunId": "r1", "statusLabel": "succeeded",
			"queuedAt": "-", "startedAt": "2026-11-06T20:37:56+09:00", "finishedAt": "2026-11-06T20:38:05+09:00",
			"triggerType": "manual", "triggerActor": "alice", "params": "VERSION=1.4.2 ENV=prod", "log": "/var/dagu/logs/x.log",
			"labels": ["service=receipts", "env=prod", "started-by=default/alice", "kigumi-workflow=default/new-service"],
			"nodes": [
				{"step": {"name": "build", "id": "b", "description": "Build the image", "commands": [{"command": "make", "args": ["image", "TAG=a b"]}],
					"output": "IMAGE", "dir": "/home/dagu", "executorConfig": {"type": "docker"}},
				 "statusLabel": "succeeded", "startedAt": "2026-11-06T20:37:56+09:00", "finishedAt": "2026-11-06T20:37:58+09:00",
				 "stdout": "/var/dagu/logs/build.out"},
				{"step": {"name": "deploy", "depends": ["b"], "inferredDepends": ["build"], "timeoutSec": 60, "script": "kubectl apply",
					"preconditions": [{"condition": "$ENV", "expected": "prod"}]},
				 "statusLabel": "not_started", "startedAt": "-", "finishedAt": "-"},
				{"step": {"name": "nightly", "call": "cleanup", "params": "AGE=3"}, "statusLabel": "retrying", "retryCount": 2,
				 "subRuns": [{"dagRunId": "s1", "dagName": "cleanup"}, {"dagRunId": "bad id", "dagName": "cleanup"}]},
				{"step": {"name": "lint"}, "statusLabel": "skipped"},
				{"step": {"name": "odd"}, "statusLabel": "exploded", "error": "boom"}
			],
			"onSuccess": {"step": {"name": "notify", "script": "echo done"}, "statusLabel": "succeeded"},
			"onFailure": {"step": {"name": ""}}}}`,
		"deploy-receipts/r1/outputs":                  `{"outputs": {"image": "registry.local/receipts:1.4.2", "count": 3}}`,
		"deploy-receipts/r1/log":                      `{"content": "DAG run started\nDAG run finished", "lineCount": 2, "totalLines": 2}`,
		"deploy-receipts/r1/steps/build/log/download": "line 1\nline 2\n",
		"deploy-receipts/r1/steps/build/outputs":      `{"outputs": [{"name": "TAG", "value": "1.4.2", "size": 5}], "outputVariable": {"name": "IMAGE", "value": "registry.local/receipts:1.4.2", "size": 29}}`,
	}
	for _, r := range d.runs {
		if d.reads[r.name+"/"+r.id] != "" {
			continue
		}
		labels, _ := json.Marshal(r.labels)
		d.reads[r.name+"/"+r.id] = `{"dagRunDetails": {"name": "` + r.name + `", "dagRunId": "` + r.id + `", "statusLabel": "` + r.status + `", "params": "REASON=make it so", "labels": ` + string(labels) + `}}`
	}
	return d
}

func (d *fakeDagu) serve(w http.ResponseWriter, r *http.Request) bool {
	p := r.URL.Path
	if !strings.HasPrefix(p, "/api/v1/dag-runs") {
		return false
	}
	d.seen = append(d.seen, r)
	rest := strings.TrimPrefix(strings.TrimPrefix(p, "/api/v1/dag-runs"), "/")
	switch {
	case rest == "":
		if d.failList != 0 {
			w.WriteHeader(d.failList)
			return true
		}
		d.list(w, r, "")
	case r.Method == "GET" && !strings.Contains(rest, "/"):
		// Exactly the runs of the DAG, as Dagu lists them.
		if d.failList != 0 {
			w.WriteHeader(d.failList)
			return true
		}
		name, _ := url.PathUnescape(rest)
		d.list(w, r, name)
	case r.Method == "GET" && !strings.HasSuffix(rest, "/dequeue"):
		if lines, ok := d.logs[rest+"|"+r.URL.Query().Get("stream")]; ok && strings.HasSuffix(rest, "/log") {
			d.page(w, r, lines)
			return true
		}
		body, ok := d.reads[rest]
		if d.missing[rest] > 0 {
			d.missing[rest]--
			ok = false
		}
		if !ok {
			http.NotFound(w, r)
			return true
		}
		w.Write([]byte(body))
	default:
		b, _ := io.ReadAll(r.Body)
		d.acted = append(d.acted, r.Method+" "+r.URL.EscapedPath()+" "+string(b))
		for suffix, code := range d.refuse {
			if strings.HasSuffix(p, suffix) {
				w.WriteHeader(code)
				w.Write([]byte(`{"code":"x","message":"the run is still running"}`))
				return true
			}
		}
		switch {
		case strings.HasSuffix(p, "/reschedule"):
			// A new run, with the labels of the one it comes from.
			name := strings.Split(rest, "/")[0]
			if d.slow {
				w.Write([]byte(`{"dagRunId": "new2", "queued": true}`))
				return true
			}
			for _, from := range d.runs {
				if from.name == name && strings.HasPrefix(rest, name+"/"+from.id+"/") {
					d.runs = append([]fakeRun{{name, "new1", "queued", "rerun", from.labels}}, d.runs...)
					break
				}
			}
			// Verified against a real Dagu: it answers the new id and queued.
			w.Write([]byte(`{"dagRunId": "new1", "queued": true}`))
		case r.Method == "DELETE":
			w.WriteHeader(204)
		default:
			w.Write([]byte(`{}`))
		}
	}
	return true
}

func (d *fakeDagu) list(w http.ResponseWriter, r *http.Request, exact string) {
	if !r.URL.Query().Has("fromDate") {
		// Verified against a real Dagu: it then lists only today's runs,
		// and these are of another day.
		w.Write([]byte(`{"dagRuns": []}`))
		return
	}
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	if d.unlisted > 0 {
		d.unlisted--
		w.Write([]byte(`{"dagRuns": []}`))
		return
	}
	var out []map[string]any
	for _, run := range d.runs {
		// Dagu's name filter matches part of a name, so the plugin compares the answer.
		ok := strings.Contains(run.name, q.Get("name")) && (exact == "" || run.name == exact)
		ok = ok && (q.Get("dagRunId") == "" || q.Get("dagRunId") == run.id)
		for _, want := range strings.Split(q.Get("labels"), ",") {
			ok = ok && (want == "" || slices.Contains(run.labels, want))
		}
		if ok {
			out = append(out, map[string]any{"name": run.name, "dagRunId": run.id, "statusLabel": run.status, "triggerType": run.trigger,
				"queuedAt": "2026-11-06T20:37:50+09:00", "startedAt": "2026-11-06T20:37:56+09:00", "finishedAt": "-", "labels": run.labels})
		}
	}
	ans := map[string]any{"dagRuns": out}
	if limit > 0 && len(out) > limit {
		ans["dagRuns"], ans["nextCursor"] = out[:limit], "abc="
	}
	json.NewEncoder(w).Encode(ans)
}

// page answers a log read as Dagu does: tail lines from the end, or limit
// lines from the 1-based offset.
func (d *fakeDagu) page(w http.ResponseWriter, r *http.Request, lines []string) {
	q := r.URL.Query()
	from, to := 0, len(lines)
	if t, err := strconv.Atoi(q.Get("tail")); err == nil {
		from = max(0, len(lines)-t)
	}
	if o, err := strconv.Atoi(q.Get("offset")); err == nil {
		from = min(o-1, len(lines))
		if l, err := strconv.Atoi(q.Get("limit")); err == nil {
			to = min(len(lines), from+l)
		}
	}
	part := lines[from:to]
	content := ""
	if len(part) > 0 {
		content = strings.Join(part, "\n") + "\n"
	}
	json.NewEncoder(w).Encode(map[string]any{"content": content, "lineCount": len(part), "totalLines": len(lines)})
}

// runWorld is a world whose Dagu has runs, whose catalog has entities to see
// them through, and that is configured to find them.
type runWorld struct {
	*world
	d *fakeDagu
}

const (
	groupReceipts = `{"kind": "Group", "metadata": {"name": "receipts", "namespace": "default", "labels": {"env": "prod"}}}`
	argoWorkflow  = `{"kind": "Workflow", "metadata": {"name": "argo-one", "namespace": "default"}, "spec": {"engine": "argo", "workflow": "x"}}`
)

func newRunWorld(t *testing.T) *runWorld {
	t.Helper()
	wd := newWorld(t)
	d := newFakeDagu()
	wd.hook = d.serve
	wd.catalog = map[string]string{
		"component/default/receipts": receiptsEntity,
		"component/default/other":    `{"kind": "Component", "metadata": {"name": "other", "namespace": "default"}}`,
		"component/default/bare":     `{"kind": "Component", "metadata": {"name": "bare", "namespace": "default"}}`,
		"group/default/receipts":     groupReceipts,
		"workflow/default/argo-one":  argoWorkflow,
	}
	rw := &runWorld{wd, d}
	rw.configure(t, nil)
	return rw
}

// configure is the config the run tests use, with extra keys over it; a key
// set to nil is left out.
func (wd *world) configure(t *testing.T, extra map[string]any) {
	t.Helper()
	cfg := map[string]any{"url": wd.daguURL, "externalUrl": "https://dagu.example.com/", "tokenFile": wd.key,
		"labels":       map[string]string{"workflow": "{name}"},
		"entityLabels": map[string]string{"service": "{name}", "env": "{labels.env}"},
		"match":        map[string]any{"kinds": []string{"component", "workflow"}}}
	for k, v := range extra {
		if v == nil {
			delete(cfg, k)
		} else {
			cfg[k] = v
		}
	}
	b, _ := json.Marshal(cfg)
	if rec := wd.call("PUT", "/_kigumi/config", string(b)); rec.Code != 204 {
		t.Fatalf("config: %d %s", rec.Code, rec.Body)
	}
}

func (rw *runWorld) get(path string) (int, string) {
	rec := rw.call("GET", path, "")
	return rec.Code, rec.Body.String()
}

func (rw *runWorld) act(id, body string) (int, string) {
	rec := rw.call("POST", runsPath+"/"+id+"/actions", body)
	return rec.Code, rec.Body.String()
}

func actionBody(action string) string {
	return `{"entity": "` + rcptRef + `", "action": "` + action + `"}`
}

func decode(t *testing.T, body string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	return m
}

// itemsOf are the runs of a list answer by id.
func itemsOf(t *testing.T, body string) map[string]map[string]any {
	t.Helper()
	out := map[string]map[string]any{}
	for _, it := range decode(t, body)["items"].([]any) {
		m := it.(map[string]any)
		out[m["id"].(string)] = m
	}
	return out
}

func strs(v any) []string {
	var out []string
	for _, x := range v.([]any) {
		out = append(out, x.(string))
	}
	return out
}

// TestStatusTable lists every Dagu status the plugin knows, and what each
// means for a run and a step.
func TestStatusTable(t *testing.T) {
	s := newServer(testToken, testDB(t, t.TempDir()))
	type want struct{ run, step, label string }
	table := map[string]want{
		"not_started":         {"queued", "not_started", "not started"},
		"queued":              {"queued", "queued", ""},
		"running":             {"running", "running", ""},
		"retrying":            {"running", "running", "retrying"},
		"waiting":             {"waiting", "waiting", ""},
		"succeeded":           {"succeeded", "succeeded", ""},
		"partially_succeeded": {"failed", "failed", "partially succeeded"},
		"failed":              {"failed", "failed", ""},
		"rejected":            {"cancelled", "cancelled", "rejected"},
		"aborted":             {"cancelled", "cancelled", "aborted"},
		"cancelled":           {"cancelled", "cancelled", ""},
		"skipped":             {"failed", "skipped", "skipped"}, // a run is never skipped; it is unknown, as a run
	}
	if len(table) != len(daguStatuses) {
		t.Errorf("the table lists %d statuses, the plugin knows %d", len(table), len(daguStatuses))
	}
	for dagu, w := range table {
		run, label := s.runStatus(dagu)
		if run != w.run || label != w.label {
			t.Errorf("run %s: %s %q, want %s %q", dagu, run, label, w.run, w.label)
		}
		if got := s.stepStatus(dagu); got != w.step {
			t.Errorf("step %s: %s, want %s", dagu, got, w.step)
		}
		if !slices.Contains(workflowruns.Statuses, run) || !slices.Contains(workflowruns.StepStatuses, w.step) {
			t.Errorf("%s: %s and %s are not the contract's", dagu, run, w.step)
		}
	}
	// Dagu's words with spaces read the same; one the plugin does not know
	// fails, with its word, and never succeeds.
	if run, label := s.runStatus("Partially Succeeded"); run != "failed" || label != "partially succeeded" {
		t.Errorf("spaced: %s %q", run, label)
	}
	if run, label := s.runStatus("exploded"); run != "failed" || label != "exploded" {
		t.Errorf("unknown: %s %q", run, label)
	}
	if got := s.stepStatus("exploded"); got != "failed" {
		t.Errorf("unknown step: %s", got)
	}
	if got := s.stepStatus(""); got != "not_started" {
		t.Errorf("no step status: %s", got)
	}
	for in, want := range map[string]string{"manual": "manual", "scheduler": "schedule", "catchup": "schedule", "retry": "retry", "rerun": "rerun", "webhook": "api", "subdag": "other", "": ""} {
		if got := triggerOf(in); got != want {
			t.Errorf("trigger %q: %q, want %q", in, got, want)
		}
	}
}

func TestRunID(t *testing.T) {
	long := strings.Repeat("a", 129)
	for in, ok := range map[string]bool{
		"deploy~r1": true, "a.b-c_d~E.1": true, strings.Repeat("a", 128) + "~" + strings.Repeat("b", 128): true,
		"deploy": false, "~r1": false, "deploy~": false, "a~b~c": false, "a b~r1": false, "a/b~r1": false, "a~b/c": false, "a~b%2Fc": false,
		long + "~r1": false, "a~" + long: false, "": false, "..~..": true,
	} {
		_, _, got := parseRunID(in)
		if got != ok {
			t.Errorf("%q: %v, want %v", in, got, ok)
		}
	}
	if dag, id, _ := parseRunID("deploy-receipts~r1"); dag != "deploy-receipts" || id != "r1" {
		t.Errorf("split: %s %s", dag, id)
	}
}

func TestRunConfig(t *testing.T) {
	for raw, want := range map[string]string{
		`{"url": "http://x", "kindLabels": {"Group": {"a": "b"}}}`:                                     "lowercase kind",
		`{"url": "http://x", "kindLabels": {"workflow": {"a": "b"}}}`:                                  "its DAG",
		`{"url": "http://x", "kindLabels": {"group": {}}}`:                                             "at least one label",
		`{"url": "http://x", "kindLabels": {"group": {"a": "{values.X}"}}}`:                            "kindLabels.group",
		`{"url": "http://x", "entityLabels": {"a": "{values.X}"}}`:                                     "entityLabels",
		`{"url": "http://x", "entityLabels": {"a": "{no}"}}`:                                           "unknown field",
		`{"url": "http://x", "match": {"not": [{}]}}`:                                                  "match.not[0]",
		`{"url": "http://x", "refresh": "soon"}`:                                                       "refresh: want",
		`{"url": "http://x", "refresh": "500ms"}`:                                                      "refresh: want",
		`{"url": "http://x", "runningRefresh": "2h"}`:                                                  "runningRefresh: want",
		`{"url": "http://x", "labels": {"a": "{values.X}"}, "entityLabels": {"b": "{name}"}}`:          "",
		`{"url": "http://x", "labels": {"a": "{spec.owner}"}}`:                                         "labels: a: {spec.owner} holds an entity ref",
		`{"url": "http://x", "entityLabels": {"s": "{spec.system}"}}`:                                  "entityLabels: s: {spec.system} holds an entity ref, such as system:default/x",
		`{"url": "http://x", "entityLabels": {"s": "{spec.system|name}"}}`:                             "",
		`{"url": "http://x", "entityLabels": {"s": "{spec.system}"}, "match": {"types": ["service"]}}`: "entityLabels: s: {spec.system} holds",
		`{"url": "http://x", "entityLabels": {"s": "{spec.system}"}, "match": {"kinds": ["user"]}}`:    "",
		`{"url": "http://x", "kindLabels": {"group": {"p": "{spec.parent}"}}}`:                         "kindLabels.group: p: {spec.parent} holds an entity ref",
		`{"url": "http://x", "kindLabels": {"user": {"p": "{spec.parent}"}}}`:                          "",
	} {
		_, err := readConfig([]byte(raw))
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: %v", raw, err)
		}
	}
	c, err := readConfig([]byte(`{"url": "http://x"}`))
	if err != nil || c.refresh != (refresh{15, 5}) || !reflect.DeepEqual(c.match.Kinds, []string{"component"}) {
		t.Errorf("defaults: %+v %v", c, err)
	}
}

func TestRuns(t *testing.T) {
	rw := newRunWorld(t)
	code, body := rw.get(runsPath + "?" + rcpt + "&limit=5&cursor=xyz%3D")
	if code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	ans := decode(t, body)
	items := itemsOf(t, body)
	// The run whose DAG name is not one this plugin can address is left out.
	if len(items) != 5 || ans["nextCursor"] != "abc=" || items["deploy-receipts~r1"] == nil {
		t.Fatalf("%d items: %s", len(items), body)
	}
	if !reflect.DeepEqual(ans["refresh"], map[string]any{"idle": 15.0, "running": 5.0}) {
		t.Errorf("refresh %v", ans["refresh"])
	}
	r1 := items["deploy-receipts~r1"]
	labels := r1["labels"].(map[string]any)
	if r1["status"] != "succeeded" || r1["title"] != "deploy-receipts" || r1["trigger"] != "manual" ||
		r1["workflow"] != "workflow:default/new-service" || r1["startedBy"] != "user:default/alice" ||
		r1["href"] != "https://dagu.example.com/dag-runs/deploy-receipts/r1" || r1["startedAt"] != "2026-11-06T20:37:56+09:00" ||
		r1["finishedAt"] != nil || r1["queuedAt"] == nil || labels["service"] != "receipts" {
		t.Errorf("r1 %v", r1)
	}
	q := rw.d.seen[0].URL.Query()
	if q.Get("labels") != "env=prod,service=receipts" || q.Get("limit") != "5" || q.Get("cursor") != "xyz=" {
		t.Errorf("Dagu asked %s", rw.d.seen[0].URL)
	}

	// A word Dagu has that the plugin does not, and a trigger too.
	_, body = rw.get(runsPath + "?" + rcpt + "&limit=100")
	items = itemsOf(t, body)
	for id, want := range map[string][2]string{
		"deploy-receipts~r2": {"running", ""}, "deploy-receipts~q1": {"queued", ""}, "deploy-receipts~w1": {"waiting", ""},
		"deploy-receipts~p1": {"failed", "partially succeeded"}, "deploy-receipts~a1": {"cancelled", "aborted"},
	} {
		got := items[id]
		if label, _ := got["statusLabel"].(string); got["status"] != want[0] || label != want[1] {
			t.Errorf("%s: %v", id, got)
		}
	}
	if len(items) != 7 {
		t.Errorf("%d runs, the one with a name this plugin cannot address should be left out: %s", len(items), body)
	}
	if items["deploy-receipts~p1"]["trigger"] != "other" || items["deploy-receipts~a1"]["trigger"] != nil {
		t.Errorf("triggers: %v %v", items["deploy-receipts~p1"], items["deploy-receipts~a1"])
	}

	// A Workflow's runs are its DAG's, found by name and not by labels.
	// It is listed from the DAG's own endpoint, so a DAG whose name contains
	// this one's is not in the page.
	rw.d.runs = append(rw.d.runs, fakeRun{"pre-create-service-2", "x1", "succeeded", "manual", nil})
	_, body = rw.get(runsPath + "?entity=workflow:default/new-service")
	if got := itemsOf(t, body); len(got) != 1 || got["create-service~wf1"] == nil {
		t.Errorf("workflow runs: %s", body)
	}
	if u := rw.d.seen[len(rw.d.seen)-1].URL; u.Path != "/api/v1/dag-runs/create-service" || u.Query().Has("name") || u.Query().Has("labels") {
		t.Errorf("workflow asked %s", u)
	}
	// A kind with labels of its own.
	rw.configure(t, map[string]any{"match": map[string]any{"kinds": []string{"group"}}, "kindLabels": map[string]any{"group": map[string]string{"team": "{name}"}}})
	rw.d.runs = append([]fakeRun{{"team-job", "g1", "succeeded", "manual", []string{"team=receipts"}}}, rw.d.runs...)
	if _, body = rw.get(runsPath + "?entity=group:default/receipts"); len(itemsOf(t, body)) != 1 {
		t.Errorf("group runs: %s", body)
	}
}

// TestRunsNoLabels: an entity without the fields the labels need gets no
// runs, and Dagu is not asked: an empty filter would list every run.
func TestRunsNoLabels(t *testing.T) {
	rw := newRunWorld(t)
	rw.configure(t, map[string]any{"entityLabels": map[string]string{"env": "{labels.env}"}})
	n := len(rw.d.seen)
	code, body := rw.get(runsPath + "?entity=component:default/bare")
	if code != 200 || body != `{"items":[],"refresh":{"idle":15,"running":5}}`+"\n" || len(rw.d.seen) != n {
		t.Errorf("%d %s, Dagu asked %d times", code, body, len(rw.d.seen)-n)
	}
	rw.configure(t, map[string]any{"entityLabels": nil})
	if code, body = rw.get(runsPath + "?" + rcpt); code != 200 || len(itemsOf(t, body)) != 0 || len(rw.d.seen) != n {
		t.Errorf("no entityLabels: %d %s", code, body)
	}
}

// TestRunsOutsideMatch: a template such as {name} finds the runs of any
// entity with that name, so an entity match does not select has none, and a
// group named like a component cannot see its runs.
func TestRunsOutsideMatch(t *testing.T) {
	rw := newRunWorld(t)
	const group = "entity=group:default/receipts"
	n := len(rw.d.seen)
	if code, body := rw.get(runsPath + "?" + group); code != 200 || len(itemsOf(t, body)) != 0 || len(rw.d.seen) != n {
		t.Errorf("group list: %d %s, Dagu asked %d times", code, body, len(rw.d.seen)-n)
	}
	for _, path := range []string{
		runsPath + "/deploy-receipts~r1?" + group,
		runsPath + "/deploy-receipts~r1/log?" + group,
		runsPath + "/deploy-receipts~r1/log/file?" + group,
		runsPath + "/deploy-receipts~r1/steps/build/outputs?" + group,
	} {
		if code, body := rw.get(path); code != 404 {
			t.Errorf("%s: %d %s", path, code, body)
		}
	}
	if code, body := rw.act("deploy-receipts~r1", `{"entity": "group:default/receipts", "action": "rerun"}`); code != 404 || len(rw.d.acted) != 0 {
		t.Errorf("group rerun: %d %s", code, body)
	}
	// What match says, not the kind: types, annotations and not apply.
	rw.configure(t, map[string]any{"match": map[string]any{"kinds": []string{"component"}, "not": []map[string]any{{"types": []string{"library"}}}}})
	if _, body := rw.get(runsPath + "?" + rcpt); len(itemsOf(t, body)) == 0 {
		t.Errorf("a match with not: %s", body)
	}
	rw.configure(t, map[string]any{"match": map[string]any{"kinds": []string{"component"}, "types": []string{"service"}}})
	if _, body := rw.get(runsPath + "?" + rcpt); len(itemsOf(t, body)) != 0 {
		t.Errorf("a type that does not match: %s", body)
	}
	// The default match is components, so a Workflow has none until it is in.
	rw.configure(t, map[string]any{"match": nil})
	if _, body := rw.get(runsPath + "?entity=workflow:default/new-service"); len(itemsOf(t, body)) != 0 {
		t.Errorf("a workflow with the default match: %s", body)
	}
	if _, body := rw.get(runsPath + "?" + rcpt); len(itemsOf(t, body)) == 0 {
		t.Errorf("a component with the default match: %s", body)
	}
	// A Workflow of another engine has no runs here, though its name would
	// find some.
	rw.configure(t, nil)
	rw.d.runs = append([]fakeRun{{"x", "x1", "succeeded", "manual", []string{"workflow=argo-one"}}}, rw.d.runs...)
	n = len(rw.d.seen)
	if code, body := rw.get(runsPath + "?entity=workflow:default/argo-one"); code != 200 || len(itemsOf(t, body)) != 0 || len(rw.d.seen) != n {
		t.Errorf("another engine's workflow: %d %s", code, body)
	}
	if code, _ := rw.get(runsPath + "/x~x1?entity=workflow:default/argo-one"); code != 404 {
		t.Errorf("another engine's workflow, run: %d", code)
	}
}

// TestRunsOfAnotherEntity: a run that is not the entity's is not found on
// every operation, the same answer as one that is not there.
func TestRunsOfAnotherEntity(t *testing.T) {
	rw := newRunWorld(t)
	const other = "entity=component:default/other"
	n := len(rw.d.acted)
	for _, id := range []string{"deploy-receipts~r1", "deploy-receipts~nope", "nope~r1", "deploy-other~o1x"} {
		for _, path := range []string{
			runsPath + "/" + id + "?" + other,
			runsPath + "/" + id + "/log?" + other,
			runsPath + "/" + id + "/log/file?" + other,
			runsPath + "/" + id + "/steps/build/outputs?" + other,
		} {
			if code, body := rw.get(path); code != 404 {
				t.Errorf("%s: %d %s", path, code, body)
			}
		}
		if code, body := rw.act(id, `{"entity": "component:default/other", "action": "delete"}`); code != 404 {
			t.Errorf("%s act: %d %s", id, code, body)
		}
	}
	// Dagu's name filter is a prefix match: a shorter name is not the run.
	rw.d.reads["deploy-rec/r1"] = rw.d.reads["deploy-receipts/r1"] // so only the plugin can refuse it
	if code, body := rw.get(runsPath + "/deploy-rec~r1?" + rcpt); code != 404 {
		t.Errorf("a prefix of the DAG's name: %d %s", code, body)
	}
	// Its own run is found, and receipts' is not found through it.
	if code, body := rw.get(runsPath + "/deploy-other~o1?" + other); code != 200 || !strings.Contains(body, `"deploy-other~o1"`) {
		t.Errorf("own run: %d %s", code, body)
	}
	if code, _ := rw.get(runsPath + "/deploy-other~o1?" + rcpt); code != 404 {
		t.Errorf("another's run: %d", code)
	}
	if len(rw.d.acted) != n {
		t.Errorf("Dagu was acted on: %v", rw.d.acted)
	}
}

func TestBadRunIDs(t *testing.T) {
	rw := newRunWorld(t)
	for _, id := range []string{"deploy-receipts", "a~b~c", "~r1", "deploy-receipts~", "deploy%20receipts~r1", "a%2Fb~r1", "deploy-receipts~r1~x"} {
		for _, path := range []string{
			runsPath + "/" + id + "?" + rcpt,
			runsPath + "/" + id + "/log?" + rcpt,
			runsPath + "/" + id + "/log/file?" + rcpt,
			runsPath + "/" + id + "/steps/build/outputs?" + rcpt,
		} {
			if code, body := rw.get(path); code != 404 {
				t.Errorf("%s: %d %s", path, code, body)
			}
		}
		if code, body := rw.act(id, actionBody("delete")); code != 404 {
			t.Errorf("%s act: %d %s", id, code, body)
		}
	}
	if len(rw.d.seen) != 0 || len(rw.d.acted) != 0 {
		t.Errorf("Dagu was asked: %d reads, %v", len(rw.d.seen), rw.d.acted)
	}
}

func TestRunBadRequests(t *testing.T) {
	rw := newRunWorld(t)
	run := runsPath + "/deploy-receipts~r1"
	for _, tc := range []struct {
		name, path string
		code       int
	}{
		{"no entity", runsPath, 400},
		{"bad entity", runsPath + "?entity=nope", 400},
		{"upper kind", runsPath + "?entity=Component:default/receipts", 400},
		{"limit 0", runsPath + "?" + rcpt + "&limit=0", 400},
		{"limit 101", runsPath + "?" + rcpt + "&limit=101", 400},
		{"limit x", runsPath + "?" + rcpt + "&limit=x", 400},
		{"cursor", runsPath + "?" + rcpt + "&cursor=a%20b", 400},
		{"run, no entity", run, 400},
		{"missing entity", runsPath + "?entity=component:default/missing", 404},
		{"missing entity, run", run + "?entity=component:default/missing", 404},
		{"bad step", run + "/log?" + rcpt + "&step=a%2Fb", 400},
		{"bad stream", run + "/log?" + rcpt + "&step=build&stream=both", 400},
		{"bad stream, file", run + "/log/file?" + rcpt + "&step=build&stream=both", 400},
		{"offset -1", run + "/log?" + rcpt + "&offset=-1", 400},
		{"offset x", run + "/log?" + rcpt + "&offset=x", 400},
		{"outputs, bad step", run + "/steps/" + strings.Repeat("a", 257) + "/outputs?" + rcpt, 400},
		{"outputs, no such step", run + "/steps/lint/outputs?" + rcpt, 404},
		{"stderr of the run", run + "/log?" + rcpt + "&stream=stderr", 404},
		{"no such log", run + "/log?" + rcpt + "&step=lint", 404},
	} {
		if code, body := rw.get(tc.path); code != tc.code {
			t.Errorf("%s: %d %s, want %d", tc.name, code, body, tc.code)
		}
	}
	for name, body := range map[string]string{
		"not json":      `{`,
		"extra field":   `{"entity": "` + rcptRef + `", "action": "stop", "x": 1}`,
		"no entity":     `{"action": "stop"}`,
		"bad entity":    `{"entity": "nope", "action": "stop"}`,
		"unknown":       `{"entity": "` + rcptRef + `", "action": "explode"}`,
		"no action":     `{"entity": "` + rcptRef + `"}`,
		"two documents": actionBody("delete") + actionBody("delete"),
		"huge":          `{"entity": "` + rcptRef + `", "action": "stop", "current": false, "x": "` + strings.Repeat("a", 5000) + `"}`,
	} {
		if code, out := rw.act("deploy-receipts~r1", body); code != 400 {
			t.Errorf("%s: %d %s", name, code, out)
		}
	}
	if len(rw.d.acted) != 0 {
		t.Errorf("acted: %v", rw.d.acted)
	}
}

// TestRunErrors: who may not, what is down, and what is not configured.
func TestRunErrors(t *testing.T) {
	fresh := &world{s: newServer(testToken, testDB(t, t.TempDir()))}
	if rec := fresh.call("GET", runsPath+"?"+rcpt, ""); rec.Code != 503 {
		t.Errorf("not configured: %d", rec.Code)
	}
	if rec := fresh.call("POST", runsPath+"/a~b/actions", actionBody("stop")); rec.Code != 503 {
		t.Errorf("not configured, action: %d", rec.Code)
	}
	rw := newRunWorld(t)
	for _, c := range []struct{ method, path string }{{"GET", runsPath + "?" + rcpt}, {"GET", runsPath + "/deploy-receipts~r1?" + rcpt}, {"POST", runsPath + "/deploy-receipts~r1/actions"}} {
		req := httptest.NewRequest(c.method, c.path, strings.NewReader(actionBody("delete")))
		req.Header.Set("Authorization", "Bearer "+testToken)
		rec := httptest.NewRecorder()
		contracts.Handler(rw.s).ServeHTTP(rec, req)
		if rec.Code != 401 {
			t.Errorf("%s no identity: %d", c.path, rec.Code)
		}
	}
	rw.allow = false
	for _, path := range []string{runsPath + "?" + rcpt, runsPath + "/deploy-receipts~r1?" + rcpt, runsPath + "/deploy-receipts~r1/log?" + rcpt, runsPath + "/deploy-receipts~r1/steps/build/outputs?" + rcpt} {
		if code, body := rw.get(path); code != 403 {
			t.Errorf("denied %s: %d %s", path, code, body)
		}
	}
	if code, body := rw.act("deploy-receipts~r1", actionBody("delete")); code != 403 || len(rw.d.acted) != 0 {
		t.Errorf("denied action: %d %s", code, body)
	}
	rw.allow, rw.noPerm = true, true
	for _, path := range []string{runsPath + "?" + rcpt, runsPath + "/deploy-receipts~r1?" + rcpt} {
		if code, body := rw.get(path); code != 503 {
			t.Errorf("permissions down %s: %d %s", path, code, body)
		}
	}
	if code, body := rw.act("deploy-receipts~r1", actionBody("delete")); code != 503 {
		t.Errorf("permissions down, action: %d %s", code, body)
	}
	rw.noPerm = false
	rw.d.failList = 500
	if code, body := rw.get(runsPath + "?" + rcpt); code != 503 {
		t.Errorf("Dagu down, list: %d %s", code, body)
	}
	if code, body := rw.get(runsPath + "/deploy-receipts~r1?" + rcpt); code != 503 {
		t.Errorf("Dagu down, run: %d %s", code, body)
	}
	if code, body := rw.act("deploy-receipts~r1", actionBody("delete")); code != 503 {
		t.Errorf("Dagu down, action: %d %s", code, body)
	}
	rw.d.failList = 0
	rw.noCatalog = true
	rw.s.core = ""
	if code, body := rw.get(runsPath + "?" + rcpt); code != 503 {
		t.Errorf("no core: %d %s", code, body)
	}
}

// TestRunListChecks: the list asks each permission once, not once per run;
// only a waiting run's approval is checked again, with its context, as
// deciding it would be.
func TestRunListChecks(t *testing.T) {
	rw := newRunWorld(t)
	rw.get(runsPath + "?" + rcpt + "&limit=100")
	var asked []string
	for _, c := range rw.checks {
		if _, ok := c["context"]; ok && c["permission"] == permWaitUse {
			continue
		}
		asked = append(asked, c["permission"].(string))
	}
	slices.Sort(asked)
	if !reflect.DeepEqual(asked, []string{"workflow.run.delete", "workflow.run.read", "workflow.run.start", "workflow.run.stop", "workflow.wait.use"}) {
		t.Errorf("asked %v", asked)
	}
}

// TestRunActionsOffered: the actions of a run are the permissions the user
// holds and the run's state, not the permissions alone.
func TestRunActionsOffered(t *testing.T) {
	rw := newRunWorld(t)
	want := map[string][]string{
		"deploy-receipts~r1": {"rerun", "delete"},
		"deploy-receipts~r2": {"stop"},
		"deploy-receipts~w1": {"stop"},
		"deploy-receipts~q1": {"cancel"},
		"deploy-receipts~f1": {"retry", "rerun", "delete"},
		"deploy-receipts~p1": {"retry", "rerun", "delete"},
		"deploy-receipts~a1": {"retry", "rerun", "delete"},
	}
	check := func(label string, want map[string][]string) {
		t.Helper()
		_, body := rw.get(runsPath + "?" + rcpt + "&limit=100")
		items := itemsOf(t, body)
		for id, w := range want {
			got := strs(items[id]["actions"])
			if got == nil {
				got = []string{}
			}
			if !reflect.DeepEqual(got, w) && !(len(got) == 0 && len(w) == 0) {
				t.Errorf("%s: %s: %v, want %v", label, id, got, w)
			}
		}
		// The detail says the same of the same run.
		for id, w := range want {
			_, body := rw.get(runsPath + "/" + id + "?" + rcpt)
			if got := decode(t, body)["actions"].([]any); len(got) != len(w) {
				t.Errorf("%s: detail %s: %v, want %v", label, id, got, w)
			}
		}
	}
	check("all", want)
	for deny, drop := range map[string][]string{
		"workflow.run.stop":   {"stop", "cancel"},
		"workflow.run.start":  {"retry", "rerun"},
		"workflow.run.delete": {"delete"},
	} {
		rw.denied = map[string]bool{deny: true}
		w := map[string][]string{}
		for id, as := range want {
			w[id] = slices.DeleteFunc(slices.Clone(as), func(a string) bool { return slices.Contains(drop, a) })
		}
		check("without "+deny, w)
	}
}

func TestRunDetail(t *testing.T) {
	rw := newRunWorld(t)
	code, body := rw.get(runsPath + "/deploy-receipts~r1?" + rcpt)
	if code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	// Paths on Dagu's host and executor settings are not passed on.
	for _, leak := range []string{"/var/dagu", "/home/dagu", "executorConfig", "docker"} {
		if strings.Contains(body, leak) {
			t.Errorf("answer has %q: %s", leak, body)
		}
	}
	ans := decode(t, body)
	if ans["id"] != "deploy-receipts~r1" || ans["status"] != "succeeded" || ans["queuedAt"] != nil ||
		!reflect.DeepEqual(ans["params"], map[string]any{"VERSION": "1.4.2", "ENV": "prod"}) ||
		!reflect.DeepEqual(ans["refresh"], map[string]any{"idle": 15.0, "running": 5.0}) ||
		!reflect.DeepEqual(ans["logs"], map[string]any{"run": true, "steps": true}) ||
		!reflect.DeepEqual(ans["outputs"], map[string]any{"image": "registry.local/receipts:1.4.2", "count": "3"}) {
		t.Fatalf("answer %s", body)
	}
	steps := ans["steps"].([]any)
	if len(steps) != 5 {
		t.Fatalf("steps %s", body)
	}
	by := map[string]map[string]any{}
	for _, s := range steps {
		m := s.(map[string]any)
		by[m["id"].(string)] = m
	}
	details := func(step string) map[string][]string {
		out := map[string][]string{}
		for _, d := range by[step]["detail"].([]any) {
			m := d.(map[string]any)
			out[m["label"].(string)] = append(out[m["label"].(string)], m["value"].(string)+"|"+fmt.Sprint(m["format"]))
		}
		return out
	}
	build, deploy, nightly := by["build"], by["deploy"], by["nightly"]
	if build["status"] != "succeeded" || build["outputs"] != true || build["description"] != "Build the image" || build["depends"] != nil {
		t.Errorf("build %v", build)
	}
	if d := details("build"); !reflect.DeepEqual(d["Command"], []string{"make image 'TAG=a b'|code"}) || !reflect.DeepEqual(d["Output variable"], []string{"IMAGE|text"}) || !reflect.DeepEqual(d["Step id"], []string{"b|text"}) {
		t.Errorf("build detail %v", d)
	}
	// Dagu names what a step waits for by id or name; here it is by name.
	if deploy["status"] != "not_started" || deploy["startedAt"] != nil || !reflect.DeepEqual(strs(deploy["depends"]), []string{"build"}) || deploy["outputs"] != nil {
		t.Errorf("deploy %v", deploy)
	}
	if d := details("deploy"); !reflect.DeepEqual(d["Precondition"], []string{"$ENV == prod|text"}) || !reflect.DeepEqual(d["Timeout"], []string{"60s|text"}) || !reflect.DeepEqual(d["Script"], []string{"kubectl apply|code"}) {
		t.Errorf("deploy detail %v", d)
	}
	if nightly["status"] != "running" || nightly["retryCount"] != 2.0 || nightly["children"] != nil {
		t.Errorf("nightly %v", nightly)
	}
	if d := details("nightly"); !reflect.DeepEqual(d["Calls"], []string{"cleanup|text"}) || !reflect.DeepEqual(d["Call parameters"], []string{"AGE=3|code"}) || !reflect.DeepEqual(d["Sub-run"], []string{"cleanup s1|text"}) {
		t.Errorf("nightly detail %v", d)
	}
	if by["lint"]["status"] != "skipped" || by["odd"]["status"] != "failed" || by["odd"]["error"] != "boom" {
		t.Errorf("lint, odd %v %v", by["lint"], by["odd"])
	}
	handlers := ans["handlers"].([]any)
	if len(handlers) != 1 || handlers[0].(map[string]any)["id"] != "notify" {
		t.Errorf("handlers %v", handlers)
	}
	if d := handlers[0].(map[string]any)["detail"].([]any); d[0].(map[string]any)["value"] != "On success" || len(d) != 2 {
		t.Errorf("handler detail %v", d)
	}

	// Params that cannot be told apart are one line.
	rw.d.reads["deploy-receipts/r1"] = strings.Replace(rw.d.reads["deploy-receipts/r1"], "VERSION=1.4.2 ENV=prod", "REASON=make it so ENV=prod", 1)
	_, body = rw.get(runsPath + "/deploy-receipts~r1?" + rcpt)
	if p := decode(t, body)["params"]; !reflect.DeepEqual(p, map[string]any{"params": "REASON=make it so ENV=prod"}) {
		t.Errorf("params %v", p)
	}
	for in, want := range map[string]map[string]string{
		"":              nil,
		"A=1 B=":        {"A": "1", "B": ""},
		"A=1 A=2":       {"params": "A=1 A=2"},
		"a b":           {"params": "a b"},
		"1A=1":          {"params": "1A=1"},
		"A=x=y":         {"A": "x=y"},
		"  A=1   B=2  ": {"A": "1", "B": "2"},
	} {
		if got := parseParams(in); !reflect.DeepEqual(got, want) {
			t.Errorf("params %q: %v, want %v", in, got, want)
		}
	}

	// A user who may not read logs sees none, and the rest.
	rw.denied = map[string]bool{"workflow.log.read": true}
	_, body = rw.get(runsPath + "/deploy-receipts~r1?" + rcpt)
	if got := decode(t, body); got["logs"] != nil || got["steps"] == nil {
		t.Errorf("no log permission: %s", body)
	}
	// A refresh of 0s on either is left out.
	rw.denied = nil
	for _, extra := range []map[string]any{{"refresh": "0s"}, {"runningRefresh": "0s"}} {
		rw.configure(t, extra)
		_, body = rw.get(runsPath + "/deploy-receipts~r1?" + rcpt)
		_, list := rw.get(runsPath + "?" + rcpt)
		if decode(t, body)["refresh"] != nil || decode(t, list)["refresh"] != nil {
			t.Errorf("%v: refresh is there: %s %s", extra, body, list)
		}
	}
	rw.configure(t, map[string]any{"refresh": "1m", "runningRefresh": "2s"})
	_, body = rw.get(runsPath + "/deploy-receipts~r1?" + rcpt)
	if !reflect.DeepEqual(decode(t, body)["refresh"], map[string]any{"idle": 60.0, "running": 2.0}) {
		t.Errorf("refresh: %s", body)
	}
}

func TestStepOutputs(t *testing.T) {
	rw := newRunWorld(t)
	code, body := rw.get(runsPath + "/deploy-receipts~r1/steps/build/outputs?" + rcpt)
	if code != 200 || !reflect.DeepEqual(decode(t, body)["outputs"], map[string]any{"IMAGE": "registry.local/receipts:1.4.2", "TAG": "1.4.2"}) {
		t.Errorf("%d %s", code, body)
	}
}

func TestRunLogs(t *testing.T) {
	rw := newRunWorld(t)
	log := make([]string, 2500)
	for i := range log {
		log[i] = "line " + strconv.Itoa(i)
	}
	log[7] = strings.Repeat("é", 20000)
	rw.d.logs["deploy-receipts/r1/steps/build/log|stderr"] = log
	rw.d.logs["deploy-receipts/r1/steps/build/log|stdout"] = log[:3]
	base := runsPath + "/deploy-receipts~r1/log?" + rcpt + "&step=build"
	page := func(q string) (int, struct {
		From, Total int
		Lines       []string
	}) {
		code, body := rw.get(base + q)
		var p struct {
			From, Total int
			Lines       []string
		}
		json.Unmarshal([]byte(body), &p)
		return code, p
	}

	// The end of a step's stderr, numbered from where it is in the log.
	code, p := page("&stream=stderr")
	if q := rw.d.seen[len(rw.d.seen)-1].URL.Query(); code != 200 || p.From != 1500 || p.Total != 2500 || len(p.Lines) != 1000 || p.Lines[0] != "line 1500" || p.Lines[999] != "line 2499" ||
		q.Get("tail") != "1000" || q.Get("stream") != "stderr" || q.Has("offset") {
		t.Errorf("tail: %d from %d total %d lines %d, asked %v", code, p.From, p.Total, len(p.Lines), q)
	}
	// From a line on, counted from 0; the long line is cut on a character.
	code, p = page("&stream=stderr&offset=5")
	if q := rw.d.seen[len(rw.d.seen)-1].URL.Query(); code != 200 || p.From != 5 || len(p.Lines) != 1000 || p.Lines[0] != "line 5" || p.Lines[2] != strings.Repeat("é", 8192) ||
		q.Get("offset") != "6" || q.Get("limit") != "1000" || q.Has("tail") {
		t.Errorf("from a line: %d from %d lines %d, asked %v", code, p.From, len(p.Lines), q)
	}
	code, p = page("&stream=stderr&offset=2400")
	if code != 200 || p.From != 2400 || len(p.Lines) != 100 || p.Lines[99] != "line 2499" || p.Total != 2500 {
		t.Errorf("last page: %d from %d lines %d", code, p.From, len(p.Lines))
	}
	// Past the end: no lines, from the end.
	code, p = page("&stream=stderr&offset=9000")
	if code != 200 || p.From != 2500 || len(p.Lines) != 0 || p.Total != 2500 {
		t.Errorf("past the end: %d %+v", code, p)
	}
	// The default stream is stdout.
	code, p = page("")
	if code != 200 || p.From != 0 || p.Total != 3 || len(p.Lines) != 3 {
		t.Errorf("stdout: %d %+v", code, p)
	}
	// The run's own log.
	code, body := rw.get(runsPath + "/deploy-receipts~r1/log?" + rcpt)
	var rp struct {
		From, Total int
		Lines       []string
	}
	json.Unmarshal([]byte(body), &rp)
	if q := rw.d.seen[len(rw.d.seen)-1].URL; code != 200 || rp.From != 0 || rp.Total != 2 || rp.Lines[1] != "DAG run finished" || q.Query().Has("stream") {
		t.Errorf("run log: %d %s, asked %s", code, body, q)
	}
	if code, body = rw.get(runsPath + "/deploy-receipts~r1/log/file?" + rcpt + "&step=build&stream=stdout"); code != 200 || body != "line 1\nline 2\n" {
		t.Errorf("log file: %d %q", code, body)
	}
	rec := rw.call("GET", runsPath+"/deploy-receipts~r1/log/file?"+rcpt+"&step=build&stream=stdout", "")
	if d := rec.Header().Get("Content-Disposition"); d != `attachment; filename="deploy-receipts_r1-build-stdout.log"` || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain") {
		t.Errorf("headers %v", rec.Header())
	}

	// Logs and step outputs need their own permission, and the run's.
	rw.denied = map[string]bool{"workflow.log.read": true}
	for _, path := range []string{base + "&stream=stdout", runsPath + "/deploy-receipts~r1/log/file?" + rcpt, runsPath + "/deploy-receipts~r1/log?" + rcpt, runsPath + "/deploy-receipts~r1/steps/build/outputs?" + rcpt} {
		if code, body := rw.get(path); code != 403 {
			t.Errorf("no log permission %s: %d %s", path, code, body)
		}
	}
	rw.denied = map[string]bool{"workflow.run.read": true}
	if code, body := rw.get(base + "&stream=stdout"); code != 403 {
		t.Errorf("no run permission: %d %s", code, body)
	}
}

func TestRunActions(t *testing.T) {
	rw := newRunWorld(t)
	for _, tc := range []struct {
		id, action, want string
	}{
		{"deploy-receipts~r2", "stop", "POST /api/v1/dag-runs/deploy-receipts/r2/stop "},
		{"deploy-receipts~q1", "cancel", "GET /api/v1/dag-runs/deploy-receipts/q1/dequeue "},
		{"deploy-receipts~f1", "retry", `POST /api/v1/dag-runs/deploy-receipts/f1/retry {"dagRunId":"f1"}`},
		{"deploy-receipts~r1", "rerun", `POST /api/v1/dag-runs/deploy-receipts/r1/reschedule {"useCurrentDagFile":false}`},
	} {
		rw.d.acted = nil
		code, body := rw.act(tc.id, actionBody(tc.action))
		if code != 200 || len(rw.d.acted) != 1 || rw.d.acted[0] != tc.want {
			t.Errorf("%s: %d %s, Dagu asked %q", tc.action, code, body, rw.d.acted)
		}
		// A run as it is now, with what may be done next.
		got := decode(t, body)
		wantID := tc.id
		if tc.action == "rerun" {
			wantID = "deploy-receipts~new1" // the new run, with its own id
		}
		if got["id"] != wantID {
			t.Errorf("%s: answered %v, want %s", tc.action, got["id"], wantID)
		}
	}
	// A rerun Dagu has queued but does not list yet is still the new run.
	rw.d.slow = true
	if code, body := rw.act("deploy-receipts~r1", actionBody("rerun")); code != 200 {
		t.Errorf("unlisted rerun: %d %s", code, body)
	} else if got := decode(t, body); got["id"] != "deploy-receipts~new2" || got["status"] != "queued" || got["trigger"] != "rerun" || got["workflow"] == nil {
		t.Errorf("unlisted rerun: %s", body)
	}
	rw.d.slow = false
	if code, body := rw.act("deploy-receipts~r1", `{"entity": "`+rcptRef+`", "action": "rerun", "current": true}`); code != 200 || !strings.HasSuffix(rw.d.acted[len(rw.d.acted)-1], `{"useCurrentDagFile":true}`) {
		t.Errorf("rerun current: %d %s, asked %q", code, body, rw.d.acted)
	}
	// current is for a rerun; another action ignores it.
	rw.d.acted = nil
	if code, body := rw.act("deploy-receipts~r2", `{"entity": "`+rcptRef+`", "action": "stop", "current": true}`); code != 200 || len(rw.d.acted) != 1 {
		t.Errorf("stop current: %d %s", code, body)
	}
	rw.d.acted = nil
	if code, body := rw.act("deploy-receipts~r1", actionBody("delete")); code != 204 || body != "" || rw.d.acted[0] != "DELETE /api/v1/dag-runs/deploy-receipts/r1 " {
		t.Errorf("delete: %d %q %q", code, body, rw.d.acted)
	}

	// A state that forbids the action is refused before Dagu is asked.
	rw.d.acted = nil
	for _, c := range []struct{ id, action string }{{"deploy-receipts~r1", "stop"}, {"deploy-receipts~r1", "cancel"}, {"deploy-receipts~r1", "retry"}, {"deploy-receipts~r2", "rerun"}, {"deploy-receipts~r2", "delete"}, {"deploy-receipts~q1", "retry"}, {"deploy-receipts~w1", "delete"}} {
		if code, body := rw.act(c.id, actionBody(c.action)); code != 409 || !strings.Contains(body, `"state"`) {
			t.Errorf("%s %s: %d %s", c.id, c.action, code, body)
		}
	}
	if len(rw.d.acted) != 0 {
		t.Errorf("Dagu was asked: %v", rw.d.acted)
	}
	// Dagu's own refusal comes back as a conflict, with its message.
	rw.d.refuse["/retry"] = 409
	if code, body := rw.act("deploy-receipts~f1", actionBody("retry")); code != 409 || !strings.Contains(body, "still running") {
		t.Errorf("Dagu refuses: %d %s", code, body)
	}
	rw.d.refuse["/retry"] = 401
	if code, body := rw.act("deploy-receipts~f1", actionBody("retry")); code != 503 {
		t.Errorf("Dagu refuses the key: %d %s", code, body)
	}
	rw.d.refuse["/retry"] = 500
	if code, body := rw.act("deploy-receipts~f1", actionBody("retry")); code != 503 {
		t.Errorf("Dagu fails: %d %s", code, body)
	}
	delete(rw.d.refuse, "/retry")

	// Without the permission nothing is done.
	for perm, c := range map[string]struct{ id, action string }{
		"workflow.run.stop":   {"deploy-receipts~r2", "stop"},
		"workflow.run.start":  {"deploy-receipts~f1", "retry"},
		"workflow.run.delete": {"deploy-receipts~r1", "delete"},
	} {
		rw.d.acted = nil
		rw.denied = map[string]bool{perm: true}
		if code, body := rw.act(c.id, actionBody(c.action)); code != 403 || len(rw.d.acted) != 0 {
			t.Errorf("without %s: %d %s", perm, code, body)
		}
	}
	rw.denied = nil
	// An action this engine does not offer is 422, before anyone is asked.
	saved := actions[workflowruns.ActionDelete]
	delete(actions, workflowruns.ActionDelete)
	t.Cleanup(func() { actions[workflowruns.ActionDelete] = saved })
	if code, body := rw.act("deploy-receipts~r1", actionBody("delete")); code != 422 {
		t.Errorf("not offered: %d %s", code, body)
	}
}

// TestRerunAnswersTheOriginal: when Dagu does not say which run is new, the
// run is answered as it was.
func TestRerunAnswersTheOriginal(t *testing.T) {
	rw := newRunWorld(t)
	hook := rw.hook
	rw.hook = func(w http.ResponseWriter, r *http.Request) bool {
		if strings.HasSuffix(r.URL.Path, "/reschedule") {
			rw.d.seen = append(rw.d.seen, r)
			w.WriteHeader(200) // no body
			return true
		}
		return hook(w, r)
	}
	code, body := rw.act("deploy-receipts~r1", actionBody("rerun"))
	if code != 200 || decode(t, body)["id"] != "deploy-receipts~r1" {
		t.Errorf("%d %s", code, body)
	}
}

// TestActionContext: an action is checked twice, first without context, then
// with the run's labels as Dagu has them, so a change freeze cannot be
// bypassed by acting on a production run.
func TestActionContext(t *testing.T) {
	rw := newRunWorld(t)
	// By ref: the permission provider reads the entity in full.
	target := map[string]any{"ref": "component:default/receipts"}
	for _, c := range []struct{ id, action string }{{"deploy-receipts~r1", "rerun"}, {"deploy-receipts~f1", "retry"}, {"deploy-receipts~r2", "stop"}, {"deploy-receipts~r1", "delete"}, {"deploy-receipts~q1", "cancel"}} {
		rw.checks = nil
		if code, body := rw.act(c.id, actionBody(c.action)); code != 200 && code != 204 {
			t.Fatalf("%s: %d %s", c.action, code, body)
		}
		last := rw.checks[len(rw.checks)-1]
		withContext := 0
		for _, ch := range rw.checks {
			if _, ok := ch["context"]; ok {
				withContext++
			}
		}
		if withContext != 1 {
			t.Errorf("%s: %d checks have context: %v", c.action, withContext, rw.checks)
		}
		cx, _ := last["context"].(map[string]any)
		wantLabels := map[string]any{"service": "receipts", "env": "prod", "started-by": "default/alice", "kigumi-workflow": "default/new-service"}
		if !reflect.DeepEqual(cx["labels"], wantLabels) || !reflect.DeepEqual(cx["target"], target) || !reflect.DeepEqual(cx["entities"], []any{target}) || cx["fields"] != nil {
			t.Errorf("%s: context %v", c.action, cx)
		}
		// A retry or rerun starts the run again: the policy is told which.
		if trigger, _ := cx["trigger"].(string); (c.action == "retry" || c.action == "rerun") != (trigger == c.action) || (trigger != "" && trigger != c.action) {
			t.Errorf("%s: trigger %q", c.action, trigger)
		}
	}
	// On a Workflow's runs, the Workflow is neither target nor among the
	// entities; the labels apply.
	rw.checks = nil
	if code, body := rw.act("create-service~wf1", `{"entity": "workflow:default/new-service", "action": "rerun"}`); code != 200 {
		t.Fatalf("workflow rerun: %d %s", code, body)
	}
	cx, _ := rw.checks[len(rw.checks)-1]["context"].(map[string]any)
	if !reflect.DeepEqual(cx, map[string]any{"labels": map[string]any{"workflow": "new-service", "started-by": "default/alice"}, "trigger": "rerun"}) {
		t.Errorf("workflow: context %v", cx)
	}
	// A policy that forbids it stops every action before Dagu acts.
	rw.denyRun = true
	for _, c := range []struct{ id, action string }{{"deploy-receipts~r1", "rerun"}, {"deploy-receipts~f1", "retry"}, {"deploy-receipts~r2", "stop"}, {"deploy-receipts~r1", "delete"}, {"deploy-receipts~q1", "cancel"}} {
		rw.d.acted = nil
		if code, body := rw.act(c.id, actionBody(c.action)); code != 403 || !strings.Contains(body, "a policy forbids") || len(rw.d.acted) != 0 {
			t.Errorf("%s frozen: %d %s, Dagu acted %v", c.action, code, body, rw.d.acted)
		}
	}
	rw.denyRun = false
	// The plain reads carry no context, but whether a waiting run's
	// approval can be decided, which is the decision's own check.
	rw.checks = nil
	rw.get(runsPath + "?" + rcpt)
	rw.get(runsPath + "/deploy-receipts~r1?" + rcpt)
	for _, c := range rw.checks {
		if _, ok := c["context"]; ok && c["permission"] != permWaitUse {
			t.Errorf("a read check has context: %v", c)
		}
	}
}

// TestRunChecksByRef: every permission check about an entity's runs names
// the entity by ref, never the user's view, which leaves out refs to
// entities they may not read, such as its Environment: the permission
// provider reads it in full, so a change freeze stops a rerun of a
// production service whoever asks.
func TestRunChecksByRef(t *testing.T) {
	rw := newRunWorld(t)
	full := strings.Replace(receiptsEntity, `"spec": {`, `"spec": {"environment": "environment:ops/prod", `, 1)
	rw.full = map[string]string{"component/default/receipts": full}
	want := map[string]any{"ref": "component:default/receipts"}
	const run = runsPath + "/deploy-receipts~r1"
	for _, c := range []struct{ method, path, body string }{
		{"GET", runsPath + "?" + rcpt, ""},
		{"GET", run + "?" + rcpt, ""},
		{"GET", run + "/log?" + rcpt, ""},
		{"GET", run + "/log/file?" + rcpt + "&step=build&stream=stdout", ""},
		{"GET", run + "/steps/build/outputs?" + rcpt, ""},
		{"POST", run + "/actions", actionBody("rerun")},
		{"POST", runsPath + "/deploy-receipts~r2/actions", actionBody("stop")},
	} {
		rw.checks = nil
		rec := rw.call(c.method, c.path, c.body)
		if rec.Code >= 300 || len(rw.checks) == 0 {
			t.Errorf("%s: %d %s, %d checks", c.path, rec.Code, rec.Body, len(rw.checks))
			continue
		}
		for _, ch := range rw.checks {
			if got := ch["resource"].(map[string]any)["attributes"]; got != nil {
				t.Errorf("%s %v: attributes %v", c.path, ch["permission"], got)
			}
			if cx, _ := ch["context"].(map[string]any); cx != nil && (!reflect.DeepEqual(cx["target"], want) || !reflect.DeepEqual(cx["entities"], []any{want})) {
				t.Errorf("%s: context %v", c.path, cx)
			}
		}
	}
}

// TestRunActionFields: a retry or rerun of a run this plugin started reads
// the run's entity fields again, as the user, into context.fields and
// context.entities, and refuses when they cannot be read back; other actions
// do not need them.
func TestRunActionFields(t *testing.T) {
	rw := newRunWorld(t)
	for k, v := range map[string]string{
		"workflow/default/promote": `{"kind": "Workflow", "metadata": {"name": "promote", "namespace": "default"},
			"spec": {"fields": {"ENV": {"entity": {"kinds": ["environment"]}}, "TO": {"entity": {"kinds": ["user", "group"]}, "multiple": true}}}}`,
		"environment/default/dev": `{"apiVersion": "kigumi/v1", "kind": "Environment", "metadata": {"name": "dev", "namespace": "default"}}`,
		"user/default/alice":      `{"apiVersion": "kigumi/v1", "kind": "User", "metadata": {"name": "alice", "namespace": "default"}}`,
		"workflow/default/secret": "403",
	} {
		rw.catalog[k] = v
	}
	// A rerun adds a run in front, so the run is looked up each time.
	f1 := func() *fakeRun {
		return &rw.d.runs[slices.IndexFunc(rw.d.runs, func(r fakeRun) bool { return r.id == "f1" })]
	}
	params := func(label, p string) {
		f1().labels = append(slices.Clone(receiptsLabels[:3]), label)
		rw.d.reads["deploy-receipts/f1"] = `{"dagRunDetails": {"name": "deploy-receipts", "dagRunId": "f1", "params": "` + p + `"}}`
	}
	act := func(action string) (int, string) {
		rw.checks, rw.d.acted = nil, nil
		return rw.act("deploy-receipts~f1", actionBody(action))
	}

	params("kigumi-workflow=default/promote", "REASON=make it so TO=user:default/alice ENV=environment:default/dev")
	for _, action := range []string{"rerun", "retry"} {
		if code, body := act(action); code != 200 {
			t.Fatalf("%s: %d %s", action, code, body)
		}
		var cx struct {
			Fields   map[string]json.RawMessage
			Entities []json.RawMessage
		}
		b, _ := json.Marshal(rw.checks[len(rw.checks)-1]["context"])
		json.Unmarshal(b, &cx)
		var to []map[string]any
		json.Unmarshal(cx.Fields["TO"], &to)
		if len(cx.Fields) != 2 || len(to) != 1 || len(cx.Entities) != 3 {
			t.Errorf("%s: context %s", action, b)
		}
	}
	// Stopping or deleting needs none of it, so a Workflow the user cannot
	// read does not stand in the way. Make the run one that may be stopped.
	f1().status = "running"
	params("kigumi-workflow=default/hidden", "")
	if code, body := act("stop"); code != 200 {
		t.Errorf("stop: %d %s", code, body)
	}
	if _, ok := rw.checks[len(rw.checks)-1]["context"].(map[string]any)["fields"]; ok {
		t.Errorf("stop: fields in context")
	}
	f1().status = "failed"
	if code, body := act("delete"); code != 204 {
		t.Errorf("delete: %d %s", code, body)
	}

	// What cannot be checked again refuses the retry and rerun, before
	// Dagu acts.
	for _, c := range []struct {
		label, params string
		code          int
	}{
		{"kigumi-workflow=default/hidden", "", 403},
		{"kigumi-workflow=default/secret", "", 403},
		{"kigumi-workflow=nope", "", 409},
		{"kigumi-workflow=default/promote", "REASON=a ENV=environment:default/prod TO= ENV=environment:default/dev", 409},
		{"kigumi-workflow=default/promote", "TO=user:default/alice", 409},
		{"kigumi-workflow=default/promote", "TO=user:default/alice ENV=environment:default/gone", 409},
	} {
		params(c.label, c.params)
		for _, action := range []string{"rerun", "retry"} {
			if code, body := act(action); code != c.code || !strings.Contains(body, "fields_unresolved") || len(rw.d.acted) != 0 {
				t.Errorf("%s %q %s: %d %s", c.label, c.params, action, code, body)
			}
		}
	}
}

// TestRunActionPickerFields: a retry or rerun checks a picker field's values
// again with its picker as the user, the parameters filled from the entity
// acted on, before Dagu acts.
func TestRunActionPickerFields(t *testing.T) {
	rw := newRunWorld(t)
	rw.catalog["workflow/default/place"] = `{"kind": "Workflow", "metadata": {"name": "place", "namespace": "default"},
		"spec": {"fields": {"REGION": {"picker": {"source": "regions/regions", "params": {"service": "{name}"}, "depends": ["TIER"]}, "multiple": true}}}}`
	rw.regions = map[string]string{"eu-west-1": "", "us-east-1": ""}
	f1 := func() *fakeRun {
		return &rw.d.runs[slices.IndexFunc(rw.d.runs, func(r fakeRun) bool { return r.id == "f1" })]
	}
	params := func(p string) {
		f1().labels = append(slices.Clone(receiptsLabels[:3]), "kigumi-workflow=default/place")
		rw.d.reads["deploy-receipts/f1"] = `{"dagRunDetails": {"name": "deploy-receipts", "dagRunId": "f1", "params": "` + p + `"}}`
	}
	act := func(action string) (int, string) {
		rw.checks, rw.d.acted, rw.lookups = nil, nil, nil
		return rw.act("deploy-receipts~f1", actionBody(action))
	}

	params("TIER=gold REGION=eu-west-1,us-east-1")
	for _, action := range []string{"rerun", "retry"} {
		if code, body := act(action); code != 200 {
			t.Fatalf("%s: %d %s", action, code, body)
		}
		if len(rw.lookups) != 1 {
			t.Fatalf("%s: lookups %d", action, len(rw.lookups))
		}
		if q := rw.lookups[0].URL.Query(); q.Get("service") != "receipts" || q.Get("values") != "TIER=gold" || len(q["value"]) != 2 {
			t.Errorf("%s: asked %v", action, q)
		}
	}
	// A value the picker no longer gives, or a picker that cannot answer,
	// refuses the retry and rerun before Dagu acts.
	params("TIER=gold REGION=eu-west-1,mars-1")
	for _, action := range []string{"rerun", "retry"} {
		if code, body := act(action); code != 409 || !strings.Contains(body, "mars-1") || len(rw.d.acted) != 0 {
			t.Errorf("%s: %d %s", action, code, body)
		}
	}
	params("TIER=gold REGION=eu-west-1")
	rw.pickerAns = 503
	for _, action := range []string{"rerun", "retry"} {
		if code, body := act(action); code != 503 || len(rw.d.acted) != 0 {
			t.Errorf("%s, picker down: %d %s", action, code, body)
		}
	}
	// What the run gave a field must be readable back.
	rw.pickerAns = 0
	params("TIER=gold")
	if code, body := act("retry"); code != 409 || !strings.Contains(body, "fields_unresolved") {
		t.Errorf("no REGION: %d %s", code, body)
	}
}

// TestRunActionFieldRequires: a retry or rerun checks a field's requires again
// as the user, so a value they may no longer use refuses it, and so does a
// permission check that cannot be answered; before Dagu acts.
func TestRunActionFieldRequires(t *testing.T) {
	rw := newRunWorld(t)
	for k, v := range map[string]string{
		"workflow/default/promote": `{"kind": "Workflow", "metadata": {"name": "promote", "namespace": "default"},
			"spec": {"fields": {"ENV": {"entity": {"kinds": ["environment"]}, "requires": "workflows.field.use"}}}}`,
		"environment/default/prod": `{"apiVersion": "kigumi/v1", "kind": "Environment", "metadata": {"name": "prod", "namespace": "default"}}`,
	} {
		rw.catalog[k] = v
	}
	rw.d.runs[slices.IndexFunc(rw.d.runs, func(r fakeRun) bool { return r.id == "f1" })].labels = append(slices.Clone(receiptsLabels[:3]), "kigumi-workflow=default/promote")
	rw.d.reads["deploy-receipts/f1"] = `{"dagRunDetails": {"name": "deploy-receipts", "dagRunId": "f1", "params": "ENV=environment:default/prod"}}`
	for _, action := range []string{"rerun", "retry"} {
		rw.checks, rw.d.acted = nil, nil
		if code, body := rw.act("deploy-receipts~f1", actionBody(action)); code != 200 {
			t.Fatalf("%s: %d %s", action, code, body)
		}
		use := useChecks(rw.checks)
		if len(use) != 1 || use[0]["resource"].(map[string]any)["ref"] != "environment:default/prod" {
			t.Errorf("%s: %v", action, rw.checks)
		}
		cx := use[0]["context"].(map[string]any)
		target := cx["target"].(map[string]any)
		if cx["field"] != "ENV" || cx["workflow"].(map[string]any)["ref"] != "workflow:default/promote" || target["ref"] != "component:default/receipts" {
			t.Errorf("%s: context %v", action, cx)
		}
	}
	for name, c := range map[string]struct {
		setup func()
		code  int
		want  string
	}{
		"denied":     {func() { rw.denyUse = []string{"environment:default/prod"} }, 409, "you don't have permission to use environment:default/prod for this field"},
		"cannot ask": {func() { rw.downUse = true }, 503, "permission_unavailable"},
	} {
		rw.denyUse, rw.downUse = nil, false
		c.setup()
		for _, action := range []string{"rerun", "retry"} {
			rw.checks, rw.d.acted = nil, nil
			if code, body := rw.act("deploy-receipts~f1", actionBody(action)); code != c.code || !strings.Contains(body, c.want) || len(rw.d.acted) != 0 {
				t.Errorf("%s %s: %d %s", name, action, code, body)
			}
		}
	}
}

// TestRunActionDependentFields: a retry or rerun fills a field's where selector again
// with what the run was given, the other fields' values included, so an entity
// the team no longer owns refuses it.
func TestRunActionDependentFields(t *testing.T) {
	rw := newRunWorld(t)
	for k, v := range map[string]string{
		"workflow/default/promote": `{"kind": "Workflow", "metadata": {"name": "promote", "namespace": "default"},
			"spec": {"fields": {"TEAM": {"entity": {"kinds": ["group"]}},
				"SVC": {"entity": {"kinds": ["component"]}, "where": {"owners": ["{values.TEAM}"], "labels": {"env": "{values.ENV}"}}}}}}`,
		"group/default/ops": `{"apiVersion": "kigumi/v1", "kind": "Group", "metadata": {"name": "ops", "namespace": "default"}}`,
		"group/default/dev": `{"apiVersion": "kigumi/v1", "kind": "Group", "metadata": {"name": "dev", "namespace": "default"}}`,
		"component/default/pay": `{"apiVersion": "kigumi/v1", "kind": "Component", "metadata": {"name": "pay", "namespace": "default", "labels": {"env": "prod"}},
			"relations": [{"type": "ownedBy", "targetRef": "group:default/ops"}]}`,
	} {
		rw.catalog[k] = v
	}
	f1 := &rw.d.runs[slices.IndexFunc(rw.d.runs, func(r fakeRun) bool { return r.id == "f1" })]
	f1.labels = append(slices.Clone(receiptsLabels[:3]), "kigumi-workflow=default/promote")
	for params, code := range map[string]int{
		"ENV=prod TEAM=group:default/ops SVC=component:default/pay": 200,
		"ENV=prod TEAM=group:default/dev SVC=component:default/pay": 409, // dev does not own it
		"ENV=dev TEAM=group:default/ops SVC=component:default/pay":  409, // wrong env label
		"TEAM=group:default/ops SVC=component:default/pay":          409, // cannot tell ENV
	} {
		rw.d.reads["deploy-receipts/f1"] = `{"dagRunDetails": {"name": "deploy-receipts", "dagRunId": "f1", "params": "` + params + `"}}`
		for _, action := range []string{"rerun", "retry"} {
			rw.checks, rw.d.acted = nil, nil
			if got, body := rw.act("deploy-receipts~f1", actionBody(action)); got != code {
				t.Errorf("%s %s: %d %s, want %d", params, action, got, body, code)
			}
		}
	}
}

func TestRunParam(t *testing.T) {
	for _, c := range []struct {
		params, name, want string
		ok                 bool
	}{
		{"ENV=environment:default/dev TO=", "ENV", "environment:default/dev", true},
		{"ENV=environment:default/dev TO=", "TO", "", true},
		{"REASON=make smoke ENV=x", "ENV", "x", true},
		{"MYENV=a ENV=b", "ENV", "b", true},
		{"REASON=x ENV=environment:default/dev ENV=environment:default/prod", "ENV", "", false},
		{"REASON=x", "ENV", "", false},
		{"", "ENV", "", false},
	} {
		if got, ok := runParam(c.params, c.name); got != c.want || ok != c.ok {
			t.Errorf("%q %s: %q %v", c.params, c.name, got, ok)
		}
	}
}

func TestRunsManifest(t *testing.T) {
	wd := newWorld(t)
	var m struct {
		Description string
		Permissions []struct{ Name string }
	}
	json.Unmarshal(wd.call("GET", "/_kigumi/manifest", "").Body.Bytes(), &m)
	var names []string
	for _, p := range m.Permissions {
		names = append(names, p.Name)
	}
	// workflow.v1's permissions are its contract's: an engine checks them
	// without declaring them, and core refuses a manifest that does.
	for _, n := range names {
		if strings.HasPrefix(n, "workflow.") {
			t.Errorf("manifest declares workflow.v1's %s", n)
		}
	}
}

// TestWorkflowRunsAreItsDAGs: two Workflows with one name in different
// namespaces, or one that runs another DAG, see only the runs of their own
// DAG, whatever labels the runs carry.
func TestWorkflowRunsAreItsDAGs(t *testing.T) {
	rw := newRunWorld(t)
	wf := func(ns, spec string) string {
		return `{"kind": "Workflow", "metadata": {"name": "deploy", "namespace": "` + ns + `"}, "spec": {"engine": "workflow-dagu"` + spec + `}}`
	}
	rw.catalog["workflow/team-a/deploy"] = wf("team-a", `, "workflow": "dag-a"`)
	rw.catalog["workflow/team-b/deploy"] = wf("team-b", `, "workflow": "dag-b"`)
	rw.catalog["workflow/team-c/deploy"] = wf("team-c", ``)
	rw.catalog["workflow/team-d/deploy"] = wf("team-d", `, "workflow": "a/b"`)
	same := []string{"workflow=deploy", "started-by=default/alice"}
	rw.d.runs = append([]fakeRun{{"dag-a", "a1", "succeeded", "manual", same}, {"dag-b", "b1", "succeeded", "manual", same}, {"dag-a-old", "o1", "succeeded", "manual", same}}, rw.d.runs...)
	rw.d.reads["dag-a/a1"] = `{"dagRunDetails": {"name": "dag-a", "dagRunId": "a1", "statusLabel": "succeeded"}}`
	rw.d.reads["dag-b/b1"] = `{"dagRunDetails": {"name": "dag-b", "dagRunId": "b1", "statusLabel": "succeeded"}}`
	for ns, own := range map[string]string{"team-a": "dag-a~a1", "team-b": "dag-b~b1"} {
		_, body := rw.get(runsPath + "?entity=workflow:" + ns + "/deploy")
		if got := itemsOf(t, body); len(got) != 1 || got[own] == nil {
			t.Errorf("%s: %s", ns, body)
		}
		if code, _ := rw.get(runsPath + "/" + own + "?entity=workflow:" + ns + "/deploy"); code != 200 {
			t.Errorf("%s own run: %d", ns, code)
		}
	}
	// A run of another DAG is not found through a Workflow, and Dagu is not
	// asked.
	const a = "entity=workflow:team-a/deploy"
	n, acted := len(rw.d.seen), len(rw.d.acted)
	for _, path := range []string{
		runsPath + "/dag-b~b1?" + a,
		runsPath + "/dag-b~b1/log?" + a,
		runsPath + "/dag-b~b1/log/file?" + a,
		runsPath + "/dag-b~b1/steps/build/outputs?" + a,
	} {
		if code, body := rw.get(path); code != 404 {
			t.Errorf("%s: %d %s", path, code, body)
		}
	}
	if code, body := rw.act("dag-b~b1", `{"entity": "workflow:team-a/deploy", "action": "delete"}`); code != 404 {
		t.Errorf("action: %d %s", code, body)
	}
	if len(rw.d.seen) != n || len(rw.d.acted) != acted {
		t.Errorf("Dagu was asked %d times and acted %d", len(rw.d.seen)-n, len(rw.d.acted)-acted)
	}
	// No valid spec.workflow, no runs, and Dagu is not asked.
	for _, ns := range []string{"team-c", "team-d"} {
		ref := "workflow:" + ns + "/deploy"
		if code, body := rw.get(runsPath + "?entity=" + ref); code != 200 || len(itemsOf(t, body)) != 0 {
			t.Errorf("%s: %d %s", ns, code, body)
		}
		if code, _ := rw.get(runsPath + "/dag-a~a1?entity=" + ref); code != 404 {
			t.Errorf("%s run: %d", ns, code)
		}
	}
	if len(rw.d.seen) != n {
		t.Errorf("Dagu was asked for a Workflow without a DAG")
	}
}

// TestRunSkipped: a run Dagu aborted as a precondition was not met is
// cancelled with the label skipped, saying which, on its page and, once
// known, in lists; a run someone stopped stays aborted.
func TestRunSkipped(t *testing.T) {
	rw := newRunWorld(t)
	rw.d.reads["deploy-receipts/a1"] = `{"dagRunDetails": {"name": "deploy-receipts", "dagRunId": "a1", "statusLabel": "aborted",
	 "labels": ["service=receipts", "env=prod"],
	 "preconditions": [{"condition": "kigumi workflow gate default/receipts --on-error deny", "error": "condition was not met: exit status 3"}],
	 "nodes": [{"step": {"name": "deploy", "id": "deploy"}, "status": 0}]}}`
	label := func() string {
		t.Helper()
		_, body := rw.get(runsPath + "?" + rcpt + "&limit=100")
		l, _ := itemsOf(t, body)["deploy-receipts~a1"]["statusLabel"].(string)
		return l
	}
	// Not learnt yet: the list looks it up.
	if l := label(); l != "skipped" {
		t.Errorf("listed: %q", l)
	}
	code, body := rw.get(runsPath + "/deploy-receipts~a1?" + rcpt)
	ans := decode(t, body)
	if code != 200 || ans["status"] != "cancelled" || ans["statusLabel"] != "skipped" || ans["error"] != "Skipped, as a precondition said: condition was not met: exit status 3" {
		t.Errorf("%d %v", code, ans)
	}
	if l := label(); l != "skipped" {
		t.Errorf("listed after: %q", l)
	}
	// Its step never started, so has no log to offer.
	if logs, _ := ans["logs"].(map[string]any); logs == nil || logs["run"] != true || logs["steps"] != false {
		t.Errorf("logs %v", ans["logs"])
	}
	// Stopped: no precondition unmet.
	rw.d.reads["deploy-receipts/a1"] = `{"dagRunDetails": {"name": "deploy-receipts", "dagRunId": "a1", "statusLabel": "aborted", "labels": ["service=receipts", "env=prod"]}}`
	if _, body := rw.get(runsPath + "/deploy-receipts~a1?" + rcpt); decode(t, body)["statusLabel"] != "aborted" || decode(t, body)["error"] != nil {
		t.Errorf("stopped: %s", body)
	}
	if l := label(); l != "aborted" {
		t.Errorf("listed after stopped: %q", l)
	}
}

// TestListLearnsSkips: a list looks up the aborted runs not told apart
// yet, at most maxSkipLookups at a time; one Dagu cannot tell of stays
// aborted, and is asked of again.
func TestListLearnsSkips(t *testing.T) {
	rw := newRunWorld(t)
	gate := `"preconditions": [{"condition": "kigumi workflow gate", "error": "condition was not met: exit status 3"}]`
	for i := range maxSkipLookups + 4 {
		id := fmt.Sprintf("k%02d", i)
		rw.d.runs = append(rw.d.runs, fakeRun{"deploy-receipts", id, "aborted", "scheduler", receiptsLabels})
		rw.d.reads["deploy-receipts/"+id] = `{"dagRunDetails": {"name": "deploy-receipts", "dagRunId": "` + id + `", "statusLabel": "aborted", ` + gate + `}}`
	}
	delete(rw.d.reads, "deploy-receipts/k00") // Dagu cannot tell of it
	// The lookups come at once; the fake answers one at a time.
	var mu sync.Mutex
	rw.hook = func(w http.ResponseWriter, r *http.Request) bool {
		mu.Lock()
		defer mu.Unlock()
		return rw.d.serve(w, r)
	}
	lookups := func() int {
		n := 0
		for _, r := range rw.d.seen {
			if strings.Count(strings.TrimPrefix(r.URL.Path, "/api/v1/dag-runs/"), "/") == 1 {
				n++
			}
		}
		rw.d.seen = nil
		return n
	}
	labels := func() map[string]string {
		_, body := rw.get(runsPath + "?" + rcpt + "&limit=100")
		out := map[string]string{}
		for id, it := range itemsOf(t, body) {
			out[id], _ = it["statusLabel"].(string)
		}
		return out
	}
	labels()
	// And each list reads the waiting run's details for its waits.
	if n := lookups(); n != maxSkipLookups+1 {
		t.Errorf("first list looked up %d", n)
	}
	got := labels()
	if n := lookups(); n != 7 { // the 5 left, k00 again, the waiting run
		t.Errorf("second list looked up %d", n)
	}
	if got["deploy-receipts~k00"] != "aborted" || got["deploy-receipts~k01"] != "skipped" || got["deploy-receipts~a1"] != "aborted" {
		t.Errorf("labels %v", got)
	}
	skipped := 0
	for _, l := range got {
		if l == "skipped" {
			skipped++
		}
	}
	if skipped != maxSkipLookups+3 {
		t.Errorf("%d skipped", skipped)
	}
}

// A run that goes on after an approval has no details for a moment, while
// Dagu's list has it: it is read, not answered as gone. One that stays
// without them is not found.
func TestRunBetweenAttempts(t *testing.T) {
	rw := newRunWorld(t)
	rw.d.missing = map[string]int{"deploy-receipts/r1": 2}
	if code, body := rw.get(runsPath + "/deploy-receipts~r1?" + rcpt); code != 200 {
		t.Errorf("between attempts: %d %s", code, body)
	}
	rw.d.missing["deploy-receipts/r1"] = 1000
	if code, body := rw.get(runsPath + "/deploy-receipts~r1?" + rcpt); code != 404 {
		t.Errorf("without details: %d %s", code, body)
	}

	// The list can leave the run out in that moment too.
	rw.d.missing, rw.d.unlisted = nil, 2
	if code, body := rw.get(runsPath + "/deploy-receipts~r1?" + rcpt); code != 200 {
		t.Errorf("left out of the list for a moment: %d %s", code, body)
	}
	rw.d.unlisted = 1000
	if code, body := rw.get(runsPath + "/deploy-receipts~r1?" + rcpt); code != 404 {
		t.Errorf("not in the list: %d %s", code, body)
	}
}
