package main

import (
	"context"
	"log/slog"
	"math"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Search is an inverted index of the docs' pages, kept in memory and built
// as the plugin, of every doc. What a user finds is limited when they search
// to the docs they may read, so the index itself is never filtered.
const (
	maxIndexBytes  = 256 << 20 // what the index keeps of all docs; a doc past it is not searchable
	maxSnippetText = 16 << 10  // text of a section kept to show around a match
	maxTokenRunes  = 64        // longer words are not indexed
	maxQueryRunes  = 200
	maxQueryTerms  = 16
	maxPrefixTerms = 64 // words a prefix stands for
	maxResults     = 50
	snippetRunes   = 220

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
		case unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r):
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

// queryTerm is a word of a query. A prefix one matches every word it starts:
// the last word, unless the query ends with a space, so that results come
// while it is typed, and a CJK character alone.
type queryTerm struct {
	text   string
	prefix bool
}

func parseQuery(q string) []queryTerm {
	var out []queryTerm
	tokens(q, func(t string) {
		if len(out) < maxQueryTerms && !slices.ContainsFunc(out, func(o queryTerm) bool { return o.text == t }) {
			r := []rune(t)
			out = append(out, queryTerm{t, len(r) == 1 && isCJK(r[0])})
		}
	})
	if last := []rune(strings.TrimSpace(q)); len(out) > 0 && len(last) > 0 && len(last) == len([]rune(q)) {
		out[len(out)-1].prefix = true
	}
	return out
}

// docIndex is the index of one doc at one revision of its source.
type docIndex struct {
	source string
	etag   string // of the tree it was built from
	pages  []indexPage
	secs   []indexSection
	terms  map[string][]posting
	vocab  []string // the terms, sorted, for prefixes
	avgLen float64
	size   int64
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
	x := &docIndex{source: source, etag: etag, terms: map[string][]posting{}}
	urls := make([]string, 0, len(st.byURL))
	for u := range st.byURL {
		urls = append(urls, u)
	}
	slices.Sort(urls)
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
					tf[t] += w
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
	for t := range x.terms {
		x.vocab = append(x.vocab, t)
	}
	slices.Sort(x.vocab)
	if len(x.secs) > 0 {
		x.avgLen = total / float64(len(x.secs))
	}
	return x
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

// matches is where a query term is in a doc: tf by section.
func (x *docIndex) matches(t queryTerm) map[int32]float32 {
	out := map[int32]float32{}
	if !t.prefix {
		for _, p := range x.terms[t.text] {
			out[p.sec] += p.tf
		}
		return out
	}
	i := sort.SearchStrings(x.vocab, t.text)
	for n := 0; i < len(x.vocab) && n < maxPrefixTerms && strings.HasPrefix(x.vocab[i], t.text); i, n = i+1, n+1 {
		for _, p := range x.terms[x.vocab[i]] {
			out[p.sec] += p.tf
		}
	}
	return out
}

// searchIndex is the index of every doc, by namespace/name.
type searchIndex struct {
	mu    sync.RWMutex
	docs  map[string]*docIndex
	size  int64
	ready bool // every doc was looked at once
	full  map[string]bool
}

func (x *searchIndex) get(key string) *docIndex {
	x.mu.RLock()
	defer x.mu.RUnlock()
	return x.docs[key]
}

// put sets a doc's index, unless the index would grow past maxIndexBytes;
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
	if x.size+d.size > maxIndexBytes {
		if !x.full[key] {
			slog.Warn("docs search: the index is full; this doc is not searchable", "doc", key, "max", maxIndexBytes)
		}
		x.full[key] = true
		return
	}
	delete(x.full, key)
	x.docs[key] = d
	x.size += d.size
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
}

func (x *searchIndex) isReady() bool {
	x.mu.RLock()
	defer x.mu.RUnlock()
	return x.ready
}

// hit is a page that matches a query, at its best section.
type hit struct {
	doc     string // namespace/name
	page    indexPage
	section indexSection
	terms   []queryTerm
	score   float64
}

// search finds the pages of the docs in scope (namespace/name) with every
// word of q, best first. A page's score is, for each word, its best
// section's; it is shown at the section that matches best.
func (x *searchIndex) search(q string, scope []string, limit int) []hit {
	terms := parseQuery(q)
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
	var all []found
	df := make([]float64, len(terms))
	var n float64
	for _, key := range scope {
		d := x.docs[key]
		if d == nil {
			continue
		}
		n += float64(len(d.secs))
		f := found{key, d, make([]map[int32]float32, len(terms))}
		for i, t := range terms {
			f.m[i] = d.matches(t)
			df[i] += float64(len(f.m[i]))
		}
		all = append(all, f)
	}
	idf := make([]float64, len(terms))
	for i := range terms {
		idf[i] = math.Log(1 + (n-df[i]+0.5)/(df[i]+0.5))
	}

	var out []hit
	for _, f := range all {
		type pageScore struct {
			best    []float64 // by term
			secs    map[int32]float64
			bestSec int32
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
			if slices.Contains(ps.best, 0) {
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
			out = append(out, hit{f.key, f.d.pages[pi], f.d.secs[best], terms, score})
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

// snippetPart is a piece of a snippet; the words searched for are marked.
type snippetPart struct {
	Text string `json:"text"`
	Mark bool   `json:"mark,omitempty"`
}

// snippet is the text around the first of terms in text, with each of them
// marked; the start of text when none is in it. Outside CJK text a term marks
// a whole word, or where one starts for a prefix.
func snippet(text string, terms []queryTerm) []snippetPart {
	rs := []rune(text)
	low := make([]rune, len(rs))
	for i, r := range rs {
		low[i] = fold(r)
	}
	ws := make([][]rune, len(terms))
	for i, t := range terms {
		ws[i] = []rune(t.text)
	}
	wordRune := func(i int) bool {
		return i >= 0 && i < len(low) && !isCJK(low[i]) && (unicode.IsLetter(low[i]) || unicode.IsDigit(low[i]))
	}
	at := func(i int) int { // the length of the longest term at i, 0 for none
		cjk := isCJK(low[i])
		if !cjk && wordRune(i-1) {
			return 0
		}
		n := 0
		for k, w := range ws {
			e := i + len(w)
			if len(w) > n && e <= len(low) && slices.Equal(low[i:e], w) && (cjk || terms[k].prefix || !wordRune(e)) {
				n = len(w)
			}
		}
		return n
	}
	first := -1
	for i := range low {
		if at(i) > 0 {
			first = i
			break
		}
	}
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
	marked := make([]bool, end-start) // words overlap in CJK text
	for i := start; i < end; i++ {
		for n := range min(at(i), end-i) {
			marked[i-start+n] = true
		}
	}
	var out []snippetPart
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
		for j < end && marked[j-start] == marked[i-start] {
			j++
		}
		addPart(string(rs[i:j]), marked[i-start])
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
			if err := s.sweep(ctx); err != nil {
				slog.Warn("docs search: cannot list the docs", "err", err)
				wait = min(wait, 10*time.Second)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// sweep indexes every doc whose source changed, as the plugin: the catalog
// lists it every doc.
func (s *server) sweep(ctx context.Context) error {
	docs, err := s.listDocs(ctx, "")
	if err != nil {
		return err
	}
	keys := map[string]bool{}
	for _, e := range docs {
		key := e.Metadata.Namespace + "/" + e.Metadata.Name
		keys[key] = true
		if err := s.indexDoc(ctx, e); err != nil && ctx.Err() == nil {
			slog.Warn("docs search: cannot index a doc", "doc", key, "err", err)
		}
	}
	if ctx.Err() == nil {
		s.index.keep(keys)
	}
	return nil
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
	if old := s.index.get(key); old != nil && old.source == source {
		etag = old.etag
	}
	revision, etag, files, changed, err := s.fetchTree(ctx, provider, source, etag)
	if err != nil || !changed {
		return err
	}
	base := defaultPrefix + "/" + url.PathEscape(e.Metadata.Namespace) + "/" + url.PathEscape(e.Metadata.Name) + "/"
	st, err := buildSite(ctx, base, revision, files, func(ctx context.Context, p string) ([]byte, error) {
		c, err := s.fetchFile(ctx, provider, source, p)
		if err != nil {
			return nil, err
		}
		return c.body, nil
	})
	if err != nil {
		return err
	}
	s.index.put(key, indexSite(st, source, etag))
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
func (s *server) find(prefix, q string, docs []*entity, limit int) []searchResult {
	byKey := map[string]*entity{}
	scope := make([]string, 0, len(docs))
	for _, e := range docs {
		key := e.Metadata.Namespace + "/" + e.Metadata.Name
		byKey[key] = e
		scope = append(scope, key)
	}
	out := []searchResult{}
	for _, h := range s.index.search(q, scope, limit) {
		e := byKey[h.doc]
		href := prefix + "/" + url.PathEscape(e.Metadata.Namespace) + "/" + url.PathEscape(e.Metadata.Name) + "/" + escapeURL(h.page.url)
		if h.section.id != "" {
			href += "#" + url.PathEscape(h.section.id)
		}
		out = append(out, searchResult{e.Metadata.Namespace, e.Metadata.Name, e.title(), h.page.title, h.section.heading, href, snippet(h.section.text, h.terms)})
	}
	return out
}
