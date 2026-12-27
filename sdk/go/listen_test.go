package sdk

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestPluginsPickNoAddress: no plugin fixes the address it serves on in
// its code, where another may have fixed the same one; each takes it from
// core (KIGUMI_LISTEN) or from whoever runs it (-listen), through
// listener, the one place that reads and opens it.
func TestPluginsPickNoAddress(t *testing.T) {
	mains, err := filepath.Glob("../../*/main.go")
	if err != nil || len(mains) == 0 {
		t.Fatalf("no plugins' main.go: %v", err)
	}
	fixed := regexp.MustCompile(`\.String\("listen", "[^"]`)
	own := regexp.MustCompile(`(?m)^func listen\(|net\.Listen\("unix"`)
	served := 0
	for _, m := range mains {
		b, err := os.ReadFile(m)
		if err != nil {
			t.Fatal(err)
		}
		if fixed.Match(b) {
			t.Errorf("%s: -listen has a default; leave it empty, as listener.Address says", m)
		}
		if own.Match(b) {
			t.Errorf("%s: opens its own listener; use listener.Open", m)
		}
		if regexp.MustCompile(`listener\.Address\(`).Match(b) {
			served++
		}
	}
	if served == 0 {
		t.Error("no plugin uses listener.Address: is the glob right?")
	}
}

// TestPluginsTakeConfigOnce: every plugin takes its config through
// health.TakeConfig, so another replica of core that sends the same one does
// not start it over.
func TestPluginsTakeConfigOnce(t *testing.T) {
	files, err := filepath.Glob("../../*/*.go")
	if err != nil {
		t.Fatal(err)
	}
	route := regexp.MustCompile(`HandleFunc\("PUT /_kigumi/config", (\S+)`)
	n := 0
	for _, f := range append(files, "auditsink/auditsink.go") {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		for _, m := range route.FindAllSubmatch(b, -1) {
			n++
			if !strings.HasPrefix(string(m[1]), "health.TakeConfig(") {
				t.Errorf("%s: PUT /_kigumi/config is %s; wrap it in health.TakeConfig", f, m[1])
			}
		}
	}
	if n == 0 {
		t.Error("no plugin takes a config: is the glob right?")
	}
}
