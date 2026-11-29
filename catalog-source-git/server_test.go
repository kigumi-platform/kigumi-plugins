package main

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
)

const testToken = "test-token"

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	os.Exit(contracts.Main(m))
}

// fakeTicks lets tests drive the fetch loop without sleeping.
type fakeTicks struct {
	ch       chan time.Time
	interval time.Duration
}

func (f *fakeTicks) newTicker(d time.Duration) (<-chan time.Time, func()) {
	f.interval = d
	return f.ch, func() {}
}

// tick delivers a tick and waits until the fetch it triggered has finished:
// the loop only accepts the second tick after completing the first.
func (f *fakeTicks) tick() {
	f.ch <- time.Now()
	f.ch <- time.Now()
}

func newTestServer(t *testing.T) (*server, *fakeTicks) {
	t.Helper()
	s := newServer(testToken, filepath.Join(t.TempDir(), "data"))
	ft := &fakeTicks{ch: make(chan time.Time)}
	s.newTicker = ft.newTicker
	t.Cleanup(s.Close)
	return s, ft
}

func needGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
}

// git runs git in dir with a fixed identity and fails the test on error.
func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// newRemote makes a repository with files committed on branch main and
// returns its directory and file:// URL.
func newRemote(t *testing.T, files map[string]string) (dir, url string) {
	t.Helper()
	needGit(t)
	dir = t.TempDir()
	git(t, dir, "init", "--quiet", "--initial-branch=main")
	commit(t, dir, files)
	return dir, "file://" + dir
}

// commit writes files ("" removes one) and commits them.
func commit(t *testing.T, dir string, files map[string]string) string {
	t.Helper()
	for rel, content := range files {
		if content == "" {
			os.Remove(filepath.Join(dir, rel))
			continue
		}
		writeFile(t, dir, rel, content)
	}
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "--quiet", "--allow-empty", "-m", "change")
	return git(t, dir, "rev-parse", "HEAD")
}

// configure pushes a config and waits for the first clone to be tried.
func configure(t *testing.T, s *server, url string, extra string) {
	t.Helper()
	cfg := `{"url":` + jsonString(url) + extra + `}`
	if err := s.applyConfig([]byte(cfg)); err != nil {
		t.Fatalf("applyConfig: %v", err)
	}
	eventually(t, "first clone", func() bool { return s.current().tried() })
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
	contracts.Handler(s).ServeHTTP(rec, req)
	return rec
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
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
	s, _ := newTestServer(t)
	paths := []struct{ method, path string }{
		{"GET", "/_kigumi/manifest"}, {"GET", "/_kigumi/health"}, {"PUT", "/_kigumi/config"},
		{"GET", documentsPath}, {"GET", "/_kigumi/nothing"}, {"GET", "/"},
	}
	for _, p := range paths {
		for _, tok := range []string{"", "wrong", testToken + "x", "Bearer"} {
			if rec := call(s, p.method, p.path, "{}", tok); rec.Code != http.StatusUnauthorized {
				t.Errorf("%s %s with token %q: %d", p.method, p.path, tok, rec.Code)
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
	var m map[string]any
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &m) != nil {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if m["name"] != "catalog-source-git" || m["mount"] != nil || m["ui"] != nil {
		t.Fatalf("%v", m)
	}
	if p := m["provides"].([]any); len(p) != 1 || p[0] != "catalog-source.v1" {
		t.Fatalf("%v", m["provides"])
	}
	if m["runtime"].(map[string]any)["localFs"] != true {
		t.Fatalf("%v", m["runtime"])
	}
	schema := m["configSchema"].(map[string]any)
	props := schema["properties"].(map[string]any)
	for _, k := range []string{"url", "branch", "path", "include", "exclude", "interval", "editUrl"} {
		if props[k] == nil {
			t.Errorf("no %s in schema", k)
		}
	}
	if req := schema["required"].([]any); len(req) != 1 || req[0] != "url" {
		t.Fatalf("%v", req)
	}
}

func TestConfigValidation(t *testing.T) {
	s, _ := newTestServer(t)
	bad := []string{
		`{}`, `{"url":""}`, `not json`, `{"url":"https://x/y","extra":1}`,
		`{"url":"http://x/y"}`, `{"url":"/srv/repo"}`, `{"url":"-uhttps://x"}`, `{"url":"https://"}`, `{"url":"ext::sh -c x"}`,
		`{"url":"https://x/y","branch":"-x"}`, `{"url":"https://x/y","branch":"a..b"}`, `{"url":"https://x/y","branch":"a b"}`,
		`{"url":"https://x/y","interval":"1s"}`, `{"url":"https://x/y","interval":"soon"}`,
		`{"url":"https://x/y","include":[]}`, `{"url":"https://x/y","include":["[a"]}`, `{"url":"https://x/y","exclude":[""]}`,
		`{"url":"https://x/y","path":"/etc"}`, `{"url":"https://x/y","path":"../x"}`, `{"url":"https://x/y","path":"a/../../x"}`,
		`{"url":"https://x/y","path":"a/"}`, `{"url":"https://x/y","path":"."}`, `{"url":"https://x/y","path":"a\\\\b"}`, `{"url":"https://x/y","path":"a//b"}`,
		`{"url":"https://x/y","editUrl":"https://h/edit/main/"}`, `{"url":"https://x/y","editUrl":"javascript:x/{path}"}`,
		`{"url":"https://x/y","editUrl":"https://h/edit/{branch}/{path}"}`, `{"url":"https://x/y","branch":"main","editUrl":"https://h/{commit}/{path}"}`,
	}
	for _, b := range bad {
		if rec := call(s, "PUT", "/_kigumi/config", b, testToken); rec.Code != 400 {
			t.Errorf("config %s: %d", b, rec.Code)
		}
	}
	if rec := call(s, "PUT", "/_kigumi/config", `{"url":"https://alice:s3cret@x/y","interval":"1s"}`, testToken); strings.Contains(rec.Body.String(), "s3cret") {
		t.Errorf("error repeats the URL: %s", rec.Body)
	}
	if rec := call(s, "PUT", "/_kigumi/config", `{"url":"https://x/y","editUrl":"https://h/edit/{branch}/{path}"}`, testToken); !strings.Contains(rec.Body.String(), "set branch as well") {
		t.Errorf("editUrl {branch} without branch: %s", rec.Body)
	}
	for _, good := range []string{"https://git.example.com/a/b.git", "ssh://git@host/a.git", "git@github.com:org/repo.git", "file:///srv/repo"} {
		if _, err := parseConfig([]byte(`{"url":` + jsonString(good) + `}`)); err != nil {
			t.Errorf("%s: %v", good, err)
		}
	}
	c, err := parseConfig([]byte(`{"url":"file:///r","branch":"release/1.x"}`))
	if err != nil || c.Interval != time.Minute || c.Branch != "release/1.x" || len(c.Include) != 2 || len(c.Exclude) != 0 {
		t.Fatalf("%v %+v", err, c)
	}
}

// condition is condition typ of s's health answer, failing t without it.
func condition(t *testing.T, s *server, typ string) health.Condition {
	t.Helper()
	var a health.Answer
	if err := json.Unmarshal(call(s, "GET", "/_kigumi/health", "", testToken).Body.Bytes(), &a); err != nil {
		t.Fatal(err)
	}
	for _, c := range a.Conditions {
		if c.Type == typ {
			return c
		}
	}
	t.Fatalf("no condition %s in %+v", typ, a)
	return health.Condition{}
}

func TestHealthAndDocumentsBeforeConfig(t *testing.T) {
	s, _ := newTestServer(t)
	if rec := call(s, "GET", "/_kigumi/health", "", testToken); rec.Code != 503 {
		t.Fatalf("health %d", rec.Code)
	}
	rec := call(s, "GET", documentsPath, "", testToken)
	if rec.Code != 503 || !strings.Contains(rec.Body.String(), "source_unavailable") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestCloneAndDocuments(t *testing.T) {
	_, url := newRemote(t, map[string]string{
		"teams/org.yaml":        "# org\n" + group("dev"),
		"services/payments.yml": "apiVersion: kigumi/v1\nkind: Component\nmetadata: {name: payments}\n",
		"drafts/x.yaml":         group("draft"),
		"broken.yaml":           "kind: [unclosed\n",
		"README.md":             "hello",
	})
	s, ft := newTestServer(t)
	configure(t, s, url, `,"exclude":["drafts/**"],"interval":"30s"`)
	if ft.interval != 30*time.Second {
		t.Fatalf("interval %v", ft.interval)
	}
	if rec := call(s, "GET", "/_kigumi/health", "", testToken); rec.Code != 200 {
		t.Fatalf("health %d", rec.Code)
	}
	if c := condition(t, s, "RepositorySynced"); c.Status != health.True || c.Reason != "Fetched" {
		t.Errorf("synced: %+v", c)
	}
	rec, d := documents(t, s)
	if rec.Code != 200 || locations(d) != "services/payments.yml teams/org.yaml" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if d.Items[1].Line != 2 || string(d.Items[1].Document) != `{"apiVersion":"kigumi/v1","kind":"Group","metadata":{"name":"dev"}}` {
		t.Fatalf("%+v", d.Items[1])
	}
	if len(d.Problems) != 1 || d.Problems[0].Location != "broken.yaml" {
		t.Fatalf("%+v", d.Problems)
	}
	// The checkout is in the data directory, named by a hash.
	if _, err := os.Stat(filepath.Join(s.current().dir, ".git")); err != nil || filepath.Dir(s.current().dir) != s.dataDir {
		t.Fatalf("checkout %s: %v", s.current().dir, err)
	}
}

func TestFetchPicksUpNewCommitsAndETag(t *testing.T) {
	dir, url := newRemote(t, map[string]string{"a.yaml": group("one")})
	s, ft := newTestServer(t)
	configure(t, s, url, "")
	rec, _ := documents(t, s)
	tag := rec.Header().Get("ETag")
	head := git(t, dir, "rev-parse", "HEAD")
	if !strings.HasPrefix(tag, `"`+head+"-") {
		t.Fatalf("ETag %q does not start with the commit %s", tag, head)
	}

	// Nothing new: same tag, 304.
	ft.tick()
	if rec := call(s, "GET", documentsPath, "", testToken, "If-None-Match", tag); rec.Code != 304 {
		t.Fatalf("%d", rec.Code)
	}

	commit(t, dir, map[string]string{"b.yaml": group("two"), "a.yaml": ""})
	ft.tick()
	rec = call(s, "GET", documentsPath, "", testToken, "If-None-Match", tag)
	if rec.Code != 200 || rec.Header().Get("ETag") == tag || !strings.Contains(rec.Body.String(), `"two"`) || strings.Contains(rec.Body.String(), `"one"`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}

	// Another include gives another tag on the same commit.
	tag = rec.Header().Get("ETag")
	configure(t, s, url, `,"include":["*.yml"]`)
	if rec, d := documents(t, s); rec.Header().Get("ETag") == tag || len(d.Items) != 0 {
		t.Fatalf("%s %s", rec.Header().Get("ETag"), rec.Body)
	}
}

// Commits a fetch moved away from are removed from the checkout, so it does
// not grow with every change.
func TestFetchDropsOldCommits(t *testing.T) {
	dir, url := newRemote(t, map[string]string{"a.yaml": group("one")})
	s, ft := newTestServer(t)
	configure(t, s, url, `,"history":false`)
	first := git(t, dir, "rev-parse", "HEAD")
	commit(t, dir, map[string]string{"a.yaml": group("two")})
	ft.tick()
	commit(t, dir, map[string]string{"a.yaml": group("three")})
	ft.tick()
	if _, d := documents(t, s); len(d.Items) != 1 || !strings.Contains(string(d.Items[0].Document), `"three"`) {
		t.Fatalf("not updated: %v", d.Items)
	}

	checkout := s.current().dir
	if n := git(t, checkout, "rev-list", "--all", "--count"); n != "1" {
		t.Fatalf("checkout holds %s commits, want 1", n)
	}
	cmd := exec.Command("git", "cat-file", "-e", first)
	cmd.Dir = checkout
	if cmd.Run() == nil {
		t.Fatalf("first commit %s still in the checkout", first)
	}
}

func TestBranch(t *testing.T) {
	dir, url := newRemote(t, map[string]string{"a.yaml": group("main")})
	git(t, dir, "checkout", "--quiet", "-b", "other")
	commit(t, dir, map[string]string{"a.yaml": group("other")})
	git(t, dir, "checkout", "--quiet", "main")

	s, ft := newTestServer(t)
	configure(t, s, url, `,"branch":"other"`)
	if _, d := documents(t, s); len(d.Items) != 1 || !strings.Contains(string(d.Items[0].Document), `"other"`) {
		t.Fatalf("%+v", d)
	}
	git(t, dir, "checkout", "--quiet", "other")
	commit(t, dir, map[string]string{"b.yaml": group("later")})
	ft.tick()
	if _, d := documents(t, s); locations(d) != "a.yaml b.yaml" {
		t.Fatalf("%s", locations(d))
	}

	// Without a branch, the remote's default (its HEAD, now other).
	s2, _ := newTestServer(t)
	configure(t, s2, url, "")
	if _, d := documents(t, s2); locations(d) != "a.yaml b.yaml" {
		t.Fatalf("default branch: %s", locations(d))
	}
}

func TestFailedFetchKeepsLastCheckout(t *testing.T) {
	dir, url := newRemote(t, map[string]string{"a.yaml": group("one")})
	s, ft := newTestServer(t)
	configure(t, s, url, "")
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	ft.tick()
	rec, d := documents(t, s)
	if rec.Code != 200 || locations(d) != "a.yaml" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if len(d.Problems) != 1 || d.Problems[0].Location != "" || !strings.Contains(d.Problems[0].Message, "git fetch failed, serving commit") {
		t.Fatalf("%+v", d.Problems)
	}
	if c := condition(t, s, "RepositorySynced"); c.Status != health.False || c.Reason != "FetchFailed" || c.Message == "" {
		t.Errorf("after a failed fetch: %+v", c)
	}

	// The repository comes back: the problem goes.
	_, url2 := newRemote(t, map[string]string{"a.yaml": group("one")})
	os.Rename(strings.TrimPrefix(url2, "file://"), dir)
	ft.tick()
	if _, d := documents(t, s); len(d.Problems) != 0 {
		t.Fatalf("%+v", d.Problems)
	}
	if c := condition(t, s, "RepositorySynced"); c.Status != health.True {
		t.Errorf("back: %+v", c)
	}
}

func TestBadURLIs503AndHealthy(t *testing.T) {
	needGit(t)
	s, _ := newTestServer(t)
	missing := "file://" + filepath.Join(t.TempDir(), "nope")
	configure(t, s, missing, "")
	if rec := call(s, "GET", "/_kigumi/health", "", testToken); rec.Code != 200 {
		t.Fatalf("health %d after a failed clone", rec.Code)
	}
	if c := condition(t, s, "RepositorySynced"); c.Status != health.False || !strings.Contains(c.Message, "git clone") {
		t.Errorf("failed clone: %+v", c)
	}
	rec := call(s, "GET", documentsPath, "", testToken)
	if rec.Code != 503 || !strings.Contains(rec.Body.String(), "source_unavailable") || !strings.Contains(rec.Body.String(), "git clone") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if entries, _ := os.ReadDir(s.dataDir); len(entries) != 0 {
		t.Fatalf("failed clone left %v", entries)
	}
}

func TestCredentialsNeverShown(t *testing.T) {
	needGit(t)
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(old)

	s, _ := newTestServer(t)
	// Nothing listens on port 1, so the clone fails fast and git's message
	// names the URL.
	configure(t, s, "https://alice:s3cret-token@127.0.0.1:1/repo.git", "")
	rec := call(s, "GET", documentsPath, "", testToken)
	if rec.Code != 503 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	healthBody := call(s, "GET", "/_kigumi/health", "", testToken).Body.String()
	if !strings.Contains(healthBody, "FetchFailed") {
		t.Errorf("health: %s", healthBody)
	}
	for what, text := range map[string]string{"answer": rec.Body.String(), "logs": logs.String(), "health": healthBody} {
		if strings.Contains(text, "s3cret") || strings.Contains(text, "alice") {
			t.Errorf("%s shows credentials: %s", what, text)
		}
	}
	if !strings.Contains(logs.String(), "https://***@127.0.0.1:1/repo.git") {
		t.Errorf("logs do not name the redacted URL: %s", logs.String())
	}
}

func TestRedact(t *testing.T) {
	cases := map[string]string{
		"https://user:pass@host/x.git":                  "https://***@host/x.git",
		"fatal: unable to access 'https://tok@h/r/': x": "fatal: unable to access 'https://***@h/r/': x",
		"ssh://git@host/x.git":                          "ssh://***@host/x.git",
		"git@github.com:org/repo.git":                   "git@github.com:org/repo.git",
		"https://host/x.git":                            "https://host/x.git",
		"file:///srv/r":                                 "file:///srv/r",
	}
	for in, want := range cases {
		if got := redact(in); got != want {
			t.Errorf("redact(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRestartReusesCheckout(t *testing.T) {
	dir, url := newRemote(t, map[string]string{"a.yaml": group("one")})
	data := filepath.Join(t.TempDir(), "data")
	s1 := newServer(testToken, data)
	s1.newTicker = (&fakeTicks{ch: make(chan time.Time)}).newTicker
	configure(t, s1, url, "")
	marker := filepath.Join(s1.current().dir, ".git", "kept")
	os.WriteFile(marker, []byte("x"), 0o600)
	s1.Close()

	commit(t, dir, map[string]string{"b.yaml": group("two")})
	s2 := newServer(testToken, data)
	s2.newTicker = (&fakeTicks{ch: make(chan time.Time)}).newTicker
	t.Cleanup(s2.Close)
	configure(t, s2, url, "")
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("checkout was cloned again instead of fetched")
	}
	if _, d := documents(t, s2); locations(d) != "a.yaml b.yaml" {
		t.Fatalf("%s", locations(d))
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
	}
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	s, _ := newTestServer(t)
	applyStartupConfig(s, `{"url":`)
	slog.SetDefault(old)
	if !strings.Contains(logs.String(), "level=ERROR") {
		t.Errorf("invalid config not logged: %q", logs.String())
	}
}

func TestPath(t *testing.T) {
	dir, url := newRemote(t, map[string]string{
		"catalog/teams/org.yaml": group("dev"),
		"catalog/broken.yaml":    "kind: [unclosed\n",
		"catalog/drafts/x.yaml":  group("draft"),
		"other/x.yaml":           group("other"),
	})
	s, ft := newTestServer(t)
	configure(t, s, url, `,"path":"catalog","exclude":["drafts/**"]`)
	// include and exclude match from path; locations stay repository paths.
	rec, d := documents(t, s)
	if rec.Code != 200 || locations(d) != "catalog/teams/org.yaml" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if len(d.Problems) != 1 || d.Problems[0].Location != "catalog/broken.yaml" {
		t.Fatalf("%+v", d.Problems)
	}

	// A path the commit does not have is a problem, with no documents.
	commit(t, dir, map[string]string{"catalog/teams/org.yaml": "", "catalog/broken.yaml": "", "catalog/drafts/x.yaml": ""})
	ft.tick()
	eventually(t, "path gone", func() bool {
		_, d := documents(t, s)
		return len(d.Items) == 0 && len(d.Problems) == 1 && strings.HasPrefix(d.Problems[0].Message, "path catalog not found at commit ")
	})
}

func TestPathSymlinkCannotLeave(t *testing.T) {
	outside := t.TempDir()
	writeFile(t, outside, "secret.yaml", group("secret"))
	dir, url := newRemote(t, map[string]string{"a.yaml": group("a")})
	if err := os.Symlink(outside, filepath.Join(dir, "catalog")); err != nil {
		t.Skip(err)
	}
	commit(t, dir, nil)
	s, _ := newTestServer(t)
	configure(t, s, url, `,"path":"catalog"`)
	_, d := documents(t, s)
	if len(d.Items) != 0 || len(d.Problems) != 1 || d.Problems[0].Message != "path catalog leaves the repository" {
		t.Fatalf("%+v", d)
	}
}

func TestFileSymlinkCannotLeave(t *testing.T) {
	outside := t.TempDir()
	writeFile(t, outside, "secret.yaml", group("secret"))
	dir, url := newRemote(t, map[string]string{"a.yaml": group("a"), "b.yaml": group("b")})
	if err := os.Symlink(filepath.Join(outside, "secret.yaml"), filepath.Join(dir, "x.yaml")); err != nil {
		t.Skip(err)
	}
	if err := os.Symlink("b.yaml", filepath.Join(dir, "c.yaml")); err != nil { // stays inside: read
		t.Skip(err)
	}
	commit(t, dir, nil)
	s, _ := newTestServer(t)
	configure(t, s, url, "")
	_, d := documents(t, s)
	if locations(d) != "a.yaml b.yaml c.yaml" || len(d.Problems) != 1 || d.Problems[0].Location != "x.yaml" {
		t.Fatalf("%+v", d)
	}
}

func TestEditURL(t *testing.T) {
	_, url := newRemote(t, map[string]string{"catalog/teams/org one.yaml": group("dev") + "---\n" + group("ops")})
	s, _ := newTestServer(t)
	configure(t, s, url, `,"branch":"main","path":"catalog","editUrl":"https://git.example.com/acme/catalog/edit/{branch}/{path}#L{line}"`)
	_, d := documents(t, s)
	if len(d.Items) != 2 {
		t.Fatalf("%+v", d)
	}
	for i, want := range []string{
		"https://git.example.com/acme/catalog/edit/main/catalog/teams/org%20one.yaml#L1",
		"https://git.example.com/acme/catalog/edit/main/catalog/teams/org%20one.yaml#L" + strconv.Itoa(d.Items[1].Line),
	} {
		if d.Items[i].EditURL != want {
			t.Errorf("item %d: %q, want %q", i, d.Items[i].EditURL, want)
		}
	}

	s2, _ := newTestServer(t)
	configure(t, s2, url, "")
	if _, d := documents(t, s2); d.Items[0].EditURL != "" {
		t.Errorf("no editUrl configured: %q", d.Items[0].EditURL)
	}
}

// authored commits files as who, at when.
func authored(t *testing.T, dir, who, when string, files map[string]string) {
	t.Helper()
	for rel, content := range files {
		writeFile(t, dir, rel, content)
	}
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "--quiet", "-m", "change", "--author", who+" <"+strings.ToLower(who)+"@example.com>", "--date", when)
}

// Each document carries when its file was created and last changed, and by
// whom, from the branch's commits; never an email address. Without history
// it carries none.
func TestHistory(t *testing.T) {
	dir, url := newRemote(t, map[string]string{"README": "x"})
	authored(t, dir, "Alice", "2026-03-02T10:00:00+09:00", map[string]string{"catalog/a.yaml": group("one")})
	authored(t, dir, "Bob", "2026-11-10T08:00:00Z", map[string]string{"catalog/a.yaml": group("one") + "  # edited\n"})
	authored(t, dir, "Carol", "2026-11-11T08:00:00Z", map[string]string{"catalog/b.yaml": group("two")})

	s, ft := newTestServer(t)
	configure(t, s, url, `,"path":"catalog"`)
	rec, d := documents(t, s)
	byLoc := map[string]Document{}
	for _, it := range d.Items {
		byLoc[it.Location] = it
	}
	a, b := byLoc["catalog/a.yaml"], byLoc["catalog/b.yaml"]
	if a.CreatedAt != "2026-03-02T01:00:00Z" || a.CreatedBy != "Alice" || a.UpdatedAt != "2026-11-10T08:00:00Z" || a.UpdatedBy != "Bob" {
		t.Errorf("a: %+v", a)
	}
	if b.CreatedBy != "Carol" || b.UpdatedBy != "Carol" || b.CreatedAt != b.UpdatedAt {
		t.Errorf("b: %+v", b)
	}
	if strings.Contains(rec.Body.String(), "@example.com") {
		t.Error("an email address was served")
	}

	authored(t, dir, "Dave", "2026-11-12T08:00:00Z", map[string]string{"catalog/b.yaml": group("two") + "  # edited\n"})
	ft.tick()
	if _, d := documents(t, s); d.Items[1].UpdatedBy != "Dave" || d.Items[1].CreatedBy != "Carol" {
		t.Errorf("after a fetch: %+v", d.Items[1])
	}

	configure(t, s, url, `,"path":"catalog","history":false`)
	if _, d := documents(t, s); d.Items[0].CreatedAt != "" || d.Items[0].UpdatedBy != "" {
		t.Errorf("without history: %+v", d.Items[0])
	}
}
