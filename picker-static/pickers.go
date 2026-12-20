package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/identity"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/picker"
)

// The configuration's limits.
const (
	maxPickers = 200
	maxItems   = 10000 // per picker
	maxParams  = 20    // per picker
	maxGroups  = 100   // per picker or item
	maxText    = 500   // a label, description or disabled reason
)

var (
	pickerIDRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	groupRE    = regexp.MustCompile(`^(group:[a-z0-9][a-z0-9-]{0,62}/)?[a-zA-Z0-9][a-zA-Z0-9._-]{0,252}$`)
	// callerParams are picker.v1's own query parameters: the caller's, never
	// a picker's.
	callerParams = []string{"q", "limit", "cursor", "value", "values"}
)

// configSchema is the plugin's configSchema; parseConfig checks what it
// cannot say.
var configSchema = map[string]any{
	"type":                 "object",
	"additionalProperties": false,
	"required":             []string{"pickers"},
	"properties": map[string]any{
		"pickers": map[string]any{
			"type":          "object",
			"description":   "The pickers, by id: a page or a Workflow field names one as <plugin>/<id>, such as picker-static/regions.",
			"maxProperties": maxPickers,
			"propertyNames": map[string]any{"pattern": pickerIDRE.String()},
			"additionalProperties": map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"required":             []string{"label", "items"},
				"properties": map[string]any{
					"label":       map[string]any{"type": "string", "minLength": 1, "maxLength": maxText, "description": "What the picker is called, such as Cloud region."},
					"description": map[string]any{"type": "string", "maxLength": maxText, "description": "A line about the picker, shown where pickers are listed."},
					"groups":      groupsSchema("Only members of these groups may use the picker; left out, everyone who is signed in."),
					"params": map[string]any{
						"type":        "array",
						"maxItems":    maxParams,
						"description": "The parameters that narrow what the picker offers, each matched against the items' tags.",
						"items": map[string]any{
							"type":                 "object",
							"additionalProperties": false,
							"required":             []string{"name"},
							"properties": map[string]any{
								"name":        map[string]any{"type": "string", "pattern": "^[a-z][a-z0-9-]{0,31}$", "description": "The parameter, such as cloud: lowercase letters, digits and hyphens; not q, limit, cursor, value or values."},
								"description": map[string]any{"type": "string", "maxLength": maxText, "description": "What the parameter narrows the picker to, such as aws or gcp."},
							},
						},
					},
					"items": map[string]any{
						"description": "What the picker offers, in this order.",
						"type":        "array",
						"minItems":    1,
						"maxItems":    maxItems,
						"items": map[string]any{
							"type":                 "object",
							"additionalProperties": false,
							"required":             []string{"value"},
							"properties": map[string]any{
								"value":       map[string]any{"type": "string", "minLength": 1, "maxLength": picker.MaxValue, "pattern": "^[^,]+$", "description": "What a field takes; no commas, which separate the values of a field that takes several."},
								"label":       map[string]any{"type": "string", "maxLength": maxText, "description": "What people see; the value when left out."},
								"description": map[string]any{"type": "string", "maxLength": maxText, "description": "A second line under the label."},
								"group":       map[string]any{"type": "string", "maxLength": 100, "description": "A heading the item is listed under, such as AWS."},
								"tags": map[string]any{
									"type":        "object",
									"description": "Values of the picker's params this item is offered for: a string or a list of strings each.",
									"additionalProperties": map[string]any{"oneOf": []any{
										map[string]any{"type": "string", "minLength": 1, "maxLength": 200},
										map[string]any{"type": "array", "minItems": 1, "maxItems": 50, "items": map[string]any{"type": "string", "minLength": 1, "maxLength": 200}},
									}},
								},
								"groups":   groupsSchema("Only members of these groups see the item; left out, everyone who may use the picker."),
								"disabled": map[string]any{"type": "string", "maxLength": maxText, "description": "Why the item is listed but can't be picked, such as Full until March."},
							},
						},
					},
				},
			},
		},
	},
}

func groupsSchema(description string) map[string]any {
	return map[string]any{
		"type":        "array",
		"maxItems":    maxGroups,
		"description": description + " A group by name, such as platform, or by ref, such as group:default/platform.",
		"items":       map[string]any{"type": "string", "pattern": groupRE.String()},
	}
}

// pickers is a configuration, read.
type pickers struct {
	byID  map[string]*staticPicker
	order []string // ids, sorted
}

type staticPicker struct {
	id          string
	label       string
	description string
	groups      []string // refs; empty for everyone
	params      []picker.Param
	items       []item
}

type item struct {
	picker.Suggestion
	tags   map[string][]string
	groups []string
}

// stringList reads a string or a list of strings.
type stringList []string

func (l *stringList) UnmarshalJSON(b []byte) error {
	var one string
	if json.Unmarshal(b, &one) == nil {
		*l = []string{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(b, &many); err != nil {
		return errors.New("a string or a list of strings")
	}
	*l = many
	return nil
}

func parseConfig(raw []byte) (*pickers, error) {
	var in struct {
		Pickers map[string]struct {
			Label       string   `json:"label"`
			Description string   `json:"description"`
			Groups      []string `json:"groups"`
			Params      []struct {
				Name        string `json:"name"`
				Description string `json:"description"`
			} `json:"params"`
			Items []struct {
				Value       string                `json:"value"`
				Label       string                `json:"label"`
				Description string                `json:"description"`
				Group       string                `json:"group"`
				Tags        map[string]stringList `json:"tags"`
				Groups      []string              `json:"groups"`
				Disabled    string                `json:"disabled"`
			} `json:"items"`
		} `json:"pickers"`
	}
	if t := bytes.TrimSpace(raw); len(t) == 0 || t[0] != '{' {
		return nil, errors.New("invalid config: a JSON object is required")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}
	if dec.More() {
		return nil, errors.New("invalid config: trailing data")
	}
	if len(in.Pickers) == 0 {
		return nil, errors.New("invalid config: pickers: at least one")
	}
	if len(in.Pickers) > maxPickers {
		return nil, fmt.Errorf("invalid config: pickers: at most %d", maxPickers)
	}
	out := &pickers{byID: map[string]*staticPicker{}}
	for id, pc := range in.Pickers {
		at := "pickers." + id
		if !pickerIDRE.MatchString(id) {
			return nil, fmt.Errorf("invalid config: pickers: %q is not a picker id: lowercase letters, digits and hyphens", id)
		}
		if pc.Label == "" || len(pc.Label) > maxText || len(pc.Description) > maxText {
			return nil, fmt.Errorf("invalid config: %s: a label is required, and label and description are at most %d characters", at, maxText)
		}
		p := &staticPicker{id: id, label: pc.Label, description: pc.Description}
		var err error
		if p.groups, err = groupRefs(at+".groups", pc.Groups); err != nil {
			return nil, err
		}
		if len(pc.Params) > maxParams {
			return nil, fmt.Errorf("invalid config: %s.params: at most %d", at, maxParams)
		}
		declared := map[string]bool{}
		for i, pp := range pc.Params {
			switch {
			case !picker.ValidParamName(pp.Name):
				return nil, fmt.Errorf("invalid config: %s.params[%d].name: %q is not a parameter name: lowercase letters, digits and hyphens, starting with a letter", at, i, pp.Name)
			case slices.Contains(callerParams, pp.Name):
				return nil, fmt.Errorf("invalid config: %s.params[%d].name: %s is picker.v1's own parameter", at, i, pp.Name)
			case declared[pp.Name]:
				return nil, fmt.Errorf("invalid config: %s.params: %s twice", at, pp.Name)
			case len(pp.Description) > maxText:
				return nil, fmt.Errorf("invalid config: %s.params[%d].description: at most %d characters", at, i, maxText)
			}
			declared[pp.Name] = true
			p.params = append(p.params, picker.Param{Name: pp.Name, Description: pp.Description, Multiple: true})
		}
		if len(pc.Items) == 0 || len(pc.Items) > maxItems {
			return nil, fmt.Errorf("invalid config: %s.items: 1 to %d", at, maxItems)
		}
		seen := map[string]bool{}
		for i, ic := range pc.Items {
			iat := fmt.Sprintf("%s.items[%d]", at, i)
			switch {
			case ic.Value == "" || len(ic.Value) > picker.MaxValue:
				return nil, fmt.Errorf("invalid config: %s.value: 1 to %d characters", iat, picker.MaxValue)
			case strings.Contains(ic.Value, ","):
				return nil, fmt.Errorf("invalid config: %s.value: %q has a comma, which separates the values of a field that takes several", iat, ic.Value)
			case strings.TrimSpace(ic.Value) != ic.Value:
				return nil, fmt.Errorf("invalid config: %s.value: %q starts or ends with a space, which a form trims", iat, ic.Value)
			case seen[ic.Value]:
				return nil, fmt.Errorf("invalid config: %s.value: %q twice", iat, ic.Value)
			case len(ic.Label) > maxText || len(ic.Description) > maxText || len(ic.Disabled) > maxText || len(ic.Group) > 100:
				return nil, fmt.Errorf("invalid config: %s: label, description and disabled are at most %d characters, group 100", iat, maxText)
			}
			seen[ic.Value] = true
			it := item{Suggestion: picker.Suggestion{Value: ic.Value, Label: ic.Label, Description: ic.Description, Group: ic.Group, Disabled: ic.Disabled}, tags: map[string][]string{}}
			if it.Label == "" {
				it.Label = ic.Value
			}
			for k, vs := range ic.Tags {
				if !declared[k] {
					return nil, fmt.Errorf("invalid config: %s.tags.%s: the picker has no param %s; declare it in %s.params", iat, k, k, at)
				}
				if len(vs) == 0 || len(vs) > 50 {
					return nil, fmt.Errorf("invalid config: %s.tags.%s: 1 to 50 values", iat, k)
				}
				for _, v := range vs {
					if v == "" || len(v) > 200 || strings.Contains(v, ",") {
						return nil, fmt.Errorf("invalid config: %s.tags.%s: %q: 1 to 200 characters, no commas", iat, k, v)
					}
				}
				it.tags[k] = vs
			}
			if it.groups, err = groupRefs(iat+".groups", ic.Groups); err != nil {
				return nil, err
			}
			p.items = append(p.items, it)
		}
		out.byID[id] = p
		out.order = append(out.order, id)
	}
	slices.Sort(out.order)
	return out, nil
}

// groupRefs reads groups as refs: a bare name is in the default namespace,
// as core names groups.
func groupRefs(at string, groups []string) ([]string, error) {
	if len(groups) > maxGroups {
		return nil, fmt.Errorf("invalid config: %s: at most %d", at, maxGroups)
	}
	var out []string
	for _, g := range groups {
		if !groupRE.MatchString(g) {
			return nil, fmt.Errorf("invalid config: %s: %q is not a group, such as platform or group:default/platform", at, g)
		}
		if !strings.HasPrefix(g, "group:") {
			g = "group:default/" + g
		}
		out = append(out, g)
	}
	return out, nil
}

// member reports whether a user in groups is in one of allowed; no allowed
// groups is everyone.
func member(allowed, groups []string) bool {
	return len(allowed) == 0 || slices.ContainsFunc(allowed, func(g string) bool { return slices.Contains(groups, g) })
}

// caller is who a call is for, verified; ok is false when the call has been
// answered. Core, asking with no identity, and a plugin asking for itself
// see every picker in the listing, so they can check what kigumi.yml or a
// Workflow names, but no items: those are for people.
func (s *server) caller(w http.ResponseWriter, r *http.Request) (identity.Identity, *pickers, bool) {
	ps := s.pickers.Load()
	if ps == nil {
		picker.WriteError(w, http.StatusServiceUnavailable, "unavailable", "the plugin is not configured yet")
		return identity.Identity{}, nil, false
	}
	tok, ok := picker.RequireIdentity(w, r)
	if !ok {
		return identity.Identity{}, nil, false
	}
	id, err := s.verify(r, tok)
	switch {
	case errors.Is(err, identity.ErrUnavailable):
		slog.WarnContext(r.Context(), "cannot check who is asking: core's keys are unavailable", "err", err)
		picker.WriteError(w, http.StatusServiceUnavailable, "unavailable", "who is asking can't be checked right now")
		return identity.Identity{}, nil, false
	case err != nil:
		picker.WriteError(w, http.StatusUnauthorized, "unauthenticated", "invalid identity")
		return identity.Identity{}, nil, false
	}
	return id, ps, true
}

func isPlugin(id identity.Identity) bool { return strings.HasPrefix(id.Sub, "plugin:") }

func (s *server) handleListing(w http.ResponseWriter, r *http.Request) {
	// Core checks kigumi.yml's named pickers against the listing as itself,
	// with no identity: a system call, which sees every picker.
	system := picker.Identity(r) == ""
	var id identity.Identity
	ps := s.pickers.Load()
	if !system {
		var ok bool
		if id, ps, ok = s.caller(w, r); !ok {
			return
		}
	} else if ps == nil {
		picker.WriteError(w, http.StatusServiceUnavailable, "unavailable", "the plugin is not configured yet")
		return
	}
	l := picker.Listing{Items: []picker.Picker{}}
	for _, pid := range ps.order {
		p := ps.byID[pid]
		if system || isPlugin(id) || member(p.groups, id.Groups) {
			l.Items = append(l.Items, picker.Picker{ID: p.id, Label: p.label, Description: p.description, Params: p.params})
		}
	}
	picker.WriteJSON(w, http.StatusOK, l)
}

// usable is the picker of the call, or nil when it has been answered: one
// that is not there, or that the user may not use, is not found.
func (s *server) usable(w http.ResponseWriter, r *http.Request) (identity.Identity, *staticPicker) {
	id, ps, ok := s.caller(w, r)
	if !ok {
		return id, nil
	}
	p := ps.byID[r.PathValue("id")]
	if p == nil || isPlugin(id) || !member(p.groups, id.Groups) {
		picker.WriteError(w, http.StatusNotFound, "picker_not_found", "no such picker")
		return id, nil
	}
	return id, p
}

// filter reads the picker's own parameters of a call, as each param's
// values, comma-separated values split; values, the form's other fields,
// is not one this picker reads. An undeclared parameter is the caller's
// mistake.
func (p *staticPicker) filter(params map[string][]string) (map[string][]string, *picker.Error) {
	out := map[string][]string{}
	for name, vs := range params {
		if name == "values" {
			continue
		}
		if !slices.ContainsFunc(p.params, func(pp picker.Param) bool { return pp.Name == name }) {
			return nil, &picker.Error{Status: http.StatusBadRequest, Code: "bad_param", Message: "the picker takes no parameter " + strconv.Quote(name)}
		}
		for _, v := range vs {
			for _, part := range strings.Split(v, ",") {
				if part = strings.TrimSpace(part); part != "" {
					out[name] = append(out[name], part)
				}
			}
		}
	}
	return out, nil
}

// offered reports whether it is offered under filter: for each parameter
// given, one of its tags is among the values asked for.
func (it *item) offered(filter map[string][]string) bool {
	for name, want := range filter {
		if !slices.ContainsFunc(it.tags[name], func(t string) bool { return slices.Contains(want, t) }) {
			return false
		}
	}
	return true
}

// rank is how well it matches q, lowercase: 0 when its value or label
// starts with it, 1 when q is anywhere in it, -1 when it is not.
func (it *item) rank(q string) int {
	label, value := strings.ToLower(it.Label), strings.ToLower(it.Value)
	switch {
	case q == "" || strings.HasPrefix(label, q) || strings.HasPrefix(value, q):
		return 0
	case strings.Contains(value+"\n"+label+"\n"+strings.ToLower(it.Description)+"\n"+strings.ToLower(it.Group), q):
		return 1
	}
	return -1
}

func (s *server) handleSuggest(w http.ResponseWriter, r *http.Request) {
	id, p := s.usable(w, r)
	if p == nil {
		return
	}
	req, err := picker.ParseSuggest(r)
	if err != nil {
		picker.Reject(w, err)
		return
	}
	filter, perr := p.filter(req.Params)
	if perr != nil {
		picker.Reject(w, perr)
		return
	}
	skip := 0
	if req.Cursor != "" {
		if skip, err = strconv.Atoi(req.Cursor); err != nil || skip < 0 {
			picker.WriteError(w, http.StatusBadRequest, "bad_param", "cursor is not one this picker gave")
			return
		}
	}
	q := strings.ToLower(strings.TrimSpace(req.Q))
	var matches []picker.Suggestion
	for rank := 0; rank <= 1; rank++ {
		for i := range p.items {
			it := &p.items[i]
			if it.rank(q) == rank && it.offered(filter) && member(it.groups, id.Groups) {
				matches = append(matches, it.Suggestion)
			}
		}
	}
	page := picker.SuggestPage{Items: matches[min(skip, len(matches)):min(skip+req.Limit, len(matches))]}
	if skip+req.Limit < len(matches) {
		page.NextCursor = strconv.Itoa(skip + req.Limit)
	}
	picker.WriteAnswer(w, page)
}

func (s *server) handleLookup(w http.ResponseWriter, r *http.Request) {
	id, p := s.usable(w, r)
	if p == nil {
		return
	}
	req, err := picker.ParseLookup(r)
	if err != nil {
		picker.Reject(w, err)
		return
	}
	filter, perr := p.filter(req.Params)
	if perr != nil {
		picker.Reject(w, perr)
		return
	}
	page := picker.LookupPage{}
	for _, v := range req.Values {
		i := slices.IndexFunc(p.items, func(it item) bool { return it.Value == v })
		switch {
		case i < 0 || !member(p.items[i].groups, id.Groups):
			page.Items = append(page.Items, picker.Missing(v))
		case !p.items[i].offered(filter):
			// The user may see it, so it keeps its name, but it is not
			// offered with these parameters.
			s := p.items[i].Suggestion
			s.Disabled = picker.NotOffered
			page.Items = append(page.Items, picker.Found(s))
		default:
			page.Items = append(page.Items, picker.Found(p.items[i].Suggestion))
		}
	}
	picker.WriteAnswer(w, page)
}
