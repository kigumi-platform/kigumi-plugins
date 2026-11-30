package main

import (
	"encoding/json"
	"maps"
	"slices"
)

// inherited are the spec fields an Instance takes from what it is an
// instance of when it names none, and the default kind of each's refs ("" for
// a field that is not a ref).
var inherited = []struct{ field, defKind string }{{"type", ""}, {"owner", "group"}}

// inheritFills are the fills that give each Instance of ents the fields
// it leaves out (inherited) from what it is an instance of, in pool by
// ref, as that one is filled in: as its source has it, else as fills (by
// ref, such as the defaults providers' answers about it) fill it, first
// that may. They come before any other fill of the instance, so a
// default never covers its component's value; name is the catalog's, who
// fills them in. It answers too the instances as they would be filled in,
// by ref, for the defaults providers to be asked about.
func inheritFills(ents, pool []*Entity, fills map[string][]pendingFill, global []string, name string) (map[string][]pendingFill, map[string]*Entity) {
	byRef := map[string]*Entity{}
	for _, e := range pool {
		byRef[e.Ref()] = e
	}
	out, as := map[string][]pendingFill{}, map[string]*Entity{}
	for _, e := range ents {
		if !e.is("Instance") {
			continue
		}
		of := byRef[specString(e, "instanceOf")]
		if of == nil {
			continue
		}
		var spec map[string]any
		for _, f := range inherited {
			if specString(e, f.field) != "" {
				continue
			}
			v := filledString(of, f.field, fills[of.Ref()], global)
			if f.defKind != "" && v != "" {
				full, err := parseRef(v, f.defKind)
				if err != nil {
					continue
				}
				v = full
			}
			if v == "" {
				continue
			}
			raw, _ := json.Marshal(v)
			out[e.Ref()] = append(out[e.Ref()], pendingFill{Path: []string{"spec", f.field}, Value: raw, Plugin: name, From: of.Ref()})
			if spec == nil {
				spec = maps.Clone(e.Spec)
				if spec == nil {
					spec = map[string]any{}
				}
			}
			spec[f.field] = v
		}
		if spec != nil {
			c := *e
			c.Spec = spec
			as[e.Ref()] = &c
		}
	}
	return out, as
}

// filledString is e's spec field as e is filled in: as written, else the
// first of fills that sets it and may.
func filledString(e *Entity, field string, fills []pendingFill, global []string) string {
	if v := specString(e, field); v != "" {
		return v
	}
	for _, f := range fills {
		if !slices.Equal(f.Path, []string{"spec", field}) {
			continue
		}
		if _, msg := checkFill(f, global, nil); msg != "" {
			continue
		}
		var v string
		if json.Unmarshal(f.Value, &v) == nil && v != "" {
			return v
		}
	}
	return ""
}
