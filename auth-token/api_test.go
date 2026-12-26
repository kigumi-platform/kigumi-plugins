package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/identity"
)

func listOf(t *testing.T, g *rig, path string, as who) ([]item, bool) {
	t.Helper()
	rec := g.do("GET", path, "", &as, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list %s: %d %s", path, rec.Code, rec.Body)
	}
	var out struct {
		Items  []item `json:"items"`
		Manage bool   `json:"manage"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out.Items, out.Manage
}

func TestCreateAndList(t *testing.T) {
	g := newRig(t)
	tok, id := g.create(alice, `{"name":"  CI deploy ","expiresInDays":7}`)
	if !wellFormed(tok) {
		t.Fatalf("token %q", tok)
	}
	g.now = g.now.Add(time.Hour)
	g.create(alice, `{}`) // no name, default lifetime
	g.create(bob, `{"name":"bob's"}`)

	items, manage := listOf(t, g, "/api/tokens/tokens", alice)
	if manage || len(items) != 2 {
		t.Fatalf("items %+v manage %v", items, manage)
	}
	newest, ci := items[0], items[1]
	if newest.Name != "" || !newest.Expires.Equal(newest.Created.Add(30*24*time.Hour)) || newest.LastUsed != nil || newest.Owner != nil {
		t.Errorf("default token %+v", newest)
	}
	if ci.ID != id || ci.Name != "CI deploy" || ci.Hint != tok[:hintLen] || !ci.Expires.Equal(ci.Created.Add(7*24*time.Hour)) || ci.Ended != nil ||
		ci.CreatedBy == nil || ci.CreatedBy.Sub != "user:default/alice" {
		t.Errorf("named token %+v", ci)
	}

	g.authenticate("Bearer " + tok)
	items, _ = listOf(t, g, "/api/tokens/tokens", alice)
	if items[1].LastUsed == nil || !items[1].LastUsed.Equal(g.now) {
		t.Errorf("last used %v", items[1].LastUsed)
	}

	g.now = g.now.Add(8 * 24 * time.Hour)
	items, _ = listOf(t, g, "/api/tokens/tokens", alice)
	if e := items[1].Ended; e == nil || e.Reason != endExpired || !e.At.Equal(items[1].Expires) || items[0].Ended != nil {
		t.Errorf("ended %+v", items)
	}

	// The token is in the answer only once, and never on disk.
	b, _ := json.Marshal(items)
	if strings.Contains(string(b), tok) {
		t.Error("list shows the token")
	}
}

func TestCreateRefused(t *testing.T) {
	g := newRig(t)
	g.s.applyConfig([]byte(`{"maxLifetimeDays":30,"maxPerUser":1}`))
	for _, tt := range []struct{ body, code string }{
		{`{"expiresInDays":31}`, "bad_request"},
		{`{"expiresInDays":0}`, "bad_request"},
		{`{"name":"` + strings.Repeat("x", 65) + `"}`, "bad_request"},
		{`{"name":"a\u0007b"}`, "bad_request"},
		{`{"scopes":["read"]}`, "bad_request"},
		{`not json`, "bad_request"},
	} {
		if rec := g.do("POST", "/api/tokens/tokens", tt.body, &alice, nil); rec.Code != http.StatusBadRequest || errCode(t, rec) != tt.code {
			t.Errorf("%s: %d %s", tt.body, rec.Code, rec.Body)
		}
	}
	g.create(alice, `{}`)
	if rec := g.do("POST", "/api/tokens/tokens", `{}`, &alice, nil); rec.Code != http.StatusConflict || errCode(t, rec) != "too_many_tokens" {
		t.Errorf("over the limit: %d %s", rec.Code, rec.Body)
	}
	if rec := g.do("POST", "/api/tokens/tokens", `{}`, &alice, map[string]string{"Content-Type": "text/plain"}); rec.Code != http.StatusUnsupportedMediaType {
		t.Errorf("text body: %d", rec.Code)
	}
}

func TestWhoMayManage(t *testing.T) {
	g := newRig(t)
	guest := who{sub: "user:default/guest", guest: true, idp: "auth-guest"}
	viaToken := alice
	viaToken.idp = defaultPluginName
	for name, tt := range map[string]struct {
		as   *who
		code int
	}{
		"nobody":    {nil, http.StatusUnauthorized},
		"guest":     {&guest, http.StatusForbidden},
		"API token": {&viaToken, http.StatusForbidden},
	} {
		for _, req := range [][2]string{{"GET", ""}, {"POST", `{}`}} {
			if rec := g.do(req[0], "/api/tokens/tokens", req[1], tt.as, nil); rec.Code != tt.code {
				t.Errorf("%s %s: %d %s", name, req[0], rec.Code, rec.Body)
			}
		}
	}
	bad := alice
	bad.sub = ""
	if rec := g.do("GET", "/api/tokens/tokens", "", &bad, nil); rec.Code != http.StatusUnauthorized {
		t.Errorf("identity without sub: %d", rec.Code)
	}
	if rec := g.do("GET", "/api/tokens/tokens", "", nil, map[string]string{identity.Header: "junk"}); rec.Code != http.StatusUnauthorized {
		t.Errorf("junk identity: %d", rec.Code)
	}
}

func TestCrossOrigin(t *testing.T) {
	g := newRig(t)
	for name, hdr := range map[string]map[string]string{
		"other site":     {"Sec-Fetch-Site": "cross-site"},
		"same site":      {"Sec-Fetch-Site": "same-site"},
		"foreign origin": {"Origin": "https://evil.example.com", "X-Forwarded-Host": "kigumi.example.com"},
	} {
		if rec := g.do("POST", "/api/tokens/tokens", `{}`, &alice, hdr); rec.Code != http.StatusForbidden || errCode(t, rec) != "cross_origin" {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	for name, hdr := range map[string]map[string]string{
		"same origin":  {"Sec-Fetch-Site": "same-origin"},
		"own origin":   {"Origin": "https://kigumi.example.com", "X-Forwarded-Host": "kigumi.example.com"},
		"no browser":   {},
		"listing only": {"Sec-Fetch-Site": "cross-site"},
	} {
		method, body := "POST", `{}`
		if name == "listing only" {
			method, body = "GET", ""
		}
		if rec := g.do(method, "/api/tokens/tokens", body, &alice, hdr); rec.Code >= 300 {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
}

func TestRevoke(t *testing.T) {
	g := newRig(t)
	tok, id := g.create(alice, `{}`)
	_, bobs := g.create(bob, `{}`)

	if rec := g.do("DELETE", "/api/tokens/tokens/"+bobs, "", &alice, nil); rec.Code != http.StatusNotFound {
		t.Errorf("another user's: %d", rec.Code)
	}
	if rec := g.do("DELETE", "/api/tokens/tokens/"+id, "", &alice, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("own: %d %s", rec.Code, rec.Body)
	}
	if got := g.authenticate("Bearer " + tok); got != "" {
		t.Errorf("revoked token recognised as %q", got)
	}
	if rec := g.do("DELETE", "/api/tokens/tokens/"+id, "", &alice, nil); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "token_ended") {
		t.Errorf("again: %d %s", rec.Code, rec.Body)
	}
	// The revoked token stays listed, ended, with who ended it.
	items, _ := listOf(t, g, "/api/tokens/tokens", alice)
	if len(items) != 1 || items[0].Ended == nil || items[0].Ended.Reason != endRevoked || items[0].Ended.By != "user:default/alice" {
		t.Errorf("revoked token listed as %+v", items)
	}
	if rec := g.do("PUT", "/api/tokens/tokens/"+id, "", &alice, nil); rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "PATCH, DELETE" {
		t.Errorf("PUT: %d %v", rec.Code, rec.Header())
	}

	g.create(alice, `{}`)
	g.create(alice, `{}`)
	if rec := g.do("DELETE", "/api/tokens/tokens?user="+bob.sub, "", &alice, nil); rec.Code != http.StatusForbidden {
		t.Errorf("another user's all: %d", rec.Code)
	}
	if rec := g.do("DELETE", "/api/tokens/tokens", "", &alice, nil); rec.Code != http.StatusBadRequest {
		t.Errorf("no user: %d", rec.Code)
	}
	rec := g.do("DELETE", "/api/tokens/tokens?user="+alice.sub, "", &alice, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"revoked":2`) {
		t.Errorf("own all: %d %s", rec.Code, rec.Body)
	}
}

func TestManage(t *testing.T) {
	g := newRig(t)
	_, alices := g.create(alice, `{}`)
	g.create(bob, `{}`)

	// Without permission.v1 nobody manages.
	if rec := g.do("GET", "/api/tokens/tokens?all=true", "", &alice, nil); rec.Code != http.StatusForbidden {
		t.Errorf("all, no provider: %d", rec.Code)
	}

	g.core.perms = map[string]bool{bob.sub + " auth-token.tokens.manage": true, alice.sub + " auth-token.tokens.create": true}
	g.s.authz.Reset()
	if rec := g.do("GET", "/api/tokens/tokens?all=true", "", &alice, nil); rec.Code != http.StatusForbidden {
		t.Errorf("all, not allowed: %d", rec.Code)
	}
	items, manage := listOf(t, g, "/api/tokens/tokens?all=true", bob)
	if !manage || len(items) != 2 || items[0].Owner == nil {
		t.Errorf("all: %+v %v", items, manage)
	}
	items, _ = listOf(t, g, "/api/tokens/tokens?user="+alice.sub, bob)
	if len(items) != 1 || items[0].Owner.Sub != alice.sub || items[0].Owner.Email != alice.email {
		t.Errorf("alice's: %+v", items)
	}
	if rec := g.do("DELETE", "/api/tokens/tokens/"+alices, "", &bob, nil); rec.Code != http.StatusNoContent {
		t.Errorf("revoke alice's: %d", rec.Code)
	}
	g.create(alice, `{}`)
	if rec := g.do("DELETE", "/api/tokens/tokens?user="+alice.sub, "", &bob, nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"revoked":1`) {
		t.Errorf("revoke all of alice's: %d %s", rec.Code, rec.Body)
	}

	g.core.down = true
	if rec := g.do("GET", "/api/tokens/tokens?all=true", "", &bob, nil); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("provider down: %d", rec.Code)
	}
	if items, manage := listOf(t, g, "/api/tokens/tokens", bob); manage || len(items) != 1 {
		t.Errorf("own list with provider down: %+v %v", items, manage)
	}
}

func TestListRefreshesOwner(t *testing.T) {
	g := newRig(t)
	_, id := g.create(alice, `{}`)
	moved := alice
	moved.name = "Alice Smith"
	listOf(t, g, "/api/tokens/tokens", moved)
	if r, _ := g.s.store.get(t.Context(), id); r.Owner.Name != "Alice Smith" {
		t.Errorf("owner %+v", r.Owner)
	}
}

func TestOwnerActivity(t *testing.T) {
	g := newRig(t)
	g.core.perms = map[string]bool{alice.sub + " " + g.s.managePermission(): true, alice.sub + " " + g.s.createPermission(): true, bob.sub + " " + g.s.createPermission(): true}
	seen := g.now.Add(-24 * time.Hour)
	g.core.active = map[string]time.Time{alice.sub: seen}
	g.create(alice, `{}`)
	g.create(bob, `{}`)
	items, _ := listOf(t, g, "/api/tokens/tokens?all=true", alice)
	for _, it := range items {
		a := it.Owner.Active
		switch it.Owner.Sub {
		case alice.sub:
			if a == nil || a.LastActive == nil || !a.LastActive.Equal(seen) || a.Until == nil || !a.Until.Equal(seen.Add(30*24*time.Hour)) {
				t.Errorf("alice %+v", a)
			}
		case bob.sub:
			if a == nil || a.LastActive != nil {
				t.Errorf("bob, never seen: %+v", a)
			}
		}
	}
	rec := g.do("GET", "/api/tokens/tokens", "", &alice, nil)
	if !strings.Contains(rec.Body.String(), `"activeUntil":"`+seen.Add(30*24*time.Hour).Format(time.RFC3339)) {
		t.Errorf("own list %s", rec.Body)
	}
	if rec := g.do("GET", "/api/tokens/tokens", "", &bob, nil); strings.Contains(rec.Body.String(), "activeUntil") {
		t.Errorf("own list of an unknown user %s", rec.Body)
	}
	g.core.down = true
	g.core.perms = nil
	if items, _ := listOf(t, g, "/api/tokens/tokens", alice); len(items) != 1 {
		t.Errorf("own list with core down: %+v", items)
	}
}

func TestRename(t *testing.T) {
	g := newRig(t)
	tok, id := g.create(alice, `{"name":"ci"}`)
	_, bobs := g.create(bob, `{"name":"bob's"}`)

	rec := g.do("PATCH", "/api/tokens/tokens/"+id, `{"name":"  deploy  "}`, &alice, nil)
	var it item
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &it) != nil || it.Name != "deploy" || it.ID != id {
		t.Fatalf("rename: %d %s", rec.Code, rec.Body)
	}
	if items, _ := listOf(t, g, "/api/tokens/tokens", alice); items[0].Name != "deploy" {
		t.Errorf("listed as %q", items[0].Name)
	}
	if got := g.authenticate("Bearer " + tok); got != alice.sub {
		t.Errorf("renamed token: %q", got)
	}
	if rec := g.do("PATCH", "/api/tokens/tokens/"+id, `{"name":""}`, &alice, nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"name":""`) {
		t.Errorf("clear: %d %s", rec.Code, rec.Body)
	}

	// Someone else's token is not found, for an administrator too.
	g.core.perms = map[string]bool{alice.sub + " auth-token.tokens.manage": true}
	g.s.authz.Reset()
	if rec := g.do("PATCH", "/api/tokens/tokens/"+bobs, `{"name":"x"}`, &alice, nil); rec.Code != http.StatusNotFound {
		t.Errorf("another user's: %d", rec.Code)
	}
	if rec := g.do("PATCH", "/api/tokens/tokens/nope", `{"name":"x"}`, &alice, nil); rec.Code != http.StatusNotFound {
		t.Errorf("unknown: %d", rec.Code)
	}
	for body, code := range map[string]int{
		`{}`: http.StatusBadRequest,
		`{"name":"` + strings.Repeat("x", 65) + `"}`: http.StatusBadRequest,
		`{"name":"a\u0000"}`:                         http.StatusBadRequest,
		`{"name":"x","expiresInDays":9}`:             http.StatusBadRequest,
	} {
		if rec := g.do("PATCH", "/api/tokens/tokens/"+id, body, &alice, nil); rec.Code != code {
			t.Errorf("%s: %d %s", body, rec.Code, rec.Body)
		}
	}
	if rec := g.do("PATCH", "/api/tokens/tokens/"+id, `{"name":"x"}`, &alice, map[string]string{"Content-Type": "text/plain"}); rec.Code != http.StatusUnsupportedMediaType {
		t.Errorf("text body: %d", rec.Code)
	}
	if rec := g.do("PATCH", "/api/tokens/tokens/"+id, `{"name":"x"}`, &alice, map[string]string{"Sec-Fetch-Site": "cross-site"}); rec.Code != http.StatusForbidden {
		t.Errorf("cross-site: %d", rec.Code)
	}
	viaToken := alice
	viaToken.idp = defaultPluginName
	if rec := g.do("PATCH", "/api/tokens/tokens/"+id, `{"name":"x"}`, &viaToken, nil); rec.Code != http.StatusForbidden {
		t.Errorf("as a token: %d", rec.Code)
	}
}

func TestCreatePermission(t *testing.T) {
	g := newRig(t)
	// Without a permission.v1 provider everyone may make tokens.
	if rec := g.do("GET", "/api/tokens/tokens", "", &alice, nil); !strings.Contains(rec.Body.String(), `"create":true`) {
		t.Errorf("no provider: %s", rec.Body)
	}
	g.create(alice, `{}`)

	g.core.perms = map[string]bool{bob.sub + " auth-token.tokens.create": true}
	g.s.authz.Reset()
	if rec := g.do("POST", "/api/tokens/tokens", `{}`, &alice, nil); rec.Code != http.StatusForbidden {
		t.Errorf("not allowed: %d %s", rec.Code, rec.Body)
	}
	if rec := g.do("GET", "/api/tokens/tokens", "", &alice, nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"create":false`) {
		t.Errorf("list, not allowed: %d %s", rec.Code, rec.Body)
	}
	// What alice has already keeps working, and stays hers to revoke.
	if items, _ := listOf(t, g, "/api/tokens/tokens", alice); len(items) != 1 {
		t.Errorf("alice's: %+v", items)
	}
	g.create(bob, `{}`)

	g.core.down = true
	g.s.authz.Reset()
	if rec := g.do("POST", "/api/tokens/tokens", `{}`, &bob, nil); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("provider down: %d", rec.Code)
	}
}

func TestLastFrom(t *testing.T) {
	g := newRig(t)
	tok, _ := g.create(alice, `{}`)
	ask := func(c map[string]any) {
		body, _ := json.Marshal(map[string]any{"method": "GET", "path": "/api/x", "host": "kigumi.example.com",
			"headers": map[string]any{"Authorization": []string{"Bearer " + tok}}, "client": c})
		if rec := g.do("POST", "/_kigumi/cap/auth.v1/authenticate", string(body), nil, nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), alice.sub) {
			t.Fatalf("authenticate: %d %s", rec.Code, rec.Body)
		}
	}
	from := func() *client {
		items, _ := listOf(t, g, "/api/tokens/tokens", alice)
		return items[0].LastFrom
	}
	if f := from(); f != nil {
		t.Errorf("never used: %+v", f)
	}
	ask(map[string]any{"ip": "::ffff:192.0.2.7", "userAgent": "curl/8.5.0\x1b[31m"})
	if f := from(); f == nil || f.IP != "192.0.2.7" || f.UserAgent != "curl/8.5.0[31m" {
		t.Errorf("first use: %+v", f)
	}
	ask(map[string]any{"ip": "2001:db8::1", "userAgent": strings.Repeat("é", 300)})
	if f := from(); f == nil || f.IP != "2001:db8::1" || len([]rune(f.UserAgent)) != maxUserAgentLen {
		t.Errorf("second use: %+v", f)
	}
	// No address, or not one (an older core), keeps what was known.
	ask(nil)
	ask(map[string]any{"ip": "not-an-ip", "userAgent": "x"})
	if f := from(); f == nil || f.IP != "2001:db8::1" {
		t.Errorf("unknown: %+v", f)
	}
}

func TestScopes(t *testing.T) {
	g := newRig(t)
	ro, roID := g.create(alice, `{"name":"dashboards","scopes":["*:read"]}`)
	scoped, scopedID := g.create(alice, `{"scopes":["workflows:write","catalog:read","catalog:read","core:read"]}`)
	full, _ := g.create(alice, `{}`)
	answer := func(tok string) string {
		body, _ := json.Marshal(map[string]any{"method": "GET", "path": "/api/x", "host": "kigumi.example.com",
			"headers": map[string]any{"Authorization": []string{"Bearer " + tok}}})
		return g.do("POST", "/_kigumi/cap/auth.v1/authenticate", string(body), nil, nil).Body.String()
	}
	if a := answer(ro); !strings.Contains(a, `"scopes":["*:read"]`) || !strings.Contains(a, alice.sub) || !strings.Contains(a, `"credential":"`+roID+`"`) {
		t.Errorf("read-only: %s", a)
	}
	if a := answer(scoped); !strings.Contains(a, `"scopes":["catalog:read","core:read","workflows:write"]`) {
		t.Errorf("scoped: %s", a)
	}
	if a := answer(full); strings.Contains(a, "scopes") || strings.Contains(a, "permissions") {
		t.Errorf("full: %s", a)
	}
	items, _ := listOf(t, g, "/api/tokens/tokens", alice)
	for _, it := range items {
		want := map[string]int{roID: 1, scopedID: 3}[it.ID]
		if len(it.Scopes) != want || it.Permissions == nil {
			t.Errorf("listed %+v", it)
		}
	}
	many := `{"scopes":["a`
	for i := range 50 {
		many += fmt.Sprintf(`:read","a%d`, i)
	}
	many += `:read"]}`
	for body, want := range map[string]string{
		`{"scopes":["nope:read"]}`:     "names no plugin",
		`{"scopes":["catalog"]}`:       "then :read or :write",
		`{"scopes":["catalog:admin"]}`: "then :read or :write",
		`{"permissions":["a.b"]}`:      "are not checked",
		many:                           "at most 50",
	} {
		if rec := g.do("POST", "/api/tokens/tokens", body, &alice, nil); rec.Code != 400 || !strings.Contains(rec.Body.String(), want) {
			t.Errorf("%s: %d %s", body, rec.Code, rec.Body)
		}
	}
	if rec := g.do("GET", "/api/tokens/tokens/access", "", &alice, nil); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"permissions":null`) {
		t.Errorf("options without permissions: %d %s", rec.Code, rec.Body)
	}
}

func TestPermissionLimits(t *testing.T) {
	g := newRig(t)
	g.core.perms = map[string]bool{alice.sub + " " + g.s.createPermission(): true, alice.sub + " workflows.view": true, alice.sub + " auth-token.tokens.manage": true}
	rec := g.do("GET", "/api/tokens/tokens/access", "", &alice, nil)
	var opts struct {
		Permissions []grantable `json:"permissions"`
	}
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &opts) != nil {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	got, _ := json.Marshal(opts.Permissions)
	// Held, or for some resources; never plugin.access nor one not held.
	if want := `[{"name":"catalog.entity.read","description":"Read entities","plugin":"catalog","some":true},{"name":"workflows.view","description":"See workflows","plugin":"workflows"}]`; string(got) != want {
		t.Errorf("options %s", got)
	}
	tok, _ := g.create(alice, `{"permissions":["workflows.view","catalog.entity.read"],"scopes":["workflows:read"]}`)
	body, _ := json.Marshal(map[string]any{"method": "GET", "path": "/api/x", "host": "kigumi.example.com",
		"headers": map[string]any{"Authorization": []string{"Bearer " + tok}}})
	if a := g.do("POST", "/_kigumi/cap/auth.v1/authenticate", string(body), nil, nil).Body.String(); !strings.Contains(a, `"permissions":["catalog.entity.read","workflows.view"]`) {
		t.Errorf("answer %s", a)
	}
	for _, p := range []string{"workflows.run", "plugin.access", "auth-token.tokens.manage", "nope.nope"} {
		if rec := g.do("POST", "/api/tokens/tokens", `{"permissions":["`+p+`"]}`, &alice, nil); rec.Code != 400 || !strings.Contains(rec.Body.String(), "you cannot limit") {
			t.Errorf("%s: %d %s", p, rec.Code, rec.Body)
		}
	}
	g.core.down = true
	if rec := g.do("POST", "/api/tokens/tokens", `{"permissions":["workflows.view"]}`, &alice, nil); rec.Code != 503 {
		t.Errorf("down: %d %s", rec.Code, rec.Body)
	}
}

func TestLookup(t *testing.T) {
	g := newRig(t)
	tok, id := g.create(alice, `{"name":"ci"}`)
	bobs, _ := g.create(bob, `{}`)
	look := func(as who, tok string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]string{"token": tok})
		return g.do("POST", "/api/tokens/tokens/lookup", string(body), &as, nil)
	}
	var it item
	if rec := look(alice, " "+tok+"\n"); rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &it) != nil || it.ID != id || it.Owner == nil || it.Owner.Sub != alice.sub {
		t.Fatalf("own: %d %s", rec.Code, rec.Body)
	}
	// Someone else's is not found, unless the caller may manage tokens.
	if rec := look(alice, bobs); rec.Code != http.StatusNotFound {
		t.Errorf("bob's: %d", rec.Code)
	}
	g.core.perms = map[string]bool{alice.sub + " auth-token.tokens.manage": true}
	g.s.authz.Reset()
	if rec := look(alice, bobs); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), bob.sub) {
		t.Errorf("bob's, managing: %d %s", rec.Code, rec.Body)
	}
	if rec := look(alice, badChecksum(tok)); rec.Code != http.StatusBadRequest {
		t.Errorf("bad checksum: %d", rec.Code)
	}
	other, _ := newToken()
	if rec := look(alice, other); rec.Code != http.StatusNotFound {
		t.Errorf("unknown: %d", rec.Code)
	}
	// Ended tokens are found too.
	g.now = g.now.Add(40 * 24 * time.Hour)
	if rec := look(alice, tok); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ended":{`) {
		t.Errorf("expired: %d %s", rec.Code, rec.Body)
	}
	if rec := g.do("POST", "/api/tokens/tokens/lookup", `{"token":"`+tok+`"}`, &alice, map[string]string{"Sec-Fetch-Site": "cross-site"}); rec.Code != http.StatusForbidden {
		t.Errorf("cross-site: %d", rec.Code)
	}
}

func TestRevokeLeaked(t *testing.T) {
	g := newRig(t)
	a, _ := g.create(alice, `{}`)
	b, _ := g.create(bob, `{}`)
	keep, _ := g.create(bob, `{}`)
	other, _ := newToken()
	body, _ := json.Marshal(map[string]any{"tokens": []string{a, b, other, "not a token", a}})
	// Anyone holding the tokens may revoke them: no sign-in, from anywhere.
	rec := g.do("POST", "/api/tokens/revoke", string(body), nil, map[string]string{"Sec-Fetch-Site": "cross-site"})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"revoked":2`) {
		t.Fatalf("revoke: %d %s", rec.Code, rec.Body)
	}
	if g.authenticate("Bearer "+a) != "" || g.authenticate("Bearer "+b) != "" || g.authenticate("Bearer "+keep) != bob.sub {
		t.Error("wrong tokens revoked")
	}
	// A report on tokens already ended says so.
	if rec := g.do("POST", "/api/tokens/revoke", string(body), nil, nil); !strings.Contains(rec.Body.String(), `"revoked":0`) || !strings.Contains(rec.Body.String(), `"alreadyEnded":2`) {
		t.Errorf("again: %s", rec.Body)
	}
	items, _ := listOf(t, g, "/api/tokens/tokens", bob)
	ended := 0
	for _, it := range items {
		if e := it.Ended; e != nil && e.Reason == endLeaked && e.By == "" {
			ended++
		}
	}
	if len(items) != 2 || ended != 1 {
		t.Errorf("leaked token listed as %+v", items)
	}
	many, _ := json.Marshal(map[string]any{"tokens": make([]string, maxLeaked+1)})
	for b, code := range map[string]int{`{"tokens":[]}`: 400, string(many): 400, `{"tokens":"x"}`: 400} {
		if rec := g.do("POST", "/api/tokens/revoke", b, nil, nil); rec.Code != code {
			t.Errorf("%.40s: %d", b, rec.Code)
		}
	}
	if rec := g.do("GET", "/api/tokens/revoke", "", nil, nil); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET: %d", rec.Code)
	}
	if rec := g.do("POST", "/api/tokens/revoke", string(body), nil, map[string]string{"Content-Type": "text/plain"}); rec.Code != http.StatusUnsupportedMediaType {
		t.Errorf("text: %d", rec.Code)
	}
}

func TestListPages(t *testing.T) {
	g := newRig(t)
	g.core.perms = map[string]bool{alice.sub + " auth-token.tokens.manage": true, alice.sub + " auth-token.tokens.create": true, bob.sub + " auth-token.tokens.create": true}
	var ids []string // newest first
	for i := range 5 {
		g.now = g.now.Add(time.Minute)
		_, id := g.create(bob, fmt.Sprintf(`{"name":"deploy %d","expiresInDays":%d}`, i, 1+i*10))
		ids = append([]string{id}, ids...)
	}
	get := func(query string) (items []item, next string, code int) {
		rec := g.do("GET", "/api/tokens/tokens?all=true"+query, "", &alice, nil)
		var out struct {
			Items []item `json:"items"`
			Next  string `json:"next"`
		}
		json.Unmarshal(rec.Body.Bytes(), &out)
		return out.Items, out.Next, rec.Code
	}
	var seen []string
	next := ""
	for range 3 {
		q := "&limit=2"
		if next != "" {
			q += "&cursor=" + next
		}
		items, n, code := get(q)
		if code != 200 {
			t.Fatalf("page: %d", code)
		}
		for _, it := range items {
			seen = append(seen, it.ID)
		}
		if next = n; next == "" {
			break
		}
		// A token made meanwhile does not shift the pages.
		g.create(alice, `{}`)
	}
	if !slices.Equal(seen, ids) || next != "" {
		t.Errorf("pages %v, want %v (next %q)", seen, ids, next)
	}

	if items, _, _ := get("&q=DEPLOY+3"); len(items) != 1 || items[0].Name != "deploy 3" {
		t.Errorf("q: %+v", items)
	}
	g.now = g.now.Add(5 * 24 * time.Hour) // deploy 0 has expired
	if items, _, _ := get("&status=ended"); len(items) != 1 || items[0].Name != "deploy 0" {
		t.Errorf("expired: %+v", items)
	}
	if items, _, _ := get("&status=active&q=deploy"); len(items) != 4 {
		t.Errorf("active: %d", len(items))
	}
	_, first, _ := get("&limit=1")
	// By number: offset skips that many of those that match, and total
	// counts them all.
	total := func(query string) (names []string, n int) {
		rec := g.do("GET", "/api/tokens/tokens?all=true"+query, "", &alice, nil)
		var out struct {
			Items []item `json:"items"`
			Total *int   `json:"total"`
		}
		json.Unmarshal(rec.Body.Bytes(), &out)
		for _, it := range out.Items {
			names = append(names, it.Name)
		}
		if out.Total == nil {
			t.Fatalf("%s: no total", query)
		}
		return names, *out.Total
	}
	if names, n := total("&q=deploy&limit=2&offset=2"); n != 5 || !slices.Equal(names, []string{"deploy 2", "deploy 1"}) {
		t.Errorf("offset 2: %v of %d", names, n)
	}
	if names, n := total("&q=deploy&limit=2&offset=99"); n != 5 || len(names) != 0 {
		t.Errorf("offset past the end: %v of %d", names, n)
	}
	for _, q := range []string{"&limit=0", "&limit=201", "&status=old", "&cursor=bad!", "&cursor=e30", "&q=" + strings.Repeat("x", 65), "&offset=-1", "&offset=x", "&offset=1&cursor=" + first} {
		if _, _, code := get(q); code != http.StatusBadRequest {
			t.Errorf("%s: %d", q, code)
		}
	}
	// One's own list is not paged.
	for range 3 {
		g.create(alice, `{}`)
	}
	if items, _ := listOf(t, g, "/api/tokens/tokens?limit=1", alice); len(items) < 3 {
		t.Errorf("own list paged: %d", len(items))
	}
}

// Making a token, and looking up another user's by its value, need a
// recent sign-in: a stolen session alone is not enough.
func TestRecentSignIn(t *testing.T) {
	g := newRig(t)
	stale := alice
	stale.stale = true
	rec := g.do("POST", "/api/tokens/tokens", `{"expiresInDays":7}`, &stale, nil)
	if rec.Code != http.StatusForbidden || errCode(t, rec) != "recent_sign_in_required" {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	// Everything else goes on: listing, and the user's own token by value.
	tok, _ := g.create(alice, `{"expiresInDays":7}`)
	if rec := g.do("GET", "/api/tokens/tokens", "", &stale, nil); rec.Code != http.StatusOK {
		t.Errorf("list: %d", rec.Code)
	}
	if rec := g.do("POST", "/api/tokens/tokens/lookup", `{"token":"`+tok+`"}`, &stale, nil); rec.Code != http.StatusOK {
		t.Errorf("own lookup: %d %s", rec.Code, rec.Body)
	}
	// An administrator looking up someone else's needs one.
	g.core.perms = map[string]bool{bob.sub + " auth-token.tokens.manage": true}
	g.s.authz.Reset()
	staleBob := bob
	staleBob.stale = true
	rec = g.do("POST", "/api/tokens/tokens/lookup", `{"token":"`+tok+`"}`, &staleBob, nil)
	if rec.Code != http.StatusForbidden || errCode(t, rec) != "recent_sign_in_required" {
		t.Errorf("admin lookup: %d %s", rec.Code, rec.Body)
	}
	if rec := g.do("POST", "/api/tokens/tokens/lookup", `{"token":"`+tok+`"}`, &bob, nil); rec.Code != http.StatusOK {
		t.Errorf("admin lookup, recent: %d %s", rec.Code, rec.Body)
	}
}

// A token stops when unused for maxIdleDays, counted from when it was made
// until it is first used; it ends for good, and ended tokens are listed
// with why until historyDays have passed.
func TestTokenLifecycle(t *testing.T) {
	g := newRig(t)
	if err := g.s.applyConfig([]byte(`{"maxIdleDays":10,"historyDays":20,"maxPerUser":2}`)); err != nil {
		t.Fatal(err)
	}
	used, usedID := g.create(alice, `{"name":"used","expiresInDays":90}`)
	unused, _ := g.create(alice, `{"name":"unused","expiresInDays":90}`)
	short, _ := g.create(bob, `{"name":"short","expiresInDays":5}`)
	items, _ := listOf(t, g, "/api/tokens/tokens", alice)
	if it := items[0]; it.IdleUntil == nil || !it.IdleUntil.Equal(it.Created.Add(10*day)) || it.Ended != nil {
		t.Errorf("idleUntil of a new token: %+v", it)
	}
	if items, _ := listOf(t, g, "/api/tokens/tokens", bob); items[0].IdleUntil != nil {
		t.Error("idleUntil past expiry shown")
	}

	g.now = g.now.Add(9 * day)
	if g.authenticate("Bearer "+used) != alice.sub {
		t.Fatal("token in use refused")
	}
	g.now = g.now.Add(2 * day)
	if g.authenticate("Bearer "+unused) != "" {
		t.Error("unused token still works")
	}
	if g.authenticate("Bearer "+used) != alice.sub {
		t.Error("used token stopped")
	}
	if g.authenticate("Bearer "+short) != "" {
		t.Error("expired token works")
	}
	// An ended token no longer counts towards maxPerUser, and cannot be renamed.
	g.create(alice, `{}`)
	items, _ = listOf(t, g, "/api/tokens/tokens", alice)
	var unusedItem item
	for _, it := range items {
		if it.Name == "unused" {
			unusedItem = it
		}
	}
	if e := unusedItem.Ended; e == nil || e.Reason != endUnused || !e.At.Equal(unusedItem.Created.Add(10*day)) {
		t.Errorf("unused token %+v", unusedItem)
	}
	if rec := g.do("PATCH", "/api/tokens/tokens/"+unusedItem.ID, `{"name":"x"}`, &alice, nil); rec.Code != http.StatusConflict {
		t.Errorf("rename ended: %d", rec.Code)
	}
	if items, _ := listOf(t, g, "/api/tokens/tokens", bob); items[0].Ended == nil || items[0].Ended.Reason != endExpired {
		t.Errorf("expired token %+v", items[0])
	}

	// The sweep ends it for good: raising maxIdleDays does not bring it
	// back.
	if _, err := g.s.store.sweep(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := g.s.applyConfig([]byte(`{"maxIdleDays":0,"historyDays":20,"maxPerUser":2}`)); err != nil {
		t.Fatal(err)
	}
	if g.authenticate("Bearer "+unused) != "" {
		t.Error("unused token came back")
	}

	// Revoked, it forgets where it was used from; historyDays after it
	// ended, it is gone, and a lookup no longer finds it.
	if rec := g.do("DELETE", "/api/tokens/tokens/"+usedID, "", &alice, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("revoke: %d", rec.Code)
	}
	if r, _ := g.s.store.get(t.Context(), usedID); r.LastFrom != (client{}) || r.Ended.IsZero() {
		t.Errorf("revoked record %+v", r)
	}
	g.now = g.now.Add(21 * day)
	g.s.store.sweep(t.Context())
	if _, err := g.s.store.get(t.Context(), usedID); err == nil {
		t.Error("token kept past historyDays")
	}
	if rec := g.do("POST", "/api/tokens/tokens/lookup", `{"token":"`+used+`"}`, &alice, nil); rec.Code != http.StatusNotFound {
		t.Errorf("lookup after history: %d", rec.Code)
	}
}

// A token revoked as leaked ends as leaked, by whoever revoked it, so the
// history tells an incident from routine clean-up.
func TestRevokeAsLeaked(t *testing.T) {
	g := newRig(t)
	_, id := g.create(alice, `{}`)
	if rec := g.do("DELETE", "/api/tokens/tokens/"+id+"?reason=lost", "", &alice, nil); rec.Code != http.StatusBadRequest {
		t.Errorf("unknown reason: %d", rec.Code)
	}
	if rec := g.do("DELETE", "/api/tokens/tokens/"+id+"?reason=leaked", "", &alice, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("revoke: %d %s", rec.Code, rec.Body)
	}
	rec, _ := g.s.store.get(t.Context(), id)
	if e, _ := rec.end(g.now, 0); e.Reason != endLeaked || e.By != alice.sub {
		t.Errorf("ended %+v", e)
	}
}
