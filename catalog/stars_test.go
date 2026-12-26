package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store/storetest"
)

const starsPath = "/api/catalog/stars"

// starCall makes a call to the stars API as the user whose identity is
// token ("" for none), with the headers hdr after it.
func starCall(s *server, method, path, token string, hdr ...string) *httptest.ResponseRecorder {
	if token != "" {
		hdr = append(hdr, userHdr, token)
	}
	return call(s, method, path, "", testToken, hdr...)
}

// starred is the refs the stars API lists for token, in order.
func starred(t *testing.T, s *server, token string) string {
	t.Helper()
	rec := starCall(s, "GET", starsPath, token)
	var out struct{ Items []struct{ Ref, Href string } }
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		t.Fatalf("list: %d %s", rec.Code, rec.Body)
	}
	var refs []string
	for _, it := range out.Items {
		refs = append(refs, it.Ref)
		if want := "/catalog/" + strings.Replace(it.Ref, ":", "/", 1); it.Href != want {
			t.Errorf("%s: href %q, want %q", it.Ref, it.Href, want)
		}
	}
	return strings.Join(refs, " ")
}

func star(t *testing.T, s *server, token, ref string) int {
	t.Helper()
	kind, rest, _ := strings.Cut(ref, ":")
	return starCall(s, "PUT", starsPath+"/"+kind+"/"+rest, token).Code
}

func unstar(t *testing.T, s *server, token, ref string) int {
	t.Helper()
	kind, rest, _ := strings.Cut(ref, ":")
	return starCall(s, "DELETE", starsPath+"/"+kind+"/"+rest, token).Code
}

// A user stars what they may read, newest first, once each, and unstars it;
// the stars are theirs alone and kept in the data directory.
func TestStars(t *testing.T) {
	s, f := authzServer(t, searchFixture, "")
	alice, bob := f.token("user:default/asmith", false), f.token("user:default/bob", false)
	for _, ref := range []string{"component:default/pay", "group:default/team-a", "component:default/pay"} {
		if code := star(t, s, alice, ref); code != 204 {
			t.Fatalf("star %s: %d", ref, code)
		}
	}
	// A kind as written is the kind ref, and a ref is kept lowercase.
	if code := starCall(s, "PUT", starsPath+"/Component/default/payments", alice).Code; code != 204 {
		t.Fatalf("star by kind as written: %d", code)
	}
	if got := starred(t, s, alice); got != "component:default/payments group:default/team-a component:default/pay" {
		t.Errorf("alice: %q", got)
	}
	if got := starred(t, s, bob); got != "" {
		t.Errorf("bob sees alice's stars: %q", got)
	}
	if code := unstar(t, s, alice, "group:default/team-a"); code != 204 {
		t.Fatalf("unstar: %d", code)
	}
	if code := unstar(t, s, alice, "group:default/team-a"); code != 204 {
		t.Fatalf("unstar again: %d", code)
	}
	if got := starred(t, s, alice); got != "component:default/payments component:default/pay" {
		t.Errorf("after unstar: %q", got)
	}
	// Kept as refs, whether or not the entity is there.
	refs, err := s.stars.list(context.Background(), "user:default/asmith")
	if got := strings.Join(refs, " "); err != nil || got != "component:default/payments component:default/pay" {
		t.Errorf("reopened: %q", got)
	}
}

// Guests, service accounts and calls without a user have no stars and
// cannot star; a change from another site's page is refused.
func TestStarsWho(t *testing.T) {
	s, f := authzServer(t, searchFixture, "")
	alice := f.token("user:default/asmith", false)
	for name, token := range map[string]string{
		"guest":           f.token("user:default/asmith", true),
		"service account": f.token("serviceaccount:default/ci", false),
		"no user":         "",
	} {
		if code := star(t, s, token, "component:default/pay"); code != 403 {
			t.Errorf("%s stars: %d", name, code)
		}
		if code := unstar(t, s, token, "component:default/pay"); code != 403 {
			t.Errorf("%s unstars: %d", name, code)
		}
		if got := starred(t, s, token); got != "" {
			t.Errorf("%s has stars: %q", name, got)
		}
	}
	if code := starCall(s, "GET", starsPath, "not.a.token").Code; code != 401 {
		t.Errorf("an invalid identity: %d", code)
	}
	for _, hdr := range [][]string{{"Sec-Fetch-Site", "cross-site"}, {"Origin", "https://evil.example"}} {
		if rec := starCall(s, "PUT", starsPath+"/component/default/pay", alice, hdr...); rec.Code != 403 || errorCode(rec) != "forbidden" {
			t.Errorf("%v: %d %s", hdr, rec.Code, rec.Body)
		}
		if code := starCall(s, "DELETE", starsPath+"/component/default/pay", alice, hdr...).Code; code != 403 {
			t.Errorf("%v unstar: %d", hdr, code)
		}
	}
	if code := starCall(s, "PUT", starsPath+"/component/default/pay", alice, "Sec-Fetch-Site", "same-origin").Code; code != 204 {
		t.Errorf("same origin: %d", code)
	}
	for method, path := range map[string]string{"POST": starsPath, "GET": starsPath + "/component/default/pay", "PATCH": starsPath + "/component/default/pay"} {
		if code := starCall(s, method, path, alice).Code; code != 405 {
			t.Errorf("%s %s: %d", method, path, code)
		}
	}
	for _, path := range []string{"/api/catalog/other", starsPath + "/component/default", starsPath + "/component//pay", starsPath + "/a/b/c/d"} {
		if code := starCall(s, "PUT", path, alice).Code; code != 404 {
			t.Errorf("PUT %s: %d", path, code)
		}
	}
	if rec := starCall(s, "GET", "/api/catalog/openapi.yml", ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), "operationId: listStars") {
		t.Errorf("openapi.yml: %d", rec.Code)
	}
	// Without a data directory nobody can star, and nobody has any.
	s.stars = nil
	if rec := starCall(s, "PUT", starsPath+"/component/default/pay", alice); rec.Code != 503 || errorCode(rec) != "stars_unavailable" {
		t.Errorf("no store: %d %s", rec.Code, rec.Body)
	}
	if got := starred(t, s, alice); got != "" {
		t.Errorf("no store lists %q", got)
	}
}

// Starring needs read access: an entity the user may not read is not found,
// as one that does not exist, word for word.
func TestStarNeedsRead(t *testing.T) {
	s, f := authzServer(t, searchFixture, "")
	alice := f.token("user:default/asmith", false)
	f.deny = denyRefs("component:default/pay")
	hidden := starCall(s, "PUT", starsPath+"/component/default/pay", alice)
	missing := starCall(s, "PUT", starsPath+"/component/default/nope", alice)
	if hidden.Code != 404 || missing.Code != 404 || errorCode(hidden) != "entity_not_found" {
		t.Fatalf("hidden %d, missing %d", hidden.Code, missing.Code)
	}
	if strings.ReplaceAll(hidden.Body.String(), "pay", "nope") != missing.Body.String() {
		t.Errorf("hidden %s\nmissing %s", hidden.Body, missing.Body)
	}
	if got := starred(t, s, alice); got != "" {
		t.Errorf("starred %q", got)
	}
	f.status = 503
	if rec := starCall(s, "PUT", starsPath+"/component/default/payments", alice); rec.Code != 503 || errorCode(rec) != "permission_unavailable" {
		t.Errorf("permissions down: %d %s", rec.Code, rec.Body)
	}
}

// At most maxStars each, counting those the user cannot see now; unstarring
// still works then.
func TestStarsAtMost(t *testing.T) {
	s, f := authzServer(t, searchFixture, "")
	alice := f.token("user:default/asmith", false)
	for i := range maxStars - 1 {
		if err := s.stars.add(context.Background(), "user:default/asmith", fmt.Sprintf("component:default/gone-%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	if code := star(t, s, alice, "component:default/pay"); code != 204 {
		t.Fatalf("the last one: %d", code)
	}
	rec := starCall(s, "PUT", starsPath+"/component/default/payments", alice)
	if rec.Code != 409 || errorCode(rec) != "too_many_stars" || !strings.Contains(rec.Body.String(), "at most 200") {
		t.Errorf("one more: %d %s", rec.Code, rec.Body)
	}
	if code := star(t, s, alice, "component:default/pay"); code != 204 {
		t.Errorf("one starred already: %d", code)
	}
	if code := unstar(t, s, alice, "component:default/gone-3"); code != 204 {
		t.Fatalf("unstar one that is gone: %d", code)
	}
	if code := star(t, s, alice, "component:default/payments"); code != 204 {
		t.Errorf("after unstarring: %d", code)
	}
	if got := starred(t, s, alice); got != "component:default/payments component:default/pay" {
		t.Errorf("listed %q", got)
	}
}

// A star of an entity the user can no longer read is kept and shown
// nowhere: not in their stars, the picker or a query, which answer as if
// it were never starred. It shows again when access returns.
func TestStarsOfHiddenEntities(t *testing.T) {
	s, f := authzServer(t, searchFixture, "")
	alice := f.token("user:default/asmith", false)
	for _, ref := range []string{"component:default/pay", "component:default/mypay"} {
		if code := star(t, s, alice, ref); code != 204 {
			t.Fatalf("star %s: %d", ref, code)
		}
	}
	f.deny = denyRefs("component:default/pay")
	if got := starred(t, s, alice); got != "component:default/mypay" {
		t.Errorf("stars: %q", got)
	}
	_, items := suggest(t, s, "?kind=component", alice)
	if got := starredValues(items); got != "component:default/mypay" {
		t.Errorf("picker starred: %q", got)
	}
	if slices.Contains(strings.Fields(values(items)), "component:default/pay") {
		t.Errorf("picker shows the hidden one: %s", values(items))
	}
	// The answers are those of a user who starred only what they see,
	// cursor and all, so nothing tells the hidden star is there.
	bob := f.token("user:default/bob", false)
	if code := star(t, s, bob, "component:default/mypay"); code != 204 {
		t.Fatal(code)
	}
	for _, q := range []string{"?kind=component&limit=2", "?kind=component&q=pay&limit=1"} {
		_, a := pick(t, s, q, alice)
		_, b := pick(t, s, q, bob)
		if fmt.Sprint(a) != fmt.Sprint(b) {
			t.Errorf("%s:\nwith a hidden star %v\n           without %v", q, a, b)
		}
	}
	for _, body := range []string{`{"selector":{"kinds":["component"]},"starred":true,"limit":2}`, `{"q":"pay","starred":true,"limit":1}`} {
		if a, b := query(s, alice, body).Body.String(), query(s, bob, body).Body.String(); a != b {
			t.Errorf("%s:\nwith a hidden star %s\n           without %s", body, a, b)
		}
	}
	f.deny = nil
	if got := starred(t, s, alice); got != "component:default/mypay component:default/pay" {
		t.Errorf("access back: %q", got)
	}
}

// starredValues are the values of the items marked starred, in order.
func starredValues(items []map[string]any) string {
	var v []string
	for _, it := range items {
		if it["starred"] == true {
			v = append(v, it["value"].(string))
		}
	}
	return strings.Join(v, " ")
}

// The entity picker lists the user's starred entities first, of those its
// selector takes, marked starred: with nothing typed the first ten, in the
// catalog's order; with text all that match, however they rank. No row
// twice, page after page.
func TestPickerStarredFirst(t *testing.T) {
	s, f := authzServer(t, searchFixture, "")
	alice := f.token("user:default/asmith", false)
	for _, ref := range []string{"user:default/bob", "component:finance/ledger", "group:default/team-b", "component:default/solo"} {
		if code := star(t, s, alice, ref); code != 204 {
			t.Fatalf("star %s: %d", ref, code)
		}
	}
	_, all := suggest(t, s, "?limit=50", alice)
	_, plain := suggest(t, s, "?limit=50", f.token("user:default/bob", false))
	want := "component:default/solo component:finance/ledger group:default/team-b user:default/bob"
	if got := starredValues(all); got != want {
		t.Errorf("starred %q, want %q", got, want)
	}
	if got := values(all[:4]); got != want {
		t.Errorf("first %q", got)
	}
	if len(all) != len(plain) || starredValues(plain) != "" {
		t.Errorf("%d rows, %d without stars; bob's starred %q", len(all), len(plain), starredValues(plain))
	}
	// The selector applies to them as to every row.
	_, items := suggest(t, s, "?kind=component&limit=50", alice)
	if got := starredValues(items); got != "component:default/solo component:finance/ledger" || values(items[:2]) != got {
		t.Errorf("components: %s", values(items))
	}
	// With text, a starred match comes before better ones.
	_, items = suggest(t, s, "?q=pay&limit=50", alice)
	if len(items) < 2 || values(items[:1]) != "component:finance/ledger" || starredValues(items) != "component:finance/ledger" {
		t.Errorf("q=pay: %s", values(items))
	}
	// Page by page, every row once, the starred first.
	var seen []string
	cursor := ""
	for range 20 {
		q := "?kind=component&limit=1"
		if cursor != "" {
			q += "&cursor=" + cursor
		}
		code, a := pick(t, s, q, alice)
		if code != 200 {
			t.Fatalf("page: %d", code)
		}
		seen = append(seen, strings.Fields(values(a.Items))...)
		if cursor = a.NextCursor; cursor == "" {
			break
		}
	}
	_, items = suggest(t, s, "?kind=component&limit=50", alice)
	if strings.Join(seen, " ") != values(items) {
		t.Errorf("paged %v\n  one page %s", seen, values(items))
	}
	// A cursor is for the stars it was made with.
	_, a := pick(t, s, "?kind=component&limit=1", alice)
	if code := unstar(t, s, alice, "component:default/solo"); code != 204 {
		t.Fatal(code)
	}
	if code, _ := pick(t, s, "?kind=component&limit=1&cursor="+a.NextCursor, alice); code != 400 {
		t.Errorf("a cursor of other stars: %d", code)
	}
}

// manyFixture is 14 components, svc-01 to svc-14.
var manyFixture = func() string {
	var b strings.Builder
	for i := 1; i <= 14; i++ {
		fmt.Fprintf(&b, "apiVersion: kigumi/v1\nkind: Component\nmetadata: {name: svc-%02d}\nspec: {type: service}\n---\n", i)
	}
	return b.String()
}()

// svcs are the refs of svc-from to svc-to.
func svcs(from, to int) []string {
	var out []string
	for i := from; i <= to; i++ {
		out = append(out, fmt.Sprintf("component:default/svc-%02d", i))
	}
	return out
}

// With nothing typed, the first ten starred entities the user may read
// lead: one they may not read takes no place. With text, all that match.
func TestPickerStarredFirstTen(t *testing.T) {
	s, f := authzServer(t, manyFixture, "")
	alice := f.token("user:default/asmith", false)
	for _, ref := range svcs(3, 14) {
		if code := star(t, s, alice, ref); code != 204 {
			t.Fatal(code)
		}
	}
	f.deny = denyRefs("component:default/svc-03")
	_, items := suggest(t, s, "?limit=50", alice)
	want := strings.Join(svcs(4, 13), " ")
	if got := starredValues(items); got != want || values(items) != want+" "+strings.Join(append(svcs(1, 2), svcs(14, 14)...), " ") {
		t.Errorf("starred %q\n   rows %q", got, values(items))
	}
	_, items = suggest(t, s, "?q=svc&limit=50", alice)
	want = strings.Join(svcs(4, 14), " ")
	if got := starredValues(items); got != want || values(items) != want+" "+strings.Join(svcs(1, 2), " ") {
		t.Errorf("q=svc: starred %q\n          rows %q", got, values(items))
	}
}

// queryEntities lists the stars first only when asked, marking them; the
// workflows picker asks.
func TestQueryStarred(t *testing.T) {
	s, f := authzServer(t, searchFixture, "")
	alice := f.token("user:default/asmith", false)
	if code := star(t, s, alice, "component:finance/ledger"); code != 204 {
		t.Fatal(code)
	}
	var a struct {
		Items []map[string]any
	}
	rec := query(s, alice, `{"selector":{"kinds":["component"]},"starred":true,"limit":100}`)
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &a) != nil || len(a.Items) < 2 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if md, _ := a.Items[0]["metadata"].(map[string]any); md["name"] != "ledger" || a.Items[0]["starred"] != true {
		t.Errorf("first %v", a.Items[0])
	}
	for _, it := range a.Items[1:] {
		if _, ok := it["starred"]; ok {
			t.Errorf("marked %v", it)
		}
	}
	if got := queryOK(t, s, alice, `{"selector":{"kinds":["component"]},"limit":100}`); strings.HasPrefix(got.refs(), "component:finance/ledger") {
		t.Errorf("not asked: %s", got.refs())
	}
	if strings.Contains(query(s, alice, `{"selector":{"kinds":["component"]}}`).Body.String(), `"starred"`) {
		t.Error("marked when not asked")
	}
}

// The entity page has a Star toggle for a signed-in user, pressed when they
// starred it; others have none.
func TestStarOnEntityPage(t *testing.T) {
	s, f := authzServer(t, searchFixture, "")
	alice := f.token("user:default/asmith", false)
	const button = `data-k-star="/api/catalog/stars/component/default/pay" aria-pressed="false" title="Star: list it first in pickers and under Starred"><svg aria-hidden="true"><use href="/_kigumi/ui/icons.svg#i-star"/></svg><span>Star</span></button>`
	for _, page := range []string{"/catalog/component/default/pay", "/catalog/component/default/pay/relations"} {
		if body := get(s, page, userHdr, alice).Body.String(); !strings.Contains(body, button) || !strings.Contains(body, `src="/catalog/assets/star.js"`) {
			t.Errorf("%s: no Star button:\n%s", page, body)
		}
	}
	if code := star(t, s, alice, "component:default/pay"); code != 204 {
		t.Fatal(code)
	}
	if body := get(s, "/catalog/component/default/pay", userHdr, alice).Body.String(); !strings.Contains(body, `aria-pressed="true" title="Starred: click to unstar">`) || !strings.Contains(body, "<span>Starred</span>") {
		t.Errorf("not pressed:\n%s", body)
	}
	for name, token := range map[string]string{"guest": f.token("user:default/asmith", true), "no user": ""} {
		if body := get(s, "/catalog/component/default/pay", userHdr, token).Body.String(); strings.Contains(body, "data-k-star") {
			t.Errorf("%s has a Star button", name)
		}
	}
	rec := get(s, "/catalog/assets/star.js", userHdr, alice)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `button[data-k-star]`) {
		t.Errorf("star.js: %d", rec.Code)
	}
}

// The entity list's Starred filter lists the user's starred entities that
// they may read, counted as the other filters are, and is kept by the
// search and the pages.
func TestListStarredFilter(t *testing.T) {
	s, f := authzServer(t, searchFixture, "")
	alice := f.token("user:default/asmith", false)
	for _, ref := range []string{"component:default/pay", "component:finance/ledger", "group:default/team-b"} {
		if code := star(t, s, alice, ref); code != 204 {
			t.Fatal(code)
		}
	}
	f.deny = denyRefs("component:finance/ledger")
	body := get(s, "/catalog/", userHdr, alice).Body.String()
	if !strings.Contains(body, `<select name="starred">`) || !strings.Contains(body, `<option value="true">Starred (2)</option>`) {
		t.Errorf("no Starred filter:\n%s", body)
	}
	body = get(s, "/catalog/?starred=1&q=pay", userHdr, alice).Body.String()
	if !strings.Contains(body, `href="/catalog/component/default/pay"`) || strings.Contains(body, `href="/catalog/component/default/payments"`) ||
		strings.Contains(body, "ledger") || !strings.Contains(body, `<option value="true" selected>Starred (2)</option>`) {
		t.Errorf("starred=1&q=pay:\n%s", body)
	}
	if !strings.Contains(body, `<input type="hidden" name="starred" value="true">`) {
		t.Error("the search does not keep the filter")
	}
	body = get(s, "/catalog/?kind=component", userHdr, alice).Body.String()
	if !strings.Contains(body, `<option value="true">Starred (1)</option>`) {
		t.Errorf("narrowed by kind:\n%s", body)
	}
	if strings.Contains(get(s, "/catalog/", userHdr, f.token("user:default/bob", false)).Body.String(), `name="starred"`) {
		t.Error("bob, with no stars, has the filter")
	}
}

// An entity page's related entities and origin are <kigumi-entity-ref>s of
// this catalog's entity picker, which preview them; one not in the catalog
// is plain text.
func TestEntityRefsPreviewed(t *testing.T) {
	s, f := authzServer(t, searchFixture+`---
apiVersion: kigumi/v1
kind: Component
metadata: {name: made, annotations: {kigumi/created-by: "user:default/bob"}}
spec: {type: service, owner: team-a, dependsOn: [component:default/ghost]}
`, "")
	s.name = "cat2"
	body := get(s, "/catalog/component/default/made", userHdr, f.token("user:default/asmith", false)).Body.String()
	for _, want := range []string{
		`<kigumi-entity-ref ref="group:default/team-a" source="cat2/entity"><a href="/catalog/group/default/team-a">group:default/team-a</a></kigumi-entity-ref>`,
		`<dt>Created by</dt><dd><kigumi-entity-ref ref="user:default/bob" source="cat2/entity"><a href="/catalog/user/default/bob">Bob Brown</a></kigumi-entity-ref>`,
		`<td>component:default/ghost <span class="k-muted">(not in catalog)</span>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("no %s in\n%s", want, body)
		}
	}
}

// A signed-in person's own User page links their Settings, which the shell
// fills in; other pages, and guests, have no link.
func TestSettingsOnOwnPage(t *testing.T) {
	s, f := authzServer(t, searchFixture, "")
	const link = `<a class="entity-settings" data-k-settings hidden>`
	if body := get(s, "/catalog/user/default/asmith", userHdr, f.token("user:default/asmith", false)).Body.String(); !strings.Contains(body, link) {
		t.Errorf("own page has no Settings link:\n%s", body)
	}
	for name, page := range map[string][2]string{
		"another's":   {"/catalog/user/default/asmith", f.token("user:default/bob", false)},
		"a component": {"/catalog/component/default/pay", f.token("user:default/asmith", false)},
		"a guest":     {"/catalog/user/default/asmith", f.token("user:default/asmith", true)},
	} {
		if body := get(s, page[0], userHdr, page[1]).Body.String(); strings.Contains(body, "data-k-settings") {
			t.Errorf("%s page has a Settings link", name)
		}
	}
}

// Without its database the catalog goes on, without the stars.
func TestStarsStoreDown(t *testing.T) {
	s, f := authzServer(t, searchFixture, "")
	alice := f.token("user:default/asmith", false)
	star(t, s, alice, "component:default/pay")
	db, err := store.Open(context.Background(), store.Options{URL: "postgres://127.0.0.1:1/none", Migrations: migrations})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s.stars = &starStore{db}
	for method, path := range map[string]string{"GET": starsPath, "PUT": starsPath + "/component/default/pay", "DELETE": starsPath + "/component/default/pay"} {
		if rec := starCall(s, method, path, alice); rec.Code != 503 || errorCode(rec) != "store_unavailable" {
			t.Errorf("%s: %d %s", method, rec.Code, rec.Body)
		}
	}
	for _, path := range []string{"/catalog/", "/catalog/component/default/pay"} {
		if rec := starCall(s, "GET", path, alice); rec.Code != 200 || strings.Contains(rec.Body.String(), "data-k-star=") {
			t.Errorf("%s: %d, or it offers a star", path, rec.Code)
		}
	}
	if rec := call(s, "GET", "/_kigumi/health", "", testToken); rec.Code != 200 || !strings.Contains(rec.Body.String(), "StoreReady") {
		t.Errorf("health: %d %s", rec.Code, rec.Body)
	}
}

func TestStarStore(t *testing.T) {
	storetest.Run(t, migrations, func(t *testing.T, e *storetest.Env) {
		ctx, st := context.Background(), &starStore{e.Open(t)}
		for _, r := range []string{"a:x/1", "a:x/2", "a:x/1"} {
			if err := st.add(ctx, "user:default/a", r); err != nil {
				t.Fatal(err)
			}
		}
		if got, err := st.list(ctx, "user:default/a"); err != nil || strings.Join(got, " ") != "a:x/2 a:x/1" {
			t.Errorf("%v %v", got, err)
		}
		if err := st.remove(ctx, "user:default/a", "a:x/2"); err != nil {
			t.Fatal(err)
		}
		for i := range maxStars - 1 {
			st.add(ctx, "user:default/a", fmt.Sprintf("b:x/%d", i))
		}
		if err := st.add(ctx, "user:default/a", "c:x/1"); !errors.Is(err, errTooManyStars) {
			t.Error(err)
		}
		if got, _ := st.list(ctx, "user:default/b"); len(got) != 0 {
			t.Errorf("b has a's: %v", got)
		}
	})
}
