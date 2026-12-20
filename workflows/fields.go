package main

import (
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitytemplate"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/workflowfields"
)

// A Workflow's spec.fields makes some of its form fields entity fields:
// their values are refs to catalog entities its entity selector selects. The
// form offers those entities through the field picker (picker.go), and the
// engine checks the refs again as the user.

// entityFields reads the Workflow's spec.fields.
func (e *entity) entityFields() (map[string]workflowfields.Field, error) {
	return workflowfields.Parse(map[string]any{"fields": e.Spec.Fields})
}

// markEntityFields tells the form which fields take entities: field.entity
// is {source, multiple, maxItems}, source being the field picker as
// <kigumi-picker source> names it, and, for a field whose where takes the
// values of other fields, depends, their names, which the form gives the
// picker's depends attribute.
func (s *server) markEntityFields(fields []field, entityFields map[string]workflowfields.Field) {
	for _, f := range fields {
		name, _ := f["name"].(string)
		ef, ok := entityFields[name]
		if !ok {
			continue
		}
		marker := map[string]any{"source": s.name + "/" + fieldPicker, "multiple": ef.Multiple, "maxItems": ef.MaxItems}
		if deps := ef.DependsOn(); len(deps) > 0 {
			marker["depends"] = deps
		}
		f["entity"] = marker
	}
}

// markPickerFields tells the form which fields take a picker's values:
// field.picker is {source or name, params, depends, multiple, maxItems},
// params filled in from t, the entity the run is for (nil for none), each
// list comma-separated, which the form gives a <kigumi-picker-source> as
// attributes. When a template cannot be filled in, unfilled names it, and
// the field takes nothing, as the engine refuses any value for it.
func markPickerFields(fields []field, pickerFields map[string]workflowfields.PickerField, t *target) {
	var e *entitytemplate.Entity
	if t != nil {
		e = &t.Entity
	}
	for _, f := range fields {
		name, _ := f["name"].(string)
		pf, ok := pickerFields[name]
		if !ok {
			continue
		}
		marker := map[string]any{"multiple": pf.Multiple, "maxItems": pf.MaxItems}
		if pf.Named != "" {
			marker["name"] = pf.Named
		} else {
			marker["source"] = pf.Source
			params, missing := pf.Fill(e)
			if missing != "" {
				marker["unfilled"] = missing
			} else {
				flat := map[string]string{}
				for k := range params {
					flat[k] = params.Get(k)
				}
				marker["params"] = flat
			}
		}
		if len(pf.Depends) > 0 {
			marker["depends"] = pf.Depends
		}
		f["picker"] = marker
	}
}
