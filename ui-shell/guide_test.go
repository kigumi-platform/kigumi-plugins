package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
)

const pickersGuide = "../guides/pickers.md"

// guidePages are the pages of the pickers guide, sdk/go/internal/guide's Pages.
var guidePages = []string{pickersGuide, "../guides/workflow-fields.md", "../guides/writing-pickers.md"}

// guideBlock is a fenced example of the pickers guide that has this module's
// marker. It is the few lines sdk/go/internal/guide has, which this module
// cannot import: a yaml, json, html, js or go block is preceded by a line
// <!-- test: <directory> [<what>] -->, and the tests of the directory read it.
type guideBlock struct {
	lang, text string
	line       int
}

func guideBlocks(t *testing.T, dir string) []guideBlock {
	t.Helper()
	var out []guideBlock
	for _, page := range guidePages {
		out = append(out, pageBlocks(t, page, dir)...)
	}
	return out
}

func pageBlocks(t *testing.T, page, dir string) []guideBlock {
	t.Helper()
	b, err := os.ReadFile(page)
	if err != nil {
		t.Fatal(err)
	}
	marker := "<!-- test: " + dir
	var out []guideBlock
	lines := strings.Split(string(b), "\n")
	for i := 0; i < len(lines); i++ {
		lang, ok := strings.CutPrefix(lines[i], "```")
		if !ok {
			continue
		}
		start := i
		var code []string
		for i++; i < len(lines) && lines[i] != "```"; i++ {
			code = append(code, lines[i])
		}
		if start > 0 && strings.HasPrefix(lines[start-1], marker) && strings.HasSuffix(lines[start-1], "-->") {
			out = append(out, guideBlock{lang, strings.Join(code, "\n") + "\n", start + 1})
		}
	}
	return out
}

var (
	// A picker, its attributes and what is inside it up to its end tag.
	pickerTagRE  = regexp.MustCompile(`(?s)<kigumi-picker(\s[^>]*)?>(.*?)</kigumi-picker>`)
	sourceTagRE  = regexp.MustCompile(`<kigumi-picker-source\b([^>]*)>`)
	htmlAttrRE   = regexp.MustCompile(`([^\s=]+)(?:="([^"]*)")?`)
	globalAttrRE = regexp.MustCompile(`(?s)const GLOBAL_ATTRS = \[(.*?)\];`)
	quotedRE     = regexp.MustCompile(`"([a-z-]+)"`)
)

// entityParams are the parameters of the catalog's entity picker: the query
// form of an entity selector, as entitymatch writes it.
func entityParams() []string {
	m := entitymatch.Match{
		Kinds: []string{"k"}, Types: []string{"k"}, Lifecycles: []string{"k"}, Tiers: []string{"k"},
		Namespaces: []string{"k"}, Names: []string{"k"}, Tags: []string{"k"}, Owners: []string{"k"},
		Systems: []string{"k"}, Environments: []string{"k"}, Labels: map[string]string{"k": "k"},
		Annotations: map[string]string{"k": "k"}, Fields: map[string]string{"k": "k"},
		Relations: []entitymatch.RelationMatch{{Type: "k", Targets: []string{"k"}}}, Problems: "none", GroupDepth: 1,
	}
	// requires and view are the picker's own, not the selector's: a
	// permission each suggestion is checked for, and which entities it offers.
	out := []string{"requires", "discover"}
	for name := range m.Params() {
		out = append(out, name)
	}
	return out
}

func htmlAttrs(tag string) map[string]string {
	attrs := map[string]string{}
	for _, a := range htmlAttrRE.FindAllStringSubmatch(tag, -1) {
		attrs[a[1]] = a[2]
	}
	return attrs
}

// Every <kigumi-picker> of the guide's html examples names a picker one way,
// uses the element's own attributes as the element has them, gives
// parameters only to a source (and, for the catalog's entity picker, ones it
// has) and writes every attribute in the lowercase HTML gives it. One with
// <kigumi-picker-source> children names no picker itself, and each child
// names one the same way: `source` or `name`, with `label` and the
// parameters of its source.
func TestGuidePickerHTML(t *testing.T) {
	own := pickerAttrs(t)
	src, err := os.ReadFile("web/picker.js")
	if err != nil {
		t.Fatal(err)
	}
	m := globalAttrRE.FindSubmatch(src)
	if m == nil {
		t.Fatal("picker.js has no GLOBAL_ATTRS")
	}
	var global []string
	for _, q := range quotedRE.FindAllSubmatch(m[1], -1) {
		global = append(global, string(q[1]))
	}
	srcAttrs := regexp.MustCompile(`(?s)export const SOURCE_ATTRS = \[(.*?)\];`).FindSubmatch(src)
	if srcAttrs == nil {
		t.Fatal("picker.js has no SOURCE_ATTRS")
	}
	var sourceOwn []string
	for _, q := range quotedRE.FindAllSubmatch(srcAttrs[1], -1) {
		sourceOwn = append(sourceOwn, string(q[1]))
	}
	entity := entityParams()
	// checkSource checks the attributes of an element that names a picker:
	// the picker itself, or a <kigumi-picker-source>; elementOwn are the
	// attributes that are its own.
	checkSource := func(b guideBlock, tag string, attrs map[string]string, elementOwn []string) {
		_, named := attrs["name"]
		source, sourced := attrs["source"]
		if named == sourced {
			t.Errorf("line %d: %s names its picker by `name` or `source`, one of them", b.line, tag)
		}
		for a := range attrs {
			switch {
			case slices.Contains(elementOwn, a), slices.Contains(global, a), strings.HasPrefix(a, "data-"), strings.HasPrefix(a, "aria-"):
			case a != strings.ToLower(a):
				t.Errorf("line %d: attribute %s is not lowercase, as HTML makes it", b.line, a)
			case named:
				t.Errorf("line %d: %s gives the named picker the parameter %s", b.line, tag, a)
			case source == "catalog/entity" && !slices.Contains(entity, a):
				t.Errorf("line %d: %s is not a parameter of the entity picker (%v)", b.line, a, entity)
			}
		}
	}
	elements, children := 0, 0
	for _, b := range guideBlocks(t, "ui-shell") {
		if b.lang != "html" {
			continue
		}
		for _, el := range pickerTagRE.FindAllStringSubmatch(b.text, -1) {
			elements++
			tag := "<kigumi-picker" + el[1] + ">"
			attrs := htmlAttrs(el[1])
			if d, ok := attrs["depends"]; ok {
				for _, n := range strings.Fields(d) {
					if !strings.Contains(b.text, `<input name="`+n+`"`) {
						t.Errorf("line %d: %s depends on %s, which no input of the example has", b.line, tag, n)
					}
				}
			}
			if _, multiple := attrs["multiple"]; !multiple {
				for _, a := range []string{"max", "min", "allow-custom"} {
					if _, ok := attrs[a]; ok {
						t.Errorf("line %d: %s has %s without multiple", b.line, tag, a)
					}
				}
			}
			kids := sourceTagRE.FindAllStringSubmatch(el[2], -1)
			if len(kids) == 0 {
				checkSource(b, tag, attrs, own)
				continue
			}
			for _, a := range []string{"name", "source"} {
				if _, ok := attrs[a]; ok {
					t.Errorf("line %d: %s has %s and <kigumi-picker-source> children: its sources are the children's", b.line, tag, a)
				}
			}
			for a := range attrs {
				if a != strings.ToLower(a) || (!slices.Contains(own, a) && !slices.Contains(global, a) && !strings.HasPrefix(a, "data-") && !strings.HasPrefix(a, "aria-")) {
					t.Errorf("line %d: %s has %s, which a picker with several sources does not take (its parameters are its sources')", b.line, tag, a)
				}
			}
			for _, k := range kids {
				children++
				checkSource(b, k[0], htmlAttrs(k[1]), sourceOwn)
			}
		}
	}
	if elements < 4 {
		t.Errorf("%d <kigumi-picker> elements in the guide's html", elements)
	}
	if children < 3 {
		t.Errorf("%d <kigumi-picker-source> elements in the guide's html", children)
	}
}

// The attributes table of the guide is the element's ATTRS.
func TestGuideAttributesTable(t *testing.T) {
	b, err := os.ReadFile(pickersGuide)
	if err != nil {
		t.Fatal(err)
	}
	_, table, ok := strings.Cut(string(b), "<!-- attributes: a test in ui-shell keeps this table to the element's ATTRS -->\n")
	table, _, ok2 := strings.Cut(table, "<!-- /attributes -->")
	if !ok || !ok2 {
		t.Fatal("the guide has no attributes table between its markers")
	}
	var documented []string
	for _, m := range attrRowRE.FindAllStringSubmatch(table, -1) {
		documented = append(documented, m[1])
	}
	attrs := pickerAttrs(t)
	for _, a := range attrs {
		if !slices.Contains(documented, a) {
			t.Errorf("attribute %q of picker.js is not in the guide's table", a)
		}
	}
	for _, a := range documented {
		if !slices.Contains(attrs, a) {
			t.Errorf("attribute %q is in the guide's table, not in picker.js ATTRS", a)
		}
	}
}

// The script of the guide parses, and the events it listens for are ones
// picker.js fires.
func TestGuideEventsScript(t *testing.T) {
	blocks := guideBlocks(t, "ui-shell")
	var scripts []guideBlock
	for _, b := range blocks {
		if b.lang == "js" {
			scripts = append(scripts, b)
		}
	}
	if len(scripts) != 1 {
		t.Fatalf("%d js blocks, want 1", len(scripts))
	}
	src, err := os.ReadFile("web/picker.js")
	if err != nil {
		t.Fatal(err)
	}
	events := regexp.MustCompile(`"(kigumi:[a-z-]+)"`).FindAllStringSubmatch(scripts[0].text, -1)
	if len(events) < 2 {
		t.Errorf("the script listens for %d kigumi: events", len(events))
	}
	for _, e := range events {
		if !strings.Contains(string(src), `new CustomEvent("`+e[1]+`"`) {
			t.Errorf("picker.js does not fire %s", e[1])
		}
	}
	for _, b := range blocks {
		if b.lang != "html" && b.lang != "js" {
			t.Errorf("line %d: a %s block is marked for ui-shell, which reads html and js", b.line, b.lang)
		}
	}
	n := node(t)
	file := filepath.Join(t.TempDir(), "events.js")
	if err := os.WriteFile(file, []byte(scripts[0].text), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(n, "--check", file).CombinedOutput(); err != nil {
		t.Errorf("node --check: %v\n%s", err, out)
	}
}
