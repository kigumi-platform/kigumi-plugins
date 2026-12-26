package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// pkce is a tool's PKCE pair.
type pkce struct{ verifier, challenge string }

func newPKCE(seed string) pkce {
	v := strings.Repeat(seed, 43/len(seed)+1)[:43]
	sum := sha256.Sum256([]byte(v))
	return pkce{v, base64.RawURLEncoding.EncodeToString(sum[:])}
}

const testState = "state-0123456789abcdef"

// started is the answer to start.
type started struct {
	LoginID                 string `json:"loginId"`
	ExpiresIn               int    `json:"expiresIn"`
	Interval                int    `json:"interval"`
	AuthorizeURL            string `json:"authorizeUrl"`
	UserCode                string `json:"userCode"`
	VerificationURI         string `json:"verificationUri"`
	VerificationURIComplete string `json:"verificationUriComplete"`
}

// startBody is a start request; extra is more JSON fields.
func startBody(flow string, p pkce, host, extra string) string {
	b := `{"flow":"` + flow + `","client":{"name":"kigumi","version":"1.0.0","host":"` + host + `"},"codeChallenge":"` + p.challenge + `","codeChallengeMethod":"S256","scopes":[]`
	if flow == flowLoopback {
		b += `,"redirectUri":"http://127.0.0.1:49152/callback","state":"` + testState + `"`
	}
	if extra != "" {
		b += "," + extra
	}
	return b + "}"
}

// start starts a login from addr, as core forwards it, and answers it.
func (g *rig) start(body, addr string) started {
	g.t.Helper()
	rec := g.do("POST", "/_kigumi/cap/cli-login.v1/start", body, nil, map[string]string{"X-Forwarded-For": addr, "User-Agent": "kigumi/1.0.0", "X-Forwarded-Prefix": "/tokens"})
	if rec.Code != http.StatusOK {
		g.t.Fatalf("start: %d %s", rec.Code, rec.Body)
	}
	var out started
	json.Unmarshal(rec.Body.Bytes(), &out)
	return out
}

// tokenFor asks for a login's token and answers the status, the error code
// and the answer.
func (g *rig) tokenFor(id string, p pkce, code string) (int, string, map[string]any) {
	g.t.Helper()
	body, _ := json.Marshal(map[string]string{"loginId": id, "codeVerifier": p.verifier, "code": code})
	rec := g.do("POST", "/_kigumi/cap/cli-login.v1/token", string(body), nil, nil)
	var out map[string]any
	json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, errCode(g.t, rec), out
}

// answerAs approves or denies login id as w and answers the redirect.
func (g *rig) answerAs(w who, id, action string) string {
	g.t.Helper()
	rec := g.do("POST", "/api/tokens/cli/"+id+"/"+action, "", &w, nil)
	if rec.Code != http.StatusOK {
		g.t.Fatalf("%s: %d %s", action, rec.Code, rec.Body)
	}
	var out struct{ Redirect string }
	json.Unmarshal(rec.Body.Bytes(), &out)
	return out.Redirect
}

func TestCLILoopback(t *testing.T) {
	g := newRig(t)
	p := newPKCE("loop")
	st := g.start(startBody(flowLoopback, p, "laptop-7", `"scopes":["*:read"],"expiresInDays":7`), "192.0.2.7")
	if len(st.LoginID) < 22 || st.AuthorizeURL != "/tokens/cli?login="+st.LoginID || st.UserCode != "" || st.ExpiresIn != 600 || st.Interval != 5 {
		t.Fatalf("start %+v", st)
	}

	rec := g.do("GET", "/api/tokens/cli/"+st.LoginID, "", &alice, nil)
	var it loginItem
	json.Unmarshal(rec.Body.Bytes(), &it)
	if rec.Code != 200 || it.Flow != flowLoopback || it.Client.Host != "laptop-7" || it.From == nil || it.From.IP != "192.0.2.7" || it.From.UserAgent != "kigumi/1.0.0" ||
		!slices.Equal(it.Scopes, []string{"*:read"}) || it.Days != 7 {
		t.Fatalf("details: %d %s", rec.Code, rec.Body)
	}
	if code, e, _ := g.tokenFor(st.LoginID, p, ""); code != 400 || e != "authorization_pending" {
		t.Errorf("before approval: %d %s", code, e)
	}

	redirect := g.answerAs(alice, st.LoginID, "approve")
	u, err := url.Parse(redirect)
	if err != nil || u.Host != "127.0.0.1:49152" || u.Path != "/callback" || u.Query().Get("state") != testState || len(u.Query().Get("code")) < 40 {
		t.Fatalf("redirect %q", redirect)
	}
	if rec := g.do("GET", "/api/tokens/cli/"+st.LoginID, "", &alice, nil); rec.Code != http.StatusConflict || errCode(t, rec) != "answered" {
		t.Errorf("details once answered: %d %s", rec.Code, rec.Body)
	}

	code, e, out := g.tokenFor(st.LoginID, p, u.Query().Get("code"))
	if code != 200 {
		t.Fatalf("token: %d %s", code, e)
	}
	tok, _ := out["token"].(string)
	user, _ := out["user"].(map[string]any)
	if !wellFormed(tok) || out["name"] != "kigumi on laptop-7" || user["sub"] != alice.sub || user["name"] != "Alice" || out["permissions"] != nil {
		t.Errorf("token answer %v", out)
	}
	if g.authenticate("Bearer "+tok) != alice.sub {
		t.Error("the token does not work")
	}
	items, _ := listOf(t, g, "/api/tokens/tokens", alice)
	if len(items) != 1 || items[0].Client == nil || *items[0].Client != (tool{Kind: toolCLI, Name: "kigumi", Host: "laptop-7", Flow: flowLoopback}) ||
		items[0].CreatedBy.Sub != alice.sub || !slices.Equal(items[0].Scopes, []string{"*:read"}) || !items[0].Expires.Equal(items[0].Created.Add(7*day)) {
		t.Errorf("listed %+v", items)
	}

	// Given once.
	if code, e, _ := g.tokenFor(st.LoginID, p, u.Query().Get("code")); code != 400 || e != "invalid_grant" {
		t.Errorf("second take: %d %s", code, e)
	}
}

func TestCLIDevice(t *testing.T) {
	g := newRig(t)
	p := newPKCE("dev")
	st := g.start(startBody(flowDevice, p, "build-box", ""), "198.51.100.4")
	if !regexp.MustCompile(`^[BCDFGHJKLMNPQRSTVWXZ]{4}-[BCDFGHJKLMNPQRSTVWXZ]{4}$`).MatchString(st.UserCode) || st.AuthorizeURL != "" ||
		st.VerificationURI != "/tokens/device" || st.VerificationURIComplete != "/tokens/device?code="+st.UserCode {
		t.Fatalf("start %+v", st)
	}
	// Device logins are found by their code, not their id.
	if rec := g.do("GET", "/api/tokens/cli/"+st.LoginID, "", &alice, nil); rec.Code != http.StatusNotFound {
		t.Errorf("device by id: %d", rec.Code)
	}

	if code, e, _ := g.tokenFor(st.LoginID, p, ""); code != 400 || e != "authorization_pending" {
		t.Errorf("first poll: %d %s", code, e)
	}
	g.now = g.now.Add(2 * time.Second)
	if code, e, _ := g.tokenFor(st.LoginID, p, ""); code != 400 || e != "slow_down" {
		t.Errorf("polled too soon: %d %s", code, e)
	}
	// slow_down adds 5 seconds to the interval: 10 now.
	g.now = g.now.Add(6 * time.Second)
	if code, e, _ := g.tokenFor(st.LoginID, p, ""); code != 400 || e != "slow_down" {
		t.Errorf("polled within the longer interval: %d %s", code, e)
	}
	// Each slow_down adds 5 more: 15 now.
	g.now = g.now.Add(15 * time.Second)
	if code, e, _ := g.tokenFor(st.LoginID, p, ""); code != 400 || e != "authorization_pending" {
		t.Errorf("polled after the interval: %d %s", code, e)
	}

	typed := strings.ToLower(" " + strings.ReplaceAll(st.UserCode, "-", " ") + " ")
	rec := g.do("POST", "/api/tokens/cli/lookup", `{"userCode":"`+typed+`"}`, &alice, nil)
	var it loginItem
	json.Unmarshal(rec.Body.Bytes(), &it)
	if rec.Code != 200 || it.ID != st.LoginID || it.Flow != flowDevice || it.Client.Host != "build-box" {
		t.Fatalf("lookup: %d %s", rec.Code, rec.Body)
	}
	if redirect := g.answerAs(alice, it.ID, "approve"); redirect != "" {
		t.Errorf("device redirect %q", redirect)
	}
	g.now = g.now.Add(11 * time.Second)
	code, e, out := g.tokenFor(st.LoginID, p, "")
	if code != 200 || out["name"] != "kigumi on build-box" {
		t.Fatalf("token: %d %s %v", code, e, out)
	}
	n := g.sent()
	if len(n) != 1 || n[0]["topic"] != topicCLI || to(n[0]) != alice.sub || n[0]["title"] != "kigumi signed in on build-box" ||
		!strings.Contains(n[0]["body"].(string), "198.51.100.4 (kigumi/1.0.0)") || n[0]["link"] != "/tokens/" {
		t.Errorf("notification %v", n)
	}
	if rec := g.do("POST", "/api/tokens/cli/lookup", `{"userCode":"`+st.UserCode+`"}`, &alice, nil); rec.Code != http.StatusNotFound {
		t.Errorf("code of a login taken: %d", rec.Code)
	}

	g.s.applyConfig([]byte(`{"notify":{"cliSignIn":false}}`))
	st = g.start(startBody(flowDevice, p, "build-box", ""), "198.51.100.4")
	l, _ := g.s.logins.get(t.Context(), st.LoginID)
	g.do("POST", "/api/tokens/cli/lookup", `{"userCode":"`+st.UserCode+`"}`, &alice, nil)
	g.answerAs(alice, l.ID, "approve")
	if code, _, _ := g.tokenFor(st.LoginID, p, ""); code != 200 {
		t.Fatal(code)
	}
	if n := g.sent(); len(n) != 0 {
		t.Errorf("told while off: %v", n)
	}
}

func TestCLISameAddressHint(t *testing.T) {
	g := newRig(t)
	st := g.start(startBody(flowLoopback, newPKCE("addr"), "h", ""), "192.0.2.7")
	dev := g.start(startBody(flowDevice, newPKCE("addr"), "h", ""), "192.0.2.7")
	for name, tt := range map[string]struct {
		addr    string
		yourIP  string
		same    bool
		viaCode bool
	}{
		"same, details":      {"192.0.2.7", "192.0.2.7", true, false},
		"different, details": {"203.0.113.9", "203.0.113.9", false, false},
		"unknown, details":   {"", "", false, false},
		"same, lookup":       {"::ffff:192.0.2.7", "192.0.2.7", true, true},
		"different, lookup":  {"203.0.113.9", "203.0.113.9", false, true},
	} {
		hdr := map[string]string{"X-Forwarded-For": tt.addr}
		rec := g.do("GET", "/api/tokens/cli/"+st.LoginID, "", &alice, hdr)
		if tt.viaCode {
			rec = g.do("POST", "/api/tokens/cli/lookup", `{"userCode":"`+dev.UserCode+`"}`, &alice, hdr)
		}
		var it loginItem
		json.Unmarshal(rec.Body.Bytes(), &it)
		if rec.Code != 200 || it.YourIP != tt.yourIP || it.SameAddress != tt.same || it.From.IP != "192.0.2.7" {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
}

func TestCLIDeny(t *testing.T) {
	g := newRig(t)
	p := newPKCE("deny")
	st := g.start(startBody(flowLoopback, p, "laptop-7", ""), "192.0.2.7")
	redirect := g.answerAs(bob, st.LoginID, "deny")
	u, _ := url.Parse(redirect)
	if u == nil || u.Query().Get("error") != "access_denied" || u.Query().Get("state") != testState || u.Query().Has("code") {
		t.Fatalf("redirect %q", redirect)
	}
	if rec := g.do("POST", "/api/tokens/cli/"+st.LoginID+"/approve", "", &bob, nil); rec.Code != http.StatusConflict {
		t.Errorf("approve once denied: %d", rec.Code)
	}
	if code, e, _ := g.tokenFor(st.LoginID, p, ""); code != 400 || e != "access_denied" {
		t.Errorf("token: %d %s", code, e)
	}
	if code, e, _ := g.tokenFor(st.LoginID, p, ""); e != "invalid_grant" {
		t.Errorf("token again: %d %s", code, e)
	}
	if all, err := g.s.store.list(t.Context(), selection{}); err != nil || len(all) != 0 {
		t.Error("a denied login made a token")
	}
}

func TestCLIExpiry(t *testing.T) {
	g := newRig(t)
	p := newPKCE("exp")
	st := g.start(startBody(flowLoopback, p, "laptop-7", ""), "192.0.2.7")
	dev := g.start(startBody(flowDevice, p, "laptop-7", ""), "192.0.2.7")
	g.now = g.now.Add(loginTTL)
	if rec := g.do("GET", "/api/tokens/cli/"+st.LoginID, "", &alice, nil); rec.Code != http.StatusGone || errCode(t, rec) != "expired" {
		t.Errorf("details: %d %s", rec.Code, rec.Body)
	}
	if rec := g.do("POST", "/api/tokens/cli/"+st.LoginID+"/approve", "", &alice, nil); rec.Code != http.StatusGone {
		t.Errorf("approve: %d %s", rec.Code, rec.Body)
	}
	if rec := g.do("POST", "/api/tokens/cli/lookup", `{"userCode":"`+dev.UserCode+`"}`, &alice, nil); rec.Code != http.StatusGone {
		t.Errorf("lookup: %d %s", rec.Code, rec.Body)
	}
	if code, e, _ := g.tokenFor(st.LoginID, p, ""); code != 400 || e != "expired_token" {
		t.Errorf("token: %d %s", code, e)
	}
	if _, e, _ := g.tokenFor(st.LoginID, p, ""); e != "invalid_grant" {
		t.Errorf("token again: %s", e)
	}
	// Long expired, a login is forgotten.
	g.now = g.now.Add(loginTTL + time.Second)
	g.start(startBody(flowDevice, p, "laptop-7", ""), "192.0.2.8")
	if rec := g.do("POST", "/api/tokens/cli/lookup", `{"userCode":"`+dev.UserCode+`"}`, &alice, nil); rec.Code != http.StatusNotFound {
		t.Errorf("lookup long after: %d %s", rec.Code, rec.Body)
	}
}

func TestCLIWrongProof(t *testing.T) {
	g := newRig(t)
	p := newPKCE("right")
	for name, tt := range map[string]struct {
		verifier pkce
		code     func(string) string
	}{
		"wrong verifier": {newPKCE("wrong"), func(c string) string { return c }},
		"wrong code":     {p, func(c string) string { return c + "x" }},
		"no code":        {p, func(string) string { return "" }},
	} {
		st := g.start(startBody(flowLoopback, p, "laptop-7", ""), "192.0.2.7")
		u, _ := url.Parse(g.answerAs(alice, st.LoginID, "approve"))
		good := u.Query().Get("code")
		if code, e, _ := g.tokenFor(st.LoginID, tt.verifier, tt.code(good)); code != 400 || e != "invalid_grant" {
			t.Errorf("%s: %d %s", name, code, e)
		}
		// The login ended: the right proof is too late.
		if _, e, _ := g.tokenFor(st.LoginID, p, good); e != "invalid_grant" {
			t.Errorf("%s, then right: %s", name, e)
		}
	}
	// A wrong verifier ends a login still waiting too.
	st := g.start(startBody(flowDevice, p, "laptop-7", ""), "192.0.2.7")
	g.tokenFor(st.LoginID, newPKCE("wrong"), "")
	if rec := g.do("POST", "/api/tokens/cli/lookup", `{"userCode":"`+st.UserCode+`"}`, &alice, nil); rec.Code != http.StatusNotFound {
		t.Errorf("lookup after a wrong verifier: %d", rec.Code)
	}
	if code, e, _ := g.tokenFor("nosuch", p, ""); code != 400 || e != "invalid_grant" {
		t.Errorf("unknown login: %d %s", code, e)
	}
	if rec := g.do("POST", "/_kigumi/cap/cli-login.v1/token", `{"loginId":"x","codeVerifier":"short"}`, nil, nil); rec.Code != 400 || errCode(t, rec) != "bad_request" {
		t.Errorf("short verifier: %d %s", rec.Code, rec.Body)
	}
	if all, err := g.s.store.list(t.Context(), selection{}); err != nil || len(all) != 0 {
		t.Error("a wrong proof got a token")
	}
}

func TestCLIStartRefused(t *testing.T) {
	g := newRig(t)
	p := newPKCE("bad")
	loop := func(redirect string) string {
		return `{"flow":"loopback","client":{"name":"kigumi","host":"h"},"codeChallenge":"` + p.challenge + `","codeChallengeMethod":"S256","scopes":[],"state":"` + testState + `","redirectUri":"` + redirect + `"}`
	}
	for _, ok := range []string{"http://127.0.0.1:49152/callback", "http://[::1]:8080/cb", "http://localhost:1/?x=1"} {
		if rec := g.do("POST", "/_kigumi/cap/cli-login.v1/start", loop(ok), nil, nil); rec.Code != 200 {
			t.Errorf("%s: %d %s", ok, rec.Code, rec.Body)
		}
	}
	bad := []string{
		"https://127.0.0.1:49152/callback", "http://127.0.0.1/callback", "http://127.0.0.1:0/", "http://127.0.0.1:70000/",
		"http://10.0.0.1:8080/", "http://127.0.0.1.example.com:8080/", "http://localhost.:8080/", "http://LOCALHOST:8080/",
		"http://u:p@127.0.0.1:8080/", "http://127.0.0.1:8080/#x", "http://[::2]:8080/", "//127.0.0.1:8080/", "",
		"http://127.0.0.1:8080/" + strings.Repeat("x", 512),
	}
	for _, r := range bad {
		if rec := g.do("POST", "/_kigumi/cap/cli-login.v1/start", loop(r), nil, nil); rec.Code != 400 || errCode(t, rec) != "bad_request" {
			t.Errorf("redirect %q: %d %s", r, rec.Code, rec.Body)
		}
	}
	for name, body := range map[string]string{
		"device with redirect": startBody(flowDevice, p, "h", `"redirectUri":"http://127.0.0.1:1/"`),
		"loopback no state":    strings.Replace(startBody(flowLoopback, p, "h", ""), testState, "short", 1),
		"no flow":              strings.Replace(startBody(flowDevice, p, "h", ""), `"device"`, `"web"`, 1),
		"plain method":         strings.Replace(startBody(flowDevice, p, "h", ""), "S256", "plain", 1),
		"short challenge":      strings.Replace(startBody(flowDevice, p, "h", ""), p.challenge, "abc", 1),
		"no host":              startBody(flowDevice, p, "  ", ""),
		"control in host":      startBody(flowDevice, p, `a\u0007b`, ""),
		"long host":            startBody(flowDevice, p, strings.Repeat("h", 65), ""),
		"bad scope":            startBody(flowDevice, p, "h", `"scopes":["read"]`),
		"bad permission":       startBody(flowDevice, p, "h", `"permissions":["a b"]`),
		"too long":             startBody(flowDevice, p, "h", `"expiresInDays":91`),
		"zero days":            startBody(flowDevice, p, "h", `"expiresInDays":0`),
		"not JSON":             `{`,
	} {
		if rec := g.do("POST", "/_kigumi/cap/cli-login.v1/start", body, nil, nil); rec.Code != 400 || errCode(t, rec) != "bad_request" {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
}

func TestCLIAddressCap(t *testing.T) {
	g := newRig(t)
	p := newPKCE("cap")
	for range maxLoginsPerAddr {
		g.start(startBody(flowDevice, p, "h", ""), "192.0.2.1")
	}
	rec := g.do("POST", "/_kigumi/cap/cli-login.v1/start", startBody(flowDevice, p, "h", ""), nil, map[string]string{"X-Forwarded-For": "192.0.2.1"})
	if rec.Code != http.StatusTooManyRequests || errCode(t, rec) != "rate_limited" {
		t.Errorf("over the cap: %d %s", rec.Code, rec.Body)
	}
	g.start(startBody(flowDevice, p, "h", ""), "192.0.2.2")
	g.now = g.now.Add(loginTTL)
	g.start(startBody(flowDevice, p, "h", ""), "192.0.2.1")
}

func TestCLILookupLimit(t *testing.T) {
	g := newRig(t)
	st := g.start(startBody(flowDevice, newPKCE("lim"), "h", ""), "192.0.2.1")
	for i := range maxLookupFails {
		rec := g.do("POST", "/api/tokens/cli/lookup", `{"userCode":"AAAA-AAA`+strconv.Itoa(i)+`"}`, &alice, nil)
		if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "No sign-in waiting with that code") {
			t.Fatalf("wrong code %d: %d %s", i, rec.Code, rec.Body)
		}
	}
	if rec := g.do("POST", "/api/tokens/cli/lookup", `{"userCode":"`+st.UserCode+`"}`, &alice, nil); rec.Code != http.StatusTooManyRequests || errCode(t, rec) != "rate_limited" {
		t.Errorf("right code after too many wrong: %d %s", rec.Code, rec.Body)
	}
	if rec := g.do("POST", "/api/tokens/cli/lookup", `{"userCode":"`+st.UserCode+`"}`, &bob, nil); rec.Code != 200 {
		t.Errorf("someone else: %d %s", rec.Code, rec.Body)
	}
	g.now = g.now.Add(lookupWindow - time.Second)
	if rec := g.do("POST", "/api/tokens/cli/lookup", `{"userCode":"`+st.UserCode+`"}`, &alice, nil); rec.Code != http.StatusTooManyRequests {
		t.Errorf("within the window: %d", rec.Code)
	}
	g.now = g.now.Add(time.Second)
	st = g.start(startBody(flowDevice, newPKCE("lim"), "h", ""), "192.0.2.1")
	if rec := g.do("POST", "/api/tokens/cli/lookup", `{"userCode":"`+st.UserCode+`"}`, &alice, nil); rec.Code != 200 {
		t.Errorf("after the window: %d %s", rec.Code, rec.Body)
	}
}

func TestCLIWhoMayApprove(t *testing.T) {
	g := newRig(t)
	st := g.start(startBody(flowLoopback, newPKCE("who"), "h", ""), "192.0.2.1")
	approve := "/api/tokens/cli/" + st.LoginID + "/approve"
	stale := alice
	stale.stale = true
	viaToken := alice
	viaToken.idp = defaultPluginName
	guest := who{sub: "user:default/guest", guest: true, idp: "auth-guest"}
	for name, tt := range map[string]struct {
		as         *who
		code       int
		errCode    string
		hdr        map[string]string
		pathSuffix string
	}{
		"nobody":         {nil, http.StatusUnauthorized, "unauthenticated", nil, ""},
		"guest":          {&guest, http.StatusForbidden, "forbidden", nil, ""},
		"API token":      {&viaToken, http.StatusForbidden, "forbidden", nil, ""},
		"not recent":     {&stale, http.StatusForbidden, "recent_sign_in_required", nil, ""},
		"another site":   {&alice, http.StatusForbidden, "cross_origin", map[string]string{"Sec-Fetch-Site": "cross-site"}, ""},
		"token details":  {&viaToken, http.StatusForbidden, "forbidden", nil, "GET"},
		"token lookup":   {&viaToken, http.StatusForbidden, "forbidden", nil, "lookup"},
		"guest details":  {&guest, http.StatusForbidden, "forbidden", nil, "GET"},
		"nobody details": {nil, http.StatusUnauthorized, "unauthenticated", nil, "GET"},
	} {
		var rec *httptest.ResponseRecorder
		switch tt.pathSuffix {
		case "GET":
			rec = g.do("GET", "/api/tokens/cli/"+st.LoginID, "", tt.as, tt.hdr)
		case "lookup":
			rec = g.do("POST", "/api/tokens/cli/lookup", `{"userCode":"BBBB-BBBB"}`, tt.as, tt.hdr)
		default:
			rec = g.do("POST", approve, "", tt.as, tt.hdr)
		}
		if rec.Code != tt.code || errCode(t, rec) != tt.errCode {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	// Signing tools in is its own permission: making tokens on the page
	// neither gives it nor is needed for it.
	g.core.perms = map[string]bool{alice.sub + " auth-token.tokens.create": true, bob.sub + " auth-token.cli-tokens.create": true}
	g.s.authz.Reset()
	if rec := g.do("POST", approve, "", &alice, nil); rec.Code != http.StatusForbidden || errCode(t, rec) != "forbidden" ||
		!strings.Contains(rec.Body.String(), "you don't have permission to sign in tools from the command line") {
		t.Errorf("without cli-tokens.create: %d %s", rec.Code, rec.Body)
	}
	if rec := g.do("POST", "/api/tokens/tokens", `{}`, &bob, nil); rec.Code != http.StatusForbidden {
		t.Errorf("cli-tokens.create makes tokens on the page: %d", rec.Code)
	}
	// None of it answered the login.
	g.answerAs(bob, st.LoginID, "approve")
}

func TestCLIAccessCheckedAsApprover(t *testing.T) {
	g := newRig(t)
	p := newPKCE("acc")
	st := g.start(startBody(flowLoopback, p, "h", `"scopes":["nosuch:read"]`), "192.0.2.1")
	if rec := g.do("POST", "/api/tokens/cli/"+st.LoginID+"/approve", "", &alice, nil); rec.Code != http.StatusBadRequest || errCode(t, rec) != "bad_request" {
		t.Errorf("unknown plugin: %d %s", rec.Code, rec.Body)
	}
	g.core.perms = map[string]bool{alice.sub + " workflows.run": true, alice.sub + " auth-token.cli-tokens.create": true, bob.sub + " auth-token.cli-tokens.create": true}
	g.s.authz.Reset()
	st = g.start(startBody(flowLoopback, p, "h", `"scopes":["workflows:write"],"permissions":["workflows.run"]`), "192.0.2.1")
	if rec := g.do("POST", "/api/tokens/cli/"+st.LoginID+"/approve", "", &bob, nil); rec.Code != http.StatusBadRequest {
		t.Errorf("a permission bob does not hold: %d %s", rec.Code, rec.Body)
	}
	u, _ := url.Parse(g.answerAs(alice, st.LoginID, "approve"))
	code, _, out := g.tokenFor(st.LoginID, p, u.Query().Get("code"))
	if code != 200 || len(out["permissions"].([]any)) != 1 {
		t.Errorf("token: %d %v", code, out)
	}
}

func TestCLITooManyTokens(t *testing.T) {
	g := newRig(t)
	g.s.applyConfig([]byte(`{"maxPerUser":1}`))
	p := newPKCE("many")
	st := g.start(startBody(flowLoopback, p, "h", ""), "192.0.2.1")
	u, _ := url.Parse(g.answerAs(alice, st.LoginID, "approve"))
	g.create(alice, `{"name":"made meanwhile"}`)
	if code, e, _ := g.tokenFor(st.LoginID, p, u.Query().Get("code")); code != 400 || e != "too_many_tokens" {
		t.Errorf("token: %d %s", code, e)
	}
	st = g.start(startBody(flowLoopback, p, "h", ""), "192.0.2.1")
	if rec := g.do("POST", "/api/tokens/cli/"+st.LoginID+"/approve", "", &alice, nil); rec.Code != http.StatusConflict || errCode(t, rec) != "too_many_tokens" {
		t.Errorf("approve: %d %s", rec.Code, rec.Body)
	}
}

// signIn signs a tool on host in as w and answers its token.
func (g *rig) signIn(w who, host string) string {
	g.t.Helper()
	p := newPKCE("sign")
	st := g.start(startBody(flowLoopback, p, host, ""), "192.0.2.1")
	u, _ := url.Parse(g.answerAs(w, st.LoginID, "approve"))
	code, e, out := g.tokenFor(st.LoginID, p, u.Query().Get("code"))
	if code != 200 {
		g.t.Fatalf("token: %d %s", code, e)
	}
	return out["token"].(string)
}

func TestCLIReplacesOnSignIn(t *testing.T) {
	g := newRig(t)
	g.s.applyConfig([]byte(`{"maxPerUser":2}`))
	first := g.signIn(alice, "laptop-7")
	other := g.signIn(alice, "desktop")
	g.signIn(bob, "laptop-7")
	g.now = g.now.Add(time.Minute)
	// At maxPerUser, signing in again still works: it replaces the one.
	second := g.signIn(alice, "LAPTOP-7")
	if g.authenticate("Bearer "+first) != "" || g.authenticate("Bearer "+second) != alice.sub || g.authenticate("Bearer "+other) != alice.sub {
		t.Error("the earlier token of the same host still works, or the others do not")
	}
	items, _ := listOf(t, g, "/api/tokens/tokens", alice)
	var ended []item
	for _, it := range items {
		if it.Ended != nil {
			ended = append(ended, it)
		}
	}
	if len(items) != 3 || len(ended) != 1 || ended[0].Ended.Reason != endReplaced || ended[0].Ended.By != alice.sub || ended[0].Client.Host != "laptop-7" {
		t.Errorf("listed %+v", items)
	}
	if bobs, _ := listOf(t, g, "/api/tokens/tokens", bob); len(bobs) != 1 || bobs[0].Ended != nil {
		t.Errorf("bob's %+v", bobs)
	}
}

// Another tool on the same machine keeps its token.
func TestCLIOtherToolKept(t *testing.T) {
	g := newRig(t)
	first := g.signIn(alice, "laptop-7")
	p := newPKCE("other")
	st := g.start(strings.Replace(startBody(flowLoopback, p, "laptop-7", ""), `"name":"kigumi"`, `"name":"deployer"`, 1), "192.0.2.1")
	var it loginItem
	json.Unmarshal(g.do("GET", "/api/tokens/cli/"+st.LoginID, "", &alice, nil).Body.Bytes(), &it)
	if it.Replaces != nil {
		t.Errorf("the page says it replaces %+v", it.Replaces)
	}
	u, _ := url.Parse(g.answerAs(alice, st.LoginID, "approve"))
	code, e, out := g.tokenFor(st.LoginID, p, u.Query().Get("code"))
	if code != 200 {
		t.Fatalf("token: %d %s", code, e)
	}
	for name, tok := range map[string]string{"kigumi": first, "deployer": out["token"].(string)} {
		if g.authenticate("Bearer "+tok) != alice.sub {
			t.Errorf("the token of %s ended", name)
		}
	}
}

func TestCLILogout(t *testing.T) {
	g := newRig(t)
	tok := g.signIn(alice, "laptop-7")
	logout := func(body string) (int, string) {
		rec := g.do("POST", "/_kigumi/cap/cli-login.v1/logout", body, nil, nil)
		return rec.Code, rec.Body.String()
	}
	if code, body := logout(`{"token":"` + tok + `"}`); code != 200 || !strings.Contains(body, `"revoked":true`) {
		t.Fatalf("logout: %d %s", code, body)
	}
	if g.authenticate("Bearer "+tok) != "" {
		t.Error("the token still works")
	}
	items, _ := listOf(t, g, "/api/tokens/tokens", alice)
	if len(items) != 1 || items[0].Ended == nil || items[0].Ended.Reason != endSignedOut || items[0].Ended.By != alice.sub {
		t.Errorf("listed %+v", items)
	}
	for _, body := range []string{`{"token":"` + tok + `"}`, `{"token":"kgm_nope"}`} {
		if code, out := logout(body); code != 200 || !strings.Contains(out, `"revoked":false`) {
			t.Errorf("%s: %d %s", body, code, out)
		}
	}
	if code, _ := logout(`{}`); code != 400 {
		t.Errorf("no token: %d", code)
	}
	if n := g.sent(); len(n) != 1 || n[0]["topic"] != topicCLI {
		t.Errorf("signing out told: %v", n)
	}
}

func TestCLIPages(t *testing.T) {
	g := newRig(t)
	rec := g.do("GET", "/tokens/cli?login=abc", "", &alice, nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `data-login="abc"`) || !strings.Contains(rec.Body.String(), `src="/tokens/assets/cli.js"`) ||
		!strings.Contains(rec.Body.String(), "Authorize only if you just ran this command yourself. Anyone with the token can act as you.") {
		t.Errorf("loopback page: %d %s", rec.Code, rec.Body)
	}
	if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "frame-ancestors 'none'") || rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("headers %v", rec.Header())
	}
	rec = g.do("GET", "/tokens/device?code=WDJB-MJHT", "", &alice, nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `value="WDJB-MJHT"`) || !strings.Contains(rec.Body.String(), `data-device="true"`) {
		t.Errorf("device page: %d %s", rec.Code, rec.Body)
	}
	rec = g.do("GET", `/tokens/device?code="><script>`, "", &alice, nil)
	if strings.Contains(rec.Body.String(), `"><script>`) {
		t.Error("the code is not escaped")
	}
	if rec := g.do("GET", "/tokens/assets/cli.js", "", nil, nil); rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/javascript") {
		t.Errorf("script: %d", rec.Code)
	}
	for _, path := range []string{"/api/tokens/cli", "/api/tokens/cli/a/b/c", "/api/tokens/cli/a/other"} {
		if rec := g.do("GET", path, "", &alice, nil); rec.Code != http.StatusNotFound {
			t.Errorf("%s: %d", path, rec.Code)
		}
	}
	for path, method := range map[string]string{"/api/tokens/cli/lookup": "PUT", "/api/tokens/cli/a": "POST", "/api/tokens/cli/a/approve": "GET"} {
		if rec := g.do(method, path, "", &alice, nil); rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s %s: %d", method, path, rec.Code)
		}
	}
}

// TestEndReasonsDocumented ties the reasons a token ends for to the API
// document and to the names the page gives them.
func TestEndReasonsDocumented(t *testing.T) {
	m := regexp.MustCompile(`reason:\s+type: string\s+enum: \[([^\]]*)\]`).FindSubmatch(openapiDoc)
	if m == nil {
		t.Fatal("no reason enum in openapi.yml")
	}
	doc := strings.Split(strings.ReplaceAll(string(m[1]), " ", ""), ",")
	if !slices.Equal(doc, endReasons) {
		t.Errorf("openapi.yml reasons %v, want %v", doc, endReasons)
	}
	js, _ := webFS.ReadFile("web/tokens.js")
	block := regexp.MustCompile(`(?s)const ENDINGS = \{(.*?)\};`).FindSubmatch(js)
	if block == nil {
		t.Fatal("no ENDINGS in tokens.js")
	}
	var named []string
	for _, k := range regexp.MustCompile(`"?([a-z-]+)"?:\s*"`).FindAllSubmatch(block[1], -1) {
		named = append(named, string(k[1]))
	}
	if !slices.Equal(named, endReasons) {
		t.Errorf("tokens.js names %v, want %v", named, endReasons)
	}
}

// TestTopicsDocumented ties the manifest's topics to the README's table.
func TestTopicsDocumented(t *testing.T) {
	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	_, section, _ := strings.Cut(string(readme), "## Notifications\n")
	section, _, _ = strings.Cut(section, "\n## ")
	var rows []string
	for _, m := range regexp.MustCompile("(?m)^\\| `([a-z-]+)` \\|").FindAllStringSubmatch(section, -1) {
		rows = append(rows, m[1])
	}
	var ids []string
	for _, tp := range topics {
		ids = append(ids, tp["id"].(string))
	}
	if !slices.Equal(rows, ids) {
		t.Errorf("README topics %v, manifest %v", rows, ids)
	}
}

func TestCLINarrowing(t *testing.T) {
	g := newRig(t)
	g.core.perms = map[string]bool{alice.sub + " auth-token.cli-tokens.create": true, alice.sub + " workflows.run": true, alice.sub + " workflows.view": true}
	g.s.authz.Reset()
	p := newPKCE("narrow")
	// approve starts a login asking for asked and approves it with body,
	// answering the status, the error and, approved, the token answer.
	n := 0
	approve := func(asked, body string) (int, string, map[string]any) {
		t.Helper()
		n++
		st := g.start(startBody(flowLoopback, p, "h", asked), "192.0.2."+strconv.Itoa(n))
		rec := g.do("POST", "/api/tokens/cli/"+st.LoginID+"/approve", body, &alice, nil)
		if rec.Code != 200 {
			return rec.Code, rec.Body.String(), nil
		}
		var out struct{ Redirect string }
		json.Unmarshal(rec.Body.Bytes(), &out)
		u, _ := url.Parse(out.Redirect)
		code, e, tok := g.tokenFor(st.LoginID, p, u.Query().Get("code"))
		if code != 200 {
			t.Fatalf("token: %d %s", code, e)
		}
		return 200, "", tok
	}
	list := func(v any) string {
		var l []string
		for _, s := range v.([]any) {
			l = append(l, s.(string))
		}
		return strings.Join(l, ",")
	}
	for name, tt := range map[string]struct{ asked, body, scopes, perms string }{
		"as asked, no body":      {`"scopes":["workflows:write"]`, ``, "workflows:write", ""},
		"as asked, empty object": {`"scopes":["workflows:write"]`, `{}`, "workflows:write", ""},
		"write to read":          {`"scopes":["workflows:write","catalog:read"]`, `{"scopes":["workflows:read"]}`, "workflows:read", ""},
		"full to read only":      {``, `{"scopes":["*:read"]}`, "*:read", ""},
		"full to some plugins":   {``, `{"scopes":["catalog:read","core:write"]}`, "catalog:read,core:write", ""},
		"full stays full":        {``, `{"scopes":[]}`, "", ""},
		"* to a plugin":          {`"scopes":["*:write"]`, `{"scopes":["catalog:write","*:read"]}`, "*:read,catalog:write", ""},
		"*:read to a plugin":     {`"scopes":["*:read"]`, `{"scopes":["core:read"]}`, "core:read", ""},
		"untick a permission":    {`"permissions":["workflows.run","workflows.view"]`, `{"permissions":["workflows.view"]}`, "", "workflows.view"},
		"limit to a permission":  {``, `{"permissions":["workflows.run"]}`, "", "workflows.run"},
	} {
		code, e, out := approve(tt.asked, tt.body)
		if code != 200 {
			t.Errorf("%s: %d %s", name, code, e)
			continue
		}
		perms := ""
		if out["permissions"] != nil {
			perms = list(out["permissions"])
		}
		if list(out["scopes"]) != tt.scopes || perms != tt.perms {
			t.Errorf("%s: scopes %v permissions %v", name, out["scopes"], out["permissions"])
		}
	}

	_, _, out := approve(`"expiresInDays":30`, `{"expiresInDays":7}`)
	if exp, _ := time.Parse(time.RFC3339, out["expires"].(string)); !exp.Equal(g.now.UTC().Truncate(time.Second).Add(7 * day)) {
		t.Errorf("shortened: expires %v", out["expires"])
	}

	for name, tt := range map[string]struct{ asked, body, want string }{
		"read to write":            {`"scopes":["catalog:read"]`, `{"scopes":["catalog:write"]}`, "more than the tool asked"},
		"another plugin":           {`"scopes":["catalog:write"]`, `{"scopes":["workflows:read"]}`, "more than the tool asked"},
		"a plugin to *":            {`"scopes":["catalog:write"]`, `{"scopes":["*:read"]}`, "more than the tool asked"},
		"*:read to *:write":        {`"scopes":["*:read"]`, `{"scopes":["*:write"]}`, "more than the tool asked"},
		"*:read to a plugin write": {`"scopes":["*:read"]`, `{"scopes":["catalog:write"]}`, "more than the tool asked"},
		"a plugin to core":         {`"scopes":["catalog:write"]`, `{"scopes":["core:read"]}`, "more than the tool asked"},
		"scopes to full":           {`"scopes":["catalog:read"]`, `{"scopes":[]}`, "empty scope list is full access"},
		"permissions to none":      {`"permissions":["workflows.run"]`, `{"permissions":[]}`, "empty permission list is no limit"},
		"another permission":       {`"permissions":["workflows.run"]`, `{"permissions":["workflows.view"]}`, "not one the tool asked for"},
		"longer":                   {`"expiresInDays":7`, `{"expiresInDays":8}`, "1 to 7 days"},
		"zero days":                {``, `{"expiresInDays":0}`, "1 to 30 days"},
		"unknown field":            {``, `{"name":"x"}`, "invalid JSON body"},
	} {
		if code, e, _ := approve(tt.asked, tt.body); code != 400 || !strings.Contains(e, tt.want) {
			t.Errorf("%s: %d %s", name, code, e)
		}
	}
}

func TestCLIAddressCapIPv6(t *testing.T) {
	g := newRig(t)
	p := newPKCE("six")
	for i := range maxLoginsPerAddr {
		g.start(startBody(flowDevice, p, "h", ""), "2001:db8:1:2::"+strconv.FormatInt(int64(i+1), 16))
	}
	// The same /64 is the same address.
	rec := g.do("POST", "/_kigumi/cap/cli-login.v1/start", startBody(flowDevice, p, "h", ""), nil, map[string]string{"X-Forwarded-For": "2001:db8:1:2:ffff::9"})
	if rec.Code != http.StatusTooManyRequests {
		t.Errorf("same /64: %d %s", rec.Code, rec.Body)
	}
	g.start(startBody(flowDevice, p, "h", ""), "2001:db8:1:3::1")
	// IPv4 addresses count each on its own.
	for range maxLoginsPerAddr {
		g.start(startBody(flowDevice, p, "h", ""), "192.0.2.1")
	}
	g.start(startBody(flowDevice, p, "h", ""), "192.0.2.2")
	for in, want := range map[string]string{"2001:db8:1:2:aaaa::1": "2001:db8:1:2::/64", "192.0.2.9": "192.0.2.9", "::ffff:192.0.2.9": "192.0.2.9", "": ""} {
		if got := addressKey(in); got != want {
			t.Errorf("addressKey(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCLIReplacesShown(t *testing.T) {
	g := newRig(t)
	details := func(as who, host string) loginItem {
		t.Helper()
		st := g.start(startBody(flowLoopback, newPKCE("rep"), host, ""), "192.0.2.1")
		rec := g.do("GET", "/api/tokens/cli/"+st.LoginID, "", &as, nil)
		var it loginItem
		json.Unmarshal(rec.Body.Bytes(), &it)
		return it
	}
	if it := details(alice, "laptop-7"); it.Replaces != nil {
		t.Errorf("nothing to replace: %+v", it.Replaces)
	}
	g.signIn(alice, "laptop-7")
	g.now = g.now.Add(time.Hour)
	tok := g.signIn(alice, "laptop-7")
	items, _ := listOf(t, g, "/api/tokens/tokens", alice)
	it := details(alice, "LAPTOP-7")
	if it.Replaces == nil || it.Replaces.ID != items[0].ID || it.Replaces.Name != "kigumi on laptop-7" || !it.Replaces.Created.Equal(g.now.UTC().Truncate(time.Second)) {
		t.Errorf("replaces %+v, want %+v", it.Replaces, items[0])
	}
	if it := details(alice, "desktop"); it.Replaces != nil {
		t.Errorf("another host: %+v", it.Replaces)
	}
	if it := details(bob, "laptop-7"); it.Replaces != nil {
		t.Errorf("someone else's: %+v", it.Replaces)
	}
	g.do("POST", "/_kigumi/cap/cli-login.v1/logout", `{"token":"`+tok+`"}`, nil, nil)
	if it := details(alice, "laptop-7"); it.Replaces != nil {
		t.Errorf("signed out: %+v", it.Replaces)
	}
	// Found by code, the same.
	g.signIn(alice, "box")
	st := g.start(startBody(flowDevice, newPKCE("rep"), "box", ""), "192.0.2.3")
	rec := g.do("POST", "/api/tokens/cli/lookup", `{"userCode":"`+st.UserCode+`"}`, &alice, nil)
	var found loginItem
	json.Unmarshal(rec.Body.Bytes(), &found)
	if found.Replaces == nil || found.Replaces.Name != "kigumi on box" {
		t.Errorf("lookup replaces %+v", found.Replaces)
	}
}

func TestCLIDeviceOff(t *testing.T) {
	g := newRig(t)
	g.s.applyConfig([]byte(`{"cliLogin":{"device":false}}`))
	p := newPKCE("off")
	rec := g.do("POST", "/_kigumi/cap/cli-login.v1/start", startBody(flowDevice, p, "h", ""), nil, nil)
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), "device sign-in is turned off here") || !strings.Contains(rec.Body.String(), "browser flow") {
		t.Errorf("device start: %d %s", rec.Code, rec.Body)
	}
	g.start(startBody(flowLoopback, p, "h", ""), "192.0.2.1")
	page := g.do("GET", "/tokens/device", "", &alice, nil).Body.String()
	if !strings.Contains(page, "Device sign-in is turned off") || strings.Contains(page, `id="code-form"`) {
		t.Errorf("device page: %s", page)
	}
	g.s.applyConfig([]byte(`{}`))
	if page := g.do("GET", "/tokens/device", "", &alice, nil).Body.String(); strings.Contains(page, "turned off") || !strings.Contains(page, `id="code-form"`) {
		t.Errorf("device page on: %s", page)
	}
	g.start(startBody(flowDevice, p, "h", ""), "192.0.2.1")
}

func TestCLIPagesWithoutPermission(t *testing.T) {
	g := newRig(t)
	g.core.perms = map[string]bool{bob.sub + " auth-token.cli-tokens.create": true}
	g.s.authz.Reset()
	for _, path := range []string{"/tokens/cli?login=x", "/tokens/device?code=WDJB-MJHT"} {
		if p := g.do("GET", path, "", &alice, nil).Body.String(); !strings.Contains(p, "Command-line sign-in isn't allowed") ||
			strings.Contains(p, `id="code-form"`) || !strings.Contains(p, `data-no-signin="true"`) {
			t.Errorf("%s without the permission: %s", path, p)
		}
		if p := g.do("GET", path, "", &bob, nil).Body.String(); strings.Contains(p, "isn't allowed") {
			t.Errorf("%s with it: %s", path, p)
		}
	}
	if p := g.do("GET", "/tokens/device", "", &bob, nil).Body.String(); !strings.Contains(p, `id="code-form"`) {
		t.Errorf("device page with it: %s", p)
	}
}

func TestCLILifetimeLimit(t *testing.T) {
	g := newRig(t)
	if err := g.s.applyConfig([]byte(`{"maxLifetimeDays":90,"defaultLifetimeDays":30,"cliLogin":{"maxLifetimeDays":14}}`)); err != nil {
		t.Fatal(err)
	}
	p := newPKCE("life")
	rec := g.do("POST", "/_kigumi/cap/cli-login.v1/start", startBody(flowDevice, p, "h", `"expiresInDays":15`), nil, nil)
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), "1 to 14 days") {
		t.Errorf("over the limit: %d %s", rec.Code, rec.Body)
	}
	// Asked for nothing: the shorter of defaultLifetimeDays and the limit.
	st := g.start(startBody(flowLoopback, p, "h", ""), "192.0.2.1")
	l, _ := g.s.logins.get(t.Context(), st.LoginID)
	if l.Days != 14 {
		t.Errorf("default days %d, want 14", l.Days)
	}
	g.s.applyConfig([]byte(`{"defaultLifetimeDays":7,"cliLogin":{"maxLifetimeDays":14}}`))
	st2 := g.start(startBody(flowLoopback, p, "h", ""), "192.0.2.1")
	if l, _ := g.s.logins.get(t.Context(), st2.LoginID); l.Days != 7 {
		t.Errorf("default days %d, want 7", l.Days)
	}
	// Lowered since: the card offers no more than the limit, and approving
	// more is refused.
	g.s.applyConfig([]byte(`{"cliLogin":{"maxLifetimeDays":10}}`))
	var it loginItem
	json.Unmarshal(g.do("GET", "/api/tokens/cli/"+st.LoginID, "", &alice, nil).Body.Bytes(), &it)
	if it.Days != 14 || it.MaxDays != 10 {
		t.Errorf("details days %d max %d", it.Days, it.MaxDays)
	}
	if rec := g.do("POST", "/api/tokens/cli/"+st.LoginID+"/approve", "", &alice, nil); rec.Code != 400 || !strings.Contains(rec.Body.String(), "1 to 10 days") {
		t.Errorf("approve over the limit: %d %s", rec.Code, rec.Body)
	}
	if rec := g.do("POST", "/api/tokens/cli/"+st.LoginID+"/approve", `{"expiresInDays":10}`, &alice, nil); rec.Code != 200 {
		t.Errorf("approve within the limit: %d %s", rec.Code, rec.Body)
	}
}

// TestCodeLettersInPage ties the code boxes of the device page to the user
// codes cli.go makes: the same letters and length, so a box never refuses
// a letter of a real code.
func TestCodeLettersInPage(t *testing.T) {
	js, err := os.ReadFile("web/cli.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`const CODE_LETTERS = "` + userCodeLetters + `";`, "const CODE_LEN = " + strconv.Itoa(userCodeLen) + ";"} {
		if !strings.Contains(string(js), want) {
			t.Errorf("cli.js lacks %s", want)
		}
	}
}

// The page says every outcome a loopback tool may send it back with, and
// takes no other.
func TestCLIResultsInPage(t *testing.T) {
	js, err := os.ReadFile("web/cli.js")
	if err != nil {
		t.Fatal(err)
	}
	block := regexp.MustCompile(`(?s)const RESULTS = \{(.*?)\n\};`).FindSubmatch(js)
	if block == nil {
		t.Fatal("cli.js has no RESULTS")
	}
	var keys []string
	for _, m := range regexp.MustCompile(`(?m)^  "?([a-z-]+)"?:`).FindAllSubmatch(block[1], -1) {
		keys = append(keys, string(m[1]))
	}
	if !slices.Equal(keys, cliResults) {
		t.Errorf("cli.js RESULTS = %v, cliResults = %v", keys, cliResults)
	}
	g := newRig(t)
	for _, tc := range []struct{ q, want string }{{"signed-in", "signed-in"}, {"denied", "denied"}, {"failed", "failed"}, {"<b>", ""}, {"", ""}} {
		p := g.do("GET", "/tokens/cli?result="+url.QueryEscape(tc.q), "", &alice, nil).Body.String()
		if !strings.Contains(p, `data-result="`+tc.want+`"`) {
			t.Errorf("result %q: page lacks data-result=%q", tc.q, tc.want)
		}
	}
}
