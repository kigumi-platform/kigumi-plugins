package sdk

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// TestPluginsRunInContainers: every plugin can run from its image as an
// external plugin: -probe answers the image's health check with the
// plugin's own token (listener.Probe), so neither curl nor the token is in
// a probe's spec, and the token may come from a mounted secret file
// (envfile, KIGUMI_TOKEN_FILE). A plugin whose main hands over to an SDK
// package's Main (as audit sinks do to auditsink.Main) passes the
// environment through envfile, and that package's Main is checked.
func TestPluginsRunInContainers(t *testing.T) {
	mains, err := filepath.Glob("../../*/main.go")
	if err != nil || len(mains) == 0 {
		t.Fatalf("no plugins' main.go: %v", err)
	}
	probeFlag := regexp.MustCompile(`flags\.Bool\("probe", false,`)
	probe := regexp.MustCompile(`listener\.Probe\(addr, getenv\("KIGUMI_TOKEN"\), stderr\)`)
	token := regexp.MustCompile(`realMain\(os\.Args\[1:\], envfile\.Getenv\(os\.Getenv\),`)
	usage := regexp.MustCompile(`--probe\s`)
	for _, m := range mains {
		b, err := os.ReadFile(m)
		if err != nil {
			t.Fatal(err)
		}
		if pkg := delegatesTo(b); pkg != "" {
			if !regexp.MustCompile(pkg + `\.Main\(plugin, os\.Args\[1:\], envfile\.Getenv\(os\.Getenv\),`).Match(b) {
				t.Errorf("%s: main does not hand %s.Main its environment through envfile.Getenv, so KIGUMI_TOKEN_FILE is ignored", m, pkg)
			}
			m = filepath.Join(pkg, pkg+".go")
			if b, err = os.ReadFile(m); err != nil {
				t.Fatal(err)
			}
			token = regexp.MustCompile(``)
		}
		if !probeFlag.Match(b) || !probe.Match(b) {
			t.Errorf("%s: no -probe flag calling listener.Probe(addr, getenv(\"KIGUMI_TOKEN\"), stderr)", m)
		}
		if !usage.Match(b) {
			t.Errorf("%s: usage does not list --probe", m)
		}
		if !token.Match(b) {
			t.Errorf("%s: main does not read its environment through envfile.Getenv, so KIGUMI_TOKEN_FILE is ignored", m)
		}
	}
}

// delegatesTo is the SDK package whose Main a plugin's main.go hands over
// to, or "".
func delegatesTo(main []byte) string {
	if m := regexp.MustCompile(`\bos\.Exit\((auditsink)\.Main\(`).FindSubmatch(main); m != nil {
		return string(m[1])
	}
	return ""
}
