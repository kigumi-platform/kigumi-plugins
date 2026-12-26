package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitytemplate"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/workflowfields"
)

// A Workflow can name the entities it is for in spec.targets, and fill form
// fields from them with spec.prefill. Its form then opens for one entity,
// from that entity's tab. Prefills are entitytemplate templates.

// target is the entity a workflow is opened for.
type target struct {
	entitytemplate.Entity
}

func (t *target) ref() string {
	return entitymatch.KindRef(t.APIVersion, t.Kind) + ":" + t.Metadata.Namespace + "/" + t.Metadata.Name
}

func (t *target) title() string {
	if t.Metadata.Title != "" {
		return t.Metadata.Title
	}
	return t.Metadata.Name
}

// matches is the catalog's rule for what an extension applies to.
func matches(m *entitymatch.Match, t *target) bool {
	return m.Matches(t.ForMatch())
}

// asker answers whether a target entry that needs the catalog, one with
// tiers, problems, me, my-groups or a filter, takes the entity: catalogAsker.
type asker interface {
	takes(m entitymatch.Match) bool
}

// appliesTo says e names t in spec.targets. A Workflow that does not, or
// whose targets cannot be read, is for no entity: one team's mistake should
// not take the list from everyone. An entry the tab cannot tell alone is
// asked of the catalog (ask), only once its kinds take t.
func (e *entity) appliesTo(t *target, ask asker) bool {
	var targets []json.RawMessage
	if json.Unmarshal(e.Spec.Targets, &targets) != nil {
		return false
	}
	// An entry that is not a selector, such as one with a bad not or a
	// misspelt key, selects nothing, rather than more than its author meant.
	return slices.ContainsFunc(targets, func(raw json.RawMessage) bool { return selects(raw, t, ask) })
}

// selects says whether one selector takes t.
func selects(raw json.RawMessage, t *target, ask asker) bool {
	m, err := readTarget(raw)
	switch {
	case err != nil:
		return false
	case m.Asks() == "" && !m.HasFilter():
		return matches(&m, t)
	}
	kinds := entitymatch.Match{Kinds: m.Kinds}
	return matches(&kinds, t) && ask != nil && ask.takes(m)
}

// catalogAsker asks the catalog, as the user, whether a target entry takes
// t, for the entries the tab cannot tell alone: the catalog knows tiers,
// problems and who me and my-groups are, and applies the whole entry, as
// the engine's fields are applied (workflowfields' Find). Each entry is
// asked once a request. One the catalog cannot answer takes nothing.
type catalogAsker struct {
	ctx      context.Context
	cat      workflowfields.Querier
	identity string
	t        *target
	answers  map[string]bool
}

// askerFor is the catalogAsker of a request about t, for the user identity
// is; nil when there is no target.
func (s *server) askerFor(ctx context.Context, identity string, t *target) asker {
	if t == nil {
		return nil
	}
	return &catalogAsker{ctx: ctx, cat: &catalog.Client{Core: s.core, Token: s.coreToken, HTTP: s.client}, identity: identity, t: t}
}

func (a *catalogAsker) takes(m entitymatch.Match) bool {
	key, _ := json.Marshal(m)
	if ok, done := a.answers[string(key)]; done {
		return ok
	}
	_, ok, err := workflowfields.Field{}.Find(a.ctx, a.cat, a.identity, strings.ToLower(a.t.ref()), m)
	if err != nil {
		slog.WarnContext(a.ctx, "cannot ask the catalog whether a workflow is for an entity", "entity", a.t.ref(), "err", err)
		ok = false
	}
	if a.answers == nil {
		a.answers = map[string]bool{}
	}
	a.answers[string(key)] = ok
	return ok
}

// readTarget reads one entry of spec.targets strictly: a key a selector
// does not have is an error, not dropped, as is what CheckWithFilter
// refuses and a kind the tab never takes as written (CheckKindRefs). The
// tab and the Workflow's problems both read entries with it, so an entry
// the page reports is one that selects nothing.
func readTarget(raw json.RawMessage) (entitymatch.Match, error) {
	var m entitymatch.Match
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return entitymatch.Match{}, errors.New(strings.TrimPrefix(err.Error(), "json: "))
	}
	if err := cmp.Or(m.CheckWithFilter(), m.CheckKindRefs()); err != nil {
		return m, err
	}
	return m, nil
}

// prefill is what t fills in of the form, by field. A field t has no value
// for, or whose template does not parse, is left to the user.
func (e *entity) prefill(t *target) map[string]string {
	out := map[string]string{}
	var templates map[string]string
	if t == nil || json.Unmarshal(e.Spec.Prefill, &templates) != nil {
		return out
	}
	for name, s := range templates {
		tmpl, err := entitytemplate.Parse(s)
		if err != nil {
			slog.Warn("cannot read a prefill template", "workflow", e.Metadata.Namespace+"/"+e.Metadata.Name, "field", name, "err", err)
			continue
		}
		if v, ok := tmpl.Expand(&t.Entity, nil); ok {
			out[name] = v
		}
	}
	return out
}

// targetOf reads the entity the request's ?entity= names, as the user, or
// writes the error. Without the parameter it answers nil and true. An entity
// without the tab has no workflows, whatever they say: config has the last
// word.
func (s *server) targetOf(w http.ResponseWriter, r *http.Request, identity string) (*target, bool) {
	ref := r.URL.Query().Get("entity")
	if ref == "" {
		return nil, true
	}
	t, ok := s.readTarget(w, r, identity, ref)
	if !ok {
		return nil, false
	}
	if st := s.settings.Load(); st == nil || st.tab == nil || !matches(st.tab, t) {
		writeError(w, http.StatusNotFound, "not_found", "this entity has no workflows")
		return nil, false
	}
	return t, true
}

// splitRef splits an entity ref, kind:namespace/name.
func splitRef(ref string) (kind, ns, name string, ok bool) {
	kind, rest, ok1 := strings.Cut(ref, ":")
	ns, name, ok2 := strings.Cut(rest, "/")
	return kind, ns, name, ok1 && ok2 && nameRE.MatchString(kind) && nameRE.MatchString(ns) && nameRE.MatchString(name)
}

// readTarget reads the entity ref names, as the user, or writes the error.
func (s *server) readTarget(w http.ResponseWriter, r *http.Request, identity, ref string) (*target, bool) {
	kind, ns, name, ok := splitRef(ref)
	if !ok {
		writeError(w, http.StatusBadRequest, "bad_entity", "entity must be kind:namespace/name")
		return nil, false
	}
	code, body, err := s.coreCall(r.Context(), http.MethodGet, identity, "/_kigumi/cap/catalog.v1/entities/"+url.PathEscape(kind)+"/"+url.PathEscape(ns)+"/"+url.PathEscape(name), nil)
	var t target
	switch {
	case err != nil:
		slog.WarnContext(r.Context(), "cannot read the catalog", "err", err)
		writeError(w, http.StatusServiceUnavailable, "catalog_error", "the catalog cannot be read")
	case code == http.StatusNotFound:
		writeError(w, http.StatusNotFound, "not_found", "no such entity")
	case code != http.StatusOK || json.Unmarshal(body, &t) != nil:
		slog.WarnContext(r.Context(), "cannot read the catalog", "status", code)
		writeError(w, http.StatusServiceUnavailable, "catalog_error", "the catalog cannot be read")
	default:
		return &t, true
	}
	return nil, false
}
