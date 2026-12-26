package main

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/shortlived"
	records "kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store/storetest"
)

// openReplica opens a store of its own on the schema at url.
func openReplica(t *testing.T, url string) *records.DB {
	t.Helper()
	return (&storetest.Env{Engine: records.Postgres, Opts: records.Options{URL: url, Migrations: migrations}}).Open(t)
}

// atOnce has each replica do something several times at once, and answers how
// many got which status.
func atOnce(replicas []*testEnv, do func(*testEnv) *httptest.ResponseRecorder) map[int]int {
	got := map[int]int{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			rec := do(replicas[i%len(replicas)])
			mu.Lock()
			defer mu.Unlock()
			got[rec.Code]++
		})
	}
	wg.Wait()
	return got
}

// A sign-in started at one replica ends at another, once.
func TestSignInAcrossReplicas(t *testing.T) {
	url := storetest.Schema(t)
	env := newTestEnv(t, nil)
	a, b := env.replicaOn(openReplica(t, url), nil), env.replicaOn(openReplica(t, url), nil)
	code, state := env.idp.authorize(a.startLogin("L1"), nil, nil)
	callback := "/oidc/callback?code=" + code + "&state=" + state
	if rec := b.do("GET", callback, nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	failed(t, a.do("GET", callback, nil), 400, "expired")

	code, state = env.idp.authorize(b.startLogin("L2"), nil, nil)
	got := atOnce([]*testEnv{a, b}, func(e *testEnv) *httptest.ResponseRecorder {
		return e.do("GET", "/oidc/callback?code="+code+"&state="+state, nil)
	})
	if got[http.StatusSeeOther] != 1 || got[http.StatusBadRequest] != 7 {
		t.Errorf("one sign-in finished at both: %v", got)
	}

	// One that asks for a new sign-in still does at the other replica.
	loc := a.do("GET", "/oidc/login?login=L3&reauth=1", nil).Header().Get("Location")
	code, state = env.idp.authorize(loc, map[string]any{"auth_time": env.clock().Add(-time.Hour).Unix()}, nil)
	failed(t, b.do("GET", "/oidc/callback?code="+code+"&state="+state, nil), 403, "did not ask you to sign in again")

	// The state that finishes a sign-in is not in the database.
	state = mustQuery(t, a.startLogin("L4")).Get("state")
	var key, value string
	if err := a.s.db.Row(t.Context(), `SELECT key, value FROM short_lived WHERE kind = 'flow'`, nil, &key, &value); err != nil || state == "" || strings.Contains(key+value, state) {
		t.Errorf("%s %s %v", key, value, err)
	}

	// The limit counts over both.
	a.s.flows.kept, b.s.flows.kept = shortlived.New(a.s.db, "few", 2), shortlived.New(b.s.db, "few", 2)
	a.startLogin("L5")
	b.startLogin("L6")
	c := env.replicaOn(openReplica(t, url), nil)
	c.s.flows.kept = shortlived.New(c.s.db, "few", 2)
	failed(t, c.do("GET", "/oidc/login?login=L7", nil), 503, "Too many sign-ins")
}

// A logout token works once, at one replica.
func TestLogoutAcrossReplicas(t *testing.T) {
	url := storetest.Schema(t)
	env := newTestEnv(t, nil)
	a, b := env.replicaOn(openReplica(t, url), nil), env.replicaOn(openReplica(t, url), nil)
	h := a.handle(map[string]any{"sid": "s1"})
	tok := env.logoutToken(map[string]any{"sid": "s1"}, nil)
	got := atOnce([]*testEnv{a, b}, func(e *testEnv) *httptest.ResponseRecorder { return e.backchannel(tok) })
	if got[200] != 1 || got[200]+got[400]+got[503] != 8 {
		t.Errorf("one logout token used at both: %v", got)
	}
	if ended := env.core.ended(); len(ended) != 1 || ended[0] != h {
		t.Errorf("ended %v", ended)
	}
	for _, e := range []*testEnv{a, b} {
		if rec := e.backchannel(tok); rec.Code != 400 || !strings.Contains(rec.Body.String(), "used already") {
			t.Errorf("again: %d %s", rec.Code, rec.Body)
		}
	}
	// A replica whose clock is behind takes the token for longer.
	env.advance(2*time.Minute + clockSkew) // the token's exp, with leeway
	if err := b.s.seen.start(t.Context(), jtiOf(t, tok)); !errors.Is(err, errLogoutUsed) {
		t.Errorf("forgotten while another replica could still take it: %v", err)
	}
}

// A replica that stops with a logout token half done leaves it to be sent
// again, and what is full or not known is no used token.
func TestLogoutSentAgain(t *testing.T) {
	env := newTestEnv(t, nil)
	h := env.handle(map[string]any{"sid": "s1"})
	tok := env.logoutToken(map[string]any{"sid": "s1"}, nil)
	if err := env.s.seen.start(t.Context(), jtiOf(t, tok)); err != nil {
		t.Fatal(err)
	}
	if rec := env.backchannel(tok); rec.Code != 503 || rec.Header().Get("Retry-After") == "" {
		t.Errorf("while another works on it: %d %s", rec.Code, rec.Body)
	}
	env.advance(logoutFor)
	if rec := env.backchannel(tok); rec.Code != 200 {
		t.Errorf("sent again: %d %s", rec.Code, rec.Body)
	}
	if got := env.check("user:default/carol", h); got != nobody {
		t.Errorf("still signed in: %s", got)
	}
	env.s.seen.kept = shortlived.New(env.s.db, "logout", 1)
	env.s.seen.kept.Now = env.clock
	if rec := env.backchannel(env.logoutToken(map[string]any{"sid": "s1", "jti": "another"}, nil)); rec.Code != 503 {
		t.Errorf("full: %d %s", rec.Code, rec.Body)
	}
}

func jtiOf(t *testing.T, tok string) string {
	t.Helper()
	b, err := b64.DecodeString(strings.Split(tok, ".")[1])
	if err != nil {
		t.Fatal(err)
	}
	_, s, _ := strings.Cut(string(b), `"jti":"`)
	s, _, _ = strings.Cut(s, `"`)
	if s == "" {
		t.Fatal("no jti")
	}
	return s
}

// One refresh token is redeemed once, whichever replicas are asked.
func TestRefreshAcrossReplicas(t *testing.T) {
	url := storetest.Schema(t)
	key := keyFile(t, "k")
	env := newTestEnv(t, nil)
	with := map[string]any{"lookup": true, "keyFile": key}
	a, b := env.replicaOn(openReplica(t, url), with), env.replicaOn(openReplica(t, url), with)
	a.handle(nil)
	got := atOnce([]*testEnv{a, b}, func(e *testEnv) *httptest.ResponseRecorder {
		return e.doBody("POST", "/_kigumi/cap/auth.v1/user", `{"sub":"user:default/carol"}`, nil)
	})
	if got[200] != 8 {
		t.Errorf("%v", got)
	}
	if code, body := b.lookup("user:default/carol"); code != 200 || body != carol {
		t.Errorf("%d %s", code, body)
	}
}

func keyFile(t *testing.T, of string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(p, []byte(strings.Repeat(of, 32)), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// A replica with a key the others don't know keeps out until that is put right,
// and touches nobody's refresh token.
func TestOtherKey(t *testing.T) {
	url := storetest.Schema(t)
	env := newTestEnv(t, nil)
	good, bad := keyFile(t, "g"), keyFile(t, "b")
	lookup := func(more map[string]any) map[string]any {
		m := map[string]any{"lookup": true}
		for k, v := range more {
			m[k] = v
		}
		return m
	}
	a := env.replicaOn(openReplica(t, url), lookup(map[string]any{"keyFile": good}))
	h := a.handle(nil)
	health := func(e *testEnv, code int, text string) {
		t.Helper()
		if rec := e.do("GET", "/_kigumi/health", nil); rec.Code != code || !strings.Contains(rec.Body.String(), text) {
			t.Errorf("health %d %s, want %d %q", rec.Code, rec.Body, code, text)
		}
	}
	grants := func() (s string) {
		t.Helper()
		err := a.s.db.Each(t.Context(), `SELECT person, key_id, updated, claim FROM grants`, nil, func(scan func(...any) error) error {
			var p, k, c string
			var u int64
			err := scan(&p, &k, &u, &c)
			s += fmt.Sprintln(p, k, u, c)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	before := grants()

	// b makes a key of its own in its data directory.
	b := env.replicaOn(openReplica(t, url), lookup(nil))
	health(a, 200, `"KeyShared","status":"True"`)
	health(b, 503, "Set keyFile, and give every replica the same file.")
	b.s.configure(t, func() map[string]any { b.cfg["keyFile"] = bad; return b.cfg }())
	health(b, 503, "Give every replica the same file.")
	b.s.checkGrants(t.Context())
	if _, ok := b.s.health.Get(grantsReadable); ok {
		t.Error("says that people's grants can't be read")
	}
	if rec := b.doBody("POST", "/_kigumi/cap/auth.v1/user", `{"sub":"user:default/carol"}`, nil); rec.Code != 503 {
		t.Errorf("lookup: %d %s", rec.Code, rec.Body)
	}
	failed(t, b.do("GET", "/oidc/login?login=L1", nil), 503, "Sign-in is unavailable")
	code, state := env.idp.authorize(a.startLogin("L2"), nil, nil)
	failed(t, b.do("GET", "/oidc/callback?code="+code+"&state="+state, nil), 503, "Sign-in is unavailable")
	env.advance(2 * time.Hour) // the provider would be asked
	if got := b.check("user:default/carol", h); got != carol {
		t.Errorf("an open session ended: %s", got)
	}
	if after := grants(); after != before {
		t.Errorf("grants were changed:\n%s\n%s", before, after)
	}

	// Put right, it serves; without lookup there is no key to share.
	b.cfg["keyFile"] = good
	b.s.configure(t, b.cfg)
	health(b, 200, `"KeyShared","status":"True"`)
	if code, body := b.lookup("user:default/carol"); code != 200 || body != carol {
		t.Errorf("lookup: %d %s", code, body)
	}
	delete(b.cfg, "keyFile")
	delete(b.cfg, "lookup")
	b.s.configure(t, b.cfg)
	if rec := b.do("GET", "/_kigumi/health", nil); rec.Code != 200 || strings.Contains(rec.Body.String(), "KeyShared") {
		t.Errorf("without lookup: %d %s", rec.Code, rec.Body)
	}
}
