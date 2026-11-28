package sdk_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	// Imported for the metrics they register.
	_ "kigumi.sadman.xyz/kigumi-plugins/sdk/go/controller"
	_ "kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
	_ "kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	_ "kigumi.sadman.xyz/kigumi-plugins/sdk/go/notifychannel"
	_ "kigumi.sadman.xyz/kigumi-plugins/sdk/go/tracing"
	_ "kigumi.sadman.xyz/kigumi-plugins/sdk/go/workflowruns"
)

// TestReadmeListsEveryPackage checks that sdk/README.md names every Go
// package in its table and has a section for it, so a package is not added
// without saying what it is for.
func TestReadmeListsEveryPackage(t *testing.T) {
	b, err := os.ReadFile("../README.md")
	if err != nil {
		t.Fatal(err)
	}
	readme := string(b)
	row := ""
	for line := range strings.Lines(readme) {
		if strings.HasPrefix(line, "| [`go/`]") {
			row = line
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
		name := "`" + d.Name() + "`"
		if !strings.Contains(row, name+":") {
			t.Errorf("the go row of sdk/README.md does not say what %s is for", name)
		}
		if !strings.Contains(readme, "\n## "+name+"\n") {
			t.Errorf("sdk/README.md has no section ## %s", name)
		}
	}
}

// TestReadmeListsSDKMetrics checks that the table of the SDK's metrics in
// sdk/README.md lists every metric the SDK's packages serve, and no other.
func TestReadmeListsSDKMetrics(t *testing.T) {
	b, err := os.ReadFile("../README.md")
	if err != nil {
		t.Fatal(err)
	}
	_, table, _ := strings.Cut(string(b), "### The SDK's metrics")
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
