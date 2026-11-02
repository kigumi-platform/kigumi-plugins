package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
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
	os.Exit(m.Run())
}

// fakeTicks lets tests drive the poll loop without sleeping.
type fakeTicks struct {
	ch       chan time.Time
	interval time.Duration
}

func (f *fakeTicks) newTicker(d time.Duration) (<-chan time.Time, func()) {
	f.interval = d
	return f.ch, func() {}
}

// tick delivers a tick and waits until the poll it triggered has finished: the
// loop only accepts the second tick after completing the first.
func (f *fakeTicks) tick() {
	f.ch <- time.Now()
	f.ch <- time.Now()
}

func newTestServer(t *testing.T) (*server, *fakeTicks) {
	t.Helper()
	s := newServer(testToken)
	ft := &fakeTicks{ch: make(chan time.Time)}
	s.newTicker = ft.newTicker
	t.Cleanup(s.Close)
	return s, ft
}

func configure(t *testing.T, s *server, root string, extra string) {
	t.Helper()
	cfg := `{"root":` + jsonString(root) + extra + `}`
	if err := s.applyConfig([]byte(cfg)); err != nil {
		t.Fatalf("applyConfig: %v", err)
	}
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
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
	s.ServeHTTP(rec, req)
	return rec
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestTokenRequiredOnEveryPath(t *testing.T) {
	s, _ := newTestServer(t)
	root := t.TempDir()
	configure(t, s, root, "")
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
	if m["apiVersion"] != "kigumi/v1" || m["name"] != "catalog-fs" || m["version"] != "0.1.0" || m["mount"] != "/catalog" {
		t.Fatalf("%v", m)
	}
	if p := m["provides"].([]any); len(p) != 1 || p[0] != "catalog.v1" {
		t.Fatalf("%v", m["provides"])
	}
	if m["runtime"].(map[string]any)["localFs"] != true {
		t.Fatalf("%v", m["runtime"])
	}
	ui := m["ui"].(map[string]any)
	nav := ui["nav"].(map[string]any)
	if ui["entry"] != "/" || nav["label"] != "Catalog" || nav["icon"] != "list" || nav["order"] != float64(10) {
		t.Fatalf("%v", ui)
	}
	schema := m["configSchema"].(map[string]any)
	props := schema["properties"].(map[string]any)
	if schema["additionalProperties"] != false || props["root"] == nil || props["include"] == nil || props["pollInterval"] == nil {
		t.Fatalf("%v", schema)
	}
	if req := schema["required"].([]any); len(req) != 1 || req[0] != "root" {
		t.Fatalf("%v", req)
	}
}

func TestHealthAndConfig(t *testing.T) {
	s, ft := newTestServer(t)
	if rec := call(s, "GET", "/_kigumi/health", "", testToken); rec.Code != 503 {
		t.Fatalf("before config: %d", rec.Code)
	}
	if rec := call(s, "GET", "/_kigumi/cap/catalog.v1/entities", "", testToken); rec.Code != 503 {
		t.Fatalf("api before config: %d", rec.Code)
	}
	bad := []string{
		`{}`, `{"root":""}`, `{"root":3}`, `not json`, `{"root":"/x"} {"root":"/y"}`,
		`{"root":"/x","extra":1}`,
		`{"root":"/x","pollInterval":"500ms"}`, `{"root":"/x","pollInterval":"soon"}`, `{"root":"/x","pollInterval":5}`,
		`{"root":"/x","include":[]}`, `{"root":"/x","include":["[a"]}`, `{"root":"/x","include":[""]}`,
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
	root := t.TempDir()
	rec := call(s, "PUT", "/_kigumi/config", `{"root":`+jsonString(root)+`,"pollInterval":"2s"}`, testToken)
	if rec.Code != 204 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec := call(s, "GET", "/_kigumi/health", "", testToken); rec.Code != 200 {
		t.Fatalf("after config: %d", rec.Code)
	}
	eventually(t, "ticker", func() bool { return ft.interval == 2*time.Second })

	// An invalid config later does not unconfigure a running server.
	if rec := call(s, "PUT", "/_kigumi/config", `{}`, testToken); rec.Code != 400 {
		t.Fatal(rec.Code)
	}
	if rec := call(s, "GET", "/_kigumi/health", "", testToken); rec.Code != 200 {
		t.Fatalf("after bad reconfig: %d", rec.Code)
	}
}

func TestDefaultPollInterval(t *testing.T) {
	s, ft := newTestServer(t)
	configure(t, s, t.TempDir(), "")
	eventually(t, "ticker", func() bool { return ft.interval == 5*time.Second })
}

func TestRootMissingKeepsHealth503AndRecovers(t *testing.T) {
	s, ft := newTestServer(t)
	root := filepath.Join(t.TempDir(), "later")
	configure(t, s, root, "")
	if rec := call(s, "GET", "/_kigumi/health", "", testToken); rec.Code != 503 {
		t.Fatalf("health %d", rec.Code)
	}
	rec := call(s, "GET", "/_kigumi/cap/catalog.v1/problems", "", testToken)
	var out struct{ Items []Problem }
	json.Unmarshal(rec.Body.Bytes(), &out)
	if len(out.Items) != 1 || out.Items[0] != (Problem{"", 0, "root not found: " + root}) {
		t.Fatalf("%s", rec.Body)
	}

	writeFile(t, root, "a.yaml", "apiVersion: kigumi/v1\nkind: Group\nmetadata: {name: g}\n")
	ft.tick()
	if rec := call(s, "GET", "/_kigumi/health", "", testToken); rec.Code != 200 {
		t.Fatalf("after root appears: %d", rec.Code)
	}
	if n := len(s.index().entities); n != 1 {
		t.Fatalf("entities: %d", n)
	}
}

func TestRootAppearsEmpty(t *testing.T) {
	s, ft := newTestServer(t)
	root := filepath.Join(t.TempDir(), "later")
	configure(t, s, root, "")
	os.Mkdir(root, 0o755)
	ft.tick()
	if rec := call(s, "GET", "/_kigumi/health", "", testToken); rec.Code != 200 {
		t.Fatalf("empty root should be healthy: %d", rec.Code)
	}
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

	// Same size, new modification time.
	writeFile(t, root, "b.yaml", group("tww"))
	future := time.Now().Add(time.Hour)
	os.Chtimes(filepath.Join(root, "b.yaml"), future, future)
	ft.tick()
	if s.index().get("group:default/tww") == nil || s.index().get("group:default/two") != nil {
		t.Fatal("modified file not picked up")
	}

	// Same mtime, new size.
	writeFile(t, root, "b.yaml", group("longer-name"))
	os.Chtimes(filepath.Join(root, "b.yaml"), future, future)
	ft.tick()
	if s.index().get("group:default/longer-name") == nil {
		t.Fatal("size change not picked up")
	}

	os.Remove(filepath.Join(root, "a.yaml"))
	ft.tick()
	if s.index().get("group:default/one") != nil || len(s.index().entities) != 1 {
		t.Fatal("removed file not picked up")
	}

	// A file outside the include patterns does not trigger a rebuild.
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
				// 0 is allowed: a directory scan can briefly miss a file being replaced
				// by rename. Any other count would be a half-built index.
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
		// Replace the file atomically so a scan never sees it half-written.
		writeFile(t, root, "c.tmp", versions[(i+1)%2])
		mt := time.Now().Add(time.Duration(i+1) * time.Minute)
		os.Chtimes(filepath.Join(root, "c.tmp"), mt, mt)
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
	applyStartupConfig(s, `{"root":`)
	slog.SetDefault(old)
	if !strings.Contains(logs.String(), "level=ERROR") {
		t.Errorf("invalid config not logged: %q", logs.String())
	}
}
