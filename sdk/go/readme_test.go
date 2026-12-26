package sdk_test

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	// Imported for the metrics they register.
	_ "kigumi.sadman.xyz/kigumi-plugins/sdk/go/controller"
	_ "kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
	_ "kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	_ "kigumi.sadman.xyz/kigumi-plugins/sdk/go/notifychannel"
	_ "kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
	_ "kigumi.sadman.xyz/kigumi-plugins/sdk/go/tracing"
	_ "kigumi.sadman.xyz/kigumi-plugins/sdk/go/workflowruns"
)

// TestReadmeListsEveryPackage checks that sdk/README.md has a row for every
// Go package, linking its section in one of the pages of sdk/docs, so a
// package is not added without saying what it is for; and that no row or
// section is of a package that is gone.
func TestReadmeListsEveryPackage(t *testing.T) {
	b, err := os.ReadFile("../README.md")
	if err != nil {
		t.Fatal(err)
	}
	rows := map[string]string{} // package to its page
	for _, m := range regexp.MustCompile("(?m)^\\| \\[`([a-z]+)`\\]\\((docs/[a-z]+\\.md)#([a-z]+)\\) \\| \\S.* \\|$").FindAllStringSubmatch(string(b), -1) {
		if m[1] != m[3] {
			t.Errorf("the row of %s in sdk/README.md links to #%s", m[1], m[3])
		}
		rows[m[1]] = m[2]
	}
	sections := map[string]string{}
	pages, _ := filepath.Glob("../docs/*.md")
	for _, p := range pages {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range regexp.MustCompile("(?m)^## `([a-z]+)`$").FindAllStringSubmatch(string(b), -1) {
			sections[m[1]] = "docs/" + filepath.Base(p)
		}
	}
	dirs, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range dirs {
		// internal holds what the SDK's own tests share, not a package to use.
		if !d.IsDir() || strings.HasPrefix(d.Name(), ".") || d.Name() == "internal" {
			continue
		}
		name := d.Name()
		if rows[name] == "" {
			t.Errorf("sdk/README.md has no row that says what %s is for", name)
		}
		if sections[name] == "" || sections[name] != rows[name] {
			t.Errorf("the row of %s links to %q, its section is in %q", name, rows[name], sections[name])
		}
		delete(rows, name)
		delete(sections, name)
	}
	for name := range rows {
		t.Errorf("sdk/README.md has a row for %s, which is no package", name)
	}
	for name, page := range sections {
		t.Errorf("sdk/%s has a section for %s, which is no package", page, name)
	}
}

// TestReadmeListsSDKMetrics checks that the table of the SDK's metrics in
// sdk/README.md lists every metric the SDK's packages serve, and no other.
func TestReadmeListsSDKMetrics(t *testing.T) {
	b, err := os.ReadFile("../README.md")
	if err != nil {
		t.Fatal(err)
	}
	_, table, _ := strings.Cut(string(b), "\n## The SDK's metrics\n")
	table, _, _ = strings.Cut(table, "\n## ")
	rows := map[string]bool{}
	for line := range strings.Lines(table) {
		if name, ok := strings.CutPrefix(line, "| `"); ok {
			name, _, _ = strings.Cut(name, "`")
			rows[name] = true
		}
	}
	for _, n := range metrics.SDKNames() {
		if !rows[n] {
			t.Errorf("sdk/README.md: no row for %s", n)
		}
		delete(rows, n)
	}
	for n := range rows {
		t.Errorf("sdk/README.md: a row but no metric for %s", n)
	}
	if got := metrics.SDKNames(); !slices.Equal(got, metrics.Reserved) {
		t.Errorf("metrics.Reserved is %v, the SDK serves %v", metrics.Reserved, got)
	}
	// SDKNames knows only what this test imports: every package that
	// registers SDK metrics must be imported above.
	self, err := os.ReadFile("readme_test.go")
	if err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob("*/*.go")
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		pkg := filepath.Dir(f)
		if strings.Contains(string(b), "metrics.MustRegisterSDK(") && !strings.Contains(string(self), `"kigumi.sadman.xyz/kigumi-plugins/sdk/go/`+pkg+`"`) {
			t.Errorf("%s registers SDK metrics; import it in readme_test.go", pkg)
		}
	}
}
