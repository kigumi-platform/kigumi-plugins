package main

import (
	"encoding/json"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitytemplate"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/picker"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/workflowfields"
	"maps"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
)

const pickerBase = "/_kigumi/cap/picker.v1/pickers"

// pickerWorld is a world whose new-service Workflow has two entity fields,
// one with a selector that only the catalog can apply.
func pickerWorld(t *testing.T) *world {
	wd := newWorld(t)
	wd.fields = `{"TEAM": {"entity": {"kinds": ["group"], "relations": [{"type": "hasMember", "targets": ["me"]}], "tiers": ["production"], "problems": "no-errors", "not": [{"names": ["legacy-*"]}]}, "multiple": true, "maxItems": 3},
		"ENV": {"entity": {"kinds": ["environment"]}}}`
	wd.entities = map[string]string{
		"group/default/admins": `{"apiVersion": "kigumi/v1", "kind": "Group", "metadata": {"name": "admins", "title": "Admins", "description": "Who runs it"},
			"spec": {"lifecycle": "production"}, "relations": [{"type": "ownedBy", "targetRef": "group:default/platform"}, {"type": "partOf", "targetRef": "system:default/core"}]}`,
		"environment/default/prod":                  `{"apiVersion": "kigumi/v1", "kind": "Environment", "metadata": {"name": "prod"}, "spec": {"tier": "production"}}`,
		"group/default/secret":                      "403",
		"outgoingwebhook.notify.kigumi/default/ops": `{"apiVersion": "notify.kigumi/v1", "kind": "OutgoingWebhook", "metadata": {"name": "ops"}, "spec": {"profile": {"displayName": "Ops hook"}}}`,
	}
	return wd
}

func askPicker(wd *world, path string, params url.Values) *httptest.ResponseRecorder {
	return wd.call("GET", pickerBase+path+"?"+params.Encode(), "", "")
}

func decodeItems(t *testing.T, rec *httptest.ResponseRecorder) []map[string]any {
	t.Helper()
	var out struct{ Items []map[string]any }
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("%v: %s", err, rec.Body)
	}
	return out.Items
}

func TestFieldPickerListing(t *testing.T) {
	rec := newWorld(t).call("GET", pickerBase, "", "")
	var out struct {
		Items []struct {
			ID     string
			Params []struct{ Name string }
		}
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != 200 || len(out.Items) != 1 || out.Items[0].ID != "field" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	var names []string
	for _, p := range out.Items[0].Params {
		names = append(names, p.Name)
		if !picker.ValidParamName(p.Name) {
			t.Errorf("parameter %q: not a name picker.v1 allows", p.Name)
		}
	}
	if !reflect.DeepEqual(names, []string{"workflow", "field", "target", "values"}) {
		t.Errorf("params %v", names)
	}
	var m struct{ Provides []string }
	json.Unmarshal(newWorld(t).call("GET", "/_kigumi/manifest", "", "").Body.Bytes(), &m)
	if !reflect.DeepEqual(m.Provides, []string{"catalog-entity-ui.v1", "picker.v1", "entity-validator.v1", "badge.v1", "fact-source.v1"}) {
		t.Errorf("provides %v", m.Provides)
	}
}

// Suggestions are the catalog's answer to the field's own selector, for the
// user, with q, the limit and the cursor handed on, and their starred
// entities first; each row is the one the catalog gives (rows), as it is.
func TestFieldPickerSuggest(t *testing.T) {
	wd := pickerWorld(t)
	row := `{"value": "group:default/admins", "label": "Admins", "group": "Group", "href": "/catalog/group/default/admins", "badges": [{"label": "tier: production", "tone": "info"}], "problems": 2}`
	admins := `{"row": ` + row + `, ` + strings.TrimPrefix(strings.TrimSpace(wd.entities["group/default/admins"]), "{")
	starred := `{"starred": true, ` + strings.TrimPrefix(strings.TrimSpace(wd.entities["outgoingwebhook.notify.kigumi/default/ops"]), "{")
	wd.queryAns = `{"items": [` + admins + `, ` + starred + `], "nextCursor": "c2", "complete": true}`
	rec := askPicker(wd, "/field", url.Values{"workflow": {"workflow:default/new-service"}, "field": {"TEAM"}, "q": {"adm"}, "limit": {"5"}, "cursor": {"c1"}, "target": {"component:default/receipts"}})
	if rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if len(wd.queried) != 1 {
		t.Fatalf("queried %v", wd.queried)
	}
	want := `{"cursor":"c1","limit":5,"q":"adm","rows":true,"selector":{"kinds":["group"],"not":[{"names":["legacy-*"]}],"problems":"no-errors","relations":[{"targets":["me"],"type":"hasMember"}],"tiers":["production"]},"starred":true}`
	if got, _ := json.Marshal(wd.queried[0]); string(got) != want {
		t.Errorf("the catalog was asked\n%s\nwant the field's selector, as written:\n%s", got, want)
	}
	items := decodeItems(t, rec)
	if len(items) != 2 {
		t.Fatalf("%s", rec.Body)
	}
	a, _ := json.Marshal(items[0])
	var w map[string]any
	json.Unmarshal([]byte(row), &w)
	if b, _ := json.Marshal(w); string(a) != string(b) {
		t.Errorf("row %s\nwant the catalog's %s", a, b)
	}
	if items[1]["value"] != "outgoingwebhook.notify.kigumi:default/ops" || items[1]["starred"] != true {
		t.Errorf("row %v", items[1])
	}
	var all struct{ NextCursor string }
	json.Unmarshal(rec.Body.Bytes(), &all)
	if all.NextCursor != "c2" {
		t.Errorf("cursor %q", all.NextCursor)
	}

	// Without q or a cursor, none is sent, the limit is the default, and the
	// field asked for is the one whose selector is used.
	wd.queried, wd.queryAns = nil, `{"items": [], "complete": true}`
	rec = askPicker(wd, "/field", url.Values{"workflow": {"workflow:default/new-service"}, "field": {"ENV"}})
	if got, _ := json.Marshal(wd.queried[0]); rec.Code != 200 || string(got) != `{"limit":10,"rows":true,"selector":{"kinds":["environment"]},"starred":true}` {
		t.Errorf("%d %s: %s", rec.Code, rec.Body, got)
	}
}

func TestFieldPickerSuggestErrors(t *testing.T) {
	wd := pickerWorld(t)
	wd.queryAns = `{"items": [], "complete": true}`
	ok := url.Values{"workflow": {"workflow:default/new-service"}, "field": {"TEAM"}}
	with := func(kv ...string) url.Values {
		v := url.Values{}
		for k, x := range ok {
			v[k] = x
		}
		for i := 0; i < len(kv); i += 2 {
			v.Set(kv[i], kv[i+1])
		}
		return v
	}
	for name, c := range map[string]struct {
		path   string
		params url.Values
		code   int
		err    string
	}{
		"another picker":      {"/entity", ok, 404, "picker_not_found"},
		"unknown parameter":   {"/field", with("kind", "user"), 400, "bad_param"},
		"no workflow":         {"/field", url.Values{"field": {"TEAM"}}, 400, "bad_param"},
		"not a workflow ref":  {"/field", with("workflow", "component:default/x"), 400, "bad_param"},
		"bad workflow ref":    {"/field", with("workflow", "workflow:nope"), 400, "bad_param"},
		"no field":            {"/field", url.Values{"workflow": ok["workflow"]}, 400, "bad_param"},
		"bad target":          {"/field", with("target", "x"), 400, "bad_param"},
		"unknown field":       {"/field", with("field", "NOPE"), 404, "picker_not_found"},
		"not an entity field": {"/field", with("field", "NAME"), 404, "picker_not_found"},
		"unknown workflow":    {"/field", with("workflow", "workflow:default/nope"), 404, "picker_not_found"},
		"limit 0":             {"/field", with("limit", "0"), 400, "bad_param"},
		"limit 51":            {"/field", with("limit", "51"), 400, "bad_param"},
		"limit text":          {"/field", with("limit", "x"), 400, "bad_param"},
		"long q":              {"/field", with("q", strings.Repeat("x", 257)), 400, "bad_param"},
		"long cursor":         {"/field", with("cursor", strings.Repeat("x", 1025)), 400, "bad_param"},
	} {
		wd.queried = nil
		rec := askPicker(wd, c.path, c.params)
		if rec.Code != c.code || !strings.Contains(rec.Body.String(), c.err) || len(wd.queried) != 0 {
			t.Errorf("%s: %d %s (queried %v)", name, rec.Code, rec.Body, wd.queried)
		}
	}

	// A Workflow with fields that cannot be read has no picker.
	wd.fields = `{"TEAM": {"entity": {}}}`
	if rec := askPicker(wd, "/field", ok); rec.Code != 404 {
		t.Errorf("bad fields: %d %s", rec.Code, rec.Body)
	}
	wd.fields = `{"TEAM": {"entity": {"kinds": ["group"]}}}`

	// The catalog refusing the cursor is the caller's mistake; the catalog
	// failing is not.
	wd.queryCode, wd.queryAns = 400, `{"error": {"code": "bad_cursor", "message": "x"}}`
	if rec := askPicker(wd, "/field", with("cursor", "old")); rec.Code != 400 || !strings.Contains(rec.Body.String(), "bad_param") {
		t.Errorf("bad cursor: %d %s", rec.Code, rec.Body)
	}
	wd.queryCode, wd.queryAns = 503, `{"error": {"code": "permission_unavailable", "message": "x"}}`
	if rec := askPicker(wd, "/field", ok); rec.Code != 503 || !strings.Contains(rec.Body.String(), "unavailable") {
		t.Errorf("catalog down: %d %s", rec.Code, rec.Body)
	}

	// No user, no picker.
	req := httptest.NewRequest("GET", pickerBase+"/field?"+ok.Encode(), nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	rec := httptest.NewRecorder()
	contracts.Handler(wd.s).ServeHTTP(rec, req)
	if rec.Code != 401 {
		t.Errorf("no identity: %d %s", rec.Code, rec.Body)
	}
}

// A page never chooses what a field offers: the field picker takes no
// discover parameter. Only a field that says discover asks the catalog for what the
// user may only find, and shows those rows as the catalog gives them,
// limited, with only what finding shows; a field without it never asks.
func TestFieldPickerDiscover(t *testing.T) {
	wd := pickerWorld(t)
	wd.fields = `{"TEAM": {"entity": {"kinds": ["group"]}}, "REPO": {"entity": {"kinds": ["component"]}, "discover": true}}`
	rec := wd.call("GET", pickerBase, "", "")
	var listing struct {
		Items []struct{ Params []struct{ Name string } }
	}
	json.Unmarshal(rec.Body.Bytes(), &listing)
	for _, p := range listing.Items[0].Params {
		if p.Name == "discover" {
			t.Error("the field picker declares discover")
		}
	}
	for _, path := range []string{"/field", "/field/values"} {
		for _, v := range []string{"true", "false"} {
			params := url.Values{"workflow": {"workflow:default/new-service"}, "field": {"TEAM"}, "discover": {v}, "value": {"group:default/admins"}}
			if path == "/field" {
				params.Del("value")
			}
			wd.queried = nil
			if rec := askPicker(wd, path, params); rec.Code != 400 || !strings.Contains(rec.Body.String(), "bad_param") || len(wd.queried) != 0 {
				t.Errorf("%s discover=%s: %d %s (queried %v)", path, v, rec.Code, rec.Body, wd.queried)
			}
		}
	}
	limited := `{"apiVersion": "kigumi/v1", "kind": "Component", "metadata": {"name": "vault", "namespace": "default", "title": "Vault"}, "spec": {"owner": "group:default/sec"}, "relations": [{"type": "ownedBy", "targetRef": "group:default/sec"}], "limited": true,
		"row": {"value": "component:default/vault", "label": "Vault", "group": "Component", "limited": true, "detail": [{"label": "Owner", "value": "sec"}]}}`
	wd.queryAns = `{"items": [` + limited + `], "complete": true}`
	for field, discover := range map[string]bool{"TEAM": false, "REPO": true} {
		wd.queried = nil
		rec := askPicker(wd, "/field", url.Values{"workflow": {"workflow:default/new-service"}, "field": {field}, "q": {"v"}})
		if len(wd.queried) != 1 || (wd.queried[0]["discover"] == true) != discover {
			t.Errorf("%s: the catalog was asked %v", field, wd.queried)
		}
		for k := range wd.queried[0] {
			if !slices.Contains([]string{"selector", "q", "limit", "starred", "discover", "rows"}, k) {
				t.Errorf("%s: the catalog was asked %s", field, k)
			}
		}
		if field == "REPO" {
			items := decodeItems(t, rec)
			got, _ := json.Marshal(items)
			want := `[{"detail":[{"label":"Owner","value":"sec"}],"group":"Component","label":"Vault","limited":true,"value":"component:default/vault"}]`
			if string(got) != want {
				t.Errorf("limited row\n%s\nwant\n%s", got, want)
			}
		}
	}
	// A kept value they may only find is named as the row was.
	rec = askPicker(wd, "/field/values", url.Values{"workflow": {"workflow:default/new-service"}, "field": {"REPO"}, "value": {"component:default/vault"}})
	if items := decodeItems(t, rec); len(items) != 1 || items[0]["limited"] != true || items[0]["missing"] != nil {
		t.Errorf("lookup: %s", rec.Body)
	}
	var fields []string
	for f := range reflect.TypeFor[catalog.Select]().Fields() {
		fields = append(fields, f.Name)
	}
	// starred only orders what the user may read; discover is the field's;
	// rows asks only how the catalog shows what it answers.
	if !slices.Equal(fields, []string{"Selector", "Q", "Limit", "Cursor", "Starred", "Discover", "Rows"}) {
		t.Errorf("catalog.Select has %v: a field the picker could hand on needs this test's thought", fields)
	}
}

// The Workflow is read as the user: one they may not read has no picker.
func TestFieldPickerWorkflowNotReadable(t *testing.T) {
	wd := pickerWorld(t)
	wd.entities["workflow/default/hidden"] = "403"
	wd.queryAns = `{"items": [], "complete": true}`
	rec := askPicker(wd, "/field", url.Values{"workflow": {"workflow:default/hidden"}, "field": {"TEAM"}})
	if rec.Code != 404 || !strings.Contains(rec.Body.String(), "picker_not_found") || len(wd.queried) != 0 {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}

// Lookup names each value the field takes from the entity as the user reads
// it; one the user may read that the field does not take is named disabled,
// as not offered; and a value that is not there, is not readable or is not a
// ref is missing alike.
func TestFieldPickerLookup(t *testing.T) {
	wd := pickerWorld(t)
	wd.queryAns = `{"items": [` + wd.entities["group/default/admins"] + `, ` + wd.entities["environment/default/prod"] + `], "complete": true}`
	params := func(values ...string) url.Values {
		return url.Values{"workflow": {"workflow:default/new-service"}, "field": {"TEAM"}, "value": values}
	}
	rec := askPicker(wd, "/field/values", params("group:default/admins", "group:default/secret", "group:default/gone", "not a ref", "admins"))
	if rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	items := decodeItems(t, rec)
	if len(items) != 5 {
		t.Fatalf("%s", rec.Body)
	}
	if items[0]["value"] != "group:default/admins" || items[0]["label"] != "admins" || items[0]["missing"] != nil {
		t.Errorf("named: %v", items[0])
	}
	// What the user may not read looks like what is not there.
	for i, v := range []string{"group:default/secret", "group:default/gone", "not a ref"} {
		if want := map[string]any{"value": v, "missing": true}; !reflect.DeepEqual(items[i+1], want) {
			t.Errorf("%s: %v", v, items[i+1])
		}
	}
	// A partial ref is the ref the field takes it for, the first kind.
	if items[4]["missing"] != nil || items[4]["value"] != "group:default/admins" {
		t.Errorf("partial ref: %v", items[4])
	}
	// An entity the field's selector does not select keeps its name, but
	// is not offered: the engine would refuse it.
	rec = askPicker(wd, "/field/values", url.Values{"workflow": {"workflow:default/new-service"}, "field": {"TEAM"}, "value": {"environment:default/prod"}})
	if it := decodeItems(t, rec); len(it) != 1 || it[0]["label"] != "prod" || it[0]["disabled"] != picker.NotOffered {
		t.Errorf("not selected: %s", rec.Body)
	}
	// The selector is the catalog's to apply: lookup asks it, as the engine
	// does.
	if len(wd.queried) == 0 {
		t.Error("lookup did not ask the catalog with the field's selector")
	}
	// A single field takes one value; a comma is not a ref.
	rec = askPicker(wd, "/field/values", url.Values{"workflow": {"workflow:default/new-service"}, "field": {"ENV"}, "value": {"prod,dev"}})
	if it := decodeItems(t, rec); len(it) != 1 || it[0]["missing"] != true {
		t.Errorf("two refs in a value: %s", rec.Body)
	}

	for name, v := range map[string]url.Values{
		"no values":    params(),
		"empty":        params(""),
		"too long":     params(strings.Repeat("x", 513)),
		"too many":     params(make([]string, 51)...),
		"suggest-only": func() url.Values { p := params("a"); p.Set("q", "x"); return p }(),
	} {
		if name == "too many" {
			for i := range v["value"] {
				v["value"][i] = "group:default/admins"
			}
		}
		if rec := askPicker(wd, "/field/values", v); rec.Code != 400 {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	if rec := askPicker(wd, "/entity/values", params("a")); rec.Code != 404 {
		t.Errorf("another picker: %d", rec.Code)
	}
}

// A field with requires has each row checked, all in one call, as the user,
// with the question the engine asks of a value (workflowfields's Check): a
// row they may not use is listed with disabled, one they may is not.
func TestFieldPickerRequires(t *testing.T) {
	wd := pickerWorld(t)
	wd.fields = `{"ENV": {"entity": {"kinds": ["environment"]}, "requires": "workflows.field.use"}, "TEAM": {"entity": {"kinds": ["group"]}}}`
	wd.entities["environment/default/dev"] = `{"apiVersion": "kigumi/v1", "kind": "Environment", "metadata": {"name": "dev"}, "spec": {"tier": "development"}}`
	wd.denyUse = []string{"environment:default/prod"}
	wd.queryAns = `{"items": [` + wd.entities["environment/default/prod"] + `, ` + wd.entities["environment/default/dev"] + `], "complete": true}`
	env := url.Values{"workflow": {"workflow:default/new-service"}, "field": {"ENV"}}
	with := func(k, v string) url.Values {
		p := url.Values{}
		maps.Copy(p, env)
		p.Set(k, v)
		return p
	}

	// The same question as the engine's, built by the one function.
	workflow := strings.Replace(workflowEntity, `"engine":`, `"fields": `+wd.fields+`, "engine":`, 1)
	fields, err := workflowfields.Parse(map[string]any{"fields": json.RawMessage(wd.fields)})
	if err != nil {
		t.Fatal(err)
	}
	asked := func(cx workflowfields.Context) []map[string]any {
		var out []map[string]any
		for _, ref := range []string{"environment:default/prod", "environment:default/dev"} {
			b, _ := json.Marshal(fields["ENV"].Check(ref, cx))
			var m map[string]any
			json.Unmarshal(b, &m)
			out = append(out, m)
		}
		return out
	}

	rec := askPicker(wd, "/field", env)
	if rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	items := decodeItems(t, rec)
	if len(items) != 2 || items[0]["disabled"] != picker.NotPermitted || items[1]["disabled"] != nil {
		t.Errorf("rows %v", items)
	}
	if len(wd.permitted) != 1 || !reflect.DeepEqual(wd.permitted[0], asked(workflowfields.Context{Workflow: json.RawMessage(workflow)})) {
		t.Errorf("asked %v\nwant %v", wd.permitted, asked(workflowfields.Context{Workflow: json.RawMessage(workflow)}))
	}

	// With a target, it is in the context, in full.
	wd.permitted = nil
	if rec := askPicker(wd, "/field", with("target", "component:default/receipts")); rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if want := asked(workflowfields.Context{Workflow: json.RawMessage(workflow), Target: json.RawMessage(serviceEntity)}); len(wd.permitted) != 1 || !reflect.DeepEqual(wd.permitted[0], want) {
		t.Errorf("with a target: asked %v\nwant %v", wd.permitted, want)
	}
	// A target the user may not read is no form of theirs.
	wd.entities["component/default/hidden"] = "403"
	if rec := askPicker(wd, "/field", with("target", "component:default/hidden")); rec.Code != 400 || !strings.Contains(rec.Body.String(), "bad_param") {
		t.Errorf("hidden target: %d %s", rec.Code, rec.Body)
	}

	// Lookup says the same of a value that is kept, in one call, and a value
	// that is not there is missing, not checked.
	wd.permitted = nil
	rec = askPicker(wd, "/field/values", url.Values{"workflow": env["workflow"], "field": {"ENV"}, "value": {"environment:default/prod", "environment:default/dev", "environment:default/gone"}})
	items = decodeItems(t, rec)
	if rec.Code != 200 || len(items) != 3 || items[0]["disabled"] != picker.NotPermitted || items[1]["disabled"] != nil || items[2]["missing"] != true || len(wd.permitted) != 1 || len(wd.permitted[0]) != 2 {
		t.Errorf("lookup: %d %s (asked %d)", rec.Code, rec.Body, len(wd.permitted))
	}

	// Permissions that cannot be asked disable every row, and the picker still answers.
	wd.permDown = true
	rec = askPicker(wd, "/field", env)
	items = decodeItems(t, rec)
	if rec.Code != 200 || len(items) != 2 || items[0]["disabled"] != picker.PermissionsUnavailable || items[1]["disabled"] != picker.PermissionsUnavailable {
		t.Errorf("permissions down: %d %s", rec.Code, rec.Body)
	}
	rec = askPicker(wd, "/field/values", url.Values{"workflow": env["workflow"], "field": {"ENV"}, "value": {"environment:default/dev", "environment:default/gone"}})
	items = decodeItems(t, rec)
	if rec.Code != 200 || len(items) != 2 || items[0]["disabled"] != picker.PermissionsUnavailable || items[1]["missing"] != true {
		t.Errorf("lookup, permissions down: %d %s", rec.Code, rec.Body)
	}
	wd.permDown = false

	// A field without requires asks nothing and disables nothing.
	wd.permitted = nil
	wd.queryAns = `{"items": [` + wd.entities["group/default/admins"] + `], "complete": true}`
	rec = askPicker(wd, "/field", url.Values{"workflow": env["workflow"], "field": {"TEAM"}})
	if items = decodeItems(t, rec); len(items) != 1 || items[0]["disabled"] != nil || len(wd.permitted) != 0 {
		t.Errorf("no requires: %s (asked %v)", rec.Body, wd.permitted)
	}
}

// The permission the plugin declares is the one a field's requires usually
// names, described for the one who writes its policy.
func TestManifestDeclaresFieldUse(t *testing.T) {
	var m struct {
		Optional    []string
		Permissions []struct{ Name, Description, Resource string }
	}
	json.Unmarshal(newWorld(t).call("GET", "/_kigumi/manifest", "", "").Body.Bytes(), &m)
	if len(m.Permissions) != 3 || m.Permissions[0].Name != "workflows.field.use" || m.Permissions[0].Resource != "catalog-entity" || !slices.Contains(m.Optional, "permission.v1") ||
		m.Permissions[1].Name != "workflows.fork-pull-request.start" || m.Permissions[2].Name != "workflows.gate.use" || m.Permissions[2].Resource != "catalog-entity" || !slices.Contains(m.Optional, "entity-status.v1") {
		t.Fatalf("manifest %+v", m)
	}
	for _, key := range []string{"workflow", "field", "target"} {
		if !strings.Contains(m.Permissions[0].Description, key) {
			t.Errorf("the description does not name the context key %s: %s", key, m.Permissions[0].Description)
		}
	}
}

// A field whose where takes what the form has in another field and the
// entity the run is for: the picker offers what the filled selector selects,
// the selector workflowfields gives, and while it cannot be filled in it
// offers nothing and says what it waits for.
func TestFieldPickerWhere(t *testing.T) {
	wd := pickerWorld(t)
	wd.fields = `{"TEAM": {"entity": {"kinds": ["group"]}},
		"SERVICE": {"entity": {"kinds": ["component"], "types": ["service"]}, "where": {"owners": ["{values.TEAM}"], "labels": {"env": "{labels.env}"}}}}`
	pay := `{"apiVersion": "kigumi/v1", "kind": "Component", "metadata": {"name": "pay"}, "spec": {"type": "service"}}`
	wd.queryAns = `{"items": [` + pay + `], "complete": true}`
	const target = "component:default/receipts" // has the label env=prod
	params := func(kv ...string) url.Values {
		v := url.Values{"workflow": {"workflow:default/new-service"}, "field": {"SERVICE"}}
		for i := 0; i < len(kv); i += 2 {
			v.Add(kv[i], kv[i+1])
		}
		return v
	}
	var waiting []string
	notice := func(rec *httptest.ResponseRecorder) (string, []map[string]any) {
		t.Helper()
		var out struct {
			Items   []map[string]any
			Notice  string
			Waiting []string
		}
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil || out.Items == nil {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		waiting = out.Waiting
		return out.Notice, out.Items
	}

	// Waiting: nothing is offered, nothing is asked of the catalog, and the notice says why.
	for name, c := range map[string]struct {
		params url.Values
		want   string
	}{
		"no team":        {params("target", target), "Choose TEAM first"},
		"empty team":     {params("target", target, "values", "TEAM="), "Choose TEAM first"},
		"another value":  {params("target", target, "values", "OTHER=x"), "Choose TEAM first"},
		"no target":      {params("values", "TEAM=group:default/dev"), "Choose the entity this runs for first"},
		"nothing at all": {params(), "Choose TEAM first"},
	} {
		wd.queried = nil
		rec := askPicker(wd, "/field", c.params)
		if n, items := notice(rec); n != c.want || len(items) != 0 || len(wd.queried) != 0 {
			t.Errorf("%s: %q %v, asked %v; want %q", name, n, items, wd.queried, c.want)
		}
		// The form fields it waits for are named too, for the page to label.
		if want := strings.HasPrefix(c.want, "Choose TEAM"); want != slices.Equal(waiting, []string{"TEAM"}) || !want && waiting != nil {
			t.Errorf("%s: waiting %v", name, waiting)
		}
	}

	// Filled: the catalog is asked with exactly what Field.Selector gives.
	wd.queried = nil
	rec := askPicker(wd, "/field", params("target", target, "values", "TEAM=group:default/dev,group:default/ops", "values", "OTHER=x"))
	if n, items := notice(rec); n != "" || len(items) != 1 || items[0]["value"] != "component:default/pay" {
		t.Fatalf("%q %v", n, items)
	}
	var spec map[string]any
	json.Unmarshal([]byte(`{"fields": `+wd.fields+`}`), &spec)
	fs, err := workflowfields.Parse(spec)
	if err != nil {
		t.Fatal(err)
	}
	var tgt entitytemplate.Entity
	json.Unmarshal([]byte(serviceEntity), &tgt)
	want, waiting, err := fs["SERVICE"].Selector(&tgt, map[string]string{"TEAM": "group:default/dev,group:default/ops"}, nil)
	if err != nil || len(waiting) > 0 {
		t.Fatal(waiting, err)
	}
	same := func(got any, want entitymatch.Match) bool {
		wb, _ := json.Marshal(want)
		var w any
		json.Unmarshal(wb, &w)
		return reflect.DeepEqual(got, w)
	}
	got, _ := json.Marshal(wd.queried[0]["selector"])
	if !same(wd.queried[0]["selector"], want) || !strings.Contains(string(got), `"owners":["group:default/dev","group:default/ops"]`) || !strings.Contains(string(got), `"labels":{"env":"prod"}`) {
		t.Errorf("the catalog was asked\n%s\nwant what Field.Selector gives\n%+v", got, want)
	}

	// A value that fills in to a selector that is no selector offers nothing, and says so.
	wd.queried = nil
	if n, items := notice(askPicker(wd, "/field", params("target", target, "values", "TEAM=a b"))); n != "Nothing fits what you chose in the other fields" || len(items) != 0 || len(wd.queried) != 0 {
		t.Errorf("bad value: %q %v %v", n, items, wd.queried)
	}

	// A field of the form that the where does not take is ignored, not asked about.
	for name, v := range map[string][]string{
		"not a pair": {"TEAM"},
		"no name":    {"=x"},
		"twice":      {"TEAM=a", "TEAM=b"},
		"too long":   {"TEAM=" + strings.Repeat("x", maxPickerValueBytes+1)},
		"too many":   slices.Repeat([]string{"A=1"}, maxPickerValues+1),
	} {
		q := params("target", target)
		q["values"] = v
		if rec := askPicker(wd, "/field", q); rec.Code != 400 || !strings.Contains(rec.Body.String(), "bad_param") {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}

	// Lookup uses the same selector: what it selects is named, what it does not is missing, and
	// while the field waits every value is.
	lookup := func(kv ...string) []map[string]any {
		t.Helper()
		return decodeItems(t, askPicker(wd, "/field/values", params(append(kv, "value", "component:default/pay", "value", "component:default/gone")...)))
	}
	wd.queried = nil
	items := lookup("target", target, "values", "TEAM=group:default/dev")
	if len(items) != 2 || items[0]["label"] != "pay" || items[0]["missing"] != nil || items[1]["missing"] != true {
		t.Errorf("lookup: %v", items)
	}
	// Once each with the field's selector, and once more for gone, which
	// it does not take, by any selector, to name it if the user may read it.
	if len(wd.queried) != 3 {
		t.Fatalf("lookup asked the catalog %d times", len(wd.queried))
	}
	wantWhere, _, _ := fs["SERVICE"].Selector(&tgt, map[string]string{"TEAM": "group:default/dev"}, nil)
	wantWhere.Namespaces, wantWhere.Names = []string{"default"}, []string{"pay"}
	if !same(wd.queried[0]["selector"], wantWhere) {
		t.Errorf("lookup asked\n%v\nwant\n%+v", wd.queried[0]["selector"], wantWhere)
	}
	// The catalog no longer selects it: missing.
	wd.queryAns = `{"items": [], "complete": true}`
	if items := lookup("target", target, "values", "TEAM=group:default/dev"); items[0]["missing"] != true {
		t.Errorf("not selected: %v", items)
	}
	wd.queried = nil
	// While it waits, its selector is never asked: only whether the user
	// may read each value, to name it.
	items = lookup("target", target)
	asksSelector := slices.ContainsFunc(wd.queried, func(q map[string]any) bool {
		sel, _ := q["selector"].(map[string]any)
		return len(sel) != 2 || sel["names"] == nil || sel["namespaces"] == nil
	})
	if items[0]["missing"] != true || asksSelector {
		t.Errorf("waiting: %v %v", items, wd.queried)
	}
}

// A field whose where reads a field of the entity another field holds: the
// picker reads that entity as the user, from the form's value, and asks
// the catalog with what it reads; until then it waits, and an entity without
// the field offers nothing, saying so.
func TestFieldPickerEntities(t *testing.T) {
	wd := pickerWorld(t)
	wd.fields = `{"SERVICE": {"entity": {"kinds": ["component"]}},
		"ENV": {"entity": {"kinds": ["environment"]}, "where": {"names": ["{entities.SERVICE.spec.env}"]}}}`
	wd.entities = map[string]string{
		"component/default/pay":    `{"apiVersion": "kigumi/v1", "kind": "Component", "metadata": {"name": "pay"}, "spec": {"env": "prod"}}`,
		"component/default/shy":    `{"apiVersion": "kigumi/v1", "kind": "Component", "metadata": {"name": "shy"}, "spec": {}}`,
		"component/default/secret": "403",
	}
	wd.queryAns = `{"items": [{"apiVersion": "kigumi/v1", "kind": "Environment", "metadata": {"name": "prod"}}], "complete": true}`
	ask := func(values ...string) (notice string, waiting []string, items int) {
		t.Helper()
		q := url.Values{"workflow": {"workflow:default/new-service"}, "field": {"ENV"}}
		for _, v := range values {
			q.Add("values", v)
		}
		rec := askPicker(wd, "/field", q)
		var out struct {
			Items   []map[string]any
			Notice  string
			Waiting []string
		}
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
			t.Fatalf("%v: %d %s", values, rec.Code, rec.Body)
		}
		return out.Notice, out.Waiting, len(out.Items)
	}
	wd.queried = nil
	if n, w, items := ask("SERVICE=component:default/pay"); n != "" || w != nil || items != 1 {
		t.Fatalf("pay: %q %v %d", n, w, items)
	}
	if got, _ := json.Marshal(wd.queried[0]["selector"]); !strings.Contains(string(got), `"names":["prod"]`) {
		t.Errorf("the catalog was asked %s", got)
	}
	for name, c := range map[string]struct {
		values  []string
		notice  string
		waiting []string
	}{
		"no service": {nil, "Choose SERVICE first", []string{"SERVICE"}},
		"unreadable": {[]string{"SERVICE=component:default/secret"}, "Choose SERVICE first", []string{"SERVICE"}},
		"no env":     {[]string{"SERVICE=component:default/shy"}, "What you chose in SERVICE has no spec.env", nil},
	} {
		wd.queried = nil
		if n, w, items := ask(c.values...); n != c.notice || !slices.Equal(w, c.waiting) || items != 0 || len(wd.queried) != 0 {
			t.Errorf("%s: %q %v %d, asked %v", name, n, w, items, wd.queried)
		}
	}
}
