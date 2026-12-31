package main

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/software"
)

// people lets bob read everything but hidden, and see all software when can
// is set.
type people struct {
	*world
	hidden map[string]bool
	can    bool
}

func newPeople(w *world) *people {
	p := &people{world: w, hidden: map[string]bool{}}
	owners := map[string]string{web: "group:default/shop", prod: "group:default/shop", dev: "group:default/shop"}
	read := func(each func(ref string, e map[string]any)) {
		for _, e := range w.cat.entities {
			b, _ := json.Marshal(e)
			if x, err := readEntity(b); err == nil && !p.hidden[x.ref()] {
				each(x.ref(), e)
			}
		}
	}
	w.cat.others["cap/catalog.v1/outline"] = func(r *http.Request, _ []byte) (int, any) {
		items := []any{}
		read(func(ref string, _ map[string]any) {
			items = append(items, map[string]any{"ref": ref, "title": "", "owner": owners[ref], "ancestors": []string{"system:default/shop"}})
		})
		return 200, map[string]any{"items": items, "complete": true}
	}
	w.cat.others["cap/catalog.v1/entities/query"] = func(*http.Request, []byte) (int, any) {
		items := []any{}
		read(func(ref string, e map[string]any) {
			if strings.HasPrefix(ref, "instance:") {
				items = append(items, e)
			}
		})
		return 200, map[string]any{"items": items, "complete": true}
	}
	w.cat.others["cap/permission.v1/authorize"] = func(*http.Request, []byte) (int, any) {
		return 200, map[string]any{"results": []any{map[string]any{"allow": p.can}}}
	}
	return p
}

// ask answers path as bob.
func (p *people) ask(path string, want int) string {
	p.t.Helper()
	req := httptest.NewRequest("GET", path, nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("X-Kigumi-Identity", "bob")
	rec := httptest.NewRecorder()
	contracts.Handler(p.s).ServeHTTP(rec, req)
	if rec.Code != want {
		p.t.Errorf("%s: %d %s, want %d", path, rec.Code, rec.Body, want)
	}
	return rec.Body.String()
}

func ask[T any](p *people, path string) (out T) {
	p.t.Helper()
	if err := json.Unmarshal([]byte(p.ask(path, 200)), &out); err != nil {
		p.t.Fatal(err)
	}
	return out
}

// shop runs PHP 7.4 in production and 8.4 in development.
func shop(t *testing.T) *people {
	w := newWorld(t, append(webAndInstances(), thing("Component", "lib", map[string]any{"type": "library"}))...)
	w.live[prod] = deployedAs("1", "1.0", img("ghcr.io/acme/web:1.0", digest("a")))
	w.live[dev] = deployedAs("2", "2.0", img("ghcr.io/acme/web:2.0", digest("b")))
	w.contents[digest("a")], w.contents[digest("b")] = php("7.4.33"), php("8.4.1")
	w.step()
	w.step()
	return newPeople(w)
}

type overview struct {
	Entities int
	States   []struct {
		State    string
		Entities int
	}
	Trend []trendDay
	Dates struct{ CheckedAt time.Time }
	List  struct {
		Total int
		Items []struct {
			Ref, Title, Release, State, Message string
			Entities, Teams                     int
			Items                               []lineJSON
		}
	}
}

func (o *overview) in(state string) int {
	for _, s := range o.States {
		if s.State == state {
			return s.Entities
		}
	}
	return -1
}

func TestOverview(t *testing.T) {
	p := shop(t)
	const at = "/api/end-of-life/overview"
	if err := p.s.noteFailure(t.Context(), p.now.Unix(), ""); err != nil { // the row of the dates
		t.Fatal(err)
	}
	if _, err := p.s.db.Exec(t.Context(), `UPDATE dates SET checked_at = ?`, p.now.Unix()); err != nil {
		t.Fatal(err)
	}
	all := ask[overview](p, at)
	// The instances count with their component; the library isn't known.
	if all.Entities != 2 || all.in(stateEnded) != 1 || all.in(stateUnknown) != 1 {
		t.Errorf("%+v", all)
	}
	if at := all.Dates.CheckedAt; p.now.Sub(at).Abs() > 24*time.Hour {
		t.Errorf("the dates were checked at %s", at)
	}
	if first := all.List.Items[0]; first.Title != "PHP" || first.Release != "7.4" || first.Entities != 1 || first.Teams != 1 || first.State != stateEnded {
		t.Errorf("not the most urgent first: %+v", first)
	}
	for q, want := range map[string]int{
		"?show=entities": 2, "?show=entities&state=ended": 1, "?show=entities&software=php&release=7.4": 1, "?show=entities&software=php&release=7.3": 0,
		"?show=unknown": 1, "?show=allowed": 0, "?show=entities&owner=group:default/shop": 1, "?show=entities&owner=group:default/other": 0,
		"?show=entities&within=system:default/shop": 2, "?show=entities&environment=environment:default/prod": 1, "?q=php": 2, "?q=php&state=ended": 1, "?show=entities&q=lib": 1,
	} {
		if got := ask[overview](p, at+q); got.List.Total != want {
			t.Errorf("%s: %d, want %d", q, got.List.Total, want)
		}
	}
	// In one environment its instances count, each as it stands there.
	if o := ask[overview](p, at+"?show=entities&environment=environment:default/dev"); o.in(stateEnded) != 0 || o.List.Items[0].Ref != dev {
		t.Errorf("in development: %+v", o)
	}
	if o := ask[overview](p, at+"?show=unknown"); o.List.Items[0].Message == "" {
		t.Error("nobody is told why the software isn't known")
	}
	for _, bad := range []string{"?show=x", "?state=x", "?page=0", "?limit=201", "?q=" + strings.Repeat("x", 201)} {
		p.ask(at+bad, 400)
	}
	if rec := p.call("GET", at, ""); rec.Code != 401 {
		t.Errorf("without a person: %d", rec.Code)
	}
}

// Nothing is counted, named or put in the calendar that the person can't read.
func TestOnlyWhatPeopleCanRead(t *testing.T) {
	p := shop(t)
	p.hidden = map[string]bool{web: true, prod: true}
	o := ask[overview](p, "/api/end-of-life/overview")
	if o.in(stateEnded) != 0 || o.Entities != 2 { // the other instance, and the library
		t.Errorf("%+v", o)
	}
	for _, d := range o.Trend {
		if d.Ended != 0 {
			t.Errorf("the trend tells of a hidden one: %+v", d)
		}
	}
	if b := p.ask("/api/end-of-life/export", 200); strings.Contains(b, "7.4") || strings.Contains(b, "web-prod") {
		t.Errorf("the file: %s", b)
	}
	if b := p.ask("/_kigumi/cap/calendar-source.v1/events?from=2022-11-01T00:00:00Z&to=2022-12-01T00:00:00Z", 200); strings.Contains(b, "PHP") {
		t.Errorf("the calendar: %s", b)
	}
	// Who can read the component but not where it runs isn't told that name.
	p.hidden = map[string]bool{prod: true}
	b := p.ask("/api/end-of-life/entity?ref="+web, 200)
	if !strings.Contains(b, `"7.4"`) || strings.Contains(b, `"prod"`) || !strings.Contains(b, `"dev"`) {
		t.Errorf("the card: %s", b)
	}
}

func TestCard(t *testing.T) {
	p := shop(t)
	const ext, badges = "/_kigumi/cap/catalog-entity-ui.v1/", "/_kigumi/cap/badge.v1/badges"
	if b := p.ask(ext+"extensions", 200); !strings.Contains(b, `"end-of-life-summary"`) {
		t.Errorf("extensions: %s", b)
	}
	if b := p.ask(ext+"presence?entity="+web, 200); !strings.Contains(b, `"present":true`) {
		t.Errorf("no card: %s", b)
	}
	if b := p.ask(ext+"presence?entity=component:default/lib", 200); !strings.Contains(b, `"present":false`) {
		t.Errorf("a library has a card: %s", b)
	}
	if b := p.ask(badges+"?entity="+web, 200); !strings.Contains(b, `"subject":"Software","text":"Out of support"`) || !strings.Contains(b, `PHP 7.4 support ended`) || !strings.Contains(b, `"tone":"danger"`) {
		t.Errorf("badge: %s", b)
	}
	for _, fine := range []string{badges + "?entity=" + dev, badges} {
		if b := p.ask(fine, 200); strings.TrimSpace(b) != `{"items":{}}` {
			t.Errorf("%s: %s", fine, b)
		}
	}
	got := ask[struct {
		State, Message         string
		Known, CanListSoftware bool
		Items                  []struct {
			lineJSON
			Environments []string
		}
		Images []struct {
			Image, Digest string
			Parts, Dated  int
		}
	}](p, "/api/end-of-life/entity?ref="+web)
	if got.State != stateEnded || !got.Known || got.CanListSoftware || len(got.Images) != 2 || got.Images[0].Parts == 0 {
		t.Errorf("%+v", got)
	}
	if i := got.Items[0]; i.Version != "7.4.33" || !slices.Equal(i.Environments, []string{"prod"}) || i.MoveTo == "" || i.Days == nil || *i.Days >= 0 {
		t.Errorf("not the most urgent first: %+v", i)
	}
	for path, code := range map[string]int{"?ref=web": 400, "?ref=component:default/none": 404} {
		p.ask("/api/end-of-life/entity"+path, code)
	}
	p.ask("/end-of-life/", 200)
	p.ask("/end-of-life/assets/none.js", 404)
	if rec := p.call("GET", "/end-of-life/assets/support.js", ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), "end-of-life-summary") {
		t.Errorf("no module: %d", rec.Code)
	}
}

// All the software in an image takes a permission of its own.
func TestAllSoftware(t *testing.T) {
	p := shop(t)
	at := "/api/end-of-life/software?ref=" + web + "&digest=" + digest("a")
	p.ask(at, 403)
	p.can = true
	c := php("7.4.33")
	c.Software = append(c.Software, software.Part{Name: "left-pad", Version: "1.3.0", Purl: "pkg:npm/left-pad@1.3.0", Locations: []string{"/app/node_modules/left-pad"}})
	p.contents[digest("a")] = c
	type list struct {
		Total, All int
		Items      []partJSON
	}
	if l := ask[list](p, at); l.Total != 2 || l.Items[0].Name != "left-pad" || l.Items[0].Type != "npm" {
		t.Errorf("%+v", l)
	}
	if l := ask[list](p, at+"&q=NPM&limit=1"); l.Total != 1 || l.All != 2 {
		t.Errorf("%+v", l)
	}
	p.ask("/api/end-of-life/software?ref="+dev+"&digest="+digest("a"), 404) // another's image
	p.down[software.Capability] = true
	p.ask(at, 503)
}

func TestExport(t *testing.T) {
	p := shop(t)
	rows := func(q string) [][]string {
		t.Helper()
		out, err := csv.NewReader(strings.NewReader(p.ask("/api/end-of-life/export"+q, 200))).ReadAll()
		if err != nil {
			t.Fatal(err)
		}
		return out[1:]
	}
	// Debian and two PHPs of the component, and the library with its reason.
	if got := rows(""); len(got) != 4 || got[0][0] != web || got[0][6] != "PHP" || !strings.HasPrefix(got[0][12], "-") || got[3][10] != stateUnknown || got[3][16] == "" {
		t.Errorf("%q", got)
	}
	if got := rows("?state=ended"); len(got) != 1 || got[0][8] != "7.4" {
		t.Errorf("%q", got)
	}
	for in, want := range map[string]string{"=1+1": "'=1+1", "-cmd": "'-cmd", "-30": "-30", "web": "web"} {
		if got := csvSafe(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}

// The trend is how the entities stood on each day, with those that changed.
func TestTrend(t *testing.T) {
	p := shop(t)
	p.now = p.now.AddDate(0, 0, 2)
	p.live[prod] = deployedAs("3", "2.0", img("ghcr.io/acme/web:2.0", digest("b")))
	p.s.pending.Run(prod)
	p.step()
	p.step()
	got := ask[overview](p, "/api/end-of-life/overview").Trend
	want := []trendDay{{"2026-12-30", stateCounts{Ended: 1, Unknown: 1, All: 2}}, {"2026-12-31", stateCounts{Ended: 1, Unknown: 1, All: 2}}, {"2027-01-01", stateCounts{Unknown: 1, All: 2, Security: 1}}}
	if !slices.Equal(got, want) {
		t.Errorf("%+v", got)
	}
	// Old days go, but how the first one kept started stays.
	p.now = p.now.AddDate(0, 0, historyDays+1)
	if err := p.s.purge(t.Context(), p.now); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := p.s.db.Row(t.Context(), `SELECT COUNT(*) FROM history WHERE entity = ?`, []any{web}, &n); err != nil || n != 1 {
		t.Errorf("%d days kept, %v", n, err)
	}
}

func TestCalendar(t *testing.T) {
	p := shop(t)
	p.cat.others["providers/"+calendarCapability] = func(*http.Request, []byte) (int, any) {
		return 200, map[string]any{"items": []any{map[string]any{"name": "end-of-life", "mount": "/eol", "status": "ready"}}}
	}
	type events struct {
		Complete bool
		Events   []calendarEvent
	}
	const at = "/_kigumi/cap/calendar-source.v1/events?from=2022-11-01T00:00:00%2B09:00&to=2022-12-01T00:00:00%2B09:00"
	got := ask[events](p, at)
	if len(got.Events) != 1 || !got.Complete {
		t.Fatalf("%+v", got)
	}
	if e := got.Events[0]; e.Title != "PHP 7.4: last day of support" || e.Start != "2022-11-28" || e.End != "2022-11-29" || !e.AllDay || e.Entity != web ||
		e.Link != "/eol/?release=7.4&show=entities&software=php" {
		t.Errorf("%+v", e)
	}
	if got := ask[events](p, at+"&entity=component:default/lib"); len(got.Events) != 0 {
		t.Errorf("another entity's: %+v", got)
	}
	if got := ask[events](p, at+"&entity=group:default/shop"); len(got.Events) != 1 {
		t.Errorf("a team's: %+v", got)
	}
	for _, bad := range []string{"?from=x&to=y", "?from=2022-12-01T00:00:00Z&to=2022-11-01T00:00:00Z", "?from=2022-01-01T00:00:00Z&to=2024-01-01T00:00:00Z"} {
		p.ask("/_kigumi/cap/calendar-source.v1/events"+bad, 400)
	}
	p.ask(at+"&entity=x", 400)
}

// Teams are as they stood when a day ended, on the page and as a file.
func TestTeams(t *testing.T) {
	p := shop(t)
	p.now = p.now.AddDate(0, 0, 2)
	p.live[prod] = deployedAs("3", "2.0", img("ghcr.io/acme/web:2.0", digest("b")))
	p.s.pending.Run(prod)
	p.step()
	p.step()
	type answer struct {
		Day, FirstDay string
		Teams         []teamDay
	}
	const at = "/api/end-of-life/teams"
	then, now := ask[answer](p, at+"?day=2026-12-31&show=x&q=nothing"), ask[answer](p, at)
	sum := func(a answer) (n stateCounts) {
		for _, x := range a.Teams {
			for _, st := range worse {
				n.add(st, *x.of(st))
			}
		}
		return n
	}
	if got := sum(then); then.Day != "2026-12-31" || then.FirstDay != "2026-12-30" || got != (stateCounts{Ended: 1, Unknown: 1, All: 2}) || then.Teams[0].Owner == nil || then.Teams[0].Ended != 1 {
		t.Errorf("then: %+v", then)
	}
	if got := sum(now); now.Day != "2027-01-01" || got != (stateCounts{Unknown: 1, All: 2, Security: 1}) {
		t.Errorf("now: %+v", now)
	}
	if got := ask[answer](p, at+"?owner=group:default/other"); len(got.Teams) != 0 {
		t.Errorf("another team's: %+v", got)
	}
	for _, bad := range []string{"x", "2027-06-01", "2020-01-01"} {
		p.ask(at+"?day="+bad, 400)
	}
	b := p.ask("/api/end-of-life/export?show=teams&day=2026-12-31", 200)
	if lines := strings.Split(strings.TrimSpace(b), "\n"); len(lines) != len(then.Teams)+1 || !strings.HasPrefix(lines[0], "day,team,") || !strings.HasPrefix(lines[1], "2026-12-31,"+then.Teams[0].owner()+",") {
		t.Errorf("the file: %s", b)
	}
	p.hidden = map[string]bool{web: true, prod: true, dev: true}
	if got := sum(ask[answer](p, at+"?day=2026-12-31")); got.Ended != 0 {
		t.Errorf("teams tell of a hidden one: %+v", got)
	}
}

// Another replica's older day is put where it belongs, not at the end.
func TestHistoryInOrder(t *testing.T) {
	p := shop(t)
	if _, err := p.s.db.Exec(t.Context(), `INSERT INTO history (entity, day, state, rev) SELECT ?, '2026-12-01', ?, rev + 1 FROM revision`, web, stateSupported); err != nil {
		t.Fatal(err)
	}
	if _, err := p.s.db.Exec(t.Context(), `UPDATE revision SET rev = rev + 1`); err != nil {
		t.Fatal(err)
	}
	p.step()
	for _, d := range ask[overview](p, "/api/end-of-life/overview").Trend {
		if d.Ended < 0 || (d.Day < "2026-12-30") != (d.Ended == 0) {
			t.Errorf("%+v", d)
		}
	}
}

// The badge and the pages use the same words and colours.
func TestBadgeAsOnPages(t *testing.T) {
	js, err := webFS.ReadFile("web/states.js")
	if err != nil {
		t.Fatal(err)
	}
	for state, b := range badges {
		if want := fmt.Sprintf("  %s: [%q, %q],", state, b[0], "k-tone-"+b[1]); !strings.Contains(string(js), want) {
			t.Errorf("web/states.js has no line %q", want)
		}
	}
}

// TestInShort: a badge names the most urgent software and counts the rest once
// each, however many SBOMs contain it.
func TestInShort(t *testing.T) {
	of := func(title, release, state string, days int) line {
		var l line
		l.Title, l.Release, l.State, l.Days = title, release, state, &days
		return l
	}
	node, php := of("Node.js", "20", stateEnded, -30), of("PHP", "7.4", stateEnded, -400)
	left := of("Go", "1.20", stateEnded, -900)
	left.LeftOut = "not run"
	soon := of("Redis", "7", stateSoon, 20)
	one := standingImage{lines: []line{node, soon, left}}
	for want, st := range map[string]standing{
		"Node.js 20 support ended 30 days ago":                      {state: stateEnded, images: []standingImage{one, one}},
		"PHP 7.4 support ended 400 days ago, 1 more out of support": {state: stateEnded, images: []standingImage{one, {lines: []line{php, node}}}},
		"Redis 7 support ends in 20 days, 1 more ending soon":       {state: stateSoon, images: []standingImage{{lines: []line{soon, of("Python", "3.10", stateSoon, 60)}}}},
	} {
		if got := st.inShort(); got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
}
