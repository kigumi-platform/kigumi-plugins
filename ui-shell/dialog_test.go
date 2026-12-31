package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A dialog for reading has buttons in it, and the browser would focus and
// outline the first: its body takes the focus instead.
func TestReadingDialogsFocusTheirBody(t *testing.T) {
	pages, err := filepath.Glob("../*/web/*.html")
	if err != nil || len(pages) == 0 {
		t.Fatalf("pages: %v %v", pages, err)
	}
	found := 0
	for _, page := range pages {
		b, err := os.ReadFile(page)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(b), "\n") {
			if !strings.Contains(line, `class="k-dialog-body"`) {
				continue
			}
			found++
			if !strings.Contains(line, `tabindex="-1" autofocus`) {
				t.Errorf("%s: %s has no tabindex=\"-1\" autofocus", page, strings.TrimSpace(line))
			}
		}
	}
	if found == 0 {
		t.Error("no page has a .k-dialog-body")
	}
}
