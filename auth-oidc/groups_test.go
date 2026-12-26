package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// The groups claim is handed over in the sign-in, the session check and the
// user lookup: as the provider's ids, or as kigumi group names.
func TestGroups(t *testing.T) {
	ticketGroups := func(env *testEnv) string {
		id, _ := env.core.lastTicket()["identity"].(map[string]any)
		return fmt.Sprint(id["groups"], id["idpGroups"])
	}
	t.Run("mapped", func(t *testing.T) {
		env := newTestEnv(t, map[string]any{"groups": map[string]any{"claim": "groups"}, "lookup": true})
		h := env.handle(map[string]any{"groups": []any{"9f2c-1", "Platform Team", "a,b", 7}})
		if got := ticketGroups(env); got != "<nil> [9f2c-1 Platform Team]" {
			t.Errorf("ticket %s", got)
		}
		if got := env.check("user:default/carol", h); !strings.Contains(got, `"idpGroups":["9f2c-1","Platform Team"]`) {
			t.Errorf("session check %s", got)
		}
		// A lookup takes them from the refreshed ID token...
		env.idp.setRefreshClaim("groups", []any{"new-1"})
		if _, body := env.lookup("user:default/carol"); !strings.Contains(body, `"idpGroups":["new-1"]`) {
			t.Errorf("lookup %s", body)
		}
		// ...and keeps the last ones when it comes without one.
		env.idp.noIDOnRefresh = true
		if _, body := env.lookup("user:default/carol"); !strings.Contains(body, `"idpGroups":["new-1"]`) {
			t.Errorf("lookup without ID token %s", body)
		}
	})
	t.Run("names", func(t *testing.T) {
		env := newTestEnv(t, map[string]any{"groups": map[string]any{"claim": "groups", "as": "names"}})
		env.handle(map[string]any{"groups": []any{"Dev", "ops", "Platform Team", "dev"}})
		if got := ticketGroups(env); got != "[dev ops] <nil>" {
			t.Errorf("ticket %s", got)
		}
	})
	t.Run("too many or left out", func(t *testing.T) {
		env := newTestEnv(t, map[string]any{"groups": map[string]any{"claim": "groups"}})
		many := make([]any, 501)
		for i := range many {
			many[i] = fmt.Sprint("g", i)
		}
		env.handle(map[string]any{"groups": many})
		if got := ticketGroups(env); got != "<nil> <nil>" {
			t.Errorf("too many: %s", got)
		}
		env.handle(map[string]any{"groups": nil, "_claim_names": map[string]any{"groups": "src1"}})
		if got := ticketGroups(env); got != "<nil> <nil>" {
			t.Errorf("overage: %s", got)
		}
	})
	t.Run("off", func(t *testing.T) {
		env := newTestEnv(t, nil)
		env.handle(map[string]any{"groups": []any{"dev"}})
		if got := ticketGroups(env); got != "<nil> <nil>" {
			t.Errorf("ticket %s", got)
		}
	})
	t.Run("config", func(t *testing.T) {
		s := newBareServer(t, testBase)
		for _, bad := range []string{`{"claim":""}`, `{"as":"names"}`, `{"claim":"groups","as":"raw"}`} {
			if err := s.applyConfig([]byte(`{"issuer":"https://idp.example","clientId":"k","groups":` + bad + `}`)); err == nil {
				t.Errorf("groups %s accepted", bad)
			}
		}
	})
}

// With lookup, a session check takes the user anew from the provider once
// what the plugin knows is older than identityRefresh: groups the provider
// took away go, and a user it no longer vouches for is signed out.
func TestSessionFollowsProvider(t *testing.T) {
	const sub = "user:default/carol"
	t.Run("groups and profile", func(t *testing.T) {
		env := newTestEnv(t, map[string]any{"groups": map[string]any{"claim": "groups"}, "lookup": true})
		h := env.handle(map[string]any{"groups": []any{"dev", "admins"}})
		env.idp.setRefreshClaim("groups", []any{"dev"})
		env.idp.setRefreshClaim("name", "Carol New")
		if got := env.check(sub, h); !strings.Contains(got, `"idpGroups":["admins","dev"]`) {
			t.Errorf("within identityRefresh: %s", got)
		}
		env.advance(time.Hour)
		if got := env.check(sub, h); !strings.Contains(got, `"idpGroups":["dev"]`) || !strings.Contains(got, `"name":"Carol New"`) {
			t.Errorf("after identityRefresh: %s", got)
		}
		// Kept, so the next check within identityRefresh does not ask again.
		env.idp.setRefreshClaim("groups", []any{"ops"})
		if got := env.check(sub, h); !strings.Contains(got, `"idpGroups":["dev"]`) {
			t.Errorf("next check: %s", got)
		}
		// A user lookup (an API token's) brings the sessions along too.
		env.lookup(sub)
		if got := env.check(sub, h); !strings.Contains(got, `"idpGroups":["ops"]`) {
			t.Errorf("after a lookup: %s", got)
		}
	})
	t.Run("zone alone", func(t *testing.T) {
		env := newTestEnv(t, map[string]any{"lookup": true})
		h := env.handle(map[string]any{"zoneinfo": "Europe/Berlin"})
		env.idp.setRefreshClaim("zoneinfo", "Asia/Tokyo")
		env.advance(time.Hour)
		if got := env.check(sub, h); !strings.Contains(got, `"timezone":"Asia/Tokyo"`) {
			t.Errorf("after a move: %s", got)
		}
	})
	t.Run("everyone signed out", func(t *testing.T) {
		env := newTestEnv(t, nil)
		h := env.handle(nil)
		if got := env.check(sub, h); got != carol {
			t.Fatalf("before: %s", got)
		}
		// Beside the plugin, which has the file.
		var out, errb strings.Builder
		if code := realMain([]string{"sign-out", "--data-dir", env.dir}, func(string) string { return "" }, &out, &errb); code != 0 || !strings.Contains(out.String(), "ended 1 ") {
			t.Fatalf("sign-out: %d %s%s", code, out.String(), errb.String())
		}
		// A sign-in made after it does not bring the others back.
		h2 := env.handle(nil)
		if got := env.check(sub, h); got != nobody {
			t.Errorf("still signed in: %s", got)
		}
		if got := env.check(sub, h2); got != carol {
			t.Errorf("signed in after: %s", got)
		}
	})
	t.Run("revoked", func(t *testing.T) {
		env := newTestEnv(t, map[string]any{"lookup": true})
		h := env.handle(nil)
		env.idp.revokeAll()
		env.advance(time.Hour)
		if got := env.check(sub, h); got != nobody {
			t.Fatalf("revoked: %s", got)
		}
		if got := env.check(sub, h); got != nobody {
			t.Errorf("sign-in kept: %s", got)
		}
	})
	t.Run("provider down", func(t *testing.T) {
		env := newTestEnv(t, map[string]any{"lookup": true})
		h := env.handle(nil)
		env.idp.mu.Lock()
		env.idp.refreshDown = true
		env.idp.mu.Unlock()
		env.advance(time.Hour)
		if got := env.check(sub, h); got != carol {
			t.Fatalf("down: %s", got)
		}
		// It is left alone for a while, then asked again.
		env.idp.mu.Lock()
		env.idp.refreshDown = false
		env.idp.mu.Unlock()
		env.idp.revokeAll()
		if got := env.check(sub, h); got != carol {
			t.Errorf("asked again at once: %s", got)
		}
		env.advance(retryAfterFailure)
		if got := env.check(sub, h); got != nobody {
			t.Errorf("after the pause: %s", got)
		}
	})
	t.Run("off", func(t *testing.T) {
		env := newTestEnv(t, map[string]any{"lookup": true, "identityRefresh": "0"})
		h := env.handle(nil)
		env.idp.revokeAll()
		env.advance(time.Hour)
		if got := env.check(sub, h); got != carol {
			t.Errorf("%s", got)
		}
	})
	t.Run("config", func(t *testing.T) {
		s := newBareServer(t, testBase)
		for _, bad := range []string{`"lookup":true,"identityRefresh":"30s"`, `"lookup":true,"identityRefresh":"soon"`, `"identityRefresh":"1h"`} {
			if err := s.applyConfig([]byte(`{"issuer":"https://idp.example","clientId":"k",` + bad + `}`)); err == nil {
				t.Errorf("%s accepted", bad)
			}
		}
	})
}

// Two sessions of one user checked at once spend the rotated refresh token
// once, not twice (which a provider takes as a replayed token).
func TestRefreshSerialised(t *testing.T) {
	env := newTestEnv(t, map[string]any{"lookup": true})
	h1 := env.handle(nil)
	h2 := env.handle(nil)
	env.advance(time.Hour)
	var wg sync.WaitGroup
	got := make([]string, 2)
	for i, h := range []string{h1, h2} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			body, _ := json.Marshal(map[string]string{"sub": "user:default/carol", "externalId": h})
			got[i] = strings.TrimSpace(env.doBody("POST", "/_kigumi/cap/auth.v1/session", string(body), nil).Body.String())
		}()
	}
	wg.Wait()
	if got[0] != carol || got[1] != carol {
		t.Errorf("%q", got)
	}
}
