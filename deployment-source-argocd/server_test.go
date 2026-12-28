package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
)

const testToken = "test-token"

func TestMain(m *testing.M) {
	settle, retryMin, retryMax, noteEvery = 100*time.Millisecond, 10*time.Millisecond, 50*time.Millisecond, 20*time.Millisecond
	os.Exit(contracts.Main(m))
}

// argo is a fake Argo CD: its applications API as 3.6 answers it, which
// TestRealArgoCD compares with a real one.
type argo struct {
	*httptest.Server
	mu      sync.Mutex
	token   string
	apps    map[string]map[string]any // by namespace/name
	rv      int
	down    int // a status every call is answered
	streams map[chan []byte]bool
	asked   []url.Values
	ones    []string // the applications read by themselves
	silent  bool     // streams tell nothing, as behind a proxy that holds them back
	gap     func()   // runs once, after a stream told what there is and before it hears changes
}

func newArgo(t *testing.T) *argo {
	g := &argo{token: "argo-token", apps: map[string]map[string]any{}, rv: 100, streams: map[chan []byte]bool{}}
	g.Server = httptest.NewServer(http.HandlerFunc(g.serve))
	t.Cleanup(func() { g.CloseClientConnections(); g.Close() })
	return g
}

// listed are the fields a list gives, whatever is asked
// (pkg/apiclient/application/forwarder_overwrite.go).
var listed = []string{"metadata.name", "metadata.namespace", "metadata.annotations", "metadata.labels", "metadata.creationTimestamp", "metadata.deletionTimestamp",
	"spec", "status.sync.status", "status.health", "status.summary", "status.operationState.startedAt", "status.operationState.finishedAt",
	"status.resources", "operation.sync", "status.operationState.phase", "status.operationState.operation.sync"}

// pick is a with only the fields asked under prefix, and of those only
// what only has, when it is set.
func pick(a map[string]any, asked, prefix string, only []string) map[string]any {
	out := map[string]any{}
	for _, f := range strings.Split(asked, ",") {
		f, ok := strings.CutPrefix(f, prefix)
		if !ok || only != nil && !slices.Contains(only, f) {
			continue
		}
		var from any = a
		to := out
		parts := strings.Split(f, ".")
		for i, p := range parts {
			m, _ := from.(map[string]any)
			v, has := m[p]
			if !has {
				break
			}
			if i == len(parts)-1 {
				to[p] = v
				break
			}
			if _, has := to[p]; !has {
				to[p] = map[string]any{}
			}
			from, to = v, to[p].(map[string]any)
		}
	}
	return out
}

func (g *argo) serve(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	q := r.URL.Query()
	g.asked = append(g.asked, q)
	one, isOne := strings.CutPrefix(r.URL.Path, "/api/v1/applications/")
	switch {
	case g.down != 0:
		w.WriteHeader(g.down)
	case r.Header.Get("Authorization") != "Bearer "+g.token:
		w.WriteHeader(http.StatusUnauthorized)
	case r.URL.Path == "/api/v1/applications":
		items := []any{}
		for _, a := range g.apps {
			items = append(items, pick(a, q.Get("fields"), "items.", listed))
		}
		json.NewEncoder(w).Encode(map[string]any{"metadata": map[string]any{}, "items": items})
	case isOne:
		a := g.apps[q.Get("appNamespace")+"/"+one]
		g.ones = append(g.ones, one)
		if a == nil {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		json.NewEncoder(w).Encode(a)
	case r.URL.Path == "/api/v1/stream/applications":
		send := func(b []byte) {
			if g.silent {
				return
			}
			var m struct {
				Type        string         `json:"type"`
				Application map[string]any `json:"application"`
			}
			json.Unmarshal(b, &m)
			json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{"type": m.Type, "application": pick(m.Application, q.Get("fields"), "result.application.", nil)}})
			w.(http.Flusher).Flush()
		}
		for _, a := range g.apps {
			send(event("ADDED", a))
		}
		if gap := g.gap; gap != nil {
			g.gap = nil
			g.mu.Unlock()
			gap()
			g.mu.Lock()
		}
		ch := make(chan []byte, 100)
		g.streams[ch] = true
		for {
			g.mu.Unlock()
			select {
			case <-r.Context().Done():
				g.mu.Lock()
				delete(g.streams, ch)
				return
			case b, ok := <-ch:
				g.mu.Lock()
				if !ok {
					return
				}
				send(b)
			}
		}
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func event(typ string, a map[string]any) []byte {
	b, _ := json.Marshal(map[string]any{"type": typ, "application": a})
	return b
}

// set changes an application, telling the streams when tell is set.
func (g *argo) set(ref string, a map[string]any, tell bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.rv++
	typ := "MODIFIED"
	if a == nil {
		typ, a = "DELETED", g.apps[ref]
		delete(g.apps, ref)
	} else {
		if g.apps[ref] == nil {
			typ = "ADDED"
		}
		ns, name, _ := strings.Cut(ref, "/")
		a["metadata"] = map[string]any{"namespace": ns, "name": name, "uid": "uid-" + ref, "resourceVersion": fmt.Sprint(g.rv)}
		g.apps[ref] = a
	}
	if !tell {
		return
	}
	for ch := range g.streams {
		ch <- event(typ, a)
	}
}

// cut ends every stream, as a restart does.
func (g *argo) cut() {
	g.mu.Lock()
	defer g.mu.Unlock()
	for ch := range g.streams {
		close(ch)
		delete(g.streams, ch)
	}
}

const (
	sha1 = "1111111aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	sha2 = "2222222bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	sha3 = "3333333ccccccccccccccccccccccccccccccccc"
)

func parse(t *testing.T, s string) map[string]any {
	t.Helper()
	var v map[string]any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatalf("%v in %s", err, s)
	}
	return v
}

// receiptsApp is an application with two deployments, the second live, and
// a third that failed. Its values hold what must never be passed on.
func receiptsApp(t *testing.T) map[string]any {
	return parse(t, `{"spec": {"project": "dev", "source": {"path": "receipts", "helm": {"values": "password: hunter2"}}}, "status": {
		"sync": {"status": "OutOfSync"}, "health": {"status": "Healthy"},
		"summary": {"images": ["docker.io/library/envoy:9.9", "ghcr.io/acme/receipts:1.5.0"]},
		"history": [
			{"id": 3, "revision": "`+sha1+`", "deployedAt": "2026-12-01T10:00:00Z", "source": {"path": "receipts"}, "initiatedBy": {"automated": true}},
			{"id": 4, "revision": "`+sha2+`", "deployStartedAt": "2026-12-02T10:00:00Z", "deployedAt": "2026-12-02T10:01:00Z", "source": {"path": "receipts", "helm": {"values": "password: hunter2"}}, "initiatedBy": {"username": "alice"}}],
		"operationState": {"phase": "Failed", "message": "one or more objects failed to apply\nsecond line", "startedAt": "2026-12-03T10:00:00Z", "finishedAt": "2026-12-03T10:00:09Z",
			"operation": {"initiatedBy": {"username": "bob"}, "sync": {"revision": "`+sha3+`"}}, "syncResult": {"revision": "`+sha3+`", "source": {"path": "receipts"}}}}}`)
}

func simpleApp(t *testing.T, project, tag string) map[string]any {
	return parse(t, `{"spec": {"project": "`+project+`"}, "status": {"sync": {"status": "Synced"}, "health": {"status": "Healthy"}, "summary": {"images": ["ghcr.io/acme/x:`+tag+`"]},
		"history": [{"id": 0, "revision": "`+sha1+`", "deployedAt": "2026-12-01T10:00:00Z", "source": {"path": "x"}}]}}`)
}

// world is the plugin with a fake core, whose catalog has entities, and a
// fake Argo CD.
type world struct {
	s         *server
	argo      *argo
	dir       string
	mu        sync.Mutex
	entities  map[string]string
	allowed   map[string]bool // who holds deployment-source.history.read
	hidden    map[string]bool // what carol may not read
	noPlugin  map[string]bool // what the plugin may not read
	published []string        // "subject to,to"
	ids       []string
	status    map[string]string // ref -> reason of Ready
}

func instance(name, more string) string {
	return `{"apiVersion": "kigumi/v1", "kind": "Instance", "metadata": {"name": "` + name + `", "namespace": "default"` + more + `},
		"spec": {"owner": "group:default/dev", "instanceOf": "component:default/receipts", "environment": "environment:kigumi-system/prod"},
		"relations": [{"type": "instanceOf", "targetRef": "component:default/receipts"}, {"type": "ownedBy", "targetRef": "group:default/dev"}]}`
}

func annotated(app string) string {
	return `, "annotations": {"kigumi/app.deployment-source-argocd": "` + app + `"}`
}

const oneServer = `{"secretsDir": %q, "servers": [{"id": "prod", "url": %q, "publicUrl": "https://argocd.example.com/", "read": {"source": "token", "token": {"file": "prod"}}}],
	"apps": [{"match": {"kinds": ["instance"]}, "app": "{name}", "projects": ["{spec.owner|name}", "shared-*"]}]}`

func newWorld(t *testing.T) *world {
	t.Helper()
	wd := &world{s: newServer(testToken), argo: newArgo(t), dir: t.TempDir(), allowed: map[string]bool{"alice": true, "carol": true}, hidden: map[string]bool{}, noPlugin: map[string]bool{}, status: map[string]string{},
		entities: map[string]string{
			"component:default/receipts": `{"apiVersion": "kigumi/v1", "kind": "Component", "metadata": {"name": "receipts", "namespace": "default"}, "spec": {"owner": "group:default/platform"},
				"relations": [{"type": "ownedBy", "targetRef": "group:default/platform"}]}`,
			"instance:default/receipts-prod": instance("receipts-prod", ""),
			"instance:default/renamed":       instance("renamed", annotated("shared")),
			"instance:default/spoof":         instance("spoof", annotated("payroll")),
			"instance:default/payroll":       instance("payroll", ""),
			"instance:default/twice":         instance("twice", annotated("twin")),
			"instance:default/which":         instance("which", annotated("team-b/twin")),
			"instance:default/bad":           instance("bad", annotated("no such_app!")),
			"instance:default/nothing":       instance("nothing", ""),
		}}
	os.WriteFile(filepath.Join(wd.dir, "prod"), []byte("argo-token\n"), 0o600)
	wd.argo.set("argocd/receipts-prod", receiptsApp(t), false)
	wd.argo.set("argocd/payroll", simpleApp(t, "finance", "6.6.6"), false)
	wd.argo.set("argocd/shared", simpleApp(t, "shared-tools", "2.0.0"), false)
	wd.argo.set("team-a/twin", simpleApp(t, "dev", "a"), false)
	wd.argo.set("team-b/twin", simpleApp(t, "dev", "b"), false)
	core := httptest.NewServer(contracts.Core(http.HandlerFunc(wd.core)))
	t.Cleanup(core.Close)
	wd.s.connect(core.URL)
	t.Cleanup(wd.s.stop)
	wd.configure(t, fmt.Sprintf(oneServer, wd.dir, wd.argo.URL))
	return wd
}

// configure applies cfg and waits until every server was tried.
func (wd *world) configure(t *testing.T, cfg string) {
	t.Helper()
	if code, body := wd.call("PUT", "/_kigumi/config", cfg); code != http.StatusNoContent {
		t.Fatal(code, body)
	}
	for _, srv := range wd.s.settings.Load().servers {
		eventually(t, "the first list of "+srv.id, func() bool {
			srv.mu.RLock()
			defer srv.mu.RUnlock()
			return srv.read || srv.err != nil
		})
	}
}

// call calls the plugin as core does.
func (wd *world) call(method, path, body string) (int, string) {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	contracts.Handler(wd.s).ServeHTTP(w, r)
	return w.Code, w.Body.String()
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal("never: " + what)
}

func (wd *world) core(w http.ResponseWriter, r *http.Request) {
	wd.mu.Lock()
	defer wd.mu.Unlock()
	who, p := r.Header.Get(identityHeader), r.URL.Path
	switch {
	case p == "/_kigumi/cap/permission.v1/authorize":
		var in struct {
			Checks []struct{ Permission string } `json:"checks"`
		}
		json.NewDecoder(r.Body).Decode(&in)
		var res []string
		for _, c := range in.Checks {
			res = append(res, fmt.Sprintf(`{"allow": %t}`, c.Permission == permHistory && wd.allowed[who]))
		}
		fmt.Fprintf(w, `{"results": [%s]}`, strings.Join(res, ","))
	case p == "/_kigumi/events" && r.Method == http.MethodPost:
		var in struct {
			Events []struct {
				ID, Type, Subject string
				To                []string
			} `json:"events"`
		}
		json.NewDecoder(r.Body).Decode(&in)
		for _, e := range in.Events {
			wd.published = append(wd.published, e.Subject+" "+strings.Join(e.To, ","))
			wd.ids = append(wd.ids, e.ID)
		}
		w.WriteHeader(http.StatusAccepted)
		w.Write([]byte(`{"accepted": 1}`))
	case strings.HasPrefix(p, "/_kigumi/cap/entity-status.v1/"), strings.HasPrefix(p, "/_kigumi/cap/catalog.v1/statuses"):
		raw := map[string]any{}
		json.NewDecoder(r.Body).Decode(&raw)
		b, _ := json.Marshal(raw)
		wd.status[p] = string(b)
		w.WriteHeader(http.StatusNoContent)
	case p == "/_kigumi/cap/catalog.v1/entities/query":
		var in struct {
			Limit  int    `json:"limit"`
			Cursor string `json:"cursor"`
		}
		json.NewDecoder(r.Body).Decode(&in)
		if in.Limit < 1 || in.Limit > 100 {
			w.WriteHeader(http.StatusBadRequest)
			w.Write([]byte(`{"error": {"code": "bad_param", "message": "limit must be an integer from 1 to 100"}}`))
			return
		}
		var out []string
		next, last := "", ""
		for _, ref := range slices.Sorted(maps.Keys(wd.entities)) {
			if !strings.HasPrefix(ref, "instance:") || ref <= in.Cursor {
				continue
			}
			if len(out) == in.Limit {
				next = fmt.Sprintf(`, "nextCursor": %q`, last)
				break
			}
			last = ref
			out = append(out, wd.entities[ref])
		}
		fmt.Fprintf(w, `{"items": [%s], "complete": true%s}`, strings.Join(out, ","), next)
	case strings.HasPrefix(p, "/_kigumi/cap/catalog.v1/entities/"):
		parts := strings.Split(strings.TrimPrefix(p, "/_kigumi/cap/catalog.v1/entities/"), "/")
		ref := parts[0] + ":" + strings.Join(parts[1:], "/")
		body, ok := wd.entities[ref]
		if !ok || who == "carol" && wd.hidden[ref] || who == "" && wd.noPlugin[ref] {
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"error": {"code": "not_found", "message": "no such entity"}}`))
			return
		}
		w.Write([]byte(body))
	default:
		http.NotFound(w, r)
	}
}

func (wd *world) get(t *testing.T, who, query string) (int, answer, string) {
	t.Helper()
	r := httptest.NewRequest("GET", "/_kigumi/cap/deployment-source.v1/deployments?"+query, nil)
	r.Header.Set("Authorization", "Bearer "+testToken)
	if who != "" {
		r.Header.Set(identityHeader, who)
	}
	w := httptest.NewRecorder()
	contracts.Handler(wd.s).ServeHTTP(w, r)
	var a answer
	body := w.Body.String()
	json.Unmarshal([]byte(body), &a)
	return w.Code, a, body
}

func line(items []deployment) string {
	var out []string
	for _, d := range items {
		out = append(out, d.ID+" "+d.Version+" "+d.Status+" "+cmp.Or(d.By, "-"))
	}
	return strings.Join(out, "; ")
}

func TestDeployments(t *testing.T) {
	wd := newWorld(t)
	code, a, body := wd.get(t, "alice", "entity=instance:default/receipts-prod")
	if code != 200 {
		t.Fatal(code, body)
	}
	if got, want := line(a.Items), "o1796292000 3333333 failed bob; h4 1.5.0 succeeded alice; h3 1111111 succeeded automated sync"; got != want {
		t.Errorf("items\n got %s\nwant %s", got, want)
	}
	if a.Current == nil || a.Current.ID != "h4" || a.Current.Revision != sha2 || a.Items[0].Message != "one or more objects failed to apply" {
		t.Errorf("%s", body)
	}
	if a.Source.Title != "Argo CD" || a.Source.URL != "https://argocd.example.com/applications/argocd/receipts-prod" || a.Health.Status != "healthy" || a.Sync.Status != "out_of_sync" {
		t.Errorf("%s", body)
	}
	if strings.Contains(body, "hunter2") {
		t.Error("an application's values went out")
	}
	wd.argo.mu.Lock()
	defer wd.argo.mu.Unlock()
	for _, q := range wd.argo.asked {
		if f := q.Get("fields"); f == "" || strings.Contains(f, "spec.source") {
			t.Errorf("asked for more than is read: %s", f)
		}
	}
}

func TestPaging(t *testing.T) {
	wd := newWorld(t)
	var got []string
	cursor := ""
	for range 5 {
		code, a, body := wd.get(t, "alice", "entity=instance:default/receipts-prod&limit=1&cursor="+cursor)
		if code != 200 || len(a.Items) != 1 || a.Current == nil {
			t.Fatal(code, body)
		}
		got = append(got, a.Items[0].ID)
		if cursor = a.NextCursor; cursor == "" {
			break
		}
	}
	if strings.Join(got, " ") != "o1796292000 h4 h3" {
		t.Error(got)
	}
	for _, bad := range []string{"x", "h", "h-1", "h99999999999999999999", "o1%3B", "%00"} {
		if code, _, _ := wd.get(t, "alice", "entity=instance:default/receipts-prod&cursor="+bad); code != 400 {
			t.Errorf("cursor %q: %d", bad, code)
		}
	}
	// One gone from the history since: the rest goes on after it.
	if _, a, _ := wd.get(t, "alice", "entity=instance:default/receipts-prod&cursor=h9"); line(a.Items[:1]) != "h4 1.5.0 succeeded alice" {
		t.Error(line(a.Items))
	}
}

func TestWhoSeesWhat(t *testing.T) {
	wd := newWorld(t)
	wd.hidden["instance:default/receipts-prod"] = true
	wd.noPlugin["instance:default/renamed"] = true
	for _, c := range []struct {
		who, query string
		want       int
	}{
		{"", "entity=instance:default/receipts-prod", 401},
		{"alice", "entity=receipts", 400},
		{"alice", "entity=instance:default/receipts-prod&limit=0", 400},
		{"alice", "entity=instance:default/gone", 404},
		{"carol", "entity=instance:default/receipts-prod", 404},
		{"bob", "entity=instance:default/receipts-prod", 403},
		{"alice", "entity=instance:default/renamed", 503},
	} {
		if code, _, body := wd.get(t, c.who, c.query); code != c.want {
			t.Errorf("%s %s: %d, want %d: %s", c.who, c.query, code, c.want, body)
		}
	}
}

// Whatever names the application, rule or annotation, it shows only when
// it is in a project the rule allows, and nothing tells that it is there.
func TestWhichApplication(t *testing.T) {
	wd := newWorld(t)
	for name, want := range map[string]string{"renamed": "2.0.0", "which": "b", "spoof": "", "payroll": "", "twice": "", "bad": "", "nothing": ""} {
		code, a, body := wd.get(t, "alice", "entity=instance:default/"+name)
		got := ""
		if a.Current != nil {
			got = a.Current.Version
		}
		if code != 200 || got != want {
			t.Errorf("%s: %d %q, want %q", name, code, got, want)
		}
		if want == "" && (len(a.Items) > 0 || a.Source.URL != "" || a.Health != nil || a.Sync != nil) {
			t.Errorf("%s shows something: %s", name, body)
		}
	}
	// No rule is for it.
	if code, a, _ := wd.get(t, "alice", "entity=component:default/receipts"); code != 200 || a.Current != nil {
		t.Error(code, a)
	}
	// The two that can't be shown are told the same.
	st := wd.s.settings.Load()
	for _, name := range []string{"payroll", "gone"} {
		tg := &target{server: st.servers["prod"], name: name, projects: []string{"dev"}}
		_, how := tg.find()
		if c := tg.condition("x", how); c.Reason != "ApplicationNotFound" {
			t.Errorf("%s: %s", name, c.Reason)
		}
	}
}

// A * in what the entity brings is no pattern.
func TestProjectPatternFromEntity(t *testing.T) {
	wd := newWorld(t)
	wd.configure(t, strings.Replace(fmt.Sprintf(oneServer, wd.dir, wd.argo.URL), `"{spec.owner|name}"`, `"{annotations.project}"`, 1))
	wd.entities["instance:default/payroll"] = instance("payroll", `, "annotations": {"project": "*"}`)
	if _, a, _ := wd.get(t, "alice", "entity=instance:default/payroll"); a.Current != nil {
		t.Error("an annotation with * reached every project")
	}
	wd.entities["instance:default/payroll"] = instance("payroll", `, "annotations": {"project": "finance"}`)
	if _, a, _ := wd.get(t, "alice", "entity=instance:default/payroll"); a.Current == nil {
		t.Error("the project named is not reached")
	}
}

func TestSeveralServers(t *testing.T) {
	wd := newWorld(t)
	other := newArgo(t)
	other.set("argocd/receipts-prod", simpleApp(t, "dev", "7.0.0"), false)
	other.down = 500
	wd.entities["instance:default/away"] = strings.Replace(instance("away", ""), "kigumi-system/prod", "kigumi-system/test", 1)
	wd.entities["instance:default/nowhere"] = strings.Replace(instance("nowhere", ""), "kigumi-system/prod", "kigumi-system/lab", 1)
	wd.configure(t, fmt.Sprintf(`{"secretsDir": %q, "servers": [
		{"id": "prod", "url": %q, "read": {"source": "token", "token": {"file": "prod"}}},
		{"id": "test", "url": %q, "projects": ["dev", "qa"], "read": {"source": "token", "token": {"file": "prod"}}}],
		"apps": [{"match": {"kinds": ["instance"]}, "app": "{name}", "server": "{spec.environment|name}", "projects": ["*"]}]}`, wd.dir, wd.argo.URL, other.URL))
	if code, a, body := wd.get(t, "alice", "entity=instance:default/receipts-prod"); code != 200 || a.Source.Title != "Argo CD (prod)" {
		t.Error(code, body)
	}
	if code, _, body := wd.get(t, "alice", "entity=instance:default/away"); code != 503 || !strings.Contains(body, "Argo CD (test) isn't responding") {
		t.Error(code, body)
	}
	if code, a, _ := wd.get(t, "alice", "entity=instance:default/nowhere"); code != 200 || len(a.Items) != 0 {
		t.Error(code)
	}
	other.mu.Lock()
	defer other.mu.Unlock()
	if !slices.Equal(other.asked[0]["projects"], []string{"dev", "qa"}) {
		t.Error(other.asked[0])
	}
}

// The stream tells changes; a list heals those it did not; what an outage
// leaves is answered for downAfter, and then no more.
func TestLive(t *testing.T) {
	wd := newWorld(t)
	version := func() string {
		code, a, _ := wd.get(t, "alice", "entity=instance:default/nothing")
		if code != 200 {
			return fmt.Sprint(code)
		}
		if a.Current == nil {
			return ""
		}
		return a.Current.Version
	}
	streaming := func() bool { wd.argo.mu.Lock(); defer wd.argo.mu.Unlock(); return len(wd.argo.streams) == 1 }
	eventually(t, "a stream", streaming)
	wd.argo.set("argocd/nothing", simpleApp(t, "dev", "1"), true)
	eventually(t, "an added application", func() bool { return version() == "1" })
	wd.argo.set("argocd/nothing", nil, true)
	eventually(t, "a deleted application", func() bool { return version() == "" })
	wd.argo.set("argocd/nothing", simpleApp(t, "dev", "2"), false) // the stream misses it
	wd.argo.cut()
	eventually(t, "a missed change after the stream opened again", func() bool { return version() == "2" })

	srv := wd.s.settings.Load().servers["prod"]
	wd.argo.mu.Lock()
	wd.argo.down = 503
	wd.argo.mu.Unlock()
	wd.argo.cut()
	eventually(t, "a failure", func() bool { srv.mu.RLock(); defer srv.mu.RUnlock(); return srv.err != nil })
	if version() != "2" {
		t.Error("a moment's outage shows:", version())
	}
	srv.mu.Lock()
	srv.failing = srv.failing.Add(-downAfter) // as if it began that long ago
	srv.mu.Unlock()
	if version() != "503" {
		t.Error("still answered after", downAfter)
	}
	eventually(t, "the condition says why", func() bool {
		wd.s.note()
		c, _ := wd.s.health.Get(condReachable)
		return c.Status == "False" && strings.Contains(c.Message, "prod: it answered 503")
	})
	wd.argo.mu.Lock()
	wd.argo.down = 0
	wd.argo.mu.Unlock()
	eventually(t, "it is back", func() bool { return version() == "2" })
}

// follow runs a server that reads g, until the test ends, and gives the
// tag an application's image has there, and the names it told changed.
func follow(t *testing.T, g *argo) (image func(name string) string, changed func() []string) {
	t.Helper()
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "prod"), []byte("argo-token"), 0o600)
	st, err := parseConfig([]byte(fmt.Sprintf(oneServer, dir, g.URL)))
	if err != nil {
		t.Fatal(err)
	}
	srv := st.servers["prod"]
	var mu sync.Mutex
	var names []string
	srv.now, srv.loaded = time.Now, func(*argoServer) {}
	srv.changed = func(_ *argoServer, a *application) {
		mu.Lock()
		defer mu.Unlock()
		names = addNew(names, a.Metadata.Name)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { srv.run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	eventually(t, "loaded", func() bool { return srv.down() == nil })
	return func(name string) string {
			if apps := srv.named("", name, []string{"*"}); len(apps) == 1 {
				return parseImage(apps[0].Status.Summary.Images[0]).tag
			}
			return ""
		}, func() []string {
			mu.Lock()
			defer mu.Unlock()
			return slices.Sorted(slices.Values(names))
		}
}

// A change made after a stream told what there is and before it hears
// changes is found at once, not at the next resync.
func TestMissedAtStart(t *testing.T) {
	g := newArgo(t)
	g.set("argocd/a", simpleApp(t, "dev", "1"), false)
	g.gap = func() {
		time.Sleep(settle / 2) // after the first list
		a := simpleApp(t, "dev", "2")
		a["status"].(map[string]any)["sync"] = map[string]any{"status": "OutOfSync"}
		g.set("argocd/a", a, false)
		g.set("argocd/b", simpleApp(t, "dev", "1"), false)
	}
	image, _ := follow(t, g)
	eventually(t, "both are found", func() bool { return image("a") == "2" && image("b") == "1" })
	g.mu.Lock()
	defer g.mu.Unlock()
	if slices.Sort(g.ones); !slices.Equal(g.ones, []string{"a", "b"}) {
		t.Error("read by themselves:", g.ones)
	}
}

// Changes Argo CD dropped are found at a resync.
func TestMissedLater(t *testing.T) {
	was := resync
	resync = 50 * time.Millisecond
	t.Cleanup(func() { resync = was })
	g := newArgo(t)
	g.set("argocd/a", simpleApp(t, "dev", "1"), false)
	g.set("argocd/b", simpleApp(t, "dev", "1"), false)
	image, changed := follow(t, g)
	g.set("argocd/b", nil, false)
	g.set("argocd/c", simpleApp(t, "dev", "3"), false)
	eventually(t, "c is found and b forgotten", func() bool { return image("c") == "3" && image("b") == "" })
	eventually(t, "both are told", func() bool { return slices.Equal(changed(), []string{"b", "c"}) })
}

// A stream that tells nothing, though there are applications, is told as
// what it is.
func TestHeldBack(t *testing.T) {
	wd := newWorld(t)
	held := newArgo(t)
	held.silent = true
	held.set("argocd/a", simpleApp(t, "dev", "1"), false)
	wd.configure(t, fmt.Sprintf(oneServer, wd.dir, held.URL))
	if err := wd.s.settings.Load().servers["prod"].down(); err == nil || !strings.Contains(err.Error(), "a proxy") {
		t.Error(err)
	}
}

// A token rotated in place takes; a wrong one is told as such.
func TestToken(t *testing.T) {
	wd := newWorld(t)
	c := wd.s.settings.Load().servers["prod"].client
	wd.argo.mu.Lock()
	wd.argo.token = "new-token"
	wd.argo.mu.Unlock()
	if _, err := c.list(t.Context()); err == nil || !strings.Contains(err.Error(), "refused the token") {
		t.Error(err)
	}
	os.WriteFile(filepath.Join(wd.dir, "prod"), []byte("new-token"), 0o600)
	if _, err := c.list(t.Context()); err != nil {
		t.Error(err)
	}
	os.Remove(filepath.Join(wd.dir, "prod"))
	if _, err := c.list(t.Context()); err == nil || strings.Contains(err.Error(), wd.dir) {
		t.Error(err)
	}
}

// The token stays with the address configured.
func TestRedirect(t *testing.T) {
	var got string
	other := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = r.Header.Get("Authorization") }))
	defer other.Close()
	from := httptest.NewServer(http.RedirectHandler(other.URL, http.StatusFound))
	defer from.Close()
	f := filepath.Join(t.TempDir(), "t")
	os.WriteFile(f, []byte("secret"), 0o600)
	c, err := newClient(from.URL, f, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.list(t.Context()); err == nil || got != "" {
		t.Error(err, got)
	}
}

// What changes tells the entity's owners, and its component's for the
// grid; what does not, such as Argo CD having looked again, tells nobody.
func TestEvents(t *testing.T) {
	wd := newWorld(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	wd.s.watch(ctx)
	eventually(t, "the index", func() bool { _, ready := wd.s.index.all(); return ready })
	eventually(t, "a stream", func() bool { wd.argo.mu.Lock(); defer wd.argo.mu.Unlock(); return len(wd.argo.streams) == 1 })
	told := func() []string { wd.mu.Lock(); defer wd.mu.Unlock(); return slices.Clone(wd.published) }
	if got := told(); len(got) > 0 {
		t.Fatal("told at the start:", got)
	}
	wd.argo.set("argocd/receipts-prod", receiptsApp(t), true) // as it was
	degraded := receiptsApp(t)
	degraded["status"].(map[string]any)["health"] = map[string]any{"status": "Degraded"}
	wd.argo.set("argocd/receipts-prod", degraded, true)
	eventually(t, "two events", func() bool { return len(told()) >= 2 })
	want := []string{"component:default/receipts group:default/dev,group:default/platform", "instance:default/receipts-prod group:default/dev"}
	if got := told(); !slices.Equal(got, want) {
		t.Errorf("told %q, want %q", got, want)
	}
	wd.mu.Lock()
	ids := slices.Clone(wd.ids)
	wd.mu.Unlock()
	if len(ids[0]) != 32 || ids[0] == ids[1] {
		t.Error("ids", ids)
	}
	// Another replica gives the same change the same id.
	wd.argo.mu.Lock()
	rv := wd.argo.rv
	wd.argo.mu.Unlock()
	wd.s.tell(fmt.Sprintf("prod|uid-argocd/receipts-prod|%d", rv), map[string]entry{"instance:default/receipts-prod": {owners: []string{"group:default/dev"}}})
	eventually(t, "the third event", func() bool { return len(told()) == 3 })
	wd.mu.Lock()
	if wd.ids[2] != ids[1] {
		t.Error("ids differ", wd.ids)
	}
	// An annotation that now names another application changes the answer.
	wd.entities["instance:default/renamed"] = instance("renamed", annotated("receipts-prod"))
	wd.mu.Unlock()
	wd.s.entities.Enqueue("instance:default/renamed")
	eventually(t, "the renamed instance's events", func() bool { return slices.Contains(told(), "instance:default/renamed group:default/dev") })
}

// An entity's page says how its annotation does, once that is known.
func TestAnnotationStatus(t *testing.T) {
	wd := newWorld(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	wd.s.watch(ctx)
	has := func(name, reason string) func() bool {
		return func() bool {
			wd.mu.Lock()
			defer wd.mu.Unlock()
			for p, b := range wd.status {
				if strings.Contains(p+b, name) && strings.Contains(b, reason) {
					return true
				}
			}
			return false
		}
	}
	for name, reason := range map[string]string{"renamed": "ApplicationFound", "spoof": "ApplicationNotFound", "twice": "SeveralApplications", "bad": "ApplicationInvalid"} {
		eventually(t, name+" "+reason, has("/"+name, reason))
	}
	if has("/receipts-prod", "Ready")() || has("/nothing", "Ready")() {
		t.Error("an entity without the annotation has a status")
	}
	eventually(t, "a stream", func() bool { wd.argo.mu.Lock(); defer wd.argo.mu.Unlock(); return len(wd.argo.streams) == 1 })
	wd.argo.set("argocd/shared", nil, true)
	eventually(t, "the application is gone", has("/renamed", "ApplicationNotFound"))
	// A deleted entity is forgotten.
	wd.mu.Lock()
	delete(wd.entities, "instance:default/twice")
	wd.mu.Unlock()
	wd.s.entities.Enqueue("instance:default/twice")
	eventually(t, "forgotten", func() bool { all, _ := wd.s.index.all(); _, has := all["instance:default/twice"]; return !has })
}

// A catalog of more entities than a page is read whole.
func TestManyEntities(t *testing.T) {
	wd := newWorld(t)
	for i := range 250 {
		name := fmt.Sprintf("many-%03d", i)
		wd.entities["instance:default/"+name] = instance(name, "")
	}
	want := 0
	for ref := range wd.entities {
		if strings.HasPrefix(ref, "instance:") {
			want++
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	wd.s.watch(ctx)
	eventually(t, "every entity", func() bool { all, ready := wd.s.index.all(); return ready && len(all) == want })
}

// Metrics and conditions tell admins how it goes, and the README lists them.
func TestMetrics(t *testing.T) {
	wd := newWorld(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	wd.s.watch(ctx)
	scrape := func() string { _, body := wd.call("GET", "/_kigumi/metrics", ""); return body }
	for _, want := range []string{`entities{result="found"} 3`, `entities{result="missing"} 3`, `entities{result="ambiguous"} 1`, `entities{result="unmatched"} 1`, `applications{server="prod"} 5`, `server_up{server="prod"} 1`} {
		eventually(t, want, func() bool { return strings.Contains(scrape(), "deployment_source_argocd_"+want) })
	}
	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	if missing, extra := metrics.Undocumented(wd.s.m.reg, string(readme)); len(missing)+len(extra) > 0 {
		t.Errorf("not in the README: %v; no longer there: %v", missing, extra)
	}
	// Nothing can be read: the token lacks the permission.
	wd.argo.mu.Lock()
	wd.argo.apps = map[string]map[string]any{}
	wd.argo.mu.Unlock()
	wd.argo.cut()
	eventually(t, "no applications", func() bool { return wd.s.settings.Load().servers["prod"].count() == 0 })
	wd.s.note()
	if c, _ := wd.s.health.Get(condApplications); c.Status != "False" || c.Severity != "Warning" {
		t.Errorf("%+v", c)
	}
}

// The plugin is ready once configured, whatever its servers do.
func TestHealthAnswer(t *testing.T) {
	wd := &world{s: newServer(testToken)}
	if code, _ := wd.call("GET", "/_kigumi/health", ""); code != 503 {
		t.Error("ready without a config")
	}
	if code, body := wd.call("PUT", "/_kigumi/config", `{}`); code != 400 || !strings.Contains(body, "secretsDir is required") {
		t.Error(code, body)
	}
	wd = newWorld(t)
	wd.argo.mu.Lock()
	wd.argo.down = 500
	wd.argo.mu.Unlock()
	if code, body := wd.call("GET", "/_kigumi/health", ""); code != 200 {
		t.Error(code, body)
	}
}

func TestConfig(t *testing.T) {
	dir := t.TempDir()
	notPEM := filepath.Join(dir, "ca")
	os.WriteFile(notPEM, []byte("x"), 0o600)
	good := fmt.Sprintf(oneServer, dir, "http://127.0.0.1:1")
	for _, c := range []struct{ old, new, want string }{
		{"", "", ""},
		{`"secretsDir"`, `"secretDir"`, "unknown field"},
		{`"id": "prod"`, `"id": "Prod"`, "lowercase"},
		{"http://127.0.0.1:1", "ftp://x", "servers.prod.url"},
		{"http://127.0.0.1:1", "https://u:p@x", "servers.prod.url"},
		{`"file": "prod"`, `"file": "../prod"`, "a file name"},
		{`"source": "token", "token": {"file": "prod"}`, `"source": "none"`, "source token is required"},
		{`"id": "prod",`, `"id": "prod", "caFile": "` + notPEM + `",`, "no certificate"},
		{`"id": "prod",`, `"id": "prod", "projects": ["a*"],`, "not a project"},
		{`{"kinds": ["instance"]}`, `{"owners": ["me"]}`, "no person"},
		{`"{name}"`, `"{nam}"`, "apps[0].app"},
		{`"projects": ["{spec.owner|name}", "shared-*"]`, `"projects": []`, "apps[0].projects"},
		{`"{spec.owner|name}"`, `"A B"`, "not a project's name"},
		{`"app": "{name}"`, `"app": "{name}", "server": "test"`, "no server has the id"},
		{`"app": "{name}"`, `"app": "{name}", "version": "tag"`, "version"},
		{`"app": "{name}"`, `"app": "{name}", "version": "chart", "image": "x"`, "image is for"},
		{`"servers": [`, `"servers": [{"id": "two", "url": "https://x", "read": {"source": "token", "token": {"file": "x"}}}, `, "server is required"},
	} {
		_, err := parseConfig([]byte(strings.Replace(good, c.old, c.new, 1)))
		if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s: %v, want %q", c.new, err, c.want)
		}
	}
}

// Configured anew, the servers of before are read no more.
func TestConfiguredAnew(t *testing.T) {
	wd := newWorld(t)
	before := wd.argo
	wd.argo = newArgo(t)
	wd.argo.set("argocd/receipts-prod", simpleApp(t, "dev", "8"), false)
	wd.configure(t, fmt.Sprintf(oneServer, wd.dir, wd.argo.URL))
	if _, a, _ := wd.get(t, "alice", "entity=instance:default/receipts-prod"); a.Current == nil || a.Current.Version != "8" {
		t.Errorf("%+v", a.Current)
	}
	eventually(t, "the old stream ends", func() bool { before.mu.Lock(); defer before.mu.Unlock(); return len(before.streams) == 0 })
}
