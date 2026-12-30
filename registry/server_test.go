package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

const testToken = "test-token"

func TestMain(m *testing.M) {
	if os.Getenv("REGISTRY_TEST_LOG") == "" {
		slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	}
	os.Exit(contracts.Main(m))
}

// The catalog's oci Repository the sample Harbor pushes are of.
const (
	harborURL = "oci://harbor.example.com/payments/api"
	repoRef   = "repository:default/payments-api"
)

// rig is the plugin with a fake core.
type rig struct {
	t       *testing.T
	s       *server
	dir     string
	core    *httptest.Server
	data    string // the data directory
	stop    context.CancelFunc
	cfg     string
	lastCfg string       // as last configured
	ahead   atomic.Int64 // how far the plugin's clock is ahead, a time.Duration

	coreDown, partial bool // core takes no events; the catalog has not read every source

	mu       sync.Mutex
	events   []map[string]any
	audits   []map[string]any
	archived bool
	// entities are the catalog's, by path, for reads as a person; nobody
	// reads none.
	entities map[string]any
}

// identities: alice holds everything, forwarder registry.event.create
// only, bob nothing.
func allow(identity, perm string) bool {
	switch identity {
	case "alice":
		return true
	case "forwarder":
		return perm == "registry.event.create"
	}
	return false
}

func newRig(t *testing.T) *rig {
	g := &rig{t: t}
	g.core = httptest.NewServer(contracts.Core(http.HandlerFunc(g.fakeCore)))
	t.Cleanup(g.core.Close)
	g.dir = secretsDir(t, map[string]string{"harbor": "harbor-secret", "hub": "hub-secret"})
	g.data = t.TempDir()
	g.cfg = fmt.Sprintf(`{"secretsDir": %q, "registries": [
		{"id": "harbor", "type": "harbor", "host": "harbor.example.com", "webhookSecret": "harbor"},
		{"id": "hub", "type": "dockerhub", "webhookSecret": "hub"},
		{"id": "quay", "type": "quay"}]}`, g.dir)
	g.start()
	return g
}

// start starts the plugin on the rig's data directory, stopping the one
// that runs.
func (g *rig) start() {
	g.t.Helper()
	if g.stop != nil {
		g.stop()
	}
	db, err := store.Open(context.Background(), store.Options{DataDir: g.data, Migrations: migrations})
	if err != nil {
		g.t.Fatal(err)
	}
	s := newServer(testToken, g.core.URL, db)
	s.now = func() time.Time { return time.Now().Add(time.Duration(g.ahead.Load())) }
	g.s = s
	g.configure(g.cfg)
	ctx, cancel := context.WithCancel(context.Background())
	g.stop = func() {
		cancel()
		s.bg.Wait()
		db.Close()
	}
	g.t.Cleanup(g.stop)
	s.run(ctx)
}

// set changes the fakes.
func (g *rig) set(f func()) { g.mu.Lock(); defer g.mu.Unlock(); f() }

func (g *rig) configure(cfg string) {
	g.t.Helper()
	if rec := g.do("PUT", "/_kigumi/config", "", nil, cfg); rec.Code != http.StatusNoContent {
		g.t.Fatalf("config: %d %s", rec.Code, rec.Body)
	}
	g.lastCfg = cfg
}

func (g *rig) fakeCore(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+testToken {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	body, _ := io.ReadAll(r.Body)
	switch r.URL.Path {
	case "/_kigumi/cap/permission.v1/authorize":
		var in struct {
			Checks []struct {
				Permission string `json:"permission"`
			} `json:"checks"`
		}
		json.Unmarshal(body, &in)
		var res []map[string]bool
		for _, c := range in.Checks {
			res = append(res, map[string]bool{"allow": allow(r.Header.Get("X-Kigumi-Identity"), c.Permission)})
		}
		writeJSON(w, http.StatusOK, map[string]any{"results": res})
	case "/_kigumi/cap/catalog.v1/repositories/lookup":
		var in struct {
			URL string `json:"url"`
		}
		json.Unmarshal(body, &in)
		ans := map[string]any{"identity": "", "repositories": []any{}, "entities": []any{}, "complete": true}
		g.set(func() { ans["complete"] = !g.partial })
		if in.URL == harborURL || in.URL == "oci://quay.io/acme/api" || in.URL == "oci://docker.io/acme/api" {
			ans["identity"] = strings.TrimPrefix(in.URL, "oci://")
			ans["repositories"] = []any{g.repository(in.URL)}
		}
		writeJSON(w, http.StatusOK, ans)
	case "/_kigumi/events":
		var in struct {
			Events []map[string]any `json:"events"`
		}
		json.Unmarshal(body, &in)
		g.mu.Lock()
		if g.coreDown {
			g.mu.Unlock()
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		g.events = append(g.events, in.Events...)
		g.mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
	case "/_kigumi/audit":
		var in struct {
			Events []map[string]any `json:"events"`
		}
		json.Unmarshal(body, &in)
		g.mu.Lock()
		g.audits = append(g.audits, in.Events...)
		g.mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
	default:
		g.mu.Lock()
		e, ok := g.entities[r.URL.Path]
		g.mu.Unlock()
		if !ok || r.Header.Get("X-Kigumi-Identity") == "nobody" {
			writeError(w, http.StatusNotFound, "not_found", r.URL.Path)
			return
		}
		writeJSON(w, http.StatusOK, e)
	}
}

func (g *rig) repository(url string) map[string]any {
	g.mu.Lock()
	defer g.mu.Unlock()
	spec := map[string]any{"type": "oci", "url": url, "owner": "group:default/team-a"}
	if g.archived {
		spec["lifecycle"] = "archived"
	}
	return map[string]any{"kind": "Repository", "metadata": map[string]any{"namespace": "default", "name": "payments-api"}, "spec": spec}
}

// do sends a request to the plugin through the contract checks.
func (g *rig) do(method, path, identity string, header http.Header, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	for k, v := range header {
		req.Header[k] = v
	}
	req.Header.Set("Authorization", "Bearer "+testToken)
	if identity != "" {
		req.Header.Set("X-Kigumi-Identity", identity)
	}
	rec := httptest.NewRecorder()
	contracts.Handler(g.s).ServeHTTP(rec, req)
	return rec
}

// harbor sends the sample Harbor push straight, with secret.
func (g *rig) harbor(file, secret string) *httptest.ResponseRecorder {
	h := http.Header{"X-Kigumi-Webhook-Authorization": {secret}, "X-Forwarded-For": {"192.0.2.1"}, "Content-Type": {"application/json"}}
	return g.do("POST", "/_kigumi/cap/registry.v1/registries/harbor/hooks", "", h, string(payload(g.t, file)))
}

// waitEvents waits until n events are published and answers them.
func (g *rig) waitEvents(n int) []map[string]any {
	g.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		g.mu.Lock()
		evs := slices.Clone(g.events)
		g.mu.Unlock()
		if len(evs) >= n || time.Now().After(deadline) {
			if len(evs) != n {
				g.t.Fatalf("%d events, want %d: %v", len(evs), n, evs)
			}
			return evs
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// settle waits until the spool is empty.
func (g *rig) settle() {
	g.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for g.s.spool.Depth() > 0 {
		if time.Now().After(deadline) {
			g.t.Fatal("spool never emptied")
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
}

func data(e map[string]any) map[string]any { d, _ := e["data"].(map[string]any); return d }

func TestProtocol(t *testing.T) {
	g := newRig(t)
	for _, p := range []string{"/_kigumi/manifest", "/_kigumi/health", "/_kigumi/metrics"} {
		if rec := g.do("GET", p, "", nil, ""); rec.Code != http.StatusOK {
			t.Errorf("%s: %d %s", p, rec.Code, rec.Body)
		}
	}
	rec := httptest.NewRecorder()
	g.s.ServeHTTP(rec, httptest.NewRequest("GET", "/_kigumi/manifest", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("no token: %d", rec.Code)
	}
	if rec := g.do("PUT", "/_kigumi/config", "", nil, `{"registries": [{"id": "x", "type": "ghcr", "webhookSecret": "s"}]}`); rec.Code != http.StatusBadRequest {
		t.Errorf("secret with no secretsDir: %d", rec.Code)
	}
}

func TestMetricsDocumented(t *testing.T) {
	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	g := newRig(t)
	missing, extra := metrics.Undocumented(g.s.m.reg, string(readme))
	if len(missing)+len(extra) > 0 {
		t.Errorf("README.md metrics: missing %v, no such metric %v", missing, extra)
	}
}

// A Harbor push, with its secret in Authorization, is one registry.push.v1
// event; sent again it is one push, and listEvents answers it.
func TestWebhookPush(t *testing.T) {
	g := newRig(t)
	rec := g.harbor("harbor-push.json", "harbor-secret")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	evs := g.waitEvents(1)
	d := data(evs[0])
	if evs[0]["type"] != typePush || evs[0]["subject"] != "harbor.example.com/payments/api" || d["url"] != harborURL || d["tag"] != "v1.4.0" ||
		!strings.HasPrefix(d["digest"].(string), "sha256:") || d["registry"] != "harbor" {
		t.Errorf("event %v", evs[0])
	}
	if repos, _ := d["repositories"].([]any); len(repos) != 1 || repos[0] != repoRef {
		t.Errorf("repositories %v", d["repositories"])
	}
	if rec := g.harbor("harbor-push.json", "harbor-secret"); rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"duplicate":true`) {
		t.Errorf("again: %d %s", rec.Code, rec.Body)
	}
	g.settle()
	g.waitEvents(1)
	// Something no trigger uses is taken and dropped.
	if rec := g.harbor("harbor-scan.json", "harbor-secret"); rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), "ignored") {
		t.Errorf("scan: %d %s", rec.Code, rec.Body)
	}
	rec = g.do("GET", "/_kigumi/cap/registry.v1/events", "alice", nil, "")
	var out struct {
		Items []struct {
			ID   string `json:"id"`
			Data push   `json:"data"`
		} `json:"items"`
		NextCursor string `json:"nextCursor"`
	}
	json.Unmarshal(rec.Body.Bytes(), &out)
	if rec.Code != http.StatusOK || len(out.Items) != 1 || out.Items[0].Data.Tag != "v1.4.0" || out.NextCursor == "" {
		t.Errorf("listEvents: %d %s", rec.Code, rec.Body)
	}
	if rec := g.do("GET", "/_kigumi/cap/registry.v1/events", "bob", nil, ""); rec.Code != http.StatusForbidden {
		t.Errorf("bob: %d", rec.Code)
	}
}

// A wrong secret, or one where the registry doesn't send it, is refused
// and counted for the audit log.
func TestWebhookRefused(t *testing.T) {
	g := newRig(t)
	if rec := g.harbor("harbor-push.json", "wrong"); rec.Code != http.StatusUnauthorized {
		t.Errorf("wrong: %d %s", rec.Code, rec.Body)
	}
	// Docker Hub's secret is in the query, never a header.
	h := http.Header{"X-Registry-Token": {"hub-secret"}}
	if rec := g.do("POST", "/_kigumi/cap/registry.v1/registries/hub/hooks", "", h, string(payload(t, "dockerhub-push.json"))); rec.Code != http.StatusUnauthorized {
		t.Errorf("hub header: %d", rec.Code)
	}
	if rec := g.do("POST", "/_kigumi/cap/registry.v1/registries/hub/hooks?token=hub-secret", "", nil, string(payload(t, "dockerhub-push.json"))); rec.Code != http.StatusAccepted {
		t.Errorf("hub: %d %s", rec.Code, rec.Body)
	}
	// A registry with no secret takes nothing straight.
	if rec := g.do("POST", "/_kigumi/cap/registry.v1/registries/quay/hooks?token=x", "", nil, string(payload(t, "quay-push.json"))); rec.Code != http.StatusUnauthorized {
		t.Errorf("quay: %d", rec.Code)
	}
	if rec := g.do("POST", "/_kigumi/cap/registry.v1/registries/nope/hooks", "", nil, "{}"); rec.Code != http.StatusNotFound {
		t.Errorf("no registry: %d", rec.Code)
	}
	g.s.refused.flush(context.Background(), g.s)
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.s.refused.counts) != 0 {
		t.Error("refusals not flushed")
	}
}

// A forwarder holding registry.event.create passes on Quay's push, one
// event a tag; without it, it is refused.
func TestForward(t *testing.T) {
	g := newRig(t)
	body := string(payload(t, "quay-push.json"))
	if rec := g.do("POST", "/_kigumi/cap/registry.v1/registries/quay/events", "bob", nil, body); rec.Code != http.StatusForbidden {
		t.Errorf("bob: %d", rec.Code)
	}
	if rec := g.do("POST", "/_kigumi/cap/registry.v1/registries/quay/events", "forwarder", nil, body); rec.Code != http.StatusAccepted {
		t.Fatalf("forwarder: %d %s", rec.Code, rec.Body)
	}
	evs := g.waitEvents(2)
	if data(evs[0])["tag"] != "v3.1.0" || data(evs[1])["tag"] != "latest" || evs[0]["id"] == evs[1]["id"] {
		t.Errorf("events %v", evs)
	}
	if rec := g.do("POST", "/_kigumi/cap/registry.v1/registries/quay/events", "forwarder", nil, "nope"); rec.Code != http.StatusBadRequest {
		t.Errorf("not json: %d", rec.Code)
	}
}

// A push to an image no Repository names, or only an archived one, makes
// no event.
func TestWebhookDrops(t *testing.T) {
	g := newRig(t)
	g.mu.Lock()
	g.archived = true
	g.mu.Unlock()
	g.harbor("harbor-push.json", "harbor-secret")
	g.settle()
	g.waitEvents(0)
	other := strings.Replace(string(payload(t, "harbor-push.json")), "payments/api", "payments/other", 1)
	h := http.Header{"X-Kigumi-Webhook-Authorization": {"harbor-secret"}}
	if rec := g.do("POST", "/_kigumi/cap/registry.v1/registries/harbor/hooks", "", h, other); rec.Code != http.StatusAccepted {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	g.settle()
	g.waitEvents(0)
}

// TestNoEventsYet: a log with nothing in it yet answers an empty list,
// which the contract checks take as an array, not null.
func TestNoEventsYet(t *testing.T) {
	g := newRig(t)
	rec := g.do("GET", "/_kigumi/cap/registry.v1/events", "alice", nil, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"items":[]`) {
		t.Fatalf("events: %d %s", rec.Code, rec.Body)
	}
}
