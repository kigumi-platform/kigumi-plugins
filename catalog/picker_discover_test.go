package main

import (
	"encoding/json"
	"net/url"
	"slices"
	"strings"
	"testing"
)

// hiddenOfSecret is what of c-secret the user may not see: its description,
// type and lifecycle.
var hiddenOfSecret = []string{"hidden words", "hush"}

// limitedRows are the values of the rows of items marked limited.
func limitedRows(items []map[string]any) []string {
	var out []string
	for _, it := range items {
		if it["limited"] == true {
			out = append(out, it["value"].(string))
		}
	}
	return out
}

// With discover=true, the picker also offers what the user may only find,
// as the list's Limited row shows it: ref, title or name, kind, owner and
// its page, marked limited. Readable rows answer as without it.
func TestPickerDiscover(t *testing.T) {
	s, _ := discoverServer(t)
	_, read := suggest(t, s, "?kind=component")
	code, items := suggest(t, s, "?kind=component&discover=true")
	if code != 200 || values(items) != "component:default/c-open component:default/c-secret" {
		t.Fatalf("%d %v", code, items)
	}
	if values(read) != "component:default/c-open" || limitedRows(read) != nil {
		t.Errorf("without discover: %v", read)
	}
	a, _ := json.Marshal(items[0])
	b, _ := json.Marshal(read[0])
	if string(a) != string(b) {
		t.Errorf("a readable row differs with discover=true:\n%s\n%s", a, b)
	}
	got, _ := json.Marshal(items[1])
	want := `{"description":"component:default/c-secret","detail":[{"label":"Owner","value":"Team Two"}],"group":"Component","href":"/catalog/component/default/c-secret","label":"Secret Thing","limited":true,"value":"component:default/c-secret"}`
	if string(got) != want {
		t.Errorf("limited row\n%s\nwant\n%s", got, want)
	}
	// discover=false is the default.
	if _, items := suggest(t, s, "?kind=component&discover=false"); values(items) != values(read) {
		t.Errorf("discover=false: %v", items)
	}
}

// An owner the user may not read is named as the list names it, by the
// name in its ref, never its title.
func TestPickerDiscoverOwnerHidden(t *testing.T) {
	s, f := discoverServer(t)
	f.deny = func(c map[string]any) bool { return refOf(c) == "group:default/g2" || discoverDeny(c) }
	_, items := suggest(t, s, "?q=secret&discover=true")
	if len(items) != 1 {
		t.Fatalf("%v", items)
	}
	if got, _ := json.Marshal(items[0]["detail"]); string(got) != `[{"label":"Owner","value":"g2"}]` {
		t.Errorf("owner %s", got)
	}
}

// An entity the user may only find is found only as the list finds it: by
// kind, namespace, name and owner, and a search in its name or title. Any other
// parameter, or a search matching only what is hidden, never finds it, and
// no answer shows what is hidden.
func TestPickerDiscoverFinding(t *testing.T) {
	s, _ := discoverServer(t)
	for query, want := range map[string]bool{
		"":                                     true,
		"q=secret":                             true,
		"q=c-secret":                           true,
		"q=Secret+Thing":                       true,
		"q=hidden":                             false, // only in its description
		"q=hidden+words":                       false,
		"q=hush-type":                          false,
		"kind=component":                       true,
		"kind=component,group&q=thing":         true,
		"kind=group":                           false,
		"namespace=default":                    true,
		"namespace=def*":                       true,
		"owner=group:default/g2":               true,
		"owner=group:default/g1":               false,
		"tag=t":                                false,
		"type=hush-type":                       false,
		"type=*":                               false,
		"lifecycle=hush-life":                  false,
		"name=c-secret":                        true,
		"field=spec.type=hush-type":            false,
		"field=metadata.name=c-secret":         false,
		"relation=ownedBy:group:default/g2":    false,
		"kind=component&tag=t":                 false,
		"owner=group:default/g2&problems=none": false,
	} {
		q := "?discover=true"
		if query != "" {
			q += "&" + query
		}
		rec := userCall(s, "/_kigumi/cap/picker.v1/pickers/entity"+q)
		var out pickerAnswer
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
			t.Errorf("%s: %d %s", query, rec.Code, rec.Body)
			continue
		}
		if got := slices.Contains(limitedRows(out.Items), "component:default/c-secret"); got != want {
			t.Errorf("%s: found %v, want %v", query, got, want)
		}
		for _, hidden := range append(slices.Clone(hiddenOfSecret), "c-gone") {
			if strings.Contains(rec.Body.String(), hidden) {
				t.Errorf("%s: shows %q: %s", query, hidden, rec.Body)
			}
		}
		for _, it := range out.Items {
			if it["limited"] != true {
				continue
			}
			for k := range it {
				if !slices.Contains([]string{"value", "label", "description", "group", "href", "detail", "limited"}, k) {
					t.Errorf("%s: a limited row has %s", query, k)
				}
			}
		}
	}
}

// Without catalog.entity.discover, nothing of an entity the user may not
// read is offered with discover=true, nor named by lookup. With permissions
// off everything is readable, so nothing is limited.
func TestPickerDiscoverNeedsThePermission(t *testing.T) {
	s, f := discoverServer(t)
	f.deny = func(c map[string]any) bool {
		return strings.HasPrefix(refOf(c), "component:default/c-") && refOf(c) != "component:default/c-open"
	}
	rec := userCall(s, "/_kigumi/cap/picker.v1/pickers/entity?discover=true")
	if rec.Code != 200 || strings.Contains(rec.Body.String(), "c-secret") || strings.Contains(rec.Body.String(), "Secret") {
		t.Errorf("found without discover: %d %s", rec.Code, rec.Body)
	}
	if code, items := lookup(s, "component:default/c-secret"); code != 200 || items[0]["missing"] != true {
		t.Errorf("lookup without discover: %v", items)
	}

	open, _ := authzServer(t, discoverFixture, "")
	_, items := suggest(t, open, "?discover=true&kind=component")
	if values(items) != "component:default/c-gone component:default/c-open component:default/c-secret" || limitedRows(items) != nil {
		t.Errorf("all readable: %v", items)
	}
}

// discover=true with requires is refused: requires asks a permission of the
// entity in full, which the user may not read. So is a discover value the picker
// does not have, or two. All as picker.v1's error.
func TestPickerDiscoverRefused(t *testing.T) {
	s, f := discoverServer(t)
	for _, q := range []string{"discover=true&requires=workflows.field.use", "discover=all", "discover=", "discover=false&discover=true", "discover=True"} {
		for _, path := range []string{"/_kigumi/cap/picker.v1/pickers/entity?", "/_kigumi/cap/picker.v1/pickers/entity/values?value=component:default/c-secret&"} {
			f.mu.Lock()
			f.perms = nil
			f.mu.Unlock()
			rec := userCall(s, path+q)
			var e struct {
				Error struct{ Code, Message string }
			}
			if rec.Code != 400 || json.Unmarshal(rec.Body.Bytes(), &e) != nil || e.Error.Code != "bad_param" || e.Error.Message == "" {
				t.Errorf("%s%s: %d %s", path, q, rec.Code, rec.Body)
			}
			if f.perms != nil {
				t.Errorf("%s%s: asked %v before refusing", path, q, f.perms)
			}
		}
	}
	// requires alone still works.
	if code, _ := suggest(t, s, "?requires=workflows.field.use"); code != 200 {
		t.Errorf("requires: %d", code)
	}
}

// Lookup with discover=true names a value the user may only find by its
// Limited row, not as missing; one the picker would not find it by is named
// too, disabled as not offered. One they may neither read nor find, and
// one that does not exist, are missing alike.
func TestPickerDiscoverLookup(t *testing.T) {
	s, _ := discoverServer(t)
	vals := []string{"component:default/c-secret", "component:default/c-gone", "component:default/nope", "component:default/c-open"}
	q := url.Values{"value": vals, "discover": {"true"}}
	rec := userCall(s, "/_kigumi/cap/picker.v1/pickers/entity/values?"+q.Encode())
	var out pickerAnswer
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil || len(out.Items) != 4 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	got, _ := json.Marshal(out.Items[0])
	if want := `{"description":"component:default/c-secret","detail":[{"label":"Owner","value":"Team Two"}],"group":"Component","href":"/catalog/component/default/c-secret","label":"Secret Thing","limited":true,"value":"component:default/c-secret"}`; string(got) != want {
		t.Errorf("limited\n%s\nwant\n%s", got, want)
	}
	gone, _ := json.Marshal(out.Items[1])
	nope, _ := json.Marshal(out.Items[2])
	if strings.ReplaceAll(string(gone), "c-gone", "nope") != string(nope) || out.Items[2]["missing"] != true {
		t.Errorf("%s and %s", gone, nope)
	}
	if out.Items[3]["label"] != "c-open" || out.Items[3]["limited"] != nil {
		t.Errorf("readable %v", out.Items[3])
	}
	for _, hidden := range hiddenOfSecret {
		if strings.Contains(rec.Body.String(), hidden) {
			t.Errorf("lookup shows %q", hidden)
		}
	}
	// Without discover=true it is missing, as before.
	if _, items := lookup(s, "component:default/c-secret"); items[0]["missing"] != true || items[0]["label"] != nil {
		t.Errorf("without discover: %v", items)
	}
	// Parameters suggest would not find it by leave it named, not offered;
	// those it would, offered.
	for params, offered := range map[string]bool{"kind=component": true, "owner=group:default/g2": true, "owner=group:default/g1": false,
		"tag=t": false, "type=hush-type": false, "kind=group": false} {
		rec := userCall(s, "/_kigumi/cap/picker.v1/pickers/entity/values?discover=true&value=component:default/c-secret&"+params)
		var out pickerAnswer
		json.Unmarshal(rec.Body.Bytes(), &out)
		if len(out.Items) != 1 || out.Items[0]["label"] != "Secret Thing" {
			t.Errorf("%s: %s", params, rec.Body)
			continue
		}
		if _, disabled := out.Items[0]["disabled"]; disabled == offered {
			t.Errorf("%s: disabled %v, want %v", params, disabled, !offered)
		}
	}
}

// Where an entity the user may only find falls among the suggestions says
// nothing of what is hidden: it ranks by its ref, name and title, as all
// rows do with discover=true when those have every word. A display name it
// starts a word of would rank it first.
func TestPickerDiscoverRank(t *testing.T) {
	doc := `apiVersion: kigumi/v1
kind: Group
metadata: {name: x-pay}
spec: {}
---
apiVersion: kigumi/v1
kind: Group
metadata: {name: y-pay}
spec: {profile: {displayName: Payroll}}
`
	s, f := authzServer(t, doc, "")
	f.deny = func(c map[string]any) bool { return c["permission"] != permEntityDiscover }
	if _, items := suggest(t, s, "?q=pay&discover=true"); values(items) != "group:default/x-pay group:default/y-pay" {
		t.Errorf("ranked by what is hidden: %v", items)
	}
	// A cursor without discover is not one with it, which ranks otherwise.
	f.deny = nil
	_, page := pick(t, s, "?q=pay&limit=1")
	if page.NextCursor == "" {
		t.Fatal("no cursor")
	}
	if code, _ := suggest(t, s, "?q=pay&limit=1&discover=true&cursor="+page.NextCursor); code != 400 {
		t.Errorf("a cursor of discover=false taken by discover=true: %d", code)
	}
}

// queryEntities with discover answers what the user may only find as its
// stub, marked limited, found as the list finds it; without discover, or
// for a call without a user, it is not there.
func TestQueryDiscover(t *testing.T) {
	s, _ := discoverServer(t)
	ask := func(token, body string) []map[string]any {
		t.Helper()
		rec := query(s, token, body)
		var a struct{ Items []map[string]any }
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &a) != nil {
			t.Fatalf("%s: %d %s", body, rec.Code, rec.Body)
		}
		return a.Items
	}
	names := func(items []map[string]any) string {
		var out []string
		for _, it := range items {
			n := it["metadata"].(map[string]any)["name"].(string)
			if it["limited"] == true {
				n += "(limited)"
			}
			out = append(out, n)
		}
		return strings.Join(out, " ")
	}
	sel := `{"selector":{"kinds":["component"]}`
	if got := names(ask("tok", sel+`}`)); got != "c-open" {
		t.Errorf("without discover: %s", got)
	}
	items := ask("tok", sel+`,"discover":true}`)
	if got := names(items); got != "c-open c-secret(limited)" {
		t.Fatalf("with discover: %s", got)
	}
	got, _ := json.Marshal(items[1])
	want := `{"apiVersion":"kigumi/v1","kind":"Component","limited":true,"metadata":{"annotations":{},"labels":{},"name":"c-secret","namespace":"default","tags":[],"title":"Secret Thing"},"relations":[{"targetRef":"group:default/g2","type":"ownedBy"}],"spec":{"owner":"group:default/g2"}}`
	if string(got) != want {
		t.Errorf("limited item\n%s\nwant\n%s", got, want)
	}
	for _, hidden := range hiddenOfSecret {
		if strings.Contains(string(got), hidden) {
			t.Errorf("limited item shows %q", hidden)
		}
	}
	for body, want := range map[string]string{
		`{"selector":{"kinds":["component"],"types":["hush-type"]},"discover":true}`: "", // not a finding field
		`{"selector":{"kinds":["component"]},"q":"hidden","discover":true}`:          "", // only in its description
		`{"selector":{"kinds":["component"]},"q":"secret","discover":true}`:          "c-secret(limited)",
		`{"selector":{"kinds":["component"],"owners":["g2"]},"discover":true}`:       "c-secret(limited)",
	} {
		if got := names(ask("tok", body)); got != want {
			t.Errorf("%s: %q, want %q", body, got, want)
		}
	}
	if got := names(ask("", sel+`,"discover":true}`)); strings.Contains(got, "limited") {
		t.Errorf("a call without a user: %s", got)
	}
}

// One value asked about by its ref, as an engine asks of a Workflow field's
// value, is found by its name too: what finding shows.
func TestQueryDiscoverByName(t *testing.T) {
	s, _ := discoverServer(t)
	rec := query(s, "tok", `{"selector":{"kinds":["component"],"namespaces":["default"],"names":["c-secret"]},"discover":true}`)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"limited":true`) || !strings.Contains(rec.Body.String(), `"c-secret"`) {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}

// queryEntities with rows gives each item the entity picker's own row for
// it, readable and limited alike, so a picker of another plugin shows it as
// the catalog's does; without rows there is none.
func TestQueryRowsAreThePickers(t *testing.T) {
	s, _ := discoverServer(t)
	_, want := suggest(t, s, "?kind=component&discover=true")
	rec := query(s, "tok", `{"selector":{"kinds":["component"]},"discover":true,"rows":true}`)
	var a struct{ Items []map[string]any }
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &a) != nil || len(a.Items) != len(want) || len(want) != 2 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	for i, it := range a.Items {
		got, _ := json.Marshal(it["row"])
		w, _ := json.Marshal(want[i])
		if string(got) != string(w) {
			t.Errorf("row %d\n%s\nthe picker's\n%s", i, got, w)
		}
	}
	rec = query(s, "tok", `{"selector":{"kinds":["component"]}}`)
	if strings.Contains(rec.Body.String(), `"row"`) {
		t.Errorf("a row without rows: %s", rec.Body)
	}
}
