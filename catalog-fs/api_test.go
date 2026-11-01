package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func apiServer(t *testing.T) *server {
	t.Helper()
	s, _ := newTestServer(t)
	root := t.TempDir()
	writeFile(t, root, "all.yaml", relFixture)
	configure(t, s, root, "")
	return s
}

type listResp struct {
	Items []Entity `json:"items"`
	Total int      `json:"total"`
}

func list(t *testing.T, s *server, query string) listResp {
	t.Helper()
	rec := call(s, "GET", "/_kigumi/cap/catalog.v1/entities"+query, "", testToken)
	if rec.Code != 200 {
		t.Fatalf("%s: %d %s", query, rec.Code, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("content type %q", ct)
	}
	var out listResp
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func itemRefs(l listResp) []string {
	out := []string{}
	for i := range l.Items {
		out = append(out, l.Items[i].Ref())
	}
	return out
}

func TestListShapeAndSort(t *testing.T) {
	s := apiServer(t)
	l := list(t, s, "")
	if l.Total != 11 || len(l.Items) != 11 {
		t.Fatalf("total %d items %d", l.Total, len(l.Items))
	}
	if got := itemRefs(l)[:4]; !reflect.DeepEqual(got, []string{"api:default/pay-api", "api:ext/bank-api", "component:default/ledger", "component:default/payments"}) {
		t.Fatalf("%v", got)
	}
	var raw struct {
		Items []map[string]any `json:"items"`
	}
	json.Unmarshal(call(s, "GET", "/_kigumi/cap/catalog.v1/entities?kind=component&q=payments", "", testToken).Body.Bytes(), &raw)
	e := raw.Items[0]
	for _, k := range []string{"apiVersion", "kind", "metadata", "spec", "relations"} {
		if e[k] == nil {
			t.Errorf("missing %s in %v", k, e)
		}
	}
	if _, leaked := e["Source"]; leaked {
		t.Error("internal fields leaked")
	}
	md := e["metadata"].(map[string]any)
	if md["namespace"] != "default" || md["labels"].(map[string]any)["tier"] != "gold" || md["annotations"] == nil || md["tags"] == nil {
		t.Errorf("%v", md)
	}
	if e["spec"].(map[string]any)["owner"] != "group:default/team-a" {
		t.Errorf("owner not a full ref: %v", e["spec"])
	}
}

func TestListFilters(t *testing.T) {
	s := apiServer(t)
	cases := []struct {
		query string
		want  []string
	}{
		{"?kind=API", []string{"api:default/pay-api", "api:ext/bank-api"}},
		{"?kind=api&namespace=ext", []string{"api:ext/bank-api"}},
		{"?owner=alice", nil}, // short owner means group:default/alice
		{"?owner=user:alice", []string{"component:default/ledger"}},
		{"?owner=team-a&kind=resource", []string{"resource:default/pg"}},
		{"?owner=group:default/team-a&kind=domain", []string{"domain:default/commerce"}},
		{"?label=tier=gold", []string{"component:default/payments"}},
		{"?label=tier=gold&label=env=prod", []string{"component:default/payments"}},
		{"?label=tier=gold&label=env=dev", nil},
		{"?label=tier=gold&label=tier=silver", nil},
		{"?q=SERVICE", []string{"component:default/payments"}},
		{"?kind=user&q=bo", []string{"user:default/bob"}},
		{"?kind=nothing", nil},
	}
	for _, c := range cases {
		l := list(t, s, c.query)
		got := itemRefs(l)
		if len(c.want) == 0 {
			c.want = []string{}
		}
		if !reflect.DeepEqual(got, c.want) || l.Total != len(c.want) {
			t.Errorf("%s: got %v (total %d), want %v", c.query, got, l.Total, c.want)
		}
	}
	// Empty results are [] not null.
	if body := call(s, "GET", "/_kigumi/cap/catalog.v1/entities?kind=nothing", "", testToken).Body.String(); !strings.Contains(body, `"items":[]`) {
		t.Errorf("%s", body)
	}
}

func TestListPagination(t *testing.T) {
	s := apiServer(t)
	all := itemRefs(list(t, s, ""))
	l := list(t, s, "?limit=3&offset=2")
	if l.Total != 11 || !reflect.DeepEqual(itemRefs(l), all[2:5]) {
		t.Fatalf("%v total %d", itemRefs(l), l.Total)
	}
	if l := list(t, s, "?offset=9&limit=5"); len(l.Items) != 2 || l.Total != 11 {
		t.Fatalf("tail: %d", len(l.Items))
	}
	if l := list(t, s, "?offset=50"); len(l.Items) != 0 || l.Total != 11 {
		t.Fatalf("past end: %d", len(l.Items))
	}
	if l := list(t, s, "?limit=1000"); len(l.Items) != 11 {
		t.Fatal("limit 1000")
	}
}

func TestListDefaultLimit(t *testing.T) {
	s, _ := newTestServer(t)
	root := t.TempDir()
	var b strings.Builder
	for i := 0; i < 120; i++ {
		fmt.Fprintf(&b, "---\napiVersion: kigumi/v1\nkind: Group\nmetadata: {name: g%03d}\n", i)
	}
	writeFile(t, root, "g.yaml", b.String())
	configure(t, s, root, "")
	if l := list(t, s, ""); len(l.Items) != 100 || l.Total != 120 {
		t.Fatalf("items %d total %d", len(l.Items), l.Total)
	}
}

func TestListBadQueries(t *testing.T) {
	s := apiServer(t)
	for _, q := range []string{"?limit=0", "?limit=1001", "?limit=x", "?limit=-1", "?offset=-1", "?offset=x", "?label=novalue", "?label==v", "?owner=a%20b", "?owner=widget:x"} {
		rec := call(s, "GET", "/_kigumi/cap/catalog.v1/entities"+q, "", testToken)
		var e struct {
			Error struct{ Code, Message string }
		}
		json.Unmarshal(rec.Body.Bytes(), &e)
		if rec.Code != 400 || e.Error.Code != "invalid_query" || e.Error.Message == "" {
			t.Errorf("%s: %d %s", q, rec.Code, rec.Body)
		}
	}
}

func TestGetEntity(t *testing.T) {
	s := apiServer(t)
	rec := call(s, "GET", "/_kigumi/cap/catalog.v1/entities/Component/default/payments", "", testToken)
	if rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	var e Entity
	json.Unmarshal(rec.Body.Bytes(), &e)
	if e.Kind != "Component" || e.Metadata.Name != "payments" || len(e.Relations) != 6 {
		t.Fatalf("%+v", e)
	}
	for _, p := range []string{"/component/default/nope", "/component/other/payments", "/widget/default/x"} {
		rec := call(s, "GET", "/_kigumi/cap/catalog.v1/entities"+p, "", testToken)
		var body struct{ Error struct{ Code string } }
		json.Unmarshal(rec.Body.Bytes(), &body)
		if rec.Code != http.StatusNotFound || body.Error.Code != "entity_not_found" {
			t.Errorf("%s: %d %s", p, rec.Code, rec.Body)
		}
	}
}

func TestProblemsEndpoint(t *testing.T) {
	s, _ := newTestServer(t)
	root := t.TempDir()
	writeFile(t, root, "x.yaml", "apiVersion: kigumi/v1\nkind: Component\nmetadata: {name: x}\nspec: {owner: ghost}\n---\nkind: Component\n")
	configure(t, s, root, "")
	rec := call(s, "GET", "/_kigumi/cap/catalog.v1/problems", "", testToken)
	var out struct{ Items []Problem }
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil || len(out.Items) != 3 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if out.Items[0].Source != "x.yaml" || out.Items[0].Line != 1 || !strings.Contains(out.Items[0].Message, "group:default/ghost") {
		t.Errorf("%+v", out.Items[0])
	}
	if out.Items[1].Line != 6 || !strings.Contains(out.Items[1].Message, "apiVersion") || !strings.Contains(out.Items[2].Message, "metadata.name") {
		t.Errorf("%+v", out.Items[1])
	}
	// No problems: [] not null.
	s3, _ := newTestServer(t)
	configure(t, s3, t.TempDir(), "")
	if body := call(s3, "GET", "/_kigumi/cap/catalog.v1/problems", "", testToken).Body.String(); !strings.Contains(body, `"items":[]`) {
		t.Errorf("%s", body)
	}
}
