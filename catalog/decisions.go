package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/bits"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
)

// A list shows how many entities a person may read, so it asks about every
// one of them, each time. What the permission provider answered is kept for
// the person, and only what changed is asked about again:
//
//   - The provider's answers name the rules they were made by (revision).
//     Every request still asks it something, so one that sees another
//     revision drops what was kept and asks afresh: a right taken away is
//     gone with the next request, and an outage shows as it always did.
//   - An entity that changed is asked about again; the others keep their
//     answer from one index to the next (moves).
//   - A provider that names no revision has nothing kept.
//
// It sends of each entity only what the provider's rules read (reads), and
// asks once about entities in which that is the same.

const (
	// decisionsFor is how long answers are kept at most, so that denials
	// are asked, and so recorded in the audit log, again.
	decisionsFor = 10 * time.Minute
	// decisionPeople is how many people's answers are kept: 2 bits for each
	// entity and permission, 12 KB of 50,000.
	decisionPeople = 1000
	// bigAsk is how many entities make a question wait for its turn.
	bigAsk = 500
	// movesKept is how many changes of the catalog answers are carried over.
	movesKept = 16
)

// bitset is a set of entities, by their place in an index.
type bitset []uint64

func newBitset(n int) bitset      { return make(bitset, (n+63)/64) }
func (b bitset) has(i int32) bool { return b[i>>6]&(1<<(i&63)) != 0 }
func (b bitset) add(i int32)      { b[i>>6] |= 1 << (i & 63) }
func (b bitset) set(i int32, v bool) {
	if v {
		b.add(i)
	} else {
		b[i>>6] &^= 1 << (i & 63)
	}
}

// each calls f with every member, in order.
func (b bitset) each(f func(int32)) {
	for w, v := range b {
		for ; v != 0; v &= v - 1 {
			f(int32(w<<6 + bits.TrailingZeros64(v)))
		}
	}
}

var indexGeneration atomic.Uint64

// places is where an index has its entities, and where the ones before it
// had them.
type places struct {
	once  sync.Once
	at    map[*Entity]int32
	all   []int32 // every place
	gen   uint64
	moves []move // oldest first
}

// move is how one index's entities relate to the one's before: from has, for
// each, its place there, or -1 when it is new or another.
type move struct {
	was, now uint64
	from     []int32
}

func (x *index) places() *places {
	x.place.once.Do(func() {
		x.place.at = make(map[*Entity]int32, len(x.entities))
		x.place.all = make([]int32, len(x.entities))
		for i, e := range x.entities {
			x.place.at[e], x.place.all[i] = int32(i), int32(i)
		}
		x.place.gen = indexGeneration.Add(1)
	})
	return &x.place
}

// follow says what of old, the index served before, x still has unchanged. It
// is called once, before x is served.
func (x *index) follow(old *index) {
	p := x.places()
	if old == nil {
		return
	}
	was, before, now := old.places(), old.prints(), x.prints()
	at := make(map[string]int32, len(old.entities))
	for i, e := range old.entities {
		at[e.key()] = int32(i)
	}
	m := move{was.gen, p.gen, make([]int32, len(x.entities))}
	for i, e := range x.entities {
		m.from[i] = -1
		if j, ok := at[e.key()]; ok && before[e.key()] == now[e.key()] {
			m.from[i] = j
		}
	}
	p.moves = append(slices.Clone(was.moves[max(0, len(was.moves)-movesKept+1):]), m)
}

// verdicts are a person's answers for one permission.
type verdicts struct{ known, allow bitset }

// moved are v's in the index that m leads to.
func (v verdicts) moved(m move) verdicts {
	out := verdicts{newBitset(len(m.from)), newBitset(len(m.from))}
	for i, j := range m.from {
		if j >= 0 && v.known.has(j) {
			out.known.add(int32(i))
			out.allow.set(int32(i), v.allow.has(j))
		}
	}
	return out
}

// decided is what is kept for one person.
type decided struct {
	turn chan struct{} // held for a big question, so that it is asked once

	mu       sync.Mutex
	used     time.Time
	since    time.Time
	revision string
	gen      uint64 // the index the verdicts are about
	by       map[string]verdicts
}

// at answers what is known in x for permission, and the revision it goes
// with; nothing when x is older than what is kept.
func (d *decided) at(x *index, permission string, now time.Time) (v verdicts, revision string) {
	p := x.places()
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.revision == "" || now.Sub(d.since) > decisionsFor || !d.advance(p) {
		return verdicts{}, ""
	}
	return d.by[permission], d.revision
}

// advance carries what is kept over to p's index.
func (d *decided) advance(p *places) bool {
	if d.gen == p.gen {
		return true
	}
	i := slices.IndexFunc(p.moves, func(m move) bool { return m.was == d.gen })
	if i < 0 {
		return false
	}
	for _, m := range p.moves[i:] {
		for permission, v := range d.by {
			d.by[permission] = v.moved(m)
		}
		d.gen = m.now
	}
	return true
}

// keep adds answers about asked, made by revision. What was made by another,
// or about an index this one does not follow, goes.
func (d *decided) keep(x *index, permission, revision string, asked []int32, allow []bool, now time.Time) {
	p := x.places()
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.gen > p.gen {
		return // a newer index is in use
	}
	if d.revision != revision || now.Sub(d.since) > decisionsFor || !d.advance(p) {
		d.revision, d.gen, d.since, d.by = revision, p.gen, now, map[string]verdicts{}
	}
	// Readers have the old ones, so they are replaced, not changed.
	old, n := d.by[permission], len(x.entities)
	v := verdicts{newBitset(n), newBitset(n)}
	copy(v.known, old.known)
	copy(v.allow, old.allow)
	for i, at := range asked {
		v.known.add(at)
		v.allow.set(at, allow[i])
	}
	d.by[permission] = v
}

// decisions are what is kept for everyone.
type decisions struct {
	mu     sync.Mutex
	people map[[sha256.Size]byte]*decided
	turns  chan struct{}             // big questions asked at once
	reads  atomic.Pointer[rulesRead] // what the provider last said it reads
}

func newDecisions() *decisions {
	return &decisions{people: map[[sha256.Size]byte]*decided{}, turns: make(chan struct{}, max(2, runtime.GOMAXPROCS(0)))}
}

// of is what is kept for the person of an identity token; nil for a token
// that is none. The token is only read, not verified: the provider verifies
// it with the question every request asks.
//
// withheld are the permissions the plugin that calls for the person did not
// take. Core denies those whatever the provider answers, and they change no
// other answer, so what is kept is the same person's (keptAs).
func (ds *decisions) of(token string, now time.Time) (d *decided, withheld []string) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, nil
	}
	var claims map[string]any
	if json.Unmarshal(raw, &claims) != nil {
		return nil, nil
	}
	if list, ok := claims["withheld"].([]any); ok {
		for _, v := range list {
			p, ok := v.(string)
			if !ok {
				return nil, nil
			}
			withheld = append(withheld, p)
		}
		delete(claims, "withheld")
	}
	// Core makes a token for each request: these say when, not who.
	for _, k := range []string{"iat", "exp", "nbf", "jti"} {
		delete(claims, k)
	}
	b, _ := json.Marshal(claims) // in the order of its keys
	key := sha256.Sum256(b)
	ds.mu.Lock()
	defer ds.mu.Unlock()
	d = ds.people[key]
	if d == nil {
		if len(ds.people) >= decisionPeople {
			var oldest [sha256.Size]byte
			var when time.Time
			for k, o := range ds.people {
				if when.IsZero() || o.used.Before(when) {
					oldest, when = k, o.used
				}
			}
			delete(ds.people, oldest)
		}
		d = &decided{turn: make(chan struct{}, 1)}
		ds.people[key] = d
	}
	d.used = now // under ds.mu, as it is read
	return d, withheld
}

// keptAs is what a permission's answers are kept under: apart for a caller
// it is withheld from.
func keptAs(permission string, withheld []string) string {
	if slices.Contains(withheld, permission) {
		return permission + " withheld"
	}
	return permission
}

func (ds *decisions) reset() {
	ds.mu.Lock()
	defer ds.mu.Unlock()
	ds.people = map[[sha256.Size]byte]*decided{}
	ds.reads.Store(nil)
}

// asked is what one request heard from the provider: the revision it
// answered with, so that a search in many batches asks it once.
type asked struct {
	mu       sync.Mutex
	revision map[*decided]string
}

type askedKey struct{}

func withAsked(ctx context.Context) context.Context {
	return context.WithValue(ctx, askedKey{}, &asked{revision: map[*decided]string{}})
}

func (a *asked) get(d *decided) string {
	if a == nil {
		return ""
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.revision[d]
}

func (a *asked) put(d *decided, revision string) {
	if a == nil || d == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.revision[d] = revision
}

// answers are what decide answers: allow is of the places asked about.
type answers struct {
	allow    bitset
	extra    []bool
	enforced bool
}

// decide asks whether the person of token has permission on the entities of x
// at want, and about extra.
func (s *server) decide(ctx context.Context, token string, x *index, permission string, want []int32, extra []authz.Check) (answers, error) {
	d, withheld := s.decisions.of(token, s.now())
	as := keptAs(permission, withheld)
	var known verdicts
	var revision string
	look := func() (missing []int32) {
		if d == nil {
			return want
		}
		if known, revision = d.at(x, as, s.now()); known.known == nil {
			return want
		}
		for _, at := range want {
			if !known.known.has(at) {
				missing = append(missing, at)
			}
		}
		return missing
	}
	missing := look()
	if len(missing) >= bigAsk {
		// The same person's next request waits for this answer rather than
		// asking it too, and only so many people's are asked at once.
		var mine chan struct{}
		if d != nil {
			mine = d.turn
		} else {
			mine = make(chan struct{}, 1)
		}
		for _, turn := range []chan struct{}{mine, s.decisions.turns} {
			select {
			case turn <- struct{}{}:
				defer func() { <-turn }()
			case <-ctx.Done():
				return answers{}, ctx.Err()
			}
		}
		missing = look()
	}
	heard, _ := ctx.Value(askedKey{}).(*asked)
	kept := len(missing) < len(want)
	if kept && len(missing) == 0 && len(extra) == 0 {
		if heard.get(d) == revision {
			return answers{allow: known.allow, enforced: true}, nil
		}
		missing = want[:1] // see that the rules are the same
	}
	a, err := s.askAbout(ctx, token, x, permission, missing, extra)
	if err != nil || !a.Enforced {
		return answers{enforced: a.Enforced}, err
	}
	if kept && a.Revision != revision {
		missing = want
		if a, err = s.askAbout(ctx, token, x, permission, missing, extra); err != nil || !a.Enforced {
			return answers{enforced: a.Enforced}, err
		}
		kept = false
	}
	out := answers{allow: newBitset(len(x.entities)), extra: a.Allow[len(missing):], enforced: true}
	if kept {
		copy(out.allow, known.allow)
	}
	for i, at := range missing {
		out.allow.set(at, a.Allow[i])
	}
	if a.Revision != "" && d != nil {
		d.keep(x, as, a.Revision, missing, a.Allow, s.now())
		heard.put(d, a.Revision)
	}
	return out, nil
}

// askAbout asks the provider, sending what it reads of each entity, as far as
// it said before; when that was not all, it asks again.
func (s *server) askAbout(ctx context.Context, token string, x *index, permission string, about []int32, extra []authz.Check) (authz.Answer, error) {
	reads := s.decisions.reads.Load()
	if reads == nil && len(about) >= bigAsk {
		// Ask about one first, to hear what it reads.
		a, err := s.permissions().Ask(ctx, token, []authz.Check{entityCheck(permission, x.entities[about[0]])})
		if err != nil || !a.Enforced {
			return a, err
		}
		reads = s.heardReads(a)
	}
	for {
		checks := make([]authz.Check, 0, len(about)+len(extra))
		var parts *partsOf
		if reads != nil {
			parts = x.parts(*reads)
		}
		asks := make([]int, len(about)) // the check that answers for each
		alike := map[int32]int{}
		for i, at := range about {
			if parts != nil {
				if n, ok := alike[parts.alike[at]]; ok {
					asks[i] = n
					continue
				}
				alike[parts.alike[at]] = len(checks)
			}
			c := entityCheck(permission, x.entities[at])
			if parts != nil {
				c.Resource.Attributes = parts.json[at]
			}
			asks[i] = len(checks)
			checks = append(checks, c)
		}
		n := len(checks)
		a, err := s.permissions().Ask(ctx, token, append(checks, extra...))
		if err != nil || !a.Enforced {
			return a, err
		}
		s.heardReads(a)
		if reads == nil || reads.cover(a) {
			allow := make([]bool, 0, len(about)+len(extra))
			for _, i := range asks {
				allow = append(allow, a.Allow[i])
			}
			a.Allow = append(allow, a.Allow[n:]...)
			return a, nil
		}
		reads = nil // the rules changed to read more: send it all
	}
}

// heardReads keeps what the provider says it reads, for the next question.
func (s *server) heardReads(a authz.Answer) *rulesRead {
	if a.Reads == nil {
		s.decisions.reads.Store(nil)
		return nil
	}
	r := rulesRead{topmost(a.Reads), refParts, slices.Sorted(slices.Values(a.NamedRefs))}
	if a.ReadsRef != nil {
		r.ref = append([]string{}, a.ReadsRef...)
		slices.Sort(r.ref)
	}
	if p := s.decisions.reads.Load(); p != nil && p.equal(r) {
		return p
	}
	s.decisions.reads.Store(&r)
	return &r
}

// refParts are the parts of a ref.
var refParts = []string{"kind", "name", "namespace"}

// rulesRead is what a provider's rules read of an entity: paths into it, and
// parts of its ref; named are refs they tell apart from all others. All are
// in order.
type rulesRead struct{ paths, ref, named []string }

func (r rulesRead) equal(o rulesRead) bool {
	return slices.Equal(r.paths, o.paths) && slices.Equal(r.ref, o.ref) && slices.Equal(r.named, o.named)
}

// cover reports whether r is all that a says was read.
func (r rulesRead) cover(a authz.Answer) bool {
	ref := a.ReadsRef
	if ref == nil {
		ref = refParts
	}
	within := func(of, all []string) bool {
		return !slices.ContainsFunc(of, func(s string) bool { return !slices.Contains(all, s) })
	}
	return a.Reads != nil && readsCover(r.paths, a.Reads) && within(ref, r.ref) && within(a.NamedRefs, r.named)
}

// topmost are paths in order, without those below another.
func topmost(paths []string) []string {
	paths = slices.Clone(paths)
	slices.Sort(paths)
	out := []string{}
	for _, p := range paths {
		if !readsCover(out, []string{p}) {
			out = append(out, p)
		}
	}
	return out
}

// readsCover reports whether every path is one of have, or below one.
func readsCover(have, paths []string) bool {
	return !slices.ContainsFunc(paths, func(p string) bool {
		return !slices.ContainsFunc(have, func(h string) bool { return p == h || strings.HasPrefix(p, h+".") })
	})
}

// partsOf is every entity of an index with only what rules read, as JSON.
// alike is, for each, the place of the first entity they cannot tell it from.
type partsOf struct {
	of    rulesRead
	once  sync.Once
	json  []json.RawMessage
	alike []int32
}

func (x *index) parts(of rulesRead) *partsOf {
	x.partsMu.Lock()
	p := x.partsOf
	if p == nil || !p.of.equal(of) {
		p = &partsOf{of: of}
		x.partsOf = p
	}
	x.partsMu.Unlock()
	p.once.Do(func() {
		split := make([][]string, len(of.paths))
		for i, path := range of.paths {
			split[i] = strings.Split(path, ".")
		}
		p.json = make([]json.RawMessage, len(x.entities))
		p.alike = make([]int32, len(x.entities))
		first := map[string]int32{}
		for i, e := range x.entities {
			p.alike[i] = int32(i)
			b, err := json.Marshal(part(e, split))
			if err != nil {
				continue // sent as null, so without attributes, and for itself alone
			}
			p.json[i] = b
			var key strings.Builder
			for _, r := range of.ref {
				key.WriteString(map[string]string{"kind": e.KindRef(), "namespace": e.Metadata.Namespace, "name": e.Metadata.Name}[r])
				key.WriteByte(0)
			}
			if _, ok := slices.BinarySearch(of.named, e.Ref()); ok {
				key.WriteString(e.Ref())
			}
			key.WriteByte(0)
			key.Write(b)
			if j, ok := first[key.String()]; ok {
				p.alike[i], p.json[i] = j, p.json[j]
			} else {
				first[key.String()] = int32(i)
			}
		}
	})
	return p
}

// part is e, as its JSON has it, with only what is at paths, and the objects
// they go through.
func part(e *Entity, paths [][]string) map[string]any {
	m := e.Metadata
	meta := map[string]any{"name": m.Name, "namespace": m.Namespace, "labels": m.Labels, "annotations": m.Annotations, "tags": m.Tags}
	for k, v := range map[string]string{"title": m.Title, "description": m.Description} {
		if v != "" {
			meta[k] = v
		}
	}
	if m.Access != nil {
		meta["access"] = m.Access
	}
	if len(m.Links) > 0 {
		meta["links"] = m.Links
	}
	all := map[string]any{"apiVersion": e.APIVersion, "kind": e.Kind, "metadata": meta, "spec": e.Spec, "relations": e.Relations}
	if e.History != nil {
		all["history"] = e.History
	}
	if len(e.Defaults) > 0 {
		all["defaults"] = e.Defaults
	}
	out := map[string]any{}
	for _, p := range paths {
		copyPath(out, all, p)
	}
	return out
}

// copyPath copies what is at path in from to the same place in to.
func copyPath(to map[string]any, from any, path []string) {
	var v any
	switch m := from.(type) {
	case map[string]any:
		x, ok := m[path[0]]
		if !ok {
			return
		}
		v = x
	case map[string]string:
		x, ok := m[path[0]]
		if !ok {
			return
		}
		v = x
	}
	if len(path) > 1 {
		switch m := v.(type) {
		case map[string]any:
			if m == nil {
				break
			}
			below, _ := to[path[0]].(map[string]any)
			if below == nil {
				below = map[string]any{}
				to[path[0]] = below
			}
			copyPath(below, v, path[1:])
			return
		case map[string]string:
			if m == nil {
				break
			}
			below, _ := to[path[0]].(map[string]any)
			if below == nil {
				below = map[string]any{}
				to[path[0]] = below
			}
			copyPath(below, v, path[1:])
			return
		}
	}
	to[path[0]] = v
}
