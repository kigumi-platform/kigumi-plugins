package main

import (
	"os"
	"regexp"
	"testing"
)

// The pages whose tabs draw the whole page again do it with redraw, which
// keeps the person's place, and name their tabs for it.
func TestPagesRedraw(t *testing.T) {
	for _, page := range []string{"../scorecards/web/page.js", "../end-of-life/web/page.js"} {
		js, err := os.ReadFile(page)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{`(?m)^  redraw\(page, \.\.\.parts\);$`, `"data-keep": .(by|show)-\$\{k\}`, `"data-at": [^,]+, "data-keep":`} {
			if !regexp.MustCompile(want).Match(js) {
				t.Errorf("%s has no %s", page, want)
			}
		}
		if regexp.MustCompile(`page\.replaceChildren\(\.\.\.`).Match(js) {
			t.Errorf("%s replaces the page without redraw", page)
		}
	}
}
