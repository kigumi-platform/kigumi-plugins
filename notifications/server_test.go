package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	records "kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store/storetest"
)

const expiring = `{"to":["user:default/alice"],"topic":"token-expiring","title":"Your API token deploy expires in 7 days","body":"Make a new one.\nThen revoke this one.","link":"/tokens/","severity":"warning","dedupeKey":"tok-1"}`

func TestManifest(t *testing.T) {
	g := newRig(t)
	rec := g.do("GET", "/_kigumi/manifest", "", nil, nil)
	var m struct {
		Provides []string `json:"provides"`
		Optional []string `json:"optional"`
		Mount    string   `json:"mount"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil || strings.Join(m.Provides, ",") != "notify.v1,inbox.v1,entity-validator.v1,calendar-source.v1,badge.v1" || m.Mount != defaultMount {
		t.Fatalf("%v %s", err, rec.Body)
	}
	if rec := g.do("GET", "/_kigumi/health", "", nil, nil); rec.Code != 503 || !strings.Contains(rec.Body.String(), "WaitingForConfig") {
		t.Errorf("health before config: %d %s", rec.Code, rec.Body)
	}
}

func TestPrintManifest(t *testing.T) {
	var out, errOut bytes.Buffer
	env := map[string]string{"KIGUMI_PLUGIN_NAME": "renamed"}
	if code := realMain([]string{"--manifest"}, func(k string) string { return env[k] }, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if !strings.Contains(out.String(), `"name": "renamed"`) {
		t.Errorf("%s", out.String())
	}
}

func TestConfig(t *testing.T) {
	g := newRig(t)
	if rec := g.do("PUT", "/_kigumi/config", `{"retentionDays":30,"maxPerUser":50,"maxRecipients":10,"sendsPerMinute":5}`, nil, nil); rec.Code != 204 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if c := g.s.config(); c.RetentionDays != 30 || c.MaxPerUser != 50 || c.MaxRecipients != 10 || c.SendsPerMinute != 5 {
		t.Errorf("%+v", c)
	}
	for _, bad := range []string{`{"retentionDays":0}`, `{"maxPerUser":5}`, `{"sendsPerMinute":0}`, `{"other":1}`} {
		if rec := g.do("PUT", "/_kigumi/config", bad, nil, nil); rec.Code != 400 {
			t.Errorf("%s: %d", bad, rec.Code)
		}
	}
	if c := g.s.config(); c.RetentionDays != 30 {
		t.Errorf("a bad config changed it: %+v", c)
	}
}

func TestSend(t *testing.T) {
	g := newRig(t)
	rec := g.send("auth-token", expiring)
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"recipients":1`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	items, unread := g.inbox(alice)
	if len(items) != 1 || unread != 1 {
		t.Fatalf("%d %d", len(items), unread)
	}
	n := items[0]
	if n["title"] != "Your API token deploy expires in 7 days" || n["plugin"] != "auth-token" || n["topicTitle"] != "Token expiring" ||
		n["severity"] != "warning" || n["link"] != "/tokens/" || n["read"] != false || n["reason"].(map[string]any)["type"] != "direct" {
		t.Errorf("%v", n)
	}
	if items, _ := g.inbox(bob); len(items) != 0 {
		t.Errorf("bob sees alice's: %v", items)
	}

	// A reminder of the same thing replaces the first, unread again.
	g.do("POST", "/api/notifications/notifications/read", `{"all":true}`, &alice, nil)
	g.now = g.now.Add(6 * 24 * time.Hour)
	g.send("auth-token", strings.Replace(expiring, "7 days", "1 day", 1))
	items, unread = g.inbox(alice)
	if len(items) != 1 || unread != 1 || items[0]["title"] != "Your API token deploy expires in 1 day" {
		t.Errorf("dedupe: %d %d %v", len(items), unread, items)
	}
	// Another key, or none, is another notification.
	g.send("auth-token", strings.Replace(expiring, `"tok-1"`, `"tok-2"`, 1))
	g.send("auth-token", `{"to":["user:default/alice"],"topic":"token-leaked","title":"Leaked"}`)
	if items, _ := g.inbox(alice); len(items) != 3 || items[2]["title"] != "Leaked" || items[2]["severity"] != "info" {
		t.Errorf("%v", items)
	}
	// The unread first, the most severe first, each newest first; then the
	// read, newest first.
	g.do("POST", "/api/notifications/notifications/read", `{"ids":["`+g.inboxIDs(alice)["Your API token deploy expires in 1 day"]+`"]}`, &alice, nil)
	g.now = g.now.Add(time.Minute)
	g.send("auth-token", `{"to":["user:default/alice"],"topic":"token-leaked","title":"Leaked again","severity":"danger"}`)
	var titles []string
	items, _ = g.inbox(alice)
	for _, n := range items {
		titles = append(titles, n["title"].(string))
	}
	if want := []string{"Leaked again", "Your API token deploy expires in 7 days", "Leaked", "Your API token deploy expires in 1 day"}; !slices.Equal(titles, want) {
		t.Errorf("order %q, want %q", titles, want)
	}
}

// inboxIDs answers the ids of who's notifications by title.
func (g *rig) inboxIDs(as who) map[string]string {
	g.t.Helper()
	items, _ := g.inbox(as)
	out := map[string]string{}
	for _, n := range items {
		out[n["title"].(string)] = n["id"].(string)
	}
	return out
}

func TestSendRefused(t *testing.T) {
	g := newRig(t)
	for _, c := range []struct {
		name, caller, body string
		code               int
		errCode            string
	}{
		{"no caller", "", expiring, 403, "forbidden"},
		{"core", "kigumi", expiring, 403, "forbidden"},
		{"another plugin's topic", "workflows", expiring, 400, "unknown_topic"},
		{"undeclared topic", "auth-token", strings.Replace(expiring, "token-expiring", "token-made", 1), 400, "unknown_topic"},
		{"no to", "auth-token", strings.Replace(expiring, `["user:default/alice"]`, `[]`, 1), 400, "bad_request"},
		{"service account", "auth-token", strings.Replace(expiring, "user:default/alice", "serviceaccount:default/bot", 1), 400, "bad_request"},
		{"other namespace", "auth-token", strings.Replace(expiring, "user:default/alice", "user:team/alice", 1), 400, "bad_request"},
		{"other site", "auth-token", strings.Replace(expiring, `"/tokens/"`, `"https://evil.example/"`, 1), 400, "bad_request"},
		{"protocol-relative", "auth-token", strings.Replace(expiring, `"/tokens/"`, `"//evil.example/"`, 1), 400, "bad_request"},
		{"backslash", "auth-token", strings.Replace(expiring, `"/tokens/"`, `"/\\evil.example/"`, 1), 400, "bad_request"},
		{"two-line title", "auth-token", strings.Replace(expiring, "in 7 days", `in\n7 days`, 1), 400, "bad_request"},
		{"bad severity", "auth-token", strings.Replace(expiring, `"warning"`, `"critical"`, 1), 400, "bad_request"},
		{"unknown field", "auth-token", strings.Replace(expiring, `"severity"`, `"html":"<b>","severity"`, 1), 400, "bad_request"},
	} {
		rec := g.send(c.caller, c.body)
		if rec.Code != c.code || errCode(t, rec) != c.errCode {
			t.Errorf("%s: %d %s", c.name, rec.Code, rec.Body)
		}
	}
	if items, _ := g.inbox(alice); len(items) != 0 {
		t.Errorf("%v", items)
	}
	// An unknown topic fetches the topics again, but not on every call.
	calls := g.core.topicCalls
	g.send("auth-token", strings.Replace(expiring, "token-expiring", "token-made", 1))
	if g.core.topicCalls != calls {
		t.Errorf("fetched the topics again at once")
	}
	g.now = g.now.Add(topicsRetry)
	g.core.topics = append(g.core.topics, map[string]any{"plugin": "auth-token", "id": "token-made", "title": "Token made", "description": "x"})
	if rec := g.send("auth-token", strings.Replace(expiring, "token-expiring", "token-made", 1)); rec.Code != 202 {
		t.Errorf("a new topic: %d %s", rec.Code, rec.Body)
	}
}

func TestSendToGroups(t *testing.T) {
	g := newRig(t)
	body := strings.Replace(expiring, `["user:default/alice"]`, `["group:default/dev","user:default/alice"]`, 1)
	if rec := g.send("auth-token", body); rec.Code != 400 || !strings.Contains(rec.Body.String(), "need a catalog") {
		t.Errorf("no catalog: %d %s", rec.Code, rec.Body)
	}
	g.core.groups = map[string][]string{"group:default/dev": {"user:default/alice", "user:default/bob", "serviceaccount:default/bot"}}
	rec := g.send("auth-token", body)
	if rec.Code != 202 || !strings.Contains(rec.Body.String(), `"recipients":2`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if items, _ := g.inbox(alice); len(items) != 1 || items[0]["reason"].(map[string]any)["type"] != "direct" {
		t.Errorf("alice, named: %v", items)
	}
	if items, _ := g.inbox(bob); len(items) != 1 || items[0]["reason"].(map[string]any)["ref"] != "group:default/dev" {
		t.Errorf("bob, through dev: %v", items)
	}
	if rec := g.send("auth-token", strings.Replace(body, "group:default/dev", "group:default/ops", 1)); rec.Code != 400 || !strings.Contains(rec.Body.String(), "no such group") {
		t.Errorf("unknown group: %d %s", rec.Code, rec.Body)
	}
	g.do("PUT", "/_kigumi/config", `{"maxRecipients":1}`, nil, nil)
	if rec := g.send("auth-token", body); rec.Code != 413 || errCode(t, rec) != "too_many_recipients" {
		t.Errorf("too many: %d %s", rec.Code, rec.Body)
	}
	g.do("PUT", "/_kigumi/config", `{}`, nil, nil)
	// Down, a group goes to those it last had; one never read is refused.
	g.core.down = true
	if rec := g.send("auth-token", body); rec.Code != 202 || !strings.Contains(rec.Body.String(), `"recipients":2`) {
		t.Errorf("catalog down: %d %s", rec.Code, rec.Body)
	}
	if rec := g.send("auth-token", strings.Replace(body, "group:default/dev", "group:default/sre", 1)); rec.Code != 503 {
		t.Errorf("catalog down, unknown group: %d %s", rec.Code, rec.Body)
	}
}

func TestSendRateLimit(t *testing.T) {
	g := newRig(t)
	g.do("PUT", "/_kigumi/config", `{"sendsPerMinute":2}`, nil, nil)
	for i := range 2 {
		if rec := g.send("auth-token", expiring); rec.Code != 202 {
			t.Fatalf("%d: %d", i, rec.Code)
		}
	}
	rec := g.send("auth-token", expiring)
	if rec.Code != 429 || rec.Header().Get("Retry-After") != "30" {
		t.Errorf("%d %q", rec.Code, rec.Header().Get("Retry-After"))
	}
	g.now = g.now.Add(30 * time.Second)
	if rec := g.send("auth-token", expiring); rec.Code != 202 {
		t.Errorf("after waiting: %d", rec.Code)
	}
}

// Replicas count a plugin's notifications together.
func TestReplicasRateLimit(t *testing.T) {
	e := &storetest.Env{Opts: records.Options{URL: storetest.Schema(t), Migrations: migrations}}
	gs := []*rig{newRigOn(t, e.Open(t)), newRigOn(t, e.Open(t))}
	for _, g := range gs {
		g.do("PUT", "/_kigumi/config", `{"sendsPerMinute":3}`, nil, nil)
	}
	for i, want := range []int{202, 202, 202, 429, 429} {
		rec := gs[i%2].send("auth-token", expiring)
		if rec.Code != want || want == 429 && rec.Header().Get("Retry-After") != "20" {
			t.Errorf("%d: %d %q", i, rec.Code, rec.Header().Get("Retry-After"))
		}
	}
}

func TestInboxV1(t *testing.T) {
	g := newRig(t)
	for range 3 {
		g.now = g.now.Add(time.Minute)
		g.send("auth-token", strings.Replace(expiring, `,"dedupeKey":"tok-1"`, "", 1))
	}
	rec := g.do("GET", inboxPath+"?limit=2", "", &alice, map[string]string{"X-Forwarded-Prefix": "/notes"})
	var out struct {
		Unread int              `json:"unread"`
		Items  []map[string]any `json:"items"`
		Page   string           `json:"page"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.Unread != 3 || len(out.Items) != 2 || out.Page != "/notes/" {
		t.Fatalf("%v %s", err, rec.Body)
	}
	if rec := g.do("POST", inboxReadPath, `{"ids":["`+out.Items[0]["id"].(string)+`"]}`, &alice, nil); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"unread":2`) {
		t.Errorf("read one: %d %s", rec.Code, rec.Body)
	}
	// Ids that are not the caller's change nothing.
	if rec := g.do("POST", inboxReadPath, `{"ids":["`+out.Items[1]["id"].(string)+`"]}`, &bob, nil); !strings.Contains(rec.Body.String(), `"unread":0`) {
		t.Errorf("bob: %s", rec.Body)
	}
	if rec := g.do("POST", inboxReadPath, `{"all":true}`, &alice, map[string]string{"Sec-Fetch-Site": "cross-site"}); rec.Code != 403 {
		t.Errorf("cross-site: %d", rec.Code)
	}
	if rec := g.do("POST", inboxReadPath, `{"all":true}`, &alice, map[string]string{"Sec-Fetch-Site": "same-origin"}); !strings.Contains(rec.Body.String(), `"unread":0`) {
		t.Errorf("all: %s", rec.Body)
	}
	if rec := g.do("POST", inboxReadPath, `{}`, &alice, nil); rec.Code != 400 {
		t.Errorf("nothing to mark: %d", rec.Code)
	}
	// Dismissing: the caller's own only.
	if rec := g.do("POST", inboxDismissPath, `{"ids":["`+out.Items[0]["id"].(string)+`"]}`, &bob, nil); rec.Code != 200 {
		t.Errorf("bob dismiss: %d", rec.Code)
	}
	if rec := g.do("POST", inboxDismissPath, `{"ids":["`+out.Items[0]["id"].(string)+`","`+out.Items[1]["id"].(string)+`"]}`, &alice, nil); rec.Code != 200 {
		t.Errorf("dismiss: %d %s", rec.Code, rec.Body)
	}
	if items, _ := g.inbox(alice); len(items) != 1 {
		t.Errorf("after dismissing two of three: %d", len(items))
	}
	if rec := g.do("POST", inboxDismissPath, `{"ids":[]}`, &alice, nil); rec.Code != 400 {
		t.Errorf("no ids: %d", rec.Code)
	}
	if rec := g.do("POST", inboxDismissPath, `{"ids":["x"]}`, &alice, map[string]string{"Sec-Fetch-Site": "cross-site"}); rec.Code != 403 {
		t.Errorf("cross-site dismiss: %d", rec.Code)
	}
	if rec := g.do("GET", inboxPath, "", nil, nil); rec.Code != 401 {
		t.Errorf("no identity: %d", rec.Code)
	}
	for _, w := range []who{{sub: "user:default/guest", guest: true}, {sub: "serviceaccount:default/bot"}} {
		if rec := g.do("GET", inboxPath, "", &w, nil); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"items":[]`) || !strings.Contains(rec.Body.String(), `"unread":0`) {
			t.Errorf("%s: %d %s", w.sub, rec.Code, rec.Body)
		}
	}
	if rec := g.do("GET", inboxPath+"?limit=99", "", &alice, nil); rec.Code != 400 {
		t.Errorf("limit: %d", rec.Code)
	}
}

// The inbox says which new notifications the person wants to pop up:
// urgent until they choose, then their choice; no one's for a caller with
// no inbox.
func TestInboxPopups(t *testing.T) {
	g := newRig(t)
	popups := func(as who) any {
		t.Helper()
		var out map[string]any
		rec := g.do("GET", inboxPath, "", &as, nil)
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("%v %s", err, rec.Body)
		}
		return out["popups"]
	}
	if got := popups(alice); got != "urgent" {
		t.Errorf("default: %v", got)
	}
	for _, v := range []string{"all", "off", "urgent"} {
		if res := g.put("/api/notifications/preferences", `{"popups":"`+v+`"}`, alice); res.StatusCode != 200 {
			t.Fatalf("%s: %d", v, res.StatusCode)
		}
		if got := popups(alice); got != v {
			t.Errorf("chose %s: %v", v, got)
		}
	}
	g.put("/api/notifications/preferences", `{"popups":"all"}`, alice)
	if got := popups(bob); got != "urgent" {
		t.Errorf("bob has alice's choice: %v", got)
	}
	if res := g.put("/api/notifications/preferences", `{"popups":"some"}`, alice); res.StatusCode != 400 {
		t.Errorf("bad choice: %d", res.StatusCode)
	}
	if got := popups(alice); got != "all" {
		t.Errorf("a refused choice changed it: %v", got)
	}
	// A choice of popups alone is kept; clearing it goes back to urgent.
	if p, err := g.s.prefs.get(t.Context(), alice.sub); err != nil || p.Popups != "all" {
		t.Errorf("kept: %+v %v", p, err)
	}
	g.put("/api/notifications/preferences", `{}`, alice)
	if got := popups(alice); got != "urgent" {
		t.Errorf("cleared: %v", got)
	}
	for _, w := range []who{{sub: "user:default/guest", guest: true}, {sub: "serviceaccount:default/bot"}} {
		if got := popups(w); got != nil {
			t.Errorf("%s: %v", w.sub, got)
		}
	}
}

func TestDismiss(t *testing.T) {
	g := newRig(t)
	g.send("auth-token", expiring)
	items, _ := g.inbox(alice)
	id := items[0]["id"].(string)
	if rec := g.do("DELETE", "/api/notifications/notifications/"+id, "", &bob, nil); rec.Code != 200 {
		t.Errorf("bob: %d", rec.Code)
	}
	if items, _ := g.inbox(alice); len(items) != 1 {
		t.Fatalf("bob dismissed alice's")
	}
	if rec := g.do("DELETE", "/api/notifications/notifications/"+id, "", &alice, map[string]string{"Origin": "https://evil.example"}); rec.Code != 403 {
		t.Errorf("cross-origin: %d", rec.Code)
	}
	if rec := g.do("DELETE", "/api/notifications/notifications/"+id, "", &alice, nil); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"unread":0`) {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	if items, _ := g.inbox(alice); len(items) != 0 {
		t.Errorf("%v", items)
	}
	if rec := g.do("PUT", "/api/notifications/notifications/"+id, "", &alice, nil); rec.Code != 405 {
		t.Errorf("PUT: %d", rec.Code)
	}
	if rec := g.do("GET", "/api/notifications/other", "", &alice, nil); rec.Code != 404 {
		t.Errorf("other: %d", rec.Code)
	}
}

func TestStoreLimits(t *testing.T) {
	g := newRig(t)
	g.do("PUT", "/_kigumi/config", `{"maxPerUser":10,"retentionDays":7}`, nil, nil)
	for i := range 12 {
		g.now = g.now.Add(time.Hour)
		g.send("auth-token", strings.Replace(expiring, `"tok-1"`, `"tok-`+string(rune('a'+i))+`"`, 1))
	}
	if items, _ := g.inbox(alice); len(items) != 10 {
		t.Fatalf("kept %d", len(items))
	}
	// Old ones are forgotten: those sent before the last 5 hours.
	if err := g.s.store.expire(t.Context(), g.now.Add(-5*time.Hour+time.Minute)); err != nil {
		t.Fatal(err)
	}
	if items, _ := g.inbox(alice); len(items) != 5 {
		t.Errorf("after expiry %d", len(items))
	}
}

func TestPage(t *testing.T) {
	g := newRig(t)
	rec := g.do("GET", "/notifications/", "", &alice, map[string]string{"X-Forwarded-Prefix": "/notifications"})
	if rec.Code != 200 || rec.Header().Get("Content-Security-Policy") == "" || !strings.Contains(rec.Body.String(), "assets/inbox.js") {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	rec = g.do("GET", "/notifications/assets/inbox.js", "", nil, map[string]string{"X-Forwarded-Prefix": "/notifications"})
	if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/javascript") {
		t.Errorf("script %d", rec.Code)
	}
	if rec := g.do("GET", "/notifications/assets/inbox.js", "", nil, map[string]string{"If-None-Match": rec.Header().Get("ETag")}); rec.Code != 304 {
		t.Errorf("etag %d", rec.Code)
	}
	if rec := g.do("GET", "/notifications", "", nil, nil); rec.Code != 301 {
		t.Errorf("redirect %d", rec.Code)
	}
	if rec := g.do("GET", "/api/notifications/openapi.yml", "", nil, nil); rec.Code != 200 {
		t.Errorf("openapi %d", rec.Code)
	}
	if rec := g.do("GET", "/_kigumi/manifest", "", nil, map[string]string{"Authorization": "Bearer wrong"}); rec.Code != 401 {
		t.Errorf("wrong token %d", rec.Code)
	}
}

// The unread badge: the inbox's unread count, in the tone of the most
// severe unread one; none when all are read; no entity badges.
func TestUnreadBadge(t *testing.T) {
	g := newRig(t)
	const path = "/_kigumi/cap/badge.v1/badges"
	if rec := g.do("GET", path, "", &alice, nil); rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != `{"items":{}}` {
		t.Errorf("none: %d %s", rec.Code, rec.Body)
	}
	g.send("auth-token", strings.Replace(expiring, `,"dedupeKey":"tok-1"`, "", 1))
	g.now = g.now.Add(time.Minute)
	g.send("auth-token", strings.Replace(strings.Replace(expiring, `,"dedupeKey":"tok-1"`, "", 1), `"severity":"warning"`, `"severity":"danger"`, 1))
	rec := g.do("GET", path, "", &alice, nil)
	if got := strings.TrimSpace(rec.Body.String()); got != `{"items":{"unread":{"count":2,"label":"2 unread notifications","tone":"danger"}}}` {
		t.Errorf("two: %s", got)
	}
	g.do("POST", inboxReadPath, `{"all":true}`, &alice, nil)
	if got := strings.TrimSpace(g.do("GET", path, "", &alice, nil).Body.String()); got != `{"items":{}}` {
		t.Errorf("all read: %s", got)
	}
	if got := strings.TrimSpace(g.do("GET", path+"?entity=component:default/a", "", &alice, nil).Body.String()); got != `{"items":{}}` {
		t.Errorf("entity: %s", got)
	}
	if rec := g.do("GET", path, "", nil, nil); rec.Code != 401 {
		t.Errorf("no identity: %d", rec.Code)
	}
}
