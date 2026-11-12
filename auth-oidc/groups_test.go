package main

import (
	"fmt"
	"strings"
	"testing"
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
