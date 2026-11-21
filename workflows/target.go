package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitytemplate"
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

// appliesTo says e names t in spec.targets. A Workflow that does not, or
// whose targets cannot be read, is for no entity: one team's mistake should
// not take the list from everyone.
func (e *entity) appliesTo(t *target) bool {
	var targets []json.RawMessage
	if json.Unmarshal(e.Spec.Targets, &targets) != nil {
		return false
	}
	// An entry that is not a selector, such as one with a bad not or a
	// misspelt key, selects nothing, rather than more than its author meant.
	return slices.ContainsFunc(targets, func(raw json.RawMessage) bool {
		m, err := readTarget(raw)
		return err == nil && matches(&m, t)
	})
}

// readTarget reads one entry of spec.targets strictly: a key a selector
// does not have is an error, not dropped, as is what Check refuses, a kind
// the tab never takes as written (CheckKindRefs) and what the tab cannot
// tell, which has no user, tier or problems to look at. The tab and the
// Workflow's problems both read entries with it, so an entry the page
// reports is one that selects nothing.
func readTarget(raw json.RawMessage) (entitymatch.Match, error) {
	var m entitymatch.Match
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return entitymatch.Match{}, errors.New(strings.TrimPrefix(err.Error(), "json: "))
	}
	if err := cmp.Or(m.Check(), m.CheckKindRefs()); err != nil {
		return m, err
	}
	switch m.Asks() {
	case "user":
		return m, errors.New("me, my-groups and a filter that reads user need a user, and the tab has none to look at")
	case "tiers":
		return m, errors.New("tiers cannot be told by the tab")
	case "problems":
		return m, errors.New("problems cannot be told by the tab")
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
		writeError(w, http.StatusBadGateway, "catalog_error", "the catalog cannot be read")
	case code == http.StatusNotFound:
		writeError(w, http.StatusNotFound, "not_found", "no such entity")
	case code != http.StatusOK || json.Unmarshal(body, &t) != nil:
		slog.WarnContext(r.Context(), "cannot read the catalog", "status", code)
		writeError(w, http.StatusBadGateway, "catalog_error", "the catalog cannot be read")
	default:
		return &t, true
	}
	return nil, false
}
