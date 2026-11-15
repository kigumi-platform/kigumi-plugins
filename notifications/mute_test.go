package main

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi/spec/schedule"
)

// muteRig is a rig where dev has email and two webhooks, and schedules on
// (active at the rig's time) and off (not), and broken (one the catalog
// says is wrong).
func muteRig(t *testing.T) *rig {
	g := newRig(t)
	g.core.channels = []fakeChannel{
		{plugin: "notify-email", id: "email", address: "email"},
		{plugin: "notify-webhook", id: "webhook", address: "destination", destinations: []string{"chat", "pager"}},
	}
	g.core.groups = map[string][]string{"group:default/dev": {"user:default/alice"}}
	g.core.groupEmails = map[string]string{"group:default/dev": "dev@example.com"}
	g.schedule("on", `{"owner":"dev","timezone":"UTC","periods":[{"start":"2026-01-01T11:00:00Z","end":"2026-01-01T13:00:00Z"}]}`)
	g.schedule("off", `{"owner":"dev","timezone":"UTC","intervals":[{"weekdays":["saturday"]}]}`)
	g.schedule("broken", `{"owner":"dev","timezone":"Mars/Olympus"}`)
	return g
}

// byTo answers the deliveries of the last notification sent, by channel
// and destination, as "<status> <silence or mute>".
func byTo(g *rig, title string) map[string]string {
	out := map[string]string{}
	for _, d := range g.deliveries("") {
		if d["notification"].(map[string]any)["title"] != title {
			continue
		}
		to := d["to"].(map[string]any)
		key := d["channel"].(string)
		if dest, _ := to["destination"].(string); dest != "" {
			key += "/" + dest
		}
		out[key] = strings.TrimSpace(d["status"].(string) + " " + str(d["silence"]) + str(d["mute"]))
	}
	return out
}

func str(v any) string { s, _ := v.(string); return s }

// TestMutes checks that a group's mutes hold back what matches while their
// schedules are active, in members' inboxes through the group and on its
// routes, never a required topic, and that a schedule that cannot be used
// mutes nothing.
func TestMutes(t *testing.T) {
	g := muteRig(t)
	g.policy("dev", `{"group":"group:default/dev","routes":[{"to":"email"},{"to":"webhook/chat"},{"to":"webhook/pager","minSeverity":"danger"}],
		"mute":[
			{"during":["off"],"comment":"never now"},
			{"during":["broken","nope","on"],"match":[{"name":"channel","op":"=","value":"email"}],"comment":"no email now"},
			{"during":["schedule:default/on"],"match":[{"name":"channel","op":"=","value":"inbox"},{"name":"severity","op":"!=","value":"danger"}],"comment":"quiet inboxes"},
			{"during":["broken","nope"],"comment":"cannot be used"},
			{"during":["on"],"match":[{"name":"channel","op":"=","value":"webhook"},{"name":"severity","op":"=","value":"danger"}],"comment":"no paging now"}]}`)
	const dev = "notificationpolicy.notify.kigumi:default/dev"

	g.send("auth-token", `{"to":["group:default/dev"],"topic":"token-expiring","title":"One","dedupeKey":"1"}`)
	got := byTo(g, "One")
	want := map[string]string{
		"email":        "silenced " + dev + " mute[1]",
		"webhook/chat": "pending",
		"inbox":        "silenced " + dev + " mute[2]",
	}
	if !maps.Equal(got, want) {
		t.Errorf("muted:\n got %v\nwant %v", got, want)
	}
	if items, _ := g.inbox(alice); len(items) != 0 {
		t.Errorf("an inbox copy a mute holds back: %v", items)
	}

	// Danger is not quiet in inboxes; its pages are.
	g.send("auth-token", `{"to":["group:default/dev"],"topic":"token-expiring","title":"Two","severity":"danger","dedupeKey":"2"}`)
	if got := byTo(g, "Two"); got["inbox"] != "" || got["webhook/pager"] != "silenced "+dev+" mute[4]" || got["email"] != "silenced "+dev+" mute[1]" {
		t.Errorf("danger: %v", got)
	}
	if items, _ := g.inbox(alice); len(items) != 1 {
		t.Errorf("danger inbox copies: %d", len(items))
	}

	// A required topic is never muted.
	g.send("auth-token", `{"to":["group:default/dev"],"topic":"token-leaked","title":"Leaked","dedupeKey":"3"}`)
	for k, v := range byTo(g, "Leaked") {
		if strings.HasPrefix(v, "silenced") {
			t.Errorf("a required topic muted on %s: %s", k, v)
		}
	}

	// Once the schedule ends, nothing is muted.
	g.now = g.now.Add(2 * time.Hour)
	g.send("auth-token", `{"to":["group:default/dev"],"topic":"token-expiring","title":"Later","dedupeKey":"4"}`)
	for k, v := range byTo(g, "Later") {
		if strings.HasPrefix(v, "silenced") {
			t.Errorf("muted after the schedule ended, on %s: %s", k, v)
		}
	}
}

// TestActiveDuring checks that a route with activeDuring sends only while
// one of its schedules is active, required topics too, and that one that
// cannot be used counts as active.
func TestActiveDuring(t *testing.T) {
	g := muteRig(t)
	g.policy("dev", `{"group":"group:default/dev","routes":[
		{"to":"webhook/chat","activeDuring":["off"]},
		{"to":"webhook/pager","activeDuring":["off","on"]},
		{"to":"email","activeDuring":["nope"]}]}`)
	g.send("auth-token", `{"to":["group:default/dev"],"topic":"token-leaked","title":"One","dedupeKey":"1"}`)
	got := byTo(g, "One")
	delete(got, "inbox")
	if want := map[string]string{"webhook/pager": "pending", "email": "pending"}; !maps.Equal(got, want) {
		t.Errorf("active routes:\n got %v\nwant %v", got, want)
	}
	// A route out of its schedule leaves the way open for another to the
	// same destination.
	g.policy("dev", `{"group":"group:default/dev","routes":[{"to":"webhook/chat","activeDuring":["off"]},{"to":"webhook/chat"}]}`)
	g.send("auth-token", `{"to":["group:default/dev"],"topic":"token-expiring","title":"Two","dedupeKey":"2"}`)
	if got := byTo(g, "Two"); got["webhook/chat"] != "pending" {
		t.Errorf("second route: %v", got)
	}
}

// TestPolicySchedulesRead checks how policies name schedules: in full or
// short, the namespace default, and what makes a policy unusable.
func TestPolicySchedulesRead(t *testing.T) {
	read := func(spec string) (*policy, error) {
		var e policyEntity
		if err := json.Unmarshal([]byte(`{"metadata":{"name":"dev","namespace":"ops"},"spec":`+spec+`}`), &e); err != nil {
			t.Fatal(err)
		}
		return readPolicy(&e)
	}
	p, err := read(`{"group":"group:default/dev","mute":[{"during":["a","ops/b","Schedule:c"],"comment":"x"}],"routes":[{"to":"email","activeDuring":[" d "]}]}`)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"schedule:default/a", "schedule:ops/b", "schedule:default/c"}; !slices.Equal(p.Mute[0].During, want) || p.Routes[0].ActiveDuring[0] != "schedule:default/d" {
		t.Errorf("refs %v %v", p.Mute[0].During, p.Routes[0].ActiveDuring)
	}
	if p.Mute[0].Match == nil {
		t.Error("match nil")
	}
	// What the groups list adds is never read from the entity.
	p, err = read(`{"group":"group:default/dev","mute":[{"during":["a"],"comment":"x","activeNow":true}],"routes":[{"to":"email","activeDuring":["a"],"now":"muted"}]}`)
	if err != nil || p.Mute[0].ActiveNow != nil || p.Routes[0].Now != "" {
		t.Errorf("activeNow or now read from the entity: %v %+v", err, p)
	}
	// withNow is a copy: the policy the hub routes by is untouched.
	sched := func(string) (*schedule.Schedule, error) { return nil, errNoSchedule }
	if cp := p.withNow(time.Now(), sched); cp.Mute[0].ActiveNow == nil || cp.Routes[0].Now != routeSending || p.Mute[0].ActiveNow != nil || p.Routes[0].Now != "" {
		t.Errorf("withNow: %+v, policy %+v", cp, p)
	}
	for spec, want := range map[string]string{
		`{"group":"group:default/dev","mute":[{"during":["group:dev"],"comment":"x"}]}`:                                             `spec.mute[0].during[0]: "group:dev" is not a schedule`,
		`{"group":"group:default/dev","mute":[{"during":["a b"],"comment":"x"}]}`:                                                   "spec.mute[0].during[0]: invalid ref",
		`{"group":"group:default/dev","mute":[{"during":[],"comment":"x"}]}`:                                                        "spec.mute[0].during: 1 to 10 schedules",
		`{"group":"group:default/dev","mute":[{"during":["a"],"comment":" "}]}`:                                                     "spec.mute[0].comment: say why",
		`{"group":"group:default/dev","mute":[{"during":["a"],"comment":"x","match":[{"name":"recipient","op":"=","value":"x"}]}]}`: `spec.mute[0].match: matcher "recipient"`,
		`{"group":"group:default/dev","routes":[{"to":"email","activeDuring":[]}]}`:                                                 "spec.routes[0].activeDuring: 1 to 10 schedules",
		`{"group":"group:default/dev","routes":[{"to":"email","match":[{"name":"channel","op":"=","value":"x"}]}]}`:                 `matcher "channel"`,
	} {
		if _, err := read(spec); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", spec, err, want)
		}
	}
}

// TestGroupsShowSchedules checks that the groups list says whether each
// mute and scheduled route applies now, and which schedules cannot be
// used, without changing the policy the hub routes by.
func TestGroupsShowSchedules(t *testing.T) {
	g := muteRig(t)
	g.policy("dev", `{"group":"group:default/dev","routes":[{"to":"email","activeDuring":["off"]},{"to":"webhook/chat"}],
		"mute":[{"during":["on"],"comment":"a"},{"during":["broken","nope"],"comment":"b"}]}`)
	rec := g.do("GET", "/api/notifications/groups", "", &alice, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	var out struct {
		Items []groupItem `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || len(out.Items) != 1 {
		t.Fatalf("%v %s", err, rec.Body)
	}
	p := out.Items[0].Policy
	if p.Routes[0].Now != routeInactive || p.Routes[1].Now != routeSending {
		t.Errorf("routes now: %+v", p.Routes)
	}
	if !*p.Mute[0].ActiveNow || *p.Mute[1].ActiveNow {
		t.Errorf("mutes now: %+v", p.Mute)
	}
	want := []string{
		"spec.mute[1].during[0]: schedule schedule:default/broken cannot be used: timezone: \"Mars/Olympus\" is not an IANA time zone, such as Asia/Tokyo or UTC, so it mutes nothing",
		"spec.mute[1].during[1]: the catalog has no schedule schedule:default/nope, so it mutes nothing",
	}
	if !slices.Equal(p.Problems, want) {
		t.Errorf("problems:\n%q\nwant\n%q", p.Problems, want)
	}
	// The hub's own policy is untouched.
	if hp := g.s.policies.of(t.Context(), "group:default/dev"); hp.Mute[0].ActiveNow != nil || len(hp.Problems) != 0 {
		t.Errorf("the cached policy changed: %+v", hp)
	}
	// A route problem with a schedule says what the hub does.
	g.policy("dev", `{"group":"group:default/dev","routes":[{"to":"email","activeDuring":["nope"]}]}`)
	rec = g.do("GET", "/api/notifications/groups", "", &alice, nil)
	if !strings.Contains(rec.Body.String(), "spec.routes[0].activeDuring[0]: the catalog has no schedule schedule:default/nope, so the route sends at any time") {
		t.Errorf("route problem: %s", rec.Body)
	}
}

// TestValidateSchedules checks that the validator reports schedules a
// policy names that cannot be used: one the catalog does not have is a
// warning in a check, where it may come with the same change.
func TestValidateSchedules(t *testing.T) {
	g := muteRig(t)
	ent := `{"apiVersion":"notify.kigumi/v1","kind":"NotificationPolicy","metadata":{"name":"dev","namespace":"default"},
		"spec":{"group":"group:default/dev","routes":[{"to":"email","activeDuring":["nope"]}],"mute":[{"during":["on","broken"],"comment":"x"}]}}`
	for mode, want := range map[string][]string{
		"load": {
			`{"severity":"error","message":"schedule schedule:default/broken cannot be used: timezone: \"Mars/Olympus\" is not an IANA time zone, such as Asia/Tokyo or UTC, so it mutes nothing","field":"spec.mute[0].during[1]"}`,
			`{"severity":"error","message":"the catalog has no schedule schedule:default/nope, so the route sends at any time","field":"spec.routes[0].activeDuring[0]"}`,
		},
		"check": {
			`{"severity":"warning","message":"the catalog has no schedule schedule:default/nope, so the route sends at any time","field":"spec.routes[0].activeDuring[0]"}`,
			`{"severity":"error","message":"schedule schedule:default/broken cannot be used`,
		},
	} {
		rec := g.do("POST", "/_kigumi/cap/entity-validator.v1/validate", `{"mode":"`+mode+`","entities":[`+ent+`]}`, nil, nil)
		for _, w := range want {
			if !strings.Contains(rec.Body.String(), w) {
				t.Errorf("%s: want %s in %s", mode, w, rec.Body)
			}
		}
	}
}

// TestRouteMutedDuring checks that a route's mutedDuring holds back, and
// records, what it would send while one of its schedules is active, never
// a required topic, and that one that cannot be used mutes nothing.
func TestRouteMutedDuring(t *testing.T) {
	g := muteRig(t)
	g.policy("dev", `{"group":"group:default/dev","inbox":false,"routes":[
		{"to":"webhook/chat","mutedDuring":["off","on"]},
		{"to":"webhook/pager","mutedDuring":["off"]},
		{"to":"email","mutedDuring":["nope","broken"]}]}`)
	const dev = "notificationpolicy.notify.kigumi:default/dev"
	g.send("auth-token", `{"to":["group:default/dev"],"topic":"token-expiring","title":"One","dedupeKey":"1"}`)
	if got, want := byTo(g, "One"), map[string]string{"webhook/chat": "silenced " + dev + " routes[0]", "webhook/pager": "pending", "email": "pending"}; !maps.Equal(got, want) {
		t.Errorf("muted routes:\n got %v\nwant %v", got, want)
	}
	g.send("auth-token", `{"to":["group:default/dev"],"topic":"token-leaked","title":"Leaked","dedupeKey":"2"}`)
	if got := byTo(g, "Leaked"); got["webhook/chat"] != "pending" {
		t.Errorf("a required topic muted: %v", got)
	}
	// The groups list says it, and what cannot be used.
	rec := g.do("GET", "/api/notifications/groups", "", &alice, nil)
	var out struct {
		Items []groupItem `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || len(out.Items) == 0 {
		t.Fatalf("%v %s", err, rec.Body)
	}
	p := out.Items[0].Policy
	if p.Routes[0].Now != routeMuted || p.Routes[1].Now != routeSending {
		t.Errorf("routes now: %+v", p.Routes)
	}
	if !slices.Contains(p.Problems, "spec.routes[2].mutedDuring[0]: the catalog has no schedule schedule:default/nope, so it mutes nothing") {
		t.Errorf("problems %q", p.Problems)
	}
	// Read as the other schedule fields.
	var e policyEntity
	json.Unmarshal([]byte(`{"metadata":{"name":"dev","namespace":"default"},"spec":{"group":"group:default/dev","routes":[{"to":"email","mutedDuring":[]}]}}`), &e)
	if _, err := readPolicy(&e); err == nil || !strings.Contains(err.Error(), "spec.routes[0].mutedDuring: 1 to 10 schedules") {
		t.Errorf("empty mutedDuring: %v", err)
	}
	json.Unmarshal([]byte(`{"metadata":{"name":"dev","namespace":"default"},"spec":{"group":"group:default/dev","routes":[{"to":"email","mutedDuring":["x"],"now":"muted"}]}}`), &e)
	if rp, err := readPolicy(&e); err != nil || rp.Routes[0].Now != "" || rp.Routes[0].MutedDuring[0] != "schedule:default/x" {
		t.Errorf("mutedDuring read: %v %+v", err, rp)
	}
	// Caught in review.
	ent := `{"apiVersion":"notify.kigumi/v1","kind":"NotificationPolicy","metadata":{"name":"dev","namespace":"default"},"spec":{"group":"group:default/dev","routes":[{"to":"email","mutedDuring":["nope"]}]}}`
	rec = g.do("POST", "/_kigumi/cap/entity-validator.v1/validate", `{"mode":"load","entities":[`+ent+`]}`, nil, nil)
	if !strings.Contains(rec.Body.String(), `{"severity":"error","message":"the catalog has no schedule schedule:default/nope, so it mutes nothing","field":"spec.routes[0].mutedDuring[0]"}`) {
		t.Errorf("validate: %s", rec.Body)
	}
}

// TestRouteNow checks what a route does now: out of activeDuring first,
// then muted, else sending; a schedule that cannot be used counting as
// active and as not muting.
func TestRouteNow(t *testing.T) {
	on, _ := schedule.Parse(map[string]any{"timezone": "UTC", "intervals": []any{map[string]any{}}})
	off, _ := schedule.Parse(map[string]any{"timezone": "UTC"})
	sched := func(ref string) (*schedule.Schedule, error) {
		switch ref {
		case "on":
			return on, nil
		case "off":
			return off, nil
		}
		return nil, errNoSchedule
	}
	for _, c := range []struct {
		active, muted []string
		want          string
	}{
		{nil, nil, routeSending},
		{[]string{"on"}, nil, routeSending},
		{[]string{"off"}, nil, routeInactive},
		{[]string{"off"}, []string{"on"}, routeInactive},
		{[]string{"on"}, []string{"on"}, routeMuted},
		{nil, []string{"off"}, routeSending},
		{[]string{"nope"}, []string{"nope"}, routeSending},
	} {
		r := route{ActiveDuring: c.active, MutedDuring: c.muted}
		if got := r.nowAt(time.Now(), sched); got != c.want {
			t.Errorf("active %v muted %v: %s, want %s", c.active, c.muted, got, c.want)
		}
	}
}
