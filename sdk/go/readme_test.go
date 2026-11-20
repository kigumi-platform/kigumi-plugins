package sdk_test

import (
	"os"
	"strings"
	"testing"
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
