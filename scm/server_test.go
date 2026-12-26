package main

import (
	"bytes"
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
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/credential"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

const testToken = "test-token"

func TestMain(m *testing.M) {
	if os.Getenv("SCM_TEST_LOG") == "" {
		slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	}
	os.Exit(contracts.Main(m))
}

// The recorded GitHub webhooks are of this repository.
const (
	repoPath = "jane-example/drone-test-go"
	repoURL  = "https://github.com/" + repoPath
	repoRef  = "repository:default/drone-test-go"
	// The recorded push is of another; both are the one Repository here.
	pushURL = "https://github.com/john-example/Hello-World"
	// The commits of the recorded push and pull request.
	pushAfter = "199eddf46df50de8d02e99bf1c5fdb4101338224"
	prHead    = "8102e371cd01cf668893cb2d04a04d52331b1dc9"
)

// rig is the plugin with a fake core and a fake GitHub API.
type rig struct {
	t    *testing.T
	s    *server
	dir  string // secretsDir
	core *httptest.Server
	data string // the data directory
	stop context.CancelFunc
	cfg  string

	coreDown, partial bool // core takes no events; the catalog has not read every source
	gh                *httptest.Server

	mu       sync.Mutex
	events   []map[string]any
	ghCalls  []string
	branch   string // the head of the pushed branch, as GitHub answers it
	prSHA    string // the recorded pull request's head, as GitHub answers it
	ghDown   bool
	archived bool
	statuses []string
}

// identities: alice holds everything, forwarder scm.event.create only,
// bob nothing.
func allow(identity, perm string) bool {
	switch identity {
	case "alice":
		return true
	case "forwarder":
		return perm == "scm.event.create"
	}
	return false
}

func newRig(t *testing.T) *rig {
	g := &rig{t: t, branch: pushAfter, prSHA: prHead}
	g.gh = httptest.NewServer(http.HandlerFunc(g.github))
	t.Cleanup(g.gh.Close)
	g.core = httptest.NewServer(contracts.Core(http.HandlerFunc(g.fakeCore)))
	t.Cleanup(g.core.Close)
	g.dir = secretsDir(t, map[string]string{"gh-hook": "hook-secret", "gh-api": "api-token", "gh-status": "status-token"})
	g.data = t.TempDir()
	g.cfg = fmt.Sprintf(`{"secretsDir": %q, "hosts": [{"id": "gh", "type": "github",
		"webhookSecret": "gh-hook", "read": {"source": "token", "token": {"file": "gh-api"}}, "status": {"source": "token", "token": {"file": "gh-status"}}}]}`, g.dir)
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

// configure applies cfg, with the fake GitHub standing for github.com's
// API.
func (g *rig) configure(cfg string) {
	g.t.Helper()
	if rec := g.do("PUT", "/_kigumi/config", "", nil, cfg); rec.Code != http.StatusNoContent {
		g.t.Fatalf("config: %d %s", rec.Code, rec.Body)
	}
	for _, h := range g.s.config().Hosts {
		h.api = g.gh.URL + "/api/v3"
	}
}

func (g *rig) fakeCore(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+testToken {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	body, _ := io.ReadAll(r.Body)
	switch {
	case r.URL.Path == "/_kigumi/cap/permission.v1/authorize":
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
	case r.URL.Path == "/_kigumi/cap/catalog.v1/repositories/lookup":
		var in struct {
			URL string `json:"url"`
		}
		json.Unmarshal(body, &in)
		ans := map[string]any{"identity": "", "repositories": []any{}, "entities": []any{}, "complete": true}
		g.set(func() { ans["complete"] = !g.partial })
		if in.URL == repoURL || in.URL == pushURL {
			ans["identity"] = strings.TrimPrefix(in.URL, "https://")
			ans["repositories"] = []any{g.repository()}
		}
		writeJSON(w, http.StatusOK, ans)
	case r.URL.Path == "/_kigumi/cap/catalog.v1/entities" && r.URL.Query().Get("kind") == "workflow":
		wf := map[string]any{"kind": "Workflow", "metadata": map[string]any{"namespace": "default", "name": "build"},
			"spec": map[string]any{"triggers": []any{map[string]any{"name": "push", "repository": map[string]any{
				"repositories": []any{repoRef}, "push": map[string]any{}, "skipMarkers": map[string]any{"markers": []any{"[no build]"}}}}}}}
		writeJSON(w, http.StatusOK, map[string]any{"items": []any{wf}, "total": 1, "complete": true})
	case r.URL.Path == "/_kigumi/cap/catalog.v1/entities/component/default/pay":
		writeJSON(w, http.StatusOK, map[string]any{"kind": "Component", "metadata": map[string]any{"namespace": "default", "name": "pay"},
			"spec":      map[string]any{"type": "service", "repositories": []any{map[string]any{"repository": "drone-test-go", "path": "services/pay"}}},
			"relations": []any{map[string]any{"type": "usesRepository", "targetRef": repoRef}}})
	case r.URL.Path == "/_kigumi/cap/catalog.v1/entities/component/default/alone":
		writeJSON(w, http.StatusOK, map[string]any{"kind": "Component", "metadata": map[string]any{"namespace": "default", "name": "alone"}, "spec": map[string]any{"type": "service"}})
	case r.URL.Path == "/_kigumi/cap/catalog.v1/entities/repository/default/drone-test-go":
		if r.Header.Get("X-Kigumi-Identity") == "nobody" {
			writeError(w, http.StatusNotFound, "not_found", "no such entity")
			return
		}
		writeJSON(w, http.StatusOK, g.repository())
	case r.URL.Path == "/_kigumi/events":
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
	default:
		writeError(w, http.StatusNotFound, "not_found", r.URL.Path)
	}
}

func (g *rig) repository() map[string]any {
	g.mu.Lock()
	defer g.mu.Unlock()
	spec := map[string]any{"type": "git", "url": repoURL, "owner": "group:default/team-a"}
	if g.archived {
		spec["lifecycle"] = "archived"
	}
	return map[string]any{"kind": "Repository", "metadata": map[string]any{"namespace": "default", "name": "drone-test-go"}, "spec": spec}
}

// github is a fake of GitHub's API, the calls scm makes.
func (g *rig) github(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	g.ghCalls = append(g.ghCalls, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
	down, branch, prSHA := g.ghDown, g.branch, g.prSHA
	g.mu.Unlock()
	if down {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	base := "/api/v3/repos/" + repoPath
	switch p := r.URL.Path; {
	case p == base:
		writeJSON(w, 200, map[string]any{"id": 1, "name": "drone-test-go", "full_name": repoPath, "default_branch": "master", "owner": map[string]any{"login": "jane-example"}})
	case p == base+"/branches/master":
		writeJSON(w, 200, map[string]any{"name": "master", "commit": map[string]any{"sha": branch}})
	case p == base+"/branches":
		writeJSON(w, 200, []any{map[string]any{"name": "master", "commit": map[string]any{"sha": branch}}, map[string]any{"name": "feature", "commit": map[string]any{"sha": prSHA}}})
	case p == base+"/pulls/1":
		writeJSON(w, 200, ghPull(prSHA))
	case p == base+"/pulls":
		writeJSON(w, 200, []any{ghPull(prSHA)})
	case p == base+"/pulls/1/files":
		writeJSON(w, 200, []any{map[string]any{"filename": "services/pay/main.go", "status": "modified"}, map[string]any{"filename": "README.md", "status": "added"}})
	case strings.HasPrefix(p, base+"/compare/"):
		writeJSON(w, 200, map[string]any{"files": []any{map[string]any{"filename": "a.go", "status": "modified"}}})
	case strings.HasPrefix(p, base+"/statuses/") && r.Method == http.MethodPost:
		b, _ := io.ReadAll(r.Body)
		g.mu.Lock()
		g.statuses = append(g.statuses, string(b))
		g.mu.Unlock()
		writeJSON(w, 201, map[string]any{"id": 1, "state": "success", "context": "kigumi/build"})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func ghPull(sha string) map[string]any {
	return map[string]any{"number": 1, "title": "Pay faster", "state": "open", "html_url": "https://github.com/" + repoPath + "/pull/1",
		"user":       map[string]any{"login": "octocat"},
		"head":       map[string]any{"ref": "feature", "sha": sha, "repo": map[string]any{"full_name": repoPath}},
		"base":       map[string]any{"ref": "master", "sha": "86378926c25f4b8310d3cc37f215eb6f25712850", "repo": map[string]any{"full_name": repoPath}},
		"updated_at": "2026-12-20T10:00:00Z"}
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

// hook sends a recorded GitHub webhook straight, signed.
func (g *rig) hook(file, event, delivery string, edit func(string) string) *httptest.ResponseRecorder {
	_, body := payload(g.t, file)
	if edit != nil {
		body = []byte(edit(string(body)))
	}
	h := http.Header{"X-Github-Event": {event}, "X-Hub-Signature-256": {sign("hook-secret", body)}, "X-Forwarded-For": {"192.0.2.1"}, "Content-Type": {"application/json"}}
	if delivery != "" {
		h.Set("X-GitHub-Delivery", delivery)
	}
	return g.do("POST", "/_kigumi/cap/scm.v1/hosts/gh/hooks", "", h, string(body))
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
	req := httptest.NewRequest("GET", "/_kigumi/manifest", nil)
	rec := httptest.NewRecorder()
	g.s.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("no token: %d", rec.Code)
	}
	if rec := g.do("PUT", "/_kigumi/config", "", nil, `{"hosts": [{"id": "x", "type": "github", "webhookSecret": "s"}]}`); rec.Code != http.StatusBadRequest {
		t.Errorf("secrets with no secretsDir: %d", rec.Code)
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

// A push straight from GitHub is one scm.push.v1 event, sent again one
// change, and listEvents answers it.
func TestWebhookPush(t *testing.T) {
	g := newRig(t)
	rec := g.hook("github-push.json", "push", "d-1", nil)
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"received":"d-1"`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	ev := g.waitEvents(1)[0]
	d := data(ev)
	if ev["type"] != "scm.push.v1" || ev["subject"] != "github.com/john-example/Hello-World" || d["after"] != pushAfter || d["filesComplete"] != true ||
		fmt.Sprint(d["repositories"]) != "["+repoRef+"]" || d["host"] != "gh" || d["deliveryId"] != "d-1" {
		t.Errorf("%v", ev)
	}
	// The payload listed every file: GitHub is not asked.
	g.mu.Lock()
	for _, c := range g.ghCalls {
		if strings.Contains(c, "/compare/") {
			t.Errorf("asked GitHub: %s", c)
		}
	}
	g.mu.Unlock()
	// The host sends it again.
	if rec := g.hook("github-push.json", "push", "d-1", nil); !strings.Contains(rec.Body.String(), `"duplicate":true`) {
		t.Errorf("again: %d %s", rec.Code, rec.Body)
	}
	// Another delivery of the same change is the same change.
	g.hook("github-push.json", "push", "d-2", nil)
	g.settle()
	g.waitEvents(1)

	rec = g.do("GET", "/_kigumi/cap/scm.v1/events?limit=10", "alice", nil, "")
	var list struct {
		Items      []map[string]any `json:"items"`
		NextCursor string           `json:"nextCursor"`
	}
	json.Unmarshal(rec.Body.Bytes(), &list)
	if rec.Code != http.StatusOK || len(list.Items) != 1 || list.NextCursor != "1" {
		t.Errorf("listEvents: %d %s", rec.Code, rec.Body)
	}
	if rec := g.do("GET", "/_kigumi/cap/scm.v1/events?cursor="+list.NextCursor, "alice", nil, ""); !strings.Contains(rec.Body.String(), `"items":[]`) {
		t.Errorf("after the last: %s", rec.Body)
	}
	if rec := g.do("GET", "/_kigumi/cap/scm.v1/events", "bob", nil, ""); rec.Code != http.StatusForbidden {
		t.Errorf("bob: %d", rec.Code)
	}
	if rec := g.do("GET", "/_kigumi/cap/scm.v1/events", "", nil, ""); rec.Code != http.StatusUnauthorized {
		t.Errorf("nobody: %d", rec.Code)
	}
	if rec := g.do("GET", "/_kigumi/cap/scm.v1/events?cursor=x", "alice", nil, ""); rec.Code != http.StatusBadRequest {
		t.Errorf("bad cursor: %d", rec.Code)
	}
	// A day on, the event is gone, and a cursor before it.
	g.s.now = func() time.Time { return time.Now().Add(25 * time.Hour) }
	if rec := g.do("GET", "/_kigumi/cap/scm.v1/events?cursor=0", "alice", nil, ""); rec.Code != http.StatusGone {
		t.Errorf("old cursor: %d %s", rec.Code, rec.Body)
	}
}

func TestWebhookRefused(t *testing.T) {
	g := newRig(t)
	_, body := payload(t, "github-push.json")
	for name, c := range map[string]struct {
		path   string
		header http.Header
		want   int
	}{
		"unsigned":  {"/_kigumi/cap/scm.v1/hosts/gh/hooks", http.Header{"X-Github-Event": {"push"}}, http.StatusUnauthorized},
		"wrong key": {"/_kigumi/cap/scm.v1/hosts/gh/hooks", http.Header{"X-Github-Event": {"push"}, "X-Hub-Signature-256": {sign("guess", body)}}, http.StatusUnauthorized},
		"no host":   {"/_kigumi/cap/scm.v1/hosts/gl/hooks", http.Header{"X-Github-Event": {"push"}}, http.StatusNotFound},
	} {
		if rec := g.do("POST", c.path, "", c.header, string(body)); rec.Code != c.want {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	// Refusals are one audit event a minute for each address and reason.
	g.s.refused.flush(context.Background(), g.s)
	// A ping starts nothing.
	ping := []byte(`{"zen":"hi"}`)
	rec := g.do("POST", "/_kigumi/cap/scm.v1/hosts/gh/hooks", "", http.Header{"X-Github-Event": {"ping"}, "X-Hub-Signature-256": {sign("hook-secret", ping)}}, string(ping))
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), "ignored") {
		t.Errorf("ping: %d %s", rec.Code, rec.Body)
	}
	// Too big.
	g.configure(fmt.Sprintf(`{"secretsDir": %q, "maxBodyBytes": 65536, "hosts": [{"id": "gh", "type": "github", "webhookSecret": "gh-hook"}]}`, g.dir))
	big := strings.Repeat("x", 70000)
	if rec := g.do("POST", "/_kigumi/cap/scm.v1/hosts/gh/hooks", "", http.Header{"X-Github-Event": {"push"}}, big); rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("too big: %d", rec.Code)
	}
}

// A full spool asks the host to try again.
func TestSpoolFull(t *testing.T) {
	g := newRig(t)
	g.s.spool.SetMax(0)
	rec := g.hook("github-push.json", "push", "d-1", nil)
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" {
		t.Errorf("%d %v", rec.Code, rec.Header())
	}
}

// Changes to repositories no Repository names, or only archived ones,
// make no event; a commit message's skip markers are those Workflows
// name, and the message is not kept.
func TestWebhookDrops(t *testing.T) {
	g := newRig(t)
	g.hook("github-push.json", "push", "d-1", func(b string) string { return strings.ReplaceAll(b, "john-example/Hello-World", "someone/else") })
	g.mu.Lock()
	g.archived = true
	g.mu.Unlock()
	g.hook("github-push.json", "push", "d-2", nil)
	g.settle()
	g.waitEvents(0)
	g.mu.Lock()
	g.archived = false
	g.mu.Unlock()
	// The markers Workflows name are read when the plugin starts.
	deadline := time.Now().Add(5 * time.Second)
	for !contains(*g.s.markers.Load(), "[no build]") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	g.hook("github-push.json", "push", "d-3", func(b string) string {
		return strings.ReplaceAll(b, `"message": "Update README"`, `"message": "Update README [no build] [skip me]"`)
	})
	d := data(g.waitEvents(1)[0])
	if fmt.Sprint(d["skip"]) != "map[markers:[[no build]]]" {
		t.Errorf("skip %v", d["skip"])
	}
	b, _ := json.Marshal(d)
	if bytes.Contains(b, []byte("Update README")) {
		t.Error("the commit message is in the event")
	}
}

// A forwarder's pull request is checked with GitHub and its files asked
// of it.
func TestForward(t *testing.T) {
	g := newRig(t)
	_, body := payload(t, "github-pr_sync.json")
	h := http.Header{"X-Github-Event": {"pull_request"}, "X-Github-Delivery": {"f-1"}}
	path := "/_kigumi/cap/scm.v1/hosts/gh/events"
	if rec := g.do("POST", path, "bob", h, string(body)); rec.Code != http.StatusForbidden {
		t.Errorf("bob: %d", rec.Code)
	}
	if rec := g.do("POST", path, "", h, string(body)); rec.Code != http.StatusUnauthorized {
		t.Errorf("nobody: %d", rec.Code)
	}
	// GitHub's head is another commit: not confirmed.
	g.mu.Lock()
	g.prSHA = "0123456789abcdef0123456789abcdef01234567"
	g.mu.Unlock()
	if rec := g.do("POST", path, "forwarder", h, string(body)); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("not confirmed: %d %s", rec.Code, rec.Body)
	}
	// GitHub down: try again.
	g.mu.Lock()
	g.ghDown = true
	g.mu.Unlock()
	if rec := g.do("POST", path, "forwarder", h, string(body)); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("down: %d %s", rec.Code, rec.Body)
	}
	g.mu.Lock()
	g.ghDown, g.prSHA = false, prHead
	g.mu.Unlock()
	if rec := g.do("POST", path, "forwarder", h, "{not json"); rec.Code != http.StatusBadRequest {
		t.Errorf("bad body: %d %s", rec.Code, rec.Body)
	}
	if rec := g.do("POST", path, "forwarder", h, string(body)); rec.Code != http.StatusAccepted {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	ev := g.waitEvents(1)[0]
	d := data(ev)
	pr, _ := d["pullRequest"].(map[string]any)
	if ev["type"] != "scm.pullrequest.v1" || d["filesComplete"] != true || len(d["files"].([]any)) != 2 || pr["action"] != "synchronize" {
		t.Errorf("%v", ev)
	}
	// GitHub was asked with the API token, read on each call.
	g.mu.Lock()
	defer g.mu.Unlock()
	if !slices.ContainsFunc(g.ghCalls, func(c string) bool { return strings.HasSuffix(c, "/pulls/1/files Bearer api-token") }) {
		t.Errorf("%v", g.ghCalls)
	}
}

func TestRepositoryReads(t *testing.T) {
	g := newRig(t)
	base := "/_kigumi/cap/scm.v1/repositories/default/drone-test-go"
	rec := g.do("GET", base+"/pullrequests", "alice", nil, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"title":"Pay faster"`) {
		t.Errorf("pull requests: %d %s", rec.Code, rec.Body)
	}
	rec = g.do("GET", base+"/pullrequests?path=services/pay&state=all", "alice", nil, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"scanned":1`) || !strings.Contains(rec.Body.String(), `"number":1`) {
		t.Errorf("pull requests in a folder: %d %s", rec.Code, rec.Body)
	}
	if rec := g.do("GET", base+"/pullrequests?path=docs", "alice", nil, ""); !strings.Contains(rec.Body.String(), `"items":[]`) {
		t.Errorf("none in docs: %s", rec.Body)
	}
	if rec := g.do("GET", base+"/pullrequests?state=nope", "alice", nil, ""); rec.Code != http.StatusBadRequest {
		t.Errorf("bad state: %d", rec.Code)
	}
	rec = g.do("GET", base+"/branches", "alice", nil, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `{"name":"master","default":true},{"name":"feature"}`) {
		t.Errorf("branches: %d %s", rec.Code, rec.Body)
	}
	if rec := g.do("GET", base+"/branches", "bob", nil, ""); rec.Code != http.StatusForbidden {
		t.Errorf("bob: %d", rec.Code)
	}
	if rec := g.do("GET", base+"/branches", "nobody", nil, ""); rec.Code != http.StatusNotFound {
		t.Errorf("may not read it: %d", rec.Code)
	}
	if rec := g.do("GET", base+"/branches", "", nil, ""); rec.Code != http.StatusUnauthorized {
		t.Errorf("no identity: %d", rec.Code)
	}
	status := `{"sha": "` + pushAfter + `", "state": "success", "context": "kigumi/build", "url": "https://kigumi.example.com/runs/1"}`
	if rec := g.do("POST", base+"/statuses", "alice", nil, status); rec.Code != http.StatusCreated {
		t.Errorf("status: %d %s", rec.Code, rec.Body)
	}
	if rec := g.do("POST", base+"/statuses", "alice", nil, `{"sha": "nope", "state": "success", "context": "c"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("bad status: %d", rec.Code)
	}
	if rec := g.do("POST", base+"/statuses", "bob", nil, status); rec.Code != http.StatusForbidden {
		t.Errorf("bob's status: %d", rec.Code)
	}
	g.mu.Lock()
	if len(g.statuses) != 1 || !strings.Contains(g.statuses[0], `"context":"kigumi/build"`) ||
		!slices.ContainsFunc(g.ghCalls, func(c string) bool {
			return strings.Contains(c, "/statuses/") && strings.HasSuffix(c, "Bearer status-token")
		}) {
		t.Errorf("%v %v", g.statuses, g.ghCalls)
	}
	g.ghDown = true
	g.mu.Unlock()
	if rec := g.do("GET", base+"/branches?limit=5", "alice", nil, ""); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("GitHub down: %d %s", rec.Code, rec.Body)
	}
	// No status credential.
	g.s.config().Hosts["gh"].Status = credential.Config{Source: credential.None}
	if rec := g.do("POST", base+"/statuses", "alice", nil, status); rec.Code != http.StatusConflict {
		t.Errorf("no status token: %d %s", rec.Code, rec.Body)
	}
	// A Repository on no host scm serves.
	g.configure(`{"hosts": [{"id": "gl", "type": "gitlab"}]}`)
	if rec := g.do("GET", base+"/pullrequests", "alice", nil, ""); rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "no_host") {
		t.Errorf("no host: %d %s", rec.Code, rec.Body)
	}
}

// TestNoEventsYet: a log with nothing in it yet answers an empty list,
// which the contract checks take as an array, not null.
func TestNoEventsYet(t *testing.T) {
	g := newRig(t)
	rec := g.do("GET", "/_kigumi/cap/scm.v1/events", "alice", nil, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"items":[]`) {
		t.Fatalf("events: %d %s", rec.Code, rec.Body)
	}
}
