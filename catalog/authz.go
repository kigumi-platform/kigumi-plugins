package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/permissions"
)

const (
	permEntityRead = permissions.CatalogEntityRead
	// permEntityDiscover lets someone who may not read an entity find it:
	// see that it exists and who owns it, and nothing else.
	permEntityDiscover = permissions.CatalogEntityDiscover
	permProblemsRead   = permissions.CatalogProblemsRead
	typeEntity         = "catalog-entity"

	authorizeChunk   = 1000 // most checks core accepts in one call
	authorizeTimeout = 2 * time.Second
	maxAuthzResponse = 4 << 20

	// noProviderTTL is how long "nobody provides permission.v1" is believed; a
	// provider may be installed later without a config push reaching us.
	noProviderTTL = 10 * time.Second
)

var errPermissionUnavailable = errors.New("permission check unavailable")

type authzResource struct {
	Type       string  `json:"type"`
	Ref        string  `json:"ref"`
	Attributes *Entity `json:"attributes,omitempty"`
}

type authzCheck struct {
	Permission string         `json:"permission"`
	Resource   *authzResource `json:"resource,omitempty"`
}

// authorize asks the permission.v1 provider, through core, about checks on
// behalf of the user identified by identity (the X-Kigumi-Identity token, sent
// on unchanged). enforced is false when nobody provides permission.v1, in which
// case permissions are off. Every other failure is an error and must be treated
// as a denial.
func (s *server) authorize(ctx context.Context, identity string, checks []authzCheck) (allow []bool, enforced bool, err error) {
	cached, gen := s.noProviderState()
	if s.core == "" || cached {
		return nil, false, nil
	}
	allow = make([]bool, 0, len(checks))
	for start := 0; start < len(checks); start += authorizeChunk {
		chunk := checks[start:min(start+authorizeChunk, len(checks))]
		res, provided, err := s.authorizeChunk(ctx, identity, chunk)
		if err != nil {
			return nil, true, err
		}
		if !provided {
			if start > 0 {
				return nil, true, fmt.Errorf("%w: provider disappeared mid-request", errPermissionUnavailable)
			}
			s.setNoProvider(gen)
			return nil, false, nil
		}
		allow = append(allow, res...)
	}
	return allow, true, nil
}

func (s *server) authorizeChunk(ctx context.Context, identity string, chunk []authzCheck) ([]bool, bool, error) {
	body, err := json.Marshal(map[string]any{"checks": chunk})
	if err != nil {
		return nil, true, err
	}
	ctx, cancel := context.WithTimeout(ctx, authorizeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.core+"/_kigumi/cap/permission.v1/authorize", bytes.NewReader(body))
	if err != nil {
		return nil, true, err
	}
	req.Header.Set("Authorization", "Bearer "+s.coreToken)
	req.Header.Set("Content-Type", "application/json")
	if identity != "" {
		req.Header.Set("X-Kigumi-Identity", identity)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, true, fmt.Errorf("%w: %v", errPermissionUnavailable, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAuthzResponse))
	if err != nil {
		return nil, true, fmt.Errorf("%w: %v", errPermissionUnavailable, err)
	}
	if resp.StatusCode == http.StatusNotFound {
		var e struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		if json.Unmarshal(raw, &e) == nil && e.Error.Code == "capability_not_found" {
			return nil, false, nil
		}
	}
	if resp.StatusCode != http.StatusOK {
		return nil, true, fmt.Errorf("%w: core answered %d", errPermissionUnavailable, resp.StatusCode)
	}
	var out struct {
		Results []struct {
			Allow *bool `json:"allow"`
		} `json:"results"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || len(out.Results) != len(chunk) {
		return nil, true, fmt.Errorf("%w: malformed response", errPermissionUnavailable)
	}
	allow := make([]bool, len(chunk))
	for i, r := range out.Results {
		if r.Allow == nil {
			return nil, true, fmt.Errorf("%w: malformed response", errPermissionUnavailable)
		}
		allow[i] = *r.Allow
	}
	return allow, true, nil
}

// noProviderState reports whether a recent answer said nobody provides
// permission.v1, and the generation that answer would belong to.
func (s *server) noProviderState() (cached bool, gen uint64) {
	s.npMu.Lock()
	defer s.npMu.Unlock()
	return s.now().Before(s.npUntil), s.npGen
}

// setNoProvider remembers the answer for noProviderTTL, unless a config push
// (which bumps the generation) happened since the request that got it began.
func (s *server) setNoProvider(gen uint64) {
	s.npMu.Lock()
	defer s.npMu.Unlock()
	if s.npGen == gen {
		s.npUntil = s.now().Add(noProviderTTL)
	}
}

// resetNoProvider forgets the cached answer and invalidates in-flight ones.
func (s *server) resetNoProvider() {
	s.npMu.Lock()
	defer s.npMu.Unlock()
	s.npGen++
	s.npUntil = time.Time{}
}

// enforcing reports whether permission checks may be on, so callers can skip
// work that only matters then.
func (s *server) enforcing() bool {
	cached, _ := s.noProviderState()
	return s.core != "" && !cached
}

// readSet is the answer to one authorize batch: which entities (and relation
// targets) the user may read, and the global permissions asked about.
type readSet struct {
	enforced bool
	ok       map[string]bool // entity ref -> readable
	global   map[string]bool
	found    map[string]bool // entity ref -> may be found, though not read; see discover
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
	var checks []authzCheck
	var refs []string
	seen := map[string]bool{}
	add := func(e *Entity) {
		if ref := e.Ref(); !seen[ref] {
			seen[ref] = true
			refs = append(refs, ref)
			checks = append(checks, authzCheck{permEntityRead, &authzResource{typeEntity, ref, e}})
		}
	}
	for _, e := range entities {
		add(e)
	}
	for _, e := range entities {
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
		checks = append(checks, authzCheck{permEntityRead, &authzResource{Type: typeEntity, Ref: probe}})
	}
	for _, g := range globals {
		checks = append(checks, authzCheck{Permission: g})
	}
	if len(checks) == 0 {
		// Nothing to decide, but ask anyway so that an empty match set shows an
		// outage the same way a non-empty one does; the answer is ignored.
		checks = append(checks, authzCheck{Permission: permEntityRead})
	}
	allow, enforced, err := s.authorize(ctx, identity, checks)
	if err != nil {
		slog.ErrorContext(ctx, "permission check failed", "err", err)
		return nil, err
	}
	if !enforced {
		return rs, nil
	}
	rs.enforced = true
	for i, ref := range refs {
		rs.ok[ref] = allow[i]
	}
	for i, g := range globals {
		rs.global[g] = allow[len(allow)-len(globals)+i]
	}
	return rs, nil
}

// discover asks, for es, entities rs does not let the user read, whether
// they may find them (catalog.entity.discover), in one batch, and keeps the
// answer in rs.
func (s *server) discover(ctx context.Context, identity string, rs *readSet, es []*Entity) error {
	if !rs.enforced {
		return nil
	}
	var checks []authzCheck
	var refs []string
	seen := map[string]bool{}
	for _, e := range es {
		if ref := e.Ref(); !seen[ref] {
			seen[ref] = true
			refs = append(refs, ref)
			checks = append(checks, authzCheck{permEntityDiscover, &authzResource{typeEntity, ref, e}})
		}
	}
	if len(checks) == 0 {
		return nil
	}
	allow, enforced, err := s.authorize(ctx, identity, checks)
	if err != nil {
		slog.ErrorContext(ctx, "permission check failed", "err", err)
		return err
	}
	rs.found = map[string]bool{}
	for i, ref := range refs {
		rs.found[ref] = enforced && allow[i]
	}
	return nil
}

// limited reports whether e may be found but not read.
func (rs *readSet) limited(e *Entity) bool {
	return rs != nil && rs.enforced && !rs.ok[e.Ref()] && rs.found[e.Ref()]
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
func (rs *readSet) can(e *Entity) bool { return !rs.enforced || rs.ok[e.Ref()] }

// allows reports whether a global permission asked for in readable is held.
func (rs *readSet) allows(permission string) bool { return !rs.enforced || rs.global[permission] }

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
		return t != nil && !rs.ok[t.Ref()]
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
	allow, enforced, err := s.authorize(ctx, identity, []authzCheck{{Permission: permission}})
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
