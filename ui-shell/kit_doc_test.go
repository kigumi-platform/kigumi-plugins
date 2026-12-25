package main

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// kitOwnClasses are kit.css classes that components draw for themselves, so
// pages never write them: the picker's parts, <kigumi-entity-ref>'s card and
// the More menu tabs.js puts on a .k-tabs row.
var kitOwnClasses = []string{"k-picker-", "k-entity-card", "k-tabs-"}

// TestKitClassesDocumented fails when kit.css has a class docs/styles.md
// and docs/plugin-pages.md do not tell plugin authors about, or the docs
// name one kit.css lacks:
// a class nobody knows of gets copied by hand into every plugin instead.
func TestKitClassesDocumented(t *testing.T) {
	css, err := os.ReadFile("web/kit.css")
	if err != nil {
		t.Fatal(err)
	}
	var doc []byte
	for _, f := range []string{"docs/plugin-pages.md", "docs/styles.md"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		doc = append(doc, b...)
	}
	class := regexp.MustCompile(`\.(k-[a-z][a-z0-9-]*)`)
	inCSS := map[string]bool{}
	for _, m := range class.FindAllStringSubmatch(string(css), -1) {
		if !strings.HasSuffix(m[1], "-") { // a family named in a comment, such as .k-hl-*
			inCSS[m[1]] = true
		}
	}
	if len(inCSS) < 20 {
		t.Fatalf("found %d kit classes: the pattern no longer matches kit.css", len(inCSS))
	}
	for c := range inCSS {
		if slices.ContainsFunc(kitOwnClasses, func(p string) bool { return strings.HasPrefix(c, p) }) {
			continue
		}
		// Highlight groups are listed by their ending: `.k-hl-keyword`, `-string`.
		if rest, ok := strings.CutPrefix(c, "k-hl-"); ok {
			if !strings.Contains(string(doc), "`-"+rest+"`") && !strings.Contains(string(doc), "`."+c+"`") {
				t.Errorf("kit.css has .%s, which the docs do not list", c)
			}
			continue
		}
		if !regexp.MustCompile(`[."]` + regexp.QuoteMeta(c) + `\b[^-]`).Match(doc) {
			t.Errorf("kit.css has .%s, which the docs do not document", c)
		}
	}
	for _, m := range regexp.MustCompile("`[a-z]*\\.(k-[a-z][a-z0-9-]*)").FindAllStringSubmatch(string(doc), -1) {
		if !inCSS[m[1]] {
			t.Errorf("the docs document .%s, which kit.css does not have", m[1])
		}
	}
}
