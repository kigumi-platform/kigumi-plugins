package sdk

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestPluginVersions: every plugin tells the version it was built as
// (buildinfo), never one written by hand, which nobody would change: the
// Status page would show the same version for every release, and could not
// warn of replicas that run different ones.
func TestPluginVersions(t *testing.T) {
	mains, err := filepath.Glob("../../*/main.go")
	if err != nil || len(mains) == 0 {
		t.Fatalf("no plugins' main.go: %v", err)
	}
	told := regexp.MustCompile(`(?:"version"|\bVersion):\s+buildinfo\.Version\(\)`)
	byHand := regexp.MustCompile(`(?:pluginVersion|"version"|\bVersion:)"?\s*(?::|=|:=)?\s*"v?\d+\.\d+\.\d+`)
	for _, m := range mains {
		dir := filepath.Dir(m)
		files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
		found := false
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			found = found || told.Match(b)
			if s := byHand.Find(b); s != nil {
				t.Errorf("%s: %s is written by hand; use buildinfo.Version()", f, s)
			}
		}
		if !found {
			t.Errorf("%s: its manifest's version is not buildinfo.Version()", dir)
		}
	}
}

// TestImageVersion: the flag the Dockerfile sets the version with works.
// Go ignores one that names no variable, without an error.
func TestImageVersion(t *testing.T) {
	b, err := os.ReadFile("../../Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	builds := regexp.MustCompile(`go build -trimpath [^\n]*-o /(?:tmp/native|out/plugin)[^\n]*`).FindAllString(string(b), -1)
	flag := regexp.MustCompile(`-X [^ "]*buildinfo\.version=\$VERSION`)
	if len(builds) != 4 {
		t.Fatalf("the Dockerfile builds plugins %d times, want 4: one plugin and the bundle, each for its manifest and for the image", len(builds))
	}
	for _, l := range builds {
		if !flag.MatchString(l) {
			t.Errorf("Dockerfile: no version in %s", l)
		}
	}
	bin := filepath.Join(t.TempDir(), "plugin")
	cmd := exec.Command("go", "build", "-ldflags", strings.Replace(flag.FindString(string(b)), "$VERSION", "1.2.3-test", 1), "-o", bin, ".")
	cmd.Dir = "../../picker-static"
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	out, err := exec.Command(bin, "--manifest").Output()
	if err != nil || !regexp.MustCompile(`"?version"?: *"?v1\.2\.3-test`).Match(out) {
		t.Errorf("the manifest has another version: %v\n%s", err, out)
	}
}
