package main

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
)

// A Workflow can name the entities it is for in spec.targets, and fill form
// fields from them with spec.prefill. Its form then opens for one entity,
// from that entity's tab.

var templateFieldRE = regexp.MustCompile(`\{([^{}]*)\}`)

// target is the entity a workflow is opened for.
type target struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Metadata   struct {
		Name        string            `json:"name"`
		Namespace   string            `json:"namespace"`
		Title       string            `json:"title"`
		Labels      map[string]string `json:"labels"`
		Annotations map[string]string `json:"annotations"`
	} `json:"metadata"`
	Spec map[string]any `json:"spec"`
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
	ty, _ := t.Spec["type"].(string)
	return m.Matches(entitymatch.Entity{APIVersion: t.APIVersion, Kind: t.Kind, Type: ty, Annotations: t.Metadata.Annotations})
}

// field reads a template field: name, namespace, kind (lowercase),
// spec.<field> (a string), labels.<key> or annotations.<key>.
func (t *target) field(f string) string {
	switch f {
	case "name":
		return t.Metadata.Name
	case "namespace":
		return t.Metadata.Namespace
	case "kind":
		return strings.ToLower(t.Kind)
	}
	group, key, _ := strings.Cut(f, ".")
	switch group {
	case "spec":
		v, _ := t.Spec[key].(string)
		return v
	case "labels":
		return t.Metadata.Labels[key]
	case "annotations":
		return t.Metadata.Annotations[key]
	}
	return ""
}

// expand fills tmpl in; ok is false when t has no value for a field of it.
func (t *target) expand(tmpl string) (v string, ok bool) {
	ok = true
	v = templateFieldRE.ReplaceAllStringFunc(tmpl, func(m string) string {
		s := t.field(m[1 : len(m)-1])
		ok = ok && s != ""
		return s
	})
	return v, ok
}

// appliesTo says e names t in spec.targets. A Workflow that does not, or
// whose targets cannot be read, is for no entity: one team's mistake should
// not take the list from everyone.
func (e *entity) appliesTo(t *target) bool {
	var targets []entitymatch.Match
	if json.Unmarshal(e.Spec.Targets, &targets) != nil {
		return false
	}
	// An entry with a bad not selects nothing, rather than more than its
	// author meant.
	return slices.ContainsFunc(targets, func(m entitymatch.Match) bool { return m.Check() == nil && matches(&m, t) })
}

// prefill is what t fills in of the form, by field. A field t has no value
// for is left to the user.
func (e *entity) prefill(t *target) map[string]string {
	out := map[string]string{}
	var templates map[string]string
	if t == nil || json.Unmarshal(e.Spec.Prefill, &templates) != nil {
		return out
	}
	for name, tmpl := range templates {
		if v, ok := t.expand(tmpl); ok {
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
	kind, rest, ok := strings.Cut(ref, ":")
	ns, name, ok2 := strings.Cut(rest, "/")
	if !ok || !ok2 || !nameRE.MatchString(kind) || !nameRE.MatchString(ns) || !nameRE.MatchString(name) {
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
		if st := s.settings.Load(); st == nil || st.tab == nil || !matches(st.tab, &t) {
			writeError(w, http.StatusNotFound, "not_found", "this entity has no workflows")
			return nil, false
		}
		return &t, true
	}
	return nil, false
}
