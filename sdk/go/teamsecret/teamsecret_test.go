package teamsecret

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestPerTeam checks that each group reads its own folder only.
func TestPerTeam(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "default", "dev"), 0o700)
	os.WriteFile(filepath.Join(dir, "default", "dev", "hook"), []byte("s3cret\n"), 0o600)
	os.WriteFile(filepath.Join(dir, "hook"), []byte("flat"), 0o600)

	if v, err := Read(dir, "group:default/dev", "hook"); err != nil || v != "s3cret" {
		t.Fatalf("dev's: %q %v", v, err)
	}
	if _, err := Read(dir, "group:default/ops", "hook"); err == nil || strings.Contains(err.Error(), "s3cret") {
		t.Fatalf("ops reads dev's: %v", err)
	}
	if ok, _ := Exists(dir, "group:default/dev", "hook"); !ok {
		t.Fatal("exists")
	}
	for _, bad := range [][2]string{
		{"user:default/bob", "hook"}, {"group:default/..", "hook"}, {"group:../x", "hook"},
		{"group:default/dev", "../ops/hook"}, {"group:default/dev", ".."}, {"dev", "hook"},
	} {
		if _, err := Path(dir, bad[0], bad[1]); err == nil {
			t.Errorf("Path(%q, %q) allowed", bad[0], bad[1])
		}
	}
	if _, err := Path("", "group:default/dev", "hook"); err != ErrNoDir {
		t.Fatal("no dir")
	}
}
