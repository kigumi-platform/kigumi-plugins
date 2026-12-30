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
	"strings"
	"sync"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/software"
)

const testToken = "test-token"

func TestMain(m *testing.M) {
	readEvery, retryMin, noteEvery = 20*time.Millisecond, 10*time.Millisecond, 20*time.Millisecond
	os.Exit(contracts.Main(m))
}

// prom is a fake Prometheus. It answers what a real one did (testdata).
type prom struct {
	*httptest.Server
	mu      sync.Mutex
	answers map[string]json.RawMessage // by query
	down    int                        // a status every query is answered
	auth    string                     // the Authorization it wants
	tenant  string                     // last asked
	asked   map[string]int
}

func newProm(t *testing.T) *prom {
	g := &prom{asked: map[string]int{}, auth: "Bearer prom-token"}
	b, err := os.ReadFile("testdata/answers.json")
	if err == nil {
		err = json.Unmarshal(b, &g.answers)
	}
	if err != nil {
		t.Fatal(err)
	}
	g.Server = httptest.NewServer(http.HandlerFunc(g.serve))
	t.Cleanup(g.Close)
	return g
}

func (g *prom) serve(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	q := r.FormValue("query")
	g.asked[q]++
	g.tenant = r.Header.Get("X-Scope-OrgID")
	w.Header().Set("Content-Type", "application/json")
	switch a := g.answers[q]; {
	case r.URL.Path != "/api/v1/query" || r.Method != http.MethodPost:
		w.WriteHeader(http.StatusNotFound)
	case g.down != 0:
		w.WriteHeader(g.down)
	case r.Header.Get("Authorization") != g.auth:
		w.WriteHeader(http.StatusUnauthorized)
	case strings.Contains(q, "{{"):
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"status":"error","errorType":"bad_data","error":"invalid parameter \"query\": 1:4: parse error"}`))
	case a == nil:
		w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[]}}`))
	default:
		w.Write(a)
	}
}

// set makes q answer series with these labels.
func (g *prom) set(q string, series ...map[string]string) {
	res := []any{}
	for _, l := range series {
		res = append(res, map[string]any{"metric": l, "value": []any{1, "1"}})
	}
	b, _ := json.Marshal(map[string]any{"status": "success", "data": map[string]any{"resultType": "vector", "result": res}})
	g.mu.Lock()
	defer g.mu.Unlock()
	g.answers[q] = b
}

func (g *prom) fail(status int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.down = status
}

// world is the plugin with a fake core, whose catalog has entities, and a
// fake Prometheus.
type world struct {
	s         *server
	prom      *prom
	dir       string
	mu        sync.Mutex
	later     time.Duration // how far the plugin's clock is ahead
	stopped   time.Time     // when it stands still
	entities  map[string]string
	published []string
	status    map[string]string // by path, the last report
}

func instance(name, owner, annotation string) string {
	if annotation != "" {
		annotation = `, "annotations": {"kigumi/labels.software-source-prometheus": "` + annotation + `"}`
	}
	if owner != "" {
		owner = `"owner": "group:default/` + owner + `", `
	}
	return `{"apiVersion": "kigumi/v1", "kind": "Instance", "metadata": {"name": "` + name + `", "namespace": "default"` + annotation + `},
		"spec": {` + owner + `"instanceOf": "resource:default/x", "environment": "environment:kigumi-system/prod"}}`
}

const (
	head     = `{"secretsDir": %q, "servers": [{"id": "prod", "url": %q, "tenant": "acme", "read": {"source": "token", "token": {"file": "prod"}}}], `
	rabbit   = `"software": [{"name": "rabbitmq", "query": "rabbitmq_build_info", "versionLabel": "rabbitmq_version"}], `
	entities = `"entities": [{"match": {"kinds": ["instance"]}, "software": ["postgresql", "redis", "mysql", "rabbitmq"], "labels": {"service": "{name}"}, "limits": {"namespace": ["{spec.owner|name}", "shared-*"]}}]}`
)

func newWorld(t *testing.T) *world {
	t.Helper()
	wd := &world{s: newServer(testToken), prom: newProm(t), dir: t.TempDir(), status: map[string]string{}, entities: map[string]string{
		"instance:default/receipts-db": instance("receipts-db", "payments", ""),
		"instance:default/cache":       instance("cache", "payments", ""),
		"instance:default/sessions":    instance("sessions", "payments", ""),
		"instance:default/orders-db":   instance("orders-db", "orders", ""),
		"instance:default/stock-db":    instance("stock-db", "orders", ""),
		"instance:default/queue":       instance("queue", "orders", ""),
		"instance:default/renamed":     instance("renamed", "payments", "service=receipts-db"),
		"instance:default/spoof":       instance("spoof", "payments", "service=orders-db"),
		"instance:default/reach":       instance("reach", "payments", "service=orders-db,namespace=orders"),
		"instance:default/bad":         instance("bad", "payments", "receipts-db"),
		"instance:default/star":        instance("star", "payments", "service=*"),
		"instance:default/ownerless":   instance("ownerless", "", ""),
		"instance:default/nothing":     instance("nothing", "payments", ""),
		"component:default/web":        `{"apiVersion": "kigumi/v1", "kind": "Component", "metadata": {"name": "web", "namespace": "default"}, "spec": {"owner": "group:default/payments"}}`,
	}}
	os.WriteFile(filepath.Join(wd.dir, "prod"), []byte("prom-token\n"), 0o600)
	wd.s.now = func() time.Time {
		wd.mu.Lock()
		defer wd.mu.Unlock()
		if !wd.stopped.IsZero() {
			return wd.stopped
		}
		return time.Now().Add(wd.later)
	}
	core := httptest.NewServer(contracts.Core(http.HandlerFunc(wd.core)))
	t.Cleanup(core.Close)
	wd.s.connect(core.URL)
	t.Cleanup(wd.s.stop)
	wd.configure(t, fmt.Sprintf(head+rabbit+entities, wd.dir, wd.prom.URL))
	return wd
}

// configure applies cfg and waits until every server was read.
func (wd *world) configure(t *testing.T, cfg string) {
	t.Helper()
	if code, body := wd.call("PUT", "/_kigumi/config", "", cfg); code != http.StatusNoContent {
		t.Fatal(code, body)
	}
	for _, p := range wd.s.settings.Load().servers {
		eventually(t, "the first read of "+p.id, func() bool {
			p.mu.RLock()
			defer p.mu.RUnlock()
			return p.tried
		})
	}
}

// call calls the plugin as core does.
func (wd *world) call(method, path, who, body string) (int, string) {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	if who != "" {
		r.Header.Set("X-Kigumi-Identity", who)
	}
	w := httptest.NewRecorder()
	contracts.Handler(wd.s).ServeHTTP(w, r)
	return w.Code, w.Body.String()
}

// ask is what the plugin tells of one entity: its software, or why not.
func (wd *world) ask(t *testing.T, ref string) string {
	t.Helper()
	code, body := wd.call("POST", "/_kigumi/cap/software-source.v1/software/query", "user:default/alice", `{"entities": ["`+ref+`"]}`)
	var a software.Answer
	if code != 200 || json.Unmarshal([]byte(body), &a) != nil {
		t.Fatal(ref, code, body)
	}
	var out []string
	for _, c := range a.Items {
		if c.Method != software.Metrics || c.Tool != "Prometheus" || c.ObservedAt.IsZero() {
			t.Errorf("%s: %+v", ref, c)
		}
		for _, p := range c.Software {
			if p.Purl != "pkg:generic/"+p.Name {
				t.Errorf("%s: purl %q", ref, p.Purl)
			}
			out = append(out, p.Name+" "+p.Version)
		}
	}
	for _, f := range a.Failures {
		out = append(out, string(f.Reason)+": "+f.Message)
	}
	return strings.Join(out, ", ")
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
	who, p := r.Header.Get("X-Kigumi-Identity"), r.URL.Path
	switch {
	case p == "/_kigumi/cap/permission.v1/authorize":
		var in struct {
			Checks []struct{ Permission string } `json:"checks"`
		}
		json.NewDecoder(r.Body).Decode(&in)
		var res []string
		for _, c := range in.Checks {
			res = append(res, fmt.Sprintf(`{"allow": %t}`, c.Permission == "software-source.software.read" && who != "user:default/bob"))
		}
		fmt.Fprintf(w, `{"results": [%s]}`, strings.Join(res, ","))
	case p == "/_kigumi/events" && r.Method == http.MethodPost:
		var in struct {
			Events []struct{ Type, Subject string } `json:"events"`
		}
		json.NewDecoder(r.Body).Decode(&in)
		for _, e := range in.Events {
			wd.published = append(wd.published, e.Type+" "+e.Subject)
		}
		w.WriteHeader(http.StatusAccepted)
		w.Write([]byte(`{"accepted": 1}`))
	case strings.HasPrefix(p, "/_kigumi/cap/entity-status.v1/"), strings.HasPrefix(p, "/_kigumi/cap/catalog.v1/statuses"):
		var raw json.RawMessage
		json.NewDecoder(r.Body).Decode(&raw)
		wd.status[p] = string(raw)
		w.WriteHeader(http.StatusNoContent)
	case p == "/_kigumi/cap/catalog.v1/entities/query":
		var items []string
		for ref, e := range wd.entities {
			if strings.HasPrefix(ref, "instance:") {
				items = append(items, e)
			}
		}
		fmt.Fprintf(w, `{"items": [%s], "total": %d, "complete": true}`, strings.Join(items, ","), len(items))
	case strings.HasPrefix(p, "/_kigumi/cap/catalog.v1/entities/"):
		ref := strings.Replace(strings.TrimPrefix(p, "/_kigumi/cap/catalog.v1/entities/"), "/", ":", 1)
		e := wd.entities[ref]
		if e == "" || who == "user:default/carol" && ref == "instance:default/receipts-db" {
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"error": {"code": "not_found", "message": "no such entity"}}`))
			return
		}
		w.Write([]byte(e))
	default:
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte(`{"error": {"code": "capability_not_found", "message": "none"}}`))
	}
}

// What the real exporters answered is told of the entities it belongs to,
// and of no others.
func TestSoftware(t *testing.T) {
	wd := newWorld(t)
	const none = "no_software: Prometheus has no version for it."
	for ref, want := range map[string]string{
		"instance:default/receipts-db": "postgresql 17.12",
		"instance:default/cache":       "redis 7.4.12",
		"instance:default/sessions":    "valkey 8.1.13", // and not the Redis it is compatible with
		"instance:default/orders-db":   "mysql 8.4.13",
		"instance:default/stock-db":    "mariadb 11.4.14-MariaDB-ubu2404",
		"instance:default/queue":       "rabbitmq 4.4.2",
		"instance:default/renamed":     "postgresql 17.12",
		"instance:default/nothing":     none,
		// The annotation reaches no other team's metrics.
		"instance:default/spoof":     none,
		"instance:default/star":      none,
		"instance:default/reach":     "no_software: The label namespace can't be set here. Ask your platform team.",
		"instance:default/bad":       "no_software: Write the labels as name=value, with commas between, such as service=legacy-receipts.",
		"instance:default/ownerless": "no_software: ", // see below
		"component:default/web":      "",              // no rule
	} {
		got := wd.ask(t, ref)
		if ref == "instance:default/ownerless" { // shared-* needs no owner
			want = none
		}
		if got != want {
			t.Errorf("%s: %q, want %q", ref, got, want)
		}
	}
	wd.prom.mu.Lock()
	defer wd.prom.mu.Unlock()
	if wd.prom.tenant != "acme" {
		t.Errorf("asked for the tenant %q", wd.prom.tenant)
	}
	// Entities add no queries.
	if len(wd.prom.asked) != 4 {
		t.Errorf("asked %v", wd.prom.asked)
	}
}

func TestLimitWithoutValue(t *testing.T) {
	wd := newWorld(t)
	wd.configure(t, fmt.Sprintf(head+strings.Replace(entities, `, "rabbitmq"`, "", 1), wd.dir, wd.prom.URL))
	wd.configure(t, strings.Replace(fmt.Sprintf(head+rabbit+entities, wd.dir, wd.prom.URL), `, "shared-*"`, "", 1))
	if got := wd.ask(t, "instance:default/ownerless"); got != "no_software: A field that finds its metrics is empty: spec.owner." {
		t.Error(got)
	}
}

func TestPermission(t *testing.T) {
	wd := newWorld(t)
	if code, got := wd.call("GET", "/_kigumi/health", "", ""); code != 200 {
		t.Error(code, got)
	}
	const path, body = "/_kigumi/cap/software-source.v1/software/query", `{"entities": ["instance:default/receipts-db"]}`
	if code, got := wd.call("POST", path, "user:default/bob", body); code != 403 {
		t.Error("without the permission:", code, got)
	}
	if code, got := wd.call("POST", path, "user:default/carol", `{"entities": ["instance:default/receipts-db", "instance:default/cache"]}`); code != 200 || strings.Contains(got, "postgresql") || strings.Contains(got, "receipts") || !strings.Contains(got, "instance:default/cache") {
		t.Error("of what carol can't read:", code, got)
	}
	if code, got := wd.call("POST", path, "user:default/alice", `{"entities": ["instance:default/gone", "instance:default/cache"]}`); code != 200 || strings.Contains(got, "gone") || !strings.Contains(got, "instance:default/cache") {
		t.Error("of what isn't there:", code, got)
	}
}

// Every version there is of one entity is told, each once.
func TestSeveralVersions(t *testing.T) {
	wd := newWorld(t)
	pg := func(instance, version string) map[string]string {
		return map[string]string{"namespace": "payments", "service": "receipts-db", "instance": instance, "short_version": version}
	}
	wd.prom.set("pg_static", pg("a", "14.9.0"), pg("b", "17.2.0"), pg("c", "17.2.0"), map[string]string{"namespace": "payments", "service": "receipts-db"})
	eventually(t, "both versions", func() bool {
		return wd.ask(t, "instance:default/receipts-db") == "postgresql 14.9, postgresql 17.2"
	})
}

func TestReadyMade(t *testing.T) {
	for _, q := range readyMade {
		if q.label == "" || q.pick == nil {
			t.Errorf("%s: %+v", q.software, q)
		}
	}
	for version, want := range map[string]string{
		"v1.33.2": "kubernetes 1.33.2", "v1.31.2-eks-7f9249a": "amazon-eks 1.31.2-eks-7f9249a", "v1.30.5-gke.1014001": "google-kubernetes-engine 1.30.5-gke.1014001",
		"v1.32.1+k3s1": "kubernetes 1.32.1+k3s1", "v0.7.2": " ", "": " ",
	} {
		if name, v := kubernetes(map[string]string{"git_version": version}); name+" "+v != want {
			t.Errorf("%q is %q %q", version, name, v)
		}
	}
	for version, want := range map[string]string{"17.12.0": "17.12", "9.6.0": "9.6.0", "16.4": "16.4", "": ""} {
		if _, v := postgresql(map[string]string{"short_version": version}); v != want {
			t.Errorf("PostgreSQL %q is %q", version, v)
		}
	}
}

// A change is told once it is there, and a gap in the metrics isn't one.
func TestChanged(t *testing.T) {
	wd := newWorld(t)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	wd.s.watch(ctx)
	eventually(t, "every entity is read", func() bool {
		wd.s.index.mu.Lock()
		defer wd.s.index.mu.Unlock()
		e := wd.s.index.entries["instance:default/receipts-db"]
		return wd.s.index.ready && e != nil && e.told != ""
	})
	told := func() (out []string) {
		wd.mu.Lock()
		defer wd.mu.Unlock()
		return append(out, wd.published...)
	}
	pg := map[string]string{"namespace": "payments", "service": "receipts-db", "short_version": "17.12.0"}
	wd.prom.set("pg_static")
	eventually(t, "the gap", func() bool { return strings.HasPrefix(wd.ask(t, "instance:default/receipts-db"), "no_software") })
	wd.prom.set("pg_static", pg)
	eventually(t, "the end of the gap", func() bool { return wd.ask(t, "instance:default/receipts-db") == "postgresql 17.12" })
	if got := told(); len(got) > 0 {
		t.Errorf("told of a gap: %v", got)
	}
	pg["short_version"] = "18.1.0"
	wd.prom.set("pg_static", pg)
	eventually(t, "the events", func() bool { return len(told()) == 2 })
	for _, e := range told() { // renamed shows the same metrics
		if e != software.Changed+" instance:default/receipts-db" && e != software.Changed+" instance:default/renamed" {
			t.Error(e)
		}
	}
	// One that had none when it was asked about is news, whatever the reason
	// was, such as an owner the plugin couldn't see.
	if got := wd.ask(t, "instance:default/ownerless"); !strings.HasPrefix(got, "no_software") {
		t.Error(got)
	}
	wd.mu.Lock()
	wd.entities["instance:default/ownerless"] = instance("ownerless", "payments", "service=receipts-db")
	wd.published = nil
	wd.mu.Unlock()
	wd.s.entities.Enqueue(everything)
	eventually(t, "its first version", func() bool { return slices.Equal(told(), []string{software.Changed + " instance:default/ownerless"}) })
	// The annotations' state is on their entities.
	reported := func(ref, reason string) bool {
		wd.mu.Lock()
		defer wd.mu.Unlock()
		for p, b := range wd.status {
			if strings.HasSuffix(p, ref) && strings.Contains(b, `"`+reason+`"`) {
				return true
			}
		}
		return false
	}
	for ref, reason := range map[string]string{"renamed": "MetricsFound", "spoof": "MetricsNotFound", "reach": "LabelsInvalid", "bad": "LabelsInvalid"} {
		eventually(t, ref+" is "+reason, func() bool { return reported(ref, reason) })
	}
}

// What was read answers for a while, and then nothing old does.
func TestAway(t *testing.T) {
	wd := newWorld(t)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	wd.s.watch(ctx)
	wd.prom.fail(503)
	cond := func(name, reason string) bool {
		c, ok := wd.s.health.Get(name)
		return ok && c.Reason == reason
	}
	eventually(t, "the condition", func() bool { return cond(condReachable, "NotReachable") })
	if got := wd.ask(t, "instance:default/receipts-db"); got != "postgresql 17.12" {
		t.Error("just after:", got)
	}
	wd.mu.Lock()
	wd.later = 2 * staleAfter
	wd.mu.Unlock()
	if got := wd.ask(t, "instance:default/receipts-db"); got != "unavailable: Prometheus can't be read right now." {
		t.Error("long after:", got)
	}
	wd.prom.fail(401)
	eventually(t, "the refusal", func() bool {
		return wd.ask(t, "instance:default/receipts-db") == "refused: kigumi doesn't have access to Prometheus."
	})
	if c, _ := wd.s.health.Get(condReachable); strings.Contains(c.Message, "127.0.0.1") || strings.Contains(c.Message, "prom-token") {
		t.Error("the condition tells too much:", c.Message)
	}
	wd.prom.fail(0)
	eventually(t, "it is back", func() bool { return wd.ask(t, "instance:default/receipts-db") == "postgresql 17.12" })
	eventually(t, "the condition clears", func() bool { c, _ := wd.s.health.Get(condReachable); return c.Status == health.True })
}

// A query that is wrong is told to admins, by name, and leaves the others.
func TestWrongQueries(t *testing.T) {
	wd := newWorld(t)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	wd.s.watch(ctx)
	wd.prom.mu.Lock()
	wd.prom.answers["one"] = json.RawMessage(`{"status":"success","data":{"resultType":"scalar","result":[1,"1"]}}`)
	wd.prom.answers["partly"] = json.RawMessage(`{"status":"success","warnings":["a store is away"],"data":{"resultType":"vector","result":[]}}`)
	wd.prom.mu.Unlock()
	for query, want := range map[string]string{
		"{{":        "prod, erlang: it answered 400: invalid parameter",
		"one":       "prod, erlang: the query gives a scalar",
		"partly":    "prod, erlang: the answer can lack some: a store is away",
		"pg_static": "prod, erlang: no series has the label nope",
	} {
		wd.configure(t, fmt.Sprintf(head+`"software": [{"name": "erlang", "query": %q, "versionLabel": "nope"}], `+
			`"entities": [{"match": {"kinds": ["component"]}, "software": ["erlang"], "limits": {"namespace": ["*"]}}, {"match": {"kinds": ["instance"]}, "software": ["postgresql"], "labels": {"service": "{name}"}, "limits": {"namespace": ["*"]}}]}`, wd.dir, wd.prom.URL, query))
		eventually(t, want, func() bool { c, _ := wd.s.health.Get(condQueries); return strings.HasPrefix(c.Message, want) })
		if got := wd.ask(t, "instance:default/receipts-db"); got != "postgresql 17.12" {
			t.Errorf("%s: %s", query, got)
		}
		if c, _ := wd.s.health.Get(condReachable); c.Status != health.True {
			t.Errorf("%s: %+v", query, c)
		}
	}
}

// Someone who asked before the metrics were read is told when they are.
func TestPending(t *testing.T) {
	wd := newWorld(t)
	st := wd.s.settings.Load()
	p := st.servers["prod"]
	q := p.queries[0]
	empty := &promServer{id: "prod", title: "Prometheus", results: map[*query]*result{}, now: wd.s.now}
	tg := &target{server: empty, queries: []*query{q}, labels: []label{{"service", "receipts-db"}}}
	if _, _, f := tg.parts(time.Now()); f == nil || f.Reason != software.Pending {
		t.Fatalf("%+v", f)
	}
	ref := "instance:default/receipts-db"
	en := &entry{target: tg}
	wd.s.index.mu.Lock()
	wd.s.index.entries[ref], wd.s.index.pending[ref] = en, true
	wd.s.index.mu.Unlock()
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	go wd.s.events.Run(ctx)
	empty.results[q] = p.result(q)
	wd.s.look(ref, en)
	eventually(t, "the event", func() bool { wd.mu.Lock(); defer wd.mu.Unlock(); return len(wd.published) == 1 })
}

func TestCredentials(t *testing.T) {
	wd := newWorld(t)
	wd.prom.mu.Lock()
	wd.prom.auth = "Basic a2lndW1pOnByb20tdG9rZW4=" // kigumi:prom-token
	wd.prom.mu.Unlock()
	wd.configure(t, strings.Replace(fmt.Sprintf(head+rabbit+entities, wd.dir, wd.prom.URL), `"file": "prod"`, `"file": "prod", "username": "kigumi"`, 1))
	if got := wd.ask(t, "instance:default/receipts-db"); got != "postgresql 17.12" {
		t.Error("with a password:", got)
	}
	wd.prom.mu.Lock()
	wd.prom.auth = ""
	wd.prom.mu.Unlock()
	wd.configure(t, `{"servers": [{"id": "open", "url": "`+wd.prom.URL+`/"}], `+rabbit+entities)
	if got := wd.ask(t, "instance:default/receipts-db"); got != "postgresql 17.12" {
		t.Error("without a credential:", got)
	}
}

func TestConfigErrors(t *testing.T) {
	good := `{"servers": [{"id": "a", "url": "https://prometheus.example.com"}], "entities": [{"match": {"kinds": ["instance"]}, "software": ["redis"], "labels": {"service": "{name}"}, "limits": {"namespace": ["*"]}}]}`
	if _, err := parseConfig([]byte(good)); err != nil {
		t.Fatal(err)
	}
	for want, change := range map[string][2]string{
		"unknown field":          {`"id": "a"`, `"id": "a", "skipVerify": true`},
		"url: an http or https":  {`https://prometheus`, `https://user:pass@prometheus`},
		"twice":                  {`}], "entities"`, `}, {"id": "a", "url": "https://b.example.com"}], "entities"`},
		"server is required":     {`}], "entities"`, `}, {"id": "b", "url": "https://b.example.com"}], "entities"`},
		"no server has the id":   {`"software": ["redis"]`, `"software": ["redis"], "server": "b"`},
		`"mongodb" has no query`: {`["redis"]`, `["mongodb"]`},
		"limits: 1 to":           {`"limits": {"namespace": ["*"]}`, `"limits": {}`},
		"limits.namespace: 1 to": {`["*"]`, `[]`},
		"it is in limits too":    {`"service": "{name}"`, `"namespace": "{name}"`},
		"is not a label's name":  {`"service"`, `"ser-vice"`},
		"labels.service":         {`{name}`, `{nmae}`},
		"me and my-groups":       {`"kinds": ["instance"]`, `"kinds": ["instance"], "owners": ["me"]`},
		"secretsDir is required": {`example.com"}`, `example.com", "read": {"source": "token", "token": {"file": "a"}}}`},
		"versionLabel":           {`"entities"`, `"software": [{"name": "x", "query": "x", "versionLabel": ""}], "entities"`},
		"caFile":                 {`example.com"}`, `example.com", "caFile": "/nowhere"}`},
		"tenant":                 {`example.com"}`, `example.com", "tenant": "a b"}`},
	} {
		cfg := strings.Replace(good, change[0], change[1], 1)
		if _, err := parseConfig([]byte(cfg)); cfg == good || err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", want, err)
		}
	}
}
