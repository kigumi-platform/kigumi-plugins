package workflowfields

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitytemplate"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/picker"
)

// A picker field takes the values of a picker.v1 picker, such as a region
// or a branch, instead of entities: the form draws that picker, and the
// engine asks its provider, as the user starting the run, to name each
// value (lookup). A value the provider answers as missing, or as one it
// would not offer (disabled), is refused, and so is the run when the
// provider cannot answer: the picker only suggests, the engine decides.

// PickerField is a picker field of a Workflow's spec.fields.
type PickerField struct {
	Name string
	// Named is a named picker of kigumi.yml, such as region; else Source
	// is the picker, <plugin>/<id>, called with Params.
	Named  string
	Source string
	// Params are the picker's parameters, by name: templates of the entity
	// the run is for, a list sent comma-separated.
	Params map[string][]*entitytemplate.Template
	// Depends are other fields of the form, sent to the picker as
	// values=NAME=value, as a page's picker sends the fields it depends on.
	Depends  []string
	Multiple bool
	MaxItems int
}

var (
	sourceRE    = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?/[a-z0-9][a-z0-9-]{0,62}$`)
	pickerIDRE  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	callerParam = []string{"q", "limit", "cursor", "value", "values"}
	// elementAttrs are the attributes of the form's <kigumi-picker-source>
	// that are its own, never a parameter (ui-shell's picker.js
	// SOURCE_ATTRS and GLOBAL_ATTRS, tied by a test), so a Workflow
	// cannot name a parameter the form could not send.
	elementAttrs = []string{"name", "source", "label", "class", "id", "style", "hidden", "title", "lang", "dir", "slot", "role", "tabindex"}
)

const maxParams = 20

// ParsePickers reads the picker fields of a Workflow's spec.fields; Parse
// reads its entity fields. An error says what is wrong with them, which is
// the Workflow's to fix: an engine refuses to start it.
func ParsePickers(spec map[string]any) (map[string]PickerField, error) {
	raw, ok := spec["fields"]
	if !ok || raw == nil {
		return map[string]PickerField{}, nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil, err
	}
	var all map[string]map[string]json.RawMessage
	if err := json.Unmarshal(b, &all); err != nil {
		return nil, fmt.Errorf("spec.fields: %v", err)
	}
	out := map[string]PickerField{}
	for _, name := range slices.Sorted(maps.Keys(all)) {
		p, ok := all[name]["picker"]
		if !ok {
			continue
		}
		where := "spec.fields." + name
		var f struct {
			Picker struct {
				Name    string         `json:"name"`
				Source  string         `json:"source"`
				Params  map[string]any `json:"params"`
				Depends []string       `json:"depends"`
			} `json:"picker"`
			Multiple bool `json:"multiple"`
			MaxItems int  `json:"maxItems"`
		}
		dec := json.NewDecoder(bytes.NewReader(mustJSON(map[string]json.RawMessage{"picker": p, "multiple": all[name]["multiple"], "maxItems": all[name]["maxItems"]})))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&f); err != nil {
			return nil, fmt.Errorf("%s.picker: %v", where, err)
		}
		pk := f.Picker
		switch {
		case !fieldNameRE.MatchString(name):
			return nil, fmt.Errorf("spec.fields: %q is not a field name", name)
		case (pk.Name == "") == (pk.Source == ""):
			return nil, fmt.Errorf("%s.picker: name or source, one of them", where)
		case pk.Name != "" && !pickerIDRE.MatchString(pk.Name):
			return nil, fmt.Errorf("%s.picker.name: %q is not a named picker, such as region", where, pk.Name)
		case pk.Name != "" && len(pk.Params) > 0:
			return nil, fmt.Errorf("%s.picker.params: a named picker takes its parameters from kigumi.yml", where)
		case pk.Source != "" && !sourceRE.MatchString(pk.Source):
			return nil, fmt.Errorf("%s.picker.source: %q is not a picker, such as picker-static/regions", where, pk.Source)
		case len(pk.Params) > maxParams:
			return nil, fmt.Errorf("%s.picker.params: at most %d", where, maxParams)
		case len(pk.Depends) > maxFields:
			return nil, fmt.Errorf("%s.picker.depends: at most %d", where, maxFields)
		case f.MaxItems < 0 || f.MaxItems > maxMaxItems:
			return nil, fmt.Errorf("%s.maxItems: 1 to %d", where, maxMaxItems)
		}
		field := PickerField{Name: name, Named: pk.Name, Source: pk.Source, Params: map[string][]*entitytemplate.Template{}, Multiple: f.Multiple, MaxItems: 1}
		if f.Multiple {
			field.MaxItems = cmpOr(f.MaxItems, DefaultMaxItems)
		}
		for _, k := range slices.Sorted(maps.Keys(pk.Params)) {
			pw := where + ".picker.params." + k
			switch {
			case !picker.ValidParamName(k):
				return nil, fmt.Errorf("%s: not a parameter name: lowercase letters, digits and hyphens", pw)
			case slices.Contains(callerParam, k):
				return nil, fmt.Errorf("%s: %s is the caller's, not the Workflow's", pw, k)
			case slices.Contains(elementAttrs, k), strings.HasPrefix(k, "data-"), strings.HasPrefix(k, "aria-"):
				return nil, fmt.Errorf("%s: the form's picker element keeps %s for itself, so it cannot be sent as a parameter", pw, k)
			}
			var items []string
			switch v := pk.Params[k].(type) {
			case string:
				items = []string{v}
			case []any:
				for _, it := range v {
					s, ok := it.(string)
					if !ok {
						return nil, fmt.Errorf("%s: a string or a list of strings", pw)
					}
					items = append(items, s)
				}
			default:
				return nil, fmt.Errorf("%s: a string or a list of strings", pw)
			}
			if len(items) == 0 || len(items) > 50 {
				return nil, fmt.Errorf("%s: 1 to 50 items", pw)
			}
			for _, it := range items {
				t, err := entitytemplate.Parse(it)
				if err != nil {
					return nil, fmt.Errorf("%s: %q: %v", pw, it, err)
				}
				field.Params[k] = append(field.Params[k], t)
			}
		}
		for _, d := range pk.Depends {
			switch {
			case !fieldNameRE.MatchString(d):
				return nil, fmt.Errorf("%s.picker.depends: %q is not a field name", where, d)
			case d == name:
				return nil, fmt.Errorf("%s.picker.depends: a field cannot depend on itself", where)
			case slices.Contains(field.Depends, d):
				return nil, fmt.Errorf("%s.picker.depends: %s twice", where, d)
			}
			field.Depends = append(field.Depends, d)
		}
		out[name] = field
	}
	return out, nil
}

func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

func cmpOr(a, b int) int {
	if a != 0 {
		return a
	}
	return b
}

// Values reads a value of f: one value, or several comma-separated when f
// is multiple, each trimmed, repeats counted once. problem says why the
// value cannot be read.
func (f PickerField) Values(v any) (values []string, problem string) {
	s, ok := v.(string)
	if !ok {
		return nil, "must be text"
	}
	parts := []string{s}
	if f.Multiple {
		parts = strings.Split(s, ",")
	}
	for _, p := range parts {
		p = strings.TrimSpace(p)
		switch {
		case p == "", slices.Contains(values, p):
			continue
		case len(p) > picker.MaxValue:
			return nil, fmt.Sprintf("a value is at most %d characters", picker.MaxValue)
		}
		values = append(values, p)
	}
	if len(values) > f.MaxItems {
		return nil, fmt.Sprintf("at most %d values", f.MaxItems)
	}
	return values, ""
}

// Fill is the picker's parameters for a run for target (nil for none): the
// templates filled in, a list comma-separated. missing names the template
// that cannot be filled in, as the entity has no value for it, in which
// case the field takes nothing.
func (f PickerField) Fill(target *entitytemplate.Entity) (params url.Values, missing string) {
	params = url.Values{}
	for _, k := range slices.Sorted(maps.Keys(f.Params)) {
		var items []string
		for _, t := range f.Params[k] {
			v, ok := t.Expand(target, nil)
			if !ok {
				return nil, t.String()
			}
			items = append(items, v)
		}
		params.Set(k, strings.Join(items, ","))
	}
	return params, ""
}

// Unfilled is the problem to give for a value of a field whose parameters
// cannot be filled in for the run: template is the one that cannot.
func Unfilled(template string) string {
	return fmt.Sprintf("takes nothing for this run: the entity it runs for has no value for %s", template)
}

// Lookuper names a picker's values as a person sees them, as
// picker.Client does.
type Lookuper interface {
	Named(ctx context.Context, identity string) (map[string]picker.Named, error)
	Lookup(ctx context.Context, identity, source string, params url.Values, values []string) ([]picker.LookupItem, error)
}

// ResolvePickers checks what values give the picker fields for the person
// identity is, asking each field's picker to name each value: the values
// of the fields, each list comma-separated, and problems by field name for
// those that are not picker's to give, which refuse the run. target is
// the entity the run is for, nil for none. An error is a picker that cannot
// answer, which refuses the run too: a value is never taken unchecked.
//
// A field left out, or empty, resolves to nothing; whether it is required
// is the engine's form's.
func ResolvePickers(ctx context.Context, fields map[string]PickerField, values map[string]any, l Lookuper, identity string, target *entitytemplate.Entity) (map[string]string, map[string]string, error) {
	out, problems := map[string]string{}, map[string]string{}
	var named map[string]picker.Named
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		f := fields[name]
		raw, ok := values[name]
		if !ok || raw == nil {
			continue
		}
		vals, problem := f.Values(raw)
		if problem != "" {
			problems[name] = problem
			continue
		}
		if len(vals) == 0 {
			continue
		}
		source, params := f.Source, url.Values{}
		if f.Named != "" {
			if named == nil {
				var err error
				if named, err = l.Named(ctx, identity); err != nil {
					return nil, nil, fmt.Errorf("named pickers: %w", err)
				}
			}
			n, ok := named[f.Named]
			if !ok {
				problems[name] = "This field's picker isn't available to you"
				continue
			}
			source = n.Source
			for k, v := range n.Params {
				params.Set(k, strings.Join(v, ","))
			}
		} else {
			var missing string
			if params, missing = f.Fill(target); missing != "" {
				problems[name] = Unfilled(missing)
				continue
			}
		}
		for _, d := range f.Depends {
			if v, ok := values[d].(string); ok && v != "" {
				params.Add("values", d+"="+v)
			}
		}
		items, err := l.Lookup(ctx, identity, source, params, vals)
		switch {
		case errors.Is(err, picker.ErrNotFound):
			problems[name] = "This field's picker isn't available to you"
			continue
		case errors.Is(err, picker.ErrNoLookup):
			return nil, nil, fmt.Errorf("field %s: picker %s cannot check values: its provider has no lookup", name, source)
		case err != nil:
			return nil, nil, fmt.Errorf("field %s: picker %s: %w", name, source, err)
		}
		for _, it := range items {
			switch {
			case it.Missing:
				problems[name] = fmt.Sprintf("%q isn't a value you can pick", it.Value)
			case it.Disabled != "":
				problems[name] = fmt.Sprintf("%q can't be picked: %s", it.Value, it.Disabled)
			}
			if problems[name] != "" {
				break
			}
		}
		if problems[name] == "" {
			out[name] = strings.Join(vals, ",")
		}
	}
	return out, problems, nil
}
