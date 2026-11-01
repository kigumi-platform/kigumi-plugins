package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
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
	return "apiVersion: kigumi/v1\nkind: Role\nmetadata: {name: " + name + "}\nspec:\n  permissions: [a.b]\n"
}

func TestLoaderRecursiveAndExtensions(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "a.yaml"), roleDoc("one"))
	write(t, filepath.Join(dir, "sub", "deep", "b.yml"), roleDoc("two"))
	write(t, filepath.Join(dir, "notes.txt"), "not yaml: [")
	write(t, filepath.Join(dir, ".hidden", "c.yaml"), "garbage: [")
	l := newLoader(dir)
	if l.Current() != nil {
		t.Fatal("snapshot before load")
	}
	l.Reload()
	set := l.Current()
	if set == nil {
		t.Fatalf("no snapshot; problems %v", l.Problems())
	}
	if len(set.Roles) != 2 || set.Roles["one"] == nil || set.Roles["two"] == nil {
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
	l.Reload()
	first := l.Current()
	if first == nil {
		t.Fatal("no snapshot")
	}

	// Adding a new valid file and a bad file: whole reload is rejected.
	write(t, filepath.Join(dir, "b.yaml"), roleDoc("two"))
	write(t, filepath.Join(dir, "bad.yaml"), "apiVersion: kigumi/v1\nkind: Nope\nmetadata: {name: x}\nspec: {}\n")
	if !l.Reload() {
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
	l.Reload()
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
	l.Reload()
	if l.Current() != nil || len(l.Problems()) == 0 {
		t.Errorf("current=%v problems=%v", l.Current(), l.Problems())
	}
}

func TestLoaderCrossFileProblems(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "a.yaml"), roleDoc("dup"))
	write(t, filepath.Join(dir, "b.yaml"), roleDoc("dup"))
	write(t, filepath.Join(dir, "c.yaml"), "apiVersion: kigumi/v1\nkind: RoleBinding\nmetadata: {name: b}\nspec:\n  role: ghost\n  subjects: ['*']\n")
	l := newLoader(dir)
	l.Reload()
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
	if !l.Reload() {
		t.Error("first reload skipped")
	}
	first := l.Current()
	if l.Reload() {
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
	if !l.Reload() {
		t.Error("mtime change not detected")
	}
	if l.Current() == first {
		t.Error("snapshot not swapped")
	}
	// Removal is a change too.
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if !l.Reload() || len(l.Current().Roles) != 0 {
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
	l.Reload()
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
	l.Reload()
	probs := l.Problems()
	if l.Current() != nil || len(probs) != 1 || !strings.Contains(probs[0].Message, "directory not found") {
		t.Errorf("current=%v problems=%v", l.Current(), probs)
	}
	write(t, filepath.Join(dir, "a.yaml"), roleDoc("one"))
	l.Reload()
	if l.Current() == nil {
		t.Errorf("not loaded: %v", l.Problems())
	}
}

func TestLoaderRun(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "a.yaml"), roleDoc("one"))
	l := newLoader(dir)
	ticks := make(chan time.Time)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { l.Run(ctx, ticks); close(done) }()
	ticks <- time.Now()
	ticks <- time.Now() // unbuffered: first tick fully processed
	if l.Current() == nil {
		t.Error("tick did not load")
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
