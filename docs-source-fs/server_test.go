package main

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testToken = "test-token"

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	os.Exit(contracts.Main(m))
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

func write(t *testing.T, dir, rel, content string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// setup serves a root named handbook with a few pages and returns the server
// and the root's folder.
func setup(t *testing.T, extra string) (*server, string) {
	t.Helper()
	dir := t.TempDir()
	write(t, dir, "payments/README.md", "# Payments\n")
	write(t, dir, "payments/runbooks/restart.md", "# Restart\n")
	write(t, dir, "payments/diagram.png", "png")
	write(t, dir, "payments/notes.txt", "not included")
	write(t, dir, "payments/.env", "SECRET=1")
	write(t, dir, "payments/.hidden/page.md", "# Hidden\n")
	write(t, dir, "payments/drafts/wip.md", "# WIP\n")
	write(t, dir, "other/README.md", "# Other\n")
	s := newServer(testToken)
	if err := s.applyConfig([]byte(`{"roots":{"handbook":` + jsonString(dir) + `}` + extra + `}`)); err != nil {
		t.Fatal(err)
	}
	return s, dir
}

func tree(t *testing.T, s *server, source string) (int, []string) {
	t.Helper()
	rec := call(s, "GET", "/_kigumi/cap/docs-source.v1/tree?source="+url.QueryEscape(source), "", testToken)
	if rec.Code != http.StatusOK {
		return rec.Code, nil
	}
	var out struct {
		Files []struct{ Path string }
	}
	json.Unmarshal(rec.Body.Bytes(), &out)
	var paths []string
	for _, f := range out.Files {
		paths = append(paths, f.Path)
	}
	return rec.Code, paths
}

func get(s *server, source, path string, hdr ...string) *httptest.ResponseRecorder {
	return call(s, "GET", "/_kigumi/cap/docs-source.v1/file?source="+url.QueryEscape(source)+"&path="+url.QueryEscape(path), "", testToken, hdr...)
}

func TestAuth(t *testing.T) {
	s := newServer(testToken)
	if rec := call(s, "GET", "/_kigumi/manifest", "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no token: %d", rec.Code)
	}
	if rec := call(s, "GET", "/_kigumi/manifest", "", "wrong"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong token: %d", rec.Code)
	}
	if rec := call(s, "GET", "/_kigumi/manifest", "", testToken); rec.Code != http.StatusOK {
		t.Fatalf("manifest: %d", rec.Code)
	}
}

func TestInfo(t *testing.T) {
	rec := call(newServer(testToken), "GET", "/_kigumi/cap/docs-source.v1/info", "", testToken)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"fs"`) {
		t.Fatalf("info: %d %s", rec.Code, rec.Body)
	}
}

func TestNotConfigured(t *testing.T) {
	s := newServer(testToken)
	if rec := call(s, "GET", "/_kigumi/health", "", testToken); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("health: %d", rec.Code)
	}
	if code, _ := tree(t, s, "fs:handbook/payments"); code != http.StatusServiceUnavailable {
		t.Fatalf("tree: %d", code)
	}
	if rec := get(s, "fs:handbook/payments", "README.md"); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("file: %d", rec.Code)
	}
}

func TestConfig(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		cfg string
		ok  bool
	}{
		{`{"roots":{"handbook":` + jsonString(dir) + `}}`, true},
		{`{"roots":{"handbook":{"path":` + jsonString(dir) + `,"exclude":["drafts/**"]}},"include":["**/*.md"],"exclude":[]}`, true},
		{`{}`, false},
		{`{"roots":{}}`, false},
		{`{"roots":{"Handbook":"/srv"}}`, false},
		{`{"roots":{"handbook":""}}`, false},
		{`{"roots":{"handbook":{"exclude":[]}}}`, false},
		{`{"roots":{"handbook":{"path":"/srv","extra":1}}}`, false},
		{`{"roots":{"handbook":"/srv"},"include":[]}`, false},
		{`{"roots":{"handbook":"/srv"},"include":[""]}`, false},
		{`{"roots":{"handbook":"/srv"},"other":1}`, false},
		{`{"roots":{"handbook":{"path":"/srv","editUrl":"https://h/edit/main/{path}"}}}`, true},
		{`{"roots":{"handbook":{"path":"/srv","editUrl":"https://h/edit/main/"}}}`, false},
		{`{"roots":{"handbook":{"path":"/srv","editUrl":"https://h/edit/{branch}/{path}"}}}`, false},
		{`{"roots":{"handbook":{"path":"/srv","editUrl":"javascript:x//{path}"}}}`, false},
	} {
		rec := call(newServer(testToken), "PUT", "/_kigumi/config", tc.cfg, testToken)
		if (rec.Code == http.StatusNoContent) != tc.ok {
			t.Errorf("%s: %d %s", tc.cfg, rec.Code, rec.Body)
		}
	}
}

func TestTree(t *testing.T) {
	s, _ := setup(t, "")
	code, paths := tree(t, s, "fs:handbook/payments")
	if code != http.StatusOK {
		t.Fatalf("tree: %d", code)
	}
	want := "README.md diagram.png drafts/wip.md runbooks/restart.md"
	if got := strings.Join(paths, " "); got != want {
		t.Fatalf("tree = %q, want %q", got, want)
	}
	code, paths = tree(t, s, "fs:handbook")
	if code != http.StatusOK || len(paths) != 5 || paths[0] != "other/README.md" {
		t.Fatalf("whole root: %d %v", code, paths)
	}
}

func TestTreeETag(t *testing.T) {
	s, dir := setup(t, "")
	src := "/_kigumi/cap/docs-source.v1/tree?source=fs:handbook/payments"
	rec := call(s, "GET", src, "", testToken)
	etag := rec.Header().Get("ETag")
	if etag == "" {
		t.Fatal("no ETag")
	}
	if rec := call(s, "GET", src, "", testToken, "If-None-Match", etag); rec.Code != http.StatusNotModified {
		t.Fatalf("unchanged: %d", rec.Code)
	}
	write(t, dir, "payments/new.md", "# New\n")
	if rec := call(s, "GET", src, "", testToken, "If-None-Match", etag); rec.Code != http.StatusOK || rec.Header().Get("ETag") == etag {
		t.Fatalf("changed: %d", rec.Code)
	}
}

func TestTreeEditURL(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "pay ments/README.md", "# Payments\n")
	s := newServer(testToken)
	cfg := func(edit string) {
		t.Helper()
		if err := s.applyConfig([]byte(`{"roots":{"handbook":{"path":` + jsonString(dir) + edit + `}}}`)); err != nil {
			t.Fatal(err)
		}
	}
	editURL := func(source string) (string, string) {
		t.Helper()
		rec := call(s, "GET", "/_kigumi/cap/docs-source.v1/tree?source="+url.QueryEscape(source), "", testToken)
		var out struct {
			EditURL *string `json:"editUrl"`
		}
		json.Unmarshal(rec.Body.Bytes(), &out)
		if out.EditURL == nil {
			return "<none>", rec.Header().Get("ETag")
		}
		return *out.EditURL, rec.Header().Get("ETag")
	}
	cfg("")
	got, plain := editURL("fs:handbook/pay ments")
	if got != "<none>" {
		t.Fatalf("no editUrl configured: %s", got)
	}
	cfg(`,"editUrl":"https://github.com/acme/handbook/edit/main/{path}"`)
	got, etag := editURL("fs:handbook/pay ments")
	if got != "https://github.com/acme/handbook/edit/main/pay%20ments/{path}" {
		t.Fatalf("folder: %s", got)
	}
	if etag == plain {
		t.Fatal("ETag did not change with the editUrl")
	}
	if got, _ := editURL("fs:handbook"); got != "https://github.com/acme/handbook/edit/main/{path}" {
		t.Fatalf("root: %s", got)
	}
}

func TestExclude(t *testing.T) {
	// Patterns match the path within the root, and a root's exclude adds to
	// the global one.
	dir := t.TempDir()
	write(t, dir, "payments/README.md", "x")
	write(t, dir, "payments/drafts/wip.md", "x")
	write(t, dir, "payments/secret.md", "x")
	s := newServer(testToken)
	cfg := `{"roots":{"handbook":{"path":` + jsonString(dir) + `,"exclude":["payments/drafts/**"]}},"exclude":["**/secret.md"]}`
	if err := s.applyConfig([]byte(cfg)); err != nil {
		t.Fatal(err)
	}
	if _, paths := tree(t, s, "fs:handbook/payments"); strings.Join(paths, " ") != "README.md" {
		t.Fatalf("tree = %v", paths)
	}
	for _, p := range []string{"drafts/wip.md", "secret.md"} {
		if rec := get(s, "fs:handbook/payments", p); rec.Code != http.StatusNotFound {
			t.Errorf("%s: %d", p, rec.Code)
		}
	}
}

// TestExcludesAll: a tree skips a folder only when an exclude pattern
// covers everything under it.
func TestExcludesAll(t *testing.T) {
	c := &config{Exclude: []string{"**/node_modules/**", "examples/*/data/**", "docs/*.md"}}
	f := &folder{root: &root{}}
	for rel, want := range map[string]bool{
		"node_modules":         true,
		"web/app/node_modules": true,
		"examples/demo/data":   true,
		"examples/demo/data/x": true,
		"examples/demo":        false,
		"examples/demo/data2":  false,
		"node_modules_not":     false,
		"docs":                 false, // docs/*.md leaves docs/img/a.png
	} {
		if got := c.excludesAll(f, rel); got != want {
			t.Errorf("%s: %v, want %v", rel, got, want)
		}
	}
	// A root's pattern counts too, from the root, for a folder within it.
	sub := &folder{sub: "payments", root: &root{Exclude: []string{"payments/drafts/**"}}}
	if !(&config{}).excludesAll(sub, "drafts") || (&config{}).excludesAll(sub, "notes") {
		t.Error("a root's exclude, from a folder within it")
	}
}

func TestSources(t *testing.T) {
	s, _ := setup(t, "")
	for _, tc := range []struct {
		source string
		code   int
	}{
		{"fs:handbook/payments", http.StatusOK},
		{"fs:handbook", http.StatusOK},
		{"git:https://example.com/x", http.StatusBadRequest},
		{"fs:", http.StatusBadRequest},
		{"fs:handbook/../etc", http.StatusBadRequest},
		{"fs:handbook/payments/", http.StatusBadRequest},
		{"fs:handbook//payments", http.StatusBadRequest},
		{"fs:handbook/.hidden", http.StatusBadRequest},
		{"fs:handbook/payments/README.md", http.StatusNotFound},
		{"fs:handbook/missing", http.StatusNotFound},
		{"fs:wiki/payments", http.StatusForbidden},
	} {
		if code, _ := tree(t, s, tc.source); code != tc.code {
			t.Errorf("%s: %d, want %d", tc.source, code, tc.code)
		}
	}
}

func TestFile(t *testing.T) {
	s, _ := setup(t, "")
	rec := get(s, "fs:handbook/payments", "runbooks/restart.md")
	if rec.Code != http.StatusOK || rec.Body.String() != "# Restart\n" {
		t.Fatalf("file: %d %q", rec.Code, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/markdown; charset=utf-8" {
		t.Fatalf("Content-Type = %q", ct)
	}
	if rec := get(s, "fs:handbook/payments", "diagram.png"); rec.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("png Content-Type = %q", rec.Header().Get("Content-Type"))
	}
	etag := rec.Header().Get("ETag")
	if rec := get(s, "fs:handbook/payments", "runbooks/restart.md", "If-None-Match", etag); rec.Code != http.StatusNotModified {
		t.Fatalf("unchanged: %d", rec.Code)
	}
	for _, tc := range []struct {
		path string
		code int
	}{
		{"notes.txt", http.StatusNotFound}, // not included
		{".env", http.StatusBadRequest},    // hidden
		{".hidden/page.md", http.StatusBadRequest},
		{"missing.md", http.StatusNotFound},
		{"runbooks", http.StatusNotFound},
		{"../other/README.md", http.StatusBadRequest},
		{"/etc/passwd", http.StatusBadRequest},
		{"runbooks/../README.md", http.StatusBadRequest},
		{"", http.StatusBadRequest},
	} {
		if rec := get(s, "fs:handbook/payments", tc.path); rec.Code != tc.code {
			t.Errorf("%q: %d, want %d", tc.path, rec.Code, tc.code)
		}
	}
}

func TestSymlinks(t *testing.T) {
	outside := t.TempDir()
	write(t, outside, "secret.md", "# Secret\n")
	write(t, outside, "dir/page.md", "# Outside\n")
	s, dir := setup(t, "")
	pay := filepath.Join(dir, "payments")
	for name, target := range map[string]string{
		"leak.md":    filepath.Join(outside, "secret.md"),
		"leakdir":    filepath.Join(outside, "dir"),
		"inside.md":  filepath.Join(pay, "README.md"),
		"insidedir":  filepath.Join(pay, "runbooks"),
		"sibling.md": filepath.Join(dir, "other", "README.md"),
	} {
		if err := os.Symlink(target, filepath.Join(pay, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(dir, "escape")); err != nil {
		t.Fatal(err)
	}

	_, paths := tree(t, s, "fs:handbook/payments")
	got := strings.Join(paths, " ")
	if strings.Contains(got, "leak") || strings.Contains(got, "sibling") || strings.Contains(got, "insidedir") {
		t.Fatalf("tree lists links that leave the folder or follow folder links: %s", got)
	}
	if !strings.Contains(got, "inside.md") {
		t.Fatalf("tree leaves out a link within the folder: %s", got)
	}
	for _, p := range []string{"leak.md", "leakdir/page.md", "sibling.md", "insidedir/restart.md"} {
		if rec := get(s, "fs:handbook/payments", p); rec.Code != http.StatusNotFound {
			t.Errorf("%s: %d, want 404", p, rec.Code)
		}
	}
	if rec := get(s, "fs:handbook/payments", "inside.md"); rec.Code != http.StatusOK {
		t.Errorf("inside.md: %d", rec.Code)
	}
	if code, _ := tree(t, s, "fs:handbook/escape"); code != http.StatusForbidden {
		t.Errorf("folder link out of the root: %d, want 403", code)
	}
}

func TestSymlinkedRoot(t *testing.T) {
	_, dir := setup(t, "")
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	s := newServer(testToken)
	if err := s.applyConfig([]byte(`{"roots":{"handbook":` + jsonString(link) + `}}`)); err != nil {
		t.Fatal(err)
	}
	if _, paths := tree(t, s, "fs:handbook/payments"); len(paths) != 4 {
		t.Fatalf("tree through a linked root = %v", paths)
	}
	if rec := get(s, "fs:handbook/payments", "README.md"); rec.Code != http.StatusOK {
		t.Fatalf("file through a linked root: %d", rec.Code)
	}
}

func TestLimits(t *testing.T) {
	s, dir := setup(t, "")
	big := make([]byte, maxFileBytes+1)
	if err := os.WriteFile(filepath.Join(dir, "payments", "big.md"), big, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, paths := tree(t, s, "fs:handbook/payments"); strings.Contains(strings.Join(paths, " "), "big.md") {
		t.Fatal("tree lists a file over the limit")
	}
	if rec := get(s, "fs:handbook/payments", "big.md"); rec.Code != http.StatusNotFound {
		t.Fatalf("big.md: %d", rec.Code)
	}
}
