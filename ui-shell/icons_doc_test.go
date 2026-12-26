package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "write docs/icons and the Icons section of docs/plugin-pages.md from web/icons.svg")

// docIconStroke draws the icons in the docs: a grey that reads on a light
// page and a dark one, as a doc's images are shown on either.
const docIconStroke = "#71717a"

// pageIconUses says what each page icon is for, in the docs.
var pageIconUses = map[string]string{
	"more":     "More actions, a menu",
	"edit":     "Edit",
	"copy":     "Copy to the clipboard",
	"download": "Download",
	"external": "Opens outside, in a new tab",
	"folder":   "A folder",

	"x":     "Close, deny or remove",
	"alert": "A warning",
	"star":  "Star, or starred",

	"braces":   "Code or data, such as JSON",
	"terminal": "A command line or command-line tool",
	"monitor":  "A computer or device",
	"globe":    "An address on the network, or the web",
	"clock":    "When, or time left",
}

var (
	symbolRE       = regexp.MustCompile(`(?s)<symbol id="i-([a-z0-9-]+)"([^>]*)>(.*?)</symbol>`)
	iconsSectionRE = regexp.MustCompile(`(?s)<!-- icons: made by go test -update from web/icons.svg -->\n.*?<!-- /icons -->`)
)

// The docs show every icon as it is drawn, from web/icons.svg: one file
// each in docs/icons and the tables in docs/plugin-pages.md. A change to
// the sprite or to the names without them fails here; go test -update
// writes them.
func TestIconDocs(t *testing.T) {
	sprite, err := os.ReadFile("web/icons.svg")
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	var names []string
	for _, m := range symbolRE.FindAllStringSubmatch(string(sprite), -1) {
		attrs := strings.Replace(m[2], `stroke="currentColor"`, `stroke="`+docIconStroke+`"`, 1)
		files[m[1]] = fmt.Sprintf("<svg xmlns=\"http://www.w3.org/2000/svg\" width=\"24\" height=\"24\"%s>%s</svg>\n", attrs, m[3])
		names = append(names, m[1])
	}
	for name := range pageIconUses {
		if !slices.Contains(pageIcons, name) {
			t.Errorf("pageIconUses has %s, which is not a page icon", name)
		}
	}
	var b strings.Builder
	b.WriteString("<!-- icons: made by go test -update from web/icons.svg -->\n")
	b.WriteString("Icons a plugin may name (`spec.Icons` in kigumi's spec module), for `ui.nav.icon`, an auth plugin's `icon`, an entity link's `icon` and a kind's `x-kigumi-icon`. On a nav item an unknown name shows the label's first letter; an auth plugin, the entity contract and a kind's schema reject it.\n\n")
	b.WriteString("| Icon | Name | Icon | Name | Icon | Name |\n|---|---|---|---|---|---|\n")
	for i := 0; i < len(knownIcons); i += 3 {
		row := knownIcons[i:min(i+3, len(knownIcons))]
		for _, name := range row {
			fmt.Fprintf(&b, "| ![%s](icons/%s.svg) | `%s` ", name, name, name)
		}
		b.WriteString(strings.Repeat("| | ", 3-len(row)) + "|\n")
	}
	b.WriteString("\nPages may also use these, which are not nav icons, as `<svg><use href=\"/_kigumi/ui/icons.svg#i-more\"/></svg>`:\n\n")
	b.WriteString("| Icon | Name | For |\n|---|---|---|\n")
	for _, name := range pageIcons {
		use := pageIconUses[name]
		if use == "" {
			t.Errorf("page icon %s has no use in pageIconUses", name)
		}
		fmt.Fprintf(&b, "| ![%s](icons/%s.svg) | `%s` | %s |\n", name, name, name, use)
	}
	b.WriteString("\nThe icons are [Lucide](https://lucide.dev)'s, under the ISC licence, in `web/LICENSE-icons`.\n<!-- /icons -->")
	for _, name := range names {
		if !slices.Contains(knownIcons, name) && !slices.Contains(pageIcons, name) {
			t.Errorf("the sprite has %s, which is neither a known nor a page icon", name)
		}
	}

	doc, err := os.ReadFile("docs/plugin-pages.md")
	if err != nil {
		t.Fatal(err)
	}
	if !iconsSectionRE.Match(doc) {
		t.Fatal("docs/plugin-pages.md has no icons section between its markers")
	}
	newDoc := iconsSectionRE.ReplaceAllLiteralString(string(doc), b.String())
	if *update {
		if err := os.RemoveAll("docs/icons"); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll("docs/icons", 0o755); err != nil {
			t.Fatal(err)
		}
		for name, svg := range files {
			if err := os.WriteFile(filepath.Join("docs/icons", name+".svg"), []byte(svg), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile("docs/plugin-pages.md", []byte(newDoc), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	if newDoc != string(doc) {
		t.Error("the Icons section of docs/plugin-pages.md is not what web/icons.svg says: run go test -update")
	}
	have, _ := filepath.Glob("docs/icons/*.svg")
	if len(have) != len(files) {
		t.Errorf("docs/icons has %d files, the sprite %d icons: run go test -update", len(have), len(files))
	}
	for name, svg := range files {
		if b, err := os.ReadFile(filepath.Join("docs/icons", name+".svg")); err != nil || string(b) != svg {
			t.Errorf("docs/icons/%s.svg is not the sprite's: run go test -update", name)
		}
	}
}

// TestSpriteOrder keeps the sprite in the order the docs list the icons:
// the nav icons as spec.Icons has them, then the page icons by group.
func TestSpriteOrder(t *testing.T) {
	sprite, err := os.ReadFile("web/icons.svg")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, m := range symbolRE.FindAllStringSubmatch(string(sprite), -1) {
		names = append(names, m[1])
	}
	if want := append(slices.Clone(knownIcons), pageIcons...); !slices.Equal(names, want) {
		t.Errorf("sprite order %v, want %v", names, want)
	}
}
