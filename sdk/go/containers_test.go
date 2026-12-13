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
// (envfile, KIGUMI_TOKEN_FILE).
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
