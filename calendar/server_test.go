package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store/storetest"
)

// jan is the first two weeks of January 2027 in Tokyo.
var jan = "from=" + url.QueryEscape("2027-01-01T00:00:00+09:00") + "&to=" + url.QueryEscape("2027-01-15T00:00:00+09:00")

// withSchedules gives the catalog its usual schedules.
func (g *rig) withSchedules() {
	g.core.schedules = []fakeSchedule{
		{entity: newSchedule("default", "jp-holidays", "group:default/platform", map[string]any{
			"owner": "platform", "timezone": "Asia/Tokyo", "type": "holidays",
			"periods": []any{
				map[string]any{"start": "2026-12-31", "title": "Before the range"},
				map[string]any{"start": "2027-01-01", "end": "2027-01-03", "title": "New Year"},
				map[string]any{"start": "2027-01-11", "title": "Coming of Age Day"},
			},
		})},
		{entity: titled(newSchedule("default", "office-hours", "group:default/platform", map[string]any{
			"owner": "platform", "timezone": "Asia/Tokyo", "type": "business-hours",
			"intervals": []any{map[string]any{"weekdays": []any{"monday:friday"}, "times": []any{map[string]any{"start": "09:00", "end": "18:00"}}}},
		}), "Office hours")},
		{entity: newSchedule("ops", "deploys", "group:ops/ops", map[string]any{
			"owner": "ops", "timezone": "UTC",
			"periods": []any{map[string]any{"start": "2027-01-05T10:00:00Z", "end": "2027-01-05T11:00:00Z", "title": "Deploy"}},
		})},
		// Wrong, as the catalog shows: left out, with its type.
		{entity: newSchedule("default", "broken", "group:default/platform", map[string]any{"owner": "platform", "timezone": "Nowhere/Zone", "type": "freeze"})},
		// Only bob may read it.
		{only: "user:default/bob", entity: newSchedule("default", "secret", "group:default/sec", map[string]any{
			"owner": "sec", "timezone": "UTC", "type": "maintenance",
			"periods": []any{map[string]any{"start": "2027-01-06"}},
		})},
	}
}

func titled(e map[string]any, title string) map[string]any {
	e["metadata"].(map[string]any)["title"] = title
	return e
}

// inOrder reports whether a's events are in order of start, dates as
// midnight UTC.
func inOrder(a eventsAnswer) bool {
	return slices.IsSortedFunc(a.Events, func(x, y event) int {
		at := func(e event) time.Time {
			if e.AllDay {
				t, _ := time.Parse(dateLayout, e.Start)
				return t
			}
			t, _ := time.Parse(time.RFC3339, e.Start)
			return t
		}
		return at(x).Compare(at(y))
	})
}

func layerIDs(a eventsAnswer) []string {
	var out []string
	for _, l := range a.Layers {
		out = append(out, l.ID)
	}
	return out
}

func eventLines(a eventsAnswer) []string {
	var out []string
	for _, e := range a.Events {
		line := fmt.Sprintf("%s %s %s..%s", e.Layer, e.Title, e.Start, e.End)
		if e.Description != "" {
			line += " (" + e.Description + ")"
		}
		out = append(out, line)
	}
	return out
}

func TestScheduleEvents(t *testing.T) {
	g := newRig(t, "")
	g.withSchedules()
	a := g.events(alice, jan)
	if want := []string{"calendar/holidays", "calendar/business-hours", "calendar/other"}; !slices.Equal(layerIDs(a), want) {
		t.Errorf("layers = %v, want %v", layerIDs(a), want)
	}
	for _, l := range a.Layers {
		want := map[string]string{"calendar/holidays": "red", "calendar/business-hours": "green", "calendar/other": "gray"}[l.ID]
		if l.Color != want || !l.On || l.Source != "calendar" || l.SourceTitle != ownTitle {
			t.Errorf("layer %+v, want color %s, on, source calendar", l, want)
		}
	}
	if a.Layers[1].Title != "Business hours" || a.Layers[2].Title != "Other schedules" {
		t.Errorf("titles = %q, %q", a.Layers[1].Title, a.Layers[2].Title)
	}
	got := eventLines(a)
	want := []string{
		"calendar/holidays New Year 2027-01-01..2027-01-04 (jp-holidays)",
		"calendar/business-hours Office hours 2027-01-01T09:00:00+09:00..2027-01-01T18:00:00+09:00",
	}
	for _, d := range []int{4, 5, 6, 7, 8, 11, 12, 13, 14} {
		day := fmt.Sprintf("2027-01-%02d", d)
		if d == 5 {
			want = append(want, "calendar/business-hours Office hours "+day+"T09:00:00+09:00..2027-01-05T18:00:00+09:00",
				"calendar/other Deploy 2027-01-05T10:00:00Z..2027-01-05T11:00:00Z (deploys)")
			continue
		}
		if d == 11 {
			want = append(want, "calendar/holidays Coming of Age Day 2027-01-11..2027-01-12 (jp-holidays)")
		}
		want = append(want, "calendar/business-hours Office hours "+day+"T09:00:00+09:00.."+day+"T18:00:00+09:00")
	}
	if !slices.Equal(got, want) {
		t.Errorf("events:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	e := a.Events[0]
	if e.ID != "calendar/schedule:default/jp-holidays@2027-01-01" || e.Entity != "schedule:default/jp-holidays" || e.Owner != "group:default/platform" || !e.AllDay {
		t.Errorf("first event %+v", e)
	}
	if !a.Complete || len(a.Unavailable) != 0 {
		t.Errorf("complete %v, unavailable %v", a.Complete, a.Unavailable)
	}
	if rec := g.do("GET", "/api/calendar/events?"+jan, "", &alice, nil); rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control = %q", rec.Header().Get("Cache-Control"))
	}
	if g.core.catalogAs[0] != alice.sub {
		t.Errorf("schedules listed as %q, want the viewer", g.core.catalogAs[0])
	}
	// bob reads one more schedule, and its type.
	if ids := layerIDs(g.events(who{sub: "user:default/bob"}, jan)); !slices.Contains(ids, "calendar/maintenance") {
		t.Errorf("bob's layers = %v, want calendar/maintenance too", ids)
	}
}

// A period that starts before the range keeps its dates, and the range is
// read in whole days of the schedule's zone.
func TestScheduleEventsCut(t *testing.T) {
	g := newRig(t, "")
	g.core.schedules = []fakeSchedule{{entity: newSchedule("default", "h", "group:default/p", map[string]any{
		"owner": "p", "timezone": "Asia/Tokyo", "type": "holidays",
		"periods": []any{map[string]any{"start": "2027-01-01", "end": "2027-01-03", "title": "New Year"}, map[string]any{"start": "2027-01-04", "title": "Late"}},
	})}, {entity: newSchedule("default", "w", "group:default/p", map[string]any{
		"owner": "p", "timezone": "Asia/Tokyo", "type": "business-hours",
		"intervals": []any{map[string]any{"times": []any{map[string]any{"start": "00:00", "end": "06:00"}, map[string]any{"start": "09:00", "end": "18:00"}}}},
	})}}
	// Noon on Jan 2 to noon on Jan 4, Tokyo: whole events, not cut at
	// noon, and none that ends before it.
	a := g.events(alice, "from="+url.QueryEscape("2027-01-02T03:00:00Z")+"&to="+url.QueryEscape("2027-01-04T03:00:00Z"))
	want := []string{
		"calendar/holidays New Year 2027-01-02..2027-01-04 (h)",
		"calendar/business-hours w 2027-01-02T09:00:00+09:00..2027-01-02T18:00:00+09:00",
		"calendar/business-hours w 2027-01-03T00:00:00+09:00..2027-01-03T06:00:00+09:00",
		"calendar/business-hours w 2027-01-03T09:00:00+09:00..2027-01-03T18:00:00+09:00",
		"calendar/business-hours w 2027-01-04T00:00:00+09:00..2027-01-04T06:00:00+09:00",
		"calendar/holidays Late 2027-01-04..2027-01-05 (h)",
		"calendar/business-hours w 2027-01-04T09:00:00+09:00..2027-01-04T18:00:00+09:00",
	}
	if got := eventLines(a); !slices.Equal(got, want) {
		t.Errorf("events:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// Schedules of one type are one layer.
func TestScheduleLayers(t *testing.T) {
	g := newRig(t, "")
	g.withSchedules()
	g.core.schedules = append(g.core.schedules, fakeSchedule{entity: newSchedule("default", "se-holidays", "group:default/p", map[string]any{"owner": "p", "timezone": "Europe/Stockholm", "type": "holidays"})})
	w, _ := parseWindow("2027-01-01T00:00:00Z", "2027-01-02T00:00:00Z")
	a, err := g.s.scheduleAnswer(t.Context(), g.identity(alice), w, "")
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, l := range a.Layers {
		ids = append(ids, l.ID)
	}
	if want := []string{"holidays", "business-hours", "other"}; !slices.Equal(ids, want) {
		t.Errorf("layers = %v, want %v", ids, want)
	}
}

func TestEntityScope(t *testing.T) {
	g := newRig(t, "")
	g.withSchedules()
	src := &fakeSource{name: "ops", answer: `{"layers":[{"id":"maint","title":"Maintenance"}],"events":[],"complete":true}`}
	g.core.sources = []*fakeSource{src}
	a := g.events(alice, jan+"&entity="+url.QueryEscape("schedule:default/jp-holidays"))
	if got := eventLines(a); len(got) != 2 || !strings.Contains(got[0], "New Year") {
		t.Errorf("schedule's events = %q", got)
	}
	if len(a.Layers) != 4 {
		t.Errorf("layers = %v, want all, with no events too", layerIDs(a))
	}
	if !strings.Contains(src.asked[0], "entity=schedule%3Adefault%2Fjp-holidays") {
		t.Errorf("source asked %q, want the entity", src.asked[0])
	}
	// The group's: what it owns.
	a = g.events(alice, jan+"&entity="+url.QueryEscape("group:default/platform"))
	for _, e := range a.Events {
		if e.Entity != "schedule:default/jp-holidays" && e.Entity != "schedule:default/office-hours" {
			t.Errorf("group's events have %s", e.Entity)
		}
	}
	if len(a.Events) != 12 {
		t.Errorf("group's events = %d, want 12", len(a.Events))
	}
	if a := g.events(alice, jan+"&entity="+url.QueryEscape("group:default/nobody")); len(a.Events) != 0 || len(a.Layers) != 4 {
		t.Errorf("nobody's = %d events, layers %v", len(a.Events), layerIDs(a))
	}
}

func TestSources(t *testing.T) {
	g := newRig(t, `{"cacheTTL":"0s"}`) // sources change as it goes
	ok := &fakeSource{name: "ops", title: "Operations", answer: `{"layers":[{"id":"maint","title":"Maintenance","description":"Windows","color":"orange"},{"id":"freeze","title":""},{"id":"Bad"},{"id":"maint","title":"twice"}],
		"events":[
		 {"id":"m1","layer":"maint","title":"DB upgrade","start":"2027-01-05T01:00:00Z","end":"2027-01-05T03:00:00Z","allDay":false,"entity":"resource:default/db","owner":"group:default/dba","link":"/catalog/resource/default/db","description":"d"},
		 {"id":"f1","layer":"freeze","title":"Code freeze","start":"2027-01-02","end":"2027-01-04","allDay":true,"link":"//evil.example.com/x","entity":"not a ref","owner":"dba"},
		 {"id":"x1","layer":"nope","title":"No layer","start":"2027-01-05","end":"2027-01-06","allDay":true},
		 {"id":"x2","layer":"maint","title":"Backwards","start":"2027-01-05T03:00:00Z","end":"2027-01-05T01:00:00Z","allDay":false},
		 {"id":"x3","layer":"maint","title":"Bad date","start":"2027-01-05T03:00:00Z","end":"2027-01-06","allDay":false},
		 {"id":"","layer":"maint","title":"No id","start":"2027-01-05","end":"2027-01-06","allDay":true},
		 {"id":"x4","layer":"maint","title":"  ","start":"2027-01-05","end":"2027-01-06","allDay":true},
		 {"id":"x5","layer":"maint","title":"Later","start":"2027-03-05","end":"2027-03-06","allDay":true},
		 {"id":"x6","layer":"maint","title":"Earlier","start":"2026-12-30T00:00:00Z","end":"2026-12-31T00:00:00Z","allDay":false}
		],"complete":true}`}
	starting := &fakeSource{name: "slow", title: "Slow", status: "starting"}
	down := &fakeSource{name: "down", code: http.StatusServiceUnavailable}
	partial := &fakeSource{name: "partial", answer: `{"layers":[{"id":"a","title":"A"}],"events":[],"complete":false}`}
	g.core.sources = []*fakeSource{ok, starting, down, partial}
	a := g.events(alice, jan)
	if want := []string{"ops/maint", "ops/freeze", "partial/a"}; !slices.Equal(layerIDs(a), want) {
		t.Errorf("layers = %v, want %v", layerIDs(a), want)
	}
	if l := a.Layers[0]; l.Source != "ops" || l.SourceTitle != "Operations" || l.Title != "Maintenance" || l.Description != "Windows" || l.Color != "orange" || !l.On {
		t.Errorf("layer %+v", l)
	}
	if l := a.Layers[1]; l.Title != "freeze" || l.Color != colorFor("ops/freeze") {
		t.Errorf("layer without title or color %+v", l)
	}
	if want := []string{"ops/freeze Code freeze 2027-01-02..2027-01-04", "ops/maint DB upgrade 2027-01-05T01:00:00Z..2027-01-05T03:00:00Z (d)"}; !slices.Equal(eventLines(a), want) {
		t.Errorf("events = %q, want %q", eventLines(a), want)
	}
	if e := a.Events[1]; e.ID != "ops/m1" || e.Entity != "resource:default/db" || e.Owner != "group:default/dba" || e.Link != "/catalog/resource/default/db" {
		t.Errorf("event %+v", e)
	}
	if e := a.Events[0]; e.Link != "" || e.Entity != "" || e.Owner != "" {
		t.Errorf("event kept link %q, entity %q", e.Link, e.Entity)
	}
	if a.Complete {
		t.Error("complete with sources down and one partial")
	}
	var gone []string
	for _, u := range a.Unavailable {
		gone = append(gone, u.Source+" "+u.SourceTitle+": "+u.Message)
	}
	if want := []string{"slow Slow: not ready (starting)", "down down: answered 503: the feed is down"}; !slices.Equal(gone, want) {
		t.Errorf("unavailable = %q, want %q", gone, want)
	}
	if len(ok.asked) != 1 || !strings.HasPrefix(ok.asked[0], alice.sub+" ") || len(starting.asked) != 0 {
		t.Errorf("asked ok %q, starting %q", ok.asked, starting.asked)
	}
	q, _ := url.ParseQuery(strings.TrimPrefix(ok.asked[0], alice.sub+" "))
	if q.Get("from") != "2027-01-01T00:00:00+09:00" || q.Get("to") != "2027-01-15T00:00:00+09:00" || q.Has("entity") {
		t.Errorf("asked %v", q)
	}
	// Only the partial one: still not complete.
	g.core.sources = []*fakeSource{partial}
	if g.events(alice, jan).Complete {
		t.Error("complete with a partial source")
	}
	g.core.sources = []*fakeSource{ok}
	if !g.events(alice, jan).Complete {
		t.Error("not complete with every source answering completely")
	}
}

func TestSourcesFail(t *testing.T) {
	g := newRig(t, `{"cacheTTL":"0s"}`) // sources change as it goes
	g.withSchedules()
	g.core.noProviders = true
	a := g.events(alice, jan)
	if a.Complete || len(a.Unavailable) != 1 || a.Unavailable[0].Source != sourceCapability || a.Unavailable[0].SourceTitle != "Calendar sources" || len(a.Layers) != 3 {
		t.Errorf("providers down: complete %v, unavailable %v, layers %v", a.Complete, a.Unavailable, layerIDs(a))
	}
	g.core.noProviders = false
	g.core.sources = []*fakeSource{{name: "junk", answer: `not json`}}
	if a := g.events(alice, jan); a.Complete || len(a.Unavailable) != 1 || !strings.Contains(a.Unavailable[0].Message, "not a calendar-source.v1 answer") {
		t.Errorf("junk: %+v", a.Unavailable)
	}
	g.core.sources = nil
	g.core.incomplete = true
	if a := g.events(alice, jan); a.Complete || len(a.Events) == 0 {
		t.Errorf("catalog not complete: complete %v, %d events", a.Complete, len(a.Events))
	}
	g.core.incomplete, g.core.noCatalog = false, true
	if a := g.events(alice, jan); a.Complete || len(a.Unavailable) != 1 || a.Unavailable[0].Source != "calendar" || a.Unavailable[0].SourceTitle != ownTitle || a.Unavailable[0].Message != "no catalog is installed" {
		t.Errorf("no catalog: %+v", a)
	}
}

func TestLayerSettings(t *testing.T) {
	g := newRig(t, `{"layers":{"calendar/business-hours":{"default":"off"},"calendar/other":{"disabled":true},"ops/maint":{"title":"Maintenance windows","color":"teal"}}}`)
	g.withSchedules()
	g.core.sources = []*fakeSource{{name: "ops", answer: `{"layers":[{"id":"maint","title":"Maintenance","color":"orange"}],"events":[{"id":"m","layer":"maint","title":"M","start":"2027-01-03T12:00:00Z","end":"2027-01-03T13:00:00Z","allDay":false}],"complete":true}`}}
	a := g.events(alice, jan)
	if !inOrder(a) || a.Events[len(a.Events)-1].Layer == "ops/maint" {
		t.Errorf("events not in order of start across sources: %q", eventLines(a))
	}
	if want := []string{"calendar/holidays", "calendar/business-hours", "ops/maint"}; !slices.Equal(layerIDs(a), want) {
		t.Errorf("layers = %v, want %v", layerIDs(a), want)
	}
	if a.Layers[1].On || !a.Layers[0].On {
		t.Errorf("on = %v, %v; want business hours off by default", a.Layers[0].On, a.Layers[1].On)
	}
	if l := a.Layers[2]; l.Title != "Maintenance windows" || l.Color != "teal" {
		t.Errorf("overridden layer %+v", l)
	}
	for _, e := range a.Events {
		if e.Layer == "calendar/other" {
			t.Errorf("disabled layer's event %+v", e)
		}
	}
	if len(a.Events) != 13 { // off by default still answers its events
		t.Errorf("%d events, want 13", len(a.Events))
	}
}

// A provider's default applies unless the admin says otherwise; anything
// but off is on.
func TestLayerDefault(t *testing.T) {
	g := newRig(t, `{"layers":{"ops/forced":{"default":"on"},"ops/hidden":{"default":"off"}}}`)
	g.core.sources = []*fakeSource{{name: "ops", answer: `{"layers":[{"id":"quiet","title":"Q","default":"off"},{"id":"loud","title":"L","default":"on"},{"id":"plain","title":"P"},{"id":"odd","title":"O","default":"maybe"},{"id":"forced","title":"F","default":"off"},{"id":"hidden","title":"H"}],"events":[],"complete":true}`}}
	a := g.events(alice, jan)
	got := map[string]bool{}
	for _, l := range a.Layers {
		got[l.ID] = l.On
	}
	want := map[string]bool{"ops/quiet": false, "ops/loud": true, "ops/plain": true, "ops/odd": true, "ops/forced": true, "ops/hidden": false}
	if !maps.Equal(got, want) {
		t.Errorf("on = %v, want %v", got, want)
	}
	// The viewer's choice beats both.
	g.do("PUT", "/api/calendar/prefs", `{"layers":{"ops/quiet":true}}`, &alice, nil)
	if a := g.events(alice, jan); !a.Layers[0].On {
		t.Error("choice did not turn the layer on")
	}
}

func TestConfig(t *testing.T) {
	g := newRig(t, "")
	for _, bad := range []string{
		`[]`,
		`{"layer":{}}`,
		`{"layers":{"holidays":{}}}`,
		`{"layers":{"calendar/Holidays":{}}}`,
		`{"layers":{"calendar/holidays":{"default":"maybe"}}}`,
		`{"layers":{"calendar/holidays":{"color":"pink"}}}`,
		`{"layers":{"calendar/holidays":{"title":"` + strings.Repeat("x", maxLayerTitle+1) + `"}}}`,
		`{"layers":{"calendar/holidays":{"hidden":true}}}`,
		`{"cacheTTL":"soon"}`,
		`{"cacheTTL":"-1s"}`,
		`{"cacheTTL":"5m1s"}`,
		`{"entityTab":{}}`,
		`{"entityTab":{"match":{"kinds":["group"]},"extra":1}}`,
		`{"entityTab":{"match":{"not":[{}]}}}`,
		`{} {}`,
	} {
		if rec := g.do("PUT", "/_kigumi/config", bad, nil, nil); rec.Code != http.StatusBadRequest {
			t.Errorf("config %s: %d", bad, rec.Code)
		}
	}
	good := `{"cacheTTL":"5m","layers":{"calendar/holidays":{"default":"on","color":"red","title":"` + strings.Repeat("x", maxLayerTitle) + `","disabled":false}}}`
	if rec := g.do("PUT", "/_kigumi/config", good, nil, nil); rec.Code != http.StatusNoContent {
		t.Errorf("config %s: %d %s", good, rec.Code, rec.Body)
	}
	if rec := g.do("GET", "/_kigumi/manifest", "", nil, nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"optional":["calendar-source.v1"]`) || !strings.Contains(rec.Body.String(), `"provides":["calendar-source.v1","catalog-entity-ui.v1"]`) {
		t.Errorf("manifest: %d %s", rec.Code, rec.Body)
	}
}

func TestHealthAndStarting(t *testing.T) {
	g := newRig(t, "")
	s := newServer(defaultPluginName, testToken, testDB(t, t.TempDir()), g.core.srv.URL)
	g.s = s
	if rec := g.do("GET", "/_kigumi/health", "", nil, nil); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("health before config: %d", rec.Code)
	}
	if rec := g.do("GET", "/api/calendar/events?"+jan, "", &alice, nil); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("events before config: %d", rec.Code)
	}
	g.do("PUT", "/_kigumi/config", "{}", nil, nil)
	if rec := g.do("GET", "/_kigumi/health", "", nil, nil); rec.Code != http.StatusOK {
		t.Errorf("health: %d", rec.Code)
	}
}

func TestRequests(t *testing.T) {
	g := newRig(t, "")
	for _, c := range []struct {
		method, path string
		as           *who
		code         int
		errCode      string
	}{
		{"GET", "/api/calendar/events?" + jan, nil, 401, "unauthenticated"},
		{"GET", "/api/calendar/events?to=2027-01-02T00:00:00Z", &alice, 400, "bad_range"},
		{"GET", "/api/calendar/events?from=2027-01-01&to=2027-01-02", &alice, 400, "bad_range"},
		{"GET", "/api/calendar/events?from=2027-01-02T00:00:00Z&to=2027-01-02T00:00:00Z", &alice, 400, "bad_range"},
		{"GET", "/api/calendar/events?from=2027-01-01T00:00:00Z&to=2028-01-02T00:00:01Z", &alice, 400, "bad_range"},
		{"GET", "/api/calendar/events?" + jan + "&entity=platform", &alice, 400, "bad_entity"},
		{"GET", "/api/calendar/events?" + jan + "&entity=" + strings.Repeat("k", 210) + ":" + strings.Repeat("n", 60) + "/" + strings.Repeat("x", 250), &alice, 400, "bad_entity"},
		{"POST", "/api/calendar/events", &alice, 405, "method_not_allowed"},
		{"DELETE", "/api/calendar/prefs", &alice, 405, "method_not_allowed"},
		{"GET", "/api/calendar/nope", &alice, 404, "not_found"},
		{"GET", "/api/elsewhere", &alice, 404, "not_found"},
		{"GET", "/_kigumi/elsewhere", nil, 404, "not_found"},
	} {
		rec := g.do(c.method, c.path, "", c.as, nil)
		if rec.Code != c.code || !strings.Contains(rec.Body.String(), `"code":"`+c.errCode+`"`) {
			t.Errorf("%s %s: %d %s, want %d %s", c.method, c.path, rec.Code, rec.Body, c.code, c.errCode)
		}
	}
	if rec := g.do("POST", "/api/calendar/prefs", "", &alice, nil); rec.Header().Get("Allow") != "GET, HEAD, PUT" {
		t.Errorf("Allow = %q", rec.Header().Get("Allow"))
	}
	// 366 days exactly is allowed.
	g.events(alice, "from=2027-01-01T00:00:00Z&to=2028-01-02T00:00:00Z")
	if rec := g.do("GET", "/api/calendar/openapi.yml", "", nil, nil); rec.Code != 200 || !bytes.Equal(rec.Body.Bytes(), openapiDoc) {
		t.Errorf("openapi.yml: %d", rec.Code)
	}
	if rec := g.do("HEAD", "/api/calendar/events?"+jan, "", &alice, nil); rec.Code != 200 {
		t.Errorf("HEAD events: %d", rec.Code)
	}
	if rec := g.do("GET", "/api/cal/events?"+jan, "", &alice, map[string]string{"X-Forwarded-Prefix": "/cal"}); rec.Code != 200 {
		t.Errorf("events at another mount: %d", rec.Code)
	}
	if rec := g.do("GET", "/api/calendar/events?"+jan, "", nil, map[string]string{"X-Kigumi-Identity": "forged"}); rec.Code != 401 {
		t.Errorf("forged identity: %d", rec.Code)
	}
	g.core.srv.Close() // core's keys are not reachable, and not yet read
	g.s = newServer(defaultPluginName, testToken, testDB(t, t.TempDir()), g.core.srv.URL)
	g.s.applyConfig([]byte("{}"))
	if rec := g.do("GET", "/api/calendar/events?"+jan, "", &alice, nil); rec.Code != 503 {
		t.Errorf("keys down: %d %s", rec.Code, rec.Body)
	}
}

func TestPrefs(t *testing.T) {
	g := newRig(t, `{"layers":{"calendar/business-hours":{"default":"off"}}}`)
	g.withSchedules()
	put := func(as who, body string, hdr map[string]string) int {
		return g.do("PUT", "/api/calendar/prefs", body, &as, hdr).Code
	}
	if rec := g.do("GET", "/api/calendar/prefs", "", &alice, nil); rec.Body.String() != `{"layers":{}}`+"\n" {
		t.Errorf("no prefs = %s", rec.Body)
	}
	if code := put(alice, `{"layers":{"calendar/holidays":false,"calendar/business-hours":true,"gone/layer":true}}`, nil); code != 200 {
		t.Fatalf("put: %d", code)
	}
	a := g.events(alice, jan)
	if a.Layers[0].On || !a.Layers[1].On || !a.Layers[2].On {
		t.Errorf("on = %v %v %v, want the choices and other's default", a.Layers[0].On, a.Layers[1].On, a.Layers[2].On)
	}
	// Others keep the defaults.
	if a := g.events(who{sub: "user:default/bob"}, jan); !a.Layers[0].On || a.Layers[1].On {
		t.Errorf("bob's on = %v %v", a.Layers[0].On, a.Layers[1].On)
	}
	// Kept across a restart.
	g.s.db.Close()
	g.s.db = testDB(t, g.dir)
	g.s.prefs = &prefStore{g.s.db}
	kept := func() map[string]bool {
		t.Helper()
		p, err := g.s.prefs.get(t.Context(), alice.sub)
		if err != nil {
			t.Fatal(err)
		}
		return p.Layers
	}
	if l := kept(); !l["gone/layer"] || l["calendar/holidays"] {
		t.Errorf("reopened: %v", l)
	}
	for _, c := range []struct {
		as   who
		body string
		hdr  map[string]string
		code int
	}{
		{guest, `{"layers":{}}`, nil, 403},
		{robot, `{"layers":{}}`, nil, 403},
		{alice, `{"layers":{}}`, map[string]string{"Sec-Fetch-Site": "cross-site"}, 403},
		{alice, `{"layers":{}}`, map[string]string{"Origin": "https://evil.example.com"}, 403},
		{alice, `{"layers":{"holidays":true}}`, nil, 400},
		{alice, `{"layers":{"a/b":"yes"}}`, nil, 400},
		{alice, `{"layers":{},"more":1}`, nil, 400},
		{alice, `nope`, nil, 400},
		{alice, `{"layers":{` + manyLayers(maxPrefLayers+1) + `}}`, nil, 400},
	} {
		if code := put(c.as, c.body, c.hdr); code != c.code {
			t.Errorf("put as %s %.60s %v: %d, want %d", c.as.sub, c.body, c.hdr, code, c.code)
		}
	}
	if !kept()["gone/layer"] {
		t.Error("a refused put changed the choices")
	}
	if code := put(alice, `{"layers":{`+manyLayers(maxPrefLayers)+`}}`, map[string]string{"Sec-Fetch-Site": "same-origin"}); code != 200 {
		t.Errorf("put %d layers: %d", maxPrefLayers, code)
	}
	if code := put(alice, `{"layers":{}}`, map[string]string{"Origin": "http://example.com"}); code != 200 {
		t.Errorf("put from the site: %d", code)
	}
	if len(kept()) != 0 {
		t.Error("empty choices kept")
	}
	// Guests keep none, even with some stored for their sub.
	g.s.prefs.set(t.Context(), guest.sub, prefs{Layers: map[string]bool{"calendar/holidays": false}})
	if rec := g.do("GET", "/api/calendar/prefs", "", &guest, nil); rec.Code != 200 || rec.Body.String() != `{"layers":{}}`+"\n" {
		t.Errorf("guest prefs: %d %s", rec.Code, rec.Body)
	}
	if a := g.events(guest, jan); !a.Layers[0].On {
		t.Error("guest's stored choice applied")
	}
}

func manyLayers(n int) string {
	var b strings.Builder
	for i := range n {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `"p/l%d":true`, i)
	}
	return b.String()
}

// While the choices can't be read, the calendar says so: with the defaults
// in their place, the next click would save those over them.
func TestStoreDown(t *testing.T) {
	g := newRig(t, `{}`)
	db, err := store.Open(t.Context(), store.Options{URL: "postgres://127.0.0.1:1/none", Migrations: migrations})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	g.s.db, g.s.prefs = db, &prefStore{db}
	for _, c := range [][3]string{
		{"GET", "/api/calendar/prefs", ""},
		{"PUT", "/api/calendar/prefs", `{"layers":{"a/b":true}}`},
		{"GET", "/api/calendar/events?from=2027-01-01T00:00:00Z&to=2027-01-02T00:00:00Z", ""},
	} {
		rec := g.do(c[0], c[1], c[2], &alice, nil)
		if rec.Code != 503 || !strings.Contains(rec.Body.String(), "store_unavailable") {
			t.Errorf("%s %s: %d %s", c[0], c[1], rec.Code, rec.Body)
		}
	}
	// Guests keep none, so theirs works.
	if rec := g.do("GET", "/api/calendar/prefs", "", &guest, nil); rec.Code != 200 {
		t.Errorf("guest: %d %s", rec.Code, rec.Body)
	}
}

func TestPrefStore(t *testing.T) {
	storetest.Run(t, migrations, func(t *testing.T, e *storetest.Env) {
		st := &prefStore{e.Open(t)}
		for _, want := range []map[string]bool{{"a/b": true, "a/c": false}, {"a/c": true}, {}} {
			if err := st.set(t.Context(), "user:default/a", prefs{Layers: want}); err != nil {
				t.Fatal(err)
			}
			if p, err := st.get(t.Context(), "user:default/a"); err != nil || !maps.Equal(p.Layers, want) {
				t.Errorf("%v %v, want %v", p.Layers, err, want)
			}
		}
	})
}

func TestCheck(t *testing.T) {
	w, _ := parseWindow("2027-01-01T00:00:00Z", "2027-01-02T00:00:00Z")
	// A whole day counts when it overlaps the range anywhere on earth.
	for _, c := range []struct {
		start, end string
		want       bool
	}{
		{"2027-01-02", "2027-01-03", true},  // in UTC-12 it starts as the range ends... in UTC+14 earlier
		{"2026-12-31", "2027-01-01", true},  // in UTC-12 it ends 12:00 on Jan 1
		{"2027-01-03", "2027-01-04", false}, // starts 10:00 Jan 2 UTC at the earliest
		{"2026-12-30", "2026-12-31", false},
	} {
		s, _ := time.Parse(dateLayout, c.start)
		e, _ := time.Parse(dateLayout, c.end)
		if got := w.overlaps(s, e, true); got != c.want {
			t.Errorf("overlaps(%s..%s) = %v, want %v", c.start, c.end, got, c.want)
		}
	}
	a := &answer{Layers: []layer{{ID: "l", Title: "L"}}, Complete: true}
	for i := range maxEvents + 1 {
		a.Events = append(a.Events, event{ID: fmt.Sprint(i), Layer: "l", Title: "t", Start: "2027-01-01T00:00:00Z", End: "2027-01-01T01:00:00Z"})
	}
	if dropped := a.check(w); len(a.Events) != maxEvents || a.Complete || len(dropped) != 1 {
		t.Errorf("too many: %d events, complete %v, dropped %v", len(a.Events), a.Complete, dropped)
	}
	a = &answer{}
	for i := range maxLayers + 1 {
		a.Layers = append(a.Layers, layer{ID: fmt.Sprint("l", i), Title: "L"})
	}
	if a.check(w); len(a.Layers) != maxLayers {
		t.Errorf("%d layers, want %d", len(a.Layers), maxLayers)
	}
	a = &answer{Layers: []layer{{ID: "l", Title: strings.Repeat("é", maxLayerTitle+5), Description: strings.Repeat("d", maxLayerDesc+5), Color: "pink"}},
		Events: []event{{ID: strings.Repeat("i", maxID+1), Layer: "l", Title: "t", Start: "2027-01-01", End: "2027-01-02", AllDay: true}, {ID: "ok", Layer: "l", Title: "t\x07" + strings.Repeat("x", maxTitle), Description: strings.Repeat("d", maxDesc+1), Start: "2027-01-01", End: "2027-01-02", AllDay: true}}}
	a.check(w)
	l := a.Layers[0]
	if len([]rune(l.Title)) != maxLayerTitle || len(l.Description) != maxLayerDesc || l.Color != "" {
		t.Errorf("layer cleaned to %d, %d, %q", len([]rune(l.Title)), len(l.Description), l.Color)
	}
	if len(a.Events) != 1 || len([]rune(a.Events[0].Title)) != maxTitle || strings.ContainsRune(a.Events[0].Title, 7) || len(a.Events[0].Description) != maxDesc {
		t.Errorf("events cleaned to %+v", a.Events)
	}
}

func TestTypeTitle(t *testing.T) {
	for in, want := range map[string]string{"holidays": "Holidays", "business-hours": "Business hours", "on-call": "On call", "other": "Other schedules"} {
		if got := typeTitle(in); got != want {
			t.Errorf("typeTitle(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestEventsJSON(t *testing.T) {
	b, _ := json.Marshal(event{ID: "i", Layer: "l", Title: "t", Start: "s", End: "e"})
	if string(b) != `{"id":"i","layer":"l","title":"t","allDay":false,"start":"s","end":"e"}` {
		t.Errorf("event = %s", b)
	}
}

// The plugin provides calendar-source.v1 with its schedule layers.
func TestSourceEndpoint(t *testing.T) {
	g := newRig(t, "")
	g.withSchedules()
	ask := func(as *who, query string) *httptest.ResponseRecorder {
		return g.do("GET", eventsPath+"?"+query, "", as, nil)
	}
	rec := ask(&alice, jan+"&entity="+url.QueryEscape("schedule:default/jp-holidays"))
	var a answer
	json.Unmarshal(rec.Body.Bytes(), &a)
	if rec.Code != 200 || rec.Header().Get("Cache-Control") != "max-age=30" {
		t.Fatalf("%d %q %s", rec.Code, rec.Header().Get("Cache-Control"), rec.Body)
	}
	var ids []string
	for _, l := range a.Layers {
		ids = append(ids, l.ID)
	}
	if want := []string{"holidays", "business-hours", "other"}; !slices.Equal(ids, want) || len(a.Events) != 2 || a.Events[0].Layer != "holidays" || !a.Complete {
		t.Errorf("layers %v, events %+v", ids, a.Events)
	}
	if g.core.catalogAs[0] != alice.sub {
		t.Errorf("listed as %q", g.core.catalogAs[0])
	}
	// In order of start, across schedules.
	json.Unmarshal(ask(&alice, jan).Body.Bytes(), &a)
	if !slices.IsSortedFunc(a.Events, func(x, y event) int { return strings.Compare(utcStart(x), utcStart(y)) }) || len(a.Events) != 13 {
		t.Errorf("%d events, not in order: %v", len(a.Events), a.Events)
	}
	for _, c := range []struct {
		as    *who
		query string
		code  int
		err   string
	}{
		{nil, jan, 401, "unauthenticated"},
		{&alice, "from=2027-01-01T00:00:00Z", 400, "bad_range"},
		{&alice, jan + "&entity=platform", 400, "bad_entity"},
	} {
		if rec := ask(c.as, c.query); rec.Code != c.code || !strings.Contains(rec.Body.String(), c.err) {
			t.Errorf("%s: %d %s", c.query, rec.Code, rec.Body)
		}
	}
	g.core.noCatalog = true
	if rec := ask(&alice, jan); rec.Code != 503 || !strings.Contains(rec.Body.String(), "source_unavailable") {
		t.Errorf("no catalog: %d %s", rec.Code, rec.Body)
	}
}

// utcStart is e's start in UTC, a date as midnight, for ordering.
func utcStart(e event) string {
	layout := time.RFC3339
	if e.AllDay {
		layout = dateLayout
	}
	t, _ := time.Parse(layout, e.Start)
	return t.UTC().Format(time.RFC3339)
}
