package main

import (
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
)

const testToken = "test-token"

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	maxFileBytes = 1000
	os.Exit(contracts.Main(m))
}

// forge is a git server over HTTPS: bare repositories under root, served by
// git http-backend. Repositories under private/ need the token.
type forge struct {
	t    *testing.T
	root string
	srv  *httptest.Server
	host string
	ca   string // the server's certificate, for git to trust

	mu   sync.Mutex
	auth map[string][]string // Authorization headers seen, by repository
}

func newForge(t *testing.T) *forge {
	t.Helper()
	execPath, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Skip("git not found")
	}
	f := &forge{t: t, root: t.TempDir(), auth: map[string][]string{}}
	backend := &cgi.Handler{
		Path: filepath.Join(strings.TrimSpace(string(execPath)), "git-http-backend"),
		Env:  []string{"GIT_PROJECT_ROOT=" + f.root, "GIT_HTTP_EXPORT_ALL=1"},
	}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		repo, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), ".git")
		f.mu.Lock()
		if a := r.Header.Get("Authorization"); a != "" {
			f.auth[repo] = append(f.auth[repo], a)
		}
		f.mu.Unlock()
		if strings.HasPrefix(repo, "private/") {
			if _, pw, ok := r.BasicAuth(); !ok || pw != "s3cret" {
				w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
		}
		backend.ServeHTTP(w, r)
	}))
	t.Cleanup(f.srv.Close)
	u, _ := url.Parse(f.srv.URL)
	f.host = u.Host
	f.ca = filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(f.ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: f.srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	return f
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// repo makes the repository name (such as org/docs) with files on main,
// and returns a function that commits more files to it.
func (f *forge) repo(name string, files map[string]string) func(map[string]string) {
	f.t.Helper()
	work := f.t.TempDir()
	git(f.t, work, "init", "-q", "-b", "main")
	commit := func(files map[string]string) {
		for p, body := range files {
			full := filepath.Join(work, filepath.FromSlash(p))
			os.MkdirAll(filepath.Dir(full), 0o755)
			if target, ok := strings.CutPrefix(body, "symlink:"); ok {
				os.Remove(full)
				if err := os.Symlink(target, full); err != nil {
					f.t.Fatal(err)
				}
				continue
			}
			if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
				f.t.Fatal(err)
			}
		}
		git(f.t, work, "add", "-A")
		git(f.t, work, "commit", "-q", "-m", "update")
		git(f.t, work, "push", "-q", "--force", filepath.Join(f.root, name+".git"), "main")
	}
	bare := filepath.Join(f.root, name+".git")
	os.MkdirAll(filepath.Dir(bare), 0o755)
	git(f.t, f.root, "init", "-q", "--bare", "-b", "main", bare)
	git(f.t, bare, "config", "uploadpack.allowFilter", "true")
	commit(files)
	return commit
}

func (f *forge) source(repo, folder string) string {
	s := "git:" + f.srv.URL + "/" + repo + ".git"
	if folder != "" {
		s += "#" + folder
	}
	return s
}

func newTestServer(t *testing.T, f *forge, cfg string) *server {
	t.Helper()
	s := newServer(testToken, t.TempDir())
	s.git.env = append(s.git.env, "GIT_SSL_CAINFO="+f.ca)
	if err := s.applyConfig([]byte(cfg)); err != nil {
		t.Fatal(err)
	}
	return s
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func call(s http.Handler, path string, hdr ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", path, nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	contracts.Handler(s).ServeHTTP(rec, req)
	return rec
}

type treeAnswer struct {
	Revision string
	Files    []struct {
		Path string
		Size int64
	}
}

func tree(t *testing.T, s *server, source string) (int, []string, string) {
	t.Helper()
	rec := call(s, "/_kigumi/cap/docs-source.v1/tree?source="+url.QueryEscape(source))
	if rec.Code != http.StatusOK {
		return rec.Code, nil, rec.Body.String()
	}
	var a treeAnswer
	json.Unmarshal(rec.Body.Bytes(), &a)
	var paths []string
	for _, f := range a.Files {
		paths = append(paths, f.Path)
	}
	return rec.Code, paths, a.Revision
}

func file(s *server, source, path string, hdr ...string) *httptest.ResponseRecorder {
	return call(s, "/_kigumi/cap/docs-source.v1/file?source="+url.QueryEscape(source)+"&path="+url.QueryEscape(path), hdr...)
}

var docsFiles = map[string]string{
	"README.md":            "# Repo\n",
	"site/README.md":       "# Site\n",
	"site/guide/start.md":  "# Start\n",
	"site/diagram.png":     "png",
	"site/notes.txt":       "not included",
	"site/.env":            "SECRET=1",
	"site/.hidden/page.md": "# Hidden\n",
	"site/drafts/wip.md":   "# WIP\n",
	"site/big.md":          strings.Repeat("x", 2000), // over the test's 1000-byte limit
	"site/link.md":         "symlink:../README.md",
	"site/mkdocs.yml":      "nav: []\n",
}

func TestTreeAndFiles(t *testing.T) {
	f := newForge(t)
	f.repo("org/docs", docsFiles)
	s := newTestServer(t, f, `{"allowed": [{"host": `+jsonString(f.host)+`, "exclude": ["site/drafts/**"]}]}`)
	src := f.source("org/docs", "site")

	code, paths, rev := tree(t, s, src)
	if code != http.StatusOK {
		t.Fatalf("tree: %d %s", code, rev)
	}
	if got, want := strings.Join(paths, " "), "README.md diagram.png guide/start.md mkdocs.yml"; got != want {
		t.Fatalf("tree = %q, want %q", got, want)
	}
	if _, all, _ := tree(t, s, f.source("org/docs", "")); len(all) != 5 || all[0] != "README.md" {
		t.Fatalf("whole repository: %v", all)
	}

	rec := file(s, src, "guide/start.md")
	if rec.Code != http.StatusOK || rec.Body.String() != "# Start\n" || rec.Header().Get("Content-Type") != "text/markdown; charset=utf-8" {
		t.Fatalf("file: %d %q %q", rec.Code, rec.Body, rec.Header().Get("Content-Type"))
	}
	if r := file(s, src, "guide/start.md", "If-None-Match", rec.Header().Get("ETag")); r.Code != http.StatusNotModified {
		t.Fatalf("unchanged file: %d", r.Code)
	}
	rec = call(s, "/_kigumi/cap/docs-source.v1/tree?source="+url.QueryEscape(src), "If-None-Match", `"`+rev+`"`)
	if rec.Code != http.StatusNotModified {
		t.Fatalf("unchanged tree: %d", rec.Code)
	}
	for _, tc := range []struct {
		path string
		code int
	}{
		{"notes.txt", 404}, {"drafts/wip.md", 404}, {"big.md", 404}, {"link.md", 404}, {"missing.md", 404}, {"guide", 404},
		{".env", 400}, {".hidden/page.md", 400}, {"../README.md", 400}, {"/etc/passwd", 400}, {"", 400},
	} {
		if rec := file(s, src, tc.path); rec.Code != tc.code {
			t.Errorf("%q: %d, want %d", tc.path, rec.Code, tc.code)
		}
	}
}

func TestSources(t *testing.T) {
	f := newForge(t)
	f.repo("org/docs", docsFiles)
	f.repo("other/docs", docsFiles)
	git(t, filepath.Join(f.root, "org/docs.git"), "branch", "v1", "main")
	s := newTestServer(t, f, `{"allowed": [{"host": `+jsonString(f.host)+`, "repos": ["org/*"]}, {"host": "*"}]}`)
	for _, tc := range []struct {
		source string
		code   int
	}{
		{f.source("org/docs", "site"), 200},
		{"git:" + f.srv.URL + "/org/docs?ref=v1#site", 200}, // without .git, at a branch
		{"git:" + f.srv.URL + "/org/docs.git?ref=nope", 404},
		{f.source("org/missing", ""), 404},
		{f.source("org/docs", "nope"), 404},
		{f.source("org/docs", "README.md"), 404},
		{f.source("other/docs", ""), 403},             // only the wildcard rule matches, and the host is private
		{"git:https://example.com/org/docs.git", 403}, // public, but example.com does not resolve here or is allowed by *: the rule decides
		{"fs:handbook", 400},
		{"git:file:///etc", 400},
		{"git:http://" + f.host + "/org/docs.git", 403}, // http needs allowHttp
		{"git:https://user:pw@" + f.host + "/org/docs.git", 400},
		{"git:" + f.srv.URL + "/org/docs.git?x=1", 400},
		{"git:" + f.srv.URL + "/org/docs.git#../x", 400},
		{"git:" + f.srv.URL + "/org/../etc", 400},
		{"git:" + f.srv.URL + "/org/docs.git?ref=--upload-pack=x", 400},
	} {
		code, _, body := tree(t, s, tc.source)
		if tc.source == "git:https://example.com/org/docs.git" {
			if code == 200 {
				t.Errorf("%s: 200", tc.source)
			}
			continue
		}
		if code != tc.code {
			t.Errorf("%s: %d, want %d (%s)", tc.source, code, tc.code, body)
		}
	}
}

func TestUpdates(t *testing.T) {
	f := newForge(t)
	commit := f.repo("org/docs", docsFiles)
	s := newTestServer(t, f, `{"allowed": [{"host": `+jsonString(f.host)+`}]}`)
	src := f.source("org/docs", "site")
	_, before, rev := tree(t, s, src)
	commit(map[string]string{"site/new.md": "# New\n"})
	if _, again, _ := tree(t, s, src); len(again) != len(before) {
		t.Fatalf("fetched again within the interval")
	}
	s.config().Interval = 0
	_, after, rev2 := tree(t, s, src)
	if len(after) != len(before)+1 || rev2 == rev {
		t.Fatalf("after a commit: %v (%s → %s)", after, rev, rev2)
	}
	if rec := file(s, src, "new.md"); rec.Body.String() != "# New\n" {
		t.Fatalf("new.md: %d %q", rec.Code, rec.Body)
	}
	if c := synced(t, s); c.Status != health.True {
		t.Errorf("fetched: %+v", c)
	}
	// A failed fetch keeps serving what was fetched.
	os.RemoveAll(filepath.Join(f.root, "org/docs.git"))
	if code, again, _ := tree(t, s, src); code != 200 || len(again) != len(after) {
		t.Fatalf("after the repository went away: %d %v", code, again)
	}
	// Gone is its document's to fix, not the admins'.
	if c := synced(t, s); c.Status != health.True {
		t.Errorf("gone repository counted: %+v", c)
	}
	// The forge away is theirs, and the plugin stays ready.
	f.srv.Close()
	tree(t, s, f.source("org/other", ""))
	if c := synced(t, s); c.Status != health.False || c.Reason != "FetchFailed" {
		t.Errorf("forge away: %+v", c)
	}
}

// synced is s's RepositoriesSynced condition; s stays ready whatever it is.
func synced(t *testing.T, s *server) health.Condition {
	t.Helper()
	rec := call(s, "/_kigumi/health")
	var a health.Answer
	json.Unmarshal(rec.Body.Bytes(), &a)
	if rec.Code != http.StatusOK {
		t.Errorf("health %d %s", rec.Code, rec.Body)
	}
	for _, c := range a.Conditions {
		if c.Type == "RepositoriesSynced" {
			return c
		}
	}
	t.Fatalf("no RepositoriesSynced: %+v", a)
	return health.Condition{}
}

func TestCredentials(t *testing.T) {
	f := newForge(t)
	f.repo("private/docs", docsFiles)
	f.repo("org/docs", docsFiles)
	token := filepath.Join(t.TempDir(), "token")
	os.WriteFile(token, []byte("s3cret\n"), 0o600)
	host := jsonString(f.host)
	s := newTestServer(t, f, `{"allowed": [
		{"host": `+host+`, "repos": ["private/*"], "credentials": {"tokenFile": `+jsonString(token)+`}},
		{"host": `+host+`}]}`)
	if code, files, body := tree(t, s, f.source("private/docs", "site")); code != 200 || len(files) != 5 {
		t.Fatalf("private repository with the token: %d %v %s", code, files, body)
	}
	if code, _, _ := tree(t, s, f.source("org/docs", "site")); code != 200 {
		t.Fatalf("public repository: %d", code)
	}
	f.mu.Lock()
	leaked := f.auth["org/docs"]
	f.mu.Unlock()
	if len(leaked) > 0 {
		t.Fatalf("the token went to a repository its rule does not name: %v", leaked)
	}

	// Without a rule with credentials, a private repository cannot be read,
	// whatever git's own setup on the host would send.
	s = newTestServer(t, f, `{"allowed": [{"host": `+host+`}]}`)
	if code, _, _ := tree(t, s, f.source("private/docs", "site")); code != 404 {
		t.Fatalf("private repository without the token: %d", code)
	}
}

func TestTreeEditURL(t *testing.T) {
	f := newForge(t)
	push := f.repo("org/docs", docsFiles)
	git(t, filepath.Join(f.root, "org/docs.git"), "branch", "release/1", "main")
	editURL := func(s *server, source string) (string, string) {
		t.Helper()
		rec := call(s, "/_kigumi/cap/docs-source.v1/tree?source="+url.QueryEscape(source))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", source, rec.Code, rec.Body)
		}
		var out struct {
			EditURL *string `json:"editUrl"`
		}
		json.Unmarshal(rec.Body.Bytes(), &out)
		if out.EditURL == nil {
			return "<none>", rec.Header().Get("ETag")
		}
		return *out.EditURL, rec.Header().Get("ETag")
	}
	rule := `{"allowed": [{"host": ` + jsonString(f.host) + `%s}]}`
	plain := newTestServer(t, f, fmt.Sprintf(rule, ""))
	got, plainETag := editURL(plain, f.source("org/docs", "site"))
	if got != "<none>" {
		t.Fatalf("no editUrl configured: %s", got)
	}
	s := newTestServer(t, f, fmt.Sprintf(rule, `, "editUrl": "https://git.example.com/{repo}/edit/{ref}/{path}"`))
	got, etag := editURL(s, f.source("org/docs", "site"))
	if got != "https://git.example.com/org/docs/edit/main/site/{path}" {
		t.Fatalf("default branch: %s", got)
	}
	if etag == plainETag {
		t.Fatal("ETag did not change with the editUrl")
	}
	// Still known after a fetch moves the clone to a new commit, and after a
	// clone with a detached HEAD, as older versions left them, is made again.
	push(map[string]string{"site/new.md": "# New\n"})
	for _, detach := range []bool{false, true} {
		s.repos.mu.Lock()
		for _, c := range s.repos.all {
			if detach {
				git(t, c.dir, "update-ref", "--no-deref", "HEAD", git(t, c.dir, "rev-parse", "HEAD"))
			}
			c.fetchedAt = time.Time{}
		}
		s.repos.mu.Unlock()
		if got, _ := editURL(s, f.source("org/docs", "site")); got != "https://git.example.com/org/docs/edit/main/site/{path}" {
			t.Fatalf("detach %v: %s", detach, got)
		}
	}
	if got, _ := editURL(s, f.source("org/docs", "")); got != "https://git.example.com/org/docs/edit/main/{path}" {
		t.Fatalf("whole repository: %s", got)
	}
	if got, _ := editURL(s, "git:"+f.srv.URL+"/org/docs.git?ref=release/1#site"); got != "https://git.example.com/org/docs/edit/release/1/site/{path}" {
		t.Fatalf("ref: %s", got)
	}
}

func TestConfig(t *testing.T) {
	token := filepath.Join(t.TempDir(), "token")
	os.WriteFile(token, []byte("x"), 0o600)
	for _, tc := range []struct {
		cfg string
		ok  bool
	}{
		{`{"allowed": [{"host": "github.com"}]}`, true},
		{`{"allowed": [{"host": "*.example.com", "repos": ["docs/**"], "exclude": ["drafts/**"]}, {"host": "*"}], "include": ["**/*.md"], "exclude": [], "interval": "30s"}`, true},
		{`{"allowed": [{"host": "git.example.com:8443", "credentials": {"username": "oauth2", "tokenFile": ` + jsonString(token) + `}}]}`, true},
		{`{"allowed": [{"host": "git.local", "allowHttp": true}]}`, true},
		{`{}`, false},
		{`{"allowed": []}`, false},
		{`{"allowed": [{"host": "GitHub.com/x"}]}`, false},
		{`{"allowed": [{"host": "*github.com"}]}`, false},
		{`{"allowed": [{"host": "git.local", "allowHttp": true, "credentials": {"tokenFile": ` + jsonString(token) + `}}]}`, false},
		{`{"allowed": [{"host": "github.com", "credentials": {"tokenFile": "relative"}}]}`, false},
		{`{"allowed": [{"host": "github.com", "credentials": {"tokenFile": "/nonexistent/token"}}]}`, false},
		{`{"allowed": [{"host": "github.com"}], "interval": "1s"}`, false},
		{`{"allowed": [{"host": "github.com"}], "include": []}`, false},
		{`{"allowed": [{"host": "github.com", "other": 1}]}`, false},
		{`{"allowed": [{"host": "github.com", "editUrl": "https://github.com/{repo}/edit/{ref}/{path}"}]}`, true},
		{`{"allowed": [{"host": "github.com", "editUrl": "https://github.com/{repo}/edit/{branch}/{path}"}]}`, false},
		{`{"allowed": [{"host": "github.com", "editUrl": "https://github.com/{repo}/edit/main/"}]}`, false},
		{`{"allowed": [{"host": "github.com", "editUrl": "javascript:x//{path}"}]}`, false},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("PUT", "/_kigumi/config", strings.NewReader(tc.cfg))
		req.Header.Set("Authorization", "Bearer "+testToken)
		contracts.Handler(newServer(testToken, t.TempDir())).ServeHTTP(rec, req)
		if (rec.Code == http.StatusNoContent) != tc.ok {
			t.Errorf("%s: %d %s", tc.cfg, rec.Code, rec.Body)
		}
	}
}

func TestProtocol(t *testing.T) {
	s := newServer(testToken, t.TempDir())
	if rec := call(s, "/_kigumi/health"); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("health before config: %d", rec.Code)
	}
	if rec := call(s, "/_kigumi/cap/docs-source.v1/tree?source=git:https://github.com/x/y"); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("tree before config: %d", rec.Code)
	}
	if rec := call(s, "/_kigumi/cap/docs-source.v1/info"); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"git"`) {
		t.Fatalf("info: %d %s", rec.Code, rec.Body)
	}
	s.applyConfig([]byte(`{"allowed": [{"host": "github.com"}]}`))
	if rec := call(s, "/_kigumi/health"); rec.Code != http.StatusOK {
		t.Fatalf("health: %d", rec.Code)
	}
	req := httptest.NewRequest("GET", "/_kigumi/manifest", nil)
	rec := httptest.NewRecorder()
	contracts.Handler(s).ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("no token: %d", rec.Code)
	}
	if rec := call(s, "/_kigumi/manifest"); rec.Code != 200 {
		t.Fatalf("manifest: %d", rec.Code)
	}
}

// TestHostSetup checks that git's setup on the host, which may hold
// credentials for anything, is not used: a catalog author must not be able
// to publish a private repository the host can read.
func TestHostSetup(t *testing.T) {
	f := newForge(t)
	f.repo("private/docs", docsFiles)
	home := t.TempDir()
	global := filepath.Join(home, "gitconfig")
	os.WriteFile(global, []byte("[credential]\n\thelper = store\n"), 0o600)
	os.WriteFile(filepath.Join(home, ".git-credentials"), []byte("https://x:s3cret@"+f.host+"\n"), 0o600)
	os.WriteFile(filepath.Join(home, ".netrc"), []byte("machine 127.0.0.1 login x password s3cret\n"), 0o600)
	t.Setenv("HOME", home)
	t.Setenv("GIT_CONFIG_GLOBAL", global)
	s := newTestServer(t, f, `{"allowed": [{"host": `+jsonString(f.host)+`}]}`)
	if code, _, body := tree(t, s, f.source("private/docs", "")); code != 404 {
		t.Fatalf("private repository with the host's credentials: %d %s", code, body)
	}
}
