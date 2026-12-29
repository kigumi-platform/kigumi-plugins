package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/buildinfo"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const testToken = "test-token"

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	os.Exit(contracts.Main(m))
}

// fakeTicks lets tests drive the poll loop without sleeping.
type fakeTicks struct {
	ch       chan time.Time
	done     chan struct{}
	interval time.Duration
}

func (f *fakeTicks) newTicker(d time.Duration) (<-chan time.Time, func()) {
	f.interval = d
	return f.ch, func() {}
}

// tick delivers a tick and waits until the poll it triggered has finished,
// and no other poll has started.
func (f *fakeTicks) tick() {
	f.ch <- time.Now()
	<-f.done
}

// polled is the server's ticked: the poll a tick started is done.
func (f *fakeTicks) polled() { f.done <- struct{}{} }

// newTestServer returns an unconfigured server whose sources are served by a
// test core (see testutil_test.go), with no sources listed yet.
func newTestServer(t *testing.T) (*server, *fakeTicks) {
	t.Helper()
	s := newServer(testToken)
	db, err := store.Open(context.Background(), store.Options{DataDir: t.TempDir(), Migrations: migrations})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	s.stars, s.statuses = &starStore{db}, newStatusStore(db)
	ft := &fakeTicks{ch: make(chan time.Time), done: make(chan struct{})}
	s.newTicker, s.ticked = ft.newTicker, ft.polled
	c := newTestCore(t)
	s.sourceCore = c.srv.URL
	testCoresMu.Lock()
	testCores[s] = c
	testCoresMu.Unlock()
	t.Cleanup(s.Close)
	return s, ft
}

func call(s http.Handler, method, path, body, token string, hdr ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	contracts.Handler(s).ServeHTTP(rec, req)
	return rec
}

func TestTokenRequiredOnEveryPath(t *testing.T) {
	s, _ := newTestServer(t)
	configure(t, s, t.TempDir(), "")
	paths := []struct{ method, path string }{
		{"GET", "/_kigumi/manifest"}, {"GET", "/_kigumi/health"}, {"PUT", "/_kigumi/config"},
		{"GET", "/_kigumi/cap/catalog.v1/entities"},
		{"GET", "/_kigumi/cap/catalog.v1/entities/component/default/x"},
		{"GET", "/_kigumi/cap/catalog.v1/problems"},
		{"GET", "/_kigumi/nothing"}, {"GET", "/catalog/"}, {"GET", "/catalog/problems"},
		{"GET", "/catalog/component/default/x"}, {"GET", "/"}, {"POST", "/catalog/"},
	}
	for _, p := range paths {
		for _, tok := range []string{"", "wrong", testToken + "x", "Bearer"} {
			rec := call(s, p.method, p.path, "{}", tok)
			if rec.Code != http.StatusUnauthorized {
				t.Errorf("%s %s with token %q: %d", p.method, p.path, tok, rec.Code)
			}
			var body struct{ Error struct{ Code string } }
			if json.Unmarshal(rec.Body.Bytes(), &body) != nil || body.Error.Code != "unauthorized" {
				t.Errorf("%s %s: body %s", p.method, p.path, rec.Body)
			}
		}
		if rec := call(s, p.method, p.path, "{}", testToken); rec.Code == http.StatusUnauthorized {
			t.Errorf("%s %s rejected a valid token", p.method, p.path)
		}
	}
}

func TestManifest(t *testing.T) {
	s, _ := newTestServer(t)
	rec := call(s, "GET", "/_kigumi/manifest", "", testToken)
	if rec.Code != 200 {
		t.Fatal(rec.Code)
	}
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	if m["apiVersion"] != "kigumi/v1" || m["name"] != "catalog" || m["version"] != buildinfo.Version() || m["mount"] != "/catalog" {
		t.Fatalf("%v", m)
	}
	if p := m["provides"].([]any); len(p) != 4 || p[0] != "catalog.v1" || p[1] != "picker.v1" || p[2] != "entity-status.v1" || p[3] != "fact-source.v1" {
		t.Fatalf("%v", m["provides"])
	}
	if r := m["requires"].([]any); len(r) != 1 || r[0] != "catalog-source.v1" {
		t.Fatalf("%v", m["requires"])
	}
	if m["runtime"] != nil {
		t.Fatalf("%v", m["runtime"])
	}
	ui := m["ui"].(map[string]any)
	nav := ui["nav"].(map[string]any)
	if ui["entry"] != "/" || nav["label"] != "Catalog" || nav["icon"] != "list" || nav["order"] != float64(10) {
		t.Fatalf("%v", ui)
	}
	schema := m["configSchema"].(map[string]any)
	props := schema["properties"].(map[string]any)
	if schema["additionalProperties"] != false || props["refresh"] == nil || props["extraKindSchemas"] == nil || props["extraKinds"] != nil || props["root"] != nil || schema["required"] != nil {
		t.Fatalf("%v", schema)
	}
}

func TestHealthAndConfig(t *testing.T) {
	s, ft := newTestServer(t)
	if rec := call(s, "GET", "/_kigumi/health", "", testToken); rec.Code != 503 || conditionsOf(t, rec.Body.Bytes())["Configured"] != "False" {
		t.Fatalf("before config: %d %s", rec.Code, rec.Body)
	}
	if rec := call(s, "GET", "/_kigumi/cap/catalog.v1/entities", "", testToken); rec.Code != 503 {
		t.Fatalf("api before config: %d", rec.Code)
	}
	bad := []string{
		`not json`, `{} {}`, `{"extra":1}`, `{"root":"/x"}`, `{"include":["**"]}`,
		`{"refresh":"500ms"}`, `{"refresh":"soon"}`, `{"refresh":5}`, `{"extraKinds":["Role"]}`,
	}
	for _, b := range bad {
		rec := call(s, "PUT", "/_kigumi/config", b, testToken)
		if rec.Code != 400 {
			t.Errorf("config %s: %d", b, rec.Code)
		}
		if rec := call(s, "GET", "/_kigumi/health", "", testToken); rec.Code != 503 {
			t.Errorf("config %s left server ready", b)
		}
	}
	coreOf(s).setSources(testSource, t.TempDir())
	rec := call(s, "PUT", "/_kigumi/config", `{"refresh":"2s"}`, testToken)
	if rec.Code != 204 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	eventually(t, "healthy after config", func() bool { return call(s, "GET", "/_kigumi/health", "", testToken).Code == 200 })
	eventually(t, "ticker", func() bool { return ft.interval == 2*time.Second })

	// An invalid config later does not unconfigure a running server.
	if rec := call(s, "PUT", "/_kigumi/config", `{"root":"/x"}`, testToken); rec.Code != 400 {
		t.Fatal(rec.Code)
	}
	if rec := call(s, "GET", "/_kigumi/health", "", testToken); rec.Code != 200 {
		t.Fatalf("after bad reconfig: %d", rec.Code)
	}
	if got := conditionsOf(t, call(s, "GET", "/_kigumi/health", "", testToken).Body.Bytes()); got["Configured"] != "True" || got["SourcesListed"] != "True" || got["Complete"] == "" || got["Loaded"] == "" {
		t.Errorf("conditions when ready %v", got)
	}
}

// conditionsOf maps a health answer's condition types to their status.
func conditionsOf(t *testing.T, body []byte) map[string]string {
	t.Helper()
	var a struct {
		Status     string
		Conditions []struct{ Type, Status string }
	}
	if err := json.Unmarshal(body, &a); err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, c := range a.Conditions {
		out[c.Type] = c.Status
	}
	return out
}

func TestDefaultRefresh(t *testing.T) {
	s, ft := newTestServer(t)
	configure(t, s, t.TempDir(), "")
	eventually(t, "ticker", func() bool { return ft.interval == 10*time.Second })
}

const groupDoc = "apiVersion: kigumi/v1\nkind: Group\nmetadata: {name: %s}\n"

func group(name string) string { return strings.Replace(groupDoc, "%s", name, 1) }

func TestReloadOnChange(t *testing.T) {
	s, ft := newTestServer(t)
	root := t.TempDir()
	writeFile(t, root, "a.yaml", group("one"))
	configure(t, s, root, "")
	first := s.index()
	if len(first.entities) != 1 {
		t.Fatal("initial load")
	}

	ft.tick()
	if s.index() != first {
		t.Fatal("index rebuilt without any change")
	}

	writeFile(t, root, "b.yaml", group("two"))
	ft.tick()
	if len(s.index().entities) != 2 {
		t.Fatalf("added file not picked up: %d", len(s.index().entities))
	}

	// Same size, new content.
	writeFile(t, root, "b.yaml", group("tww"))
	ft.tick()
	if s.index().get("group:default/tww") == nil || s.index().get("group:default/two") != nil {
		t.Fatal("modified file not picked up")
	}

	os.Remove(filepath.Join(root, "a.yaml"))
	ft.tick()
	if s.index().get("group:default/one") != nil || len(s.index().entities) != 1 {
		t.Fatal("removed file not picked up")
	}

	// A file the source does not read does not change its answer.
	cur := s.index()
	writeFile(t, root, "notes.txt", "hello")
	ft.tick()
	if s.index() != cur {
		t.Fatal("unmatched file caused a rebuild")
	}
}

func TestReloadSwapIsAtomic(t *testing.T) {
	s, ft := newTestServer(t)
	root := t.TempDir()
	// Version A has two entities, version B has four, each with relations.
	versions := []string{
		"apiVersion: kigumi/v1\nkind: Group\nmetadata: {name: a1}\n---\napiVersion: kigumi/v1\nkind: User\nmetadata: {name: u1}\nspec: {memberOf: [a1]}\n",
		"apiVersion: kigumi/v1\nkind: Group\nmetadata: {name: b1}\n---\napiVersion: kigumi/v1\nkind: Group\nmetadata: {name: b2}\n---\napiVersion: kigumi/v1\nkind: User\nmetadata: {name: u2}\nspec: {memberOf: [b1, b2]}\n---\napiVersion: kigumi/v1\nkind: User\nmetadata: {name: u3}\nspec: {memberOf: [b1]}\n",
	}
	writeFile(t, root, "c.yaml", versions[0])
	configure(t, s, root, "")

	stop := make(chan struct{})
	var wg sync.WaitGroup
	bad := make(chan string, 8)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				// 0 is allowed: a directory read can briefly miss a file being
				// replaced by rename. Any other count would be a half-built index.
				x := s.index()
				if n := len(x.entities); n != 0 && n != 2 && n != 4 {
					bad <- "half-built index, entities: " + fmt.Sprint(len(x.entities))
					return
				}
				for _, e := range x.entities {
					for _, r := range e.Relations {
						if x.get(r.TargetRef) == nil {
							bad <- "relation to entity missing from the same snapshot"
							return
						}
					}
				}
				call(s, "GET", "/_kigumi/cap/catalog.v1/entities?kind=user", "", testToken)
			}
		}()
	}
	for i := 0; i < 40; i++ {
		// Replace the file atomically so a read never sees it half-written.
		writeFile(t, root, "c.tmp", versions[(i+1)%2])
		os.Rename(filepath.Join(root, "c.tmp"), filepath.Join(root, "c.yaml"))
		ft.tick()
	}
	close(stop)
	wg.Wait()
	select {
	case m := <-bad:
		t.Fatal(m)
	default:
	}
}

func TestStartupEmptyConfigWaitsQuietly(t *testing.T) {
	for _, raw := range []string{"", "  ", "{}", " {} \n"} {
		var logs bytes.Buffer
		old := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
		s, _ := newTestServer(t)
		applyStartupConfig(s, raw)
		slog.SetDefault(old)
		if strings.Contains(logs.String(), "level=ERROR") {
			t.Errorf("%q logged an error: %s", raw, logs.String())
		}
		if code := call(s, "GET", "/_kigumi/health", "", testToken).Code; code != 503 {
			t.Errorf("%q: health %d before config", raw, code)
		}
		configure(t, s, t.TempDir(), "")
		eventually(t, "healthy after PUT", func() bool {
			return call(s, "GET", "/_kigumi/health", "", testToken).Code == 200
		})
	}
	// A non-empty invalid config is still an error.
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	s, _ := newTestServer(t)
	applyStartupConfig(s, `{"refresh":`)
	slog.SetDefault(old)
	if !strings.Contains(logs.String(), "level=ERROR") {
		t.Errorf("invalid config not logged: %q", logs.String())
	}
}
