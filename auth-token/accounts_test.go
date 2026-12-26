package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

const botSub = "serviceaccount:default/deploy-bot"

var (
	bot   = account{Sub: botSub, Name: "Deploy bot", Owner: "group:default/dev", Groups: []string{"group:default/deployers"}}
	carol = who{sub: "user:default/carol", name: "Carol", groups: []string{"group:default/dev"}, idp: "auth-basic"}
)

// accountRig is a rig whose catalog holds deploy-bot, owned by dev, which
// alice and carol are in and bob is not.
func accountRig(t *testing.T) *rig {
	t.Helper()
	g := newRig(t)
	g.core.accounts = map[string]account{botSub: bot}
	return g
}

// accountsOf answers the accounts w may act for, and whether w may make
// their tokens.
func accountsOf(t *testing.T, g *rig, w who) ([]string, bool) {
	t.Helper()
	rec := g.do("GET", "/api/tokens/tokens/accounts", "", &w, nil)
	var out struct {
		Items  []accountItem `json:"items"`
		Create bool          `json:"create"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		t.Fatalf("accounts: %d %s", rec.Code, rec.Body)
	}
	var subs []string
	for _, a := range out.Items {
		subs = append(subs, a.Sub)
	}
	return subs, out.Create
}

// accountTokens lists deploy-bot's tokens as w, answering the status too.
func accountTokens(t *testing.T, g *rig, w who) (*httptest.ResponseRecorder, []item) {
	t.Helper()
	rec := g.do("GET", "/api/tokens/tokens?account="+url.QueryEscape(botSub), "", &w, nil)
	var out struct {
		Items   []item      `json:"items"`
		Account accountItem `json:"account"`
	}
	json.Unmarshal(rec.Body.Bytes(), &out)
	return rec, out.Items
}

// The members of the group that owns a service account make its tokens,
// which act as the account, not as them.
func TestServiceAccountTokens(t *testing.T) {
	g := accountRig(t)
	if subs, create := accountsOf(t, g, alice); !slices.Equal(subs, []string{botSub}) || !create {
		t.Errorf("alice's accounts %v %v", subs, create)
	}
	if subs, _ := accountsOf(t, g, bob); len(subs) != 0 {
		t.Errorf("bob's accounts %v", subs)
	}
	tok, id := g.create(alice, `{"name":"ci deploy","account":"`+botSub+`"}`)

	// The token acts as the account, which core reads itself: not delegated.
	body, _ := json.Marshal(map[string]any{"method": "GET", "path": "/api/x", "host": "kigumi.example.com",
		"headers": map[string]any{"Authorization": []string{"Bearer " + tok}}})
	rec := g.do("POST", "/_kigumi/cap/auth.v1/authenticate", string(body), nil, nil)
	var auth struct {
		Identity map[string]any `json:"identity"`
	}
	if json.Unmarshal(rec.Body.Bytes(), &auth) != nil || auth.Identity["sub"] != botSub || auth.Identity["delegated"] != nil || auth.Identity["credential"] != id {
		t.Errorf("authenticate %s", rec.Body)
	}

	// Members see its tokens, with who made them; it is not alice's own.
	res, items := accountTokens(t, g, carol)
	if res.Code != 200 || len(items) != 1 || items[0].Owner == nil || items[0].Owner.Sub != botSub || items[0].Owner.Name != "Deploy bot" ||
		items[0].CreatedBy == nil || items[0].CreatedBy.Sub != alice.sub {
		t.Fatalf("carol's view %d %s", res.Code, res.Body)
	}
	if rec := g.do("GET", "/api/tokens/tokens", "", &alice, nil); strings.Contains(rec.Body.String(), id) {
		t.Errorf("alice's own list has the account's token: %s", rec.Body)
	}

	// Others do not find it.
	if res, _ := accountTokens(t, g, bob); res.Code != 404 {
		t.Errorf("bob lists: %d", res.Code)
	}
	if rec := g.do("POST", "/api/tokens/tokens", `{"account":"`+botSub+`"}`, &bob, nil); rec.Code != 404 {
		t.Errorf("bob creates: %d %s", rec.Code, rec.Body)
	}
	if rec := g.do("PATCH", "/api/tokens/tokens/"+id, `{"name":"x"}`, &bob, nil); rec.Code != 404 {
		t.Errorf("bob renames: %d", rec.Code)
	}
	if rec := g.do("DELETE", "/api/tokens/tokens/"+id, "", &bob, nil); rec.Code != 404 {
		t.Errorf("bob revokes: %d", rec.Code)
	}
	if rec := g.do("POST", "/api/tokens/tokens/lookup", `{"token":"`+tok+`"}`, &bob, nil); rec.Code != 404 {
		t.Errorf("bob looks up: %d", rec.Code)
	}

	// Another member renames, finds and revokes it.
	if rec := g.do("PATCH", "/api/tokens/tokens/"+id, `{"name":"deploy"}`, &carol, nil); rec.Code != 200 {
		t.Errorf("carol renames: %d %s", rec.Code, rec.Body)
	}
	if rec := g.do("POST", "/api/tokens/tokens/lookup", `{"token":"`+tok+`"}`, &carol, nil); rec.Code != 200 || !strings.Contains(rec.Body.String(), botSub) {
		t.Errorf("carol looks up: %d %s", rec.Code, rec.Body)
	}
	if rec := g.do("DELETE", "/api/tokens/tokens/"+id, "", &carol, nil); rec.Code != 204 {
		t.Errorf("carol revokes: %d %s", rec.Code, rec.Body)
	}
	if _, items := accountTokens(t, g, alice); len(items) != 1 || items[0].Ended == nil || items[0].Ended.By != carol.sub {
		t.Errorf("after revoke %+v", items)
	}
	if g.authenticate("Bearer "+tok) != "" {
		t.Error("revoked token works")
	}

	// Revoking all of the account's tokens, as when a pipeline is retired.
	g.create(alice, `{"account":"`+botSub+`"}`)
	if rec := g.do("DELETE", "/api/tokens/tokens?user="+url.QueryEscape(botSub), "", &carol, nil); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"revoked":1`) {
		t.Errorf("revoke all: %d %s", rec.Code, rec.Body)
	}
	if rec := g.do("DELETE", "/api/tokens/tokens?user="+url.QueryEscape(botSub), "", &bob, nil); rec.Code != 403 {
		t.Errorf("bob revokes all: %d", rec.Code)
	}
}

// Making a service account's token needs the permission and a recent
// sign-in; revoking needs neither, only membership. Those who manage
// tokens may act for any account, gone ones too.
func TestServiceAccountPermissions(t *testing.T) {
	g := accountRig(t)
	g.core.perms = map[string]bool{}
	if _, create := accountsOf(t, g, alice); create {
		t.Error("alice may create without the permission")
	}
	if rec := g.do("POST", "/api/tokens/tokens", `{"account":"`+botSub+`"}`, &alice, nil); rec.Code != 403 || errCode(t, rec) != "forbidden" {
		t.Errorf("create without the permission: %d %s", rec.Code, rec.Body)
	}
	g.core.perms[alice.sub+" auth-token.service-account-tokens.create"] = true
	g.s.authz.Reset()
	stale := alice
	stale.stale = true
	if rec := g.do("POST", "/api/tokens/tokens", `{"account":"`+botSub+`"}`, &stale, nil); rec.Code != 403 || errCode(t, rec) != "recent_sign_in_required" {
		t.Errorf("create, not recent: %d %s", rec.Code, rec.Body)
	}
	_, id := g.create(alice, `{"account":"`+botSub+`"}`)
	// carol may not make tokens, but may revoke her group's.
	if rec := g.do("DELETE", "/api/tokens/tokens/"+id, "", &carol, nil); rec.Code != 204 {
		t.Errorf("carol revokes: %d %s", rec.Code, rec.Body)
	}

	// An administrator acts for any account, but the accounts page lists
	// only their own groups': there may be hundreds. They find others' on
	// the page of every user's tokens.
	g.core.perms[bob.sub+" auth-token.tokens.manage"] = true
	g.s.authz.Reset()
	if subs, create := accountsOf(t, g, bob); len(subs) != 0 || !create {
		t.Errorf("admin's accounts %v %v", subs, create)
	}
	_, id = g.create(bob, `{"account":"`+botSub+`"}`)
	for q, want := range map[string]bool{"?all=true&kind=serviceaccount": true, "?all=true&kind=user": false, "?user=" + url.QueryEscape(botSub): true} {
		if rec := g.do("GET", "/api/tokens/tokens"+q, "", &bob, nil); rec.Code != 200 || strings.Contains(rec.Body.String(), id) != want {
			t.Errorf("admin lists %s: %d %s", q, rec.Code, rec.Body)
		}
	}
	if rec := g.do("GET", "/api/tokens/tokens?all=true&kind=bot", "", &bob, nil); rec.Code != 400 {
		t.Errorf("bad kind: %d", rec.Code)
	}
	// Once the account is gone, its members no longer find it; an
	// administrator still revokes its tokens.
	g.core.mu.Lock()
	delete(g.core.accounts, botSub)
	g.core.mu.Unlock()
	if res, _ := accountTokens(t, g, alice); res.Code != 404 {
		t.Errorf("gone account: %d", res.Code)
	}
	if rec := g.do("DELETE", "/api/tokens/tokens/"+id, "", &alice, nil); rec.Code != 404 {
		t.Errorf("member revokes a gone account's: %d", rec.Code)
	}
	if rec := g.do("DELETE", "/api/tokens/tokens/"+id, "", &bob, nil); rec.Code != 204 {
		t.Errorf("admin revokes a gone account's: %d %s", rec.Code, rec.Body)
	}
}

// A service account's token is limited to what the account holds, not
// what its maker does.
func TestServiceAccountAccess(t *testing.T) {
	g := accountRig(t)
	g.core.perms = map[string]bool{
		alice.sub + " auth-token.service-account-tokens.create": true,
		alice.sub + " workflows.view":                           true,
		botSub + " workflows.run":                               true,
	}
	rec := g.do("GET", "/api/tokens/tokens/access?account="+url.QueryEscape(botSub), "", &alice, nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"workflows.run"`) || strings.Contains(rec.Body.String(), `"workflows.view"`) {
		t.Errorf("access: %d %s", rec.Code, rec.Body)
	}
	if rec := g.do("POST", "/api/tokens/tokens", `{"account":"`+botSub+`","permissions":["workflows.view"]}`, &alice, nil); rec.Code != 400 {
		t.Errorf("maker's permission: %d %s", rec.Code, rec.Body)
	}
	g.create(alice, `{"account":"`+botSub+`","permissions":["workflows.run"]}`)
	if rec := g.do("GET", "/api/tokens/tokens/access?account="+url.QueryEscape(botSub), "", &bob, nil); rec.Code != 404 {
		t.Errorf("bob's access: %d", rec.Code)
	}
	if rec := g.do("GET", "/api/tokens/tokens/access?account=user:default/alice", "", &alice, nil); rec.Code != 400 {
		t.Errorf("not an account: %d", rec.Code)
	}
}

// Without a catalog there are no service accounts to act for.
func TestServiceAccountsWithoutCatalog(t *testing.T) {
	g := newRig(t)
	if subs, _ := accountsOf(t, g, alice); len(subs) != 0 {
		t.Errorf("accounts %v", subs)
	}
	if rec := g.do("POST", "/api/tokens/tokens", `{"account":"`+botSub+`"}`, &alice, nil); rec.Code != 404 {
		t.Errorf("create: %d %s", rec.Code, rec.Body)
	}
}

// A service account gone from the catalog for an hour has its tokens end,
// so lists say they no longer work and an account made later under the
// same name never brings them back. A brief absence ends nothing.
func TestServiceAccountRemoved(t *testing.T) {
	g := accountRig(t)
	tok, id := g.create(alice, `{"account":"`+botSub+`"}`)
	set := func(f func()) { g.core.mu.Lock(); f(); g.core.mu.Unlock() }
	ended := func() string {
		rec, _ := g.s.store.get(t.Context(), id)
		e, _ := rec.end(g.now, 0)
		return e.Reason
	}
	missing := map[string]time.Time{}
	check := func() { g.s.checkAccounts(t.Context(), missing) }

	// Back within the hour: nothing ends, and the clock starts again.
	set(func() { delete(g.core.accounts, botSub) })
	check()
	g.now = g.now.Add(50 * time.Minute)
	set(func() { g.core.accounts[botSub] = bot })
	check()
	set(func() { delete(g.core.accounts, botSub) })
	g.now = g.now.Add(20 * time.Minute)
	check()
	if r := ended(); r != "" {
		t.Fatalf("ended after a brief absence: %q", r)
	}
	// Core not answering counts for nothing either way.
	set(func() { g.core.down = true })
	g.now = g.now.Add(2 * time.Hour)
	check()
	if r := ended(); r != "" {
		t.Fatalf("ended while core was down: %q", r)
	}
	set(func() { g.core.down = false })
	check()
	if r := ended(); r != endRemoved {
		t.Fatalf("not ended after an hour: %q", r)
	}
	set(func() { g.core.accounts[botSub] = bot })
	if g.authenticate("Bearer "+tok) != "" {
		t.Error("a removed account's token works again")
	}
}

// The Tokens card on ServiceAccount entities has something for those who
// may see the account's tokens: its owning group's members and those who
// manage tokens.
func TestAccountCard(t *testing.T) {
	g := accountRig(t)
	if rec := g.do("GET", "/_kigumi/cap/catalog-entity-ui.v1/extensions", "", nil, nil); rec.Code != 200 ||
		!strings.Contains(rec.Body.String(), `"kinds":["serviceaccount","user"]`) || !strings.Contains(rec.Body.String(), accountCardModule) {
		t.Errorf("extensions: %d %s", rec.Code, rec.Body)
	}
	if rec := g.do("GET", "/tokens"+accountCardModule, "", nil, nil); rec.Code != 200 || !strings.Contains(rec.Body.String(), "auth-token-account") {
		t.Errorf("module: %d", rec.Code)
	}
	present := func(w *who, entity string) string {
		t.Helper()
		rec := g.do("GET", "/_kigumi/cap/catalog-entity-ui.v1/presence?entity="+url.QueryEscape(entity), "", w, nil)
		if rec.Code != 200 {
			return fmt.Sprint(rec.Code)
		}
		return fmt.Sprint(strings.Contains(rec.Body.String(), `"present":true`))
	}
	g.core.perms = map[string]bool{bob.sub + " auth-token.tokens.manage": true}
	carolNoManage := carol
	for _, c := range []struct {
		w      *who
		entity string
		want   string
	}{
		{&carolNoManage, botSub, "true"},
		{&bob, botSub, "true"},
		{&who{sub: "user:default/dave", groups: []string{"group:default/ops"}}, botSub, "false"},
		{nil, botSub, "false"},
		{&carolNoManage, "component:default/x", "false"},
		{&carolNoManage, carol.sub, "true"},
		{&carolNoManage, alice.sub, "false"},
		{&bob, alice.sub, "true"},
		{&carolNoManage, "nonsense", "400"},
	} {
		if got := present(c.w, c.entity); got != c.want {
			t.Errorf("%v %s: %s, want %s", c.w, c.entity, got, c.want)
		}
	}
}
