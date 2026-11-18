// Package workflowfields reads the entity fields of a catalog Workflow
// (spec.fields) and resolves what a run gives them, as workflow.v1 has
// every engine do: each value is refs to catalog entities the user
// starting the run may read, which must be ones the field's match
// selects; the permission check gets them in full. An engine
// resolves them before it starts a run, and again wherever a run is retried
// or run again, so the permission check sees the same entities.
package workflowfields

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
)

const (
	// DefaultMaxItems is how many entities a multiple field takes when its
	// maxItems is left out.
	DefaultMaxItems = 10
	maxMaxItems     = 50
	maxFields       = 20
	maxKinds        = 20
)

var (
	fieldNameRE = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)
	nameRE      = regexp.MustCompile(`^[a-z0-9]([a-z0-9._-]{0,62}[a-z0-9])?$`)
	kindRE      = regexp.MustCompile(`^[a-z][a-z0-9]*(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*$`)
)

// Field is an entity field: the entities its match selects, one or, when
// Multiple, up to MaxItems.
type Field struct {
	Name     string
	Match    entitymatch.Match
	Multiple bool
	MaxItems int
}

// Parse reads a Workflow's spec.fields. An error says what is wrong with
// them, which is the Workflow's to fix: an engine refuses to start it.
func Parse(spec map[string]any) (map[string]Field, error) {
	raw, ok := spec["fields"]
	if !ok || raw == nil {
		return map[string]Field{}, nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil, err
	}
	var in map[string]struct {
		Entity   *entitymatch.Match `json:"entity"`
		Multiple bool               `json:"multiple"`
		MaxItems int                `json:"maxItems"`
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return nil, fmt.Errorf("spec.fields: %v", err)
	}
	if len(in) > maxFields {
		return nil, fmt.Errorf("spec.fields: at most %d", maxFields)
	}
	out := make(map[string]Field, len(in))
	for name, f := range in {
		where := "spec.fields." + name
		switch {
		case !fieldNameRE.MatchString(name):
			return nil, fmt.Errorf("spec.fields: %q is not a field name", name)
		case f.Entity == nil:
			return nil, fmt.Errorf("%s.entity: required", where)
		case len(f.Entity.Kinds) == 0 || len(f.Entity.Kinds) > maxKinds:
			return nil, fmt.Errorf("%s.entity.kinds: 1 to %d kinds", where, maxKinds)
		case f.MaxItems < 0 || f.MaxItems > maxMaxItems:
			return nil, fmt.Errorf("%s.maxItems: 1 to %d", where, maxMaxItems)
		}
		for _, k := range f.Entity.Kinds {
			if !kindRE.MatchString(strings.ToLower(k)) {
				return nil, fmt.Errorf("%s.entity.kinds: %q is not a kind", where, k)
			}
		}
		if err := f.Entity.Check(); err != nil {
			return nil, fmt.Errorf("%s.entity: %v", where, err)
		}
		max := 1
		if f.Multiple {
			max = f.MaxItems
			if max == 0 {
				max = DefaultMaxItems
			}
		}
		out[name] = Field{Name: name, Match: *f.Entity, Multiple: f.Multiple, MaxItems: max}
	}
	return out, nil
}

// Refs reads a value of f: one ref, or several comma-separated when f is
// multiple, each made full and lowercase, a ref without a kind taking
// the match's first and one without a namespace default. Repeats count
// once. problem says why the value cannot be read.
func (f Field) Refs(v any) (refs []string, problem string) {
	s, ok := v.(string)
	if !ok {
		return nil, "must be text: entity refs"
	}
	parts := []string{s}
	if f.Multiple {
		parts = strings.Split(s, ",")
	}
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		ref, ok := f.normalize(p)
		if !ok {
			return nil, fmt.Sprintf("%q is not an entity ref, such as %s:default/name", p, strings.ToLower(f.Match.Kinds[0]))
		}
		if !slices.Contains(refs, ref) {
			refs = append(refs, ref)
		}
	}
	if len(refs) > f.MaxItems {
		return nil, fmt.Sprintf("at most %d entities", f.MaxItems)
	}
	return refs, ""
}

func (f Field) normalize(s string) (string, bool) {
	s = strings.ToLower(s)
	kind, ns := strings.ToLower(f.Match.Kinds[0]), "default"
	if k, rest, ok := strings.Cut(s, ":"); ok {
		kind, s = k, rest
	}
	if n, rest, ok := strings.Cut(s, "/"); ok {
		ns, s = n, rest
	}
	if !kindRE.MatchString(kind) || !nameRE.MatchString(ns) || !nameRE.MatchString(s) {
		return "", false
	}
	return kind + ":" + ns + "/" + s, true
}

// Reader reads an entity for a permission check about a person, as
// catalog.Client's Read does: catalog.ErrNotFound for one they may not
// read, else the entity as they see it and in full.
type Reader interface {
	Read(ctx context.Context, ref, identity string) (*catalog.Entity, error)
}

// Resolved is what a run's entity fields hold.
type Resolved struct {
	// Values are the run's values for the fields: the full refs,
	// comma-separated.
	Values map[string]string
	// Refs and Entities are every entity, once each, in the order of
	// the fields' names and then their values, for context.entities: in
	// full, for the permission check only.
	Refs     []string
	Entities []json.RawMessage
	// Context is context.fields: field name to the entity in full, or to
	// the list of them for a multiple field.
	Context map[string]any
}

// Resolve reads what values give the entity fields for the person
// identity is. problems says, by field, what is wrong with a value: not
// refs, too many, an entity they may not read, or one the field's match
// does not select, in full. A field left out, or empty, resolves to
// nothing; whether it is required is the engine's to say. err is a
// catalog that cannot answer.
func Resolve(ctx context.Context, fields map[string]Field, values map[string]any, r Reader, identity string) (*Resolved, map[string]string, error) {
	out := &Resolved{Values: map[string]string{}, Context: map[string]any{}}
	problems := map[string]string{}
	names := make([]string, 0, len(fields))
	for name := range fields {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		f := fields[name]
		v := values[name]
		if v == nil || v == "" {
			continue
		}
		refs, problem := f.Refs(v)
		if problem != "" {
			problems[name] = problem
			continue
		}
		var got []json.RawMessage
		for _, ref := range refs {
			e, err := r.Read(ctx, ref, identity)
			if errors.Is(err, catalog.ErrNotFound) {
				problem = fmt.Sprintf("no entity %s, or you may not read it", ref)
				break
			}
			if err != nil {
				return nil, nil, err
			}
			raw := e.Full
			if !f.Selects(raw) {
				problem = fmt.Sprintf("%s is not one this field takes", ref)
				break
			}
			got = append(got, raw)
		}
		if problem != "" {
			problems[name] = problem
			continue
		}
		if len(refs) == 0 {
			continue
		}
		out.Values[name] = strings.Join(refs, ",")
		if f.Multiple {
			out.Context[name] = got
		} else {
			out.Context[name] = got[0]
		}
		for i, ref := range refs {
			if !slices.Contains(out.Refs, ref) {
				out.Refs = append(out.Refs, ref)
				out.Entities = append(out.Entities, got[i])
			}
		}
	}
	return out, problems, nil
}

// Selects reports whether the field's match selects raw, an entity as
// catalog.v1 answers it.
func (f Field) Selects(raw json.RawMessage) bool {
	var e struct {
		APIVersion string `json:"apiVersion"`
		Kind       string `json:"kind"`
		Metadata   struct {
			Annotations map[string]string `json:"annotations"`
		} `json:"metadata"`
		Spec map[string]any `json:"spec"`
	}
	if json.Unmarshal(raw, &e) != nil {
		return false
	}
	t, _ := e.Spec["type"].(string)
	return f.Match.Matches(entitymatch.Entity{APIVersion: e.APIVersion, Kind: e.Kind, Type: t, Annotations: e.Metadata.Annotations})
}
