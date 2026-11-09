package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

const pickerFixture = `apiVersion: kigumi/v1
kind: User
metadata: {name: asmith}
spec: {profile: {displayName: Alice Smith, email: alice@corp.example}, memberOf: [team-a]}
---
apiVersion: kigumi/v1
kind: User
metadata: {name: bob}
spec: {profile: {displayName: Bob}, memberOf: [team-a]}
---
apiVersion: kigumi/v1
kind: Group
metadata: {name: team-a, title: Team A}
spec: {type: team, children: []}
---
apiVersion: kigumi/v1
kind: Group
metadata: {name: team-b}
spec: {type: team, children: []}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: payments, tags: [java], labels: {tier: gold}}
spec: {type: service, lifecycle: production, owner: team-a}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: ledger, namespace: finance}
spec: {type: library, lifecycle: experimental, owner: group:default/team-b}
`

func suggest(t *testing.T, s *server, query string) (int, []map[string]string) {
	t.Helper()
	rec := userCall(s, "/_kigumi/cap/picker.v1/pickers/entity"+query)
	var out struct{ Items []map[string]string }
	if rec.Code == 200 {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
	}
	return rec.Code, out.Items
}

func values(items []map[string]string) string {
	var v []string
	for _, it := range items {
		v = append(v, it["value"])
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
				Name     string
				Multiple bool
			}
		}
	}
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil || len(out.Items) != 1 || out.Items[0].ID != "entity" || len(out.Items[0].Params) != 7 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestPickerSuggests(t *testing.T) {
	s, f := authzServer(t, pickerFixture, "")
	f.deny = denyRefs("user:default/bob")
	for query, want := range map[string]string{
		"?q=smith&kind=User":                          "user:default/asmith",
		"?q=corp.example":                             "user:default/asmith",
		"?kind=User,Group":                            "group:default/team-a group:default/team-b user:default/asmith",
		"?kind=component&owner=team-a":                "component:default/payments",
		"?owner=group:default/team-a,team-b":          "component:default/payments component:finance/ledger",
		"?namespace=finance":                          "component:finance/ledger",
		"?type=SERVICE":                               "component:default/payments",
		"?lifecycle=experimental,production&tag=java": "component:default/payments",
		"?label=tier=gold":                            "component:default/payments",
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
		"/entity?limit=0":                       400,
		"/entity?limit=51":                      400,
		"/entity?color=red":                     400,
		"/entity?label=tier":                    400,
		"/entity?owner=a:b:c":                   400,
		"/entity?q=" + strings.Repeat("x", 257): 400,
		"/repos":                                404,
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

func sum(xs []int) int {
	n := 0
	for _, x := range xs {
		n += x
	}
	return n
}
