package core

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestOneCoreClient checks that plugins call core, and other plugins
// through it, with this package or another of the SDK, so how long a call
// may take, what is tried again and what counts as missing are the same
// everywhere.
func TestOneCoreClient(t *testing.T) {
	files, _ := filepath.Glob("../../../*/*.go")
	if len(files) < 100 {
		t.Fatalf("found only %d files of the plugins", len(files))
	}
	byHand := regexp.MustCompile(`http\.NewRequest\w*\(.*(\.core\b|\.Core\b|\.sourceCore\b|core\.base\b|"/_kigumi/)|"/_kigumi/providers/`)
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, l := range strings.Split(string(b), "\n") {
			if byHand.MatchString(l) {
				t.Errorf("%s:%d calls core by hand; use sdk/go/core:\n%s", f, i+1, strings.TrimSpace(l))
			}
		}
	}
}
