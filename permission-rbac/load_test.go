package main

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func roleDoc(name string) string {
	return "apiVersion: rbac.kigumi/v1\nkind: Role\nmetadata: {name: " + name + "}\nspec:\n  permissions: [a.b]\n"
}

func TestLoaderRecursiveAndExtensions(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "a.yaml"), roleDoc("one"))
	write(t, filepath.Join(dir, "sub", "deep", "b.yml"), roleDoc("two"))
	write(t, filepath.Join(dir, "notes.txt"), "not yaml: [")
	write(t, filepath.Join(dir, ".hidden", "c.yaml"), roleDoc("three"))
	l := newLoader(dir)
	if l.Current() != nil {
		t.Fatal("snapshot before load")
	}
	l.Reload(context.Background())
	set := l.Current()
	if set == nil {
		t.Fatalf("no snapshot; problems %v", l.Problems())
	}
	if len(set.Roles) != 3 || set.Roles["one"] == nil || set.Roles["two"] == nil || set.Roles["three"] == nil {
		t.Errorf("roles = %v", set.Roles)
	}
	if set.Roles["two"].Source != "sub/deep/b.yml" {
		t.Errorf("source = %q", set.Roles["two"].Source)
	}
}

func TestLoaderBadFileKeepsPrevious(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "a.yaml"), roleDoc("one"))
	l := newLoader(dir)
	l.Reload(context.Background())
	first := l.Current()
	if first == nil {
		t.Fatal("no snapshot")
	}

	// Adding a new valid file and a bad file: whole reload is rejected.
	write(t, filepath.Join(dir, "b.yaml"), roleDoc("two"))
	write(t, filepath.Join(dir, "bad.yaml"), "apiVersion: rbac.kigumi/v1\nkind: Nope\nmetadata: {name: x}\nspec: {}\n")
	if !l.Reload(context.Background()) {
		t.Error("change not detected")
	}
	if l.Current() != first {
		t.Error("snapshot replaced despite problems")
	}
	probs := l.Problems()
	if len(probs) != 1 || probs[0].Source != "bad.yaml" || probs[0].Line != 2 {
		t.Errorf("problems = %v", probs)
	}

	// Fixing it (different size) applies both files and clears problems.
	write(t, filepath.Join(dir, "bad.yaml"), roleDoc("three"))
	l.Reload(context.Background())
	if l.Current() == first || len(l.Current().Roles) != 3 {
		t.Errorf("not reloaded: %v", l.Current())
	}
	if len(l.Problems()) != 0 {
		t.Errorf("problems = %v", l.Problems())
	}
}

func TestLoaderFirstLoadBadNeverReady(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "a.yaml"), "kind: [")
	l := newLoader(dir)
	l.Reload(context.Background())
	if l.Current() != nil || len(l.Problems()) == 0 {
		t.Errorf("current=%v problems=%v", l.Current(), l.Problems())
	}
}

func TestLoaderCrossFileProblems(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "a.yaml"), roleDoc("dup"))
	write(t, filepath.Join(dir, "b.yaml"), roleDoc("dup"))
	write(t, filepath.Join(dir, "c.yaml"), "apiVersion: rbac.kigumi/v1\nkind: RoleBinding\nmetadata: {name: b}\nspec:\n  role: ghost\n  subjects: ['*']\n")
	l := newLoader(dir)
	l.Reload(context.Background())
	if l.Current() != nil {
		t.Fatal("loaded")
	}
	probs := l.Problems()
	if len(probs) != 2 || probs[0].Source != "b.yaml" || probs[1].Source != "c.yaml" {
		t.Errorf("problems = %v", probs)
	}
}

func TestLoaderUnchangedSkipsReload(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "a.yaml"), roleDoc("one"))
	l := newLoader(dir)
	if !l.Reload(context.Background()) {
		t.Error("first reload skipped")
	}
	first := l.Current()
	if l.Reload(context.Background()) {
		t.Error("unchanged dir reloaded")
	}
	if l.Current() != first {
		t.Error("snapshot changed")
	}
	// Same size, new mtime triggers a reload.
	p := filepath.Join(dir, "a.yaml")
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(p, later, later); err != nil {
		t.Fatal(err)
	}
	if !l.Reload(context.Background()) {
		t.Error("mtime change not detected")
	}
	if l.Current() == first {
		t.Error("snapshot not swapped")
	}
	// Removal is a change too.
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if !l.Reload(context.Background()) || len(l.Current().Roles) != 0 {
		t.Error("removal not applied")
	}
}

func TestLoaderSymlinks(t *testing.T) {
	outside := t.TempDir()
	write(t, filepath.Join(outside, "secret.yaml"), roleDoc("outside"))
	write(t, filepath.Join(outside, "nested", "n.yaml"), roleDoc("nested"))
	dir := t.TempDir()
	write(t, filepath.Join(dir, "ok.yaml"), roleDoc("inside"))
	write(t, filepath.Join(dir, "real", "r.yaml"), roleDoc("real"))
	for link, target := range map[string]string{
		"file.yaml":    filepath.Join(outside, "secret.yaml"),
		"dirlink":      filepath.Join(outside, "nested"),
		"inner.yaml":   filepath.Join(dir, "ok.yaml"), // symlinks inside dir are skipped too
		"dangling.yml": filepath.Join(outside, "missing.yaml"),
	} {
		if err := os.Symlink(target, filepath.Join(dir, link)); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	}
	l := newLoader(dir)
	l.Reload(context.Background())
	set := l.Current()
	if set == nil {
		t.Fatalf("no snapshot: %v", l.Problems())
	}
	if len(set.Roles) != 2 || set.Roles["inside"] == nil || set.Roles["real"] == nil {
		var names []string
		for n := range set.Roles {
			names = append(names, n)
		}
		t.Errorf("roles = %s", strings.Join(names, ","))
	}
}

func TestLoaderMissingDirThenCreated(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "later")
	l := newLoader(dir)
	l.Reload(context.Background())
	probs := l.Problems()
	if l.Current() != nil || len(probs) != 1 || !strings.Contains(probs[0].Message, "directory not found") {
		t.Errorf("current=%v problems=%v", l.Current(), probs)
	}
	write(t, filepath.Join(dir, "a.yaml"), roleDoc("one"))
	l.Reload(context.Background())
	if l.Current() == nil {
		t.Errorf("not loaded: %v", l.Problems())
	}
}

func TestLoaderRun(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "a.yaml"), roleDoc("one"))
	l := newLoader(dir)
	ticks, kick := make(chan time.Time), make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { l.Run(ctx, ticks, kick); close(done) }()
	ticks <- time.Now()
	ticks <- time.Now() // unbuffered: first tick fully processed
	if l.Current() == nil {
		t.Error("tick did not load")
	}
	before := l.Current()
	write(t, filepath.Join(dir, "a.yaml"), roleDoc("two"))
	kick <- struct{}{}
	kick <- struct{}{} // unbuffered: first kick fully processed
	if l.Current() == before {
		t.Error("kick did not load")
	}
	cancel()
	<-done
}

func TestParseConfig(t *testing.T) {
	tests := []struct {
		name, in string
		wantErr  string
		check    func(*config) bool
	}{
		{"minimal", `{"sources":[{"files":{"dir":"policies"}}]}`, "", func(c *config) bool {
			return len(c.Dirs) == 1 && c.Dirs[0] == "policies" && c.PollInterval == 10*time.Second && c.AllowedGrantPermissions != nil && len(c.AllowedGrantPermissions) == 0
		}},
		{"full", `{"sources":[{"files":{"dir":"a"}},{"files":{"dir":"b"}}],"pollInterval":"2s","resourceGrants":{"allowedPermissions":["catalog.entity.*"]}}`, "", func(c *config) bool {
			return len(c.Dirs) == 2 && c.PollInterval == 2*time.Second && len(c.AllowedGrantPermissions) == 1
		}},
		{"no sources", `{}`, "at least one", nil},
		{"empty sources", `{"sources":[]}`, "at least one", nil},
		{"no dir", `{"sources":[{"files":{}}]}`, "files.dir", nil},
		{"unknown source type", `{"sources":[{"ftp":{}}]}`, "invalid config", nil},
		{"poll too small", `{"sources":[{"files":{"dir":"a"}}],"pollInterval":"500ms"}`, "pollInterval", nil},
		{"poll garbage", `{"sources":[{"files":{"dir":"a"}}],"pollInterval":"soon"}`, "pollInterval", nil},
		{"bad grant pattern", `{"sources":[{"files":{"dir":"a"}}],"resourceGrants":{"allowedPermissions":["a..b"]}}`, "invalid pattern", nil},
		{"unknown field", `{"sources":[{"files":{"dir":"a"}}],"x":1}`, "invalid config", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, err := parseConfig([]byte(tt.in))
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil || !tt.check(c) {
				t.Fatalf("err=%v cfg=%+v", err, c)
			}
		})
	}
}

func TestLoaderSymlinkedRoot(t *testing.T) {
	real := t.TempDir()
	write(t, filepath.Join(real, "a.yaml"), roleDoc("one"))
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	l := newLoader(link)
	l.Reload(context.Background())
	if set := l.Current(); set == nil || set.Roles["one"] == nil {
		t.Errorf("symlinked root not loaded: %v", l.Problems())
	}
}

func TestLoaderTwoDirsMerged(t *testing.T) {
	d1, d2 := t.TempDir(), t.TempDir()
	write(t, filepath.Join(d1, "a.yaml"), roleDoc("one"))
	write(t, filepath.Join(d2, "a.yaml"), roleDoc("two"))
	write(t, filepath.Join(d2, "b.yaml"), "apiVersion: rbac.kigumi/v1\nkind: RoleBinding\nmetadata: {name: b}\nspec:\n  role: one\n  subjects: ['*']\n")
	l := newLoader(d1, d2)
	l.Reload(context.Background())
	set := l.Current()
	if set == nil {
		t.Fatalf("no snapshot: %v", l.Problems())
	}
	if len(set.Roles) != 2 || len(set.Bindings) != 1 {
		t.Errorf("roles=%d bindings=%d", len(set.Roles), len(set.Bindings))
	}
}

func TestLoaderDuplicateAcrossDirs(t *testing.T) {
	d1, d2 := t.TempDir(), t.TempDir()
	write(t, filepath.Join(d1, "a.yaml"), roleDoc("dup"))
	write(t, filepath.Join(d2, "a.yaml"), roleDoc("dup"))
	l := newLoader(d1, d2)
	l.Reload(context.Background())
	probs := l.Problems()
	if l.Current() != nil || len(probs) != 1 || !strings.Contains(probs[0].Message, "dup") {
		t.Errorf("current=%v problems=%v", l.Current(), probs)
	}
	if !strings.HasPrefix(probs[0].Source, d2) {
		t.Errorf("source = %q, want prefixed with %s", probs[0].Source, d2)
	}
}

func TestLoaderConcurrentReaders(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "a.yaml"), roleDoc("one"))
	l := newLoader(dir)
	l.Reload(context.Background())
	var wg sync.WaitGroup
	stop := make(chan struct{})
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
				// A good set never comes with problems in the same snapshot.
				s := l.load()
				if s.set != nil && s.loadedAt.IsZero() {
					t.Error("set without loadedAt")
				}
				l.Current()
				l.Problems()
				l.LoadedAt()
			}
		}()
	}
	for i := 0; i < 50; i++ {
		write(t, filepath.Join(dir, "b.yaml"), roleDoc(fmt.Sprintf("r%d", i)))
		if i%2 == 0 {
			write(t, filepath.Join(dir, "c.yaml"), "kind: [")
		} else {
			os.Remove(filepath.Join(dir, "c.yaml"))
		}
		later := time.Now().Add(time.Duration(i+1) * time.Minute)
		os.Chtimes(filepath.Join(dir, "b.yaml"), later, later)
		l.Reload(context.Background())
	}
	close(stop)
	wg.Wait()
}

func TestLoaderLoadedAt(t *testing.T) {
	dir := t.TempDir()
	l := newLoader(dir)
	if !l.LoadedAt().IsZero() {
		t.Error("loadedAt before load")
	}
	write(t, filepath.Join(dir, "a.yaml"), "kind: [")
	l.Reload(context.Background())
	if !l.LoadedAt().IsZero() {
		t.Error("loadedAt after failed load")
	}
	write(t, filepath.Join(dir, "a.yaml"), roleDoc("one"))
	l.Reload(context.Background())
	if l.LoadedAt().IsZero() {
		t.Error("loadedAt not set")
	}
}

func TestLoaderSwappedForSymlink(t *testing.T) {
	outside := t.TempDir()
	write(t, filepath.Join(outside, "secret.yaml"), roleDoc("outside"))
	dir := t.TempDir()
	p := filepath.Join(dir, "a.yaml")
	write(t, p, roleDoc("one"))
	beforeRead = func(path string) {
		os.Remove(path)
		os.Symlink(filepath.Join(outside, "secret.yaml"), path)
	}
	defer func() { beforeRead = nil }()
	l := newLoader(dir)
	l.Reload(context.Background())
	probs := l.Problems()
	if l.Current() != nil || len(probs) != 1 || probs[0].Message != "not a regular file" {
		t.Errorf("current=%v problems=%v", l.Current(), probs)
	}
}

func TestLoaderFileTooLarge(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "big.yaml"), "# "+strings.Repeat("x", maxFileSize)+"\n"+roleDoc("one"))
	l := newLoader(dir)
	l.Reload(context.Background())
	probs := l.Problems()
	if l.Current() != nil || len(probs) != 1 || probs[0].Message != "file too large" {
		t.Errorf("current=%v problems=%v", l.Current(), probs)
	}
}

func TestReloadLogsEveryProblem(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(old)

	dir := t.TempDir()
	write(t, dir+"/bad.yaml", "apiVersion: nope\nkind: Role\n")
	l := newLoader(dir)
	l.Reload(context.Background())
	probs := l.Problems()
	if len(probs) == 0 {
		t.Fatal("no problems")
	}
	out := buf.String()
	for _, p := range probs {
		if !strings.Contains(out, "level=WARN") || !strings.Contains(out, "source="+p.Source) ||
			!strings.Contains(out, "line="+strconv.Itoa(p.Line)) || !strings.Contains(out, strconv.Quote(p.Message)) {
			t.Errorf("problem %+v not logged in:\n%s", p, out)
		}
	}
}

func TestViewIsOneSnapshot(t *testing.T) {
	dir := t.TempDir()
	write(t, dir+"/p.yaml", "apiVersion: nope\nkind: Role\n")
	l := newLoader(dir)
	l.Reload(context.Background())
	v := l.View()
	if v.set != nil || len(v.problems) == 0 || !v.loadedAt.IsZero() {
		t.Errorf("view before a good load: %+v", v)
	}
}
