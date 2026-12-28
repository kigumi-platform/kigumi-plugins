package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/picker"
)

const pickerFixture = searchFixture

type pickerAnswer struct {
	Items      []map[string]any
	NextCursor string
}

// suggest asks the entity picker for suggestions as the user whose identity
// is who[0], an opaque one by default.
func suggest(t *testing.T, s *server, query string, who ...string) (int, []map[string]any) {
	t.Helper()
	code, a := pick(t, s, query, who...)
	return code, a.Items
}

func pick(t *testing.T, s *server, query string, who ...string) (int, pickerAnswer) {
	t.Helper()
	token := "tok.en.sig"
	if len(who) > 0 {
		token = who[0]
	}
	rec := call(s, "GET", "/_kigumi/cap/picker.v1/pickers/entity"+query, "", testToken, userHdr, token)
	var out pickerAnswer
	if rec.Code == 200 {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
	}
	return rec.Code, out
}

func values(items []map[string]any) string {
	var v []string
	for _, it := range items {
		v = append(v, it["value"].(string))
	}
	return strings.Join(v, " ")
}

func TestPickerList(t *testing.T) {
	s, _ := authzServer(t, pickerFixture, "")
	rec := userCall(s, "/_kigumi/cap/picker.v1/pickers")
	var out struct {
		Items []struct {
			ID     string
			Params []struct {
				Name        string
				Description string
				Multiple    bool
			}
		}
	}
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil || len(out.Items) != 1 || out.Items[0].ID != "entity" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	declared := map[string]bool{}
	described := map[string]string{}
	for _, p := range out.Items[0].Params {
		declared[p.Name], described[p.Name] = p.Multiple, p.Description
		if !picker.ValidParamName(p.Name) {
			t.Errorf("parameter %q: not a name picker.v1 allows", p.Name)
		}
	}
	// requires and discover are not the selector's: one asks a permission of
	// each suggestion, the other says which entities are offered.
	for _, own := range []string{"requires", "discover"} {
		if multiple, ok := declared[own]; !ok || multiple {
			t.Errorf("%s: declared %v, multiple %v", own, ok, multiple)
		}
		delete(declared, own)
	}
	if len(described["discover"]) > 256 {
		t.Errorf("the discover parameter's description is longer than picker.v1 allows: %q", described["discover"])
	}
	s1, _ := authzServer(t, pickerFixture, "")
	for q, want := range map[string]int{"?discover=true": 200, "?discover=false": 200, "?discover=yes": 400} {
		if code, _ := suggest(t, s1, q); code != want {
			t.Errorf("%s: %d, want %d", q, code, want)
		}
	}
	// Every parameter the selector's query form has is declared, with
	// multiple where a comma separates values.
	full := fullSelector(t)
	for name := range full.Params() {
		if _, ok := declared[name]; !ok {
			t.Errorf("the picker does not declare %s, which the selector's query form has", name)
		}
	}
	if len(declared) != len(full.Params()) {
		t.Errorf("declared %v, the selector's query form has %v", declared, full.Params())
	}
	for _, name := range []string{"kind", "owner", "tag", "within", "relation"} {
		if !declared[name] {
			t.Errorf("%s should be multiple", name)
		}
	}
	for _, name := range []string{"label", "problems", "group-depth"} {
		if declared[name] {
			t.Errorf("%s should not be multiple", name)
		}
	}
	// Each declared parameter is one the picker takes.
	s2, _ := authzServer(t, pickerFixture, "")
	for name := range declared {
		v := "a"
		switch name {
		case "label", "annotation":
			v = "a=b"
		case "field":
			v = "spec.a=b"
		case "relation":
			v = "hasMember:user:default/a"
		case "tier":
			v = "production"
		case "within":
			v = "domain:a"
		case "problems":
			v = "none"
		case "group-depth":
			v = "1"
		}
		if code, _ := suggest(t, s2, "?"+name+"="+url.QueryEscape(v)); code != 200 {
			t.Errorf("%s=%s: %d", name, v, code)
		}
	}
}

func TestPickerSuggests(t *testing.T) {
	s, f := authzServer(t, pickerFixture, "")
	f.deny = denyRefs("user:default/bob")
	for query, want := range map[string]string{
		"?q=smith&kind=User":                          "user:default/asmith",
		"?q=corp.example":                             "user:default/asmith",
		"?kind=User,Group&limit=50":                   "group:default/platform group:default/team-a group:default/team-b user:default/asmith",
		"?kind=component&owner=team-a&q=pay":          "component:default/pay component:default/payments component:default/mypay",
		"?owner=group:default/team-a,team-b&q=ledger": "component:finance/ledger",
		"?namespace=finance":                          "component:finance/ledger",
		"?type=SERVICE&q=payments":                    "component:default/payments",
		"?lifecycle=experimental,production&tag=java": "component:default/payments",
		"?label=tier=gold&label=team=a":               "component:default/payments",
		"?label=tier=gold&label=team=b":               "",
		"?tier=production&kind=component":             "component:default/payments",
		"?system=billing":                             "component:default/payments",
		"?environment=prod-eu":                        "component:default/payments",
		"?field=spec.region=eu-*":                     "component:default/payments",
		"?name=pay*&kind=component":                   "component:default/pay component:default/payments",
		"?relation=hasMember:user:default/asmith":     "group:default/team-a",
		"?problems=no-errors&q=broken":                "",
		"?q=nothing-matches":                          "",
	} {
		code, items := suggest(t, s, query)
		if code != 200 || values(items) != want {
			t.Errorf("%s: %d %q, want %q", query, code, values(items), want)
		}
	}
	// Bob may not be read: he is never suggested, even by name.
	if _, items := suggest(t, s, "?q=bob"); len(items) != 0 {
		t.Errorf("unreadable suggested: %v", items)
	}
	_, items := suggest(t, s, "?q=smith")
	if len(items) != 1 || items[0]["label"] != "Alice Smith" || items[0]["description"] != "user:default/asmith" {
		t.Errorf("user: %v", items)
	}
	_, items = suggest(t, s, "?q=team-a&kind=Group")
	if len(items) != 1 || items[0]["label"] != "Team A" {
		t.Errorf("titled: %v", items)
	}
	if _, items := suggest(t, s, "?limit=2"); len(items) != 2 {
		t.Errorf("limit: %v", items)
	}
}

// With nothing typed the first suggestions are the catalog's, and pages follow
// from one to the next; a search is best first.
func TestPickerEmptyQueryAndPaging(t *testing.T) {
	s, _ := authzServer(t, pickerFixture, "")
	_, a := pick(t, s, "?limit=4")
	if len(a.Items) != 4 || a.NextCursor == "" || values(a.Items) != "component:default/broken component:default/checkout component:default/mypay component:default/pay" {
		t.Fatalf("empty q: %q %q", values(a.Items), a.NextCursor)
	}
	var all []string
	cur := ""
	for range 20 {
		_, a := pick(t, s, "?limit=4&cursor="+url.QueryEscape(cur))
		all = append(all, values(a.Items))
		if cur = a.NextCursor; cur == "" {
			break
		}
	}
	_, every := pick(t, s, "?limit=50")
	if strings.Join(all, " ") != values(every.Items) || len(every.Items) != 15 {
		t.Errorf("paged %q\nall %q", strings.Join(all, " "), values(every.Items))
	}
	if _, a := pick(t, s, "?q=pay"); values(a.Items) != "component:default/pay component:default/payments component:default/checkout component:default/mypay component:finance/ledger" {
		t.Errorf("best first: %s", values(a.Items))
	}
	for _, q := range []string{"?cursor=nope", "?q=pay&cursor=" + url.QueryEscape(a.NextCursor)} {
		if code, _ := pick(t, s, q); code != 400 {
			t.Errorf("%s: %d", q, code)
		}
	}
}

// A suggestion says what the entity is, where it is, and what of it a user
// may know.
func TestPickerSuggestionIsRich(t *testing.T) {
	s, f := authzServer(t, pickerFixture, "")
	_, items := suggest(t, s, "?q=payments&name=payments")
	if len(items) != 1 {
		t.Fatalf("%v", items)
	}
	b, _ := json.Marshal(items[0])
	want := `{"badges":[{"label":"tier: production","tone":"info"},{"label":"production","tone":"ok"}],` +
		`"description":"component:default/payments","detail":[{"label":"Owner","value":"Team A"},{"label":"System","value":"billing"},` +
		`{"label":"Environment","value":"prod-eu"},{"label":"Description","value":"Card payments"}],"group":"Component",` +
		`"href":"/catalog/component/default/payments","label":"Payments","value":"component:default/payments"}`
	if string(b) != want {
		t.Errorf("got  %s\nwant %s", b, want)
	}
	// The kind as written is the group, for any kind.
	_, items = suggest(t, s, "?kind=user&q=bob")
	if items[0]["group"] != "User" {
		t.Errorf("%v", items[0])
	}
	// A page's link follows where the catalog is mounted.
	rec := call(s, "GET", "/_kigumi/cap/picker.v1/pickers/entity?q=payments&name=payments", "", testToken, userHdr, "t", "X-Forwarded-Prefix", "/x/catalog")
	if !strings.Contains(rec.Body.String(), `"/x/catalog/component/default/payments"`) {
		t.Errorf("%s", rec.Body)
	}
	// What the user may not read is not named in what they see.
	f.deny = denyRefs("group:default/team-a", "system:default/billing")
	_, items = suggest(t, s, "?q=payments&name=payments")
	b, _ = json.Marshal(items[0]["detail"])
	if strings.Contains(string(b), "Team A") || strings.Contains(string(b), "billing") || !strings.Contains(string(b), "prod-eu") {
		t.Errorf("detail %s", b)
	}
	// An entity with errors says how many.
	f.deny = nil
	_, items = suggest(t, s, "?q=broken")
	if items[0]["problems"] != float64(1) {
		t.Errorf("problems: %v", items[0])
	}
	if _, items = suggest(t, s, "?q=payments&name=payments"); items[0]["problems"] != nil {
		t.Errorf("no errors, no count: %v", items[0])
	}
}

func lookup(s *server, values ...string) (int, []map[string]any) {
	q := url.Values{"value": values}
	rec := userCall(s, "/_kigumi/cap/picker.v1/pickers/entity/values?"+q.Encode())
	var out struct{ Items []map[string]any }
	json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out.Items
}

// Values are named in the order given. One that is missing, and one the user
// may not read, are answered the same.
func TestPickerLookup(t *testing.T) {
	s, f := authzServer(t, pickerFixture, "")
	f.deny = denyRefs("user:default/bob")
	code, items := lookup(s, "user:default/asmith", "user:default/bob", "user:default/nobody", "group:default/team-a", "component:finance/ledger", "not a ref", "group:team-a")
	if code != 200 || len(items) != 7 {
		t.Fatalf("%d %v", code, items)
	}
	b, _ := json.Marshal(items)
	for i, want := range []string{
		`"value":"user:default/asmith"`, `{"missing":true,"value":"user:default/bob"}`, `{"missing":true,"value":"user:default/nobody"}`,
		`"value":"group:default/team-a"`, `"value":"component:finance/ledger"`, `{"missing":true,"value":"not a ref"}`, `"value":"group:default/team-a"`,
	} {
		if got, _ := json.Marshal(items[i]); !strings.Contains(string(got), want) {
			t.Errorf("%d: %s, want %s", i, got, want)
		}
	}
	if items[0]["label"] != "Alice Smith" || items[3]["label"] != "Team A" || items[0]["group"] != "User" {
		t.Errorf("%s", b)
	}
	// The same, byte for byte, apart from the value, so nothing tells them apart.
	hidden, _ := json.Marshal(items[1])
	gone, _ := json.Marshal(items[2])
	if strings.ReplaceAll(string(hidden), "bob", "nobody") != string(gone) {
		t.Errorf("%s and %s differ", hidden, gone)
	}
	// Every unreadable and every missing value: nothing.
	f.deny = func(map[string]any) bool { return true }
	_, items = lookup(s, "user:default/asmith", "user:default/nobody")
	if len(items) != 2 || items[0]["missing"] != true || items[1]["missing"] != true || items[0]["label"] != nil {
		t.Errorf("%v", items)
	}
}

// Callers send the picker's own parameters with lookup, as with suggest: a
// value they would offer is named as suggest names it, and one the user may
// read that they leave out is named too, disabled as not offered, so a kept
// value keeps its name and is not picked again.
func TestPickerLookupTakesParams(t *testing.T) {
	s, _ := authzServer(t, pickerFixture, "")
	for kind, disabled := range map[string]string{"User,Group": "", "Group": picker.NotOffered, "": ""} {
		q := url.Values{"value": {"user:default/asmith"}}
		if kind != "" {
			q.Set("kind", kind)
		}
		rec := userCall(s, "/_kigumi/cap/picker.v1/pickers/entity/values?"+q.Encode())
		var body struct {
			Items []map[string]any `json:"items"`
		}
		json.Unmarshal(rec.Body.Bytes(), &body)
		if rec.Code != 200 || len(body.Items) != 1 || body.Items[0]["label"] != "Alice Smith" || body.Items[0]["missing"] != nil {
			t.Errorf("kind %q: %d %s", kind, rec.Code, rec.Body)
			continue
		}
		if got, _ := body.Items[0]["disabled"].(string); got != disabled {
			t.Errorf("kind %q: disabled %q, want %q", kind, got, disabled)
		}
	}
}

func TestPickerLookupErrors(t *testing.T) {
	s, f := authzServer(t, pickerFixture, "")
	many := make([]string, 51)
	for i := range many {
		many[i] = fmt.Sprintf("user:default/u%d", i)
	}
	if code, _ := lookup(s); code != 400 {
		t.Errorf("none: %d", code)
	}
	if code, _ := lookup(s, many...); code != 400 {
		t.Errorf("51: %d", code)
	}
	if code, items := lookup(s, many[:50]...); code != 200 || len(items) != 50 {
		t.Errorf("50: %d", code)
	}
	if code, _ := lookup(s, strings.Repeat("x", 513)); code != 400 {
		t.Errorf("long: %d", code)
	}
	if code, _ := lookup(s, ""); code != 400 {
		t.Errorf("empty: %d", code)
	}
	if rec := userCall(s, "/_kigumi/cap/picker.v1/pickers/repos/values?value=a"); rec.Code != 404 {
		t.Errorf("no picker: %d", rec.Code)
	}
	if rec := call(s, "GET", "/_kigumi/cap/picker.v1/pickers/entity/values?value=user:default/asmith", "", testToken); rec.Code != 401 {
		t.Errorf("no user: %d", rec.Code)
	}
	// Down is down, for what exists and what does not.
	f.status = 503
	for _, v := range []string{"user:default/asmith", "user:default/nobody"} {
		if code, _ := lookup(s, v); code != 503 {
			t.Errorf("%s: %d", v, code)
		}
	}
}

func TestPickerChecksOnlyWhatItShows(t *testing.T) {
	var doc strings.Builder
	for i := range 250 {
		fmt.Fprintf(&doc, "---\napiVersion: kigumi/v1\nkind: Group\nmetadata: {name: g%03d}\nspec: {type: team, children: []}\n", i)
	}
	s, f := authzServer(t, doc.String(), "")
	if code, items := suggest(t, s, "?q=g&limit=5"); code != 200 || len(items) != 5 {
		t.Fatalf("%d %v", code, items)
	}
	if _, chunks := f.stats(); len(chunks) == 0 || sum(chunks) > pickerBatch {
		t.Errorf("checked %v entities for 5 suggestions", chunks)
	}
}

func TestPickerErrors(t *testing.T) {
	s, f := authzServer(t, pickerFixture, "")
	for query, want := range map[string]int{
		"/entity?limit=0":                             400,
		"/entity?limit=51":                            400,
		"/entity?color=red":                           400,
		"/entity?label=tier":                          400,
		"/entity?label=a=b&label=a=c":                 400,
		"/entity?owner=a:b:c":                         400,
		"/entity?tier=prod":                           400,
		"/entity?group-depth=9":                       400,
		"/entity?group-depth=x":                       400,
		"/entity?problems=some":                       400,
		"/entity?relation=hasMember":                  400,
		"/entity?field=status.x=1":                    400,
		"/entity?q=" + strings.Repeat("x", 257):       400,
		"/entity?cursor=" + strings.Repeat("x", 1025): 400,
		"/repos": 404,
	} {
		if rec := userCall(s, "/_kigumi/cap/picker.v1/pickers"+query); rec.Code != want {
			t.Errorf("%.40s: %d %s", query, rec.Code, rec.Body)
		}
	}
	if rec := call(s, "GET", "/_kigumi/cap/picker.v1/pickers/entity", "", testToken); rec.Code != http.StatusUnauthorized {
		t.Errorf("no user: %d", rec.Code)
	}
	f.status = 503
	if rec := userCall(s, "/_kigumi/cap/picker.v1/pickers/entity?q=a"); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("permissions down: %d", rec.Code)
	}
}

// fullSelector is a selector with every field set, so that a field added to
// it reaches the tests that need them all.
func fullSelector(t *testing.T) entitymatch.Match {
	t.Helper()
	var m entitymatch.Match
	v := reflect.ValueOf(&m).Elem()
	for i := range v.NumField() {
		switch f := v.Field(i); f.Interface().(type) {
		case []string:
			f.Set(reflect.ValueOf([]string{"a"}))
		case map[string]string:
			f.Set(reflect.ValueOf(map[string]string{"a": "b"}))
		case []entitymatch.RelationMatch:
			f.Set(reflect.ValueOf([]entitymatch.RelationMatch{{Type: "a", Targets: []string{"b"}}}))
		case int:
			f.SetInt(1)
		case string:
			f.SetString("a")
		case []entitymatch.Match: // not has no query form
		default:
			t.Fatalf("a selector field of a new type: %s", v.Type().Field(i).Name)
		}
	}
	return m
}

// within narrows the picker to what is inside a ref, but offers nothing
// inside one the user may not read.
func TestPickerWithin(t *testing.T) {
	s, f := authzServer(t, `apiVersion: kigumi/v1
kind: Domain
metadata: {name: commerce}
---
apiVersion: kigumi/v1
kind: System
metadata: {name: shop}
spec: {domain: commerce}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: cart}
spec: {system: shop}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: outside}
`, "")
	for _, within := range []string{"domain:commerce", "system:shop"} {
		if code, items := suggest(t, s, "?kind=component&within="+within, "a.b.c"); code != 200 || values(items) != "component:default/cart" {
			t.Errorf("within %s: %d %q", within, code, values(items))
		}
	}
	if code, _ := suggest(t, s, "?within=commerce", "a.b.c"); code != 400 {
		t.Errorf("within a ref without its kind: %d", code)
	}
	f.deny = denyRefs("system:default/shop")
	if code, items := suggest(t, s, "?kind=component&within=system:shop", "a.b.c"); code != 200 || len(items) != 0 {
		t.Errorf("within a system they may not read: %d %q", code, values(items))
	}
}

func sum(xs []int) int {
	n := 0
	for _, x := range xs {
		n += x
	}
	return n
}

// With requires, each suggestion is checked for that permission as the user,
// all in one call, as the entity in full and with no context: one they may
// read but not use is listed with disabled; one they may use is not.
func TestPickerRequires(t *testing.T) {
	s, f := authzServer(t, pickerFixture, "")
	var asked []map[string]any
	f.deny = func(c map[string]any) bool {
		if c["permission"] != "workflows.field.use" {
			return false
		}
		asked = append(asked, c)
		return refOf(c) == "group:default/team-b"
	}
	code, items := suggest(t, s, "?kind=Group&requires=workflows.field.use&limit=50")
	if code != 200 || len(items) != 3 {
		t.Fatalf("%d %v", code, items)
	}
	for _, it := range items {
		want := ""
		if it["value"] == "group:default/team-b" {
			want = picker.NotPermitted
		}
		if got, _ := it["disabled"].(string); got != want {
			t.Errorf("%v: disabled %q, want %q", it["value"], got, want)
		}
	}
	if len(asked) != len(items) {
		t.Fatalf("asked %d checks for %d suggestions", len(asked), len(items))
	}
	for _, c := range asked {
		res, _ := c["resource"].(map[string]any)
		attrs, _ := res["attributes"].(map[string]any)
		if _, hasContext := c["context"]; hasContext || res["type"] != "catalog-entity" || attrs["kind"] != "Group" || attrs["metadata"] == nil {
			t.Errorf("check %v", c)
		}
	}
	if _, chunks := f.stats(); !slices.Contains(chunks, 3) {
		t.Errorf("batches %v: the page's checks were not asked together", chunks)
	}

	// Lookup says the same of a value that is kept.
	rec := userCall(s, "/_kigumi/cap/picker.v1/pickers/entity/values?requires=workflows.field.use&value=group:default/team-a&value=group:default/team-b&value=group:default/nobody")
	var found []map[string]any
	var answer struct{ Items []map[string]any }
	json.Unmarshal(rec.Body.Bytes(), &answer)
	found = answer.Items
	if len(found) != 3 || found[0]["disabled"] != nil || found[1]["disabled"] != picker.NotPermitted || found[2]["missing"] != true {
		t.Errorf("lookup: %v", found)
	}
	if _, chunks := f.stats(); !slices.Contains(chunks, 3) {
		t.Errorf("batches %v: the page's checks were not asked together", chunks)
	}

	// Without requires nothing is asked of it and nothing is disabled.
	f.mu.Lock()
	f.perms = nil
	f.mu.Unlock()
	if _, items := suggest(t, s, "?kind=Group&limit=50"); items[1]["disabled"] != nil || slices.Contains(f.perms, "workflows.field.use") {
		t.Errorf("no requires: %v %v", items, f.perms)
	}

	// A check of the permission that cannot be answered disables every row,
	// and the picker still answers, in suggest and in lookup.
	f.failIf = func(c map[string]any) bool { return c["permission"] == "workflows.field.use" }
	code, items = suggest(t, s, "?kind=Group&limit=50&requires=workflows.field.use")
	if code != 200 || len(items) != 3 || items[0]["disabled"] != picker.PermissionsUnavailable || items[2]["disabled"] != picker.PermissionsUnavailable {
		t.Errorf("permissions down: %d %v", code, items)
	}
	rec = userCall(s, "/_kigumi/cap/picker.v1/pickers/entity/values?requires=workflows.field.use&value=group:default/team-a&value=group:default/nobody")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), picker.PermissionsUnavailable) || !strings.Contains(rec.Body.String(), `"missing":true`) {
		t.Errorf("lookup, permissions down: %d %s", rec.Code, rec.Body)
	}
	f.failIf = nil

	// requires is one permission name, in suggest and in lookup.
	for _, bad := range []string{"requires=Use", "requires=use", "requires=workflows.field.use&requires=a.b.c", "requires="} {
		if rec := userCall(s, "/_kigumi/cap/picker.v1/pickers/entity?"+bad); rec.Code != 400 || !strings.Contains(rec.Body.String(), "bad_param") {
			t.Errorf("%s: %d %s", bad, rec.Code, rec.Body)
		}
		if rec := userCall(s, "/_kigumi/cap/picker.v1/pickers/entity/values?value=group:default/team-a&"+bad); rec.Code != 400 {
			t.Errorf("lookup %s: %d %s", bad, rec.Code, rec.Body)
		}
	}
}

// pickerCreateHref is the entity picker's createHref: none unless
// configured, and only a path or an http(s) URL, as picker.v1 says.
func TestPickerCreateHref(t *testing.T) {
	listed := func(s *server) string {
		rec := userCall(s, "/_kigumi/cap/picker.v1/pickers")
		var out struct{ Items []struct{ CreateHref string } }
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil || len(out.Items) != 1 {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		return out.Items[0].CreateHref
	}
	s, _ := authzServer(t, pickerFixture, "")
	if h := listed(s); h != "" {
		t.Errorf("unset: createHref %q", h)
	}
	if strings.Contains(userCall(s, "/_kigumi/cap/picker.v1/pickers").Body.String(), "createHref") {
		t.Error("unset: createHref is listed")
	}
	s, _ = authzServer(t, pickerFixture, `"pickerCreateHref": "/workflows/default/new-entity"`)
	if h := listed(s); h != "/workflows/default/new-entity" {
		t.Errorf("createHref %q", h)
	}
	for _, bad := range []string{"//evil.test", "javascript:alert(1)", "new", "/\\evil.test", "ftp://x"} {
		if _, err := parseConfig([]byte(`{"pickerCreateHref": "` + strings.ReplaceAll(bad, `\`, `\\`) + `"}`)); err == nil {
			t.Errorf("%q is taken", bad)
		}
	}
	for _, ok := range []string{"/", "/a", "https://x.test/new", "http://x.test"} {
		if _, err := parseConfig([]byte(`{"pickerCreateHref": "` + ok + `"}`)); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
}

// Someone who may read few of the matches gets them after a few calls.
func TestSuggestFewReadable(t *testing.T) {
	const n = 5000
	s, f := authzServer(t, decisionsDoc(n, nil), "")
	last := fmt.Sprintf("component:default/c%d", n-1)
	f.deny = func(c map[string]any) bool { return refOf(c) != last }
	if code, items := suggest(t, s, "?q=c&limit=5"); code != 200 || len(items) != 1 {
		t.Fatalf("%d %v", code, items)
	}
	if calls, _ := f.stats(); calls > 12 {
		t.Errorf("%d calls for %d matches", calls, n)
	}
}
