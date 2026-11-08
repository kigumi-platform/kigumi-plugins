package main

import (
	"bytes"
	"html"
	"regexp"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/renderer"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

// Admonitions are callouts, written as in mkdocs (Material):
//
//	!!! warning "Before you start"
//	    Indented content, Markdown.
//
// ??? makes one that opens on a click, ???+ one open at first. GitHub's alerts
// are the same: a quote that starts with [!NOTE], [!TIP], [!IMPORTANT],
// [!WARNING] or [!CAUTION]. Both are drawn with the kit's banner, so the
// entity tab's kit copy keeps them.

var kindAdmonition = ast.NewNodeKind("Admonition")

// admonition is a callout. Its children are its content.
type admonition struct {
	ast.BaseBlock
	tone        string // the kit's tone: info, ok, warning, danger, "" for none
	title       string // "" for none
	collapsible bool
	open        bool
}

func (n *admonition) Kind() ast.NodeKind { return kindAdmonition }

func (n *admonition) Dump(src []byte, level int) {
	ast.DumpHelper(n, src, level, map[string]string{"tone": n.tone, "title": n.title}, nil)
}

// admonitionTones are mkdocs Material's types and their aliases, by tone.
// Other types are drawn without one.
var admonitionTones = map[string]string{
	"note": "info", "info": "info", "todo": "info", "abstract": "info", "summary": "info", "tldr": "info",
	"question": "info", "help": "info", "faq": "info", "important": "info",
	"tip": "ok", "hint": "ok", "success": "ok", "check": "ok", "done": "ok",
	"warning": "warning", "caution": "warning", "attention": "warning",
	"danger": "danger", "error": "danger", "failure": "danger", "fail": "danger", "missing": "danger", "bug": "danger",
}

// newAdmonition is a callout of the type, titled with it when title is nil.
func newAdmonition(typ string, title *string) *admonition {
	typ = strings.ToLower(typ)
	n := &admonition{tone: admonitionTones[typ], title: strings.ToUpper(typ[:1]) + typ[1:]}
	if title != nil {
		n.title = *title
	}
	return n
}

// admonitionRE is the line that starts one: the marker, the type, any more
// classes (mkdocs' "inline end" and the like, which are ignored), and the
// title.
var admonitionRE = regexp.MustCompile(`^(!!!|\?\?\?\+?)[ \t]+([A-Za-z][A-Za-z0-9_-]*)(?:[ \t]+[A-Za-z][A-Za-z0-9_-]*)*(?:[ \t]+"([^"]*)")?[ \t]*$`)

type admonitionParser struct{}

func (admonitionParser) Trigger() []byte { return []byte{'!', '?'} }

func (admonitionParser) Open(parent ast.Node, reader text.Reader, pc parser.Context) (ast.Node, parser.State) {
	line, _ := reader.PeekLine()
	m := admonitionRE.FindSubmatch(bytes.TrimSpace(line))
	if m == nil {
		return nil, parser.NoChildren
	}
	var title *string
	if m[3] != nil { // "" is no title
		t := string(m[3])
		title = &t
	}
	n := newAdmonition(string(m[2]), title)
	n.collapsible = m[1][0] == '?'
	n.open = string(m[1]) == "???+"
	if n.collapsible && n.title == "" {
		n.title = newAdmonition(string(m[2]), nil).title // a summary needs a title
	}
	reader.AdvanceToEOL()
	return n, parser.HasChildren
}

// Continue takes the lines indented by four or more, and blank lines.
func (admonitionParser) Continue(node ast.Node, reader text.Reader, pc parser.Context) parser.State {
	line, _ := reader.PeekLine()
	if util.IsBlank(line) {
		reader.AdvanceToEOL()
		return parser.Continue | parser.HasChildren
	}
	if indent, _ := util.IndentWidth(line, reader.LineOffset()); indent < 4 {
		return parser.Close
	}
	pos, padding := util.IndentPosition(line, reader.LineOffset(), 4)
	reader.AdvanceAndSetPadding(pos, padding)
	return parser.Continue | parser.HasChildren
}

func (admonitionParser) Close(node ast.Node, reader text.Reader, pc parser.Context) {}
func (admonitionParser) CanInterruptParagraph() bool                                { return false }
func (admonitionParser) CanAcceptIndentedLine() bool                                { return false }

// alertRE is the first line of a GitHub alert.
var alertRE = regexp.MustCompile(`^\[!(?i:(note|tip|important|warning|caution))\][ \t]*$`)

// alertTransformer turns GitHub's alerts into callouts. GitHub draws a
// caution in red.
type alertTransformer struct{}

func (alertTransformer) Transform(doc *ast.Document, reader text.Reader, pc parser.Context) {
	src := reader.Source()
	var quotes []*ast.Blockquote
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if q, ok := n.(*ast.Blockquote); ok && entering {
			quotes = append(quotes, q)
		}
		return ast.WalkContinue, nil
	})
	for _, q := range quotes {
		p, ok := q.FirstChild().(*ast.Paragraph)
		if !ok || p.Lines().Len() == 0 {
			continue
		}
		first := p.Lines().At(0)
		m := alertRE.FindSubmatch(bytes.TrimSpace(first.Value(src)))
		if m == nil {
			continue
		}
		a := newAdmonition(string(m[1]), nil)
		if a.title == "Caution" {
			a.tone = "danger"
		}
		// Drop the marker: the paragraph's text on its first line.
		for c := p.FirstChild(); c != nil; {
			t, ok := c.(*ast.Text)
			if !ok || t.Segment.Start >= first.Stop {
				break
			}
			next := c.NextSibling()
			p.RemoveChild(p, c)
			c = next
		}
		if p.ChildCount() == 0 {
			q.RemoveChild(q, p)
		}
		moveChildren(q, a)
		q.Parent().ReplaceChild(q.Parent(), q, a)
	}
}

type admonitionRenderer struct{}

func (admonitionRenderer) RegisterFuncs(reg renderer.NodeRendererFuncRegisterer) {
	reg.Register(kindAdmonition, func(w util.BufWriter, src []byte, node ast.Node, entering bool) (ast.WalkStatus, error) {
		n := node.(*admonition)
		tag := "div"
		if n.collapsible {
			tag = "details"
		}
		if !entering {
			_, _ = w.WriteString("</" + tag + ">\n")
			return ast.WalkContinue, nil
		}
		class := "k-banner doc-admonition"
		if n.tone != "" {
			class += " k-tone-" + n.tone
		}
		_, _ = w.WriteString("<" + tag + ` class="` + class + `"`)
		if n.open {
			_, _ = w.WriteString(" open")
		}
		_, _ = w.WriteString(">\n")
		switch {
		case n.collapsible:
			_, _ = w.WriteString("<summary><strong>" + html.EscapeString(n.title) + "</strong></summary>\n")
		case n.title != "":
			_, _ = w.WriteString(`<p class="doc-admonition-title"><strong>` + html.EscapeString(n.title) + "</strong></p>\n")
		}
		return ast.WalkContinue, nil
	})
}

// admonitions adds both kinds of callout to a goldmark.
type admonitions struct{}

func (admonitions) Extend(m goldmark.Markdown) {
	m.Parser().AddOptions(
		parser.WithBlockParsers(util.Prioritized(admonitionParser{}, 100)),
		parser.WithASTTransformers(util.Prioritized(alertTransformer{}, 100)),
	)
	m.Renderer().AddOptions(renderer.WithNodeRenderers(util.Prioritized(admonitionRenderer{}, 100)))
}
