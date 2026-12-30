package main

import (
	"fmt"
	"html/template"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

// Problem is a document or entity that could not be loaded cleanly, or a
// source that could not be read. Source is "<plugin>:<location>" for a
// document, the plugin name for a whole source, or empty for the catalog.
//
// Entity is the ref of the loaded entity it is about, empty for a problem no
// entity came from; who may read the entity may see the problem.
//
// A validator's problem has Plugin, the validator, and may have Field and
// Rule, the ref of the entity that states the rule broken; Message then
// says only what is wrong and how to fix it.
type Problem struct {
	Source   string `json:"source"`
	Line     int    `json:"line"`
	Severity string `json:"severity"` // error or warning
	Message  string `json:"message"`
	Entity   string `json:"entity,omitempty"`
	Field    string `json:"field,omitempty"`
	Plugin   string `json:"plugin,omitempty"`
	Rule     string `json:"rule,omitempty"`
}

// loadError is a problem that keeps the catalog from loading something as
// written.
func loadError(source string, line int, msg, entity string) Problem {
	return Problem{Source: source, Line: line, Severity: "error", Message: msg, Entity: entity}
}

// loadWarning is a problem with what the catalog loads anyway, though
// likely not as meant.
func loadWarning(source string, line int, msg string) Problem {
	return Problem{Source: source, Line: line, Severity: "warning", Message: msg}
}

// index is an immutable snapshot of the catalog. A new one is built on every
// load and swapped in whole.
type index struct {
	entities []*Entity // sorted by kind, namespace, name
	byRef    map[string]*Entity
	problems []Problem            // sorted by source, line, message
	kinds    *catalogspec.KindSet // the kinds loaded: the built-in ones and those of extraKindSchemas
	schema   *catalogspec.Schema  // the entity contract with the kinds' schemas; nil for the built-in kinds' only
	complete bool                 // discovery and every source it listed, and every defaults provider, have answered once
	global   []string             // config globalNamespaces, for the fills catalog.v1 check makes
	fp       fingerprints         // the entities' hashes, for change events (see events.go)
	repos    repoIndex            // Repositories by identity and who is kept in them
	place    places               // where the entities are, for the decisions kept about them (see decisions.go)
	cols     columns              // what the list's filters count

	// partsOf is what the permission provider reads of each entity.
	partsMu sync.Mutex
	partsOf *partsOf

	// hierarchy is the listAncestors answer for no user, and its ETag,
	// made once when first asked.
	hierarchyOnce sync.Once
	hierarchy     []byte
	hierarchyTag  string
	outlines      outlines
}

func (x *index) get(ref string) *Entity { return x.byRef[ref] }

// precedence is how much a source's document counts when several define
// the same entity (catalog-source.v1 precedence): higher wins.
type precedence int

const (
	observed precedence = iota - 2
	synced
	curated // the default, zero
)

// precedences maps catalog-source.v1 precedence values; "" is the default.
var precedences = map[string]precedence{"": curated, "curated": curated, "synced": synced, "observed": observed}

// buildIndex registers entities (given in source order, then location order)
// and sorts everything. Of several definitions of a ref the one of highest
// precedence wins and the others yield quietly; of the same precedence the
// first wins and the others are duplicates.
func buildIndex(ents []*Entity, probs []Problem) *index {
	x := &index{byRef: map[string]*Entity{}}
	at := map[string]int{} // ref -> index in x.entities
	for _, e := range ents {
		ref := e.Ref()
		first, dup := x.byRef[ref]
		switch {
		case !dup:
			at[ref] = len(x.entities)
			x.entities = append(x.entities, e)
		case e.precedence > first.precedence:
			x.entities[at[ref]] = e
		case e.precedence == first.precedence:
			probs = append(probs, loadError(e.Source, e.Line, "duplicate entity "+ref+", already defined in "+first.Source+":"+itoa(first.Line), ref))
			continue
		default:
			continue
		}
		x.byRef[ref] = e
	}
	x.addRelations(&probs)
	x.addAncestors()
	for _, e := range x.entities {
		e.tier = x.tierOf(e)
	}
	for _, e := range x.entities {
		e.prepare()
	}
	// A problem at the place an entity was loaded from is about it.
	from := map[string]string{}
	for _, e := range x.entities {
		from[e.Source+"\x00"+itoa(e.Line)] = e.Ref()
	}
	for i, p := range probs {
		if p.Entity == "" {
			probs[i].Entity = from[p.Source+"\x00"+itoa(p.Line)]
		}
	}
	sort.Slice(x.entities, func(i, j int) bool {
		a, b := x.entities[i], x.entities[j]
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		if ka, kb := a.KindRef(), b.KindRef(); ka != kb {
			return ka < kb
		}
		if a.Metadata.Namespace != b.Metadata.Namespace {
			return a.Metadata.Namespace < b.Metadata.Namespace
		}
		return a.Metadata.Name < b.Metadata.Name
	})
	x.indexRepositories(&probs)
	sortProblems(probs)
	x.problems = probs
	if x.problems == nil {
		x.problems = []Problem{}
	}
	return x
}

// sortProblems sorts ps by source, line and message.
func sortProblems(ps []Problem) {
	sort.SliceStable(ps, func(i, j int) bool {
		a, b := ps[i], ps[j]
		if a.Source != b.Source {
			return a.Source < b.Source
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		return a.Message < b.Message
	})
}

// tierOf is e's tier: an Environment's own, else that of the Environment
// its spec.environment names, else "". A tier that is not one of the
// contract's is none.
func (x *index) tierOf(e *Entity) string {
	env := e
	if !e.is("Environment") {
		env = x.byRef[specString(e, "environment")]
	}
	if env == nil || !slices.Contains(catalogspec.Tiers, specString(env, "tier")) {
		return ""
	}
	return specString(env, "tier")
}

// addRelations computes relations in both directions from the entities' links.
// A link to a missing entity keeps its forward relation and is a problem.
func (x *index) addRelations(probs *[]Problem) {
	for _, e := range x.entities {
		for _, l := range e.links {
			e.Relations = append(e.Relations, Relation{l.fwd, l.target})
			t := x.byRef[l.target]
			if t == nil {
				*probs = append(*probs, Problem{Source: e.Source, Line: e.Line, Severity: "error", Message: "refers to missing entity " + l.target, Entity: e.Ref(), Field: "spec." + l.field})
				continue
			}
			t.Relations = append(t.Relations, Relation{l.rev, e.Ref()})
		}
	}
	x.findLoops(probs)
	x.checkInstances(probs)
	for _, e := range x.entities {
		sort.Slice(e.Relations, func(i, j int) bool {
			a, b := e.Relations[i], e.Relations[j]
			if a.Type != b.Type {
				return a.Type < b.Type
			}
			return a.TargetRef < b.TargetRef
		})
		e.Relations = slices.Compact(e.Relations)
	}
}

// containment are the relations that put an entity inside another: a
// group in its parent (childOf), a subdomain in its domain or a component
// in its system (partOf). Nothing can be inside itself.
var containment = catalogspec.Containment

// findLoops adds a problem for each entity on a loop of containment, such
// as domains that are each other's subdomain: a mistake, though what reads
// the hierarchy stops going round. Each link on the loop is one problem,
// on the entity that wrote it, saying the whole loop.
func (x *index) findLoops(probs *[]Problem) {
	const (
		unseen = iota
		onPath
		done
	)
	state := map[string]int{}
	type step struct {
		e *Entity
		l link
	}
	var path []step
	var visit func(e *Entity)
	visit = func(e *Entity) {
		state[e.Ref()] = onPath
		for _, l := range e.links {
			t := x.byRef[l.target]
			if t == nil || !slices.Contains(containment, l.fwd) {
				continue
			}
			path = append(path, step{e, l})
			switch state[t.Ref()] {
			case unseen:
				visit(t)
			case onPath:
				at := slices.IndexFunc(path, func(s step) bool { return s.e == t })
				loop := path[at:]
				refs := make([]string, 0, len(loop)+1)
				for _, s := range loop {
					refs = append(refs, s.e.Ref())
				}
				refs = append(refs, t.Ref())
				for _, s := range loop {
					*probs = append(*probs, Problem{Source: s.e.Source, Line: s.e.Line, Severity: "error",
						Message: "is inside itself: " + strings.Join(refs, " → "), Entity: s.e.Ref(), Field: "spec." + s.l.field})
				}
			}
			path = path[:len(path)-1]
		}
		state[e.Ref()] = done
	}
	for _, e := range x.entities {
		if state[e.Ref()] == unseen {
			visit(e)
		}
	}
}

// checkInstances adds what is wrong with instances, each an error: two
// instances of one component in one environment (one deploys it there,
// so deploys, runs and status would not know which), a problem on each; and
// a component or resource that names an environment while it has
// instances, which name theirs, so its tier could contradict theirs.
func (x *index) checkInstances(probs *[]Problem) {
	type place struct{ of, env string }
	in := map[place][]*Entity{}
	for _, e := range x.entities {
		p := place{specString(e, "instanceOf"), specString(e, "environment")}
		// A missing one is already a problem.
		if e.is("Instance") && x.byRef[p.of] != nil && x.byRef[p.env] != nil {
			in[p] = append(in[p], e)
		}
	}
	for p, es := range in {
		for _, e := range es {
			if len(es) < 2 {
				break
			}
			var others []string
			for _, o := range es {
				if o != e {
					others = append(others, o.Ref())
				}
			}
			*probs = append(*probs, Problem{Source: e.Source, Line: e.Line, Severity: "error", Entity: e.Ref(), Field: "spec.environment",
				Message: "another instance of " + p.of + " is in " + p.env + ": " + strings.Join(others, ", ") + "; keep one instance in each environment"})
		}
	}
	for _, e := range x.entities {
		if !e.is("Component") && !e.is("Resource") || specString(e, "environment") == "" {
			continue
		}
		if slices.ContainsFunc(e.Relations, func(r Relation) bool { return r.Type == "hasInstance" }) {
			*probs = append(*probs, Problem{Source: e.Source, Line: e.Line, Severity: "error", Entity: e.Ref(), Field: "spec.environment",
				Message: "names an environment, but has instances, which name theirs: leave spec.environment out, as each instance says where it runs"})
		}
	}
}

// addAncestors gives each entity the entities it is inside, however deep,
// for selectors' within: those its containment links reach, followed up,
// each once, so a loop ends where it closes. Not the entity itself, though
// it is on a loop. A link to a missing entity ends the chain there.
func (x *index) addAncestors() {
	for _, e := range x.entities {
		e.ancestors, e.depth = ancestorsOf(e, x.get)
	}
}

// ancestorsOf are the refs, in lower case, of the entities e is inside, as
// get finds them by ref, nearest first, and how many steps away the
// farthest is (see addAncestors).
func ancestorsOf(e *Entity, get func(ref string) *Entity) (out []string, depth int) {
	seen := map[*Entity]bool{e: true}
	level := []*Entity{e}
	for d := 1; len(level) > 0; d++ {
		var next []*Entity
		for _, c := range level {
			for _, l := range c.links {
				t := get(l.target)
				if t == nil || seen[t] || !slices.Contains(containment, l.fwd) {
					continue
				}
				seen[t] = true
				out = append(out, strings.ToLower(t.Ref()))
				depth = d
				next = append(next, t)
			}
		}
		level = next
	}
	return out, depth
}

// warnDeep adds a warning for each entity nested more than limit deep: a
// hierarchy that deep is likely a mistake, though within still follows it
// all.
func (x *index) warnDeep(limit int) {
	n := len(x.problems)
	for _, e := range x.entities {
		if e.depth > limit {
			x.problems = append(x.problems, Problem{Source: e.Source, Line: e.Line, Severity: "warning", Entity: e.Ref(),
				Message: fmt.Sprintf("is nested %d deep, more than hierarchy.warnDepth (%d): is that meant?", e.depth, limit)})
		}
	}
	if len(x.problems) > n {
		sortProblems(x.problems)
	}
}

// Filter selects entities; all set fields must match.
type Filter struct {
	Kind        string // a kind as written: component, Policy or policy.rbac.kigumi
	Namespace   string
	Owner       string      // full ref
	Type        string      // case-insensitive match on spec.type
	Lifecycle   string      // case-insensitive match on spec.lifecycle
	Tag         string      // one of metadata.tags (exact)
	Labels      [][2]string // key, value pairs; all must match
	Q           string      // words that all must be in name, title or description (see textMatches); results are ranked
	Email       string      // case-insensitive match on spec.profile.email
	Annotations [][2]string // key, value pairs (exact); all must match
	// AnnotationKeys are annotations the entity must have, with any value.
	AnnotationKeys []string
}

// query returns the matching entities in index order, or best first with
// a search text (Q), ties in index order.
func (x *index) query(f Filter) []*Entity {
	at := x.queryAt(f)
	out := make([]*Entity, len(at))
	for i, p := range at {
		out[i] = x.entities[p]
	}
	return out
}

// queryAt is query, answering the entities' places in the index.
func (x *index) queryAt(f Filter) []int32 {
	words := tokens(f.Q)
	f.Kind = x.filterKind(f.Kind)
	out := []int32{}
	var ranks []int
	for i, e := range x.entities {
		if f.Kind != "" && e.KindRef() != f.Kind {
			continue
		}
		if f.Namespace != "" && e.Metadata.Namespace != f.Namespace {
			continue
		}
		if f.Owner != "" && !slices.Contains(e.Relations, Relation{"ownedBy", f.Owner}) {
			continue
		}
		if f.Type != "" && !strings.EqualFold(specString(e, "type"), f.Type) {
			continue
		}
		if f.Lifecycle != "" && !strings.EqualFold(specString(e, "lifecycle"), f.Lifecycle) {
			continue
		}
		if f.Tag != "" && !slices.Contains(e.Metadata.Tags, f.Tag) {
			continue
		}
		if !labelsMatch(e.Metadata.Labels, f.Labels) {
			continue
		}
		if !labelsMatch(e.Metadata.Annotations, f.Annotations) || !hasKeys(e.Metadata.Annotations, f.AnnotationKeys) {
			continue
		}
		if f.Email != "" && !strings.EqualFold(profileEmail(e), f.Email) {
			continue
		}
		if len(words) > 0 {
			t := e.text()
			rank, ok := t.rank(words)
			if !ok {
				continue
			}
			ranks = append(ranks, rank)
		}
		out = append(out, int32(i))
	}
	if len(ranks) > 0 {
		order := make([]int, len(out))
		for i := range order {
			order[i] = i
		}
		sort.SliceStable(order, func(i, j int) bool { return ranks[order[i]] < ranks[order[j]] })
		ranked := make([]int32, len(out))
		for i, at := range order {
			ranked[i] = out[at]
		}
		out = ranked
	}
	return out
}

func hasKeys(have map[string]string, keys []string) bool {
	for _, k := range keys {
		if _, ok := have[k]; !ok {
			return false
		}
	}
	return true
}

func labelsMatch(have map[string]string, want [][2]string) bool {
	for _, kv := range want {
		if got, ok := have[kv[0]]; !ok || got != kv[1] {
			return false
		}
	}
	return true
}

// specString returns a string field of the spec, or "" when absent or not a string.
func specString(e *Entity, key string) string {
	s, _ := e.Spec[key].(string)
	return s
}

// textMatches reports whether every word of q, split on spaces, is in e's
// name, title or description, or its spec.profile displayName or email
// (Users and Groups), ignoring case.
func textMatches(e *Entity, q string) bool {
	t := e.text()
	_, ok := t.rank(tokens(q))
	return ok
}

// profileEmail returns spec.profile.email, or "" when absent or not a string.
func profileEmail(e *Entity) string {
	p, _ := e.Spec["profile"].(map[string]any)
	s, _ := p["email"].(string)
	return s
}

// maxPicture is the longest picture shown: each is sent in the page.
const maxPicture = 32 << 10

// pictureRE matches the inline images a page shows. pageCSP loads images from
// nowhere else, so an entity's data cannot make a browser call out.
var pictureRE = regexp.MustCompile(`^data:image/(png|jpeg|gif|webp|svg\+xml)[;,]`)

// profilePicture returns spec.profile.picture for use as an image source, or
// "" when absent or not an inline image of at most maxPicture.
func profilePicture(e *Entity) template.URL {
	p, _ := e.Spec["profile"].(map[string]any)
	s, _ := p["picture"].(string)
	if len(s) > maxPicture || !pictureRE.MatchString(s) {
		return ""
	}
	return template.URL(s)
}

// initial returns the first letter of name, as ui-shell's user menu does.
func initial(name string) string {
	r, _ := utf8.DecodeRuneInString(strings.TrimSpace(name))
	if r == utf8.RuneError {
		return ""
	}
	return string(unicode.ToUpper(r))
}

// nameHue is the hue of name's avatar, the same for a name everywhere: as in
// ui-shell's user menu.
func nameHue(name string) int {
	h := 0
	for _, r := range name {
		h = (h*31 + int(r)) % 360
	}
	return h
}

// displayName returns spec.profile.displayName, else the title, else the name.
func displayName(e *Entity) string {
	p, _ := e.Spec["profile"].(map[string]any)
	if s, _ := p["displayName"].(string); s != "" {
		return s
	}
	if e.Metadata.Title != "" {
		return e.Metadata.Title
	}
	return e.Metadata.Name
}

func itoa(n int) string { return strconv.Itoa(n) }
