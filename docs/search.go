package main

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/kljensen/snowball/english"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
)

// Search is an inverted index of the docs' pages, kept in memory and built
// as the plugin, of every doc. What a user finds is limited when they search
// to the docs they may read, so the index itself is never filtered.
const (
	defaultIndexMax = 256 << 20 // what the index keeps of all docs (config index.maxSize); a doc past it is not searchable
	maxSnippetText  = 16 << 10  // text of a section kept to show around a match
	maxTokenRunes   = 64        // longer words are not indexed
	maxQueryRunes   = 200
	maxQueryTerms   = 16
	maxPrefixTerms  = 64 // words a prefix stands for
	maxResults      = 50
	snippetRunes    = 220

	// A word of a query with no match also finds the words this many edits
	// from it (a letter added, left out, changed or two swapped): one for
	// words of minTypoRunes letters or more, two from minTypo2Runes.
	minTypoRunes  = 4
	minTypo2Runes = 8

	// How much a word counts by where it is.
	weightTitle   = 5
	weightHeading = 3
	weightText    = 1
	weightCode    = 0.5

	// BM25.
	bm25K1 = 1.2
	bm25B  = 0.75
)

// isCJK reports whether r is written without spaces between words: Chinese,
// Japanese and Korean, which are indexed as pairs of characters.
func isCJK(r rune) bool {
	return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul) || r == 'ー'
}

// isWordRune reports whether r is part of a word outside CJK text.
func isWordRune(r rune) bool {
	return !isCJK(r) && (unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r))
}

// fold lowercases r and makes full-width letters and digits plain ones.
func fold(r rune) rune {
	if r >= 0xFF01 && r <= 0xFF5E {
		r -= 0xFEE0
	}
	return unicode.ToLower(r)
}

// tokens calls emit with the words of s: runs of letters and digits,
// lowercased, and in CJK text each pair of characters (a character alone
// when it is the only one).
func tokens(s string, emit func(tok string)) {
	var word, cjk []rune
	endWord := func() {
		if len(word) > 0 && len(word) <= maxTokenRunes {
			emit(string(word))
		}
		word = word[:0]
	}
	endCJK := func() {
		if len(cjk) == 1 {
			emit(string(cjk))
		}
		for i := 0; i+1 < len(cjk); i++ {
			emit(string(cjk[i : i+2]))
		}
		cjk = cjk[:0]
	}
	for _, r := range s {
		r = fold(r)
		switch {
		case isCJK(r):
			endWord()
			cjk = append(cjk, r)
		case isWordRune(r):
			endCJK()
			word = append(word, r)
		default:
			endWord()
			endCJK()
		}
	}
	endWord()
	endCJK()
}

// stem is what a word is indexed by: an English word its stem, so that
// "restarting" finds "restart"; any other word itself.
func stem(w string) string {
	for i := 0; i < len(w); i++ {
		if c := w[i]; c < 'a' || c > 'z' {
			return w
		}
	}
	return english.Stem(w, false)
}

// queryTerm is a word of a query. A prefix one matches every word it starts:
// the last word, unless the query ends with a space, so that results come
// while it is typed, and a CJK character alone.
type queryTerm struct {
	text   string
	prefix bool
}

// query is a parsed query: its words, and its CJK words, which a page must
// have as they are, not only their pairs of characters.
type query struct {
	terms []queryTerm
	runs  []string
}

func parseQuery(q string) query {
	var out query
	tokens(q, func(t string) {
		if len(out.terms) < maxQueryTerms && !slices.ContainsFunc(out.terms, func(o queryTerm) bool { return o.text == t }) {
			r := []rune(t)
			out.terms = append(out.terms, queryTerm{t, len(r) == 1 && isCJK(r[0])})
		}
	})
	if last := []rune(strings.TrimSpace(q)); len(out.terms) > 0 && len(last) > 0 && len(last) == len([]rune(q)) {
		out.terms[len(out.terms)-1].prefix = true
	}
	var run []rune
	endRun := func() {
		if len(run) > 2 && !slices.Contains(out.runs, string(run)) {
			out.runs = append(out.runs, string(run))
		}
		run = run[:0]
	}
	for _, r := range q {
		if r = fold(r); isCJK(r) {
			run = append(run, r)
		} else {
			endRun()
		}
	}
	endRun()
	return out
}

// docIndex is the index of one doc at one revision of its source.
type docIndex struct {
	source string
	etag   string // of the tree it was built from
	// siblings are the entity's when it was built (siblingsKey); broken
	// counts its links to nothing, for LinksResolved.
	siblings string
	broken   int
	// files are its files and folders ("a/"), and docLinks its pages' doc:
	// links, so links between docs are checked once every doc is indexed.
	files    map[string]bool
	docLinks []docLink
	pages    []indexPage
	secs     []indexSection
	terms    map[string][]posting // by stem
	words    []string             // the words as written, sorted, for prefixes and typos
	stems    map[string]string    // a word's stem, where it differs
	avgLen   float64
	size     int64
}

type indexPage struct {
	url   string
	title string
}

type indexSection struct {
	page    int32
	id      string
	heading string
	text    string // for snippets
	length  float32
}

// posting is a section a term is in, and how much it counts there.
type posting struct {
	sec int32
	tf  float32
}

// indexSite indexes a doc's pages, by section: the page's title counts in
// its first section.
func indexSite(st *site, source, etag string) *docIndex {
	x := &docIndex{source: source, etag: etag, siblings: siblingsKey(st.siblings), broken: len(st.problems), docLinks: docLinksOf(st),
		files: map[string]bool{}, terms: map[string][]posting{}, stems: map[string]string{}}
	for f := range st.files {
		x.files[f] = true
	}
	for f := range st.folders {
		x.files[f] = true
	}
	urls := make([]string, 0, len(st.byURL))
	for u := range st.byURL {
		urls = append(urls, u)
	}
	slices.Sort(urls)
	words := map[string]bool{}
	var total float64
	for _, u := range urls {
		p := st.byURL[u]
		pi := int32(len(x.pages))
		x.pages = append(x.pages, indexPage{p.url, p.title})
		x.size += int64(len(p.url) + len(p.title))
		for j, sec := range p.sections {
			si := int32(len(x.secs))
			tf := map[string]float32{}
			var n float32
			add := func(s string, w float32) {
				tokens(s, func(t string) {
					if !words[t] {
						words[t] = true
						if st := stem(t); st != t {
							x.stems[t] = st
						}
						x.size += int64(len(t)) + 32
					}
					tf[x.stemOf(t)] += w
					n += w
				})
			}
			if j == 0 {
				add(p.title, weightTitle)
			}
			add(sec.Heading, weightHeading)
			add(sec.Text, weightText)
			add(sec.Code, weightCode)
			for t, f := range tf {
				if x.terms[t] == nil {
					x.size += int64(len(t)) + 48
				}
				x.terms[t] = append(x.terms[t], posting{si, f})
			}
			text := sec.Text
			if text == "" {
				text = strings.Join(strings.Fields(sec.Code), " ")
			}
			text = truncateRunes(text, maxSnippetText)
			x.secs = append(x.secs, indexSection{pi, sec.ID, sec.Heading, text, n})
			x.size += int64(len(sec.ID)+len(sec.Heading)+len(text)) + 64 + int64(len(tf))*8
			total += float64(n)
		}
	}
	for w := range words {
		x.words = append(x.words, w)
	}
	slices.Sort(x.words)
	if len(x.secs) > 0 {
		x.avgLen = total / float64(len(x.secs))
	}
	return x
}

func (x *docIndex) stemOf(w string) string {
	if s, ok := x.stems[w]; ok {
		return s
	}
	return w
}

// truncateRunes cuts s to at most n bytes, at a character boundary.
func truncateRunes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !isRuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func isRuneStart(b byte) bool { return b&0xC0 != 0x80 }

// matches is where a query term is in a doc, tf by section, and the stems it
// found: its own, those of the words it starts if it is a prefix, or with
// typos those of the words a typo or two from it.
func (x *docIndex) matches(t queryTerm, typos bool) (map[int32]float32, []string) {
	var stems []string
	switch {
	case typos:
		stems = x.near(t.text)
	default:
		stems = []string{stem(t.text)}
		if t.prefix {
			i := sort.SearchStrings(x.words, t.text)
			for n := 0; i < len(x.words) && n < maxPrefixTerms && strings.HasPrefix(x.words[i], t.text); i, n = i+1, n+1 {
				stems = append(stems, x.stemOf(x.words[i]))
			}
		}
	}
	out := map[int32]float32{}
	var found []string
	for _, s := range stems {
		if slices.Contains(found, s) || len(x.terms[s]) == 0 {
			continue
		}
		found = append(found, s)
		for _, p := range x.terms[s] {
			out[p.sec] += p.tf
		}
	}
	return out, found
}

// near lists the stems of the words a typo or two from w: none for short
// words and CJK ones.
func (x *docIndex) near(w string) []string {
	rw := []rune(w)
	if len(rw) < minTypoRunes || slices.ContainsFunc(rw, isCJK) {
		return nil
	}
	k := 1
	if len(rw) >= minTypo2Runes {
		k = 2
	}
	var out []string
	for _, c := range x.words {
		rc := []rune(c)
		if d := len(rc) - len(rw); d > k || -d > k || c == w {
			continue
		}
		if edits(rw, rc, k) <= k {
			out = append(out, x.stemOf(c))
		}
	}
	return out
}

// edits is the number of edits between a and b (letters added, left out,
// changed, or two next to each other swapped), or more than k once it is
// more than k.
func edits(a, b []rune, k int) int {
	prev2 := make([]int, len(b)+1)
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur[0] = i
		low := cur[0]
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
			if i > 1 && j > 1 && a[i-1] == b[j-2] && a[i-2] == b[j-1] {
				cur[j] = min(cur[j], prev2[j-2]+1)
			}
			low = min(low, cur[j])
		}
		if low > k {
			return k + 1
		}
		prev2, prev, cur = prev, cur, prev2
	}
	return prev[len(b)]
}

// searchIndex is the index of every doc, by namespace/name.
type searchIndex struct {
	mu    sync.RWMutex
	docs  map[string]*docIndex
	size  int64
	ready bool // every doc was looked at once
	full  map[string]bool
	max   int64 // what size may be; 0, defaultIndexMax

	metrics *docsMetrics // nil counts nothing
}

func (x *searchIndex) get(key string) *docIndex {
	x.mu.RLock()
	defer x.mu.RUnlock()
	return x.docs[key]
}

// put sets a doc's index, unless the index would grow past its limit;
// then the doc is not searchable.
func (x *searchIndex) put(key string, d *docIndex) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.docs == nil {
		x.docs, x.full = map[string]*docIndex{}, map[string]bool{}
	}
	if old := x.docs[key]; old != nil {
		x.size -= old.size
		delete(x.docs, key)
	}
	limit := cmp.Or(x.max, defaultIndexMax)
	if x.size+d.size > limit {
		if !x.full[key] {
			slog.Warn("docs search: the index is full; this doc is not searchable", "doc", key, "max", limit)
		}
		x.full[key] = true
		x.count()
		return
	}
	delete(x.full, key)
	x.docs[key] = d
	x.size += d.size
	x.count()
}

// setMax changes what the index keeps of all docs, and leaves out docs that
// no longer fit. Those left out are looked at again at the next refresh.
func (x *searchIndex) setMax(n int64) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.max = n
	for _, k := range slices.Sorted(maps.Keys(x.docs)) {
		if x.size <= n {
			break
		}
		slog.Warn("docs search: the index is full; this doc is not searchable", "doc", k, "max", n)
		x.size -= x.docs[k].size
		delete(x.docs, k)
		x.full[k] = true
	}
	x.count()
}

// keep drops the docs not in keys, and marks the index ready.
func (x *searchIndex) keep(keys map[string]bool) {
	x.mu.Lock()
	defer x.mu.Unlock()
	for k, d := range x.docs {
		if !keys[k] {
			x.size -= d.size
			delete(x.docs, k)
		}
	}
	for k := range x.full {
		if !keys[k] {
			delete(x.full, k)
		}
	}
	x.ready = true
	x.count()
}

// docLink is a doc: link of a page, to the doc key (namespace/name) at path.
type docLink struct {
	pageTitle, pageURL string
	xref               string // as written, without the anchor
	key, path          string
}

// docLinksOf answers the doc: links of st's pages that name a path.
func docLinksOf(st *site) []docLink {
	var out []docLink
	for _, u := range slices.Sorted(maps.Keys(st.byURL)) {
		p := st.byURL[u]
		for _, x := range p.xrefs {
			x, _, _ = strings.Cut(x, "#")
			rest, ok := strings.CutPrefix(x, "doc:")
			if !ok {
				continue
			}
			segs := strings.SplitN(rest, "/", 3)
			if len(segs) < 3 || segs[2] == "" {
				continue // the doc itself, which the reader's check covers
			}
			out = append(out, docLink{p.title, p.url, x, segs[0] + "/" + segs[1], segs[2]})
		}
	}
	return out
}

// has reports whether the doc has the file or folder p.
func (d *docIndex) has(p string) bool {
	return d.files[p] || d.files[strings.TrimSuffix(p, "/")+"/"]
}

// crossBroken answers the doc: links of the doc key to a path an indexed doc
// does not have; a link to a doc not indexed is not judged.
func (x *searchIndex) crossBroken(key string) []docLink {
	x.mu.RLock()
	defer x.mu.RUnlock()
	return x.crossBrokenLocked(key)
}

func (x *searchIndex) crossBrokenLocked(key string) []docLink {
	d := x.docs[key]
	if d == nil {
		return nil
	}
	var out []docLink
	for _, l := range d.docLinks {
		if t := x.docs[l.key]; t != nil && !t.has(l.path) {
			out = append(out, l)
		}
	}
	return out
}

// brokenLinks answers how many links of the indexed docs lead nowhere, and
// the docs that have them with their counts, most first.
func (x *searchIndex) brokenLinks() (total int, docs []string) {
	x.mu.RLock()
	defer x.mu.RUnlock()
	type count struct {
		key string
		n   int
	}
	var cs []count
	for k, d := range x.docs {
		if n := d.broken + len(x.crossBrokenLocked(k)); n > 0 {
			total += n
			cs = append(cs, count{k, n})
		}
	}
	slices.SortFunc(cs, func(a, b count) int { return cmp.Or(b.n-a.n, strings.Compare(a.key, b.key)) })
	for _, c := range cs {
		docs = append(docs, fmt.Sprintf("%s (%d)", c.key, c.n))
	}
	return total, docs
}

func (x *searchIndex) isReady() bool {
	x.mu.RLock()
	defer x.mu.RUnlock()
	return x.ready
}

// marks is what a snippet marks: the words with the stems found, and the
// query's CJK words.
type marks struct {
	stems map[string]bool
	cjk   [][]rune
}

// hit is a page that matches a query, at its best section.
type hit struct {
	doc     string // namespace/name
	page    indexPage
	section indexSection
	marks   *marks
	score   float64
}

// search finds the pages of the docs in scope (namespace/name) with every
// word of q, best first. A page's score is, for each word, its best
// section's; it is shown at the section that matches best. A word that is
// in none of them is looked for with typos.
func (x *searchIndex) search(q string, scope []string, limit int) []hit {
	pq := parseQuery(q)
	terms := pq.terms
	if len(terms) == 0 {
		return nil
	}
	x.mu.RLock()
	defer x.mu.RUnlock()
	type found struct {
		key string
		d   *docIndex
		m   []map[int32]float32 // by term
	}
	mk := &marks{stems: map[string]bool{}}
	for _, t := range terms {
		if r := []rune(t.text); isCJK(r[0]) {
			mk.cjk = append(mk.cjk, r)
		}
	}
	var all []found
	df := make([]float64, len(terms))
	var n float64
	for _, key := range scope {
		d := x.docs[key]
		if d == nil {
			continue
		}
		n += float64(len(d.secs))
		all = append(all, found{key, d, make([]map[int32]float32, len(terms))})
	}
	for _, typos := range []bool{false, true} {
		for i, t := range terms {
			if typos && df[i] > 0 {
				continue
			}
			for _, f := range all {
				m, stems := f.d.matches(t, typos)
				f.m[i] = m
				df[i] += float64(len(m))
				for _, s := range stems {
					mk.stems[s] = true
				}
			}
		}
	}
	idf := make([]float64, len(terms))
	for i := range terms {
		idf[i] = math.Log(1 + (n-df[i]+0.5)/(df[i]+0.5))
	}

	var out []hit
	for _, f := range all {
		type pageScore struct {
			best []float64 // by term
			secs map[int32]float64
		}
		pages := map[int32]*pageScore{}
		for i := range terms {
			for si, tf := range f.m[i] {
				sec := f.d.secs[si]
				norm := 1 - bm25B + bm25B*float64(sec.length)/max(f.d.avgLen, 1)
				sc := idf[i] * float64(tf) * (bm25K1 + 1) / (float64(tf) + bm25K1*norm)
				ps := pages[sec.page]
				if ps == nil {
					ps = &pageScore{best: make([]float64, len(terms)), secs: map[int32]float64{}}
					pages[sec.page] = ps
				}
				ps.best[i] = max(ps.best[i], sc)
				ps.secs[si] += sc
			}
		}
		for pi, ps := range pages {
			if slices.Contains(ps.best, 0) || !hasRuns(f.d, pi, ps.secs, pq.runs) {
				continue // not every word
			}
			var score float64
			for _, b := range ps.best {
				score += b
			}
			best, bestScore := int32(-1), -1.0
			for si, sc := range ps.secs {
				if sc > bestScore || sc == bestScore && si < best {
					best, bestScore = si, sc
				}
			}
			out = append(out, hit{f.key, f.d.pages[pi], f.d.secs[best], mk, score})
		}
	}
	slices.SortFunc(out, func(a, b hit) int {
		if a.score != b.score {
			if a.score > b.score {
				return -1
			}
			return 1
		}
		if c := strings.Compare(a.page.title, b.page.title); c != 0 {
			return c
		}
		return strings.Compare(a.doc+a.page.url, b.doc+b.page.url)
	})
	return out[:min(len(out), limit)]
}

// hasRuns reports whether the page has each CJK word of the query as it is,
// in its title or a section the query matches: its pairs of characters
// alone may be apart.
func hasRuns(d *docIndex, page int32, secs map[int32]float64, runs []string) bool {
	if len(runs) == 0 {
		return true
	}
	texts := []string{strings.Map(fold, d.pages[page].title)}
	for si := range secs {
		s := d.secs[si]
		texts = append(texts, strings.Map(fold, s.heading+"\n"+s.text))
	}
	for _, r := range runs {
		if !slices.ContainsFunc(texts, func(t string) bool { return strings.Contains(t, r) }) {
			return false
		}
	}
	return true
}

// snippetPart is a piece of a snippet; the words searched for are marked.
type snippetPart struct {
	Text string `json:"text"`
	Mark bool   `json:"mark,omitempty"`
}

// snippet is the text around the first word m marks, with each of them
// marked; the start of text when none is in it.
func snippet(text string, m *marks) []snippetPart {
	rs := []rune(text)
	low := make([]rune, len(rs))
	for i, r := range rs {
		low[i] = fold(r)
	}
	marked := make([]bool, len(rs)) // CJK words overlap
	for i := 0; i < len(low); {
		if isWordRune(low[i]) {
			j := i
			for j < len(low) && isWordRune(low[j]) {
				j++
			}
			if j-i <= maxTokenRunes && m.stems[stem(string(low[i:j]))] {
				for k := i; k < j; k++ {
					marked[k] = true
				}
			}
			i = j
			continue
		}
		for _, w := range m.cjk {
			if e := i + len(w); e <= len(low) && slices.Equal(low[i:e], w) {
				for k := i; k < e; k++ {
					marked[k] = true
				}
			}
		}
		i++
	}
	first := slices.Index(marked, true)
	start := 0
	if first > snippetRunes/3 {
		start = first - snippetRunes/3
		for start < first && rs[start] != ' ' {
			start++
		}
		if start < first {
			start++
		}
	}
	end := min(len(rs), start+snippetRunes)
	if end < len(rs) {
		for e := end; e > start+snippetRunes/2; e-- {
			if rs[e] == ' ' {
				end = e
				break
			}
		}
	}
	out := []snippetPart{} // a section with no text, as when only the title matches, has an empty snippet
	addPart := func(s string, mark bool) {
		if s == "" {
			return
		}
		if len(out) > 0 && out[len(out)-1].Mark == mark {
			out[len(out)-1].Text += s
			return
		}
		out = append(out, snippetPart{s, mark})
	}
	if start > 0 {
		addPart("…", false)
	}
	for i := start; i < end; {
		j := i
		for j < end && marked[j] == marked[i] {
			j++
		}
		addPart(string(rs[i:j]), marked[i])
		i = j
	}
	if end < len(rs) {
		addPart("…", false)
	}
	return out
}

// runIndex keeps the index up to date: it looks at every doc straight away,
// then every index.refresh, and indexes those whose source changed.
func (s *server) runIndex(ctx context.Context) {
	for {
		wait := time.Second
		if st := s.settings.Load(); st != nil && s.core != "" {
			wait = st.refresh
			complete, err := s.sweep(ctx)
			if err != nil {
				level := slog.LevelWarn
				if !s.index.isReady() {
					level = slog.LevelDebug // the catalog may still be starting
				}
				slog.Log(ctx, level, "docs search: cannot list the docs", "err", err)
			}
			switch {
			case err != nil && ctx.Err() == nil:
				s.health.Set("SearchIndexed", false, "CatalogUnavailable", "Couldn't list docs from the catalog: "+err.Error())
			case !complete:
				s.health.Set("SearchIndexed", false, "WaitingForCatalog", "Search is waiting for the catalog to list all docs")
			case err == nil:
				s.health.Set("SearchIndexed", true, "Indexed", "")
			}
			if complete && err == nil {
				s.setLinksResolved()
			}
			if !complete {
				wait = min(wait, 10*time.Second)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		case <-s.reindex:
		}
	}
}

// setLinksResolved says, once every doc was looked at, whether their links
// all lead somewhere. It is for the docs' owners and admins, not readiness:
// each doc's Problems page lists its own.
func (s *server) setLinksResolved() {
	total, docs := s.index.brokenLinks()
	if total == 0 {
		s.health.Set(linksResolved, true, "AllResolved", "")
		return
	}
	const most = 5
	more := ""
	if len(docs) > most {
		n := len(docs) - most
		docs, more = docs[:most], fmt.Sprintf(" and %d more doc", n)
		if n > 1 {
			more += "s"
		}
	}
	s.health.Set(linksResolved, false, "BrokenLinks", fmt.Sprintf("%d links lead nowhere, in %s%s; each doc's Problems page lists them", total, strings.Join(docs, ", "), more))
}

// linksResolved is the condition setLinksResolved sets.
const linksResolved = "LinksResolved"

// reindexSoon has runIndex look at the docs at once, as when the catalog
// says a Documentation entity changed; a burst makes one sweep.
func (s *server) reindexSoon() {
	select {
	case s.reindex <- struct{}{}:
	default:
	}
}

// sweep indexes every doc whose source changed, as the plugin: the catalog
// lists it every doc. Only a complete answer drops the docs it lacks and
// makes the index ready: until the catalog has read every source, a doc
// not listed may yet be there. complete reports whether it was.
func (s *server) sweep(ctx context.Context) (complete bool, err error) {
	docs, complete, err := s.listAllDocs(ctx, "")
	if err != nil {
		return false, err
	}
	keys, unread := map[string]bool{}, map[string]bool{}
	for _, e := range docs {
		key := e.Metadata.Namespace + "/" + e.Metadata.Name
		keys[key] = true
		if err := s.indexDoc(ctx, e); err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "docs search: cannot index a doc", "doc", key, "err", err)
			unread[key] = true
		}
	}
	if complete && ctx.Err() == nil {
		s.index.keep(keys)
		s.countFacts(docs, unread)
	}
	return complete, nil
}

// indexDoc indexes e unless its source is as it was.
func (s *server) indexDoc(ctx context.Context, e *entity) error {
	key := e.Metadata.Namespace + "/" + e.Metadata.Name
	source := e.spec("source")
	provider, err := s.sourceFor(ctx, source)
	if err != nil {
		return err
	}
	etag := ""
	sibs := siblingsOf(e)
	if old := s.index.get(key); old != nil && old.source == source && old.siblings == siblingsKey(sibs) {
		etag = old.etag
	}
	t, etag, changed, err := s.fetchTree(ctx, provider, source, etag)
	result := "error"
	defer func() { s.metrics.indexed.WithLabelValues(result).Inc() }()
	if err == nil && !changed {
		result = "unchanged"
	}
	if err != nil || !changed {
		return err
	}
	base := defaultPrefix + "/" + url.PathEscape(e.Metadata.Namespace) + "/" + url.PathEscape(e.Metadata.Name) + "/"
	st, err := buildSite(ctx, base, t.Revision, t.Files, sibs, nil, func(ctx context.Context, p string) ([]byte, error) {
		c, err := s.fetchFile(ctx, provider, source, p)
		if err != nil {
			return nil, err
		}
		return c.Body, nil
	})
	if err != nil {
		return err
	}
	s.index.put(key, indexSite(st, source, etag))
	result = "indexed"
	return nil
}

// searchResult is a page found, for the API and the pages.
type searchResult struct {
	Namespace string        `json:"namespace"`
	Name      string        `json:"name"`
	Doc       string        `json:"doc"` // the doc's title
	Title     string        `json:"title"`
	Heading   string        `json:"heading,omitempty"`
	Href      string        `json:"href"`
	Snippet   []snippetPart `json:"snippet"`
}

// find searches docs, which the user may read, for q.
func (s *server) find(ctx context.Context, prefix, q string, docs []*entity, limit int) (out []searchResult) {
	start := time.Now()
	defer func() {
		metrics.Observe(ctx, s.metrics.search, time.Since(start).Seconds())
		metrics.Observe(ctx, s.metrics.results, float64(len(out)))
	}()
	byKey := map[string]*entity{}
	scope := make([]string, 0, len(docs))
	for _, e := range docs {
		key := e.Metadata.Namespace + "/" + e.Metadata.Name
		byKey[key] = e
		scope = append(scope, key)
	}
	out = []searchResult{}
	for _, h := range s.index.search(q, scope, limit) {
		e := byKey[h.doc]
		href := prefix + "/" + url.PathEscape(e.Metadata.Namespace) + "/" + url.PathEscape(e.Metadata.Name) + "/" + escapeURL(h.page.url)
		if h.section.id != "" {
			href += "#" + url.PathEscape(h.section.id)
		}
		out = append(out, searchResult{e.Metadata.Namespace, e.Metadata.Name, e.title(), h.page.title, h.section.heading, href, snippet(h.section.text, h.marks)})
	}
	return out
}
