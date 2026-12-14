package sdk

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestPluginsReportConditions: every plugin answers GET /_kigumi/health
// through the health package, with Configured among its conditions, so the
// status page and kigumi plugins status say why any plugin is not well,
// the same way for each. A plugin handing over to an SDK package's Main is
// checked in that package.
func TestPluginsReportConditions(t *testing.T) {
	mains, err := filepath.Glob("../../*/main.go")
	if err != nil || len(mains) == 0 {
		t.Fatalf("no plugins' main.go: %v", err)
	}
	handler := regexp.MustCompile(`(?s)\nfunc \(s \*[sS]erver\) handleHealth\(w http\.ResponseWriter, r \*http\.Request\) \{\n(.*?)\n\}\n`)
	for _, m := range mains {
		dir := filepath.Dir(m)
		if b, err := os.ReadFile(m); err == nil && delegatesTo(b) != "" {
			dir = delegatesTo(b)
		}
		srcs, _ := filepath.Glob(filepath.Join(dir, "*.go"))
		var body []byte
		for _, f := range srcs {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			if h := handler.FindSubmatch(b); h != nil {
				body = h[1]
			}
		}
		switch {
		case body == nil:
			t.Errorf("%s: no handleHealth", dir)
		case !regexp.MustCompile(`s\.health\.Write\(w\)\s*$`).Match(body):
			t.Errorf("%s: handleHealth does not answer with s.health.Write(w)", dir)
		case !regexp.MustCompile(`s\.health\.SetConfigured\(`).Match(body):
			t.Errorf("%s: handleHealth does not set Configured with s.health.SetConfigured", dir)
		}
	}
}
