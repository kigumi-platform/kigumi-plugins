package main

import (
	"html"
	"strings"

	"github.com/alecthomas/chroma/v2"
	"github.com/alecthomas/chroma/v2/lexers"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/renderer"
	"github.com/yuin/goldmark/util"
)

// maxHighlightBytes is the most code highlighted at once; more is shown
// plain. Lexers are regular expressions, and the code is a page author's.
const maxHighlightBytes = 128 << 10

// highlight is code as HTML, its tokens in spans of the kit's highlight
// groups (k-hl-*), which kit.css colours, so the entity tab's kit copy keeps
// them. Code no lexer knows, or too much of it, is escaped only.
func highlight(lexer chroma.Lexer, code string) string {
	if lexer == nil || len(code) > maxHighlightBytes {
		return html.EscapeString(code)
	}
	it, err := chroma.Coalesce(lexer).Tokenise(nil, code)
	if err != nil {
		return html.EscapeString(code)
	}
	var b strings.Builder
	group, text := "", ""
	flush := func() {
		if group == "" {
			b.WriteString(html.EscapeString(text))
		} else if text != "" {
			b.WriteString(`<span class="k-hl-` + group + `">` + html.EscapeString(text) + `</span>`)
		}
	}
	for _, t := range it.Tokens() {
		g := tokenGroup(t.Type)
		if g != group {
			flush()
			group, text = g, ""
		}
		text += t.Value
	}
	flush()
	return b.String()
}

// tokenGroup is the kit's highlight group of a token type, "" for plain.
func tokenGroup(t chroma.TokenType) string {
	switch t {
	case chroma.KeywordConstant, chroma.NameConstant, chroma.NameEntity, chroma.NameLabel:
		return "constant"
	case chroma.KeywordType, chroma.NameClass, chroma.NameException, chroma.NameNamespace:
		return "type"
	case chroma.NameFunction, chroma.NameFunctionMagic, chroma.NameBuiltin, chroma.NameBuiltinPseudo, chroma.NameDecorator:
		return "function"
	case chroma.NameTag:
		return "tag"
	case chroma.NameAttribute:
		return "attribute"
	case chroma.OperatorWord, chroma.CommentPreproc, chroma.CommentPreprocFile:
		return "keyword"
	case chroma.GenericInserted:
		return "inserted"
	case chroma.GenericDeleted:
		return "deleted"
	case chroma.GenericHeading, chroma.GenericSubheading:
		return "heading"
	}
	switch t.SubCategory() {
	case chroma.NameVariable:
		return "variable"
	case chroma.LiteralString:
		return "string"
	case chroma.LiteralNumber:
		return "number"
	}
	switch t.Category() {
	case chroma.Keyword:
		return "keyword"
	case chroma.Comment:
		return "comment"
	case chroma.Literal:
		return "number"
	}
	return ""
}

// codeRenderer draws fenced code blocks highlighted for their language.
type codeRenderer struct{}

func (codeRenderer) RegisterFuncs(reg renderer.NodeRendererFuncRegisterer) {
	reg.Register(kindDiagram, renderDiagram)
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
		if lang == "mermaid" {
			// Drawn by docs.js in the reader's browser; the source stays as
			// code for the entity tab, search, and when it cannot be drawn.
			_, _ = w.WriteString(`<figure class="doc-diagram" data-diagram="mermaid"><pre><code class="language-mermaid">` +
				highlight(lexerFor(lang), code.String()) + "</code></pre></figure>\n")
			return ast.WalkSkipChildren, nil
		}
		_, _ = w.WriteString("<pre><code")
		if lang != "" {
			_, _ = w.WriteString(` class="language-` + html.EscapeString(lang) + `"`)
		}
		_, _ = w.WriteString(">" + highlight(lexerFor(lang), code.String()) + "</code></pre>\n")
		return ast.WalkSkipChildren, nil
	})
}

// renderDiagram draws a diagram a provider draws: its image, light, which
// docs.js and the Docs tab switch to dark with the page, and its source for
// Source and the reader without images.
func renderDiagram(w util.BufWriter, src []byte, node ast.Node, entering bool) (ast.WalkStatus, error) {
	if !entering {
		return ast.WalkContinue, nil
	}
	n := node.(*diagramBlock)
	lang := html.EscapeString(n.lang)
	_, _ = w.WriteString(`<figure class="doc-diagram" data-diagram="` + lang + `"><img src="` + html.EscapeString(n.href) +
		`" alt="` + lang + ` diagram" loading="lazy"><pre hidden><code class="language-` + lang + `">` +
		highlight(lexerFor(n.lang), n.source) + "</code></pre></figure>\n")
	return ast.WalkSkipChildren, nil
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
