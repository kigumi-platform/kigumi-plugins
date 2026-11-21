package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
)

const week = "from=2027-01-04T00:00:00Z&to=2027-01-11T00:00:00Z" // Monday to Monday

type calendarAnswer struct {
	Layers   []calendarLayer `json:"layers"`
	Events   []calendarEvent `json:"events"`
	Complete bool            `json:"complete"`
}

func (g *rig) calendar(as *who, query string) (*http.Response, calendarAnswer) {
	g.t.Helper()
	rec := g.do("GET", calendarEventsPath+"?"+query, "", as, nil)
	var a calendarAnswer
	if rec.Code == 200 {
		if err := json.Unmarshal(rec.Body.Bytes(), &a); err != nil {
			g.t.Fatal(err)
		}
	}
	return rec.Result(), a
}

func calendarRig(t *testing.T) *rig {
	g := newRig(t)
	g.schedule("weekend", `{"owner":"dev","timezone":"UTC","intervals":[{"weekdays":["saturday","sunday"]}]}`)
	g.schedule("nights", `{"owner":"dev","timezone":"UTC","intervals":[{"weekdays":["monday"],"times":[{"start":"18:00","end":"23:00"}]}]}`)
	g.schedule("broken", `{"owner":"dev","timezone":"Mars/Olympus"}`)
	g.policy("dev", `{"group":"group:default/dev","routes":[
		{"to":"email"},
		{"to":"webhook/pager","minSeverity":"warning","activeDuring":["nights"]},
		{"to":"webhook/chat","mutedDuring":["weekend","broken","nope"]}],
		"mute":[{"during":["weekend"],"match":[{"name":"severity","op":"!=","value":"danger"}],"comment":"Weekends are quiet"}]}`)
	return g
}

func eventLines(a calendarAnswer) []string {
	var out []string
	for _, e := range a.Events {
		out = append(out, e.Layer+" "+e.Start+" "+e.End+" "+e.Title+" "+e.Entity+" "+e.Owner)
	}
	return out
}

// Mutes and time-bound routes are events; routes always in force, and
// schedules that cannot be used, are none.
func TestCalendarEvents(t *testing.T) {
	g := calendarRig(t)
	resp, a := g.calendar(&alice, week)
	if resp.StatusCode != 200 || resp.Header.Get("Cache-Control") != calendarMaxAge || !a.Complete {
		t.Fatalf("%d %q complete %v", resp.StatusCode, resp.Header.Get("Cache-Control"), a.Complete)
	}
	if len(a.Layers) != 2 || a.Layers[0].ID != layerMutes || a.Layers[1].ID != layerRoutes || a.Layers[0].Default != "off" || a.Layers[1].Default != "off" {
		t.Errorf("layers %+v", a.Layers)
	}
	want := []string{
		"routes 2027-01-04T18:00:00Z 2027-01-04T23:00:00Z dev: sends to webhook/pager group:default/dev group:default/dev",
		"mutes 2027-01-09 2027-01-11 dev: notifications muted group:default/dev group:default/dev",
		"mutes 2027-01-09 2027-01-11 dev: webhook/chat muted group:default/dev group:default/dev",
	}
	if got := eventLines(a); !slices.Equal(got, want) {
		t.Errorf("events\n got %q\nwant %q", got, want)
	}
	ids := map[string]bool{}
	for _, e := range a.Events {
		if ids[e.ID] {
			t.Errorf("id %s twice", e.ID)
		}
		ids[e.ID] = true
	}
	for _, e := range a.Events {
		switch {
		case e.Layer == layerMutes && strings.HasPrefix(e.Title, "dev: notifications"):
			if !strings.Contains(e.Description, "Weekends are quiet") || !strings.Contains(e.Description, "severity != danger") || !strings.Contains(e.Description, "Required topics") {
				t.Errorf("mute description %q", e.Description)
			}
		case e.Layer == layerRoutes:
			if !strings.Contains(e.Description, "warning and above") {
				t.Errorf("route description %q", e.Description)
			}
		}
	}
}

// With entity, only events about it: its group, its policy, or a schedule
// it names.
func TestCalendarEntity(t *testing.T) {
	g := calendarRig(t)
	for entity, n := range map[string]int{
		"group:default/dev":                            3,
		"notificationpolicy.notify.kigumi:default/dev": 3,
		"schedule:default/weekend":                     2,
		"schedule:default/nights":                      1,
		"group:default/ops":                            0,
	} {
		if _, a := g.calendar(&alice, week+"&entity="+entity); len(a.Events) != n || len(a.Layers) != 2 {
			t.Errorf("%s: %d events, want %d", entity, len(a.Events), n)
		}
	}
}

// Policies and schedules are read as the viewer.
func TestCalendarAsViewer(t *testing.T) {
	g := calendarRig(t)
	g.core.policyAs = nil
	g.calendar(&alice, week)
	if len(g.core.policyAs) != 1 || g.core.policyAs[0] == "" {
		t.Errorf("policies asked as %q", g.core.policyAs)
	}
	g.core.incomplete = map[string]bool{scheduleKind: true}
	if _, a := g.calendar(&alice, week); a.Complete {
		t.Error("complete while the catalog has not read every schedule")
	}
	g.core.incomplete = map[string]bool{policyKind: true}
	if _, a := g.calendar(&alice, week); a.Complete {
		t.Error("complete while the catalog has not read every policy")
	}
}

func TestCalendarRequests(t *testing.T) {
	g := calendarRig(t)
	for _, c := range []struct {
		as      *who
		query   string
		code    int
		errCode string
	}{
		{nil, week, 401, "unauthenticated"},
		{&alice, "to=2027-01-02T00:00:00Z", 400, "bad_range"},
		{&alice, "from=2027-01-01T00:00:00Z&to=2027-01-02", 400, "bad_range"},
		{&alice, "from=2027-01-02T00:00:00Z&to=2027-01-02T00:00:00Z", 400, "bad_range"},
		{&alice, "from=2027-01-01T00:00:00Z&to=2028-01-02T00:00:01Z", 400, "bad_range"},
		{&alice, week + "&entity=dev", 400, "bad_entity"},
	} {
		rec := g.do("GET", calendarEventsPath+"?"+c.query, "", c.as, nil)
		if rec.Code != c.code || errCode(t, rec) != c.errCode {
			t.Errorf("%s: %d %s, want %d %s", c.query, rec.Code, rec.Body, c.code, c.errCode)
		}
	}
	// 366 days exactly is allowed.
	if resp, _ := g.calendar(&alice, "from=2027-01-01T00:00:00Z&to=2028-01-02T00:00:00Z"); resp.StatusCode != 200 {
		t.Errorf("366 days: %d", resp.StatusCode)
	}
	g.core.down = true
	g.s.policies.Forget()
	if rec := g.do("GET", calendarEventsPath+"?"+week, "", &alice, nil); rec.Code != 503 {
		t.Errorf("catalog down: %d", rec.Code)
	}
}

func TestCalendarLimit(t *testing.T) {
	g := newRig(t)
	g.schedule("hourly", `{"owner":"dev","timezone":"UTC","intervals":[{"times":[{"start":"00:00","end":"00:30"},{"start":"01:00","end":"01:30"},{"start":"02:00","end":"02:30"},{"start":"03:00","end":"03:30"},{"start":"04:00","end":"04:30"},{"start":"05:00","end":"05:30"},{"start":"06:00","end":"06:30"},{"start":"07:00","end":"07:30"},{"start":"08:00","end":"08:30"},{"start":"09:00","end":"09:30"},{"start":"10:00","end":"10:30"},{"start":"11:00","end":"11:30"},{"start":"12:00","end":"12:30"},{"start":"13:00","end":"13:30"},{"start":"14:00","end":"14:30"}]}]}`)
	g.policy("dev", `{"group":"group:default/dev","mute":[{"during":["hourly"],"comment":"x"}]}`)
	_, a := g.calendar(&alice, "from=2027-01-01T00:00:00Z&to=2028-01-01T00:00:00Z")
	if len(a.Events) != calendarMaxEvents || a.Complete {
		t.Errorf("%d events, complete %v", len(a.Events), a.Complete)
	}
}

func TestDescribe(t *testing.T) {
	if got := describe("a", "", "b"); got != "a\nb" {
		t.Errorf("%q", got)
	}
	if got := describe(strings.Repeat("x", 2000)); len([]rune(got)) != 1000 || !strings.HasSuffix(got, "…") {
		t.Errorf("%d", len([]rune(got)))
	}
	if got := filterText("", nil, nil); got != "what the group takes" {
		t.Errorf("%q", got)
	}
	if got := filterText("danger", []string{"a/b"}, []matcher{{Name: "plugin", Op: "=", Value: "x"}}); got != "danger and above; topics a/b; matches plugin = x" {
		t.Errorf("%q", got)
	}
	if got := matching(nil); got != "everything the group takes." {
		t.Errorf("%q", got)
	}
	if routeTitle("email") != "the group's email" || routeTitle("webhook/x") != "webhook/x" {
		t.Error("routeTitle")
	}
}
