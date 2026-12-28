package main

import (
	"context"
	"log/slog"
	"time"

	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/permissions"
)

const (
	permEntityRead = permissions.CatalogEntityRead
	// permEntityDiscover lets someone who may not read an entity find it:
	// see that it exists and who owns it, and nothing else.
	permEntityDiscover = permissions.CatalogEntityDiscover
	permProblemsRead   = permissions.CatalogProblemsRead
	typeEntity         = "catalog-entity"

	authorizeTimeout = 2 * time.Second
)

// authorize asks the permission.v1 provider, through core, about checks on
// behalf of the user identified by identity (the X-Kigumi-Identity token, sent
// on unchanged). enforced is false when nobody provides permission.v1, in which
// case permissions are off. Every other failure is an error and must be treated
// as a denial.
func (s *server) authorize(ctx context.Context, identity string, checks []authz.Check) (allow []bool, enforced bool, err error) {
	if s.core == "" {
		return nil, false, nil
	}
	return s.permissions().Authorize(ctx, identity, checks)
}

// permissions is the client for permission.v1. Core's address is known only
// once the server runs.
func (s *server) permissions() *authz.Client {
	s.permsOnce.Do(func() {
		s.perms = &authz.Client{Core: s.core, Token: s.coreToken, HTTP: s.client, Now: func() time.Time { return s.now() }}
	})
	return s.perms
}

// entityCheck asks whether the user has permission on e. It holds e itself,
// since the provider may not have read this version yet.
func entityCheck(permission string, e *Entity) authz.Check {
	return authz.Check{Permission: permission, Resource: &authz.Resource{Type: typeEntity, Ref: e.Ref(), Attributes: e}}
}

// enforcing reports whether permission checks may be on, so callers can skip
// work that only matters then.
func (s *server) enforcing() bool { return s.core != "" && !s.permissions().Off() }

// readSet is the answer to one authorize batch: which entities (and relation
// targets) the user may read, and the global permissions asked about.
type readSet struct {
	enforced bool
	global   map[string]bool

	// Of the index's entities, by their place in it.
	x           *index
	read, finds bitset          // finds: may be found, though not read; see discover
	ok, found   map[string]bool // of others, such as proposed ones, by ref
}

// readable checks entity.read for entities and for every relation target and
// fill rule that exists in x, in one batch with the optional global permissions. probe, when
// set, is a ref that does not exist: it is asked about only so that an outage
// shows the same as for an existing ref; its answer is ignored. Without a
// permission provider nothing is asked and everything is readable.
func (s *server) readable(ctx context.Context, identity string, x *index, entities []*Entity, probe string, globals ...string) (*readSet, error) {
	rs := &readSet{ok: map[string]bool{}, global: map[string]bool{}}
	if !s.enforcing() {
		return rs, nil
	}
	var want []int32
	var extra []authz.Check
	var others []string
	at := x.places().at
	about := entities
	if len(entities) > 0 && len(entities) == len(x.entities) && &entities[0] == &x.entities[0] {
		want = x.places().all
		about = nil // what they refer to is among them
	}
	seen := newBitset(len(x.entities))
	add := func(e *Entity) {
		i, ok := at[e]
		switch {
		case !ok:
			others = append(others, e.Ref())
			extra = append(extra, entityCheck(permEntityRead, e))
		case !seen.has(i):
			seen.add(i)
			want = append(want, i)
		}
	}
	for _, e := range about {
		add(e)
	}
	for _, e := range about {
		for _, rel := range e.Relations {
			if t := x.get(rel.TargetRef); t != nil {
				add(t)
				// What it is inside, which a filter's within asks of
				// what the entity relates to (ancestorsFor).
				for _, ref := range t.ancestors {
					if a := x.get(ref); a != nil {
						add(a)
					}
				}
			}
		}
		for _, ref := range originRefs(e) {
			if t := x.get(ref); t != nil {
				add(t)
			}
		}
		// Its ancestors, which a selector's within reads as the user sees
		// them (readableAncestors).
		for _, ref := range e.ancestors {
			if t := x.get(ref); t != nil {
				add(t)
			}
		}
		// The rules that filled its fields, which it shows and links.
		for _, f := range e.Defaults {
			for _, ref := range []string{f.Rule, f.From} {
				if t := x.get(ref); t != nil {
					add(t)
				}
			}
		}
	}
	if probe != "" {
		extra = append(extra, authz.Check{Permission: permEntityRead, Resource: &authz.Resource{Type: typeEntity, Ref: probe}})
	}
	for _, g := range globals {
		extra = append(extra, authz.Check{Permission: g})
	}
	if len(want)+len(extra) == 0 {
		// Nothing to decide, but ask anyway so that an empty match set shows an
		// outage the same way a non-empty one does; the answer is ignored.
		extra = append(extra, authz.Check{Permission: permEntityRead})
	}
	a, err := s.decide(ctx, identity, x, permEntityRead, want, extra)
	if err != nil {
		slog.ErrorContext(ctx, "permission check failed", "err", err)
		return nil, err
	}
	if !a.enforced {
		return rs, nil
	}
	rs.enforced, rs.x, rs.read = true, x, a.allow
	for i, ref := range others {
		rs.ok[ref] = a.extra[i]
	}
	for i, g := range globals {
		rs.global[g] = a.extra[len(a.extra)-len(globals)+i]
	}
	return rs, nil
}

// discover asks, for es, entities rs does not let the user read, whether
// they may find them (catalog.entity.discover), in one batch, and keeps the
// answer in rs.
func (s *server) discover(ctx context.Context, identity string, rs *readSet, es []*Entity) error {
	if !rs.enforced || len(es) == 0 {
		return nil
	}
	var want []int32
	var extra []authz.Check
	var others []string
	at := rs.x.places().at
	for _, e := range es {
		if i, ok := at[e]; ok {
			want = append(want, i)
		} else {
			others = append(others, e.Ref())
			extra = append(extra, entityCheck(permEntityDiscover, e))
		}
	}
	return s.discoverAt(ctx, identity, rs, want, extra, others)
}

// discoverAt is discover for the entities at want of the index, and others,
// by ref, that extra asks about.
func (s *server) discoverAt(ctx context.Context, identity string, rs *readSet, want []int32, extra []authz.Check, others []string) error {
	if !rs.enforced || len(want)+len(extra) == 0 {
		return nil
	}
	a, err := s.decide(ctx, identity, rs.x, permEntityDiscover, want, extra)
	if err != nil {
		slog.ErrorContext(ctx, "permission check failed", "err", err)
		return err
	}
	rs.finds, rs.found = nil, map[string]bool{}
	if a.enforced {
		rs.finds = newBitset(len(rs.x.entities))
		for _, i := range want { // only of these: what is kept may know more
			rs.finds.set(i, a.allow.has(i))
		}
		for i, ref := range others {
			rs.found[ref] = a.extra[i]
		}
	}
	return nil
}

// limited reports whether e may be found but not read.
func (rs *readSet) limited(e *Entity) bool {
	if rs == nil || rs.can(e) {
		return false
	}
	return rs.answer(e, rs.found, rs.finds)
}

// stub is e as someone who may only find it sees it: its kind, name, title
// and owner, and nothing else.
func stub(e *Entity) *Entity {
	c := &Entity{APIVersion: e.APIVersion, Kind: e.Kind, Spec: map[string]any{}, Relations: []Relation{},
		Metadata: Metadata{Name: e.Metadata.Name, Namespace: e.Metadata.Namespace, Title: e.Metadata.Title}}
	if o := specString(e, "owner"); o != "" {
		c.Spec["owner"] = o
		for _, rel := range e.Relations {
			if rel.Type == "ownedBy" {
				c.Relations = append(c.Relations, rel)
			}
		}
	}
	return c
}

// can reports whether e may be read.
func (rs *readSet) can(e *Entity) bool {
	if !rs.enforced {
		return true
	}
	return rs.answer(e, rs.ok, rs.read)
}

// answer is what was answered about e: by its place in the index, or by ref
// for one that is not in it, such as a proposed entity (others) or the stub
// of one that is.
func (rs *readSet) answer(e *Entity, others map[string]bool, inIndex bitset) bool {
	if inIndex == nil {
		return others[e.Ref()]
	}
	at := rs.x.places().at
	i, ok := at[e]
	if !ok {
		ref := e.Ref()
		if v, asked := others[ref]; asked {
			return v
		}
		if i, ok = at[rs.x.get(ref)]; !ok {
			return false
		}
	}
	return inIndex.has(i)
}

// allows reports whether a global permission asked for in readable is held.
func (rs *readSet) allows(permission string) bool { return !rs.enforced || rs.global[permission] }

// canAt is can for the entity at i of the index.
func (rs *readSet) canAt(i int32) bool { return !rs.enforced || rs.read.has(i) }

// findsAt is limited for the entity at i of the index.
func (rs *readSet) findsAt(i int32) bool {
	return rs.enforced && !rs.read.has(i) && rs.finds != nil && rs.finds.has(i)
}

// filter returns the readable entities, in order.
func (rs *readSet) filter(entities []*Entity) []*Entity {
	if !rs.enforced {
		return entities
	}
	out := make([]*Entity, 0, len(entities))
	for _, e := range entities {
		if rs.can(e) {
			out = append(out, e)
		}
	}
	return out
}

// redact returns e without references to indexed entities the user may not
// read: not in its relations, nor in the ref fields of its spec (an owner the
// user may not read is dropped, a dependsOn list loses those items), so such
// an entity looks the same as one that does not exist. Targets missing from
// the index stay. It copies rather than editing e, which is shared through
// the index.
func (rs *readSet) redact(x *index, e *Entity) *Entity {
	if !rs.enforced {
		return e
	}
	hidden := func(ref string) bool {
		t := x.get(ref)
		return t != nil && !rs.can(t)
	}
	var kept []Relation
	for i, rel := range e.Relations {
		if hidden(rel.TargetRef) {
			if kept == nil {
				kept = append(make([]Relation, 0, len(e.Relations)), e.Relations[:i]...)
			}
			continue
		}
		if kept != nil {
			kept = append(kept, rel)
		}
	}
	spec := catalogspec.RedactRefs(e.Spec, x.kinds.Fields(e.APIVersion, e.Kind), hidden)
	// What defaults filled in: no rule the user may not read, and nothing
	// of a field redacted away.
	var fills []Fill
	for i, f := range e.Defaults {
		g := f
		if hidden(f.Rule) {
			g.Rule = ""
		}
		if hidden(f.From) {
			g.From = ""
		}
		if spec != nil && f.Path[0] == "spec" && !hasPath(spec, f.Path[1:]) {
			g.Path = nil
		}
		if g.Rule != f.Rule || g.From != f.From || g.Path == nil {
			if fills == nil {
				fills = append(make([]Fill, 0, len(e.Defaults)), e.Defaults[:i]...)
			}
		}
		if fills != nil && g.Path != nil {
			fills = append(fills, g)
		}
	}
	var authored *Entity
	if e.authored != nil {
		authored = rs.redact(x, e.authored)
	}
	if kept == nil && spec == nil && fills == nil && authored == e.authored {
		return e
	}
	c := *e
	if kept != nil {
		c.Relations = kept
	}
	if spec != nil {
		c.Spec = spec
	}
	if fills != nil {
		c.Defaults = fills
	}
	c.authored = authored
	return &c
}

// hasPath reports whether m has a value at path.
func hasPath(m map[string]any, path []string) bool {
	v, ok := m[path[0]]
	if !ok || len(path) == 1 {
		return ok
	}
	sub, _ := v.(map[string]any)
	return sub != nil && hasPath(sub, path[1:])
}

// allowed reports whether the user holds a global permission (no resource).
// Without a permission provider everything is allowed.
func (s *server) allowed(ctx context.Context, identity, permission string) (bool, error) {
	allow, enforced, err := s.authorize(ctx, identity, []authz.Check{{Permission: permission}})
	if err != nil {
		slog.ErrorContext(ctx, "permission check failed", "err", err)
		return false, err
	}
	return !enforced || allow[0], nil
}

// visibleProblems is what of the catalog's problems the user whose identity
// this is may see, as problemsFor; every one for a call without a user. rs
// also answers for the rules they name, which a page links to when the
// user may read them.
func (s *server) visibleProblems(ctx context.Context, identity string, x *index) ([]Problem, *readSet, error) {
	all := s.problems(x)
	if identity == "" {
		return all, &readSet{}, nil
	}
	rs, err := s.readable(ctx, identity, x, problemEntities(x, all, nil), "", permProblemsRead)
	if err != nil {
		return nil, nil, err
	}
	return problemsFor(all, x, rs), rs, nil
}

// problemEntities are asked, then the entities ps are about and the rules
// they name, each once.
func problemEntities(x *index, ps []Problem, asked []*Entity) []*Entity {
	seen := map[string]bool{}
	for _, e := range asked {
		seen[e.Ref()] = true
	}
	for _, p := range ps {
		for _, ref := range []string{p.Entity, p.Rule} {
			if e := x.get(ref); e != nil && !seen[ref] {
				seen[ref] = true
				asked = append(asked, e)
			}
		}
	}
	return asked
}

// problemsFor is what of ps rs lets the user see: every one with
// catalog.problems.read, else those about entities they may read, as they
// see the entities. A problem about no entity, such as a file that cannot
// be read or a source that is down, needs catalog.problems.read.
func problemsFor(ps []Problem, x *index, rs *readSet) []Problem {
	if rs.allows(permProblemsRead) {
		return ps
	}
	out := []Problem{}
	for _, p := range ps {
		if e := x.get(p.Entity); e != nil && rs.can(e) {
			out = append(out, p)
		}
	}
	return out
}
