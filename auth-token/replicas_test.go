package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Replicas of the plugin on one database: what one starts another finishes,
// what works once works once at all of them together.

func (g *rig) lookup(w who, code string) int {
	g.t.Helper()
	return g.do("POST", "/api/tokens/cli/lookup", `{"userCode":"`+code+`"}`, &w, nil).Code
}

// at has n requests go to a and b in turn, all at once.
func at(a, b *rig, n int, do func(i int, g *rig)) {
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() { do(i, []*rig{a, b}[i%2]) })
	}
	wg.Wait()
}

func TestReplicasLoopback(t *testing.T) {
	a, b := newRig(t).replicas(`{}`)
	a.s.logins.now, b.s.logins.now = nil, nil // by the database's clock
	p := newPKCE("two")
	st := a.start(startBody(flowLoopback, p, "laptop-7", ""), "192.0.2.7")
	if code, e, _ := b.tokenFor(st.LoginID, p, ""); e != "authorization_pending" {
		t.Fatalf("at the other: %d %s", code, e)
	}

	// Approved once.
	var approved atomic.Int32
	var redirect atomic.Value
	at(a, b, 6, func(_ int, g *rig) {
		rec := g.do("POST", "/api/tokens/cli/"+st.LoginID+"/approve", "", &alice, nil)
		switch rec.Code {
		case http.StatusOK:
			approved.Add(1)
			var out struct{ Redirect string }
			json.Unmarshal(rec.Body.Bytes(), &out)
			redirect.Store(out.Redirect)
		case http.StatusConflict:
		default:
			t.Errorf("approve: %d %s", rec.Code, rec.Body)
		}
	})
	if approved.Load() != 1 {
		t.Fatalf("approved %d times", approved.Load())
	}
	u, _ := url.Parse(redirect.Load().(string))
	code := u.Query().Get("code")

	var kept strings.Builder
	a.s.db.Each(t.Context(), `SELECT id || record FROM cli_logins`, nil, func(scan func(...any) error) error {
		var s string
		err := scan(&s)
		kept.WriteString(s)
		return err
	})
	if s := kept.String(); s == "" || strings.Contains(s, st.LoginID) || strings.Contains(s, code) || strings.Contains(s, p.verifier) {
		t.Errorf("the database holds what finishes the login: %s", s)
	}

	// Redeemed once.
	var given atomic.Int32
	at(a, b, 6, func(_ int, g *rig) {
		switch status, e, _ := g.tokenFor(st.LoginID, p, code); {
		case status == http.StatusOK:
			given.Add(1)
		case e != "invalid_grant":
			t.Errorf("token: %d %s", status, e)
		}
	})
	if given.Load() != 1 {
		t.Errorf("given %d times", given.Load())
	}
}

func TestReplicasDevice(t *testing.T) {
	g := newRig(t)
	a, b := g.replicas(`{}`)
	p := newPKCE("dev2")
	st := a.start(startBody(flowDevice, p, "box", ""), "192.0.2.7")
	want := func(c *rig, code string) {
		t.Helper()
		if _, e, _ := c.tokenFor(st.LoginID, p, ""); e != code {
			t.Errorf("poll: %q, want %s", e, code)
		}
	}
	want(a, "authorization_pending")
	g.now = g.now.Add(2 * time.Second)
	want(b, "slow_down")
	g.now = g.now.Add(6 * time.Second)
	want(a, "slow_down") // the interval b made longer
	var kept string
	if err := a.s.db.Row(t.Context(), `SELECT id || record FROM cli_logins`, nil, &kept); err != nil || strings.Contains(kept, strings.ReplaceAll(st.UserCode, "-", "")) ||
		strings.Contains(kept, st.LoginID) || strings.Contains(kept, digest(strings.ReplaceAll(st.UserCode, "-", ""))) {
		t.Errorf("the database gives the user code away: %s %v", kept, err)
	}
	if c := b.lookup(alice, st.UserCode); c != 200 {
		t.Fatalf("lookup at the other: %d", c)
	}
	b.answerAs(alice, st.LoginID, "approve")
	if code, e, _ := a.tokenFor(st.LoginID, p, ""); code != 200 {
		t.Errorf("token: %d %s", code, e)
	}

	// Expired: said so for a while, then deleted.
	st = a.start(startBody(flowDevice, p, "box", ""), "192.0.2.7")
	g.now = g.now.Add(loginTTL)
	if c := b.lookup(alice, st.UserCode); c != http.StatusGone {
		t.Errorf("expired: %d", c)
	}
	want(b, "expired_token")
	a.start(startBody(flowDevice, p, "box", ""), "192.0.2.7")
	b.lookup(alice, "BBBB-BBBB")
	g.now = g.now.Add(2*loginTTL + time.Second)
	if err := b.s.logins.sweep(t.Context()); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := a.s.db.Row(t.Context(), `SELECT (SELECT count(*) FROM cli_logins) + (SELECT count(*) FROM cli_login_fails)`, nil, &n); err != nil || n != 0 {
		t.Errorf("%d rows left: %v", n, err)
	}
}

func TestReplicasLoginLimits(t *testing.T) {
	a, b := newRig(t).replicas(`{}`)
	p := newPKCE("lim2")
	var started, busy atomic.Int32
	at(a, b, maxLoginsPerAddr+6, func(_ int, g *rig) {
		switch rec := g.do("POST", "/_kigumi/cap/cli-login.v1/start", startBody(flowDevice, p, "h", ""), nil, map[string]string{"X-Forwarded-For": "192.0.2.1"}); rec.Code {
		case http.StatusOK:
			started.Add(1)
		case http.StatusTooManyRequests:
			busy.Add(1)
		default:
			t.Errorf("start: %d %s", rec.Code, rec.Body)
		}
	})
	if started.Load() != maxLoginsPerAddr || busy.Load() != 6 {
		t.Errorf("%d started, %d refused", started.Load(), busy.Load())
	}

	var wrong, limited atomic.Int32
	at(a, b, maxLookupFails+6, func(_ int, g *rig) {
		switch c := g.lookup(alice, "AAAA-AAAA"); c {
		case http.StatusNotFound:
			wrong.Add(1)
		case http.StatusTooManyRequests:
			limited.Add(1)
		default:
			t.Errorf("lookup: %d", c)
		}
	})
	if wrong.Load() != maxLookupFails || limited.Load() != 6 {
		t.Errorf("%d wrong codes taken, %d refused", wrong.Load(), limited.Load())
	}
	if c := b.lookup(bob, "AAAA-AAAA"); c != http.StatusNotFound {
		t.Errorf("someone else: %d", c)
	}
}

func TestReplicasExchange(t *testing.T) {
	g := newIssuerRig(t, "")
	a, b := g.replicas(fmt.Sprintf(`{"federation":{"issuers":[{"issuer":%q,"name":"ci","audience":%q}]}}`, g.iss.URL, testAudience))
	exchange := func(c *rig, sub, account string) (int, string) {
		body, _ := json.Marshal(map[string]string{"subjectToken": sub, "serviceAccount": account})
		rec := c.do("POST", exchangePath, string(body), nil, nil)
		return rec.Code, errCode(t, rec)
	}
	sub := g.subject(nil)
	// Refused for its account, it may be tried again, at any replica.
	if c, e := exchange(a, sub, "serviceaccount:default/none"); c != 400 || e != "invalid_grant" {
		t.Fatalf("no account: %d %s", c, e)
	}
	var ok atomic.Int32
	at(a, b, 6, func(_ int, c *rig) {
		switch code, e := exchange(c, sub, botSub); {
		case code == http.StatusOK:
			ok.Add(1)
		case e != "invalid_grant":
			t.Errorf("exchange: %d %s", code, e)
		}
	})
	if ok.Load() != 1 {
		t.Errorf("exchanged %d times", ok.Load())
	}
	g.now = g.now.Add(5*time.Minute + clockSkew - time.Second) // the last moment it is taken
	if c, e := exchange(b, sub, botSub); c != 400 || e != "invalid_grant" {
		t.Errorf("exchanged again: %d %s", c, e)
	}
	b.s.db.Close()
	if c, e := exchange(b, g.subject(nil), botSub); c != 503 || e != "unavailable" {
		t.Errorf("without the database: %d %s", c, e)
	}
}

// With the database away nothing is said to be unknown, expired or done.
func TestLoginStoreDown(t *testing.T) {
	g := newRig(t)
	p := newPKCE("down")
	st := g.start(startBody(flowLoopback, p, "h", ""), "192.0.2.7")
	dev := g.start(startBody(flowDevice, p, "h", ""), "192.0.2.7")
	g.s.db.Close()
	for _, c := range []struct {
		method, path, body, code string
		as                       *who
	}{
		{"POST", "/_kigumi/cap/cli-login.v1/start", startBody(flowDevice, p, "h", ""), "unavailable", nil},
		{"POST", "/_kigumi/cap/cli-login.v1/token", `{"loginId":"` + st.LoginID + `","codeVerifier":"` + p.verifier + `"}`, "unavailable", nil},
		{"GET", "/api/tokens/cli/" + st.LoginID, "", "store_unavailable", &alice},
		{"POST", "/api/tokens/cli/lookup", `{"userCode":"` + dev.UserCode + `"}`, "store_unavailable", &alice},
		{"POST", "/api/tokens/cli/" + st.LoginID + "/approve", "", "store_unavailable", &alice},
		{"POST", "/api/tokens/cli/" + st.LoginID + "/deny", "", "store_unavailable", &alice},
	} {
		if rec := g.do(c.method, c.path, c.body, c.as, nil); rec.Code != 503 || errCode(t, rec) != c.code {
			t.Errorf("%s %s: %d %s", c.method, c.path, rec.Code, rec.Body)
		}
	}
}

// A replica with a key of its own serves nothing, and the others go on. A key
// is changed one replica at a time, with tokens and logins working at each.
func TestReplicasKey(t *testing.T) {
	g := newRig(t)
	file := func(c string) string {
		f := filepath.Join(g.dir, c)
		if err := os.WriteFile(f, []byte(strings.Repeat(c, 64)), 0o600); err != nil {
			t.Fatal(err)
		}
		return f
	}
	old, next, other := file("o"), file("n"), file("x")
	config := func(c *rig, current string, accepted ...string) {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{"keyFile": current, "previousKeyFiles": append([]string{}, accepted...)})
		if err := c.s.applyConfig(raw); err != nil {
			t.Fatal(err)
		}
	}
	raw, _ := json.Marshal(map[string]string{"keyFile": old})
	a, b := g.replicas(string(raw))
	tok, _ := a.create(alice, `{}`)
	p := newPKCE("key")

	config(b, other)
	if rec := b.do("GET", "/_kigumi/health", "", nil, nil); rec.Code != 503 || !strings.Contains(rec.Body.String(), "KeyShared") {
		t.Errorf("health: %d %s", rec.Code, rec.Body)
	}
	for path, body := range map[string]string{
		"/_kigumi/cap/auth.v1/authenticate": `{"method":"GET","path":"/","host":"h","headers":{"Authorization":["Bearer ` + tok + `"]}}`,
		"/_kigumi/cap/cli-login.v1/start":   startBody(flowDevice, p, "h", ""),
		"/_kigumi/cap/cli-login.v1/logout":  `{"token":"` + tok + `"}`,
	} {
		if rec := b.do("POST", path, body, nil, nil); rec.Code != 503 {
			t.Errorf("%s with another key: %d %s", path, rec.Code, rec.Body)
		}
	}
	if rec := b.do("POST", "/api/tokens/tokens", `{}`, &alice, nil); rec.Code != 503 {
		t.Errorf("create with another key: %d %s", rec.Code, rec.Body)
	}
	if rec := a.do("GET", "/_kigumi/health", "", nil, nil); rec.Code != 200 || a.authenticate("Bearer "+tok) != alice.sub {
		t.Errorf("the replica with the right key: %d %s", rec.Code, rec.Body)
	}

	// Each step at one replica, then the other, each replica making a token and
	// a login that the other takes.
	step := func(name string) {
		t.Helper()
		for i, c := range []*rig{a, b} {
			o := []*rig{b, a}[i]
			tok, id := c.create(alice, `{}`)
			for _, x := range []*rig{o, c, o} {
				if x.authenticate("Bearer "+tok) != alice.sub {
					t.Errorf("%s: a token does not work", name)
				}
			}
			c.do("DELETE", "/api/tokens/tokens/"+id, "", &alice, nil)
			st := c.start(startBody(flowDevice, p, "h", ""), "192.0.2."+fmt.Sprint(i))
			if code := o.lookup(alice, st.UserCode); code != 200 {
				t.Errorf("%s: a login is not found: %d", name, code)
			}
			o.tokenFor(st.LoginID, newPKCE("no"), "") // ends it
		}
	}
	config(b, old)
	step("one key")
	config(a, old, next)
	step("accepted at one")
	config(b, old, next)
	step("accepted at both")
	config(a, next, old)
	step("current at one")
	config(b, next, old)
	step("current at both")
	if a.authenticate("Bearer "+tok) != alice.sub {
		t.Error("the first token does not work")
	}
}
