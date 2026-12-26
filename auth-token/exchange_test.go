package main

import (
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/oidc/oidctest"
)

const testAudience = "https://kigumi.test"

// issuerRig is an accountRig with a fake CI issuer accepted as "ci", locked
// to repository_owner acme with repository required in every rule, and a
// rule on deploy-bot for acme/payments on any branch.
type issuerRig struct {
	*rig
	iss  *httptest.Server
	key  oidctest.Key
	down atomic.Bool
	seq  int
}

func newIssuerRig(t *testing.T, extra string) *issuerRig {
	t.Helper()
	g := &issuerRig{rig: accountRig(t)}
	var err error
	if g.key, err = oidctest.NewRSAKey("ci-1"); err != nil {
		t.Fatal(err)
	}
	g.iss = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if g.down.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			json.NewEncoder(w).Encode(map[string]string{"issuer": g.iss.URL, "jwks_uri": g.iss.URL + "/jwks"})
		case "/jwks":
			w.Write(oidctest.JWKS(g.key))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(g.iss.Close)
	cfg := fmt.Sprintf(`{"federation":{"issuers":[{"issuer":%q,"name":"ci","audience":%q,"claims":{"repository_owner":"acme"},"requireClaims":["repository"]}]%s}}`, g.iss.URL, testAudience, extra)
	if err := g.s.applyConfig([]byte(cfg)); err != nil {
		t.Fatal(err)
	}
	g.core.rules = map[string][]map[string]any{botSub: {
		{"name": "deploy-main", "issuer": g.iss.URL, "claims": map[string]any{"repository": "acme/payments", "ref": "refs/heads/*"}, "maxLifetimeMinutes": 30},
	}}
	return g
}

// subject signs a token of the fake issuer for acme/payments on main, with
// set changing claims (nil deletes one).
func (g *issuerRig) subject(set map[string]any) string {
	g.t.Helper()
	g.seq++
	c := map[string]any{"iss": g.iss.URL, "aud": testAudience, "sub": "repo:acme/payments:ref:refs/heads/main",
		"repository": "acme/payments", "repository_owner": "acme", "ref": "refs/heads/main",
		"jti": fmt.Sprintf("job-%d", g.seq), "iat": g.now.Unix(), "nbf": g.now.Unix(), "exp": g.now.Add(5 * time.Minute).Unix()}
	for k, v := range set {
		if v == nil {
			delete(c, k)
		} else {
			c[k] = v
		}
	}
	tok, err := g.key.Sign(nil, c)
	if err != nil {
		g.t.Fatal(err)
	}
	return tok
}

type exchangeAnswer struct {
	Token          string            `json:"token"`
	ID             string            `json:"id"`
	Expires        time.Time         `json:"expires"`
	ExpiresIn      int               `json:"expiresIn"`
	Scopes         []string          `json:"scopes"`
	Permissions    []string          `json:"permissions"`
	ServiceAccount map[string]string `json:"serviceAccount"`
}

func (g *issuerRig) exchange(body map[string]any) *httptest.ResponseRecorder {
	g.t.Helper()
	if _, ok := body["serviceAccount"]; !ok {
		body["serviceAccount"] = botSub
	}
	b, _ := json.Marshal(body)
	return g.do("POST", exchangePath, string(b), nil, map[string]string{"X-Forwarded-For": "192.0.2.9"})
}

func (g *issuerRig) exchangeOK(body map[string]any) exchangeAnswer {
	g.t.Helper()
	rec := g.exchange(body)
	var a exchangeAnswer
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &a) != nil {
		g.t.Fatalf("exchange: %d %s", rec.Code, rec.Body)
	}
	return a
}

func (g *issuerRig) exchanged(result string) float64 {
	return g.metric(`auth_token_exchanges_total{issuer="ci",result="` + result + `"}`)
}

// metric is series' value, -1 when it has none.
func (g *issuerRig) metric(series string) float64 {
	g.t.Helper()
	text := g.do("GET", "/_kigumi/metrics", "", nil, nil).Body.String()
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, series+" ") {
			var v float64
			fmt.Sscan(line[strings.LastIndex(line, " ")+1:], &v)
			return v
		}
	}
	return -1
}

// TestExchange: a CI job's token that the account's rule accepts gets an
// ordinary token of the account, for the rule's lifetime, recorded with
// what it came from, told to nobody, and each platform token once.
func TestExchange(t *testing.T) {
	g := newIssuerRig(t, "")
	sub := g.subject(nil)
	a := g.exchangeOK(map[string]any{"subjectToken": sub, "subjectTokenType": tokenTypeID})
	if a.ServiceAccount["sub"] != botSub || !a.Expires.Equal(g.now.Add(30*time.Minute)) || a.ExpiresIn != 1800 || len(a.Scopes) != 0 {
		t.Errorf("answer %+v", a)
	}
	if got := g.authenticate("Bearer " + a.Token); got != botSub {
		t.Errorf("authenticates as %q", got)
	}
	rec, _ := g.s.store.get(t.Context(), a.ID)
	want := federated{Issuer: "ci", Iss: g.iss.URL, Sub: "repo:acme/payments:ref:refs/heads/main", Rule: "deploy-main",
		Claims: map[string]string{"repository": "acme/payments", "ref": "refs/heads/main"}}
	if rec.Federated == nil || fmt.Sprint(*rec.Federated) != fmt.Sprint(want) || rec.Name != "deploy-main" || rec.CreatedBy.Sub != "" {
		t.Errorf("record %+v %+v", rec, rec.Federated)
	}
	// The account's team sees it with the rest, and where it came from.
	list := g.do("GET", "/api/tokens/tokens?account="+botSub, "", &alice, nil)
	if list.Code != 200 || !strings.Contains(list.Body.String(), `"rule":"deploy-main"`) {
		t.Errorf("list: %d %s", list.Code, list.Body)
	}
	if len(g.core.notes) != 0 {
		t.Errorf("told: %v", g.core.notes)
	}
	// The same platform token again is refused.
	if rec := g.exchange(map[string]any{"subjectToken": sub}); rec.Code != 400 || errCode(t, rec) != "invalid_grant" {
		t.Errorf("replay: %d %s", rec.Code, rec.Body)
	}
	if g.exchanged(exchangeOK) != 1 || g.exchanged(exchangeReplay) != 1 {
		t.Errorf("metrics: ok %v replay %v", g.exchanged(exchangeOK), g.exchanged(exchangeReplay))
	}
	// The job may ask for less time, never more.
	if a := g.exchangeOK(map[string]any{"subjectToken": g.subject(nil), "lifetimeSeconds": 120}); a.ExpiresIn != 120 {
		t.Errorf("shorter: %+v", a)
	}
	if a := g.exchangeOK(map[string]any{"subjectToken": g.subject(nil), "lifetimeSeconds": 43200}); a.ExpiresIn != 1800 {
		t.Errorf("longer: %+v", a)
	}
}

// TestExchangeRefused: every way a token fails is invalid_grant to the
// caller and its own result in the metrics; a token refused for its rule
// may be tried again.
func TestExchangeRefused(t *testing.T) {
	g := newIssuerRig(t, "")
	other, err := oidctest.NewRSAKey("ci-1")
	if err != nil {
		t.Fatal(err)
	}
	forged, _ := other.Sign(nil, map[string]any{"iss": g.iss.URL, "aud": testAudience, "repository": "acme/payments", "repository_owner": "acme",
		"ref": "refs/heads/main", "exp": g.now.Add(time.Minute).Unix()})
	parts := strings.Split(g.subject(nil), ".")
	for _, c := range []struct {
		name, token, result string
	}{
		{"not a JWT", "nope", exchangeBadToken},
		{"alg none", parts[0][:0] + "eyJhbGciOiJub25lIn0." + parts[1] + ".", exchangeBadToken},
		{"other key", forged, exchangeBadToken},
		{"wrong audience", g.subject(map[string]any{"aud": "https://elsewhere"}), exchangeBadToken},
		{"audience list", g.subject(map[string]any{"aud": []string{"https://elsewhere"}}), exchangeBadToken},
		{"expired", g.subject(map[string]any{"exp": g.now.Add(-2 * time.Minute).Unix()}), exchangeBadToken},
		{"no exp", g.subject(map[string]any{"exp": nil}), exchangeBadToken},
		{"lasts days", g.subject(map[string]any{"exp": g.now.Add(48 * time.Hour).Unix()}), exchangeBadToken},
		{"issued later", g.subject(map[string]any{"iat": g.now.Add(time.Hour).Unix()}), exchangeBadToken},
		{"another issuer", g.subject(map[string]any{"iss": "https://stranger.example.com"}), exchangeUntrusted},
		{"another organisation", g.subject(map[string]any{"repository_owner": "evil"}), exchangeIssuerClaims},
		{"another repository", g.subject(map[string]any{"repository": "acme/other"}), exchangeNoRule},
		{"a tag", g.subject(map[string]any{"ref": "refs/tags/v1"}), exchangeNoRule},
		{"repository a number", g.subject(map[string]any{"repository": 7}), exchangeNoRule},
	} {
		t.Run(c.name, func(t *testing.T) {
			before := g.exchanged(c.result)
			rec := g.exchange(map[string]any{"subjectToken": c.token})
			if rec.Code != 400 || errCode(t, rec) != "invalid_grant" || !strings.Contains(rec.Body.String(), invalidGrant) {
				t.Errorf("%d %s", rec.Code, rec.Body)
			}
			// A token that names no accepted issuer counts as issuer unknown.
			known := c.result != exchangeUntrusted && c.name != "not a JWT" && c.name != "alg none"
			if known && g.exchanged(c.result) != before+1 {
				t.Errorf("%s: %v, was %v", c.result, g.exchanged(c.result), before)
			}
		})
	}
	// A token refused for its account may be used for another.
	tok := g.subject(nil)
	if rec := g.exchange(map[string]any{"subjectToken": tok, "serviceAccount": "serviceaccount:default/nobody"}); rec.Code != 400 || errCode(t, rec) != "invalid_grant" {
		t.Errorf("no account: %d %s", rec.Code, rec.Body)
	}
	g.exchangeOK(map[string]any{"subjectToken": tok})
	// A rule that does not pin the claim the issuer requires accepts nothing.
	g.core.rules[botSub] = []map[string]any{{"issuer": g.iss.URL, "claims": map[string]any{"repository": "*", "ref": "refs/heads/main"}}}
	if rec := g.exchange(map[string]any{"subjectToken": g.subject(nil)}); rec.Code != 400 || errCode(t, rec) != "invalid_grant" {
		t.Errorf("unpinned rule: %d %s", rec.Code, rec.Body)
	}
	// A rule for another issuer neither.
	g.core.rules[botSub] = []map[string]any{{"issuer": "https://stranger.example.com", "claims": map[string]any{"repository": "acme/payments"}}}
	if rec := g.exchange(map[string]any{"subjectToken": g.subject(nil)}); rec.Code != 400 || errCode(t, rec) != "invalid_grant" {
		t.Errorf("other issuer's rule: %d %s", rec.Code, rec.Body)
	}
}

// TestExchangeRequests: malformed requests, nothing set up, and narrowing
// to the rule's scopes and permissions.
func TestExchangeRequests(t *testing.T) {
	g := newIssuerRig(t, "")
	for name, body := range map[string]map[string]any{
		"no token":       {"subjectToken": ""},
		"token type":     {"subjectToken": "x", "subjectTokenType": "urn:ietf:params:oauth:token-type:saml2"},
		"not an account": {"subjectToken": "x", "serviceAccount": "user:default/alice"},
		"lifetime":       {"subjectToken": "x", "lifetimeSeconds": 10},
	} {
		if rec := g.exchange(body); rec.Code != 400 || errCode(t, rec) != "bad_request" {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	g.core.rules[botSub][0]["scopes"] = []string{"catalog:read", "workflows:write"}
	a := g.exchangeOK(map[string]any{"subjectToken": g.subject(nil)})
	if strings.Join(a.Scopes, ",") != "catalog:read,workflows:write" {
		t.Errorf("rule's scopes: %v", a.Scopes)
	}
	a = g.exchangeOK(map[string]any{"subjectToken": g.subject(nil), "scopes": []string{"catalog:read"}})
	if strings.Join(a.Scopes, ",") != "catalog:read" {
		t.Errorf("fewer scopes: %v", a.Scopes)
	}
	// More than the rule allows: counted, and the platform's token may be
	// sent again, asking less.
	subj := g.subject(nil)
	if rec := g.exchange(map[string]any{"subjectToken": subj, "scopes": []string{"auth-token:write"}}); rec.Code != 400 || errCode(t, rec) != "bad_request" {
		t.Errorf("more scopes: %d %s", rec.Code, rec.Body)
	}
	if n := g.exchanged(exchangeBadRequest); n != 1 {
		t.Errorf("bad_request counted %v times, want 1", n)
	}
	g.exchangeOK(map[string]any{"subjectToken": subj})
	// Nothing accepted: not set up.
	if err := g.s.applyConfig([]byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if rec := g.exchange(map[string]any{"subjectToken": g.subject(nil)}); rec.Code != 503 || errCode(t, rec) != "not_configured" {
		t.Errorf("not set up: %d %s", rec.Code, rec.Body)
	}
}

// TestExchangeLimits: exchanged tokens in force are capped per account
// apart from tokens people make, and the issuer's keys outlive an outage.
func TestExchangeLimits(t *testing.T) {
	g := newIssuerRig(t, `,"maxInForce":2`)
	g.exchangeOK(map[string]any{"subjectToken": g.subject(nil)})
	g.exchangeOK(map[string]any{"subjectToken": g.subject(nil)})
	if rec := g.exchange(map[string]any{"subjectToken": g.subject(nil)}); rec.Code != 400 || errCode(t, rec) != "too_many_tokens" {
		t.Errorf("third: %d %s", rec.Code, rec.Body)
	}
	if g.exchanged(exchangeTooMany) != 1 {
		t.Errorf("too_many: %v", g.exchanged(exchangeTooMany))
	}
	// The team still makes the account tokens.
	g.create(alice, `{"name":"by hand","account":"`+botSub+`"}`)
	// Once they end, more may be exchanged.
	g.now = g.now.Add(31 * time.Minute)
	g.exchangeOK(map[string]any{"subjectToken": g.subject(nil)})

	// The issuer goes down: the keys it published still verify.
	g.down.Store(true)
	g.exchangeOK(map[string]any{"subjectToken": g.subject(nil)})
	// A plugin that never reached it refuses, as unavailable.
	h := newIssuerRig(t, "")
	h.down.Store(true)
	if rec := h.exchange(map[string]any{"subjectToken": h.subject(nil)}); rec.Code != 503 || errCode(t, rec) != "unavailable" {
		t.Errorf("issuer never reached: %d %s", rec.Code, rec.Body)
	}
	if h.exchanged(exchangeUnavailable) != 1 {
		t.Errorf("unavailable: %v", h.exchanged(exchangeUnavailable))
	}
	// The catalog down is unavailable too, and gives the token back.
	h.down.Store(false)
	tok := h.subject(nil)
	h.core.mu.Lock()
	h.core.down = true
	h.core.mu.Unlock()
	if rec := h.exchange(map[string]any{"subjectToken": tok}); rec.Code != 503 {
		t.Errorf("catalog down: %d %s", rec.Code, rec.Body)
	}
	h.core.mu.Lock()
	h.core.down = false
	h.core.mu.Unlock()
	h.exchangeOK(map[string]any{"subjectToken": tok})
}

// TestFederationConfig: what an operator may not configure.
func TestFederationConfig(t *testing.T) {
	ok := `{"issuer":"https://token.actions.githubusercontent.com","audience":"https://kigumi.example.com"}`
	c, err := parseConfig([]byte(`{"federation":{"issuers":[` + ok + `]}}`))
	if err != nil || len(c.Federation.Issuers) != 1 || c.Federation.Issuers[0].Name != "token-actions-githubusercontent-" || c.Federation.MaxLifetime != time.Hour {
		t.Fatalf("%v %+v", err, c)
	}
	for name, fed := range map[string]string{
		"http issuer":       `{"issuers":[{"issuer":"http://ci.example.com","audience":"a"}]}`,
		"no audience":       `{"issuers":[{"issuer":"https://ci.example.com"}]}`,
		"twice":             `{"issuers":[` + ok + `,` + ok + `]}`,
		"bad name":          `{"issuers":[{"issuer":"https://ci.example.com","audience":"a","name":"CI!"}]}`,
		"bad claim":         `{"issuers":[{"issuer":"https://ci.example.com","audience":"a","claims":{"a b":"x"}}]}`,
		"empty pattern":     `{"issuers":[{"issuer":"https://ci.example.com","audience":"a","claims":{"x":[]}}]}`,
		"bad requireClaims": `{"issuers":[{"issuer":"https://ci.example.com","audience":"a","requireClaims":["a b"]}]}`,
		"http jwks":         `{"issuers":[{"issuer":"https://ci.example.com","audience":"a","jwksUrl":"http://keys.example.com"}]}`,
		"lifetime":          `{"maxLifetimeMinutes":721}`,
		"in force":          `{"maxInForce":0}`,
		"history":           `{"historyDays":0}`,
		"unknown":           `{"issuer":"x"}`,
	} {
		if _, err := parseConfig([]byte(`{"federation":` + fed + `}`)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// TestValidateRules: a trust rule the exchange would not apply as written
// is a problem on the account.
func TestValidateRules(t *testing.T) {
	g := newIssuerRig(t, `,"maxLifetimeMinutes":60`)
	if rec := g.do("GET", "/_kigumi/cap/entity-validator.v1/kinds", "", nil, nil); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"serviceaccount"`) {
		t.Fatalf("kinds: %d %s", rec.Code, rec.Body)
	}
	sa := func(name string, rules ...map[string]any) map[string]any {
		return map[string]any{"apiVersion": "kigumi/v1", "kind": "ServiceAccount", "metadata": map[string]string{"name": name, "namespace": "default"},
			"spec": map[string]any{"owner": "group:default/dev", "federation": rules}}
	}
	good := map[string]any{"name": "a", "issuer": g.iss.URL, "claims": map[string]any{"repository": "acme/x"}}
	body, _ := json.Marshal(map[string]any{"mode": "check", "entities": []any{
		sa("fine", good),
		sa("bad",
			map[string]any{"issuer": "https://stranger.example.com", "claims": map[string]any{"repository": "acme/x"}},
			map[string]any{"name": "a", "issuer": g.iss.URL, "claims": map[string]any{"repository": "*"}, "maxLifetimeMinutes": 120, "scopes": []string{"nope"}},
			map[string]any{"name": "a", "issuer": g.iss.URL, "claims": map[string]any{"ref": "main"}}),
		map[string]any{"apiVersion": "kigumi/v1", "kind": "Component", "metadata": map[string]string{"name": "c", "namespace": "default"}, "spec": map[string]any{}},
	}})
	rec := g.do("POST", "/_kigumi/cap/entity-validator.v1/validate", string(body), nil, nil)
	var out struct {
		Items []struct {
			Ref      string    `json:"ref"`
			Problems []problem `json:"problems"`
		} `json:"items"`
	}
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if len(out.Items) != 1 || out.Items[0].Ref != "serviceaccount:default/bad" {
		t.Fatalf("items %+v", out.Items)
	}
	var got []string
	for _, p := range out.Items[0].Problems {
		got = append(got, p.Severity+" "+p.Field)
	}
	want := "error spec.federation[0].issuer,error spec.federation[1].claims.repository,warning spec.federation[1].maxLifetimeMinutes,error spec.federation[1].scopes[0],warning spec.federation[2].name,error spec.federation[2].claims.repository"
	if strings.Join(got, ",") != want {
		t.Errorf("problems\n got %s\nwant %s", strings.Join(got, ","), want)
	}
	if rec := g.do("POST", "/_kigumi/cap/entity-validator.v1/validate", `{"mode":"x","entities":[]}`, nil, nil); rec.Code != 400 {
		t.Errorf("bad mode: %d", rec.Code)
	}
}

// TestExchangedTokensApart: the account's page lists the tokens people
// made apart from those CI jobs exchanged, which it sums up by trust rule
// with the rules the catalog has, and one pipeline's tokens are revoked
// at once, leaving the rest.
func TestExchangedTokensApart(t *testing.T) {
	g := newIssuerRig(t, "")
	g.core.rules[botSub] = append(g.core.rules[botSub],
		map[string]any{"name": "nightly", "issuer": g.iss.URL, "claims": map[string]any{"repository": "acme/ops"}},
		map[string]any{"name": "loose", "issuer": g.iss.URL, "claims": map[string]any{"repository": "*"}},
		map[string]any{"issuer": "https://stranger.example.com", "claims": map[string]any{"repository": "acme/x"}})
	if rec := g.do("POST", "/api/tokens/tokens", `{"name":"by hand","account":"`+botSub+`","expiresInDays":1}`, &alice, nil); rec.Code != 201 {
		t.Fatalf("made: %d %s", rec.Code, rec.Body)
	}
	for _, set := range []map[string]any{nil, {"ref": "refs/heads/release"}, {"repository": "acme/ops", "ref": nil}} {
		g.now = g.now.Add(time.Minute)
		g.exchangeOK(map[string]any{"subjectToken": g.subject(set)})
	}
	// The metrics of tokens people make leave exchanged ones out.
	for series, want := range map[string]float64{
		`auth_token_tokens_active{owner="service_account"}`:        1,
		`auth_token_tokens_created_total{owner="service_account"}`: 1,
		`auth_token_exchanged_tokens_active{issuer="ci"}`:          3,
		`auth_token_exchanges_total{issuer="ci",result="ok"}`:      3,
	} {
		if got := g.metric(series); got != want {
			t.Errorf("%s = %v, want %v", series, got, want)
		}
	}

	list := func(query string) (names []string, fed *federationSummary) {
		t.Helper()
		rec := g.do("GET", "/api/tokens/tokens?account="+url.QueryEscape(botSub)+query, "", &alice, nil)
		var out struct {
			Items      []item             `json:"items"`
			Federation *federationSummary `json:"federation"`
		}
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
			t.Fatalf("%s: %d %s", query, rec.Code, rec.Body)
		}
		for _, it := range out.Items {
			names = append(names, it.Name)
		}
		return names, out.Federation
	}
	if names, _ := list(""); len(names) != 4 {
		t.Errorf("all: %v", names)
	}
	if names, _ := list("&origin=made"); !slices.Equal(names, []string{"by hand"}) {
		t.Errorf("made: %v", names)
	}
	if names, _ := list("&origin=exchanged&rule=deploy-main"); !slices.Equal(names, []string{"deploy-main", "deploy-main"}) {
		t.Errorf("deploy-main: %v", names)
	}
	_, fed := list("&origin=made")
	if fed == nil || !fed.RulesKnown || fed.InForce != 3 || fed.MaxInForce != 100 || len(fed.Rules) != 4 {
		t.Fatalf("summary %+v", fed)
	}
	var got []string
	for _, r := range fed.Rules {
		got = append(got, fmt.Sprintf("%s/%s/%d/%d/%v", r.Rule, r.Issuer, r.InForce, r.Exchanged, r.Problem != ""))
	}
	if want := "deploy-main/ci/2/2/false nightly/ci/1/1/false loose/ci/0/0/true rule 4/https://stranger.example.com/0/0/true"; strings.Join(got, " ") != want {
		t.Errorf("rules\n got %s\nwant %s", strings.Join(got, " "), want)
	}
	if last := fed.Rules[0].Last; last == nil || last.Claims["ref"] != "refs/heads/release" {
		t.Errorf("last %+v", last)
	}

	// A compromised pipeline: its tokens end, the others' and the made one stay.
	if rec := g.do("DELETE", "/api/tokens/tokens?user="+url.QueryEscape(botSub)+"&origin=exchanged&rule=deploy-main", "", &alice, nil); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"revoked":2`) {
		t.Fatalf("revoke rule: %d %s", rec.Code, rec.Body)
	}
	if _, fed := list(""); fed.InForce != 1 || fed.Rules[0].InForce != 0 || fed.Rules[0].Exchanged != 2 {
		t.Errorf("after revoking deploy-main: %+v", fed.Rules[0])
	}
	if rec := g.do("DELETE", "/api/tokens/tokens?user="+url.QueryEscape(botSub)+"&origin=exchanged", "", &alice, nil); !strings.Contains(rec.Body.String(), `"revoked":1`) {
		t.Errorf("revoke exchanged: %s", rec.Body)
	}
	if names, _ := list("&origin=made"); len(names) != 1 {
		t.Errorf("the made token went too: %v", names)
	}
	// A rule removed from the catalog shows while its tokens are kept.
	g.core.rules[botSub] = g.core.rules[botSub][1:]
	if _, fed := list(""); len(fed.Rules) != 4 || fed.Rules[3].Rule != "deploy-main" || fed.Rules[3].InCatalog {
		t.Errorf("removed rule: %+v", fed.Rules)
	}
	for _, q := range []string{"&origin=x", "&rule=deploy-main", "&origin=made&rule=x"} {
		if rec := g.do("GET", "/api/tokens/tokens?account="+url.QueryEscape(botSub)+q, "", &alice, nil); rec.Code != 400 {
			t.Errorf("%s: %d", q, rec.Code)
		}
	}
	// Every user's list takes the filter too.
	g.core.perms = map[string]bool{bob.sub + " auth-token.tokens.manage": true}
	g.s.authz.Reset()
	if rec := g.do("GET", "/api/tokens/tokens?all=true&origin=exchanged&status=ended", "", &bob, nil); rec.Code != 200 || strings.Contains(rec.Body.String(), "by hand") || !strings.Contains(rec.Body.String(), "nightly") {
		t.Errorf("all exchanged: %d %s", rec.Code, rec.Body)
	}
}

// TestIssuerCA: an issuer behind a private CA is reached only when its
// caFile names the CA.
func TestIssuerCA(t *testing.T) {
	g := newIssuerRig(t, "")
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			json.NewEncoder(w).Encode(map[string]string{"issuer": srv.URL, "jwks_uri": srv.URL + "/jwks"})
		case "/jwks":
			w.Write(oidctest.JWKS(g.key))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	ca := filepath.Join(t.TempDir(), "ca.pem")
	os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600)
	apply := func(caFile string) error {
		return g.s.applyConfig([]byte(fmt.Sprintf(`{"federation":{"issuers":[{"issuer":%q,"name":"gitlab","audience":%q,"caFile":%q}]}}`, srv.URL, testAudience, caFile)))
	}
	g.core.rules[botSub] = []map[string]any{{"name": "private", "issuer": srv.URL, "claims": map[string]any{"repository": "acme/payments"}}}
	if err := apply(""); err != nil {
		t.Fatal(err)
	}
	if rec := g.exchange(map[string]any{"subjectToken": g.subject(map[string]any{"iss": srv.URL})}); rec.Code != 503 {
		t.Errorf("without its CA: %d %s", rec.Code, rec.Body)
	}
	if err := apply(ca); err != nil {
		t.Fatal(err)
	}
	g.exchangeOK(map[string]any{"subjectToken": g.subject(map[string]any{"iss": srv.URL})})
	bad := filepath.Join(t.TempDir(), "bad.pem")
	os.WriteFile(bad, []byte("not a certificate"), 0o600)
	for _, f := range []string{bad, filepath.Join(t.TempDir(), "missing.pem")} {
		if err := apply(f); err == nil || !strings.Contains(err.Error(), "caFile") {
			t.Errorf("%s: %v", f, err)
		}
	}
}
