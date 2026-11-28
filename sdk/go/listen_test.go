package sdk

import (
	"os"
	"path/filepath"
	"regexp"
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
