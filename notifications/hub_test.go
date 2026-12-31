package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
)

// work tries every delivery due now once.
func (g *rig) work() {
	g.t.Helper()
	due, err := g.s.deliveries.due(context.Background(), g.now, 100)
	if err != nil {
		g.t.Fatal(err)
	}
	for _, d := range due {
		g.s.attempt(context.Background(), d)
	}
}

// deliveries answers every delivery, as an administrator sees them.
func (g *rig) deliveries(query string) []map[string]any {
	g.t.Helper()
	admin := who{sub: "user:default/root"}
	g.allow(manages(admin)...)
	return g.deliveriesAs(admin, "?scope=all&"+strings.TrimPrefix(query, "?"))
}

func (g *rig) deliveriesAs(as who, query string) []map[string]any {
	g.t.Helper()
	rec := g.do("GET", "/api/notifications/deliveries"+query, "", &as, nil)
	if rec.Code != http.StatusOK {
		g.t.Fatalf("deliveries: %d %s", rec.Code, rec.Body)
	}
	var out struct {
		Items []map[string]any `json:"items"`
	}
	json.Unmarshal(rec.Body.Bytes(), &out)
	return out.Items
}

// manages grants w every area's manage permission.
func manages(w who) []string {
	return []string{w.sub + " notifications.admin.deliveries.manage", w.sub + " notifications.admin.silences.manage"}
}

// allow installs a permission plugin, if none is, that grants these
// "<sub> <permission>" pairs as well.
func (g *rig) allow(perms ...string) {
	g.core.mu.Lock()
	if g.core.perms == nil {
		g.core.perms = map[string]bool{}
	}
	for _, p := range perms {
		g.core.perms[p] = true
	}
	g.core.mu.Unlock()
	g.s.authz.Reset()
}

func (g *rig) delivered() []map[string]any {
	g.core.mu.Lock()
	defer g.core.mu.Unlock()
	out := g.core.delivered
	g.core.delivered = nil
	return out
}

func (g *rig) put(path, body string, as who) *http.Response {
	g.t.Helper()
	rec := g.do("PUT", path, body, &as, nil)
	return rec.Result()
}

func expiringTo(to string) string {
	return `{"to":[` + to + `],"topic":"token-expiring","title":"Token expires","link":"/tokens/","severity":"warning","labels":{"entity":"component:default/receipts"}}`
}

func leaked(to string) string {
	return `{"to":[` + to + `],"topic":"token-leaked","title":"Token leaked","severity":"danger"}`
}

func TestPreferencesMuteTopic(t *testing.T) {
	g := newRig(t)
	if res := g.put("/api/notifications/preferences", `{"topics":{"auth-token/token-expiring":{"inbox":false}}}`, alice); res.StatusCode != 200 {
		t.Fatal(res.StatusCode)
	}
	g.send("auth-token", expiringTo(`"user:default/alice"`))
	if items, _ := g.inbox(alice); len(items) != 0 {
		t.Errorf("muted topic delivered: %v", items)
	}
	// Required topics ignore it.
	g.send("auth-token", leaked(`"user:default/alice"`))
	if items, _ := g.inbox(alice); len(items) != 1 {
		t.Errorf("required: %v", items)
	}
	rec := g.do("GET", "/api/notifications/preferences", "", &alice, nil)
	var p struct {
		Topics []topicChoice        `json:"topics"`
		Groups map[string]groupPref `json:"groups"`
	}
	json.Unmarshal(rec.Body.Bytes(), &p)
	if len(p.Topics) != 2 || p.Topics[0].Key != "auth-token/token-expiring" || p.Topics[0].Inbox || !p.Topics[1].Inbox || !p.Topics[1].Required {
		t.Errorf("preferences: %+v", p.Topics)
	}
	if _, ok := p.Groups["group:default/dev"]; !ok {
		t.Errorf("groups: %v", p.Groups)
	}
	if res := g.put("/api/notifications/preferences", `{"topics":{"nope":{}}}`, alice); res.StatusCode != 400 {
		t.Errorf("bad topic key: %d", res.StatusCode)
	}
}

func TestGroupSettingsAndOverrides(t *testing.T) {
	g := newRig(t)
	g.core.groups = map[string][]string{"group:default/dev": {"user:default/alice", "user:default/bob"}}
	// alice opts out of what dev sends her inbox; bob still gets it.
	g.put("/api/notifications/preferences", `{"groups":{"group:default/dev":{"inbox":false}}}`, alice)
	g.send("auth-token", expiringTo(`"group:default/dev"`))
	if a, _ := g.inbox(alice); len(a) != 0 {
		t.Errorf("alice: %v", a)
	}
	if b, _ := g.inbox(bob); len(b) != 1 {
		t.Errorf("bob: %v", b)
	}
	// Named as well, she gets it, as direct.
	g.send("auth-token", expiringTo(`"group:default/dev","user:default/alice"`))
	if a, _ := g.inbox(alice); len(a) != 1 || a[0]["reason"].(map[string]any)["type"] != "direct" {
		t.Errorf("named: %v", a)
	}
	// The group's policy turns its inbox off: bob no longer gets it.
	g.policy("dev", `{"group":"group:default/dev","inbox":false}`)
	g.send("auth-token", `{"to":["group:default/dev"],"topic":"token-expiring","title":"Second","dedupeKey":"2"}`)
	if b, _ := g.inbox(bob); len(b) != 2 {
		t.Errorf("group inbox off: %v", b)
	}
	// A required topic still reaches the members.
	g.send("auth-token", leaked(`"group:default/dev"`))
	if b, _ := g.inbox(bob); len(b) != 3 {
		t.Errorf("required through a group: %v", b)
	}
	// What the group takes: warning and above, this topic, prod only.
	g.policy("dev", `{"group":"group:default/dev","minSeverity":"warning","topics":["auth-token/token-expiring"],
		"match":[{"name":"label.env","op":"=~","value":"prod.*"}]}`)
	g.send("auth-token", `{"to":["group:default/dev"],"topic":"token-expiring","title":"Info","severity":"info","dedupeKey":"3","labels":{"env":"prod"}}`)
	g.send("auth-token", `{"to":["group:default/dev"],"topic":"token-expiring","title":"Staging","severity":"warning","dedupeKey":"4","labels":{"env":"staging"}}`)
	if b, _ := g.inbox(bob); len(b) != 3 {
		t.Errorf("left out: %v", b)
	}
	g.send("auth-token", `{"to":["group:default/dev"],"topic":"token-expiring","title":"Prod","severity":"warning","dedupeKey":"5","labels":{"env":"prod-eu"}}`)
	if b, _ := g.inbox(bob); len(b) != 4 {
		t.Errorf("taken: %v", b)
	}
	// Groups show their policy, read as the person asking.
	rec := g.do("GET", "/api/notifications/groups", "", &alice, nil)
	if !strings.Contains(rec.Body.String(), `"ref":"notificationpolicy.notify.kigumi:default/dev"`) || !strings.Contains(rec.Body.String(), `"minSeverity":"warning"`) {
		t.Errorf("groups: %s", rec.Body)
	}
	if as := g.core.policyAs[len(g.core.policyAs)-1]; as == "" {
		t.Error("policies listed as the plugin, not the person")
	}
	// Members may silence for their group: the Silences page offers it.
	if !strings.Contains(rec.Body.String(), `"canSilence":true`) {
		t.Errorf("canSilence: %s", rec.Body)
	}
	// A policy with an email route shows the group's address.
	g.core.groupEmails = map[string]string{"group:default/dev": "dev@example.com"}
	if !strings.Contains(rec.Body.String(), `"ref":"group:default/dev"`) || strings.Contains(rec.Body.String(), `"email":"`) {
		t.Errorf("no email route, no email: %s", rec.Body)
	}
	g.policy("dev", `{"group":"group:default/dev","routes":[{"to":"email"}]}`)
	if rec := g.do("GET", "/api/notifications/groups", "", &alice, nil); !strings.Contains(rec.Body.String(), `"email":"dev@example.com"`) {
		t.Errorf("email route: %s", rec.Body)
	}
	// A policy that breaks the rules is none: the group has the defaults.
	g.policy("dev", `{"group":"group:default/dev","inbox":false,"minSeverity":"loud"}`)
	g.send("auth-token", `{"to":["group:default/dev"],"topic":"token-expiring","title":"Defaults","severity":"info","dedupeKey":"6"}`)
	if b, _ := g.inbox(bob); len(b) != 5 {
		t.Errorf("broken policy: %v", b)
	}
	// There is no changing a group's routing here: it is code.
	if res := g.put("/api/notifications/groups/default/dev", `{"inbox":true}`, alice); res.StatusCode != http.StatusNotFound && res.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("put a group: %d", res.StatusCode)
	}
	// With a permission plugin, only groups.manage lets a member silence
	// for the group, and the Silences page offers only what they can.
	g.allow("user:default/nobody notifications.groups.manage")
	if rec := g.do("GET", "/api/notifications/groups", "", &alice, nil); !strings.Contains(rec.Body.String(), `"canSilence":false`) {
		t.Errorf("canSilence without groups.manage: %s", rec.Body)
	}
	g.allow(alice.sub + " notifications.groups.manage")
	if rec := g.do("GET", "/api/notifications/groups", "", &alice, nil); !strings.Contains(rec.Body.String(), `"canSilence":true`) {
		t.Errorf("canSilence with groups.manage: %s", rec.Body)
	}
}

func TestSilences(t *testing.T) {
	g := newRig(t)
	g.core.groups = map[string][]string{"group:default/dev": {"user:default/alice", "user:default/bob"}}
	week := g.now.Add(7 * day).Format(time.RFC3339)
	rec := g.do("POST", "/api/notifications/silences", `{"scope":"user","matchers":[{"name":"label.entity","op":"=~","value":"component:default/rec.*"}],"endsAt":"`+week+`","comment":"noisy"}`, &alice, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	var sil map[string]any
	json.Unmarshal(rec.Body.Bytes(), &sil)
	g.send("auth-token", expiringTo(`"group:default/dev"`))
	if a, _ := g.inbox(alice); len(a) != 0 {
		t.Errorf("silenced: %v", a)
	}
	if b, _ := g.inbox(bob); len(b) != 1 {
		t.Errorf("bob is not silenced: %v", b)
	}
	if d := g.deliveries("?status=silenced"); len(d) != 1 || d[0]["silence"] != sil["id"] || d[0]["channel"] != "inbox" {
		t.Errorf("record: %v", d)
	}
	// A personal silence does not hold back a required topic.
	g.do("POST", "/api/notifications/silences", `{"scope":"user","matchers":[{"name":"plugin","op":"=","value":"auth-token"}],"endsAt":"`+week+`","comment":"all"}`, &alice, nil)
	g.send("auth-token", leaked(`"user:default/alice"`))
	if a, _ := g.inbox(alice); len(a) != 1 {
		t.Errorf("required silenced by a user: %v", a)
	}
	// Bob cannot end alice's silence; she can.
	id := sil["id"].(string)
	if rec := g.do("DELETE", "/api/notifications/silences/"+id, "", &bob, nil); rec.Code != http.StatusNotFound {
		t.Errorf("bob ends: %d", rec.Code)
	}
	if rec := g.do("DELETE", "/api/notifications/silences/"+id, "", &alice, nil); rec.Code != http.StatusOK {
		t.Errorf("alice ends: %d %s", rec.Code, rec.Body)
	}
	if rec := g.do("DELETE", "/api/notifications/silences/"+id, "", &alice, nil); rec.Code != http.StatusConflict {
		t.Errorf("ended twice: %d", rec.Code)
	}
	// Global silences need the manage permission and hold back required ones.
	if rec := g.do("POST", "/api/notifications/silences", `{"scope":"global","matchers":[{"name":"topic","op":"=","value":"token-leaked"}],"endsAt":"`+week+`","comment":"drill"}`, &alice, nil); rec.Code != http.StatusForbidden {
		t.Errorf("global by a user: %d", rec.Code)
	}
	root := who{sub: "user:default/root"}
	g.allow(root.sub + " notifications.admin.silences.manage")
	if rec := g.do("POST", "/api/notifications/silences", `{"scope":"global","matchers":[{"name":"topic","op":"=","value":"token-leaked"}],"endsAt":"`+week+`","comment":"drill"}`, &root, nil); rec.Code != http.StatusCreated {
		t.Fatalf("global: %d %s", rec.Code, rec.Body)
	}
	g.send("auth-token", `{"to":["user:default/bob"],"topic":"token-leaked","title":"Leak 2","dedupeKey":"2"}`)
	if b, _ := g.inbox(bob); len(b) != 1 {
		t.Errorf("global silence: %v", b)
	}
	// Everyone sees global silences; alice sees her own, bob not hers.
	list := func(w who) int {
		var out struct{ Items []map[string]any }
		json.Unmarshal(g.do("GET", "/api/notifications/silences", "", &w, nil).Body.Bytes(), &out)
		return len(out.Items)
	}
	if a, b := list(alice), list(bob); a != 3 || b != 1 {
		t.Errorf("visible: alice %d bob %d", a, b)
	}
	for _, bad := range []string{
		`{"scope":"user","matchers":[],"endsAt":"` + week + `","comment":"x"}`,
		`{"scope":"user","matchers":[{"name":"color","op":"=","value":"x"}],"endsAt":"` + week + `","comment":"x"}`,
		`{"scope":"user","matchers":[{"name":"topic","op":"=~","value":"("}],"endsAt":"` + week + `","comment":"x"}`,
		`{"scope":"user","matchers":[{"name":"topic","op":"=","value":"x"}],"endsAt":"` + g.now.Add(100*day).Format(time.RFC3339) + `","comment":"x"}`,
		`{"scope":"user","matchers":[{"name":"topic","op":"=","value":"x"}],"endsAt":"` + week + `","comment":" "}`,
		`{"scope":"group","owner":"group:default/ops","matchers":[{"name":"topic","op":"=","value":"x"}],"endsAt":"` + week + `","comment":"x"}`,
	} {
		if rec := g.do("POST", "/api/notifications/silences", bad, &alice, nil); rec.Code != 400 && rec.Code != 403 {
			t.Errorf("%s: %d", bad, rec.Code)
		}
	}
}

func TestEmailDeliveryAndRetries(t *testing.T) {
	g := newRig(t)
	g.core.channels = []fakeChannel{{plugin: "notify-email", id: "email", address: "email"}}
	g.core.emails = map[string]string{alice.sub: "alice@example.com"}
	g.put("/api/notifications/preferences", `{"topics":{"auth-token/token-expiring":{"email":true}}}`, alice)
	g.send("auth-token", expiringTo(`"user:default/alice"`))
	d := g.deliveries("?channel=email")
	if len(d) != 1 || d[0]["status"] != "pending" || d[0]["to"].(map[string]any)["email"] != "alice@example.com" {
		t.Fatalf("pending: %v", d)
	}
	g.work()
	got := g.delivered()
	if len(got) != 1 || got[0]["plugin"] != "notify-email" || got[0]["attempt"] != float64(1) ||
		got[0]["notification"].(map[string]any)["url"] != "https://kigumi.example.com/tokens/" {
		t.Errorf("delivered: %v", got)
	}
	if d := g.deliveries("?channel=email"); d[0]["status"] != "sent" || d[0]["message"] != "250 OK" {
		t.Errorf("sent: %v", d)
	}

	// 503: tried again later, with the same id, until attempts run out.
	g.core.channelStatus = http.StatusServiceUnavailable
	g.s.applyConfig([]byte(`{"deliveryAttempts":2}`))
	g.send("auth-token", `{"to":["user:default/alice"],"topic":"token-expiring","title":"Again","dedupeKey":"2"}`)
	g.work()
	d = g.deliveries("?status=pending")
	if len(d) != 1 || d[0]["attempts"] != float64(1) || !strings.Contains(d[0]["error"].(string), "503") {
		t.Fatalf("retry: %v", d)
	}
	g.work() // not due yet
	if n := len(g.delivered()); n != 1 {
		t.Errorf("tried before its time: %d", n)
	}
	g.now = g.now.Add(time.Hour)
	g.work()
	if d := g.deliveries("?status=failed"); len(d) != 1 || d[0]["attempts"] != float64(2) {
		t.Errorf("failed: %v", d)
	}
	ids := g.delivered()
	if len(ids) != 1 {
		t.Fatalf("second try: %v", ids)
	}
	// An administrator tries it again.
	g.core.channelStatus = 0
	id := g.deliveries("?status=failed")[0]["id"].(string)
	root := who{sub: "user:default/root"}
	if rec := g.do("POST", "/api/notifications/deliveries/"+id+"/retry", "", &root, nil); rec.Code != http.StatusOK {
		t.Fatalf("retry: %d %s", rec.Code, rec.Body)
	}
	g.work()
	if d := g.deliveries("?status=sent"); len(d) != 2 {
		t.Errorf("after retry: %v", d)
	}
	if rec := g.do("POST", "/api/notifications/deliveries/"+id+"/retry", "", &root, nil); rec.Code != http.StatusConflict {
		t.Errorf("retry of a sent one: %d", rec.Code)
	}
	// 400: never tried again.
	g.core.channelStatus = http.StatusBadRequest
	g.send("auth-token", `{"to":["user:default/alice"],"topic":"token-expiring","title":"Bad","dedupeKey":"3"}`)
	g.work()
	if d := g.deliveries("?status=failed"); len(d) != 1 || d[0]["attempts"] != float64(1) {
		t.Errorf("permanent: %v", d)
	}
	// Only administrators see everyone's.
	if rec := g.do("GET", "/api/notifications/deliveries?scope=all", "", &alice, nil); rec.Code != http.StatusForbidden {
		t.Errorf("alice sees everyone's: %d", rec.Code)
	}
}

// People see their own deliveries and their groups'; the record
// permission shows everyone's, and only managers try others' again.
func TestDeliveryScopes(t *testing.T) {
	g := newRig(t)
	g.core.channels = []fakeChannel{{plugin: "notify-email", id: "email", address: "email"}}
	g.core.emails = map[string]string{alice.sub: "alice@example.com"}
	g.core.groups = map[string][]string{"group:default/dev": {alice.sub}, "group:default/qa": {"user:default/carol"}}
	g.core.groupEmails = map[string]string{"group:default/dev": "dev@example.com", "group:default/qa": "qa@example.com"}
	carol := who{sub: "user:default/carol", groups: []string{"group:default/qa"}}
	desk := who{sub: "user:default/desk"}
	root := who{sub: "user:default/root"}
	g.allow(alice.sub+" notifications.groups.manage", carol.sub+" notifications.groups.manage",
		desk.sub+" notifications.admin.deliveries.read", desk.sub+" notifications.admin.silences.read")
	g.allow(manages(root)...)
	g.policy("dev", `{"group":"group:default/dev","routes":[{"to":"email"}]}`)
	g.policy("qa", `{"group":"group:default/qa","routes":[{"to":"email"}]}`)
	g.send("auth-token", expiringTo(`"group:default/dev"`))
	g.send("auth-token", `{"to":["group:default/qa"],"topic":"token-expiring","title":"QA","dedupeKey":"qa"}`)
	g.send("auth-token", leaked(`"user:default/alice"`))

	relations := func(items []map[string]any) map[string]string {
		out := map[string]string{}
		for _, d := range items {
			r, _ := d["relation"].(string)
			out[d["to"].(map[string]any)["ref"].(string)] = r
		}
		return out
	}
	if got := relations(g.deliveriesAs(alice, "")); !maps.Equal(got, map[string]string{"group:default/dev": "group", alice.sub: "self"}) {
		t.Errorf("alice's: %v", got)
	}
	if got := relations(g.deliveriesAs(desk, "?scope=all")); len(got) != 3 || got["group:default/qa"] != "" {
		t.Errorf("everyone's: %v", got)
	}
	if rec := g.do("GET", "/api/notifications/deliveries?scope=everything", "", &alice, nil); rec.Code != http.StatusBadRequest {
		t.Errorf("bad scope: %d", rec.Code)
	}
	qa := g.deliveries("?to=group:default/qa")[0]["id"].(string)
	// Someone else's is not there for alice; the record shows it but only
	// managers try it again.
	if rec := g.do("GET", "/api/notifications/deliveries/"+qa+"/preview", "", &alice, nil); rec.Code != http.StatusNotFound {
		t.Errorf("alice previews qa's: %d", rec.Code)
	}
	if rec := g.do("POST", "/api/notifications/deliveries/"+qa+"/retry", "", &alice, nil); rec.Code != http.StatusNotFound {
		t.Errorf("alice retries qa's: %d", rec.Code)
	}
	if rec := g.do("GET", "/api/notifications/deliveries/"+qa+"/preview", "", &desk, nil); rec.Code != http.StatusOK {
		t.Errorf("desk previews: %d %s", rec.Code, rec.Body)
	}
	if rec := g.do("POST", "/api/notifications/deliveries/"+qa+"/retry", "", &desk, nil); rec.Code != http.StatusForbidden {
		t.Errorf("desk retries: %d", rec.Code)
	}
	if rec := g.do("POST", "/api/notifications/deliveries/"+qa+"/retry", "", &root, nil); rec.Code != http.StatusConflict {
		t.Errorf("manager retries a pending one: %d", rec.Code)
	}

	// Groups and silences: one's own, or everyone's for managers.
	if rec := g.do("GET", "/api/notifications/groups?scope=all", "", &alice, nil); rec.Code != http.StatusForbidden {
		t.Errorf("alice lists every group: %d", rec.Code)
	}
	var groups struct {
		Items    []groupItem   `json:"items"`
		Defaults groupDefaults `json:"defaults"`
	}
	rec := g.do("GET", "/api/notifications/groups?scope=all", "", &desk, nil)
	json.Unmarshal(rec.Body.Bytes(), &groups)
	if len(groups.Items) != 2 || groups.Items[0].Policy.Ref != "notificationpolicy.notify.kigumi:default/dev" || groups.Defaults.MinSeverity != "info" {
		t.Errorf("every group: %s", rec.Body)
	}
	if rec := g.do("POST", "/api/notifications/silences", `{"scope":"user","matchers":[{"name":"topic","op":"=","value":"token-expiring"}],"endsAt":"`+g.now.Add(day).Format(time.RFC3339)+`","comment":"mine"}`, &carol, nil); rec.Code != http.StatusCreated {
		t.Fatalf("carol's silence: %d %s", rec.Code, rec.Body)
	}
	silences := func(as who, query string) string {
		return g.do("GET", "/api/notifications/silences"+query, "", &as, nil).Body.String()
	}
	if b := silences(alice, ""); strings.Contains(b, `"mine"`) {
		t.Errorf("alice sees carol's silence: %s", b)
	}
	if b := silences(root, ""); strings.Contains(b, `"mine"`) {
		t.Errorf("a manager's own silences show carol's: %s", b)
	}
	if b := silences(root, "?scope=all"); !strings.Contains(b, `"mine"`) || !strings.Contains(b, `"canEnd":true`) {
		t.Errorf("everyone's silences: %s", b)
	}
	if b := silences(desk, "?scope=all"); !strings.Contains(b, `"mine"`) || strings.Contains(b, `"canEnd":true`) {
		t.Errorf("everyone's silences for a reader: %s", b)
	}
	if rec := g.do("POST", "/api/notifications/silences", `{"scope":"global","matchers":[{"name":"topic","op":"=","value":"x"}],"endsAt":"`+g.now.Add(day).Format(time.RFC3339)+`","comment":"x"}`, &desk, nil); rec.Code != http.StatusForbidden {
		t.Errorf("reader silences everyone: %d", rec.Code)
	}
	// Administrators silence for any group, or for a person, whose it then is.
	silence := func(as who, scope, owner string) int {
		body := `{"scope":"` + scope + `","owner":"` + owner + `","matchers":[{"name":"topic","op":"=","value":"x"}],"endsAt":"` + g.now.Add(day).Format(time.RFC3339) + `","comment":"for ` + owner + `"}`
		return g.do("POST", "/api/notifications/silences", body, &as, nil).Code
	}
	for _, c := range []struct {
		as           who
		scope, owner string
		want         int
	}{
		{root, "group", "group:default/qa", http.StatusCreated},
		{root, "user", carol.sub, http.StatusCreated},
		{root, "user", "group:default/qa", http.StatusBadRequest},
		{desk, "group", "group:default/qa", http.StatusForbidden},
		{desk, "user", carol.sub, http.StatusForbidden},
		{alice, "user", carol.sub, http.StatusForbidden},
		{alice, "group", "group:default/qa", http.StatusForbidden},
	} {
		if got := silence(c.as, c.scope, c.owner); got != c.want {
			t.Errorf("%s silences %s %s: %d, want %d", c.as.sub, c.scope, c.owner, got, c.want)
		}
	}
	var carols struct{ Items []silenceItem }
	json.Unmarshal([]byte(silences(carol, "")), &carols)
	for _, x := range carols.Items {
		if x.Comment == "for "+carol.sub && (x.By != root.sub || !x.CanEnd) {
			t.Errorf("carol's silence by root: %+v", x)
		}
	}
	if b := silences(carol, ""); !strings.Contains(b, `"for user:default/carol"`) || !strings.Contains(b, `"for group:default/qa"`) {
		t.Errorf("carol's silences: %s", b)
	}
	if b := g.do("GET", "/api/notifications/preferences", "", &desk, nil).Body.String(); !strings.Contains(b, `"access":{"deliveries":{"read":true,"manage":false},"silences":{"read":true,"manage":false}}`) {
		t.Errorf("access: %s", b)
	}
}

// TestAreas ties the areas to what the viewer gets and the manifest lists.
func TestAreas(t *testing.T) {
	b, _ := json.Marshal(access{})
	var fields []string
	for _, m := range regexp.MustCompile(`"([a-z]+)":\{`).FindAllStringSubmatch(string(b), -1) {
		fields = append(fields, m[1])
	}
	var ids []string
	for _, a := range areas {
		ids = append(ids, a.id)
	}
	if !slices.Equal(fields, ids) {
		t.Errorf("access %v, areas %v", fields, ids)
	}
	s := &server{name: "notifications"}
	var names []string
	for _, p := range s.permissionList() {
		names = append(names, p["name"].(string))
	}
	for _, want := range append(s.adminPermissions(), "notifications.groups.manage", "notifications.admin.silences.manage") {
		if !slices.Contains(names, want) {
			t.Errorf("manifest lacks %s: %v", want, names)
		}
	}
}

func TestRequiredGoesToPersonalEmail(t *testing.T) {
	g := newRig(t)
	g.core.channels = []fakeChannel{{plugin: "notify-email", id: "email", address: "email"}}
	g.core.emails = map[string]string{alice.sub: "alice@example.com"}
	g.core.groups = map[string][]string{"group:default/dev": {"user:default/alice", "user:default/bob"}}
	g.send("auth-token", leaked(`"group:default/dev"`))
	// bob has no address: nothing to record for a required topic.
	d := g.deliveries("?channel=email")
	if len(d) != 1 || d[0]["to"].(map[string]any)["ref"] != alice.sub || d[0]["notification"].(map[string]any)["required"] != true {
		t.Errorf("required email: %v", d)
	}
	// Not opted in, a topic that is not required sends no email.
	g.send("auth-token", expiringTo(`"user:default/alice"`))
	if d := g.deliveries("?channel=email"); len(d) != 1 {
		t.Errorf("email without opting in: %v", d)
	}
}

func TestGroupChannels(t *testing.T) {
	g := newRig(t)
	g.core.channels = []fakeChannel{
		{plugin: "notify-email", id: "email", address: "email"},
		{plugin: "notify-webhook", id: "webhook", address: "destination", destinations: []string{"ops", "gone"}},
	}
	g.core.groups = map[string][]string{"group:default/dev": {"user:default/alice"}, "group:default/qa": {}}
	g.core.groupEmails = map[string]string{"group:default/dev": "dev@example.com"}
	carol := who{sub: "user:default/carol", groups: []string{"group:default/qa"}}
	g.allow(alice.sub+" notifications.groups.manage", carol.sub+" notifications.groups.manage")
	// Every route that matches, once each: ops twice is one delivery; the
	// danger-only route is left out.
	g.policy("dev", `{"group":"group:default/dev","routes":[{"to":"email"},{"to":"webhook/ops"},{"to":"webhook/ops","topics":["auth-token/token-expiring"]},
		{"to":"webhook/gone"},{"to":"webhook/pager","minSeverity":"danger"}]}`)
	g.core.channels[1].destinations = []string{"ops", "pager"}
	g.send("auth-token", expiringTo(`"group:default/dev"`))
	byChannel := map[string]map[string]any{}
	for _, d := range g.deliveries("") {
		byChannel[d["channel"].(string)+" "+d["status"].(string)] = d
	}
	if d := byChannel["email pending"]; d == nil || d["to"].(map[string]any)["email"] != "dev@example.com" {
		t.Errorf("group email: %v", byChannel)
	}
	if d := byChannel["webhook pending"]; d == nil || d["to"].(map[string]any)["destination"] != "ops" || d["route"] != "notificationpolicy.notify.kigumi:default/dev to webhook/ops" {
		t.Errorf("webhook: %v", byChannel)
	}
	if n := len(g.deliveries("")); n != 3 {
		t.Errorf("%d deliveries, want email, ops and gone", n)
	}
	if d := byChannel["webhook failed"]; d == nil || !strings.Contains(d["error"].(string), "no destination gone") {
		t.Errorf("unknown destination: %v", byChannel)
	}
	g.work()
	if n := len(g.delivered()); n != 2 {
		t.Errorf("delivered %d", n)
	}
	// A group silence holds back its own channels too.
	if rec := g.do("POST", "/api/notifications/silences", `{"scope":"group","owner":"group:default/dev","matchers":[{"name":"channel","op":"=","value":"webhook"}],"endsAt":"`+g.now.Add(day).Format(time.RFC3339)+`","comment":"maintenance"}`, &alice, nil); rec.Code != http.StatusCreated {
		t.Fatalf("group silence: %d %s", rec.Code, rec.Body)
	}
	g.send("auth-token", `{"to":["group:default/dev"],"topic":"token-expiring","title":"Again","dedupeKey":"2"}`)
	// The notice of the silence to the group's webhook is held back too.
	silenced := slices.DeleteFunc(g.deliveries("?status=silenced"), func(d map[string]any) bool {
		return d["notification"].(map[string]any)["plugin"] != "auth-token"
	})
	if len(silenced) != 1 || silenced[0]["channel"] != "webhook" {
		t.Errorf("group silence: %v", silenced)
	}
	// Danger goes to the pager as well (held back by the same silence).
	g.send("auth-token", `{"to":["group:default/dev"],"topic":"token-expiring","title":"Bad","severity":"danger","dedupeKey":"d"}`)
	if d := g.deliveries("?status=silenced"); !slices.ContainsFunc(d, func(x map[string]any) bool { return x["to"].(map[string]any)["destination"] == "pager" }) {
		t.Errorf("danger route: %v", d)
	}
	// Channels are listed for the preferences page.
	rec := g.do("GET", "/api/notifications/channels", "", &alice, nil)
	if !strings.Contains(rec.Body.String(), `{"name":"ops","groups":["*"]}`) {
		t.Errorf("channels: %s", rec.Body)
	}
	// A group with no address records why.
	g.policy("qa", `{"group":"group:default/qa","routes":[{"to":"email"}]}`)
	g.send("auth-token", `{"to":["group:default/qa"],"topic":"token-expiring","title":"QA","dedupeKey":"3"}`)
	if d := g.deliveries("?to=group:default/qa"); len(d) != 1 || !strings.Contains(d[0]["error"].(string), "no email address") {
		t.Errorf("no address: %v", d)
	}
}

func TestLabels(t *testing.T) {
	g := newRig(t)
	for _, bad := range []string{
		`{"to":["user:default/alice"],"topic":"token-expiring","title":"x","labels":{"Entity":"x"}}`,
		`{"to":["user:default/alice"],"topic":"token-expiring","title":"x","labels":{"a":"x\ny"}}`,
	} {
		if rec := g.send("auth-token", bad); rec.Code != 400 {
			t.Errorf("%s: %d", bad, rec.Code)
		}
	}
	g.send("auth-token", expiringTo(`"user:default/alice"`))
	if a, _ := g.inbox(alice); len(a) != 1 || a[0]["labels"].(map[string]any)["entity"] != "component:default/receipts" {
		t.Errorf("labels: %v", a)
	}
}

// TestPagesAndScripts ties the pages to the scripts the server serves: each
// page loads one that is there, each import is one that is there, and each
// web file is served.
func TestPagesAndScripts(t *testing.T) {
	g := newRig(t)
	src := regexp.MustCompile(`src="(?:\.\./)*assets/([a-z]+\.js)"`)
	imp := regexp.MustCompile(`from "\./([a-z]+\.js)"`)
	served := map[string]bool{}
	for path, page := range pages {
		rec := g.do("GET", "/notifications"+path, "", nil, map[string]string{"X-Forwarded-Prefix": "/notifications"})
		if rec.Code != 200 || rec.Header().Get("Content-Security-Policy") == "" {
			t.Errorf("%s: %d", path, rec.Code)
		}
		// Administrators' pages are not part of the person's Settings.
		if admin := strings.HasPrefix(path, "/admin/"); admin != bytes.Contains(page.body, []byte("<kigumi-shell admin>")) {
			t.Errorf("%s: admin page %v, but marked otherwise", path, admin)
		}
		m := src.FindSubmatch(page.body)
		if m == nil || scripts[string(m[1])].body == nil {
			t.Errorf("%s loads no script the server has", path)
			continue
		}
		served[string(m[1])] = true
	}
	for name, js := range scripts {
		for _, m := range imp.FindAllSubmatch(js.body, -1) {
			if scripts[string(m[1])].body == nil {
				t.Errorf("%s imports %s, which is not served", name, m[1])
			}
			served[string(m[1])] = true
		}
		if rec := g.do("GET", "/notifications/assets/"+name, "", nil, nil); rec.Code != 200 {
			t.Errorf("%s: %d", name, rec.Code)
		}
	}
	files, _ := webFS.ReadDir("web")
	for _, f := range files {
		name := f.Name()
		if strings.HasSuffix(name, ".html") {
			b, _ := webFS.ReadFile("web/" + name)
			if !slices.ContainsFunc(slices.Collect(maps.Values(pages)), func(a asset) bool { return string(a.body) == string(b) }) {
				t.Errorf("web/%s is no page", name)
			}
		} else if !served[name] {
			t.Errorf("web/%s is not loaded by any page", name)
		}
	}
	if rec := g.do("GET", "/notifications/silences", "", nil, map[string]string{"X-Forwarded-Prefix": "/notifications"}); rec.Code != http.StatusMovedPermanently {
		t.Errorf("no slash: %d", rec.Code)
	}
}

func TestDefaults(t *testing.T) {
	g := newRig(t)
	g.core.channels = []fakeChannel{{plugin: "notify-email", id: "email", address: "email"}}
	g.core.emails = map[string]string{alice.sub: "alice@example.com"}
	g.core.groups = map[string][]string{"group:default/dev": {"user:default/alice"}}
	g.core.groupEmails = map[string]string{"group:default/dev": "dev@example.com"}
	if err := g.s.applyConfig([]byte(`{"groupDefaults":{"email":true,"minSeverity":"warning"},"personalEmail":true}`)); err != nil {
		t.Fatal(err)
	}
	// dev chose nothing: the defaults send its email, and leave out info.
	g.send("auth-token", expiringTo(`"group:default/dev","user:default/alice"`))
	g.send("auth-token", `{"to":["group:default/dev"],"topic":"token-expiring","title":"Info","severity":"info","dedupeKey":"2"}`)
	to := map[string]int{}
	for _, d := range g.deliveries("?channel=email") {
		to[d["to"].(map[string]any)["ref"].(string)]++
	}
	if to["group:default/dev"] != 1 || to[alice.sub] != 1 {
		t.Errorf("defaults: %v", to)
	}
	rec := g.do("GET", "/api/notifications/preferences", "", &alice, nil)
	if !strings.Contains(rec.Body.String(), `"emailDefault":true`) {
		t.Errorf("preferences: %s", rec.Body)
	}
	// Their own choices win, and a policy replaces the defaults whole.
	g.put("/api/notifications/preferences", `{"topics":{"auth-token/token-expiring":{"email":false}}}`, alice)
	g.policy("dev", `{"group":"group:default/dev"}`)
	g.send("auth-token", `{"to":["group:default/dev","user:default/alice"],"topic":"token-expiring","title":"Third","dedupeKey":"3"}`)
	if n := len(g.deliveries("?channel=email")); n != 2 {
		t.Errorf("choices did not win: %d", n)
	}
	if err := g.s.applyConfig([]byte(`{"groupDefaults":{"minSeverity":"loud"}}`)); err == nil {
		t.Error("bad minSeverity taken")
	}
}

func TestPreview(t *testing.T) {
	g := newRig(t)
	g.core.channels = []fakeChannel{
		{plugin: "notify-email", id: "email", address: "email"},
		{plugin: "notify-webhook", id: "webhook", address: "destination", destinations: []string{"ops"}},
	}
	g.core.groups = map[string][]string{"group:default/dev": {"user:default/alice"}}
	g.core.groupEmails = map[string]string{"group:default/dev": "dev@example.com"}
	g.policy("dev", `{"group":"group:default/dev","routes":[{"to":"email"},{"to":"webhook/ops"}]}`)
	g.send("auth-token", expiringTo(`"group:default/dev"`))
	ids := map[string]string{}
	for _, d := range g.deliveries("") {
		ids[d["channel"].(string)] = d["id"].(string)
	}
	root := who{sub: "user:default/root"}
	rec := g.do("GET", "/api/notifications/deliveries/"+ids["email"]+"/preview", "", &root, nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"value":"dev@example.com"`) || strings.Contains(rec.Body.String(), "secret") {
		t.Errorf("email preview: %d %s", rec.Code, rec.Body)
	}
	if rec := g.do("GET", "/api/notifications/deliveries/"+ids["webhook"]+"/preview", "", &root, nil); rec.Code != 404 || !strings.Contains(rec.Body.String(), "no_preview") {
		t.Errorf("no preview: %d %s", rec.Code, rec.Body)
	}
	// A member the permission plugin does not let change dev's settings
	// does not see its deliveries.
	if rec := g.do("GET", "/api/notifications/deliveries/"+ids["email"]+"/preview", "", &alice, nil); rec.Code != 404 {
		t.Errorf("alice previews: %d", rec.Code)
	}
	if rec := g.do("GET", "/api/notifications/deliveries/nope/preview", "", &root, nil); rec.Code != 404 {
		t.Errorf("unknown: %d", rec.Code)
	}
}

// TestSilenceFields ties the pages' matcher fields (common.js MATCHERS) to
// the server's.
func TestSilenceFields(t *testing.T) {
	js := string(scripts["common.js"].body)
	start := strings.Index(js, "export const MATCHERS = {")
	end := strings.Index(js[start:], "\n};")
	if start < 0 || end < 0 {
		t.Fatal("no MATCHERS in common.js")
	}
	var names []string
	for _, m := range regexp.MustCompile(`(?m)^  ([a-z]+): \[`).FindAllStringSubmatch(js[start:start+end], -1) {
		names = append(names, m[1])
	}
	if !slices.Equal(names, matcherNames) {
		t.Errorf("common.js MATCHERS %v, server %v", names, matcherNames)
	}
}

// A silence for a group tells its other members, and one an administrator
// makes for a person tells them; one's own and everyone's tell nobody.
func TestSilenceNotice(t *testing.T) {
	g := newRig(t)
	g.core.groups = map[string][]string{"group:default/dev": {alice.sub, bob.sub}}
	root := who{sub: "user:default/root"}
	carol := who{sub: "user:default/carol"}
	g.allow(append(manages(root), alice.sub+" notifications.groups.manage")...)
	silence := func(as who, scope, owner string) {
		t.Helper()
		body := `{"scope":"` + scope + `","owner":"` + owner + `","matchers":[{"name":"topic","op":"=","value":"token-expiring"}],"endsAt":"` + g.now.Add(day).Format(time.RFC3339) + `","comment":"migration"}`
		if rec := g.do("POST", "/api/notifications/silences", body, &as, nil); rec.Code != http.StatusCreated {
			t.Fatalf("%s %s: %d %s", scope, owner, rec.Code, rec.Body)
		}
	}
	notices := func(as who) []string {
		items, _ := g.inbox(as)
		var out []string
		for _, n := range items {
			if n["topic"] == "silence-made" {
				out = append(out, n["title"].(string)+" | "+n["link"].(string))
			}
		}
		return out
	}
	silence(alice, "group", "group:default/dev")
	if got := notices(bob); len(got) != 1 || got[0] != "alice silenced notifications for dev | /notifications/silences/" {
		t.Errorf("bob: %v", got)
	}
	if got := notices(alice); len(got) != 0 {
		t.Errorf("alice told of her own: %v", got)
	}
	silence(root, "user", carol.sub)
	if got := notices(carol); len(got) != 1 || !strings.HasSuffix(strings.Split(got[0], " | ")[0], "for you") {
		t.Errorf("carol: %v", got)
	}
	silence(bob, "user", "")
	silence(root, "global", "")
	if got := notices(bob); len(got) != 1 {
		t.Errorf("bob told of his own or everyone's: %v", got)
	}
}

// Two namespaces may each have a "Dev": outside the default one, a name
// says which.
func TestNamedOutsideDefault(t *testing.T) {
	for ref, want := range map[string]string{"group:default/dev": "Dev", "group:payments/dev": "Dev (payments/dev)"} {
		if got := named("Dev", ref); got != want {
			t.Errorf("%s: %q, want %q", ref, got, want)
		}
	}
}

// TestChangeSilence changes silences to come and in force: who may, what
// stays, and what two people changing one at once get.
func TestChangeSilence(t *testing.T) {
	g := newRig(t)
	g.core.groups = map[string][]string{"group:default/dev": {alice.sub, bob.sub}}
	bob := who{sub: bob.sub, groups: []string{"group:default/dev"}}
	g.allow(alice.sub+" notifications.groups.manage", bob.sub+" notifications.groups.manage")
	at := func(d time.Duration) string { return g.now.Add(d).UTC().Format(time.RFC3339) }
	call := func(as who, method, path, body string, want int) silenceItem {
		t.Helper()
		rec := g.do(method, "/api/notifications/silences"+path, body, &as, nil)
		if rec.Code != want {
			t.Fatalf("%s %s %s: %d %s, want %d", method, path, body, rec.Code, rec.Body, want)
		}
		var x silenceItem
		json.Unmarshal(rec.Body.Bytes(), &x)
		return x
	}
	const topicX, topicY = `[{"name":"topic","op":"=","value":"x"}]`, `[{"name":"topic","op":"=","value":"y"}]`
	change := func(matchers, more string, revision int) string {
		return `{"matchers":` + matchers + `,"comment":"longer",` + more + `,"revision":` + strconv.Itoa(revision) + `}`
	}
	notices := func() (out []string) {
		items, _ := g.inbox(bob)
		for _, n := range items {
			if n["topic"] == "silence-made" {
				out = append(out, n["title"].(string))
			}
		}
		return out
	}

	// To come: everything changes in place.
	x := call(alice, "POST", "", `{"scope":"group","owner":"group:default/dev","matchers":`+topicX+`,"startsAt":"`+at(day)+`","endsAt":"`+at(2*day)+`","comment":"c"}`, 201)
	y := call(alice, "PUT", "/"+x.ID, change(topicY, `"startsAt":"`+at(time.Hour)+`","endsAt":"`+at(3*day)+`"`, 0), 200)
	if y.ID != x.ID || y.State != "pending" || y.Matchers[0].Value != "y" || !y.Starts.Equal(g.now.Add(time.Hour).Truncate(time.Second)) || y.Revision != 1 || y.Owner != x.Owner {
		t.Errorf("to come: %+v", y)
	}
	if got := notices(); len(got) != 1 || got[0] != "alice changed the silence for dev" {
		t.Errorf("bob told: %v", got)
	}
	// Bob had it open since before: his change does not undo alice's.
	call(bob, "PUT", "/"+x.ID, change(topicX, `"endsAt":"`+at(day)+`"`, 0), 409)
	call(bob, "PUT", "/"+x.ID, `{"matchers":`+topicX+`,"comment":"c","endsAt":"`+at(day)+`"}`, 400) // no revision
	call(bob, "PUT", "/"+x.ID, change(topicX, `"scope":"global","endsAt":"`+at(day)+`"`, 1), 400)
	call(who{sub: "user:default/carol"}, "PUT", "/"+x.ID, change(topicX, `"endsAt":"`+at(day)+`"`, 1), 404)

	// In force: its start stays, and 90 days count from the change.
	g.now = g.now.Add(2 * time.Hour)
	call(bob, "PUT", "/"+x.ID, change(topicY, `"startsAt":"`+at(time.Hour)+`","endsAt":"`+at(day)+`"`, 1), 400)
	call(bob, "PUT", "/"+x.ID, change(topicY, `"endsAt":"`+at(-time.Minute)+`"`, 1), 400)
	call(bob, "PUT", "/"+x.ID, change(topicY, `"endsAt":"`+at(91*day)+`"`, 1), 400)
	y = call(bob, "PUT", "/"+x.ID, change(topicY, `"endsAt":"`+at(90*day)+`"`, 1), 200)
	if y.ID != x.ID || y.State != "active" || y.ChangedBy != bob.sub || y.By != alice.sub {
		t.Errorf("in force: %+v", y)
	}
	// What it matches: it ends, and a new one takes over.
	z := call(bob, "PUT", "/"+x.ID, change(topicX, `"endsAt":"`+at(day)+`"`, 2), 200)
	if z.ID == x.ID || z.State != "active" || z.By != bob.sub || z.Revision != 0 {
		t.Errorf("taken over: %+v", z)
	}
	call(alice, "PUT", "/"+x.ID, change(topicX, `"endsAt":"`+at(day)+`"`, 2), 409)

	list := func(query string) (out struct {
		Items []silenceItem
		Total int
	}) {
		t.Helper()
		rec := g.do("GET", "/api/notifications/silences"+query, "", &alice, nil)
		if rec.Code != 200 {
			t.Fatalf("%s: %d %s", query, rec.Code, rec.Body)
		}
		json.Unmarshal(rec.Body.Bytes(), &out)
		return out
	}
	if l := list("?state=current"); l.Total != 1 || l.Items[0].ID != z.ID {
		t.Errorf("current: %+v", l)
	}
	if l := list("?state=expired"); l.Total != 1 || l.Items[0].ReplacedBy != z.ID || l.Items[0].EndedBy != bob.sub {
		t.Errorf("past: %+v", l)
	}
	if l := list("?limit=1&offset=1"); l.Total != 2 || len(l.Items) != 1 {
		t.Errorf("a page: %+v", l)
	}
	if l := list("?limit=1&offset=9"); l.Total != 2 || len(l.Items) != 0 {
		t.Errorf("past the end: %+v", l)
	}
	for _, bad := range []string{"?state=old", "?limit=0", "?limit=201", "?offset=-1"} {
		if rec := g.do("GET", "/api/notifications/silences"+bad, "", &alice, nil); rec.Code != 400 {
			t.Errorf("%s: %d", bad, rec.Code)
		}
	}
}

// TestDestinationGroups: a destination's channel says which groups may
// route to it, so a group's policy cannot send to another team's endpoint.
func TestDestinationGroups(t *testing.T) {
	g := newRig(t)
	g.core.channels = []fakeChannel{{plugin: "notify-webhook", id: "webhook", address: "destination",
		destinations: []string{"default/ops", "default/all"}, allowed: map[string][]string{"default/ops": {"group:default/dev"}}}}
	g.core.groups = map[string][]string{"group:default/dev": {"user:default/alice"}, "group:default/qa": {"user:default/carol"}}
	// A destination without a namespace is in the policy's.
	g.policy("qa", `{"group":"group:default/qa","routes":[{"to":"webhook/ops"},{"to":"webhook/default/all"}]}`)
	g.policy("dev", `{"group":"group:default/dev","routes":[{"to":"webhook/ops"}]}`)
	g.send("auth-token", expiringTo(`"group:default/qa","group:default/dev"`))
	got := map[string]string{}
	for _, d := range g.deliveries("") {
		got[d["to"].(map[string]any)["ref"].(string)+" "+d["to"].(map[string]any)["destination"].(string)] = d["status"].(string) + " " + fmt.Sprint(d["error"])
	}
	want := map[string]string{
		"group:default/qa default/ops":  "failed group:default/qa may not use webhook/default/ops: it is another group's",
		"group:default/qa default/all":  "pending <nil>",
		"group:default/dev default/ops": "pending <nil>",
	}
	if !maps.Equal(got, want) {
		t.Errorf("deliveries %v", got)
	}
	// The preferences page says what is wrong.
	rec := g.do("GET", "/api/notifications/groups", "", &who{sub: "user:default/carol", groups: []string{"group:default/qa"}}, nil)
	if !strings.Contains(rec.Body.String(), "route to webhook/ops: group:default/qa may not use webhook/default/ops") {
		t.Errorf("problems: %s", rec.Body)
	}
}

// TestSilenceHistory checks that an ended silence stays listed, as Ended,
// for silenceHistoryDays (7 unless configured) and is then forgotten,
// while one still running stays.
func TestSilenceHistory(t *testing.T) {
	g := newRig(t)
	listed := func() string {
		return g.do("GET", "/api/notifications/silences", "", &alice, nil).Body.String()
	}
	for _, c := range []struct {
		config string
		days   int
	}{{`{}`, 7}, {`{"silenceHistoryDays":30}`, 30}} {
		if err := g.s.applyConfig([]byte(c.config)); err != nil {
			t.Fatal(err)
		}
		short, long := "short"+strconv.Itoa(c.days), "long"+strconv.Itoa(c.days)
		for _, x := range []struct {
			comment string
			ends    time.Duration
		}{{short, time.Hour}, {long, time.Duration(c.days+30) * day}} {
			ends := g.now.Add(x.ends).Format(time.RFC3339)
			if rec := g.do("POST", "/api/notifications/silences", `{"scope":"user","matchers":[{"name":"topic","op":"=","value":"x"}],"endsAt":"`+ends+`","comment":"`+x.comment+`"}`, &alice, nil); rec.Code != http.StatusCreated {
				t.Fatalf("make %s: %d %s", x.comment, rec.Code, rec.Body)
			}
		}
		g.now = g.now.Add(time.Hour + time.Duration(c.days)*day - time.Minute)
		if err := g.s.pruneSilences(t.Context()); err != nil {
			t.Fatal(err)
		}
		if b := listed(); !strings.Contains(b, `"comment":"`+short+`"`) || !strings.Contains(b, `"state":"expired"`) || !strings.Contains(b, `"canEnd":false`) {
			t.Errorf("%d days: ended, within the history: %s", c.days, b)
		}
		g.now = g.now.Add(2 * time.Minute)
		if err := g.s.pruneSilences(t.Context()); err != nil {
			t.Fatal(err)
		}
		if b := listed(); strings.Contains(b, `"comment":"`+short+`"`) || !strings.Contains(b, `"comment":"`+long+`"`) {
			t.Errorf("%d days: past the history: %s", c.days, b)
		}
	}
	if err := g.s.applyConfig([]byte(`{"silenceHistoryDays":0}`)); err == nil {
		t.Error("silenceHistoryDays 0 taken")
	}
}

// TestValidatePolicies checks that the catalog learns, in review, what the
// hub would do otherwise than a policy says: a broken policy, a second one
// for a group, and routes that cannot send, a destination yet to come being
// a warning in a check.
func TestValidatePolicies(t *testing.T) {
	g := newRig(t)
	g.core.channels = []fakeChannel{{plugin: "notify-webhook", id: "webhook", address: "destination",
		destinations: []string{"default/ops"}, allowed: map[string][]string{"default/ops": {"group:default/dev"}}}}
	g.policy("dev", `{"group":"group:default/dev","routes":[{"to":"webhook/ops"}]}`)
	if rec := g.do("GET", "/_kigumi/cap/entity-validator.v1/kinds", "", nil, nil); !strings.Contains(rec.Body.String(), `"items":["notificationpolicy.notify.kigumi"]`) {
		t.Fatalf("kinds: %s", rec.Body)
	}
	ent := func(name, spec string) string {
		return `{"apiVersion":"notify.kigumi/v1","kind":"NotificationPolicy","metadata":{"name":"` + name + `","namespace":"default"},"spec":` + spec + `}`
	}
	validate := func(mode string, ents ...string) map[string]string {
		t.Helper()
		rec := g.do("POST", "/_kigumi/cap/entity-validator.v1/validate", `{"mode":"`+mode+`","entities":[`+strings.Join(ents, ",")+`]}`, nil, nil)
		var ans struct {
			Items []struct {
				Ref      string              `json:"ref"`
				Problems []validationProblem `json:"problems"`
			} `json:"items"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &ans); err != nil || rec.Code != 200 {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		got := map[string]string{}
		for _, it := range ans.Items {
			for _, p := range it.Problems {
				got[strings.TrimPrefix(it.Ref, policyKind+":default/")] += p.Severity + " " + p.Field + ": " + p.Message + "; "
			}
		}
		return got
	}
	ents := []string{
		ent("dev", `{"group":"group:default/dev","routes":[{"to":"webhook/ops"}]}`),
		ent("dev2", `{"group":"group:default/dev"}`),
		ent("qa", `{"group":"group:default/qa","routes":[{"to":"email"},{"to":"webhook/ops"},{"to":"webhook/new"},{"to":"pager/x"}]}`),
		ent("broken", `{"group":"group:default/qa","match":[{"name":"recipient","op":"=","value":"x"}]}`),
	}
	got := validate("load", ents...)
	for name, want := range map[string]string{
		"dev2":   "error spec.group: group:default/dev has a notification policy already, notificationpolicy.notify.kigumi:default/dev; only one applies",
		"qa":     "error spec.routes[0].to: no email channel is installed",
		"broken": "error spec.match: matcher \"recipient\"",
	} {
		if !strings.Contains(got[name], want) {
			t.Errorf("%s: %q, want %q", name, got[name], want)
		}
	}
	for _, want := range []string{
		"error spec.routes[1].to: group:default/qa may not use webhook/default/ops: it is another group's",
		"error spec.routes[2].to: channel webhook has no destination new",
		"error spec.routes[3].to: no channel pager is installed",
	} {
		if !strings.Contains(got["qa"], want) {
			t.Errorf("qa: %q, want %q", got["qa"], want)
		}
	}
	if got["dev"] != "" {
		t.Errorf("dev: %q", got["dev"])
	}
	// In a check, a destination the hub does not know yet may come with it.
	if got := validate("check", ents[2]); !strings.Contains(got["qa"], "warning spec.routes[2].to: channel webhook has no destination") || !strings.Contains(got["qa"], "error spec.routes[1].to") {
		t.Errorf("check: %q", got["qa"])
	}
	if rec := g.do("POST", "/_kigumi/cap/entity-validator.v1/validate", `{"mode":"later","entities":[]}`, nil, nil); rec.Code != http.StatusBadRequest {
		t.Errorf("bad mode: %d", rec.Code)
	}
}

// TestChannelStarting checks that a channel that cannot say what it is yet,
// such as one still starting, is asked again within seconds, and that one
// briefly down keeps what it said last.
func TestChannelStarting(t *testing.T) {
	g := newRig(t)
	g.core.channels = []fakeChannel{{plugin: "notify-webhook", id: "webhook", address: "destination", destinations: []string{"default/ops"}, starting: true}}
	has := func() bool { _, ok := channelByID(g.s.channels.all(context.Background()), "webhook"); return ok }
	if has() {
		t.Fatal("a channel still starting is listed")
	}
	g.core.mu.Lock()
	g.core.channels[0].starting = false
	g.core.mu.Unlock()
	g.now = g.now.Add(channelsRetry - time.Second)
	if has() {
		t.Error("asked again sooner than channelsRetry")
	}
	g.now = g.now.Add(2 * time.Second)
	if !has() {
		t.Fatal("not asked again after channelsRetry")
	}
	g.core.mu.Lock()
	g.core.channels[0].starting = true
	g.core.mu.Unlock()
	g.now = g.now.Add(channelsTTL)
	if !has() {
		t.Error("a channel briefly down lost what it said last")
	}
}

// TestDeliveryTrace: a delivery keeps the traceparent of the send that
// made it, and every attempt, retries too, goes to the channel in that
// trace; one kept from before has none and still goes.
func TestDeliveryTrace(t *testing.T) {
	const trace = "4bf92f3577b34da6a3ce929d0e0e4736"
	g := newRig(t)
	logs.Propagate(g.s.core) // as main does: calls to core carry the trace
	g.core.channels = []fakeChannel{{plugin: "notify-email", id: "email", address: "email"}}
	g.core.emails = map[string]string{alice.sub: "alice@example.com"}
	g.put("/api/notifications/preferences", `{"topics":{"auth-token/token-expiring":{"email":true}}}`, alice)
	g.core.channelStatus = http.StatusServiceUnavailable
	// As main serves it: logs.Middleware takes the request's traceparent.
	req := httptest.NewRequest("POST", sendPath, strings.NewReader(expiringTo(`"user:default/alice"`)))
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Kigumi-Caller", "auth-token")
	req.Header.Set("traceparent", "00-"+trace+"-00f067aa0ba902b7-01")
	rec := httptest.NewRecorder()
	logs.Middleware(g.s).ServeHTTP(rec, req)
	if rec.Code/100 != 2 {
		t.Fatalf("send: %d %s", rec.Code, rec.Body)
	}
	d := g.deliveries("?channel=email")
	if len(d) != 1 || !strings.Contains(fmt.Sprint(d[0]["traceparent"]), trace) {
		t.Fatalf("delivery: %v", d)
	}
	g.work()
	g.core.channelStatus = 0
	g.now = g.now.Add(time.Hour)
	g.work()
	got := g.delivered()
	if len(got) != 2 {
		t.Fatalf("delivered %d times, want 2", len(got))
	}
	for i, x := range got {
		if !strings.Contains(x["traceparent"].(string), trace) {
			t.Errorf("attempt %d: traceparent %q, not in the send's trace", i+1, x["traceparent"])
		}
	}

	// A delivery kept before deliveries had traceparent still goes.
	g.s.deliveries.update(t.Context(), d[0]["id"].(string), func(x *delivery) error {
		x.TraceParent, x.Status, x.Next = "", statusPending, time.Time{}
		return nil
	})
	g.work()
	if got := g.delivered(); len(got) != 1 {
		t.Errorf("old delivery: delivered %d times", len(got))
	}
}
