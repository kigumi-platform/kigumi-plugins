package main

import (
	"cmp"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/workflowfields"
)

// A Workflow's spec.fields makes some of its form fields entity fields:
// their values are refs to catalog entities its match selects. The form
// offers those entities, and the engine checks the refs again as the user.

const (
	maxOptions      = 20 // suggestions an options answer gives
	maxOptionsAsked = 50 // entities of each kind asked of the catalog
)

// entityFields reads the Workflow's spec.fields.
func (e *entity) entityFields() (map[string]workflowfields.Field, error) {
	return workflowfields.Parse(map[string]any{"fields": e.Spec.Fields})
}

// markEntityFields tells the form which fields take entities: field.entity
// is {kinds, multiple, maxItems}.
func markEntityFields(fields []field, entityFields map[string]workflowfields.Field) {
	for _, f := range fields {
		name, _ := f["name"].(string)
		ef, ok := entityFields[name]
		if !ok {
			continue
		}
		kinds := make([]string, len(ef.Match.Kinds))
		for i, k := range ef.Match.Kinds {
			kinds[i] = strings.ToLower(k)
		}
		f["entity"] = map[string]any{"kinds": kinds, "multiple": ef.Multiple, "maxItems": ef.MaxItems}
	}
}

// option is an entity an entity field can take.
type option struct {
	Ref         string `json:"ref"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
}

// handleOptions answers the entities an entity field offers whose name,
// title or description has q, as the catalog finds them for the user,
// those its match selects, by title. Only a suggestion: the engine checks
// what is sent.
func (s *server) handleOptions(w http.ResponseWriter, r *http.Request, identity, ns, name, fieldName string) {
	e := s.workflowEntity(w, r, identity, ns, name)
	if e == nil {
		return
	}
	entityFields, err := e.entityFields()
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, "bad_workflow", err.Error())
		return
	}
	f, ok := entityFields[fieldName]
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "the workflow has no entity field "+fieldName)
		return
	}
	q := r.URL.Query().Get("q")
	if len(q) > 200 {
		writeError(w, http.StatusBadRequest, "bad_request", "q is too long")
		return
	}
	out := []option{}
	for _, kind := range f.Match.Kinds {
		v := url.Values{"kind": {strings.ToLower(kind)}, "limit": {strconv.Itoa(maxOptionsAsked)}}
		if q != "" {
			v.Set("q", q)
		}
		code, body, err := s.coreCall(r.Context(), http.MethodGet, identity, "/_kigumi/cap/catalog.v1/entities?"+v.Encode(), nil)
		var ans struct {
			Items []json.RawMessage `json:"items"`
		}
		if err != nil || code != http.StatusOK || json.Unmarshal(body, &ans) != nil {
			slog.WarnContext(r.Context(), "cannot read the catalog", "status", code, "err", err)
			writeError(w, http.StatusBadGateway, "catalog_error", "the catalog cannot be read")
			return
		}
		for _, raw := range ans.Items[:min(len(ans.Items), maxOptionsAsked)] {
			if !f.Selects(raw) {
				continue
			}
			var t struct {
				target
				Metadata struct {
					Description string `json:"description"`
				} `json:"metadata"`
			}
			if json.Unmarshal(raw, &t) != nil || json.Unmarshal(raw, &t.target) != nil {
				continue
			}
			ns := cmp.Or(t.target.Metadata.Namespace, "default")
			ref := strings.ToLower(entitymatch.KindRef(t.APIVersion, t.Kind) + ":" + ns + "/" + t.target.Metadata.Name)
			out = append(out, option{ref, t.title(), t.Metadata.Description})
		}
	}
	slices.SortFunc(out, func(a, b option) int {
		return cmp.Or(cmp.Compare(strings.ToLower(a.Title), strings.ToLower(b.Title)), cmp.Compare(a.Ref, b.Ref))
	})
	writeJSON(w, http.StatusOK, map[string]any{"items": out[:min(len(out), maxOptions)]})
}
