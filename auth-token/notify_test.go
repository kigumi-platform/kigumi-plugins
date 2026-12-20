package main

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// sent waits for the notifications on their way and answers those core got
// since the last call, as topic and recipients.
func (g *rig) sent() []map[string]any {
	g.t.Helper()
	g.s.sending.Wait()
	g.core.mu.Lock()
	defer g.core.mu.Unlock()
	out := g.core.notes
	g.core.notes = nil
	return out
}

func to(n map[string]any) string {
	var l []string
	for _, v := range n["to"].([]any) {
		l = append(l, v.(string))
	}
	return strings.Join(l, ",")
}

func TestNotifyManifestTopics(t *testing.T) {
	g := newRig(t)
	var m struct {
		Optional      []string `json:"optional"`
		Notifications []struct {
			ID       string `json:"id"`
			Required bool   `json:"required"`
		} `json:"notifications"`
	}
	json.Unmarshal(g.do("GET", "/_kigumi/manifest", "", nil, nil).Body.Bytes(), &m)
	got := map[string]bool{}
	for _, n := range m.Notifications {
		got[n.ID] = n.Required
	}
	if len(got) != 5 || !got[topicLeaked] || got[topicCLI] || got[topicExpiring] || !strings.Contains(strings.Join(m.Optional, ","), "notify.v1") {
		t.Errorf("manifest: %+v", m)
	}
}

func TestNotifyCreatedForAccount(t *testing.T) {
	g := accountRig(t)
	g.create(alice, `{"name":"mine"}`)
	if n := g.sent(); len(n) != 0 {
		t.Errorf("own token told: %v", n)
	}
	g.create(alice, `{"name":"deploy","account":"`+botSub+`"}`)
	n := g.sent()
	if len(n) != 1 || n[0]["topic"] != topicCreated || to(n[0]) != "group:default/dev" || n[0]["link"] != "/tokens/accounts" ||
		!strings.Contains(n[0]["title"].(string), `"deploy" made for service account Deploy bot`) || !strings.Contains(n[0]["body"].(string), "Alice made it") {
		t.Errorf("created: %v", n)
	}
	g.s.applyConfig([]byte(`{"notify":{"created":false}}`))
	g.create(alice, `{"name":"deploy2","account":"`+botSub+`"}`)
	if n := g.sent(); len(n) != 0 {
		t.Errorf("created told while off: %v", n)
	}
}

func TestNotifyRevoked(t *testing.T) {
	g := newRig(t)
	g.core.perms = map[string]bool{bob.sub + " auth-token.tokens.manage": true, alice.sub + " auth-token.tokens.create": true}
	_, mine := g.create(alice, `{"name":"a"}`)
	if rec := g.do("DELETE", "/api/tokens/tokens/"+mine, "", &alice, nil); rec.Code != http.StatusNoContent {
		t.Fatal(rec.Code)
	}
	if n := g.sent(); len(n) != 0 {
		t.Errorf("own revoke told: %v", n)
	}
	_, id := g.create(alice, `{"name":"b"}`)
	if rec := g.do("DELETE", "/api/tokens/tokens/"+id, "", &bob, nil); rec.Code != http.StatusNoContent {
		t.Fatal(rec.Code)
	}
	n := g.sent()
	if len(n) != 1 || n[0]["topic"] != topicRevoked || to(n[0]) != alice.sub || n[0]["severity"] != "warning" || n[0]["link"] != "/tokens/" ||
		!strings.Contains(n[0]["body"].(string), "Bob revoked it") {
		t.Errorf("revoked: %v", n)
	}
	// Revoke all: one notification for the lot.
	g.create(alice, `{"name":"c"}`)
	g.create(alice, `{"name":"d"}`)
	if rec := g.do("DELETE", "/api/tokens/tokens?user="+alice.sub, "", &bob, nil); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	if n := g.sent(); len(n) != 1 || !strings.HasPrefix(n[0]["title"].(string), "2 API tokens were revoked") {
		t.Errorf("revoke all: %v", n)
	}
}

func TestNotifyLeaked(t *testing.T) {
	g := newRig(t)
	if err := g.s.applyConfig([]byte(`{"notify":{"leakGroup":"group:default/security","revoked":false}}`)); err != nil {
		t.Fatal(err)
	}
	tok, _ := g.create(alice, `{"name":"ci"}`)
	body, _ := json.Marshal(map[string]any{"tokens": []string{tok}})
	if rec := g.do("POST", "/api/tokens/revoke", string(body), nil, nil); rec.Code != http.StatusOK {
		t.Fatal(rec.Code, rec.Body)
	}
	n := g.sent()
	if len(n) != 1 || n[0]["topic"] != topicLeaked || n[0]["severity"] != "danger" || to(n[0]) != "group:default/security,"+alice.sub ||
		!strings.Contains(n[0]["body"].(string), "reported by whoever found it") {
		t.Errorf("leaked: %v", n)
	}
	// Revoked as leaked by its owner: only the security team hears.
	_, id := g.create(alice, `{"name":"laptop"}`)
	if rec := g.do("DELETE", "/api/tokens/tokens/"+id+"?reason=leaked", "", &alice, nil); rec.Code != http.StatusNoContent {
		t.Fatal(rec.Code)
	}
	if n := g.sent(); len(n) != 1 || to(n[0]) != "group:default/security" || !strings.Contains(n[0]["body"].(string), "Alice reported it") {
		t.Errorf("leaked by owner: %v", n)
	}
}

func TestNotifyExpiring(t *testing.T) {
	g := newRig(t)
	ctx := context.Background()
	_, id := g.create(alice, `{"name":"ci","expiresInDays":10}`)
	g.s.warnExpiring(ctx)
	if n := g.sent(); len(n) != 0 {
		t.Errorf("told early: %v", n)
	}
	g.now = g.now.Add(4 * day)
	g.s.warnExpiring(ctx)
	n := g.sent()
	if len(n) != 1 || n[0]["topic"] != topicExpiring || n[0]["dedupeKey"] != "expiring-"+id || !strings.HasSuffix(n[0]["title"].(string), "expires in 6 days") {
		t.Fatalf("7-day warning: %v", n)
	}
	g.now = g.now.Add(day)
	g.s.warnExpiring(ctx)
	if n := g.sent(); len(n) != 0 {
		t.Errorf("told twice: %v", n)
	}
	g.now = g.now.Add(4*day + 12*time.Hour)
	g.s.warnExpiring(ctx)
	if n := g.sent(); len(n) != 1 || n[0]["dedupeKey"] != "expiring-"+id || !strings.HasSuffix(n[0]["title"].(string), "expires within a day") {
		t.Errorf("1-day warning: %v", n)
	}
	// It survives a restart: told once per warning day.
	st, err := openStore(g.dir)
	if err != nil {
		t.Fatal(err)
	}
	if r, ok := st.byID[id]; !ok || r.Warned != 1 {
		t.Errorf("warned not kept: %+v", r)
	}
}

func TestNotifyIdle(t *testing.T) {
	g := newRig(t)
	g.s.applyConfig([]byte(`{"maxIdleDays":10,"maxLifetimeDays":90,"defaultLifetimeDays":90}`))
	g.create(alice, `{"name":"cron"}`)
	g.now = g.now.Add(5 * day)
	g.s.warnExpiring(context.Background())
	if n := g.sent(); len(n) != 1 || !strings.HasSuffix(n[0]["title"].(string), "stops in 5 days unless used") {
		t.Errorf("idle: %v", n)
	}
}

func TestNotifyWithoutProvider(t *testing.T) {
	g := newRig(t)
	g.core.noNotify = true
	_, id := g.create(alice, `{"expiresInDays":3}`)
	g.s.warnExpiring(context.Background())
	if r, _ := g.s.store.get(id); r.Warned != 7 {
		t.Errorf("not marked without a provider: %d", r.Warned)
	}
	if n := g.sent(); len(n) != 0 {
		t.Errorf("sent: %v", n)
	}
}

func TestNotifyConfig(t *testing.T) {
	for _, bad := range []string{
		`{"notify":{"expiryWarningDays":[0]}}`, `{"notify":{"expiryWarningDays":[367]}}`, `{"notify":{"expiryWarningDays":[1,1]}}`,
		`{"notify":{"expiryWarningDays":[1,2,3,4,5,6]}}`, `{"notify":{"leakGroup":"user:default/alice"}}`, `{"notify":{"leakGroup":"group:a b"}}`,
		`{"notify":{"nope":true}}`,
	} {
		if _, err := parseConfig([]byte(bad)); err == nil {
			t.Errorf("%s: accepted", bad)
		}
	}
	c, err := parseConfig([]byte(`{"notify":{"expiryWarningDays":[1,14,3]}}`))
	if err != nil || len(c.Notify.ExpiryWarningDays) != 3 || c.Notify.ExpiryWarningDays[0] != 14 || c.Notify.ExpiryWarningDays[2] != 1 || !c.Notify.Created {
		t.Errorf("sorted: %+v %v", c, err)
	}
}

// TestNotifyRetried checks that a notification notify.v1 answers 503 or
// 429 for, such as while it waits for the catalog after starting, is tried
// again after Retry-After, for notifyRetryFor in all, and another failure
// is not.
func TestNotifyRetried(t *testing.T) {
	for _, tt := range []struct {
		name   string
		refuse []string
		notes  int
		slept  []time.Duration
	}{
		{"retried", []string{"503 7", "429 2"}, 1, []time.Duration{7 * time.Second, 2 * time.Second}},
		{"default and longest wait", []string{"503", "503 9999", "503 0"}, 1, []time.Duration{notifyRetryAfter, maxRetryAfter, notifyRetryAfter}},
		{"gives up", []string{"503 60", "503 60", "503 60", "503 60"}, 0, []time.Duration{time.Minute, time.Minute, time.Minute}},
		{"not retried", []string{"400"}, 0, nil},
	} {
		g := accountRig(t)
		g.core.mu.Lock()
		g.core.refuse = tt.refuse
		g.core.mu.Unlock()
		g.create(alice, `{"name":"deploy","account":"`+botSub+`"}`)
		n := g.sent()
		g.core.mu.Lock()
		slept := g.core.slept
		g.core.mu.Unlock()
		if len(n) != tt.notes || !slices.Equal(slept, tt.slept) {
			t.Errorf("%s: %d sent after waiting %v, want %d after %v", tt.name, len(n), slept, tt.notes, tt.slept)
		}
	}
}
