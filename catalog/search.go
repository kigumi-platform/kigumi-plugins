package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"unicode"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
)

// searchText is the text of an entity that a search looks in, lowercased
// once when the index is built.
type searchText struct {
	ref, name, title, description, display, email string
}

func newSearchText(e *Entity) searchText {
	p, _ := e.Spec["profile"].(map[string]any)
	display, _ := p["displayName"].(string)
	return searchText{
		ref: strings.ToLower(e.Ref()), name: strings.ToLower(e.Metadata.Name), title: strings.ToLower(e.Metadata.Title),
		description: strings.ToLower(e.Metadata.Description), display: strings.ToLower(display), email: strings.ToLower(profileEmail(e)),
	}
}

// shown is the search text of what finding an entity shows: its ref, name
// and title.
func (t *searchText) shown() *searchText {
	return &searchText{ref: t.ref, name: t.name, title: t.title}
}

// text is the entity's search text; an entity the index did not prepare
// (a test's) has it made on the spot.
func (e *Entity) text() searchText {
	if e.search.ref == "" {
		return newSearchText(e)
	}
	return e.search
}

// Ranks of one word of a search, best first.
const (
	rankExact = iota // the entity's ref or name
	rankName         // starts its name
	rankTitle        // starts a word of its title or display name
	rankOther        // anywhere in its name, title, description, display name or email
)

// tokens splits a search text into the lowercase words that must all match.
func tokens(q string) []string { return strings.Fields(strings.ToLower(q)) }

// rank reports whether every word is in the entity's text and how well: the
// ranks of the words, added up, lower being better.
func (t *searchText) rank(words []string) (int, bool) {
	total := 0
	for _, w := range words {
		r, ok := t.rankWord(w)
		if !ok {
			return 0, false
		}
		total += r
	}
	return total, true
}

func (t *searchText) rankWord(w string) (int, bool) {
	switch {
	case w == t.ref || w == t.name:
		return rankExact, true
	case strings.HasPrefix(t.name, w):
		return rankName, true
	case wordPrefix(t.title, w) || wordPrefix(t.display, w):
		return rankTitle, true
	}
	for _, s := range [...]string{t.name, t.title, t.description, t.display, t.email} {
		if strings.Contains(s, w) {
			return rankOther, true
		}
	}
	return 0, false
}

// wordPrefix reports whether a word of s, a run of letters and digits,
// starts with prefix.
func wordPrefix(s, prefix string) bool {
	prev := true // a word may start at the beginning
	for i, r := range s {
		if prev && isWordRune(r) && strings.HasPrefix(s[i:], prefix) {
			return true
		}
		prev = !isWordRune(r)
	}
	return false
}

func isWordRune(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

// hit is an entity a search found: its rank and where it is in the index,
// which is its place among those of the same rank.
type hit struct{ rank, at int }

func (h hit) before(o hit) bool { return h.rank < o.rank || h.rank == o.rank && h.at < o.at }

// problemCounts are how many problems each entity has, by ref: all of them
// and those of severity error.
type problemCounts map[string][2]int

// matchEntity is e as a selector looks at it, with what the catalog knows
// of it that its JSON does not say. Its kind is the kind ref, with no
// apiVersion, which says the same and costs a search no allocation.
func matchEntity(e *Entity) entitymatch.Entity {
	me := entitymatch.Entity{
		Kind: e.KindRef(), Namespace: e.Metadata.Namespace, Name: e.Metadata.Name,
		Type: specString(e, "type"), Lifecycle: specString(e, "lifecycle"),
		Tags: e.Metadata.Tags, Labels: e.Metadata.Labels, Annotations: e.Metadata.Annotations,
		Spec: e.Spec, Tier: e.tier, TierKnown: true,
		Ancestors: e.ancestors, AncestorsKnown: true,
	}
	for _, r := range e.Relations {
		me.Relations = append(me.Relations, entitymatch.Relation{Type: r.Type, Target: r.TargetRef})
	}
	return me
}

// viewOf is e as the user whose readable entities are rs may see it, as a
// selector's filter reads it: its relations and refs to entities they may
// not read are left out, as the answer to them leaves them out, and so are
// the ancestors they may not read, which within then does not take. Its
// tier call knows only the Environments they may read.
func viewOf(x *index, rs *readSet, e *Entity, counts problemCounts) entitymatch.Entity {
	return viewIn(x, rs, rs.redact(x, e), e, counts)
}

// viewIn is viewOf of e, whose redaction for rs is r.
func viewIn(x *index, rs *readSet, r, e *Entity, counts problemCounts) entitymatch.Entity {
	v := r.forMatch(nil)
	v.Ancestors = readableAncestors(x, rs, e)
	c := counts[e.key()]
	v.Problems, v.ErrorProblems = c[0], c[1]
	v.EnvTier = envTierFor(x, rs)
	v.AncestorsOf = ancestorsFor(x, rs)
	return v
}

// readableAncestors are e's ancestors that the user whose readable
// entities are rs may read.
func readableAncestors(x *index, rs *readSet, e *Entity) []string {
	if !rs.enforced {
		return e.ancestors
	}
	var out []string
	for _, ref := range e.ancestors {
		if t := x.get(ref); t != nil && rs.can(t) {
			out = append(out, ref)
		}
	}
	return out
}

// hidesAncestor says the user whose readable entities are rs may not read
// one of e's ancestors.
func hidesAncestor(x *index, rs *readSet, e *Entity) bool {
	return rs.enforced && slices.ContainsFunc(e.ancestors, func(ref string) bool {
		t := x.get(ref)
		return t != nil && !rs.can(t)
	})
}

// envTierFor answers the tier of an Environment of x that the user may read,
// for a filter's tier function. One they may not read, or that is not
// there, is an error, so that it looks the same.
func envTierFor(x *index, rs *readSet) func(string) (string, error) {
	return func(ref string) (string, error) {
		env := x.get(strings.ToLower(ref))
		if env == nil || !env.is("Environment") || !rs.can(env) {
			return "", fmt.Errorf("no environment %s", ref)
		}
		return env.tier, nil
	}
}

// ancestorsFor answers a filter's within as the user whose readable
// entities are rs sees the hierarchy: an entity they may not read is not
// there to them, so inside nothing, and of one they may, only the
// ancestors they may read count.
func ancestorsFor(x *index, rs *readSet) func(string) ([]string, error) {
	return func(ref string) ([]string, error) {
		e := x.get(strings.ToLower(ref))
		if e == nil || !rs.can(e) {
			return nil, nil
		}
		return readableAncestors(x, rs, e), nil
	}
}

// metadataMap is the metadata a selector's fields read by path.
func metadataMap(e *Entity) map[string]any {
	strs := func(m map[string]string) map[string]any {
		out := make(map[string]any, len(m))
		for k, v := range m {
			out[k] = v
		}
		return out
	}
	m := map[string]any{"name": e.Metadata.Name, "namespace": e.Metadata.Namespace,
		"labels": strs(e.Metadata.Labels), "annotations": strs(e.Metadata.Annotations)}
	if e.Metadata.Title != "" {
		m["title"] = e.Metadata.Title
	}
	if e.Metadata.Description != "" {
		m["description"] = e.Metadata.Description
	}
	return m
}

// readsMetadata reports whether m, or an entry of its not, reads the
// metadata by path.
func readsMetadata(m *entitymatch.Match) bool {
	return len(m.Fields) > 0 || slices.ContainsFunc(m.Not, func(n entitymatch.Match) bool { return len(n.Fields) > 0 })
}

// readsProblems reports whether m, or an entry of its not, asks how many
// problems an entity has.
func readsProblems(m *entitymatch.Match) bool {
	return m.Problems != "" || slices.ContainsFunc(m.Not, func(n entitymatch.Match) bool { return n.Problems != "" })
}

// resolveKinds makes the kinds of m, and of its not entries, kind refs, as
// the catalog resolves a kind as written; one it does not load, or that is
// of several groups, selects nothing. It leaves m's own lists alone.
func (x *index) resolveKinds(m entitymatch.Match) entitymatch.Match {
	m.Kinds = x.kindRefs(m.Kinds)
	if len(m.Not) > 0 {
		m.Not = slices.Clone(m.Not)
		for i := range m.Not {
			m.Not[i].Kinds = x.kindRefs(m.Not[i].Kinds)
		}
	}
	return m
}

func (x *index) kindRefs(kinds []string) []string {
	if len(kinds) == 0 {
		return kinds
	}
	out := make([]string, len(kinds))
	for i, k := range kinds {
		out[i] = x.filterKind(k)
	}
	return out
}

// search finds the entities that m, resolved by resolveKinds, selects for
// who, which have every word of a search, in the order a page shows them:
// best first, then as the index has them. Without words that is the index's
// order. counts are the problems of the entities. With found, which is for
// a search that also lists entities the user may only find, an entity whose
// ref, name and title have every word ranks by those alone (shown), so that
// where one they may only find falls says nothing of what is hidden.
func (x *index) search(m *entitymatch.Match, who *entitymatch.Identity, words []string, counts problemCounts, found bool) []hit {
	meta, all := readsMetadata(m), m.SelectsAll()
	var hits []hit
	for at, e := range x.entities {
		if !all && !x.selects(m, meta, who, e, counts) {
			continue
		}
		rank := 0
		if len(words) > 0 {
			t := e.text()
			var ok bool
			if rank, ok = t.rank(words); !ok {
				continue
			}
			if found {
				if r, ok := t.shown().rank(words); ok {
					rank = r
				}
			}
		}
		hits = append(hits, hit{rank, at})
	}
	if len(words) > 0 {
		sort.Slice(hits, func(i, j int) bool { return hits[i].before(hits[j]) })
	}
	return hits
}

// selects says m selects e for who, as the index looks at it: everything
// but a filter, which reads the user's view (see offers). meta is whether m
// reads metadata by path (readsMetadata).
func (x *index) selects(m *entitymatch.Match, meta bool, who *entitymatch.Identity, e *Entity, counts problemCounts) bool {
	if e.sel.Name != "" && !meta && !readsProblems(m) {
		return m.Selects(&e.sel, who)
	}
	me := e.sel
	if me.Name == "" { // not prepared
		me = matchEntity(e)
	}
	c := counts[e.key()]
	me.Problems, me.ErrorProblems, me.ProblemsKnown = c[0], c[1], true
	if meta {
		me.Metadata = metadataMap(e)
	}
	return m.MatchesFor(me, who)
}

// offers says the selector m (kinds resolved) takes e, which the user whose
// readable entities are rs may read: all of m but its filter as the index
// looks at e, and then all of it on e as the user sees it (onView). It is
// what a search lists, and what a picker's lookup tells apart from what it
// no longer offers.
func (x *index) offers(m entitymatch.Match, who *entitymatch.Identity, e *Entity, rs *readSet, counts problemCounts) bool {
	narrowed := widened(m)
	return x.selects(&narrowed, readsMetadata(&narrowed), who, e, counts) && x.onView(m, who, e, rs, counts)
}

// widened is m as the index narrows down with it before the user's view is
// known: without its filters, which read the view alone, and without its
// not, which on the whole entity could leave out what the user sees
// without the hidden relation or ancestor it is on, and so tell them it is
// there. It selects all that m selects as any user sees it, and onView then
// applies all of m.
func widened(m entitymatch.Match) entitymatch.Match {
	w := m.WithoutFilters()
	w.Not = nil
	return w
}

// onView says m takes e as the user whose readable entities are rs sees it,
// for an e the index has selected with m widened. Their view differs only
// where something is redacted, or for a filter, which reads the view
// alone; otherwise m is applied to the index's entity.
func (x *index) onView(m entitymatch.Match, who *entitymatch.Identity, e *Entity, rs *readSet, counts problemCounts) bool {
	v := rs.redact(x, e)
	// The index's entity stands for the view unless they differ: redacted,
	// read by a filter, or, for within, missing an ancestor the user may
	// not read, so that within cannot tell what a hidden entity holds.
	if v == e && !m.HasFilter() && !(m.UsesWithin() && hidesAncestor(x, rs, e)) {
		return x.selects(&m, readsMetadata(&m), who, e, counts)
	}
	return m.MatchesFor(viewIn(x, rs, v, e, counts), who)
}

// whoIs is the user a selector is applied for, from their entity: the ref
// of the user, the groups they are a direct member of, and each group's
// parents through childOf, as permission-rbac reads them.
func (x *index) whoIs(ref string) *entitymatch.Identity {
	who := &entitymatch.Identity{Ref: ref}
	if u := x.get(strings.ToLower(ref)); u != nil {
		for _, r := range u.Relations {
			if r.Type == "memberOf" && strings.HasPrefix(r.TargetRef, "group:") {
				who.Groups = append(who.Groups, r.TargetRef)
			}
		}
	}
	who.Parents = func(group string) []string {
		var out []string
		if g := x.get(group); g != nil {
			for _, r := range g.Relations {
				if r.Type == "childOf" && strings.HasPrefix(r.TargetRef, "group:") {
					out = append(out, r.TargetRef)
				}
			}
		}
		return out
	}
	return who
}

// A cursor says where a search stopped: the last entity of the page, by
// rank and place in the index and by ref, which finds it if the index
// changed, and which search it is for. Opaque to callers.
type cursor struct {
	Bound string `json:"b"`
	Rank  int    `json:"r"`
	At    int    `json:"i"`
	Ref   string `json:"e"`
}

var errBadCursor = errors.New("not a cursor of this search: ask for the first page again")

// bind is what a cursor is bound to: the selector, as it is written
// (canonically), the words of the search text, whether the search lists
// entities the user may only find, which ranks them otherwise, and, when
// starred entities were asked to come first, the refs of those that do.
func bind(m entitymatch.Match, words []string, found bool, first []string, starred bool) string {
	b, _ := json.Marshal(m)
	b = append(b, "\x00"+strings.Join(words, " ")...)
	if found {
		b = append(b, "\x00found"...)
	}
	if starred {
		b = append(b, "\x00starred\x00"+strings.Join(first, " ")...)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:12])
}

func (c cursor) encode() string {
	b, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeCursor(s, bound string) (cursor, error) {
	var c cursor
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil || json.Unmarshal(b, &c) != nil || c.Bound != bound {
		return cursor{}, errBadCursor
	}
	return c, nil
}

// after is where in hits a page after c starts.
func (x *index) after(hits []hit, c cursor) int {
	at := c.At
	if at < 0 || at >= len(x.entities) || x.entities[at].Ref() != c.Ref {
		// The index changed since: the entity may be elsewhere now.
		if i := slices.IndexFunc(x.entities, func(e *Entity) bool { return e.Ref() == c.Ref }); i >= 0 {
			at = i
		}
	}
	last := hit{c.Rank, at}
	return sort.Search(len(hits), func(i int) bool { return last.before(hits[i]) })
}
