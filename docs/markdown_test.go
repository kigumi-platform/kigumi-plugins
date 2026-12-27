package main

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

// noFiles is a site with no files to link to.
type noFiles struct{}

func (noFiles) resolve(string) (string, bool) { return "", false }

func renderString(src string) string {
	return string(render([]byte(src), "README.md", noFiles{}).html)
}

func TestMermaid(t *testing.T) {
	out := renderString("```mermaid\ngraph LR\n  a[\"<img src=x onerror=alert(1)>\"] --> b\n```\n")
	mustContain(t, "mermaid", out,
		`<figure class="doc-diagram" data-diagram="mermaid"><pre><code class="language-mermaid"><span class="k-hl-keyword">graph</span> <span class="k-hl-constant">LR</span>`, // drawn in the browser
		`a[<span class="k-hl-string">&#34;&lt;img src=x onerror=alert(1)&gt;&#34;</span>] <span class="k-hl-keyword">--&gt;</span> b`,                                          // its source escaped
	)
	mustNotContain(t, "mermaid", out, "<img")
}

func TestHighlight(t *testing.T) {
	out := renderString("```go\nfunc main() { s := \"<b>\" }\n```\n\n```nosuchlang\n<script>x</script>\n```\n\n```x\"><img>\nplain\n```\n")
	mustContain(t, "highlight", out,
		`<pre><code class="language-go"><span class="k-hl-keyword">func</span> <span class="k-hl-function">main</span>`, // a language chroma knows
		`<span class="k-hl-string">&#34;&lt;b&gt;&#34;</span>`,                                                          // its tokens escaped
		`<pre><code class="language-nosuchlang">&lt;script&gt;x&lt;/script&gt;`,                                         // one it does not, plain
		`class="language-x&#34;&gt;&lt;img&gt;"`,                                                                        // the info string escaped
	)
	mustNotContain(t, "highlight", out, "<script>", "<b>", "<img>")

	big := "```go\n" + strings.Repeat("x := 1\n", maxHighlightBytes/7+1) + "```\n"
	if strings.Contains(renderString(big), `class="k-hl-`) {
		t.Errorf("a block over maxHighlightBytes is highlighted")
	}
	if got := highlight(lexerForFile("a.yaml"), "key: <v>\n"); !strings.Contains(got, `<span class="k-hl-tag">key</span>`) || !strings.Contains(got, "&lt;v&gt;") {
		t.Errorf("a file by its name: %s", got)
	}
	for lang, tc := range map[string]struct{ code, want string }{
		"diff":   {"+new\n-old\n", `<span class="k-hl-inserted">+new` + "\n" + `</span><span class="k-hl-deleted">-old`},
		"go":     {"// note\ntype T struct{}\nconst n = 1.5\n", `<span class="k-hl-comment">// note`},
		"python": {"x = None\n", `<span class="k-hl-constant">None</span>`},
		"json":   {`{"a": true}`, `<span class="k-hl-tag">&#34;a&#34;</span>: <span class="k-hl-constant">true</span>`},
	} {
		if got := highlight(lexerFor(lang), tc.code); !strings.Contains(got, tc.want) {
			t.Errorf("%s: %s", lang, got)
		}
	}
}

func TestFootnotesAndDefinitions(t *testing.T) {
	out := renderString("Text[^1].\n\n[^1]: The [note](javascript:x).\n\nTerm\n:   Its meaning.\n")
	mustContain(t, "extensions", out,
		`<a href="#fn:1" class="footnote-ref" role="doc-noteref">1</a>`,
		`<div class="footnotes" role="doc-endnotes">`,
		"The note.", // a footnote's links are rewritten as any
		"<dl>\n<dt>Term</dt>\n<dd>Its meaning.</dd>\n</dl>",
	)
	mustNotContain(t, "extensions", out, "javascript:")
}

func TestAdmonitions(t *testing.T) {
	out := renderString(`!!! warning "Before <you> start"
    Read **this** and [that](javascript:x).

    ` + "```go\n    package main\n    ```" + `

After.

!!! note ""
    No title.

!!! custom
    Any type.

??? tip
    Shut.

???+ danger "Open"
    Open.

!!! nottitle "unclosed

Text, then
!!! note
    as in mkdocs, a paragraph goes on.
`)
	mustContain(t, "admonitions", out,
		`<div class="k-banner doc-admonition k-tone-warning">`+"\n"+`<p class="doc-admonition-title"><strong>Before &lt;you&gt; start</strong></p>`+"\n<p>Read <strong>this</strong> and that.</p>",
		`<pre><code class="language-go"><span class="k-hl-keyword">package</span>`, // blocks inside, unindented
		"</div>\n<p>After.</p>", // ends at the first line not indented
		`<div class="k-banner doc-admonition k-tone-info">`+"\n<p>No title.</p>",
		`<div class="k-banner doc-admonition">`+"\n"+`<p class="doc-admonition-title"><strong>Custom</strong></p>`, // a type without a tone
		`<details class="k-banner doc-admonition k-tone-ok">`+"\n<summary><strong>Tip</strong></summary>\n<p>Shut.</p>\n</details>",
		`<details class="k-banner doc-admonition k-tone-danger" open>`+"\n<summary><strong>Open</strong></summary>",
		`<p>!!! nottitle &quot;unclosed</p>`, // not one: text
		"<p>Text, then\n!!! note\nas in mkdocs, a paragraph goes on.</p>",
	)
	mustNotContain(t, "admonitions", out, "javascript:", "<you>")
}

func TestAlerts(t *testing.T) {
	out := renderString("> [!WARNING]\n> Mind the [gap](javascript:x).\n\n> [!caution]\n> Hot.\n\n> [!TIP] inline\n\n> Just a quote.\n\n> [!NOTE]\n")
	mustContain(t, "alerts", out,
		`<div class="k-banner doc-admonition k-tone-warning">`+"\n"+`<p class="doc-admonition-title"><strong>Warning</strong></p>`+"\n<p>Mind the gap.</p>\n</div>",
		`<div class="k-banner doc-admonition k-tone-danger">`+"\n"+`<p class="doc-admonition-title"><strong>Caution</strong></p>`+"\n<p>Hot.</p>", // red, as GitHub's
		"<blockquote>\n<p>[!TIP] inline</p>", // the marker must be alone on its line
		"<blockquote>\n<p>Just a quote.</p>",
		`<div class="k-banner doc-admonition k-tone-info">`+"\n"+`<p class="doc-admonition-title"><strong>Note</strong></p>`+"\n</div>", // empty
	)
	mustNotContain(t, "alerts", out, "[!WARNING]", "[!caution]", "[!NOTE]", "javascript:")
}

func TestSVGSize(t *testing.T) {
	for _, tc := range []struct {
		svg  string
		w, h int
		ok   bool
	}{
		{`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 560 90"/>`, 560, 90, true},
		{`<?xml version="1.0"?><!-- a comment --><svg width="120px" height="40" viewBox="0 0 560 90"/>`, 120, 40, true},
		{`<svg width="280" viewBox="0,0,560,90"/>`, 280, 45, true}, // the other from the viewBox's ratio
		{`<svg height="45" viewBox="0 0 560 90"/>`, 280, 45, true},
		{`<svg width="100%" viewBox="0 0 560 90"/>`, 560, 90, true}, // not in pixels
		{`<svg width="10em" height="2em"/>`, 0, 0, false},
		{`<svg viewBox="0 0 -5 90"/>`, 0, 0, false},
		{`<svg viewBox="0 0 99999 90"/>`, 0, 0, false},
		{`<html><svg viewBox="0 0 5 5"/></html>`, 0, 0, false},
		{`not xml`, 0, 0, false},
	} {
		w, h, ok := svgSize([]byte(tc.svg))
		if w != tc.w || h != tc.h || ok != tc.ok {
			t.Errorf("%s: %d %d %v, want %d %d %v", tc.svg, w, h, ok, tc.w, tc.h, tc.ok)
		}
	}
}

func TestImageSize(t *testing.T) {
	files := map[string]string{
		"README.md": "![flow](flow.svg) ![flow again](flow.svg) ![big](big.svg) ![bad](bad.svg) ![png](logo.png)\n",
		"flow.svg":  `<svg viewBox="0 0 560 90"/>`,
		"big.svg":   `<svg viewBox="0 0 10 10"/>`,
		"bad.svg":   `<svg/>`,
		"logo.png":  "PNG",
	}
	var tree []treeFile
	for p, c := range files {
		size := int64(len(c))
		if p == "big.svg" {
			size = maxSVGBytes + 1
		}
		tree = append(tree, treeFile{p, size})
	}
	reads := map[string]int{}
	st, err := buildSite(t.Context(), "/docs/default/x/", "r1", tree, nil, nil, func(_ context.Context, p string) ([]byte, error) {
		reads[p]++
		return []byte(files[p]), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	out := string(st.pages["README.md"].html)
	mustContain(t, "images", out,
		`<img src="/docs/default/x/flow.svg" alt="flow" width="560" height="90">`,
		`<img src="/docs/default/x/flow.svg" alt="flow again" width="560" height="90">`,
		`<img src="/docs/default/x/big.svg" alt="big">`,  // too big to read
		`<img src="/docs/default/x/bad.svg" alt="bad">`,  // no size in it
		`<img src="/docs/default/x/logo.png" alt="png">`, // the browser knows
	)
	if reads["flow.svg"] != 1 || reads["big.svg"] != 0 || reads["logo.png"] != 0 {
		t.Errorf("reads = %v", reads)
	}
}

// A link that leaves the source goes to the sibling whose path it is under,
// as a doc: link, the longest path first; one under no sibling, or that
// only leaves the site for elsewhere in the source, leads nowhere.
func TestSiblingLinks(t *testing.T) {
	e := &entity{Spec: map[string]any{"siblings": []any{
		map[string]any{"path": "../kigumi/", "doc": "kigumi-system/kigumi"},
		map[string]any{"path": "../kigumi/spec", "doc": "documentation:kigumi-system/Spec"},
		map[string]any{"path": "..", "doc": "parent"},
		map[string]any{"path": "inside", "doc": "x"},         // not outside the source
		map[string]any{"path": "../y", "doc": "component:y"}, // not a Documentation
		map[string]any{"path": "../z", "doc": "Bad Name"},    // not a ref
	}}}
	sibs := siblingsOf(e)
	if got := fmt.Sprint(sibs); got != "[{../kigumi/spec kigumi-system/spec} {../kigumi kigumi-system/kigumi} {.. default/parent}]" {
		t.Fatalf("siblings %s", got)
	}
	files := map[string]string{
		"plugin/docs/guide.md": "[a](../../../kigumi/docs/x.md#sel) [b](../../../kigumi/spec/s.yml) [c](../../../kigumite/x.md) [d](../../../README.md) [e](../../LICENSE)\n",
		"README.md":            "[up](../notes.md) [same](plugin/docs/guide.md)\n",
	}
	var tree []treeFile
	for p, c := range files {
		tree = append(tree, treeFile{p, int64(len(c))})
	}
	st, err := buildSite(t.Context(), "/docs/default/x/", "r1", tree, sibs, nil, func(_ context.Context, p string) ([]byte, error) {
		return []byte(files[p]), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	g := st.pages["plugin/docs/guide.md"]
	if got := fmt.Sprint(g.xrefs); got != "[doc:kigumi-system/kigumi/docs/x.md#sel doc:kigumi-system/spec/s.yml doc:default/parent/kigumite/x.md doc:default/parent/README.md]" {
		t.Errorf("xrefs %s", got)
	}
	if got := fmt.Sprint(g.broken); got != "[../../LICENSE]" {
		t.Errorf("broken %s", got)
	}
	r := st.pages["README.md"]
	if got := fmt.Sprint(r.xrefs, r.broken); got != "[doc:default/parent/notes.md] []" {
		t.Errorf("README: %s", got)
	}

	// Without siblings, they lead nowhere, as before.
	st, err = buildSite(t.Context(), "/docs/default/x/", "r1", tree, nil, nil, func(_ context.Context, p string) ([]byte, error) {
		return []byte(files[p]), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if n := len(st.problems); n != 6 {
		t.Errorf("without siblings, %d problems", n)
	}
}
