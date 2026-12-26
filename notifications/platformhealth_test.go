package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
)

// healthRig is a rig whose core reports status, with platform health
// routed by routes.
func healthRig(t *testing.T, routes string) *rig {
	t.Helper()
	g := newRig(t)
	g.core.groups = map[string][]string{"group:default/admins": {"user:default/alice"}, "group:default/audit": {"user:default/bob"}}
	if err := g.s.applyConfig([]byte(`{"platformHealth":{"routes":` + routes + `}}`)); err != nil {
		t.Fatal(err)
	}
	g.status(`[]`, `[]`)
	return g
}

// status sets what core's status says: plugins' items and core's
// conditions, as JSON arrays.
func (g *rig) status(items, core string) {
	g.core.mu.Lock()
	g.core.status = `{"items":` + items + `,"core":{"conditions":` + core + `}}`
	g.core.mu.Unlock()
}

// tick moves the clock by d and has the hub read the status.
func (g *rig) tick(d time.Duration) {
	g.now = g.now.Add(d)
	g.s.healthW.tick(context.Background())
}

// healthInbox is the platform health notices in w's inbox, newest first.
func (g *rig) healthInbox(w who) []map[string]any {
	items, _ := g.inbox(w)
	var out []map[string]any
	for _, it := range items {
		if it["topic"] == healthTopicID {
			out = append(out, it)
		}
	}
	return out
}

const (
	sinkDown  = `[{"name":"audit-sink-s3","status":"unhealthy","message":"no answer","conditions":[]}]`
	sinkReady = `[{"name":"audit-sink-s3","status":"ready","conditions":[]}]`
)

// A problem is told once it lasted the delay, again as a reminder, and
// that it is well again once it is gone for as long; one shorter than the
// delay is never told.
func TestPlatformHealthLifecycle(t *testing.T) {
	g := healthRig(t, `[{"to":["group:default/admins"]}]`)
	g.status(sinkDown, `[]`)
	g.tick(0)
	g.tick(time.Minute)
	if n := g.healthInbox(alice); len(n) != 0 {
		t.Fatalf("told before the delay: %v", n)
	}
	g.tick(time.Minute)
	n := g.healthInbox(alice)
	if len(n) != 1 || n[0]["title"] != "audit-sink-s3 is unhealthy" || n[0]["severity"] != "danger" || n[0]["link"] != "/home/status" ||
		!strings.Contains(n[0]["body"].(string), "no answer") {
		t.Fatalf("after the delay: %v", n)
	}
	if c, _ := g.s.health.Get(condPlatformHealth); c.Status != health.True || c.Reason != "Watching" {
		t.Errorf("own condition %+v", c)
	}
	g.tick(time.Hour)
	if n := g.healthInbox(alice); len(n) != 1 || strings.HasPrefix(n[0]["title"].(string), "Still") {
		t.Errorf("reminded early: %v", n)
	}
	g.tick(4 * time.Hour)
	if n := g.healthInbox(alice); len(n) != 1 || n[0]["title"] != "Still: audit-sink-s3 is unhealthy" {
		t.Errorf("reminder: %v", n) // one dedupe key a plugin: it replaces the last
	}
	// Well for less than the delay, then down again: nothing said.
	g.status(sinkReady, `[]`)
	g.tick(time.Minute)
	g.status(sinkDown, `[]`)
	g.tick(30 * time.Second)
	if n := g.healthInbox(alice); n[0]["title"] != "Still: audit-sink-s3 is unhealthy" {
		t.Errorf("a short recovery was told: %v", n)
	}
	g.status(sinkReady, `[]`)
	g.tick(30 * time.Second)
	g.tick(2 * time.Minute)
	if n := g.healthInbox(alice); len(n) != 1 || n[0]["title"] != "audit-sink-s3 is well again" || n[0]["severity"] != "info" {
		t.Errorf("resolved: %v", n)
	}
	// A flap shorter than the delay is never told.
	g.status(sinkDown, `[]`)
	g.tick(time.Minute)
	g.status(sinkReady, `[]`)
	g.tick(time.Minute)
	g.tick(5 * time.Minute)
	if n := g.healthInbox(alice); n[0]["title"] != "audit-sink-s3 is well again" {
		t.Errorf("a flap was told: %v", n)
	}
}

// Conditions are told by severity, Info never; a route takes only what
// it matches, as severe as its minSeverity; core is a subject as plugins
// are.
func TestPlatformHealthRoutes(t *testing.T) {
	g := healthRig(t, `[{"plugins":["core","audit*"],"to":["group:default/audit"]},
		{"conditions":["Healthy"],"minSeverity":"danger","to":["group:default/admins"]}]`)
	g.status(`[{"name":"catalog","status":"degraded","conditions":[{"type":"KindStyles","status":"False","severity":"Warning"}]},
		{"name":"audit","status":"ready","conditions":[{"type":"ChainIntact","status":"False","reason":"Broken","message":"seq 4 was changed"}]},
		{"name":"docs","status":"ready","conditions":[{"type":"SearchIndexed","status":"False","severity":"Info"}]}]`,
		`[{"type":"AuditSinksCurrent","status":"False","reason":"Behind","severity":"Warning","message":"audit-sink-s3 for 6m0s"},
		  {"type":"AuditPruning","status":"False","reason":"Held","severity":"Info"}]`)
	g.tick(0)
	g.tick(2 * time.Minute)
	got := map[string]string{}
	for _, it := range g.healthInbox(bob) {
		got[it["title"].(string)] = it["severity"].(string)
	}
	if len(got) != 2 || got["audit: ChainIntact is False"] != "danger" || got["core: AuditSinksCurrent is False"] != "warning" {
		t.Errorf("audit group: %v", got)
	}
	// Admins take Healthy: a degraded catalog is healthy itself.
	if n := g.healthInbox(alice); len(n) != 0 {
		t.Errorf("admins: %v", n)
	}
	g.status(`[{"name":"catalog","status":"unhealthy","conditions":[]}]`, `[]`)
	g.tick(2 * time.Minute)
	g.tick(2 * time.Minute)
	if n := g.healthInbox(alice); len(n) != 1 || n[0]["title"] != "catalog is unhealthy" {
		t.Errorf("admins, unhealthy: %v", n)
	}
	// The audit group hears its problems are gone; admins hear nothing
	// of them.
	titles := map[string]bool{}
	for _, it := range g.healthInbox(bob) {
		titles[it["title"].(string)] = true
	}
	if !titles["audit is well again"] || !titles["core is well again"] {
		t.Errorf("audit group, resolved: %v", titles)
	}
}

// Problems of one plugin go in one notice, named with labels a silence
// can match.
func TestPlatformHealthOneNoticeAPlugin(t *testing.T) {
	g := healthRig(t, `[{"to":["group:default/admins"]}]`)
	g.status(`[{"name":"catalog","status":"unhealthy","message":"a source is down","conditions":[
		{"type":"SourcesListed","status":"False","reason":"SourceDown","message":"catalog-source-git: fetch failed"}]}]`, `[]`)
	g.tick(0)
	g.tick(2 * time.Minute)
	n := g.healthInbox(alice)
	if len(n) != 1 || n[0]["title"] != "catalog has 2 problems" || n[0]["severity"] != "danger" {
		t.Fatalf("%v", n)
	}
	body := n[0]["body"].(string)
	if !strings.Contains(body, "- unhealthy: a source is down") || !strings.Contains(body, "- SourcesListed is False (SourceDown): catalog-source-git: fetch failed") {
		t.Errorf("body %q", body)
	}
	labels, _ := json.Marshal(n[0]["labels"])
	if string(labels) != `{"conditions":"Healthy,SourcesListed","plugin":"catalog","state":"problem"}` {
		t.Errorf("labels %s", labels)
	}
}

// What the hub saw is kept across a restart: a problem told is not told
// again, and its end is.
func TestPlatformHealthRestart(t *testing.T) {
	g := healthRig(t, `[{"to":["group:default/admins"]}]`)
	g.status(sinkDown, `[]`)
	g.tick(0)
	g.tick(2 * time.Minute)
	g.s.healthW = newHealthWatch(g.s)
	if err := g.s.healthW.load(t.Context()); err != nil {
		t.Fatal(err)
	}
	g.tick(time.Minute)
	if n := g.healthInbox(alice); len(n) != 1 || n[0]["read"] == true {
		t.Fatalf("%v", n)
	}
	items, unread := g.inbox(alice)
	if unread != 1 || len(items) != 1 {
		t.Errorf("told again after a restart: %d unread", unread)
	}
	g.status(sinkReady, `[]`)
	g.tick(time.Minute)
	g.tick(2 * time.Minute)
	if n := g.healthInbox(alice); n[0]["title"] != "audit-sink-s3 is well again" {
		t.Errorf("%v", n)
	}
}

// Without routes the hub tells nothing and says it is off, as no
// problem; when it cannot read core's status it says so; a notice it
// cannot route is sent again at the next look.
func TestPlatformHealthOffAndFailing(t *testing.T) {
	g := newRig(t)
	g.s.health.SetConfigured(true)
	g.status(sinkDown, `[]`)
	g.tick(0)
	if c, _ := g.s.health.Get(condPlatformHealth); c.Status != health.True || c.Reason != "Off" {
		t.Errorf("off: %+v", c)
	}
	if !g.s.health.Ready() {
		t.Error("not ready")
	}

	g = healthRig(t, `[{"to":["group:default/admins"]}]`)
	g.s.health.SetConfigured(true)
	g.core.mu.Lock()
	g.core.status = `not json`
	g.core.mu.Unlock()
	for range healthUnreadable {
		g.tick(30 * time.Second)
	}
	if c, _ := g.s.health.Get(condPlatformHealth); c.Status != health.False || c.Reason != "StatusUnreadable" {
		t.Errorf("unreadable: %+v", c)
	}
	if !g.s.health.Ready() {
		t.Error("telling of others' health gated traffic")
	}

	g.status(sinkDown, `[]`)
	g.tick(0)
	g.core.mu.Lock()
	g.core.groups = map[string][]string{} // the group is gone from the catalog
	g.core.mu.Unlock()
	g.tick(2 * time.Minute)
	if c, _ := g.s.health.Get(condPlatformHealth); c.Reason != "SendFailed" {
		t.Errorf("send failed: %+v", c)
	}
	g.core.mu.Lock()
	g.core.groups = map[string][]string{"group:default/admins": {"user:default/alice"}}
	g.core.mu.Unlock()
	g.tick(30 * time.Second)
	if n := g.healthInbox(alice); len(n) != 1 || n[0]["title"] != "audit-sink-s3 is unhealthy" {
		t.Errorf("not sent again: %v", n)
	}
}

func TestPlatformHealthConfig(t *testing.T) {
	ok := `{"routes":[{"plugins":["audit-sink-*","core"],"conditions":["Audit*"],"minSeverity":"danger","to":["group:default/admins","user:default/alice"]}],"delay":"30s","remindEvery":"0s"}`
	p, err := parsePlatformHealth(json.RawMessage(ok))
	if err != nil || p.Delay != 30*time.Second || p.RemindEvery != 0 || len(p.Routes) != 1 {
		t.Fatalf("%+v %v", p, err)
	}
	if p, _ := parsePlatformHealth(nil); p.Delay != defaultHealthDelay || p.RemindEvery != defaultHealthRemind || p.Routes != nil {
		t.Errorf("defaults %+v", p)
	}
	for _, bad := range []string{
		`{"routes":[{}]}`,
		`{"routes":[{"to":["admins"]}]}`,
		`{"routes":[{"to":["group:default/a"],"plugins":["["]}]}`,
		`{"routes":[{"to":["group:default/a"],"minSeverity":"info"}]}`,
		`{"routes":[{"to":["group:default/a"],"other":1}]}`,
		`{"delay":"2h"}`,
		`{"delay":"-1s"}`,
		`{"remindEvery":"8d"}`,
	} {
		if _, err := parsePlatformHealth(json.RawMessage(bad)); err == nil {
			t.Errorf("%s: no error", bad)
		}
	}
}
