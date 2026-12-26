package main

import (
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

func TestSignins(t *testing.T) {
	storetest.Run(t, migrations, func(t *testing.T, e *storetest.Env) {
		ctx, now := t.Context(), time.Unix(1_700_000_000, 0)
		st := &signinStore{db: e.Open(t), now: func() time.Time { return now }}
		add := func(user, sub, sid string, ttl time.Duration) string {
			t.Helper()
			h, err := st.create(ctx, signin{User: user, Subject: sub, SID: sid, IDToken: "a\x00b", Expires: now.Add(ttl)})
			if err != nil {
				t.Fatal(err)
			}
			return h
		}
		a1, a2, b := add("alice", "1", "s1", time.Hour), add("alice", "1", "s2", time.Minute), add("bob", "2", "", time.Hour)
		if s, ok, err := st.get(ctx, a1); err != nil || !ok || s.User != "alice" || s.IDToken != "a\x00b" {
			t.Fatal(s, ok, err)
		}
		if err := st.update(ctx, a1, signin{User: "alice", Name: "Alice", Subject: "1", SID: "s1", Expires: now.Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
		if s, _, _ := st.get(ctx, a1); s.Name != "Alice" {
			t.Errorf("not updated: %+v", s)
		}
		if out, err := st.removeMatching(ctx, "", ""); err != nil || len(out) != 0 {
			t.Errorf("a token that names no one ended %v %v", out, err)
		}
		if out, err := st.removeMatching(ctx, "1", "s1"); err != nil || len(out) != 1 || out[0] != a1 {
			t.Errorf("by both: %v %v", out, err)
		}
		now = now.Add(time.Minute)
		if _, ok, err := st.get(ctx, a2); ok || err != nil {
			t.Errorf("expired: %v %v", ok, err)
		}
		if err := st.expire(ctx); err != nil {
			t.Fatal(err)
		}
		if _, had, err := st.remove(ctx, a2); had || err != nil {
			t.Errorf("expired and kept: %v", err)
		}
		if s, had, err := st.remove(ctx, b); !had || err != nil || s.User != "bob" {
			t.Errorf("remove: %+v %v %v", s, had, err)
		}
	})
}

// Of accounts that come with one new user name at once, one gets it.
func TestSubjects(t *testing.T) {
	storetest.Run(t, migrations, func(t *testing.T, e *storetest.Env) {
		ctx := t.Context()
		st := &subjectStore{db: e.Open(t), now: time.Now}
		var mu sync.Mutex
		var in []string
		var wg sync.WaitGroup
		for _, sub := range []string{"1", "2", "3", "4"} {
			wg.Go(func() {
				ok, err := st.bind(ctx, "carol", sub)
				if err != nil {
					t.Error(err)
				}
				if ok {
					mu.Lock()
					in = append(in, sub)
					mu.Unlock()
				}
			})
		}
		wg.Wait()
		if len(in) != 1 {
			t.Fatalf("got the name: %v", in)
		}
		if ok, err := st.bind(ctx, "carol", in[0]); !ok || err != nil {
			t.Errorf("again: %v %v", ok, err)
		}
		if ok, _ := st.bind(ctx, "dave", "5\x00"); ok {
			t.Error("took an account id that can't be kept as it is")
		}
		if had, err := st.release(ctx, "carol"); !had || err != nil {
			t.Errorf("release: %v %v", had, err)
		}
		if had, err := st.release(ctx, "carol"); had || err != nil {
			t.Errorf("release again: %v %v", had, err)
		}
	})
}

func TestGrants(t *testing.T) {
	storetest.Run(t, migrations, func(t *testing.T, e *storetest.Env) {
		ctx, db := t.Context(), e.Open(t)
		now := time.Unix(1_700_000_000, 0)
		clock := func() time.Time { return now }
		old, cur := newSealKey([]byte(strings.Repeat("a", 32))), newSealKey([]byte(strings.Repeat("b", 32)))
		one := &grantStore{db: db, now: clock, shared: shortlived.NewSharedKey(db, "one")}
		two := &grantStore{db: db, now: clock, shared: shortlived.NewSharedKey(db, "two")}
		one.setKeys([]sealKey{old})
		two.setKeys([]sealKey{cur, old})
		put := func(st *grantStore, rt, claim string) {
			t.Helper()
			if err := st.put(ctx, "carol", "1", rt, identity{Name: "Carol", Groups: []string{"dev"}}, claim); err != nil {
				t.Fatal(err)
			}
		}
		put(one, "rt-1", "")
		if g, rt, ok, err := two.get(ctx, "carol"); err != nil || !ok || rt != "rt-1" || g.Name != "Carol" || g.Subject != "1" || !g.Updated.Equal(now) {
			t.Fatalf("under a previous key: %+v %q %v %v", g, rt, ok, err)
		}
		// A claim keeps others waiting, until it is over or too old.
		c, err := two.claim(ctx, "carol")
		if err != nil || c == "" {
			t.Fatal(c, err)
		}
		got := make(chan string)
		go func() {
			c, err := one.claim(ctx, "carol")
			if err != nil {
				t.Error(err)
			}
			got <- c
		}()
		select {
		case <-got:
			t.Fatal("two have the claim")
		case <-time.After(3 * claimPoll):
		}
		put(two, "rt-2", c)
		c2 := <-got
		// What moved to the new key can't be read with the old one alone.
		if _, _, ok, err := one.get(ctx, "carol"); ok || err != nil {
			t.Errorf("read without its key: %v", err)
		}
		if n, err := one.unreadable(ctx); n != 1 || err != nil {
			t.Errorf("unreadable: %d %v", n, err)
		}
		if n, err := two.unreadable(ctx); n != 0 || err != nil {
			t.Errorf("unreadable: %d %v", n, err)
		}
		// A sign-in ends the claim, and what the claim's owner learnt then
		// changes nothing.
		put(two, "rt-3", "")
		put(two, "rt-late", c2)
		if had, err := two.remove(ctx, "carol", c2); had || err != nil {
			t.Errorf("dropped the new sign-in's grant: %v", err)
		}
		if _, rt, _, _ := two.get(ctx, "carol"); rt != "rt-3" {
			t.Errorf("%q", rt)
		}
		if c, err := two.claim(ctx, "nobody"); c != "" || err != nil {
			t.Errorf("claimed nothing: %q %v", c, err)
		}
	})
}

// Two replicas of the plugin asked about one user at once never spend one
// refresh token twice.
func TestRefreshOnce(t *testing.T) {
	env := newTestEnv(t, map[string]any{"lookup": true})
	env.handle(nil)
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			if code, body := env.lookup("user:default/carol"); code != 200 || body != carol {
				t.Errorf("%d %s", code, body)
			}
		})
	}
	wg.Wait()
}

// A replica without the key says so in its health.
func TestGrantsReadable(t *testing.T) {
	env := newTestEnv(t, map[string]any{"lookup": true})
	env.handle(nil)
	env.s.checkGrants(t.Context())
	if c, ok := env.s.health.Get(grantsReadable); !ok || c.Status != "True" {
		t.Errorf("%+v", c)
	}
	os.WriteFile(filepath.Join(env.dir, defaultKeyFile), []byte(strings.Repeat("x", 32)), 0o600)
	cfg := `{"issuer":"` + env.idp.url() + `","clientId":"kigumi","clientSecretFile":"` + env.secretFile() + `"`
	if err := env.s.applyConfig([]byte(cfg + `,"lookup":true}`)); err != nil {
		t.Fatal(err)
	}
	env.s.checkGrants(t.Context())
	if c, _ := env.s.health.Get(grantsReadable); c.Status != "False" {
		t.Errorf("%+v", c)
	}
	if err := env.s.applyConfig([]byte(cfg + `}`)); err != nil {
		t.Fatal(err)
	}
	env.s.checkGrants(t.Context())
	if _, ok := env.s.health.Get(grantsReadable); ok {
		t.Error("said without lookup")
	}
}

// With the database away nobody is taken for signed out, and nobody signs in.
func TestStoreDown(t *testing.T) {
	env := newTestEnv(t, map[string]any{"lookup": true})
	h := env.handle(nil)
	db, err := records.Open(t.Context(), records.Options{URL: "postgres://127.0.0.1:1/none", Migrations: migrations})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, lookup := range []bool{true, false} {
		code, state := env.idp.authorize(env.startLogin("L9"), nil, nil)
		down := env.replicaOn(db, map[string]any{"lookup": lookup})
		body := `{"sub":"user:default/carol","externalId":"` + h + `"}`
		for _, p := range []string{"session", "logout", "user"} {
			if p == "user" && !lookup {
				continue
			}
			rec := down.doBody("POST", "/_kigumi/cap/auth.v1/"+p, body, nil)
			if rec.Code != 503 || !strings.Contains(rec.Body.String(), "store_unavailable") {
				t.Errorf("%s: %d %s", p, rec.Code, rec.Body)
			}
		}
		failed(t, down.do("GET", "/oidc/login?login=L9", nil), 503, "Sign-in is unavailable")
		callback := "/oidc/callback?code=" + code + "&state=" + state
		failed(t, down.do("GET", callback, nil), 503, "Sign-in is unavailable")
		if text := down.do("GET", "/_kigumi/metrics", nil).Body.String(); !strings.Contains(text, `auth_oidc_callbacks_total{result="store_unavailable"} 1`) {
			t.Error("not counted as store_unavailable")
		}
		// The provider can send a logout again once the database is back.
		tok := env.logoutToken(map[string]any{"sid": "x"}, nil)
		for range 2 {
			if rec := down.backchannel(tok); rec.Code != 503 {
				t.Errorf("back-channel logout: %d %s", rec.Code, rec.Body)
			}
		}
		// And the sign-in can be finished then.
		if rec := env.do("GET", callback, nil); rec.Code != 303 {
			t.Errorf("once it is back: %d %s", rec.Code, rec.Body)
		}
	}
}
