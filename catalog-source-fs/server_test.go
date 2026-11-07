package main

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const testToken = "test-token"

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	os.Exit(apiSpec.Main(m))
}

func newTestServer(t *testing.T) *server {
	t.Helper()
	return newServer(testToken)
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
	apiSpec.Record(req, rec)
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

const documentsPath = "/_kigumi/cap/catalog-source.v1/documents"

type documentsResp struct {
	Items    []Document
	Problems []Problem
}

// documents calls the documents operation and decodes a 200 answer.
func documents(t *testing.T, s *server, hdr ...string) (*httptest.ResponseRecorder, documentsResp) {
	t.Helper()
	rec := call(s, "GET", documentsPath, "", testToken, hdr...)
	var out documentsResp
	if rec.Code == 200 {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("%v: %s", err, rec.Body)
		}
		if out.Items == nil || out.Problems == nil {
			t.Fatalf("items and problems must be arrays: %s", rec.Body)
		}
	}
	return rec, out
}

func locations(d documentsResp) string {
	var out []string
	for _, it := range d.Items {
		out = append(out, it.Location)
	}
	return strings.Join(out, " ")
}

const groupDoc = "apiVersion: kigumi/v1\nkind: Group\nmetadata: {name: %s}\n"

func group(name string) string { return strings.Replace(groupDoc, "%s", name, 1) }

func TestTokenRequiredOnEveryPath(t *testing.T) {
	s := newTestServer(t)
	configure(t, s, t.TempDir(), "")
	paths := []struct{ method, path string }{
		{"GET", "/_kigumi/manifest"}, {"GET", "/_kigumi/health"}, {"PUT", "/_kigumi/config"},
		{"GET", documentsPath}, {"GET", "/_kigumi/nothing"}, {"GET", "/catalog/"}, {"GET", "/"},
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
	// No UI and no other API.
	for _, p := range []string{"/catalog/", "/", "/_kigumi/cap/catalog.v1/entities"} {
		if rec := call(s, "GET", p, "", testToken); rec.Code != 404 {
			t.Errorf("%s: %d", p, rec.Code)
		}
	}
}

func TestManifest(t *testing.T) {
	s := newTestServer(t)
	rec := call(s, "GET", "/_kigumi/manifest", "", testToken)
	if rec.Code != 200 {
		t.Fatal(rec.Code)
	}
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	if m["apiVersion"] != "kigumi/v1" || m["name"] != "catalog-source-fs" || m["version"] != "0.1.0" || m["mount"] != nil || m["ui"] != nil {
		t.Fatalf("%v", m)
	}
	if p := m["provides"].([]any); len(p) != 1 || p[0] != "catalog-source.v1" {
		t.Fatalf("%v", m["provides"])
	}
	if m["requires"] != nil || m["optional"] != nil {
		t.Fatalf("%v %v", m["requires"], m["optional"])
	}
	if m["runtime"].(map[string]any)["localFs"] != true {
		t.Fatalf("%v", m["runtime"])
	}
	schema := m["configSchema"].(map[string]any)
	props := schema["properties"].(map[string]any)
	if schema["additionalProperties"] != false || props["root"] == nil || props["include"] == nil || props["exclude"] == nil || len(props) != 3 {
		t.Fatalf("%v", schema)
	}
	if req := schema["required"].([]any); len(req) != 1 || req[0] != "root" {
		t.Fatalf("%v", req)
	}
}

func TestHealthAndConfig(t *testing.T) {
	s := newTestServer(t)
	if rec := call(s, "GET", "/_kigumi/health", "", testToken); rec.Code != 503 {
		t.Fatalf("before config: %d", rec.Code)
	}
	rec := call(s, "GET", documentsPath, "", testToken)
	if rec.Code != 503 || !strings.Contains(rec.Body.String(), "source_unavailable") {
		t.Fatalf("documents before config: %d %s", rec.Code, rec.Body)
	}
	bad := []string{
		`{}`, `{"root":""}`, `{"root":3}`, `not json`, `{"root":"/x"} {"root":"/y"}`,
		`{"root":"/x","extra":1}`, `{"root":"/x","pollInterval":"5s"}`, `{"root":"/x","extraKinds":["Role"]}`,
		`{"root":"/x","include":[]}`, `{"root":"/x","include":["[a"]}`, `{"root":"/x","include":[""]}`,
		`{"root":"/x","exclude":["[a"]}`, `{"root":"/x","exclude":[""]}`, `{"root":"/x","exclude":"x"}`,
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
	rec = call(s, "PUT", "/_kigumi/config", `{"root":`+jsonString(t.TempDir())+`,"exclude":[]}`, testToken)
	if rec.Code != 204 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec := call(s, "GET", "/_kigumi/health", "", testToken); rec.Code != 200 {
		t.Fatalf("after config: %d", rec.Code)
	}
	// An invalid config later does not unconfigure a running server.
	if rec := call(s, "PUT", "/_kigumi/config", `{}`, testToken); rec.Code != 400 {
		t.Fatal(rec.Code)
	}
	if rec := call(s, "GET", "/_kigumi/health", "", testToken); rec.Code != 200 {
		t.Fatalf("after bad reconfig: %d", rec.Code)
	}
}

func TestDocuments(t *testing.T) {
	s := newTestServer(t)
	root := t.TempDir()
	writeFile(t, root, "teams/org.yaml", "# the org\n"+group("dev")+"---\n"+group("ops"))
	writeFile(t, root, "a.yml", "apiVersion: kigumi/v1\nkind: Component\nmetadata: {name: svc}\nspec: {replicas: 2}\n")
	writeFile(t, root, "drafts/x.yaml", group("draft"))
	writeFile(t, root, "broken.yaml", "a: 1\n---\nkind: [unclosed\n")
	writeFile(t, root, ".hidden/h.yaml", group("hidden"))
	writeFile(t, root, "notes.txt", "hello")
	configure(t, s, root, `,"exclude":["drafts/**"]`)

	rec, d := documents(t, s)
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if got := locations(d); got != "a.yml broken.yaml teams/org.yaml teams/org.yaml" {
		t.Fatalf("%s", got)
	}
	if it := d.Items[2]; it.Line != 2 || string(it.Document) != `{"apiVersion":"kigumi/v1","kind":"Group","metadata":{"name":"dev"}}` {
		t.Fatalf("%+v %s", it, it.Document)
	}
	if it := d.Items[3]; it.Line != 6 {
		t.Fatalf("%+v", it)
	}
	if !strings.Contains(string(d.Items[0].Document), `"replicas":2`) {
		t.Fatalf("%s", d.Items[0].Document)
	}
	if len(d.Problems) != 1 || d.Problems[0].Location != "broken.yaml" || d.Problems[0].Line == 0 || !strings.Contains(d.Problems[0].Message, "invalid YAML") {
		t.Fatalf("%+v", d.Problems)
	}
	// Problems use location, not source.
	if !strings.Contains(rec.Body.String(), `"location":"broken.yaml"`) {
		t.Fatalf("%s", rec.Body)
	}
}

func TestDocumentsETag(t *testing.T) {
	s := newTestServer(t)
	root := t.TempDir()
	writeFile(t, root, "a.yaml", group("one"))
	configure(t, s, root, "")

	rec, _ := documents(t, s)
	tag := rec.Header().Get("ETag")
	if len(tag) < 3 || tag[0] != '"' || tag[len(tag)-1] != '"' || strings.HasPrefix(tag, "W/") {
		t.Fatalf("want a strong ETag, got %q", tag)
	}
	if rec, _ := documents(t, s); rec.Header().Get("ETag") != tag {
		t.Fatal("ETag changed without a change")
	}
	rec = call(s, "GET", documentsPath, "", testToken, "If-None-Match", tag)
	if rec.Code != 304 || rec.Body.Len() != 0 || rec.Header().Get("ETag") != tag {
		t.Fatalf("%d %q", rec.Code, rec.Body)
	}
	if rec := call(s, "GET", documentsPath, "", testToken, "If-None-Match", `"other", `+tag); rec.Code != 304 {
		t.Fatalf("list: %d", rec.Code)
	}
	if rec := call(s, "GET", documentsPath, "", testToken, "If-None-Match", `"other"`); rec.Code != 200 {
		t.Fatalf("other tag: %d", rec.Code)
	}

	// Same size, new content: the new modification time shows the change.
	writeFile(t, root, "a.yaml", group("two"))
	future := time.Now().Add(time.Hour)
	os.Chtimes(filepath.Join(root, "a.yaml"), future, future)
	rec = call(s, "GET", documentsPath, "", testToken, "If-None-Match", tag)
	if rec.Code != 200 || rec.Header().Get("ETag") == tag || !strings.Contains(rec.Body.String(), `"two"`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}

	// A file the patterns do not match changes nothing.
	tag = rec.Header().Get("ETag")
	writeFile(t, root, "notes.txt", "hello")
	if rec := call(s, "GET", documentsPath, "", testToken, "If-None-Match", tag); rec.Code != 304 {
		t.Fatalf("%d", rec.Code)
	}

	// A new config reads again and may answer differently.
	configure(t, s, root, `,"include":["*.txt"]`)
	if rec := call(s, "GET", documentsPath, "", testToken, "If-None-Match", tag); rec.Code != 200 {
		t.Fatalf("after reconfig: %d", rec.Code)
	}
}

func TestDocumentsFollowChanges(t *testing.T) {
	s := newTestServer(t)
	root := t.TempDir()
	writeFile(t, root, "a.yaml", group("one"))
	configure(t, s, root, "")
	writeFile(t, root, "b.yaml", group("two"))
	if _, d := documents(t, s); locations(d) != "a.yaml b.yaml" {
		t.Fatalf("added: %s", locations(d))
	}
	writeFile(t, root, "b.yaml", group("longer-name"))
	if _, d := documents(t, s); !strings.Contains(string(d.Items[1].Document), "longer-name") {
		t.Fatalf("modified: %s", d.Items[1].Document)
	}
	os.Remove(filepath.Join(root, "a.yaml"))
	if _, d := documents(t, s); locations(d) != "b.yaml" {
		t.Fatalf("removed: %s", locations(d))
	}
}

func TestRootMissingIs503UntilFirstRead(t *testing.T) {
	s := newTestServer(t)
	root := filepath.Join(t.TempDir(), "later")
	configure(t, s, root, "")
	if rec := call(s, "GET", "/_kigumi/health", "", testToken); rec.Code != 200 {
		t.Fatalf("health %d: a missing root is reported through documents", rec.Code)
	}
	rec := call(s, "GET", documentsPath, "", testToken)
	if rec.Code != 503 || !strings.Contains(rec.Body.String(), "source_unavailable") || !strings.Contains(rec.Body.String(), "root not found: "+root) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}

	writeFile(t, root, "a.yaml", group("g"))
	_, d := documents(t, s)
	if locations(d) != "a.yaml" || len(d.Problems) != 0 {
		t.Fatalf("after root appears: %+v", d)
	}

	// Gone again: the last documents stay, with a problem.
	os.RemoveAll(root)
	rec, d = documents(t, s)
	if rec.Code != 200 || locations(d) != "a.yaml" || len(d.Problems) != 1 || d.Problems[0] != (Problem{"", 0, "root not found: " + root}) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestStartupEmptyConfigWaitsQuietly(t *testing.T) {
	for _, raw := range []string{"", "  ", "{}", " {} \n"} {
		var logs bytes.Buffer
		old := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
		s := newTestServer(t)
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
	s := newTestServer(t)
	applyStartupConfig(s, `{"root":`)
	slog.SetDefault(old)
	if !strings.Contains(logs.String(), "level=ERROR") {
		t.Errorf("invalid config not logged: %q", logs.String())
	}
}
