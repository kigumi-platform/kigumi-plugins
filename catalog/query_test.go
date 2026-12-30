package main

import (
	"kigumi.sadman.xyz/kigumi/spec/plugintest"

	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	golangjwt "github.com/golang-jwt/jwt/v5"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
)

// searchFixture is a small organization: people, a group tree, a system, an
// environment and components that a search ranks and a selector picks among.
const searchFixture = `apiVersion: kigumi/v1
kind: User
metadata: {name: asmith}
spec: {profile: {displayName: Alice Smith, email: alice@corp.example}, memberOf: [team-a]}
---
apiVersion: kigumi/v1
kind: User
metadata: {name: bob}
spec: {profile: {displayName: Bob Brown}, memberOf: [team-b]}
---
apiVersion: kigumi/v1
kind: Group
metadata: {name: platform, title: Platform}
spec: {type: department}
---
apiVersion: kigumi/v1
kind: Group
metadata: {name: team-a, title: Team A}
spec: {type: team, parent: platform}
---
apiVersion: kigumi/v1
kind: Group
metadata: {name: team-b}
spec: {type: team}
---
apiVersion: kigumi/v1
kind: Environment
metadata: {name: prod-eu}
spec: {owner: team-a, tier: production}
---
apiVersion: kigumi/v1
kind: System
metadata: {name: billing}
spec: {owner: team-a}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: pay}
spec: {type: service, lifecycle: production, owner: team-a}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: payments, title: Payments, description: Card payments, tags: [java], labels: {tier: gold, team: a}}
spec: {type: service, lifecycle: production, owner: team-a, system: billing, environment: prod-eu, region: eu-west}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: checkout, title: Fast Pay Gateway}
spec: {type: website, lifecycle: experimental, owner: team-b}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: ledger, namespace: finance, description: settles payments, labels: {tier: gold}}
spec: {type: library, lifecycle: deprecated, owner: team-b}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: mypay}
spec: {type: service, lifecycle: production, owner: team-a}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: solo}
spec: {type: service, owner: "user:asmith"}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: platform-tool}
spec: {type: service, owner: platform}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: broken}
spec: {type: service, owner: nobody}
`

const queryPath = "/_kigumi/cap/catalog.v1/entities/query"

type queryAnswer struct {
	Items []struct {
		Kind     string
		Metadata struct{ Name, Namespace string }
	}
	NextCursor string
	Complete   bool
}

// refs are the refs of the answer's items, in order, as a space-separated
// string.
func (a queryAnswer) refs() string {
	var out []string
	for _, it := range a.Items {
		out = append(out, fmt.Sprintf("%s:%s/%s", strings.ToLower(it.Kind), it.Metadata.Namespace, it.Metadata.Name))
	}
	return strings.Join(out, " ")
}

// query makes the catalog.v1 queryEntities call for the user whose identity
// is token ("" for a call with none).
func query(s *server, token, body string) *httptest.ResponseRecorder {
	if token == "" {
		return call(s, "POST", queryPath, body, testToken)
	}
	return call(s, "POST", queryPath, body, testToken, userHdr, token)
}

func queryOK(t *testing.T, s *server, token, body string) queryAnswer {
	t.Helper()
	rec := query(s, token, body)
	var a queryAnswer
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &a) != nil {
		t.Fatalf("%s: %d %s", body, rec.Code, rec.Body)
	}
	return a
}

func errorCode(rec *httptest.ResponseRecorder) string {
	var e struct{ Error struct{ Code string } }
	json.Unmarshal(rec.Body.Bytes(), &e)
	return e.Error.Code
}

// Best first: an exact name, a name that starts with the word, a title word
// that does, then any other match; ties by kind, namespace and name.
func TestQueryRanking(t *testing.T) {
	s, _ := authzServer(t, searchFixture, "")
	got := queryOK(t, s, "tok", `{"q":"pay"}`).refs()
	want := "component:default/pay component:default/payments component:default/checkout component:default/mypay component:finance/ledger"
	if got != want {
		t.Errorf("pay:\n got %s\nwant %s", got, want)
	}
	// Letter case does not matter, and a whole ref is an exact match.
	if got := queryOK(t, s, "tok", `{"q":"PAY"}`).refs(); got != want {
		t.Errorf("PAY: %s", got)
	}
	if got := queryOK(t, s, "tok", `{"q":"Component:default/payments"}`).refs(); got != "component:default/payments" {
		t.Errorf("a ref: %s", got)
	}
	// A word of a title is found by what it starts.
	if got := queryOK(t, s, "tok", `{"q":"gate"}`).refs(); got != "component:default/checkout" {
		t.Errorf("gate: %s", got)
	}
	// Without a search the order is the catalog's: by kind, namespace, name.
	a := queryOK(t, s, "tok", `{"selector":{"kinds":["component"],"names":["p*"]}}`).refs()
	if a != "component:default/pay component:default/payments component:default/platform-tool" {
		t.Errorf("no q: %s", a)
	}
}

// The ranks of several words add up, so an entity that is better by all of
// them comes first.
func TestQueryRankingSeveralWords(t *testing.T) {
	s, _ := authzServer(t, searchFixture, "")
	got := queryOK(t, s, "tok", `{"q":"payments pay","selector":{"kinds":["component"]}}`).refs()
	// payments is exact and starts with pay; ledger has both only in its description.
	if got != "component:default/payments component:finance/ledger" {
		t.Errorf("%s", got)
	}
	got = queryOK(t, s, "tok", `{"q":"fast pay"}`).refs()
	if got != "component:default/checkout" {
		t.Errorf("%s", got)
	}
}

// Every word must be found, in any of the fields and in any order.
func TestQueryWords(t *testing.T) {
	s, _ := authzServer(t, searchFixture, "")
	for q, want := range map[string]string{
		"alice corp":        "user:default/asmith",
		"corp alice":        "user:default/asmith",
		"  Alice   SMITH  ": "user:default/asmith",
		"alice zzz":         "",
		"settles payments":  "component:finance/ledger",
		"card payments":     "component:default/payments",
		"corp.example":      "user:default/asmith",
		"team a":            "group:default/team-a group:default/team-b",
	} {
		if got := queryOK(t, s, "tok", `{"q":`+jsonString(q)+`}`).refs(); got != want {
			t.Errorf("%q: got %q, want %q", q, got, want)
		}
	}
	// The list API ranks by the same words, and keeps the catalog's order without any.
	rec := userCall(s, "/_kigumi/cap/catalog.v1/entities?q=pay&kind=component")
	var l listResp
	json.Unmarshal(rec.Body.Bytes(), &l)
	if got := strings.Join(itemRefs(l), " "); got != "component:default/pay component:default/payments component:default/checkout component:default/mypay component:finance/ledger" {
		t.Errorf("list: %s", got)
	}
}

// Pages follow on from each other, in the same order, without a repeat or a
// gap; the last has no cursor and no total is given.
func TestQueryPaging(t *testing.T) {
	s, _ := authzServer(t, searchFixture, "")
	for _, c := range []struct{ name, selector, q string }{
		{"selector", `{"kinds":["component"]}`, ""},
		{"search", `{}`, "a"},
		{"all", `{}`, ""},
	} {
		body := func(limit int, cur string) string {
			b := fmt.Sprintf(`{"selector":%s,"q":%s,"limit":%d`, c.selector, jsonString(c.q), limit)
			if cur != "" {
				b += `,"cursor":` + jsonString(cur)
			}
			return b + "}"
		}
		full := queryOK(t, s, "tok", body(100, "")).refs()
		var got []string
		cur := ""
		for pages := 0; ; pages++ {
			a := queryOK(t, s, "tok", body(3, cur))
			if len(a.Items) > 3 || len(a.Items) == 0 {
				t.Fatalf("%s: page %d has %d items", c.name, pages, len(a.Items))
			}
			got = append(got, a.refs())
			if a.NextCursor == "" {
				break
			}
			if len(a.Items) != 3 {
				t.Errorf("%s: a page of %d has a cursor", c.name, len(a.Items))
			}
			if cur = a.NextCursor; pages > 20 {
				t.Fatalf("%s: never ends", c.name)
			}
		}
		if strings.Join(got, " ") != full {
			t.Errorf("%s:\n paged %s\n  full %s", c.name, strings.Join(got, " "), full)
		}
		if len(got) < 2 {
			t.Errorf("%s: only %d pages", c.name, len(got))
		}
	}
	// A page that is exactly the rest has no cursor.
	a := queryOK(t, s, "tok", `{"selector":{"kinds":["group"]},"limit":3}`)
	if len(a.Items) != 3 || a.NextCursor != "" {
		t.Errorf("exact last page: %d %q", len(a.Items), a.NextCursor)
	}
}

// A cursor belongs to the selector and search it came with.
func TestQueryCursorIsBound(t *testing.T) {
	s, _ := authzServer(t, searchFixture, "")
	a := queryOK(t, s, "tok", `{"selector":{"kinds":["component"]},"q":"pay","limit":1}`)
	if a.NextCursor == "" {
		t.Fatal("no cursor")
	}
	cur := jsonString(a.NextCursor)
	for name, body := range map[string]string{
		"other q":        `{"selector":{"kinds":["component"]},"q":"payments","limit":1,"cursor":` + cur + `}`,
		"no q":           `{"selector":{"kinds":["component"]},"limit":1,"cursor":` + cur + `}`,
		"other selector": `{"selector":{"kinds":["api"]},"q":"pay","limit":1,"cursor":` + cur + `}`,
		"no selector":    `{"q":"pay","limit":1,"cursor":` + cur + `}`,
		"garbage":        `{"q":"pay","cursor":"not-a-cursor"}`,
		"not base64":     `{"q":"pay","cursor":"!!!"}`,
	} {
		if rec := query(s, "tok", body); rec.Code != 400 || errorCode(rec) != "bad_cursor" {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	// The same selector, written another way, is the same search.
	same := `{"selector":{"kinds":["component"]},"limit":1,"q":"  PAY ","cursor":` + cur + `}`
	if rec := query(s, "tok", same); rec.Code != 200 {
		t.Errorf("same search: %d %s", rec.Code, rec.Body)
	}
	// The picker's cursor is bound as well.
	rec := userCall(s, "/_kigumi/cap/picker.v1/pickers/entity?q=pay&kind=component&limit=1")
	var p struct{ NextCursor string }
	json.Unmarshal(rec.Body.Bytes(), &p)
	if p.NextCursor == "" {
		t.Fatalf("picker: %s", rec.Body)
	}
	if rec := userCall(s, "/_kigumi/cap/picker.v1/pickers/entity?q=pay&kind=api&cursor="+p.NextCursor); rec.Code != 400 {
		t.Errorf("picker other selector: %d", rec.Code)
	}
	if rec := userCall(s, "/_kigumi/cap/picker.v1/pickers/entity?q=pay&kind=component&cursor="+p.NextCursor); rec.Code != 200 {
		t.Errorf("picker same: %d", rec.Code)
	}
}

// A cursor survives the catalog being loaded again, as it does every poll,
// even when an entity was added before its place.
func TestQueryCursorSurvivesReload(t *testing.T) {
	s, _ := authzServer(t, searchFixture, "")
	const sel = `{"selector":{"kinds":["component"]},"limit":%d%s}`
	full := strings.Fields(queryOK(t, s, "tok", fmt.Sprintf(sel, 100, "")).refs())
	first := queryOK(t, s, "tok", fmt.Sprintf(sel, 2, ""))
	root := t.TempDir()
	writeFile(t, root, "all.yaml", searchFixture+"---\napiVersion: kigumi/v1\nkind: Component\nmetadata: {name: aaa}\nspec: {type: service, owner: team-a}\n")
	configure(t, s, root, "")
	next := queryOK(t, s, "tok", fmt.Sprintf(sel, 2, `,"cursor":`+jsonString(first.NextCursor)))
	if got, want := next.refs(), strings.Join(full[2:4], " "); got != want {
		t.Errorf("after a reload: %s, want %s", got, want)
	}
}

// Each field of the selector selects through the query.
func TestQuerySelectorFields(t *testing.T) {
	s, _ := authzServer(t, searchFixture, "")
	for selector, want := range map[string]string{
		`{"kinds":["Environment"]}`: "environment:default/prod-eu",
		`{"kinds":["component"],"types":["SERV*"],"lifecycles":["production"]}`: "component:default/mypay component:default/pay component:default/payments",
		`{"tiers":["production"]}`:                                                 "component:default/payments environment:default/prod-eu",
		`{"kinds":["component"],"namespaces":["fin*"]}`:                            "component:finance/ledger",
		`{"names":["pay"]}`:                                                        "component:default/pay",
		`{"tags":["ja*"]}`:                                                         "component:default/payments",
		`{"labels":{"tier":"gold","team":"*"}}`:                                    "component:default/payments",
		`{"labels":{"tier":"gold"}}`:                                               "component:default/payments component:finance/ledger",
		`{"kinds":["component"],"owners":["team-b"]}`:                              "component:default/checkout component:finance/ledger",
		`{"kinds":["component"],"owners":["group:default/team-b","user:asmith"]}`:  "component:default/checkout component:default/solo component:finance/ledger",
		`{"systems":["billing"]}`:                                                  "component:default/payments",
		`{"environments":["prod-eu"]}`:                                             "component:default/payments",
		`{"fields":{"spec.region":"eu-*"}}`:                                        "component:default/payments",
		`{"fields":{"metadata.name":"pay*","spec.type":"service"}}`:                "component:default/pay component:default/payments",
		`{"fields":{"spec.nothing":"*"}}`:                                          "",
		`{"relations":[{"type":"dependsOn","targets":["component:default/pay"]}]}`: "",
		`{"relations":[{"type":"hasMember","targets":["user:default/bob"]}]}`:      "group:default/team-b",
		`{"kinds":["component"],"types":["service"],"not":[{"lifecycles":["production"]},{"names":["so*"]}]}`: "component:default/broken component:default/platform-tool",
		`{"problems":"none","kinds":["component"],"names":["p*","br*"]}`:                                      "component:default/pay component:default/payments component:default/platform-tool",
		`{"problems":"no-errors","kinds":["component"],"names":["br*"]}`:                                      "",
		`{"kinds":["nonesuch"]}`: "",
		`{"kinds":["policy"]}`:   "",
	} {
		if got := queryOK(t, s, "tok", `{"selector":`+selector+`,"limit":100}`).refs(); got != want {
			t.Errorf("%s:\n got %s\nwant %s", selector, got, want)
		}
	}
}

// What the validators say counts as problems, as do the catalog's own.
func TestQueryProblemsAndTierAreKnown(t *testing.T) {
	s, _ := authzServer(t, searchFixture, "")
	// The validators' first pass over the index would replace what the
	// test says they found: wait for it.
	for deadline := time.Now().Add(5 * time.Second); s.validated.Load() == nil; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the validators never ran")
		}
	}
	s.validated.Store(&validated{problems: []Problem{
		{Entity: "component:default/pay", Severity: "warning", Message: "w", Plugin: "v"},
		{Entity: "component:default/mypay", Severity: "error", Message: "e", Plugin: "v"},
	}})
	for selector, want := range map[string]string{
		`{"kinds":["component"],"names":["pay","mypay","broken"],"problems":"none"}`:       "",
		`{"kinds":["component"],"names":["pay","mypay","broken"],"problems":"no-errors"}`:  "component:default/pay",
		`{"kinds":["component"],"names":["pay","mypay"],"not":[{"problems":"none"}]}`:      "component:default/mypay component:default/pay",
		`{"kinds":["component"],"names":["pay","mypay"],"not":[{"problems":"no-errors"}]}`: "component:default/mypay",
		`{"kinds":["component"],"not":[{"tiers":["production"]}],"names":["pay*"]}`:        "component:default/pay",
	} {
		if got := queryOK(t, s, "tok", `{"selector":`+selector+`,"limit":100}`).refs(); got != want {
			t.Errorf("%s:\n got %q\nwant %q", selector, got, want)
		}
	}
}

// me and my-groups are the verified user's, from the catalog: their groups
// are those their User is a member of, and groupDepth widens them.
func TestQueryMeAndMyGroups(t *testing.T) {
	s, f := authzServer(t, searchFixture, "")
	alice, bob := f.token("user:default/asmith", false), f.token("user:default/bob", false)
	for _, c := range []struct{ who, selector, want string }{
		{alice, `{"owners":["me"]}`, "component:default/solo"},
		{bob, `{"owners":["me"]}`, ""},
		{alice, `{"kinds":["component"],"owners":["my-groups"]}`, "component:default/mypay component:default/pay component:default/payments"},
		{alice, `{"kinds":["component"],"owners":["my-groups"],"groupDepth":1}`, "component:default/mypay component:default/pay component:default/payments component:default/platform-tool"},
		{bob, `{"kinds":["component"],"owners":["my-groups"],"groupDepth":3}`, "component:default/checkout component:finance/ledger"},
		{alice, `{"kinds":["group"],"relations":[{"type":"hasMember","targets":["me"]}]}`, "group:default/team-a"},
		{bob, `{"kinds":["group"],"relations":[{"type":"hasMember","targets":["me"]}]}`, "group:default/team-b"},
		{alice, `{"kinds":["component"],"not":[{"owners":["my-groups"]}],"names":["p*"]}`, "component:default/platform-tool"},
		// A user who is not in the catalog is nobody's member.
		{f.token("user:default/ghost", false), `{"owners":["my-groups"]}`, ""},
		{f.token("user:default/ghost", false), `{"owners":["me"]}`, ""},
		// A guest has no identity, nor does a call with no user.
		{f.token("user:default/asmith", true), `{"owners":["me"]}`, ""},
		{"", `{"owners":["me"]}`, ""},
		{"", `{"owners":["my-groups"]}`, ""},
	} {
		if got := queryOK(t, s, c.who, `{"selector":`+c.selector+`,"limit":100}`).refs(); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.selector, got, c.want)
		}
	}
	// The picker takes them from the identity as well, and nowhere else.
	_, items := suggest(t, s, "?kind=component&owner=me", alice)
	if values(items) != "component:default/solo" {
		t.Errorf("picker owner=me: %s", values(items))
	}
	_, items = suggest(t, s, "?kind=group&relation=hasMember:me", bob)
	if values(items) != "group:default/team-b" {
		t.Errorf("picker relation: %s", values(items))
	}
	_, items = suggest(t, s, "?kind=component&owner=my-groups&group-depth=1&q=tool", alice)
	if values(items) != "component:default/platform-tool" {
		t.Errorf("picker groupDepth: %s", values(items))
	}
	for _, q := range []string{"?owner=me&sub=user:default/asmith", "?owner=me&identity=user:default/asmith", "?owner=me&user=user:default/asmith"} {
		if code, _ := suggest(t, s, q, bob); code != 400 {
			t.Errorf("%s: %d", q, code)
		}
	}
	rec := query(s, bob, `{"selector":{"owners":["me"]},"identity":"user:default/asmith"}`)
	if rec.Code != 400 || errorCode(rec) != "bad_request" {
		t.Errorf("identity in the body: %d %s", rec.Code, rec.Body)
	}
}

// An identity that core did not sign, or cannot be checked, is no identity.
func TestQueryIdentityIsVerified(t *testing.T) {
	s, f := authzServer(t, searchFixture, "")
	body := `{"selector":{"owners":["me"]}}`
	for name, tok := range map[string]string{"opaque": "tok.en.sig", "garbage": "x", "forged": forge(t, f, "user:default/asmith")} {
		if rec := query(s, tok, body); rec.Code != 401 || errorCode(rec) != "invalid_identity" {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
		if code, _ := suggest(t, s, "?owner=me", tok); code != 401 {
			t.Errorf("picker %s: %d", name, code)
		}
	}
	// A selector that has no use for it never looks.
	if rec := query(s, "tok.en.sig", `{"selector":{"kinds":["group"]}}`); rec.Code != 200 {
		t.Errorf("no me: %d", rec.Code)
	}
	// Core's keys cannot be had: not a guess, and not 401.
	s2, f2 := authzServer(t, searchFixture, "")
	f2.jwks = map[string]any{"keys": []any{}}
	rec := query(s2, f2.token("user:default/asmith", false), body)
	if rec.Code != 503 || errorCode(rec) != "identity_unavailable" {
		t.Errorf("keys down: %d %s", rec.Code, rec.Body)
	}
}

// What the user may not read is never found, by name, field or cursor, and
// a closed catalog shows nothing.
func TestQueryClosedCatalog(t *testing.T) {
	s, f := authzServer(t, searchFixture, "")
	f.deny = denyRefs("component:default/payments", "user:default/bob", "group:default/team-b")
	for _, body := range []string{
		`{"q":"payments"}`, `{"q":"card"}`, `{"q":"bob brown"}`,
		`{"selector":{"names":["payments"]}}`, `{"selector":{"tags":["java"]}}`, `{"selector":{"fields":{"spec.region":"eu-*"}}}`,
		`{"selector":{"tiers":["production"],"kinds":["component"]}}`, `{"selector":{"kinds":["component"],"lifecycles":["production"]},"limit":1}`,
	} {
		a := queryOK(t, s, "tok", body)
		if strings.Contains(a.refs(), "payments") || strings.Contains(a.refs(), "bob") {
			t.Errorf("%s shows an unreadable entity: %s", body, a.refs())
		}
	}
	// Paging past one never lands on it.
	var all []string
	cur := ""
	for range 20 {
		b := `{"selector":{"kinds":["component"]},"limit":2`
		if cur != "" {
			b += `,"cursor":` + jsonString(cur)
		}
		a := queryOK(t, s, "tok", b+"}")
		all = append(all, a.refs())
		if cur = a.NextCursor; cur == "" {
			break
		}
	}
	if strings.Contains(strings.Join(all, " "), "payments") {
		t.Errorf("paged to an unreadable entity: %v", all)
	}
	// Nothing at all may be read: no entities, and no cursor.
	f.deny = func(map[string]any) bool { return true }
	a := queryOK(t, s, "tok", `{"limit":2}`)
	if len(a.Items) != 0 || a.NextCursor != "" {
		t.Errorf("closed: %v", a)
	}
	// A call with no user is not filtered.
	if a := queryOK(t, s, "", `{"selector":{"names":["payments"]}}`); a.refs() != "component:default/payments" {
		t.Errorf("system call: %s", a.refs())
	}
	// An owner the user may not read is not shown in what they own.
	f.deny = denyRefs("group:default/team-a")
	rec := query(s, "tok", `{"selector":{"names":["payments"]}}`)
	if strings.Contains(rec.Body.String(), "team-a") {
		t.Errorf("redacted entity names an unreadable owner: %s", rec.Body)
	}
}

// Permissions are asked for a page and no more of the matches.
func TestQueryChecksOnlyWhatItShows(t *testing.T) {
	var doc strings.Builder
	for i := range 250 {
		fmt.Fprintf(&doc, "---\napiVersion: kigumi/v1\nkind: Group\nmetadata: {name: g%03d}\nspec: {type: team}\n", i)
	}
	s, f := authzServer(t, doc.String(), "")
	if a := queryOK(t, s, "tok", `{"q":"g","limit":5}`); len(a.Items) != 5 || a.NextCursor == "" {
		t.Fatalf("%v", a)
	}
	if _, chunks := f.stats(); len(chunks) == 0 || sum(chunks) > pickerBatch {
		t.Errorf("checked %v entities for 5", chunks)
	}
	// Entities that may not be read are looked past, in batches, until the page is full.
	f.deny = func(c map[string]any) bool { return !strings.HasSuffix(refOf(c), "7") }
	a := queryOK(t, s, "tok", `{"q":"g","limit":10}`)
	if len(a.Items) != 10 || !strings.HasPrefix(a.refs(), "group:default/g007 group:default/g017") {
		t.Errorf("%s", a.refs())
	}
}

func TestQueryErrors(t *testing.T) {
	s, f := authzServer(t, searchFixture, "")
	for name, c := range map[string]struct {
		body string
		code string
	}{
		"not an object":    {`[]`, "bad_request"},
		"not json":         {`{`, "bad_request"},
		"unknown field":    {`{"query":"a"}`, "bad_request"},
		"two documents":    {`{}{}`, "bad_request"},
		"unknown selector": {`{"selector":{"kind":"user"}}`, "bad_selector"},
		"wrong type":       {`{"selector":{"kinds":"user"}}`, "bad_selector"},
		"bad tier":         {`{"selector":{"tiers":["prod"]}}`, "bad_selector"},
		"bad ref":          {`{"selector":{"owners":["a:b:c"]}}`, "bad_selector"},
		"filter syntax":    {`{"selector":{"filter":"entity."}}`, "bad_selector"},
		"filter unknown":   {`{"selector":{"filter":"nope == 1"}}`, "bad_selector"},
		"filter not bool":  {`{"selector":{"filter":"1 + 1"}}`, "bad_selector"},
		"filter too long":  {`{"selector":{"filter":"` + strings.Repeat("a", 2001) + `"}}`, "bad_selector"},
		"not filter":       {`{"selector":{"not":[{"filter":"entity."}]}}`, "bad_selector"},
		"nested not":       {`{"selector":{"not":[{"not":[{"kinds":["user"]}]}]}}`, "bad_selector"},
		"empty not":        {`{"selector":{"not":[{}]}}`, "bad_selector"},
		"bad field path":   {`{"selector":{"fields":{"status.x":"*"}}}`, "bad_selector"},
		"groupDepth":       {`{"selector":{"groupDepth":9}}`, "bad_selector"},
		"limit 0":          {`{"limit":0}`, "bad_param"},
		"limit 101":        {`{"limit":101}`, "bad_param"},
		"q too long":       {`{"q":"` + strings.Repeat("x", 257) + `"}`, "bad_param"},
		"cursor too long":  {`{"cursor":"` + strings.Repeat("x", 1025) + `"}`, "bad_param"},
	} {
		rec := query(s, "tok", c.body)
		if rec.Code != 400 || errorCode(rec) != c.code {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	if rec := query(s, "tok", `{"selector":{"filter":"entity."}}`); !strings.Contains(rec.Body.String(), "filter") {
		t.Errorf("the message does not name the filter: %s", rec.Body)
	}
	// The message says what is wrong.
	rec := query(s, "tok", `{"selector":{"tiers":["prod"]}}`)
	if !strings.Contains(rec.Body.String(), "tiers") {
		t.Errorf("the message does not say what is wrong: %s", rec.Body)
	}
	if rec := query(s, "tok", `{"limit":100,"selector":null,"q":"","cursor":""}`); rec.Code != 200 {
		t.Errorf("empty values: %d %s", rec.Code, rec.Body)
	}
	if rec := call(s, "POST", queryPath, `{}`, ""); rec.Code != 401 {
		t.Errorf("no plugin token: %d", rec.Code)
	}
	f.status = 503
	if rec := query(s, "tok", `{}`); rec.Code != 503 || errorCode(rec) != "permission_unavailable" {
		t.Errorf("permissions down: %d %s", rec.Code, rec.Body)
	}
	// Not configured yet.
	fresh, _ := newTestServer(t)
	if rec := query(fresh, "tok", `{}`); rec.Code != 503 {
		t.Errorf("not configured: %d", rec.Code)
	}
}

// With no one to ask, nothing is filtered, and complete says what the list's does.
func TestQueryNoPermissionProvider(t *testing.T) {
	s, f := authzServer(t, searchFixture, "")
	f.status = 404
	a := queryOK(t, s, "tok", `{"q":"payments"}`)
	if a.refs() != "component:default/payments component:finance/ledger" || !a.Complete {
		t.Errorf("%v", a)
	}
	f.deny = func(map[string]any) bool { return true }
	// The catalog remembers there is none.
	rec := call(s, "POST", queryPath, `{"q":"payments"}`, testToken, userHdr, "tok", plugintest.NoPermissionProvider, "true")
	var b queryAnswer
	if json.Unmarshal(rec.Body.Bytes(), &b) != nil || len(b.Items) != 2 {
		t.Errorf("filtered without a provider: %d %s", rec.Code, rec.Body)
	}
}

// forge is an identity for sub that was not signed by core's key.
func forge(t *testing.T, f *fakeCore, sub string) string {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tok := golangjwt.NewWithClaims(golangjwt.SigningMethodEdDSA, golangjwt.MapClaims{"iss": "kigumi", "aud": "catalog", "sub": sub, "exp": time.Now().Add(time.Minute).Unix()})
	tok.Header["kid"] = "k1"
	out, err := tok.SignedString(key)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// Entity pages and extensions match me and my-groups for the user looking,
// told by the verified token alone, as the query does.
func TestSelectionViewerIsVerified(t *testing.T) {
	s, f := authzServer(t, searchFixture, "")
	x := s.index()
	solo, pay := x.get("component:default/solo"), x.get("component:default/pay")
	if solo == nil || pay == nil {
		t.Fatal("fixture")
	}
	forged := "h." + base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"user:default/asmith"}`)) + ".s"
	me, mine := entitymatch.Match{Owners: []string{"me"}}, entitymatch.Match{Owners: []string{"my-groups"}}
	for name, c := range map[string]struct {
		token    string
		me, mine bool
	}{
		"signed": {f.token("user:default/asmith", false), true, true},
		"forged": {forged, false, false},
		"guest":  {f.token("user:default/asmith", true), false, false},
		"none":   {"", false, false},
	} {
		if got := s.selection(context.Background(), c.token, solo).selects(&me); got != c.me {
			t.Errorf("%s: me selects solo: %v", name, got)
		}
		if got := s.selection(context.Background(), c.token, pay).selects(&mine); got != c.mine {
			t.Errorf("%s: my-groups selects pay: %v", name, got)
		}
	}
}

// TestQueryWithin: within takes what is inside a ref at any depth, as the
// user sees it: through a subsystem they may not read to a domain they may,
// but never what is inside one they may not read, though the entity's own
// relations are all to entities they may read.
func TestQueryWithin(t *testing.T) {
	s, f := authzServer(t, `apiVersion: kigumi/v1
kind: Domain
metadata: {name: commerce}
---
apiVersion: kigumi/v1
kind: System
metadata: {name: hidden}
spec: {domain: commerce}
---
apiVersion: kigumi/v1
kind: System
metadata: {name: part}
spec: {subsystemOf: hidden}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: svc}
spec: {system: part}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: outside}
`, "")
	const user = "a.b.c"
	for body, want := range map[string]string{
		`{"selector": {"within": ["domain:commerce"]}}`:                                    "component:default/svc system:default/hidden system:default/part",
		`{"selector": {"within": ["system:hidden"]}}`:                                      "component:default/svc system:default/part",
		`{"selector": {"kinds": ["component"], "not": [{"within": ["domain:commerce"]}]}}`: "component:default/outside",
	} {
		if got := queryOK(t, s, user, body).refs(); got != want {
			t.Errorf("%s: %q, want %q", body, got, want)
		}
	}
	f.deny = denyRefs("system:default/hidden")
	for body, want := range map[string]string{
		`{"selector": {"within": ["domain:commerce"]}}`:                                  "component:default/svc system:default/part",
		`{"selector": {"within": ["system:hidden"]}}`:                                    "",
		`{"selector": {"kinds": ["component"], "not": [{"within": ["system:hidden"]}]}}`: "component:default/outside component:default/svc",
	} {
		if got := queryOK(t, s, user, body).refs(); got != want {
			t.Errorf("hidden: %s: %q, want %q", body, got, want)
		}
	}
	// Nor does not on a relation to an entity they may not read.
	if got := queryOK(t, s, user, `{"selector": {"kinds": ["system"], "not": [{"systems": ["hidden"]}]}}`).refs(); got != "system:default/part" {
		t.Errorf("not on a hidden system: %q", got)
	}
	if rec := query(s, user, `{"selector": {"within": ["commerce"]}}`); rec.Code != 400 {
		t.Errorf("within a ref without its kind: %d", rec.Code)
	}
}

// TestAncestorsAPI: listAncestors answers every entity on the hierarchy
// with what it is inside, for no user all of it, for a user only what they
// may read, through what they may not; and says when it is unchanged.
func TestAncestorsAPI(t *testing.T) {
	s, f := authzServer(t, `apiVersion: kigumi/v1
kind: Domain
metadata: {name: commerce}
---
apiVersion: kigumi/v1
kind: System
metadata: {name: hidden}
spec: {domain: commerce}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: svc}
spec: {system: hidden}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: outside}
`, "")
	const path = "/_kigumi/cap/catalog.v1/ancestors"
	get := func(hdr ...string) (string, string, int) {
		t.Helper()
		rec := call(s, "GET", path, "", testToken, hdr...)
		return strings.TrimSpace(rec.Body.String()), rec.Header().Get("ETag"), rec.Code
	}
	all, tag, code := get()
	want := `{"complete":true,"items":[{"ref":"component:default/svc","ancestors":["system:default/hidden","domain:default/commerce"]},{"ref":"domain:default/commerce","ancestors":[]},{"ref":"system:default/hidden","ancestors":["domain:default/commerce"]}]}`
	if code != 200 || all != want || tag == "" {
		t.Errorf("as the plugin: %d %s %q", code, all, tag)
	}
	if _, _, code := get("If-None-Match", tag); code != 304 {
		t.Errorf("unchanged: %d", code)
	}
	f.deny = denyRefs("system:default/hidden")
	got, utag, _ := get(userHdr, "a.b.c")
	want = `{"complete":true,"items":[{"ref":"component:default/svc","ancestors":["domain:default/commerce"]},{"ref":"domain:default/commerce","ancestors":[]}]}`
	if got != want || utag == tag {
		t.Errorf("as the user: %s %q", got, utag)
	}
}

// TestOutlineAPI: listOutline answers every entity of the kinds asked for
// in short, for a user without an owner or an ancestor they may not read.
func TestOutlineAPI(t *testing.T) {
	s, f := authzServer(t, `apiVersion: kigumi/v1
kind: Group
metadata: {name: team}
spec: {type: team}
---
apiVersion: kigumi/v1
kind: System
metadata: {name: billing}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: secret}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: svc, title: The service}
spec: {system: billing, owner: team}
`, "")
	const path = "/_kigumi/cap/catalog.v1/outline"
	get := func(query string, hdr ...string) (string, string, int) {
		t.Helper()
		rec := call(s, "GET", path+query, "", testToken, hdr...)
		return strings.TrimSpace(rec.Body.String()), rec.Header().Get("ETag"), rec.Code
	}
	all, tag, code := get("?kind=component&kind=System")
	want := `{"complete":true,"items":[{"ref":"component:default/secret"},{"ref":"component:default/svc","title":"The service","owner":"group:default/team","ancestors":["system:default/billing"]},{"ref":"system:default/billing"}]}`
	if code != 200 || all != want || tag == "" {
		t.Errorf("as the plugin: %d %s %q", code, all, tag)
	}
	if _, _, code := get("?kind=component&kind=System", "If-None-Match", tag); code != 304 {
		t.Errorf("unchanged: %d", code)
	}
	f.deny = denyRefs("component:default/secret", "group:default/team", "system:default/billing")
	got, _, _ := get("?kind=component&kind=system", userHdr, "a.b.c")
	if want = `{"complete":true,"items":[{"ref":"component:default/svc","title":"The service"}]}`; got != want {
		t.Errorf("as the user: %s", got)
	}
	if got, _, _ := get("?kind=nothing"); got != `{"complete":true,"items":[]}` {
		t.Errorf("a kind that isn't loaded: %s", got)
	}
	for _, q := range []string{"", "?" + strings.Repeat("kind=component&", 51)} {
		if _, _, code := get(q); code != 400 {
			t.Errorf("%q: %d", q, code)
		}
	}
}

// A big outline is kept for those who may read the same, and only for them,
// until the catalog changes.
func TestOutlineKept(t *testing.T) {
	const n = 1500
	s, ticks := newTestServer(t)
	f := newFakeCore(t)
	s.core = f.srv.URL
	root := t.TempDir()
	writeFile(t, root, "all.yaml", decisionsDoc(n, nil))
	configure(t, s, root, "")
	hides := "none"
	f.about = map[string]any{"revision": "r1", "reads": []string{"spec.owner"}}
	f.deny = func(c map[string]any) bool { return strings.Contains(fmt.Sprint(c["resource"]), hides) }
	get := func(who, kind, tag string, code, items, kept int) string {
		t.Helper()
		rec := call(s, "GET", "/_kigumi/cap/catalog.v1/outline?kind="+kind, "", testToken, userHdr, f.token("user:default/"+who, false), "If-None-Match", tag)
		if rec.Code != code || strings.Count(rec.Body.String(), `"ref"`) != items || len(s.index().outlines.kept) != kept {
			t.Errorf("%s, %s: %d with %d, %d kept; want %d with %d, %d kept", who, kind, rec.Code, strings.Count(rec.Body.String(), `"ref"`), len(s.index().outlines.kept), code, items, kept)
		}
		return rec.Header().Get("ETag")
	}
	tag := get("ann", "component", "", 200, n, 1)
	get("bob", "component", tag, 304, 0, 1)
	get("bob", "system", tag, 200, 0, 1) // small: not kept
	hides = "team-1"
	less := get("cat", "component", tag, 200, n*4/5, 2) // ann's is not theirs
	if less == tag {
		t.Error("the same tag for another answer")
	}
	hides = "none"
	writeFile(t, root, "all.yaml", decisionsDoc(n+1, nil))
	ticks.tick()
	get("ann", "component", tag, 200, n+1, 1)
}

// TestFilterWithin: a filter's within reads the hierarchy as the user sees
// it, of the entity and of what it relates to, so a boundary rule can be
// asked: the components whose dependencies are all in their domain.
func TestFilterWithin(t *testing.T) {
	s, f := authzServer(t, `apiVersion: kigumi/v1
kind: Domain
metadata: {name: commerce}
---
apiVersion: kigumi/v1
kind: System
metadata: {name: billing}
spec: {domain: commerce}
---
apiVersion: kigumi/v1
kind: System
metadata: {name: hidden}
spec: {domain: commerce}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: pay}
spec: {system: billing, dependsOn: [ledger]}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: ledger}
spec: {system: hidden}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: crosses}
spec: {system: billing, dependsOn: [elsewhere]}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: elsewhere}
`, "")
	const user = "a.b.c"
	boundary := `{"selector": {"kinds": ["component"], "within": ["domain:commerce"], "filter": "entity.relations.filter(r, r.type == 'dependsOn').all(r, within(r.targetRef, 'domain:commerce'))"}}`
	self := `{"selector": {"kinds": ["component"], "filter": "within(entity, 'domain:commerce')"}}`
	for body, want := range map[string]string{
		boundary: "component:default/ledger component:default/pay",
		self:     "component:default/crosses component:default/ledger component:default/pay",
	} {
		if got := queryOK(t, s, user, body).refs(); got != want {
			t.Errorf("%s: %q, want %q", body, got, want)
		}
	}
	// hidden is not there to the user: the ledger is not, and what is
	// inside it is not inside commerce for them.
	f.deny = denyRefs("system:default/hidden", "component:default/ledger")
	for body, want := range map[string]string{
		self:     "component:default/crosses component:default/pay",
		boundary: "component:default/pay",
	} {
		if got := queryOK(t, s, user, body).refs(); got != want {
			t.Errorf("hidden: %s: %q, want %q", body, got, want)
		}
	}
}
