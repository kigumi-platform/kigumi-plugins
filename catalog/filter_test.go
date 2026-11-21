package main

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
)

// A selector's filter is CEL over the entity and the user.
func TestQueryFilter(t *testing.T) {
	s, f := authzServer(t, searchFixture, "")
	alice, bob := f.token("user:default/asmith", false), f.token("user:default/bob", false)
	for _, c := range []struct{ who, selector, want string }{
		{"", `{"kinds":["component"],"filter":"entity.spec.type == 'website'"}`, "component:default/checkout"},
		{"", `{"kinds":["component"],"filter":"entity.metadata.labels.tier == 'gold'"}`, "component:default/payments component:finance/ledger"},
		// The other fields of the selector must hold as well.
		{"", `{"kinds":["component"],"namespaces":["finance"],"filter":"entity.metadata.labels.tier == 'gold'"}`, "component:finance/ledger"},
		{"", `{"kinds":["component"],"filter":"entity.spec.lifecycle in ['experimental', 'deprecated']"}`, "component:default/checkout component:finance/ledger"},
		// It works inside not.
		{"", `{"kinds":["component"],"names":["p*"],"not":[{"filter":"entity.spec.owner == 'group:default/platform'"}]}`, "component:default/pay component:default/payments"},
		// A tier through the Environment the entity names.
		{"", `{"kinds":["component"],"filter":"tier(entity) == 'production'"}`, "component:default/payments"},
		// user is the verified caller's, null for a call without one.
		{alice, `{"kinds":["component"],"filter":"user != null && entity.spec.owner in user.groups"}`, "component:default/mypay component:default/pay component:default/payments"},
		{bob, `{"kinds":["component"],"filter":"user != null && entity.spec.owner in user.groups"}`, "component:default/checkout component:finance/ledger"},
		{alice, `{"kinds":["component"],"filter":"entity.spec.owner == 'group:default/platform' && 'group:default/platform' in user.groups"}`, ""},
		{alice, `{"kinds":["component"],"groupDepth":1,"filter":"entity.spec.owner == 'group:default/platform' && 'group:default/platform' in user.groups"}`, "component:default/platform-tool"},
		{alice, `{"kinds":["component"],"names":["solo"],"filter":"user.ref == 'user:default/asmith'"}`, "component:default/solo"},
		{"", `{"kinds":["component"],"names":["solo"],"filter":"user == null"}`, "component:default/solo"},
		{f.token("user:default/asmith", true), `{"kinds":["component"],"names":["solo"],"filter":"user == null"}`, "component:default/solo"},
		{alice, `{"kinds":["component"],"names":["solo"],"filter":"user == null"}`, ""},
		// Without a user a filter that needs one selects nothing, not everything.
		{"", `{"kinds":["component"],"filter":"user.ref == 'user:default/asmith'"}`, ""},
	} {
		if got := queryOK(t, s, c.who, `{"selector":`+c.selector+`,"limit":100}`).refs(); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.selector, got, c.want)
		}
	}
	// Paging with a filter shows every match once.
	var all []string
	cur := ""
	for range 20 {
		b := `{"selector":{"kinds":["component"],"filter":"entity.spec.type == 'service'"},"limit":2`
		if cur != "" {
			b += `,"cursor":` + jsonString(cur)
		}
		a := queryOK(t, s, "", b+"}")
		all = append(all, a.refs())
		if cur = a.NextCursor; cur == "" {
			break
		}
	}
	want := queryOK(t, s, "", `{"selector":{"kinds":["component"],"filter":"entity.spec.type == 'service'"},"limit":100}`).refs()
	if got := strings.TrimSpace(strings.Join(all, " ")); got != want || len(strings.Fields(want)) < 5 {
		t.Errorf("paging:\n got %s\nwant %s", got, want)
	}
	// A search text narrows a filter's matches as it does any selector's.
	if got := queryOK(t, s, "", `{"q":"pay","selector":{"filter":"entity.spec.type == 'service'"}}`).refs(); got != "component:default/pay component:default/payments component:default/mypay" {
		t.Errorf("q with filter: %s", got)
	}
}

// A filter reads the entity as the user may see it: what a closed catalog
// hides from them, a filter cannot select by.
func TestQueryFilterIsTheUsersView(t *testing.T) {
	s, f := authzServer(t, searchFixture, "")
	owned := `{"kinds":["component"],"filter":"entity.spec.owner == 'group:default/team-b'"}`
	byRel := `{"kinds":["component"],"filter":"entity.relations.exists(r, r.type == 'ownedBy' && r.targetRef == 'group:default/team-b')"}`
	both := "component:default/checkout component:finance/ledger"
	for _, sel := range []string{owned, byRel} {
		if got := queryOK(t, s, "tok", `{"selector":`+sel+`}`).refs(); got != both {
			t.Fatalf("with nothing hidden, %s: %s", sel, got)
		}
	}
	// team-b cannot be read by this user: components stay readable, but their
	// owner is not in the view, so no filter can tell who owns them.
	f.deny = denyRefs("group:default/team-b")
	for _, sel := range []string{owned, byRel} {
		if got := queryOK(t, s, "tok", `{"selector":`+sel+`}`).refs(); got != "" {
			t.Errorf("a hidden owner selected by %s: %s", sel, got)
		}
	}
	// What they see is what is there: the owner is not, so these look unowned.
	if got := queryOK(t, s, "tok", `{"selector":{"kinds":["component"],"names":["checkout","ledger"],"filter":"!has(entity.spec.owner)"}}`).refs(); got != both {
		t.Errorf("the view of a hidden owner: %s", got)
	}
	// The same for the tier of an Environment they may not read.
	tier := `{"kinds":["component"],"filter":"tier(entity) == 'production'"}`
	f.deny = nil
	if got := queryOK(t, s, "tok", `{"selector":`+tier+`}`).refs(); got != "component:default/payments" {
		t.Fatalf("tier: %s", got)
	}
	f.deny = denyRefs("environment:default/prod-eu")
	if got := queryOK(t, s, "tok", `{"selector":`+tier+`}`).refs(); got != "" {
		t.Errorf("tier of a hidden environment: %s", got)
	}
	probe := `{"selector":{"names":["checkout"],"filter":"tier('prod-eu') == 'production'"}}`
	if got := queryOK(t, s, "tok", probe).refs(); got != "" {
		t.Errorf("a hidden environment's tier read by ref: %s", got)
	}
}

// Every field of a selector, not only its filter, reads the entity as the
// user sees it: selecting by an owner, a relation or a ref field they may
// not read selects nothing, so no query tells them who owns what. The
// picker's suggest and lookup say the same.
func TestQueryFieldsAreTheUsersView(t *testing.T) {
	s, f := authzServer(t, searchFixture, "")
	both := "component:default/checkout component:finance/ledger"
	sels := map[string]string{
		"owners":    `{"kinds":["component"],"owners":["group:default/team-b"]}`,
		"relations": `{"kinds":["component"],"relations":[{"type":"ownedBy","targets":["group:default/team-b"]}]}`,
		"fields":    `{"kinds":["component"],"fields":{"spec.owner":"group:default/team-b"}}`,
	}
	for name, sel := range sels {
		if got := queryOK(t, s, "tok", `{"selector":`+sel+`}`).refs(); got != both {
			t.Fatalf("with nothing hidden, %s: %s", name, got)
		}
	}
	f.deny = denyRefs("group:default/team-b")
	for name, sel := range sels {
		if got := queryOK(t, s, "tok", `{"selector":`+sel+`}`).refs(); got != "" {
			t.Errorf("a hidden owner selected by %s: %s", name, got)
		}
	}
	// What is not hidden still selects as before.
	if got := queryOK(t, s, "tok", `{"selector":{"kinds":["component"],"names":["checkout","ledger"]}}`).refs(); got != both {
		t.Errorf("unhidden fields: %s", got)
	}
	// The entity picker offers and names them the same way.
	q := url.Values{"kind": {"component"}, "owner": {"group:default/team-b"}, "q": {""}}
	rec := userCall(s, "/_kigumi/cap/picker.v1/pickers/entity?"+q.Encode())
	if rec.Code != 200 || strings.Contains(rec.Body.String(), "checkout") {
		t.Errorf("suggest by a hidden owner: %d %s", rec.Code, rec.Body)
	}
	q = url.Values{"kind": {"component"}, "owner": {"group:default/team-b"}, "value": {"component:default/checkout"}}
	rec = userCall(s, "/_kigumi/cap/picker.v1/pickers/entity/values?"+q.Encode())
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"disabled":"Not offered here"`) {
		t.Errorf("lookup by a hidden owner: %d %s", rec.Code, rec.Body)
	}
}

// A filter that cannot be evaluated for an entity selects nothing of it,
// and the query is answered.
func TestQueryFilterFailsClosed(t *testing.T) {
	s, _ := authzServer(t, searchFixture, "")
	deep := `[1,2,3,4,5,6,7,8,9,10]`
	costly := "{" + deep + ".all(a, " + deep + ".all(b, " + deep + ".all(c, " + deep + ".all(d, " + deep + ".all(e, a+b+c+d+e > 0)))))}"
	for name, filter := range map[string]string{
		"missing field": `entity.spec.nope == 'x'`,
		"type error":    `entity.spec.type + 1 == 2`,
		"not a bool":    `entity.spec.type`,
		"cost":          strings.Trim(costly, "{}"),
	} {
		b, _ := json.Marshal(map[string]any{"selector": map[string]any{"kinds": []string{"component"}, "filter": filter}})
		body := string(b)
		rec := query(s, "tok", body)
		if rec.Code != 200 {
			// A filter that is a bool for the checker may be refused for not being one.
			if name != "not a bool" || errorCode(rec) != "bad_selector" && !strings.Contains(rec.Body.String(), "bool") {
				t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
			}
			continue
		}
		if got := queryOK(t, s, "tok", body).refs(); got != "" {
			t.Errorf("%s selected %s", name, got)
		}
	}
	// One entity that errors does not take the others with it.
	got := queryOK(t, s, "tok", `{"selector":{"kinds":["component"],"filter":"entity.metadata.labels.team == 'a'"}}`).refs()
	if got != "component:default/payments" {
		t.Errorf("only payments has the label team: %s", got)
	}
}

// What shows an entity's page reads a filter as a query does.
func TestSelectionFilter(t *testing.T) {
	s, f := authzServer(t, searchFixture, "")
	alice := f.token("user:default/asmith", false)
	x := s.index()
	checkout := x.get("component:default/checkout")
	byOwner := &entitymatch.Match{Filter: `entity.spec.owner == 'group:default/team-b'`}
	mine := &entitymatch.Match{Filter: `user != null && user.ref == 'user:default/asmith'`}
	ctx := context.Background()
	sel := s.selection(ctx, alice, checkout)
	if !sel.selects(byOwner) || !sel.selects(mine) {
		t.Error("a filter on what the user sees, and on who they are, holds")
	}
	if s.selection(ctx, "", checkout).selects(mine) {
		t.Error("no user, no match")
	}
	f.deny = denyRefs("group:default/team-b")
	if s.selection(ctx, alice, checkout).selects(byOwner) {
		t.Error("the page's selectors read the view, in which the owner is hidden")
	}
	// A page the user may not read is not shown to a filter at all.
	f.deny = denyRefs("component:default/checkout")
	if s.selection(ctx, alice, checkout).selects(&entitymatch.Match{Filter: `true`}) {
		t.Error("an unreadable entity")
	}
	// A selection made without a view cannot apply a filter.
	if (selection{entity: checkout.forMatch(nil)}).selects(&entitymatch.Match{Filter: `true`}) {
		t.Error("no view, no filter")
	}
}

// An extension, a layout and a tone may select by a filter, and a filter
// that does not compile is a problem with them, not a quiet never.
func TestFilterInPageConfig(t *testing.T) {
	ok := extension{Plugin: "argo", ID: "a", Title: "T", Placement: "tab", Module: "/m.js", Tag: "argo-x"}
	ok.Match.Filter = `entity.spec.type == 'service'`
	if msg := ok.problem(); msg != "" {
		t.Errorf("a good filter: %s", msg)
	}
	ok.Match.Filter = `entity.`
	if msg := ok.problem(); !strings.Contains(msg, "filter") {
		t.Errorf("a bad filter: %q", msg)
	}
	cfg := func(where string) error {
		_, err := parseConfig([]byte(`{"entityPage": {` + where + `}}`))
		return err
	}
	for name, where := range map[string]string{
		"layout": `"layouts": [{"name": "a", "match": {"filter": "%s"}, "cards": []}]`,
		"tone":   `"tones": [{"name": "a", "match": {"filter": "%s"}, "tone": "info"}]`,
	} {
		if err := cfg(strings.Replace(where, "%s", "entity.spec.type == 'service'", 1)); err != nil {
			t.Errorf("%s with a good filter: %v", name, err)
		}
		if err := cfg(strings.Replace(where, "%s", "entity.", 1)); err == nil || !strings.Contains(err.Error(), "filter") {
			t.Errorf("%s with a bad filter: %v", name, err)
		}
	}
	// And they are applied, to the user's view.
	s, f := authzServer(t, searchFixture, "")
	alice := f.token("user:default/asmith", false)
	checkout := s.index().get("component:default/checkout")
	layouts := []pageLayout{{Name: "b", Match: entitymatch.Match{Filter: `entity.spec.owner == 'group:default/team-b'`}}, {Name: "rest"}}
	if l := layoutFor(layouts, s.selection(context.Background(), alice, checkout)); l == nil || l.Name != "b" {
		t.Errorf("layout by filter: %+v", l)
	}
	f.deny = denyRefs("group:default/team-b")
	if l := layoutFor(layouts, s.selection(context.Background(), alice, checkout)); l == nil || l.Name != "rest" {
		t.Errorf("layout by a filter on a hidden owner: %+v", l)
	}
	tones := []toneRule{{Name: "t", Match: entitymatch.Match{Filter: `entity.spec.owner == 'group:default/team-b'`}, Tone: "info"}}
	if toneFor(tones, s.selection(context.Background(), alice, checkout)) != nil {
		t.Error("tone by a filter on a hidden owner")
	}
}
