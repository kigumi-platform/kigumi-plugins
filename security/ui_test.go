package main

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/findings"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store/storetest"
)

// ask answers path as who. Alice may see problems, bob how many there are.
func (w *testWorld) ask(who, path string, want int) string {
	w.t.Helper()
	req := httptest.NewRequest("GET", path, nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("X-Kigumi-Identity", who)
	rec := httptest.NewRecorder()
	contracts.Handler(w.s).ServeHTTP(rec, req)
	if rec.Code != want {
		w.t.Errorf("%s: %d %s, want %d", path, rec.Code, rec.Body, want)
	}
	return rec.Body.String()
}

func ask[T any](w *testWorld, who, path string) (out T) {
	w.t.Helper()
	if err := json.Unmarshal([]byte(w.ask(who, path, 200)), &out); err != nil {
		w.t.Fatal(err)
	}
	return out
}

// pagesWorld has a service with an attacked and a severe problem in
// production, one less in development, and another that nobody scanned.
func pagesWorld(t *testing.T, env *storetest.Env) *testWorld {
	w := newTestWorld(t, env.Open(t), append(owned(), thing("Component", "lib", map[string]any{"type": "library"}))...)
	w.hidden = map[string]bool{}
	l := &lists{}
	for name, raw := range map[string]string{listKEV: someKEV, listEPSS: someEPSS} {
		b, _, err := takeList(name, strings.NewReader(raw))
		if err == nil {
			l, err = l.with(name, b)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	w.s.lists.Store(l)
	w.s.usedLists[listKEV], w.s.usedLists[listEPSS] = -1, -1 // as if they were read
	attacked := vuln("CVE-2026-111497", findings.High, "webp@1.0.0")
	attacked.Package.FixedIn, attacked.Package.Fix = []string{"1.3.2", "1.0.1"}, findings.FixAvailable
	attacked.Aliases = []string{"GHSA-j7hp-h8jx-5ppr"}
	system := vuln("CVE-2024-0001", findings.Critical, "openssl@3.0.1")
	system.Package.Purl, system.Package.FixedIn, system.Package.Fix = "pkg:deb/debian/openssl@3.0.1", []string{"3.0.2"}, findings.FixAvailable
	small := vuln("CVE-2024-0002", findings.Low, "left-pad@1.0.0")
	w.scan("scans", imageName+"@"+digest("a"), vulnerabilities, attacked, system, small)
	w.scan("scans", imageName+"@"+digest("b"), vulnerabilities, small)
	w.deploy(prod, "1", digest("a"))
	w.deploy(dev, "2", digest("b"))
	w.deploy("component:default/api", "3", digest("c"))
	w.step()
	return w
}

type overviewAnswer struct {
	Complete bool
	Entities int
	States   []struct {
		State    string
		Entities int
	}
	Problems     countsJSON
	LateEntities int
	List         struct {
		Total int
		Tools []string
		Items []struct {
			problemJSON
			Ref, State, Message, Problem string
			Scanned, CanSeeProblems      bool
			Counts                       countsJSON
		}
	}
}

func (o *overviewAnswer) in(state string) int {
	for _, s := range o.States {
		if s.State == state {
			return s.Entities
		}
	}
	return -1
}

const api = "/api/security"

func TestOverview(t *testing.T) {
	onEach(t, func(t *testing.T, env *storetest.Env) {
		w := pagesWorld(t, env)
		all := ask[overviewAnswer](w, "alice", api+"/overview")
		if all.in("fixNow") != 1 || all.in("notScanned") < 1 || all.Problems.FixNow != 1 || all.List.Items[0].Ref != web || !all.List.Items[0].CanSeeProblems {
			t.Errorf("%+v", all)
		}
		// Everyone who can read an entity sees how many, not which.
		if o := ask[overviewAnswer](w, "bob", api+"/overview"); o.Problems != all.Problems || o.List.Items[0].CanSeeProblems {
			t.Errorf("bob: %+v", o)
		}
		if o := ask[overviewAnswer](w, "bob", api+"/overview?show=problems&level=later"); o.List.Total != 0 || len(o.List.Tools) != 0 {
			t.Errorf("bob is told of problems: %+v", o.List)
		}
		for q, want := range map[string]int{
			"?state=fixNow": 1, "?state=clean": 0, "?q=web": 1, "?owner=group:default/team-web&state=fixNow": 1, "?owner=group:default/x": 0, "?within=system:default/shop&state=fixNow": 1,
			"?environment=environment:default/prod": 1, "?environment=environment:default/dev&state=fixNow": 0, "?late=true": 0,
			"?show=problems": 2, "?show=problems&level=later": 1, "?show=problems&level=fixNow": 1, "?show=problems&q=left": 1, "?show=problems&q=ghsa-j7hp": 1,
			"?show=problems&kind=secret": 0, "?show=problems&fix=no": 0, "?show=problems&fix=yes": 2, "?show=problems&tool=scans": 2, "?show=problems&tool=x": 0, "?show=accepted": 0,
		} {
			if got := ask[overviewAnswer](w, "alice", api+"/overview"+q); got.List.Total != want {
				t.Errorf("%s: %d, want %d", q, got.List.Total, want)
			}
		}
		if p := ask[overviewAnswer](w, "alice", api+"/overview?show=problems").List.Items[0]; p.ID != "CVE-2026-111497" || p.Exploit == nil || p.Entities != 1 || !slices.Equal(p.Packages, []string{"webp"}) || !p.Fixable || p.Teams != 1 {
			t.Errorf("not the most urgent first: %+v", p)
		}
		not := ask[overviewAnswer](w, "bob", api+"/overview?show=notScanned&q=api").List
		if not.Total != 1 || !strings.Contains(not.Items[0].Message, "has no scan") {
			t.Errorf("nobody is told why it isn't scanned: %+v", not)
		}
		for _, bad := range []string{"?show=x", "?state=x", "?level=x", "?kind=x", "?fix=x", "?page=0", "?limit=201", "?q=" + strings.Repeat("x", 201)} {
			w.ask("alice", api+"/overview"+bad, 400)
		}
		if rec := call(w.s, "GET", api+"/overview", ""); rec.Code != 401 {
			t.Errorf("without a person: %d", rec.Code)
		}
	})
}

// Nothing is counted, named, exported or put in the calendar that the person
// can't read, and nothing tells which problems there are without permission.
func TestOnlyWhatPeopleCanSee(t *testing.T) {
	onEach(t, func(t *testing.T, env *storetest.Env) {
		w := pagesWorld(t, env)
		const calendar = "/_kigumi/cap/" + calendarCapability + "/events?from=2026-12-01T00:00:00Z&to=2027-11-01T00:00:00Z"
		tells := []string{"/overview?show=problems&q=cve", "/overview?show=accepted", "/problem?id=CVE-2026-111497", "/export?show=problems&q=cve", "/entity?ref=" + web}
		for _, path := range tells {
			if b := w.ask("bob", api+path, 200); strings.Contains(b, "webp") || strings.Contains(b, `"known":true`) || strings.Contains(b, `"affected":1`) {
				t.Errorf("bob: %s: %s", path, b)
			}
		}
		w.ask("bob", api+"/entity/problems?ref="+web, 403)
		if b := w.ask("bob", calendar, 200); !strings.Contains(b, web) || strings.Contains(b, "CVE") {
			t.Errorf("bob's calendar: %s", b)
		}
		w.hidden = map[string]bool{web: true, prod: true, code: true}
		for _, path := range append(tells[:4:4], "/overview", "/overview?show=problems", "/export", "/export?show=teams", "/teams") {
			if b := w.ask("alice", api+path, 200); strings.Contains(b, "webp") || strings.Contains(b, prod) || strings.Contains(b, `"fixNow":1`) || strings.Contains(b, `"known":true`) {
				t.Errorf("of a hidden one: %s: %s", path, b)
			}
		}
		if b := w.ask("alice", calendar, 200); strings.Contains(b, web) || strings.Contains(b, prod) {
			t.Errorf("the calendar: %s", b)
		}
		w.ask("alice", api+"/entity?ref="+web, 404)
		w.ask("alice", api+"/entity/problems?ref="+web, 404)
		// Who can read the component but not where it runs isn't told that name.
		w.hidden = map[string]bool{prod: true}
		if b := w.ask("alice", api+"/entity/problems?ref="+web, 200); !strings.Contains(b, "webp") || strings.Contains(b, `"prod"`) || !strings.Contains(b, `"dev"`) {
			t.Errorf("environments: %s", b)
		}
	})
}

func TestCard(t *testing.T) {
	onEach(t, func(t *testing.T, env *storetest.Env) {
		w := pagesWorld(t, env)
		const ext, badges = "/_kigumi/cap/" + uiCapability + "/", "/_kigumi/cap/" + badgeCapability + "/badges"
		if b := w.ask("bob", ext+"extensions", 200); !strings.Contains(b, `"security-summary"`) {
			t.Errorf("extensions: %s", b)
		}
		for ref, want := range map[string]string{web: "true", "component:default/api": "true", "component:default/lib": "false"} {
			if b := w.ask("bob", ext+"presence?entity="+ref, 200); !strings.Contains(b, `"present":`+want) {
				t.Errorf("the card of %s: %s", ref, b)
			}
		}
		if b := w.ask("bob", badges+"?entity="+web, 200); !strings.Contains(b, `"subject":"Security","text":"Fix now"`) || !strings.Contains(b, "1 problem to fix now") || !strings.Contains(b, `"tone":"danger"`) {
			t.Errorf("badge: %s", b)
		}
		for _, fine := range []string{badges + "?entity=" + dev, badges} {
			if b := w.ask("bob", fine, 200); strings.TrimSpace(b) != `{"items":{}}` {
				t.Errorf("%s: %s", fine, b)
			}
		}
		type card struct {
			Entity    unitJSON
			Steps     []stepJSON
			MoreSteps int
			Scans     []scanJSON
		}
		got := ask[card](w, "alice", api+"/entity?ref="+web)
		if len(got.Steps) != 2 || got.Steps[0].Do != "package" || got.Steps[0].Package != "webp" || got.Steps[0].To != "1.0.1" || got.Steps[1].Do != "image" || len(got.Scans) != 2 || !got.Scans[0].Counts {
			t.Errorf("%+v", got)
		}
		if f := got.Steps[0].First; f.ID != "CVE-2026-111497" || f.Level != "fixNow" || f.DaysLeft == nil || f.Where != "production" || !slices.Contains(f.Reasons, "exploited") {
			t.Errorf("%+v", f)
		}
		if got := ask[card](w, "bob", api+"/entity?ref="+web); len(got.Steps)+len(got.Scans)+got.MoreSteps != 0 || got.Entity.Counts.FixNow != 1 {
			t.Errorf("bob: %+v", got)
		}
		type list struct {
			Total int
			Owner string
			Items []struct {
				itemJSON
				Environments []string
			}
			Acceptance struct{ MaxDays map[string]int }
		}
		all := ask[list](w, "alice", api+"/entity/problems?ref="+web)
		if all.Total != 3 || all.Items[0].Description == "" || !slices.Equal(all.Items[0].Environments, []string{"prod"}) || !slices.Equal(all.Items[2].Environments, []string{"dev", "prod"}) || all.Acceptance.MaxDays["plan"] == 0 {
			t.Errorf("%+v", all)
		}
		for q, want := range map[string]int{"&level=later": 1, "&q=webp": 1, "&decided=true": 0, "&fix=no": 1} {
			if l := ask[list](w, "alice", api+"/entity/problems?ref="+web+q); l.Total != want {
				t.Errorf("%s: %d, want %d", q, l.Total, want)
			}
		}
		for path, code := range map[string]int{"?ref=web": 400, "?ref=component:default/none": 404} {
			w.ask("alice", api+"/entity"+path, code)
		}
		w.ask("alice", "/security/", 200)
		w.ask("alice", "/security/assets/none.js", 404)
		if rec := call(w.s, "GET", "/security/assets/security.js", ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), "security-summary") {
			t.Errorf("no module: %d", rec.Code)
		}
	})
}

// One problem: who has it, who is free of it, and who can't be sure.
func TestProblem(t *testing.T) {
	onEach(t, func(t *testing.T, env *storetest.Env) {
		w := pagesWorld(t, env)
		type view struct {
			ID      string
			Known   bool
			Problem *itemJSON
			Counts  map[string]int
			List    struct {
				Items []struct {
					Ref   string
					Items []itemJSON
				}
			}
			Exploited *attacked
		}
		for _, id := range []string{"CVE-2026-111497", "cve-2026-111497", "GHSA-j7hp-h8jx-5ppr"} {
			v := ask[view](w, "alice", api+"/problem?id="+id)
			if v.ID != "CVE-2026-111497" || !v.Known || v.Counts["affected"] != 1 || v.Counts["notScanned"] < 1 || v.List.Items[0].Ref != web || v.Problem.Description != "About CVE-2026-111497" {
				t.Errorf("%s: %+v", id, v)
			}
		}
		if v := ask[view](w, "alice", api+"/problem?id=CVE-2026-111497&environment=environment:default/dev&among=free"); v.Counts["affected"] != 0 || v.Counts["free"] != 1 || v.List.Items[0].Ref != dev {
			t.Errorf("in development: %+v", v)
		}
		if v := ask[view](w, "alice", api+"/problem?id=CVE-1999-0001"); v.Known || v.Problem != nil || v.Counts["affected"] != 0 || v.Counts["free"] < 1 {
			t.Errorf("nobody has it: %+v", v)
		}
		w.ask("alice", api+"/problem", 400)
		w.ask("alice", api+"/problem?id=x&among=x", 400)
	})
}

// An accepted problem is told with who decided, and leaves what is to do.
func TestAcceptedOnPages(t *testing.T) {
	onEach(t, func(t *testing.T, env *storetest.Env) {
		w := pagesWorld(t, env)
		w.has(accepts("old-ssl", "default", map[string]any{"problem": "CVE-2024-0001"}))
		o := ask[struct {
			List struct{ Items []acceptedJSON }
		}](w, "alice", api+"/overview?show=accepted").List.Items
		if len(o) != 1 || o[0].Problem != "CVE-2024-0001" || o[0].Entities != 1 || o[0].Applied != 1 || o[0].DaysLeft == nil {
			t.Fatalf("%+v", o)
		}
		if b := w.ask("bob", api+"/overview?show=accepted", 200); strings.Contains(b, "CVE") {
			t.Errorf("bob: %s", b)
		}
		if b := w.ask("alice", api+"/entity/problems?decided=true&ref="+web, 200); !strings.Contains(b, `"ref":"riskacceptance`) || !strings.Contains(b, `"total":1`) {
			t.Errorf("decided: %s", b)
		}
		if b := w.ask("alice", api+"/problem?id=CVE-2024-0001", 200); !strings.Contains(b, `"accepted":1`) || !strings.Contains(b, `"affected":0`) {
			t.Errorf("the problem: %s", b)
		}
	})
}

func (w *testWorld) rows(path string) [][]string {
	w.t.Helper()
	out, err := csv.NewReader(strings.NewReader(w.ask("alice", api+"/export"+path, 200))).ReadAll()
	if err != nil {
		w.t.Fatal(err)
	}
	return out[1:]
}

func TestExport(t *testing.T) {
	onEach(t, func(t *testing.T, env *storetest.Env) {
		w := pagesWorld(t, env)
		if got := w.rows("?q=web"); len(got) != 1 || got[0][0] != web || got[0][4] != "fixNow" || got[0][3] != "system:default/shop" {
			t.Errorf("%q", got)
		}
		if got := w.rows("?show=problems"); len(got) != 2 || got[0][4] != "CVE-2026-111497" || got[0][13] != "1.3.2 1.0.1" && got[0][13] != "1.0.1 1.3.2" {
			t.Errorf("%q", got)
		}
		if got := w.rows("?show=teams"); len(got) != 1 || got[0][0] != "2026-12-30" || got[0][1] != "group:default/team-web" || got[0][5] != "1" {
			t.Errorf("%q", got)
		}
		w.ask("alice", api+"/export?show=x", 400)
		for in, want := range map[string]string{"=1+1": "'=1+1", "-cmd": "'-cmd", "@x": "'@x", "-30": "-30", "web": "web"} {
			if got := csvSafe(in); got != want {
				t.Errorf("%q: %q", in, got)
			}
		}
	})
}

// The report is how teams stood on a day, also after it changed.
func TestTeams(t *testing.T) {
	onEach(t, func(t *testing.T, env *storetest.Env) {
		w := pagesWorld(t, env)
		w.later(48 * time.Hour)
		w.deploy(prod, "2", digest("b"))
		w.step()
		type overview struct{ Trend []standingDay }
		chart := func() []standingDay { return ask[overview](w, "bob", api+"/overview").Trend }
		now := chart()
		if len(now) != 3 || now[0].Day != "2026-12-30" || now[0].FixNow != 1 || now[1].FixNow != 1 || now[2].FixNow != 0 || now[2].Later != 1 {
			t.Errorf("%+v", now)
		}
		type teams struct {
			Day, FirstDay string
			Teams         []teamDay
		}
		then := ask[teams](w, "bob", api+"/teams?day=2026-12-31")
		if len(then.Teams) != 1 || then.Teams[0].FixNow != 1 || then.Teams[0].Owner.Title != "Web" || then.FirstDay != "2026-12-30" || then.Day != "2026-12-31" {
			t.Errorf("%+v", then)
		}
		if today := ask[teams](w, "bob", api+"/teams"); today.Day != "2027-01-01" || today.Teams[0].FixNow != 0 || today.Teams[0].Later != 1 {
			t.Errorf("%+v", today)
		}
		for _, bad := range []string{"x", "2027-06-01", "2020-01-01"} {
			w.ask("bob", api+"/teams?day="+bad, 400)
		}
		// A replica that starts reads the same as one that followed.
		again := func(what string) {
			t.Helper()
			followed := chart()
			w.s.recMu.Lock()
			w.s.records = records{}
			w.s.recMu.Unlock()
			if got := chart(); !slices.Equal(got, followed) {
				t.Errorf("%s: %+v, not %+v", what, got, followed)
			}
		}
		again("three days")
		// Later on the chart starts with how they stood before it.
		w.later((trendDays + 10) * 24 * time.Hour)
		w.step()
		again("months later")
		if got := chart(); len(got) != trendDays || got[0].Entities != now[2].Entities {
			t.Errorf("%d days, the first %+v", len(got), got[0])
		}
	})
}

func TestPacked(t *testing.T) {
	at := func(d day, fixNow int, scanned bool) stoodOn {
		return stoodOn{d, countsJSON{FixNow: fixNow, Later: 1000, Accepted: 3}, scanned}
	}
	list := func(p packed) (out []stoodOn) {
		p.each(func(d stoodOn) { out = append(out, d) })
		return out
	}
	p := packDays([]stoodOn{at(100, 1, true), at(105, 0, false), at(110, 2, true)})
	for what, c := range map[string]struct {
		more []stoodOn
		from day
		want []stoodOn
	}{
		"nothing new":              {nil, 0, []stoodOn{at(100, 1, true), at(105, 0, false), at(110, 2, true)}},
		"the same day":             {[]stoodOn{at(110, 5, true)}, 0, []stoodOn{at(100, 1, true), at(105, 0, false), at(110, 5, true)}},
		"a day later":              {[]stoodOn{at(111, 5, true)}, 0, []stoodOn{at(100, 1, true), at(105, 0, false), at(110, 2, true), at(111, 5, true)}},
		"late, of another replica": {[]stoodOn{at(103, 5, true)}, 0, []stoodOn{at(100, 1, true), at(103, 5, true), at(105, 0, false), at(110, 2, true)}},
		"old ones go":              {[]stoodOn{at(111, 5, true)}, 107, []stoodOn{at(105, 0, false), at(110, 2, true), at(111, 5, true)}},
		"one stays":                {nil, 900, []stoodOn{at(110, 2, true)}},
		"from its start":           {nil, 105, []stoodOn{at(105, 0, false), at(110, 2, true)}},
	} {
		if got := list(p.with(c.more, c.from)); !slices.Equal(got, c.want) {
			t.Errorf("%s: %+v", what, got)
		}
	}
}

func TestImages(t *testing.T) {
	onEach(t, func(t *testing.T, env *storetest.Env) {
		w := pagesWorld(t, env)
		w.ask("bob", api+"/images", 403)
		w.ask("alice", api+"/images?format=x", 400)
		got := strings.Fields(w.ask("alice", api+"/images?format=text", 200))
		if want := []string{imageName + "@" + digest("a"), imageName + "@" + digest("b"), imageName + "@" + digest("c")}; !slices.Equal(got, want) {
			t.Errorf("%q", got)
		}
		if b := w.ask("alice", api+"/images", 200); strings.Count(b, "scannedAt") != 2 || !strings.Contains(b, `"complete":true`) {
			t.Errorf("%s", b)
		}
	})
}

func TestCalendar(t *testing.T) {
	onEach(t, func(t *testing.T, env *storetest.Env) {
		w := pagesWorld(t, env)
		type answer struct {
			Complete bool
			Events   []calendarEvent
		}
		const at = "/_kigumi/cap/" + calendarCapability + "/events?from=2026-12-01T00:00:00Z&to=2027-11-01T00:00:00Z"
		got := ask[answer](w, "bob", at)
		if len(got.Events) != 2 || got.Events[0].Title != "web: fix 1 security problem" || !got.Events[0].AllDay || !strings.HasPrefix(got.Events[0].Link, "/safe/?q=component") {
			t.Errorf("%+v", got)
		}
		if got := ask[answer](w, "bob", at+"&entity=group:default/team-web"); len(got.Events) != 2 {
			t.Errorf("a team's: %+v", got)
		}
		if got := ask[answer](w, "bob", at+"&entity=component:default/api"); len(got.Events) != 0 {
			t.Errorf("another's: %+v", got)
		}
		w.ask("bob", at+"&entity=x", 400)
	})
}

// Without the catalog or permissions nothing is told, rather than too much.
func TestPagesWhenDown(t *testing.T) {
	w := newTestWorld(t, storeOf(t), shop()...)
	w.deploy(prod, "1.0", digest("a"))
	w.scan("scans", imageName+"@"+digest("a"), vulnerabilities, vuln("CVE-2026-1", findings.Critical, "x@1"))
	w.step()
	paths := []string{"/overview", "/overview?show=problems", "/problem?id=CVE-2026-111497", "/entity?ref=" + web, "/entity/problems?ref=" + web, "/export?show=problems"}
	for _, down := range []string{"permission.v1", "catalog.v1"} {
		w.down = map[string]bool{down: true}
		for _, p := range paths {
			w.ask("alice", api+p, 503)
		}
	}
}

func TestVersions(t *testing.T) {
	for _, c := range []struct {
		have string
		in   []string
		want string
	}{{"1.0.0", []string{"2.0.0", "1.0.10", "1.0.9"}, "1.0.9"}, {"4.17.20", []string{"3.10.1", "4.17.21"}, "4.17.21"}, {"1.2", []string{"1.2.1"}, "1.2.1"}, {"1.2.0-rc1", []string{"1.2.0"}, "1.2.0"}, {"9", []string{"1.0"}, "1.0"}, {"1", nil, ""}} {
		if got := fixFor(&findings.Package{Version: c.have, FixedIn: c.in}); got != c.want {
			t.Errorf("%s in %v: %s, want %s", c.have, c.in, got, c.want)
		}
	}
}

// The badge, the page and the card use the same words and names.
func TestWordsAsOnPages(t *testing.T) {
	b, err := webFS.ReadFile("web/levels.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(b)
	for _, s := range states {
		if !strings.Contains(js, fmt.Sprintf("\n  %s: [", s)) {
			t.Errorf("web/levels.js has no state %s", s)
		}
	}
	for _, k := range kindNames {
		if !strings.Contains(js, k+": \"") {
			t.Errorf("web/levels.js has no kind %s", k)
		}
	}
	for _, d := range decisions {
		if !strings.Contains(js, d+": \"") {
			t.Errorf("web/levels.js has no decision %s", d)
		}
	}
	for _, w := range whereNames {
		if !strings.Contains(js, w+": \"") {
			t.Errorf("web/levels.js has no place %s", w)
		}
	}
	if !strings.Contains(js, `fixNow: ["Fix now", "k-tone-danger"]`) {
		t.Error("the page has other words than the badge")
	}
}
