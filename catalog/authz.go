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
)

const (
	permEntityRead   = "catalog.entity.read"
	permProblemsRead = "catalog.problems.read"
	typeEntity       = "catalog-entity"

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
}

// readable checks entity.read for entities and for every relation target that
// exists in x, in one batch with the optional global permissions. probe, when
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
			}
		}
		for _, ref := range originRefs(e) {
			if t := x.get(ref); t != nil {
				add(t)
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
	spec := redactSpec(e, catalogspec.FieldsOf(e.Kind, x.extra), hidden)
	if kept == nil && spec == nil {
		return e
	}
	c := *e
	if kept != nil {
		c.Relations = kept
	}
	if spec != nil {
		c.Spec = spec
	}
	return &c
}

// redactSpec returns a copy of e's spec without the refs hidden reports in
// its ref fields (fields, its kind's), or nil when there are none. Ref fields hold full refs once
// loaded; anything else in them is left alone.
func redactSpec(e *Entity, fields []catalogspec.RefField, hidden func(ref string) bool) map[string]any {
	var out map[string]any
	edit := func(k string, v any) {
		if out == nil {
			out = make(map[string]any, len(e.Spec))
			for k, v := range e.Spec {
				out[k] = v
			}
		}
		if v == nil {
			delete(out, k)
		} else {
			out[k] = v
		}
	}
	for _, f := range fields {
		switch v := e.Spec[f.Name].(type) {
		case string:
			if hidden(v) {
				edit(f.Name, nil)
			}
		case []any:
			var keep []any
			drop := false
			for _, item := range v {
				if s, ok := item.(string); ok && hidden(s) {
					drop = true
					continue
				}
				keep = append(keep, item)
			}
			if drop {
				if keep == nil {
					keep = []any{}
				}
				edit(f.Name, keep)
			}
		}
	}
	return out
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
