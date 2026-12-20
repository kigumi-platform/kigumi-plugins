// Package pager draws the kit's pager on a page made on the server, such as
// the catalog's list, the same as ui-shell's pager.js draws it in the
// browser:
//
//	Showing 51–100 of 307   Rows [50]   ‹ 1 2 [3] 4 5 … 7 ›
//
// Pages are links, so a page can be bookmarked, opened in a new tab and
// read without JavaScript. Its words and pages are pager.js's: a test holds
// the two to the same answers.
package pager

import (
	"fmt"
	"html/template"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// Sizes are the rows a page may hold, as the pager offers them.
var Sizes = []int{25, 50, 100, 200}

// Gap stands for the pages left out between two shown, in Items.
const Gap = 0

// RangeText says which rows are shown: "Showing 101–200 of 1,234", "of
// 10,000+" when the total is capped (at least that many), and no "of" when
// total is negative, not known. start is the first row's place, from 0.
func RangeText(start, count, total int, capped bool) string {
	plus := ""
	if capped {
		plus = "+"
	}
	if count <= 0 {
		if total > 0 {
			return "None here, of " + number(total) + plus
		}
		return "None"
	}
	r := "Showing " + number(start+1) + "–" + number(start+count)
	if total < 0 {
		return r
	}
	return r + " of " + number(total) + plus
}

// number writes n with commas between thousands, as en-US does.
func number(n int) string {
	s := strconv.Itoa(n)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	var b strings.Builder
	for i, c := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}

// Items are the pages to draw for page (from 1) of pages: every page when
// there are 7 or fewer, else the first, the last and those around page,
// with Gap where some are left out; with more, pages beyond the last are
// not known yet, so a Gap follows it.
func Items(page, pages int, more bool) []int {
	var out []int
	if pages <= 7 {
		for i := 1; i <= pages; i++ {
			out = append(out, i)
		}
	} else {
		from, to := max(2, page-1), min(pages-1, page+1)
		if page <= 4 {
			from, to = 2, 5
		}
		if page >= pages-3 {
			from, to = pages-4, pages-1
		}
		out = append(out, 1)
		if from > 2 {
			out = append(out, Gap)
		}
		for i := from; i <= to; i++ {
			out = append(out, i)
		}
		if to < pages-1 {
			out = append(out, Gap)
		}
		out = append(out, pages)
	}
	if more {
		out = append(out, Gap)
	}
	return out
}

// Pager is one list's pager, for a list that knows its total.
type Pager struct {
	Page  int // the page shown, from 1
	Size  int // rows a page holds
	Total int // rows in the list
	Count int // rows on the page shown

	// Query is the page's query, kept in its links: its filters, without
	// PageParam and SizeParam.
	Query url.Values
	// Path is the page's path, before the query.
	Path string
	// Label names the list for assistive technology, such as "Pages of
	// entities"; default "Pages".
	Label string
	// DefaultSize is the size left out of links; with Size different, it
	// is put in them as SizeParam.
	DefaultSize int
	// NoSize leaves out the Rows choice.
	NoSize bool
}

// PageParam and SizeParam are the query parameters links set: the page,
// from 1, and the rows a page holds.
const (
	PageParam = "page"
	SizeParam = "limit"
)

// Parse reads the page and the size from q: the page from 1, a bad one 1;
// the size one of Sizes, def when it is absent or not one of them.
func Parse(q url.Values, def int) (page, size int) {
	page, size = 1, def
	if n, err := strconv.Atoi(q.Get(PageParam)); err == nil && n > 1 {
		page = n
	}
	if n, err := strconv.Atoi(q.Get(SizeParam)); err == nil && slices.Contains(Sizes, n) {
		size = n
	}
	return page, size
}

// Pages is how many pages the list has, at least one.
func (p Pager) Pages() int {
	if p.Size <= 0 {
		return 1
	}
	return max(1, (p.Total+p.Size-1)/p.Size)
}

// Href is the link to page n.
func (p Pager) Href(n int) string {
	q := url.Values{}
	for k, v := range p.Query {
		if k != PageParam && k != SizeParam {
			q[k] = v
		}
	}
	if n > 1 {
		q.Set(PageParam, strconv.Itoa(n))
	}
	if p.Size != p.DefaultSize && p.DefaultSize > 0 {
		q.Set(SizeParam, strconv.Itoa(p.Size))
	}
	if len(q) == 0 {
		return p.Path
	}
	return p.Path + "?" + q.Encode()
}

// HTML is the pager's markup, the same as pager.js draws, with links for
// pages. The Rows choice is a form the shell submits on change
// (data-k-autosubmit), with a button for pages seen without JavaScript.
func (p Pager) HTML() template.HTML {
	esc := template.HTMLEscapeString
	label := p.Label
	if label == "" {
		label = "Pages"
	}
	pages := p.Pages()
	page := min(max(p.Page, 1), max(pages, p.Page))
	var b strings.Builder
	fmt.Fprintf(&b, `<nav class="k-pager" aria-label="%s">`, esc(label))
	fmt.Fprintf(&b, `<span class="k-pager-range" aria-live="polite">%s</span>`,
		esc(RangeText((page-1)*p.Size, p.Count, p.Total, false)))
	if !p.NoSize {
		fmt.Fprintf(&b, `<form method="get" action="%s" data-k-autosubmit>`, esc(p.Path))
		keys := make([]string, 0, len(p.Query))
		for k := range p.Query {
			if k != PageParam && k != SizeParam {
				keys = append(keys, k)
			}
		}
		slices.Sort(keys)
		for _, k := range keys {
			for _, v := range p.Query[k] {
				fmt.Fprintf(&b, `<input type="hidden" name="%s" value="%s">`, esc(k), esc(v))
			}
		}
		fmt.Fprintf(&b, `<label>Rows <select class="k-small" name="%s" aria-label="Rows per page">`, SizeParam)
		choices := Sizes
		if !slices.Contains(choices, p.Size) {
			choices = append(slices.Clone(choices), p.Size)
			slices.Sort(choices)
		}
		for _, v := range choices {
			sel := ""
			if v == p.Size {
				sel = " selected"
			}
			fmt.Fprintf(&b, `<option value="%d"%s>%d</option>`, v, sel, v)
		}
		b.WriteString(`</select></label><noscript><button type="submit" class="secondary k-small">Show</button></noscript></form>`)
	}
	b.WriteString(`<span class="k-pager-pages">`)
	link := func(text string, n int, enabled bool, aria, rel string) {
		if !enabled {
			fmt.Fprintf(&b, `<span class="k-pager-link" aria-disabled="true" aria-label="%s" title="%s">%s</span>`, aria, aria, text)
			return
		}
		if rel != "" {
			rel = ` rel="` + rel + `"`
		}
		fmt.Fprintf(&b, `<a class="k-pager-link" href="%s"%s aria-label="%s" title="%s">%s</a>`, esc(p.Href(n)), rel, aria, aria, text)
	}
	link("‹", page-1, page > 1, "Previous page", "prev")
	for _, it := range Items(page, pages, false) {
		switch {
		case it == Gap:
			b.WriteString(`<span class="k-pager-gap" aria-hidden="true">…</span>`)
		case it == page:
			fmt.Fprintf(&b, `<a class="k-pager-link" href="%s" aria-current="page" aria-label="Page %d">%d</a>`, esc(p.Href(it)), it, it)
		default:
			link(strconv.Itoa(it), it, true, "Page "+strconv.Itoa(it), "")
		}
	}
	link("›", page+1, page < pages, "Next page", "next")
	b.WriteString(`</span></nav>`)
	return template.HTML(b.String())
}
