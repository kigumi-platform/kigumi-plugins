// Package entitymatch selects catalog entities as an extension match of
// catalog-entity-ui.v1 does: by kind, spec.type and annotations, leaving out
// those a not entry selects. Plugins use it for the matches admins and
// entity authors write, and to send them to the catalog.
package entitymatch

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
)

// Header is the request header in which the catalog lists the optional
// match fields it applies, such as "not".
const Header = "Kigumi-Match"

// MaxNot bounds the entries of not.
const MaxNot = 20

// Match selects entities: every field given must match, and a field matches
// when any of its values does. An empty match selects every entity. An
// entity that any entry of Not selects is left out.
type Match struct {
	Kinds       []string          `json:"kinds,omitempty"`
	Types       []string          `json:"types,omitempty"`
	Annotations map[string]string `json:"annotations,omitempty"`
	Not         []Match           `json:"not,omitempty"`
}

// Entity is what a match looks at.
type Entity struct {
	APIVersion  string // with Kind, says the entity's kind ref
	Kind        string
	Type        string // spec.type, "" when it has none
	Annotations map[string]string
}

// Check reports what is wrong with m: a not entry that is empty, so would
// leave out every entity, or has a not of its own, or too many entries.
func (m *Match) Check() error {
	if len(m.Not) > MaxNot {
		return fmt.Errorf("not: at most %d entries", MaxNot)
	}
	for i, n := range m.Not {
		switch {
		case len(n.Not) > 0:
			return fmt.Errorf("not[%d]: an entry has no not of its own", i)
		case n.selectsAll():
			return fmt.Errorf("not[%d]: give kinds, types or annotations; an empty entry leaves out every entity", i)
		}
	}
	return nil
}

func (m *Match) selectsAll() bool {
	return len(m.Kinds) == 0 && len(m.Types) == 0 && len(m.Annotations) == 0
}

// Matches reports whether m selects e.
func (m *Match) Matches(e Entity) bool {
	if !m.fields(e) {
		return false
	}
	return !slices.ContainsFunc(m.Not, func(n Match) bool { return n.fields(e) })
}

// fields reports whether e has what kinds, types and annotations ask for.
func (m *Match) fields(e Entity) bool {
	if ref := KindRef(e.APIVersion, e.Kind); len(m.Kinds) > 0 && !slices.ContainsFunc(m.Kinds, func(k string) bool { return strings.EqualFold(k, ref) }) {
		return false
	}
	if len(m.Types) > 0 && !slices.Contains(m.Types, e.Type) {
		return false
	}
	for k, want := range m.Annotations {
		got, ok := e.Annotations[k]
		if !ok || want != "*" && got != want {
			return false
		}
	}
	return true
}

// coreAPIVersions are the apiVersions of the built-in kinds' documents, as
// kigumi/spec/catalog has them.
var coreAPIVersions = []string{"kigumi/v1", "backstage.io/v1alpha1", "backstage.io/v1beta1"}

// KindRef answers the kind ref of an entity's kind, as kinds in a match
// name it: the lowercase kind for a built-in kind (component), and the
// lowercase kind and its group for any other (policy.rbac.kigumi). A match
// names a kind that is not built in with its group, so installing another
// group's kind of the same name never changes what it selects. No
// apiVersion is a built-in kind's.
func KindRef(apiVersion, kind string) string {
	kind = strings.ToLower(kind)
	if apiVersion == "" || slices.Contains(coreAPIVersions, apiVersion) {
		return kind
	}
	group, _, _ := strings.Cut(apiVersion, "/")
	return kind + "." + group
}

// Exclude is m with entries added to its not, for a plugin that leaves some
// entities out whatever its admin wrote. It never changes m.
func (m Match) Exclude(entries ...Match) Match {
	m.Not = slices.Concat(m.Not, entries)
	return m
}

// Supports reports whether the catalog that sent r, a request for a
// plugin's extensions, applies the optional match field, such as "not".
func Supports(r *http.Request, field string) bool {
	for _, v := range r.Header.Values(Header) {
		for f := range strings.SplitSeq(v, ",") {
			if strings.TrimSpace(f) == field {
				return true
			}
		}
	}
	return false
}

// Schema is the JSON schema of a match, for a plugin's configSchema.
func Schema(description string) map[string]any {
	annotations := map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}, "description": `Annotations the entity must have: "*" for any value, otherwise this exact value`}
	fields := func() map[string]any {
		return map[string]any{
			"kinds":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Entity kinds, compared without case: component, or policy.rbac.kigumi for a kind that is not built in"},
			"types":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Values of spec.type"},
			"annotations": annotations,
		}
	}
	props := fields()
	props["not"] = map[string]any{
		"type": "array", "minItems": 1, "maxItems": MaxNot,
		"description": "Entities to leave out: an entity any entry selects is not selected",
		"items": map[string]any{
			"type": "object", "additionalProperties": false, "minProperties": 1,
			"properties": fields(),
		},
	}
	return map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"description":          description,
		"properties":           props,
	}
}
