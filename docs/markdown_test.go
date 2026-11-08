package main

import (
	"strings"
	"testing"
)

// noFiles is a site with no files to link to.
type noFiles struct{}

func (noFiles) resolve(string) (string, bool) { return "", false }

func renderString(src string) string {
	return string(render([]byte(src), "README.md", noFiles{}).html)
}

func TestHighlight(t *testing.T) {
	out := renderString("```go\nfunc main() { s := \"<b>\" }\n```\n\n```nosuchlang\n<script>x</script>\n```\n\n```x\"><img>\nplain\n```\n")
	mustContain(t, "highlight", out,
		`<pre><code class="language-go"><span class="hl-kd">func</span>`,        // a language chroma knows
		`<span class="hl-s">&#34;&lt;b&gt;&#34;</span>`,                         // its tokens escaped
		`<pre><code class="language-nosuchlang">&lt;script&gt;x&lt;/script&gt;`, // one it does not, plain
		`class="language-x&#34;&gt;&lt;img&gt;"`,                                // the info string escaped
	)
	mustNotContain(t, "highlight", out, "<script>", "<b>", "<img>")

	big := "```go\n" + strings.Repeat("x := 1\n", maxHighlightBytes/7+1) + "```\n"
	if strings.Contains(renderString(big), `class="hl-`) {
		t.Errorf("a block over maxHighlightBytes is highlighted")
	}
	if got := highlight(lexerForFile("a.yaml"), "key: <v>\n"); !strings.Contains(got, `<span class="hl-nt">key</span>`) || !strings.Contains(got, "&lt;v&gt;") {
		t.Errorf("a file by its name: %s", got)
	}
}

func TestHighlightCSS(t *testing.T) {
	css := string(highlightCSS())
	mustContain(t, "css", css,
		".hl-k { color: ", // light, for everyone
		"@media (prefers-color-scheme: dark) {\n:root:not([data-theme=\"light\"]) [class^=\"hl-\"]", `:root:not([data-theme="light"]) .hl-k { color: `, // dark, by the system
		`:root[data-theme="dark"] [class^="hl-"] { color: inherit;`, // what dark leaves unset is not light's
		`:root[data-theme="dark"] .hl-k { color: `,                  // dark, by the user
	)
	mustNotContain(t, "css", css, "background")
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
		`<pre><code class="language-go"><span class="hl-kn">package</span>`, // blocks inside, unindented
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
