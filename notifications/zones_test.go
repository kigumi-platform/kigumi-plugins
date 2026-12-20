package main

import (
	"encoding/json"
	"testing"
)

// A sender's timestamps are written in each reader's zone: the one they
// chose, else their profile's, else kigumi.yml's; a group as a whole reads
// them in its own zone, never its members'. The page's zone wins on pages.
func TestTimestampsInEachZone(t *testing.T) {
	t.Setenv("KIGUMI_TIMEZONE", "UTC")
	g := newRig(t)
	g.core.channels = []fakeChannel{{plugin: "notify-email", id: "email", address: "email"}}
	g.core.groups = map[string][]string{"group:default/dev": {"user:default/alice", "user:default/bob", "user:default/carol"}}
	g.core.groupEmails = map[string]string{"group:default/dev": "dev@example.com"}
	g.core.emails = map[string]string{alice.sub: "alice@example.com", bob.sub: "bob@example.com", "user:default/carol": "carol@example.com"}
	g.core.zones = map[string]string{alice.sub: "Europe/Berlin", bob.sub: "Europe/Berlin", "group:default/dev": "America/New_York"}
	g.core.chosen = map[string]string{alice.sub: "Asia/Tokyo"} // wins over her profile
	g.policy("dev", `{"group":"group:default/dev","routes":[{"to":"email"}]}`)
	g.put("/api/notifications/preferences", `{"topics":{"auth-token/token-expiring":{"email":true}}}`, alice)
	carol := who{sub: "user:default/carol", groups: []string{"group:default/dev"}}

	rec := g.send("auth-token", `{"to":["user:default/alice","group:default/dev"],"topic":"token-expiring","title":"Expires {at|date}",
		"body":"At {at}; {missing} stays.","timestamps":{"at":"2027-01-18T23:30:00Z"}}`)
	if rec.Code != 202 {
		t.Fatalf("send: %d %s", rec.Code, rec.Body)
	}
	for _, c := range []struct {
		w     who
		query string
		title string
		body  string
	}{
		{alice, "", "Expires Jan 19, 2027", "At Jan 19, 2027, 08:30 JST; {missing} stays."},
		{bob, "", "Expires Jan 19, 2027", "At Jan 19, 2027, 00:30 CET; {missing} stays."},
		{carol, "", "Expires Jan 18, 2027", "At Jan 18, 2027, 23:30 UTC; {missing} stays."},
		{bob, "?timezone=Asia/Tokyo", "Expires Jan 19, 2027", "At Jan 19, 2027, 08:30 JST; {missing} stays."},
		{bob, "?timezone=%2B09:00", "Expires Jan 19, 2027", "At Jan 19, 2027, 00:30 CET; {missing} stays."},
	} {
		got := g.do("GET", "/api/notifications/notifications"+c.query, "", &c.w, nil)
		items, _ := decodeItems(t, got.Body.Bytes())
		if len(items) != 1 || items[0]["title"] != c.title || items[0]["body"] != c.body {
			t.Errorf("%s%s: %v", c.w.sub, c.query, items)
		}
	}
	byTo := map[string]map[string]any{}
	for _, d := range g.deliveries("?channel=email") {
		byTo[d["to"].(map[string]any)["ref"].(string)] = d
	}
	for ref, want := range map[string][2]string{
		alice.sub:           {"Asia/Tokyo", "At Jan 19, 2027, 08:30 JST; {missing} stays."},
		"group:default/dev": {"America/New_York", "At Jan 18, 2027, 18:30 EST; {missing} stays."},
	} {
		d := byTo[ref]
		if d == nil {
			t.Errorf("no email to %s: %v", ref, byTo)
			continue
		}
		p := d["notification"].(map[string]any)
		if d["to"].(map[string]any)["timezone"] != want[0] || p["body"] != want[1] || p["timestamps"].(map[string]any)["at"] != "2027-01-18T23:30:00Z" {
			t.Errorf("%s: %v %v", ref, d["to"], p)
		}
	}
	for _, bad := range []string{`{"Bad":"2027-01-01T00:00:00Z"}`, `{"a":"tomorrow"}`} {
		if rec := g.send("auth-token", `{"to":["user:default/alice"],"topic":"token-expiring","title":"x","timestamps":`+bad+`}`); rec.Code != 400 {
			t.Errorf("%s: %d", bad, rec.Code)
		}
	}
}

// decodeItems reads an inbox list answer.
func decodeItems(t *testing.T, b []byte) ([]map[string]any, int) {
	t.Helper()
	var out struct {
		Items  []map[string]any `json:"items"`
		Unread int              `json:"unread"`
	}
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("%v: %s", err, b)
	}
	return out.Items, out.Unread
}
