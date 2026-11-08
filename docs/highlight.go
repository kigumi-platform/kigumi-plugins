package main

import (
	"fmt"
	"html"
	"slices"
	"strings"

	"github.com/alecthomas/chroma/v2"
	"github.com/alecthomas/chroma/v2/lexers"
	"github.com/alecthomas/chroma/v2/styles"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/renderer"
	"github.com/yuin/goldmark/util"
)

// maxHighlightBytes is the most code highlighted at once; more is shown
// plain. Lexers are regular expressions, and the code is a page author's.
const maxHighlightBytes = 128 << 10

// highlight is code as HTML, its tokens in spans with hl- classes, which
// highlightCSS colours. Code no lexer knows, or too much of it, is escaped
// only.
func highlight(lexer chroma.Lexer, code string) string {
	if lexer == nil || len(code) > maxHighlightBytes {
		return html.EscapeString(code)
	}
	it, err := chroma.Coalesce(lexer).Tokenise(nil, code)
	if err != nil {
		return html.EscapeString(code)
	}
	var b strings.Builder
	for _, t := range it.Tokens() {
		cls := tokenClass(t.Type)
		if cls == "" {
			b.WriteString(html.EscapeString(t.Value))
			continue
		}
		fmt.Fprintf(&b, `<span class="hl-%s">%s</span>`, cls, html.EscapeString(t.Value))
	}
	return b.String()
}

// tokenClass is the class of a token type, or of the nearest type it is a
// kind of.
func tokenClass(t chroma.TokenType) string {
	for _, tt := range []chroma.TokenType{t, t.SubCategory(), t.Category()} {
		if cls, ok := chroma.StandardTypes[tt]; ok && tt.Category() != chroma.Text { // text and spaces stay plain
			return cls
		}
	}
	return ""
}

// codeRenderer draws fenced code blocks highlighted for their language.
type codeRenderer struct{}

func (codeRenderer) RegisterFuncs(reg renderer.NodeRendererFuncRegisterer) {
	reg.Register(ast.KindFencedCodeBlock, func(w util.BufWriter, src []byte, node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		n := node.(*ast.FencedCodeBlock)
		lang := string(n.Language(src))
		var code strings.Builder
		for i := range n.Lines().Len() {
			seg := n.Lines().At(i)
			code.Write(seg.Value(src))
		}
		_, _ = w.WriteString("<pre><code")
		if lang != "" {
			_, _ = w.WriteString(` class="language-` + html.EscapeString(lang) + `"`)
		}
		_, _ = w.WriteString(">" + highlight(lexerFor(lang), code.String()) + "</code></pre>\n")
		return ast.WalkSkipChildren, nil
	})
}

// lexerFor is the lexer of a fenced block's language, nil for none.
func lexerFor(lang string) chroma.Lexer {
	if lang == "" {
		return nil
	}
	return lexers.Get(lang)
}

// lexerForFile is the lexer of a file by its name, nil for none.
func lexerForFile(name string) chroma.Lexer {
	return lexers.Match(name)
}

// highlightCSS colours the hl- classes: GitHub's colours, light and dark as
// the kit's theme is.
func highlightCSS() []byte {
	var b strings.Builder
	b.WriteString("/* Code highlighting, from chroma's github and github-dark styles. */\n")
	writeStyle(&b, "", styles.Get("github"))
	b.WriteString("@media (prefers-color-scheme: dark) {\n")
	writeStyle(&b, `:root:not([data-theme="light"]) `, styles.Get("github-dark"))
	b.WriteString("}\n")
	writeStyle(&b, `:root[data-theme="dark"] `, styles.Get("github-dark"))
	return []byte(b.String())
}

func writeStyle(b *strings.Builder, scope string, s *chroma.Style) {
	if scope != "" {
		// What the light style sets and this one does not is the text's.
		fmt.Fprintf(b, `%s[class^="hl-"] { color: inherit; font-weight: inherit; font-style: inherit; text-decoration: inherit; }`+"\n", scope)
	}
	bg := s.Get(chroma.Background)
	types := make([]chroma.TokenType, 0, len(chroma.StandardTypes))
	for t := range chroma.StandardTypes {
		if t > 0 && t.Category() != chroma.Text { // tokens, not the page around them
			types = append(types, t)
		}
	}
	slices.Sort(types)
	for _, t := range types {
		e := s.Get(t)
		var decl []string
		if e.Colour.IsSet() && e.Colour != bg.Colour {
			decl = append(decl, "color: "+e.Colour.String())
		}
		if e.Bold == chroma.Yes {
			decl = append(decl, "font-weight: bold")
		}
		if e.Italic == chroma.Yes {
			decl = append(decl, "font-style: italic")
		}
		if e.Underline == chroma.Yes {
			decl = append(decl, "text-decoration: underline")
		}
		if len(decl) > 0 {
			fmt.Fprintf(b, "%s.hl-%s { %s; }\n", scope, chroma.StandardTypes[t], strings.Join(decl, "; "))
		}
	}
}
