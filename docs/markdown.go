package main

import (
	"bytes"
	"net/url"
	"path"
	"strconv"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/renderer"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

// Pages are untrusted: whoever can write to a source writes them. goldmark
// leaves raw HTML out and drops javascript:, data: and the like, attribute
// syntax is off, and every link and image goes through rewrite, which lets
// through only links to the site's own pages and files, plain web and mail
// links, and doc: and entity: links, which are checked for each user when the
// page is served (see xrefRE).
var md = goldmark.New(
	goldmark.WithExtensions(extension.GFM, extension.Footnote, extension.DefinitionList, admonitions{}),
	goldmark.WithParserOptions(parser.WithAutoHeadingID()),
	goldmark.WithRendererOptions(renderer.WithNodeRenderers(util.Prioritized(codeRenderer{}, 100))),
)

// xrefScheme marks a doc: or entity: link in rendered HTML; the number is its
// index in the page's xrefs. Pages cannot write it: rewrite turns links with
// other schemes into plain text.
const xrefScheme = "kigumi-xref:"

// heading is an entry of a page's "On this page".
type heading struct {
	Level int    `json:"level"` // 2 or 3
	ID    string `json:"id"`
	Text  string `json:"text"`
}

// rendered is a page turned into HTML.
type rendered struct {
	title    string // the first level-1 heading, if any
	html     []byte
	toc      []heading
	xrefs    []string // doc: and entity: links, as written
	links    []string // files of the site it links to
	broken   []string // links to nothing the site serves, as written
	sections []section
}

// section is a part of a page, for search: what is below one of its level 2
// or 3 headings, or above the first.
type section struct {
	ID      string // the heading's id; "" above the first heading
	Heading string
	Text    string // its prose, with its spacing collapsed
	Code    string // its code blocks
}

// linker turns a page's relative links into the site's URLs.
type linker interface {
	// resolve answers the URL of a file or folder of the site, by its path
	// relative to the site's root, and whether it is a page.
	resolve(target string) (href string, ok bool)
}

// outsider is a linker that knows where links that leave the source go:
// the doc: link of a target, by its path relative to the site's root.
type outsider interface {
	outside(target string) (xref string, ok bool)
}

// imageSizer is a linker that knows the size of images that have none of
// their own.
type imageSizer interface {
	imageSize(target string) (w, h int, ok bool)
}

// render turns the Markdown page at file (relative to the site's root) into
// HTML, with its links resolved by l.
func render(src []byte, file string, lk linker) *rendered {
	out := &rendered{}
	doc := md.Parser().Parse(text.NewReader(src))
	var links, images, blocks []ast.Node
	ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch n := n.(type) {
		case *ast.Heading:
			t := plainText(n, src)
			if n.Level == 1 && out.title == "" {
				out.title = t
			}
			if id, ok := n.AttributeString("id"); ok && (n.Level == 2 || n.Level == 3) {
				if b, ok := id.([]byte); ok {
					out.toc = append(out.toc, heading{n.Level, string(b), t})
				}
			}
		case *ast.Link:
			links = append(links, n)
		case *ast.Image:
			images = append(images, n)
		case *ast.FencedCodeBlock:
			blocks = append(blocks, n)
		}
		return ast.WalkContinue, nil
	})
	if dg, ok := lk.(diagrammer); ok {
		for _, n := range blocks {
			b := n.(*ast.FencedCodeBlock)
			lang := string(b.Language(src))
			var code strings.Builder
			for i := range b.Lines().Len() {
				seg := b.Lines().At(i)
				code.Write(seg.Value(src))
			}
			if href, ok := dg.diagramHref(lang, code.String()); ok {
				b.Parent().ReplaceChild(b.Parent(), b, &diagramBlock{lang: lang, source: code.String(), href: href})
			}
		}
	}
	for _, n := range links {
		l := n.(*ast.Link)
		dest, keep := rewrite(out, string(l.Destination), file, lk)
		if !keep {
			unwrap(l)
			continue
		}
		l.Destination = []byte(dest)
		if strings.HasPrefix(dest, "http://") || strings.HasPrefix(dest, "https://") {
			l.SetAttributeString("rel", []byte("noopener noreferrer"))
		}
	}
	for _, n := range images {
		img := n.(*ast.Image)
		dest := string(img.Destination)
		if isExternal(dest) {
			// Images come from the site only (the CSP says so too): a page
			// cannot make readers' browsers call out. Link to it instead.
			if u, err := url.Parse(dest); err == nil && (u.Scheme == "http" || u.Scheme == "https") {
				link := ast.NewLink()
				link.Destination = []byte(dest)
				link.SetAttributeString("rel", []byte("noopener noreferrer"))
				moveChildren(img, link)
				img.Parent().ReplaceChild(img.Parent(), img, link)
				continue
			}
			unwrap(img)
			continue
		}
		href, ok := resolveRel(out, dest, file, lk)
		if !ok {
			unwrap(img)
			continue
		}
		img.Destination = []byte(href)
		if sz, ok := lk.(imageSizer); ok {
			if w, h, ok := sz.imageSize(out.links[len(out.links)-1]); ok {
				img.SetAttributeString("width", []byte(strconv.Itoa(w)))
				img.SetAttributeString("height", []byte(strconv.Itoa(h)))
			}
		}
	}
	out.sections = pageSections(doc, src)
	var buf bytes.Buffer
	if err := md.Renderer().Render(&buf, src, doc); err != nil {
		buf.Reset()
	}
	out.html = buf.Bytes()
	return out
}

// pageSections splits a page into its sections, once its links are
// rewritten: a link the page shows as text is text. Its level 1 heading is
// its title, not text.
func pageSections(doc ast.Node, src []byte) []section {
	out := []section{{}}
	var text, code strings.Builder
	end := func() {
		s := &out[len(out)-1]
		s.Text, s.Code = strings.Join(strings.Fields(text.String()), " "), strings.TrimSpace(code.String())
		text.Reset()
		code.Reset()
	}
	ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			if n.Type() == ast.TypeBlock {
				text.WriteByte('\n')
			}
			return ast.WalkContinue, nil
		}
		switch n := n.(type) {
		case *ast.Heading:
			t := plainText(n, src)
			id, _ := n.AttributeString("id")
			if b, ok := id.([]byte); ok && (n.Level == 2 || n.Level == 3) {
				end()
				out = append(out, section{ID: string(b), Heading: t})
			} else if n.Level > 1 {
				text.WriteString(t)
				text.WriteByte('\n')
			}
			return ast.WalkSkipChildren, nil
		case *diagramBlock:
			code.WriteString(n.source)
			code.WriteByte('\n')
			return ast.WalkSkipChildren, nil
		case *ast.FencedCodeBlock, *ast.CodeBlock:
			lines := n.Lines()
			for i := range lines.Len() {
				seg := lines.At(i)
				code.Write(seg.Value(src))
			}
			code.WriteByte('\n')
			return ast.WalkSkipChildren, nil
		case *ast.Text:
			text.Write(n.Segment.Value(src))
			if n.SoftLineBreak() || n.HardLineBreak() {
				text.WriteByte(' ')
			}
		case *ast.String:
			text.Write(n.Value)
		}
		return ast.WalkContinue, nil
	})
	end()
	return out
}

// rewrite answers the destination a link keeps, or false to show its text
// only.
func rewrite(out *rendered, dest, file string, lk linker) (string, bool) {
	switch {
	case dest == "":
		return "", false
	case strings.HasPrefix(dest, "#"):
		return dest, true
	}
	u, err := url.Parse(dest)
	if err != nil {
		out.broken = append(out.broken, dest)
		return "", false
	}
	switch u.Scheme {
	case "http", "https", "mailto":
		return dest, true
	case "doc", "entity":
		out.xrefs = append(out.xrefs, dest)
		return xrefScheme + strconv.Itoa(len(out.xrefs)-1), true
	case "":
		if u.Host != "" { // //host/path
			return "", false
		}
		return resolveRel(out, dest, file, lk)
	}
	return "", false
}

// resolveRel resolves a relative link of the page at file: a path from the
// page's folder, or from the site's root when it starts with "/".
func resolveRel(out *rendered, dest, file string, lk linker) (string, bool) {
	p, frag, _ := strings.Cut(dest, "#")
	p, _, _ = strings.Cut(p, "?")
	unescaped, err := url.PathUnescape(p)
	if err != nil {
		out.broken = append(out.broken, dest)
		return "", false
	}
	var target string
	if strings.HasPrefix(unescaped, "/") {
		target = path.Clean(unescaped)[1:]
	} else {
		target = path.Join(path.Dir(file), unescaped)
	}
	if target == ".." || strings.HasPrefix(target, "../") {
		if o, ok := lk.(outsider); ok {
			if x, ok := o.outside(target); ok {
				if frag != "" {
					x += "#" + frag
				}
				out.xrefs = append(out.xrefs, x)
				return xrefScheme + strconv.Itoa(len(out.xrefs)-1), true
			}
		}
		out.broken = append(out.broken, dest)
		return "", false
	}
	if target == "." {
		target = ""
	}
	href, ok := lk.resolve(target)
	if !ok {
		out.broken = append(out.broken, dest)
		return "", false
	}
	out.links = append(out.links, target)
	if frag != "" {
		href += "#" + url.PathEscape(frag)
	}
	return href, true
}

func isExternal(dest string) bool {
	u, err := url.Parse(dest)
	return err != nil || u.Scheme != "" || u.Host != ""
}

// unwrap replaces n with its children: a link shown as its text, an image
// as its alt text.
func unwrap(n ast.Node) {
	parent := n.Parent()
	if parent == nil {
		return
	}
	for c := n.FirstChild(); c != nil; {
		next := c.NextSibling()
		parent.InsertBefore(parent, n, c)
		c = next
	}
	parent.RemoveChild(parent, n)
}

func moveChildren(from, to ast.Node) {
	for c := from.FirstChild(); c != nil; {
		next := c.NextSibling()
		to.AppendChild(to, c)
		c = next
	}
}

// plainText is the text of n, without markup.
func plainText(n ast.Node, src []byte) string {
	var b strings.Builder
	ast.Walk(n, func(c ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch c := c.(type) {
		case *ast.Text:
			b.Write(c.Segment.Value(src))
			if c.SoftLineBreak() || c.HardLineBreak() {
				b.WriteByte(' ')
			}
		case *ast.String:
			b.Write(c.Value)
		case *ast.CodeSpan:
			for g := c.FirstChild(); g != nil; g = g.NextSibling() {
				if t, ok := g.(*ast.Text); ok {
					b.Write(t.Segment.Value(src))
				}
			}
			return ast.WalkSkipChildren, nil
		}
		return ast.WalkContinue, nil
	})
	return strings.TrimSpace(b.String())
}
