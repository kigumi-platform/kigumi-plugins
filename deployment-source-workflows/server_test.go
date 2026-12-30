package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/workflowruns"
)

const testToken = "test-token"

func TestMain(m *testing.M) { os.Exit(contracts.Main(m)) }

// world is the plugin with a fake core: a catalog, permission.v1, the
// bound service account and one engine, dagu, whose runs are found by the
// entity whose labels they carry.
type world struct {
	s  *server
	mu sync.Mutex
	// allowed are the users with deployment-source.history.read; hidden the
	// entities carol may not read.
	allowed map[string]bool
	hidden  map[string]bool
	// pluginHidden are the entities the plugin itself may not read.
	pluginHidden map[string]bool
	runs         map[string][]map[string]any // by the entity they are found through
	// engineDown is a status dagu answers with.
	engineDown int
	// incomplete says the catalog has not read every source; it then has
	// only the first partWorkflows Workflows.
	incomplete    bool
	partWorkflows int
	engineAsks    []url.Values
	published     []string // events published, "type subject to"
	badCaller     []string // engine calls not made as the service account
}

var entities = map[string]string{
	"component:default/receipts": `{"apiVersion": "kigumi/v1", "kind": "Component", "metadata": {"name": "receipts", "namespace": "default"}, "spec": {"type": "service"},
		"relations": [{"type": "hasInstance", "targetRef": "instance:default/receipts-prod"}, {"type": "hasInstance", "targetRef": "instance:default/receipts-dev"}, {"type": "ownedBy", "targetRef": "group:default/dev"}]}`,
	"component:default/other": `{"apiVersion": "kigumi/v1", "kind": "Component", "metadata": {"name": "other", "namespace": "default"}, "spec": {"type": "service"}}`,
	"instance:default/receipts-prod": `{"apiVersion": "kigumi/v1", "kind": "Instance", "metadata": {"name": "receipts-prod", "namespace": "default"}, "spec": {"instanceOf": "component:default/receipts", "environment": "environment:kigumi-system/prod"},
		"relations": [{"type": "instanceOf", "targetRef": "component:default/receipts"}, {"type": "inEnvironment", "targetRef": "environment:kigumi-system/prod"}, {"type": "ownedBy", "targetRef": "group:default/dev"}]}`,
	"instance:default/receipts-dev": `{"apiVersion": "kigumi/v1", "kind": "Instance", "metadata": {"name": "receipts-dev", "namespace": "default"}, "spec": {"instanceOf": "component:default/receipts", "environment": "environment:kigumi-system/dev"},
		"relations": [{"type": "instanceOf", "targetRef": "component:default/receipts"}, {"type": "inEnvironment", "targetRef": "environment:kigumi-system/dev"}]}`,
	"workflow:default/deploy": `{"apiVersion": "kigumi/v1", "kind": "Workflow", "metadata": {"name": "deploy", "namespace": "default"}, "spec": {"engine": "dagu"},
		"relations": [{"type": "ownedBy", "targetRef": "group:default/ops"}]}`,
}

var workflows = []string{
	`{"apiVersion": "kigumi/v1", "kind": "Workflow", "metadata": {"name": "deploy", "namespace": "default"},
		"spec": {"engine": "dagu", "targets": [{"kinds": ["component"]}], "deployment": {"version": "VERSION", "revision": "GIT_SHA", "image": "IMAGE", "environment": "ENVIRONMENT"}}}`,
	// Its runs carry the receipts labels but it may not be started for a
	// component: none of them is a deployment of one.
	`{"apiVersion": "kigumi/v1", "kind": "Workflow", "metadata": {"name": "spoof", "namespace": "default"},
		"spec": {"engine": "dagu", "targets": [{"kinds": ["group"]}], "deployment": {"version": "VERSION"}}}`,
	`{"apiVersion": "kigumi/v1", "kind": "Workflow", "metadata": {"name": "build", "namespace": "default"}, "spec": {"engine": "dagu", "targets": [{"kinds": ["component"]}]}}`,
	`{"apiVersion": "kigumi/v1", "kind": "Workflow", "metadata": {"name": "broken", "namespace": "default"},
		"spec": {"engine": "dagu", "targets": [{"kinds": ["component"]}], "deployment": {"version": "not a field"}}}`,
}

// runAt is a run of workflow at minute m, newest the largest.
func runAt(id, workflow, status string, m int, params map[string]string) map[string]any {
	r := map[string]any{"id": id, "workflow": "workflow:default/" + workflow, "status": status, "startedAt": time.Date(2026, 12, 1, 10, m, 0, 0, time.UTC).Format(time.RFC3339),
		"trigger": "manual", "startedBy": "user:default/alice", "params": params}
	if status != "running" {
		r["finishedAt"] = time.Date(2026, 12, 1, 10, m, 30, 0, time.UTC).Format(time.RFC3339)
	}
	return r
}

func newWorld(t *testing.T) *world {
	t.Helper()
	prod, dev := "environment:kigumi-system/prod", "kigumi-system/dev"
	skipped := runAt("r0", "deploy", "cancelled", 0, map[string]string{"VERSION": "1.3.0"})
	skipped["statusLabel"] = "skipped"
	other := runAt("r1", "deploy", "succeeded", 1, map[string]string{"VERSION": "0.0.1", "ENVIRONMENT": prod})
	other["entity"] = "component:default/other" // kigumi says whose: not receipts, whatever its labels
	sched := runAt("r2", "deploy", "succeeded", 2, map[string]string{"VERSION": "1.4.0", "GIT_SHA": "abc123", "IMAGE": "acme/receipts:1.4.0"})
	delete(sched, "startedBy")
	sched["trigger"] = "schedule"
	wd := &world{s: newServer(testToken), allowed: map[string]bool{"alice": true, "carol": true}, hidden: map[string]bool{"instance:default/receipts-dev": true},
		runs: map[string][]map[string]any{
			"component:default/receipts": {
				runAt("r6", "deploy", "running", 6, map[string]string{"ENVIRONMENT": prod}),
				runAt("r5", "deploy", "succeeded", 5, map[string]string{"VERSION": "1.5.0", "ENVIRONMENT": prod}),
				runAt("r4", "deploy", "failed", 4, map[string]string{"VERSION": "1.5.1", "ENVIRONMENT": dev}),
				runAt("r3", "spoof", "succeeded", 3, map[string]string{"VERSION": "9.9.9"}),
				sched, other, skipped,
			},
		}}
	core := httptest.NewServer(contracts.Core(http.HandlerFunc(wd.core)))
	t.Cleanup(core.Close)
	wd.s.core = core.URL
	wd.s.now = time.Now
	if err := wd.s.applyConfig([]byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	return wd
}

func (wd *world) core(w http.ResponseWriter, r *http.Request) {
	wd.mu.Lock()
	defer wd.mu.Unlock()
	who := r.Header.Get(identityHeader)
	p := r.URL.Path
	switch {
	case r.Method == http.MethodPost && p == "/_kigumi/cap/permission.v1/authorize":
		var in struct {
			Checks []struct{ Permission string } `json:"checks"`
		}
		json.NewDecoder(r.Body).Decode(&in)
		var res []string
		for _, c := range in.Checks {
			res = append(res, fmt.Sprintf(`{"allow": %t}`, c.Permission == permHistory && wd.allowed[who]))
		}
		fmt.Fprintf(w, `{"results": [%s]}`, strings.Join(res, ","))
	case r.Method == http.MethodPost && p == "/_kigumi/events":
		var in struct {
			Events []struct {
				Type, Subject string
				To            []string
			}
		}
		json.NewDecoder(r.Body).Decode(&in)
		for _, e := range in.Events {
			wd.published = append(wd.published, e.Type+" "+e.Subject+" "+strings.Join(e.To, ","))
		}
		w.WriteHeader(http.StatusAccepted)
		fmt.Fprint(w, `{"items": []}`)
	case p == "/_kigumi/providers/workflow.v1":
		fmt.Fprint(w, `{"items": [{"name": "dagu", "title": "Dagu", "status": "ready"}]}`)
	case p == "/_kigumi/cap/catalog.v1/entities":
		have := workflows
		if wd.incomplete {
			have = have[len(have)-wd.partWorkflows:]
		}
		fmt.Fprintf(w, `{"items": [%s], "total": %d, "complete": %t}`, strings.Join(have, ","), len(have), !wd.incomplete)
	case strings.HasPrefix(p, "/_kigumi/cap/catalog.v1/entities/"):
		parts := strings.Split(strings.TrimPrefix(p, "/_kigumi/cap/catalog.v1/entities/"), "/")
		ref := parts[0] + ":" + parts[1] + "/" + parts[2]
		e, ok := entities[ref]
		if !ok || who == "carol" && wd.hidden[ref] || who == "" && wd.pluginHidden[ref] {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"error": {"code": "not_found"}}`)
			return
		}
		fmt.Fprint(w, e)
	case p == "/_kigumi/cap/workflow.v1@dagu/runs":
		q := r.URL.Query()
		wd.engineAsks = append(wd.engineAsks, q)
		if who != "" { // the plugin's own call: core makes it as its account
			wd.badCaller = append(wd.badCaller, who)
		}
		if wd.engineDown != 0 {
			w.WriteHeader(wd.engineDown)
			fmt.Fprint(w, `{"error": {"code": "unavailable", "message": "down"}}`)
			return
		}
		var match []map[string]any
		for _, run := range wd.runs[q.Get("entity")] {
			if slices.Contains(q["workflow"], run["workflow"].(string)) {
				out := map[string]any{}
				for k, v := range run {
					out[k] = v
				}
				// Only the params asked for.
				params := map[string]string{}
				for k, v := range run["params"].(map[string]string) {
					if slices.Contains(q["params"], k) {
						params[k] = v
					}
				}
				out["params"] = params
				match = append(match, out)
			}
		}
		limit, _ := strconv.Atoi(q.Get("limit"))
		off, err := strconv.Atoi(cmp.Or(q.Get("cursor"), "0"))
		if err != nil || off < 0 {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error": {"code": "bad_cursor", "message": "malformed cursor"}}`)
			return
		}
		end := min(off+limit, len(match))
		ans := map[string]any{"items": match[min(off, len(match)):end]}
		if end < len(match) {
			ans["nextCursor"] = strconv.Itoa(end)
		}
		json.NewEncoder(w).Encode(ans)
	default:
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"error": {"code": "not_found"}}`)
	}
}

// get asks the plugin for query as who.
func (wd *world) get(t *testing.T, who, query string) (int, answer) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/_kigumi/cap/deployment-source.v1/deployments?"+query, nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	if who != "" {
		req.Header.Set(identityHeader, who)
	}
	rec := httptest.NewRecorder()
	contracts.Handler(wd.s).ServeHTTP(rec, req)
	var ans answer
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &ans); err != nil {
			t.Fatalf("%s: %v", rec.Body, err)
		}
	}
	return rec.Code, ans
}

func ids(ds []deployment) string {
	var out []string
	for _, d := range ds {
		out = append(out, d.ID+"="+d.Version+"/"+d.Status)
	}
	return strings.Join(out, " ")
}

// A run is the deployment of the instance in the environment it deployed
// to, else of the entity it was started for; the spoofing Workflow's, the
// skipped and those kigumi says are another entity's are no one's here.
func TestDeployments(t *testing.T) {
	wd := newWorld(t)
	for _, c := range []struct{ ref, items, current string }{
		{"instance:default/receipts-prod", "r6=unknown/in_progress r5=1.5.0/succeeded", "r5"},
		{"instance:default/receipts-dev", "r4=1.5.1/failed", ""},
		{"component:default/receipts", "r2=1.4.0/succeeded", "r2"},
		{"component:default/other", "", ""}, // r1 is found only through receipts' labels
	} {
		code, ans := wd.get(t, "alice", "entity="+c.ref)
		if code != 200 || ids(ans.Items) != c.items || ans.NextCursor != "" || len(ans.Warnings) != 0 {
			t.Errorf("%s: %d %q %q %v", c.ref, code, ids(ans.Items), ans.NextCursor, ans.Warnings)
		}
		if cur := ""; ans.Current != nil && ans.Current.ID != c.current || ans.Current == nil && c.current != cur {
			t.Errorf("%s: current %+v", c.ref, ans.Current)
		}
		if c.items != "" && ans.Source.Title != "Dagu" {
			t.Errorf("%s: title %q", c.ref, ans.Source.Title)
		}
	}
	_, ans := wd.get(t, "alice", "entity=component:default/receipts")
	d := ans.Items[0]
	if d.Revision != "abc123" || d.By != "schedule" || d.Run == nil || d.Run.Engine != "dagu" || d.Run.ID != "r2" || d.FinishedAt == "" {
		t.Errorf("%+v", d)
	}
	_, ans = wd.get(t, "alice", "entity=instance:default/receipts-prod")
	if d := ans.Items[0]; d.Message == "" || d.FinishedAt != "" || d.By != "user:default/alice" {
		t.Errorf("%+v", d)
	}
	if len(wd.badCaller) != 0 {
		t.Errorf("engine asked as %q, not the service account", wd.badCaller)
	}
	// The engine is asked for the deploy Workflows' runs and their fields
	// only; through an instance's component, for those that deploy to an
	// environment.
	want := map[string]string{
		"component:default/receipts|workflow:default/deploy workflow:default/spoof":     "VERSION GIT_SHA IMAGE ENVIRONMENT",
		"component:default/receipts|workflow:default/deploy":                            "VERSION GIT_SHA IMAGE ENVIRONMENT",
		"instance:default/receipts-prod|workflow:default/deploy workflow:default/spoof": "VERSION GIT_SHA IMAGE ENVIRONMENT",
		"component:default/other|workflow:default/deploy workflow:default/spoof":        "VERSION GIT_SHA IMAGE ENVIRONMENT",
	}
	for _, q := range wd.engineAsks {
		key := q.Get("entity") + "|" + strings.Join(q["workflow"], " ")
		if p, ok := want[key]; ok && p != strings.Join(q["params"], " ") || !ok && strings.HasPrefix(key, "c") {
			t.Errorf("asked %v", q)
		}
	}
}

// Who may not see an entity's deployments is told so; who may not read the
// entity, that there is none; the engine is not asked for either.
func TestDeploymentsPermission(t *testing.T) {
	wd := newWorld(t)
	for _, c := range []struct {
		who, ref string
		code     int
	}{
		{"bob", "instance:default/receipts-prod", 403},
		{"carol", "instance:default/receipts-dev", 404},
		{"alice", "instance:default/nope", 404},
		{"", "instance:default/receipts-prod", 401},
		{"alice", "receipts", 400},
	} {
		if code, _ := wd.get(t, c.who, "entity="+c.ref); code != c.code {
			t.Errorf("%s %s: %d, want %d", c.who, c.ref, code, c.code)
		}
	}
	if len(wd.engineAsks) != 0 {
		t.Errorf("engine asked %d times", len(wd.engineAsks))
	}
	// carol may not read the dev instance, but may the prod one, and see
	// its deployments though they were found through the component.
	if code, ans := wd.get(t, "carol", "entity=instance:default/receipts-prod"); code != 200 || len(ans.Items) != 2 {
		t.Errorf("%d %q", code, ids(ans.Items))
	}
	// One the person may see but the plugin is not granted: said so, not
	// shown as no deployments.
	wd.mu.Lock()
	wd.pluginHidden = map[string]bool{"instance:default/receipts-prod": true}
	wd.mu.Unlock()
	if code, _ := wd.get(t, "alice", "entity=instance:default/receipts-prod&limit=7"); code != http.StatusServiceUnavailable {
		t.Errorf("not granted: %d", code)
	}
}

// Pages of any size give the same deployments in the same order, and what
// is live on every one of them.
func TestDeploymentsPaging(t *testing.T) {
	wd := newWorld(t)
	// Enough runs for several engine pages and the page cap.
	var many []map[string]any
	for i := 250; i > 0; i-- {
		env := "kigumi-system/prod"
		if i%3 == 0 {
			env = "kigumi-system/dev"
		}
		status := "failed"
		if i == 7 {
			status = "succeeded"
		}
		r := runAt("m"+strconv.Itoa(i), "deploy", status, 0, map[string]string{"VERSION": "v" + strconv.Itoa(i), "ENVIRONMENT": env})
		r["startedAt"] = time.Date(2026, 12, 1, 0, 0, i, 0, time.UTC).Format(time.RFC3339)
		many = append(many, r)
	}
	wd.runs["component:default/receipts"] = many
	wd.s.applyConfig([]byte(`{"cacheTTL": "0s"}`))
	ref := "entity=instance:default/receipts-prod"
	var want []string
	for i := 250; i > 0; i-- {
		if i%3 != 0 {
			want = append(want, "m"+strconv.Itoa(i))
		}
	}
	for _, limit := range []int{1, 7, 20, 100} {
		var got []string
		cursor := ""
		for range 200 {
			q := ref + "&limit=" + strconv.Itoa(limit)
			if cursor != "" {
				q += "&cursor=" + url.QueryEscape(cursor)
			}
			code, ans := wd.get(t, "alice", q)
			if code != 200 || len(ans.Items) > limit {
				t.Fatalf("limit %d: %d %d", limit, code, len(ans.Items))
			}
			if ans.Current == nil || ans.Current.ID != "m7" {
				t.Fatalf("limit %d: current %+v", limit, ans.Current)
			}
			for _, d := range ans.Items {
				got = append(got, d.ID)
			}
			if cursor = ans.NextCursor; cursor == "" {
				break
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("limit %d: %d deployments, want %d", limit, len(got), len(want))
		}
	}
}

// A cursor is the plugin's own: anything else is a bad request, never a
// failure or another entity's runs.
func TestDeploymentsCursorFuzz(t *testing.T) {
	wd := newWorld(t)
	rnd := rand.New(rand.NewPCG(1, 2))
	for i := range 300 {
		var c string
		switch i % 3 {
		case 0:
			b := make([]byte, rnd.IntN(64))
			for j := range b {
				b[j] = byte(rnd.IntN(256))
			}
			c = string(b)
		case 1:
			c = encode(fmt.Sprintf(`{"dagu|component:default/receipts": {"c": %q, "n": %d}}`, strconv.Itoa(rnd.IntN(10)-3), rnd.IntN(300)-50))
		default:
			c = encode(`{"dagu|component:default/other": {"c": "0"}, "x": {"n": 3}}`)
		}
		code, ans := wd.get(t, "alice", "entity=instance:default/receipts-prod&cursor="+url.QueryEscape(c))
		if code != 200 && code != 400 {
			t.Fatalf("%q: %d", c, code)
		}
		for _, d := range ans.Items {
			if d.ID != "r5" && d.ID != "r6" {
				t.Fatalf("%q: %s", c, d.ID)
			}
		}
	}
}

func encode(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }

// An answer is kept for its TTL, for every user who may see it.
func TestDeploymentsCache(t *testing.T) {
	wd := newWorld(t)
	now := time.Now()
	wd.s.now = func() time.Time { return now }
	wd.get(t, "alice", "entity=component:default/receipts")
	asks := len(wd.engineAsks)
	wd.get(t, "carol", "entity=component:default/receipts")
	if len(wd.engineAsks) != asks {
		t.Errorf("asked again within the TTL")
	}
	if code, _ := wd.get(t, "bob", "entity=component:default/receipts"); code != 403 {
		t.Errorf("bob got the cached answer: %d", code)
	}
	// Not hearing changes, an answer is kept for 15s, not cacheTTL.
	now = now.Add(fallbackTTL)
	wd.get(t, "alice", "entity=component:default/receipts")
	if len(wd.engineAsks) == asks {
		t.Errorf("not asked again after 15s while changes cannot be heard")
	}
}

// A kept answer is dropped when a run of its Workflows, or an entity it was
// made of, changes; another entity's change keeps it, a Workflow's drops
// every answer, and an answer made while one was dropped is not kept.
func TestDeploymentsDropped(t *testing.T) {
	wd := newWorld(t)
	ref := "entity=instance:default/receipts-prod"
	asked := func() int {
		t.Helper()
		n := len(wd.engineAsks)
		wd.get(t, "alice", ref)
		return len(wd.engineAsks) - n
	}
	asked()
	for _, c := range []struct {
		what  string
		drop  func()
		again bool
	}{
		{"nothing", func() {}, false},
		{"a run of its Workflow", func() {
			wd.s.runChanged(events.Received{Type: workflowruns.RunChanged, Subject: "workflow:default/deploy", Data: json.RawMessage(`{"run":"r9","workflows":["workflow:default/deploy"]}`)})
		}, true},
		{"a run of another Workflow", func() {
			wd.s.runChanged(events.Received{Type: workflowruns.RunChanged, Subject: "workflow:default/build", Data: json.RawMessage(`{"run":"r9","workflows":["workflow:default/build"]}`)})
		}, false},
		{"its component", func() {
			wd.s.entityChanged(catalog.Change{Kind: "component", KindName: "Component", Namespace: "default", Name: "receipts", Change: catalog.Updated})
		}, true},
		{"another component", func() {
			wd.s.entityChanged(catalog.Change{Kind: "component", KindName: "Component", Namespace: "default", Name: "unrelated", Change: catalog.Updated})
		}, false},
		{"a Workflow", func() {
			wd.s.entityChanged(catalog.Change{Kind: "workflow", KindName: "Workflow", Namespace: "default", Name: "new", Change: catalog.Created})
		}, true},
		{"an event it cannot read", func() { wd.s.runChanged(events.Received{Data: json.RawMessage(`[]`)}) }, true},
	} {
		c.drop()
		if got := asked() > 0; got != c.again {
			t.Errorf("%s: asked again %v, want %v", c.what, got, c.again)
		}
	}
	// A drop while an answer is made: it is answered, not kept.
	gen := wd.s.answers.generation()
	wd.s.answers.drop("instance:default/receipts-prod")
	wd.s.answers.put("x", &answer{}, time.Now(), []string{"y"}, nil, gen)
	if _, ok := wd.s.answers.get("x", time.Now(), time.Minute); ok {
		t.Error("kept an answer made across a drop")
	}
}

// An answer made while the catalog has not read every source may miss
// deployments, so it is not kept for cacheTTL even while changes are heard.
func TestPartialAnswerIsNotKept(t *testing.T) {
	wd := newWorld(t)
	wd.incomplete, wd.partWorkflows = true, 3 // spoof, but not deploy yet
	now := time.Now()
	if _, ans := wd.get(t, "alice", "entity=instance:default/receipts-prod"); ans.Current != nil {
		t.Fatalf("current %+v without its Workflow", ans.Current)
	}
	key := "instance:default/receipts-prod\x0020\x00"
	if ans, ok := wd.s.answers.get(key, now, time.Hour); !ok || !ans.partial {
		t.Fatalf("kept as %+v, %v", ans, ok)
	}
	if _, ok := wd.s.answers.get(key, now.Add(fallbackTTL+time.Second), time.Hour); ok {
		t.Error("a partial answer is kept for the TTL")
	}
}

// An engine that cannot answer is a bad gateway; an unbound plugin cannot
// answer at all, and says why on its health.
func TestDeploymentsFailures(t *testing.T) {
	wd := newWorld(t)
	wd.engineDown = http.StatusInternalServerError
	if code, _ := wd.get(t, "alice", "entity=instance:default/receipts-prod"); code != http.StatusServiceUnavailable {
		t.Errorf("engine down: %d", code)
	}
	wd.engineDown = http.StatusForbidden
	if code, _ := wd.get(t, "alice", "entity=instance:default/receipts-prod"); code != http.StatusServiceUnavailable {
		t.Errorf("account may not read runs: %d", code)
	}
}

func TestConfig(t *testing.T) {
	s := newServer(testToken)
	for raw, ok := range map[string]bool{`{}`: true, `{"cacheTTL": "30s"}`: true, `{"cacheTTL": "0s"}`: true, `{"cacheTTL": "1h"}`: true, `{"cacheTTL": "2h"}`: false, `{"cacheTTL": "soon"}`: false, `{"other": 1}`: false, `[]`: false} {
		if err := s.applyConfig([]byte(raw)); (err == nil) != ok {
			t.Errorf("%s: %v", raw, err)
		}
	}
	for _, p := range []string{"/_kigumi/manifest", "/_kigumi/health"} {
		req := httptest.NewRequest(http.MethodGet, p, nil)
		req.Header.Set("Authorization", "Bearer "+testToken)
		rec := httptest.NewRecorder()
		contracts.Handler(s).ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Errorf("%s: %d", p, rec.Code)
		}
	}
	req := httptest.NewRequest(http.MethodPut, "/_kigumi/config", bytes.NewBufferString(`{"cacheTTL": "x"}`))
	req.Header.Set("Authorization", "Bearer "+testToken)
	rec := httptest.NewRecorder()
	contracts.Handler(s).ServeHTTP(rec, req)
	if rec.Code != 400 {
		t.Errorf("bad config: %d", rec.Code)
	}
}

// A dropped answer is told of to the tabs that showed it: the instance's
// and its component's, each to its owners, so an open tab asks again.
func TestDeploymentsTold(t *testing.T) {
	wd := newWorld(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	wd.s.events = events.NewPublisher(wd.s.core, testToken)
	go wd.s.events.Run(ctx)
	wd.get(t, "alice", "entity=instance:default/receipts-prod")
	wd.s.runChanged(events.Received{Type: workflowruns.RunChanged, Subject: "workflow:default/deploy", Data: json.RawMessage(`{"run":"r9","workflows":["workflow:default/deploy"],"startedBy":"user:default/alice"}`)})
	want := []string{
		"deployment-source.deployment.changed.v1 component:default/receipts group:default/dev,group:default/ops,user:default/alice",
		"deployment-source.deployment.changed.v1 instance:default/receipts-prod group:default/dev,group:default/ops,user:default/alice",
	}
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		wd.mu.Lock()
		got := slices.Clone(wd.published)
		wd.mu.Unlock()
		slices.Sort(got)
		if slices.Equal(got, want) {
			return
		}
	}
	t.Errorf("published %q, want %q", wd.published, want)
}
