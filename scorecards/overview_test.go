package main

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store/storetest"
)

type overview struct {
	Scorecards []struct{ Ref string }
	Complete   bool
	CheckedAt  string
	Age        float64
	Checking   bool
	CanCheck   bool
	Entities   int
	Standings  []standingAt
	Goals      []goalJSON
	Checks     []checkCount
	Groups     struct {
		Items []groupJSON
		Total int
	}
	List struct {
		Items []entityJSON
		Total int
	}
}

func (w *worker) overview(query string) overview {
	w.t.Helper()
	rec := w.call("GET", "/api/scorecards/overview"+query, "", "bob")
	var got overview
	if err := json.Unmarshal(rec.Body.Bytes(), &got); rec.Code != 200 || err != nil {
		w.t.Fatalf("overview%s: %d %s", query, rec.Code, rec.Body)
	}
	return got
}

func (o overview) counts() string {
	var out []string
	for _, s := range o.Standings {
		out = append(out, fmt.Sprint(s.Entities))
	}
	return strings.Join(out, " ")
}

func (o overview) names() string {
	var out []string
	for _, e := range o.List.Items {
		out = append(out, strings.TrimPrefix(e.Ref, "component:default/"))
	}
	return strings.Join(out, " ")
}

func (o overview) groups() string {
	var out []string
	for _, g := range o.Groups.Items {
		out = append(out, fmt.Sprint(g.Ref, " ", g.Counts))
	}
	return strings.Join(out, "; ")
}

// company is a catalog with a scorecard and its goals: a and c live, b not;
// c in a system of a domain, critical and another team's.
func company(w *worker) {
	card := readyCard(readyChecks()...)
	card["spec"].(obj)["goals"] = []any{
		obj{"id": "all", "title": "All silver", "level": "silver", "by": "2020-01-01"},
		obj{"id": "half", "title": "Half bronze", "level": "bronze", "by": "2999-01-01", "percent": 50},
		obj{"id": "critical", "title": "Critical ones", "level": "silver", "by": "2999-01-01", "match": obj{"names": []any{"c"}}},
	}
	live := obj{"lifecycle": "production"}
	c := comp("default", "c", obj{"lifecycle": "production", "owner": "group:default/ops"})
	c["metadata"].(obj)["title"] = "=The third"
	w.core.set(card, comp("default", "a", live), comp("default", "b", nil), c, ent("kigumi/v1", "Group", "default", "ops", obj{"type": "team"}))
	w.core.inside = map[string][]string{"component:default/c": {"system:default/pay", "domain:default/money"}}
	w.must(0)
}

// The page counts what the person can read, by level, group, goal and
// check, and nothing else.
func TestOverview(t *testing.T) {
	storetest.Run(t, migrations, func(t *testing.T, env *storetest.Env) {
		w := newWorker(harnessOn(t, env.Open(t), scan()))
		company(w)
		got := w.overview("")
		// In standings: not enough data, not rated, bronze, silver, gold.
		if got.Entities != 3 || got.counts() != "0 1 1 1 0" || got.names() != "b c a" || !got.Complete || got.CheckedAt == "" {
			t.Errorf("all: %+v", got)
		}
		if g := got.groups(); g != " [0 1 0 1 0]; system:default/pay [0 0 1 0 0]" {
			t.Errorf("by system: %s", g)
		}
		if g := w.overview("?by=owner").groups(); g != "group:default/dev [0 1 0 1 0]; group:default/ops [0 0 1 0 0]" {
			t.Errorf("by owner: %s", g)
		}
		if g := w.overview("?by=domain").groups(); !strings.Contains(g, "domain:default/money [0 0 1 0 0]") {
			t.Errorf("by domain: %s", g)
		}
		goals := func(o overview) (out []string) {
			for _, g := range o.Goals {
				out = append(out, fmt.Sprintf("%s %d/%d of %d %s", g.ID, g.Reached, g.Needed, g.Entities, g.State))
			}
			return out
		}
		if g := goals(got); !slices.Equal(g, []string{"all 1/3 of 3 missed", "half 2/2 of 3 reached", "critical 0/1 of 1 open"}) {
			t.Errorf("goals: %q", g)
		}
		if c := got.Checks; c[0].ID != "top" || c[0].Failing != 3 || c[1].ID != "live" && c[1].ID != "safe" {
			t.Errorf("checks: %+v", c)
		}
		for query, want := range map[string]string{
			"?level=silver": "a", "?state=unrated": "b", "?state=notEnoughData": "", "?check=live": "b", "?check=nothing": "", "?q=THIRD": "c",
			"?owner=group:default/ops": "c", "?within=domain:default/money": "c", "?limit=2": "b c", "?limit=2&page=2": "a", "?limit=2&page=9": "",
		} {
			if o := w.overview(query); o.names() != want {
				t.Errorf("%s: %q, want %q", query, o.names(), want)
			}
		}
		// A level narrows the list alone, an owner everything.
		if o := w.overview("?level=silver"); o.Entities != 3 || o.List.Total != 1 {
			t.Errorf("level: %+v", o)
		}
		if o := w.overview("?owner=group:default/ops"); o.counts() != "0 0 1 0 0" || o.Goals[0].Entities != 1 {
			t.Errorf("owner: %+v", o)
		}

		rec := w.call("GET", "/api/scorecards/export?owner=group:default/ops", "", "bob")
		lines, err := csv.NewReader(rec.Body).ReadAll()
		if err != nil || len(lines) != 2 || len(lines[0]) != len(lines[1]) || !strings.Contains(rec.Header().Get("Content-Disposition"), "scorecard-ready-") {
			t.Fatalf("csv: %d %q %v", rec.Code, lines, err)
		}
		if l := lines[1]; l[1] != "component:default/c" || l[2] != "'=The third" || l[4] != "system:default/pay" || l[7] != "bronze" || l[12] != "safe top" {
			t.Errorf("csv: %q", l)
		}

		for path, code := range map[string]int{"?by=x": 400, "?limit=0": 400, "?limit=201": 400, "?page=x": 400, "?state=rated": 400, "?q=" + strings.Repeat("x", 201): 400,
			"?scorecard=" + cardKind + ":default/none": 404} {
			for _, at := range []string{"overview", "export"} {
				if rec := w.call("GET", "/api/scorecards/"+at+path, "", "bob"); rec.Code != code {
					t.Errorf("%s%s: %d %s", at, path, rec.Code, rec.Body)
				}
			}
		}
		if rec := w.call("GET", "/api/scorecards/overview", "", ""); rec.Code != 401 {
			t.Errorf("signed out: %d", rec.Code)
		}

		w.core.hidden = map[string]bool{"component:default/b": true}
		if o := w.overview(""); o.counts() != "0 0 1 1 0" || o.names() != "c a" || o.Goals[0].Entities != 2 || o.Checks[0].Counted != 2 {
			t.Errorf("one hidden: %+v", o)
		}
		w.core.hidden = map[string]bool{ready: true}
		if o := w.overview(""); len(o.Scorecards) != 0 || o.Entities != 0 {
			t.Errorf("the scorecard hidden: %+v", o)
		}
		if rec := w.call("GET", "/api/scorecards/export", "", "bob"); rec.Code != 404 {
			t.Errorf("nothing to export: %d", rec.Code)
		}
	})
}

// A goal's own match follows the entity, one at a time too.
func TestGoalFollowsEntity(t *testing.T) {
	w := newWorker(newHarness(t, scan()))
	company(w)
	es := w.core.entities
	es[0]["spec"].(obj)["goals"].([]any)[2].(obj)["match"] = obj{"lifecycles": []any{"production"}}
	w.must(time.Second)
	if g := w.overview("").Goals[2]; g.Entities != 2 {
		t.Errorf("another match: %+v", g)
	}
	es[2]["spec"].(obj)["lifecycle"] = "production"
	w.s.pending.add("component:default/b")
	w.must(time.Second)
	w.s.boards.items = nil // read again, as after boardTTL
	if g := w.overview("").Goals[2]; g.Entities != 3 {
		t.Errorf("b went live: %+v", g)
	}

	// After boardTTL people still get the last results while the new ones
	// are read.
	es[2]["spec"].(obj)["lifecycle"] = "experimental"
	w.s.pending.add("component:default/b")
	w.must(time.Second)
	for _, b := range w.s.boards.items {
		b.mu.Lock()
		b.read = b.read.Add(-boardTTL)
		b.mu.Unlock()
	}
	if o := w.overview(""); o.Goals[2].Entities != 3 || o.Age < boardTTL.Seconds() {
		t.Errorf("waited for the new results, or didn't say how old they are: %v %+v", o.Age, o.Goals[2])
	}
	for end := time.Now().Add(5 * time.Second); w.overview("").Goals[2].Entities != 2; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the new results never came")
		}
	}
	if o := w.overview(""); o.Age >= boardTTL.Seconds() {
		t.Errorf("the new results are %v seconds old", o.Age)
	}
}

// Check again needs its permission, is recorded first, and is done once by
// the replica that works.
func TestCheckAgain(t *testing.T) {
	w := newWorker(newHarness(t, scan()))
	company(w)
	const path = "/api/scorecards/check?scorecard=" + ready
	ask := func(what, who string, want int) {
		t.Helper()
		if rec := w.call("POST", path, "", who); rec.Code != want {
			t.Errorf("%s: %d %s, want %d", what, rec.Code, rec.Body, want)
		}
	}
	ask("signed out", "", 401)
	ask("just checked", "bob", 429)
	w.must(2 * time.Minute)
	w.core.denied = true
	ask("not allowed", "bob", 403)
	if w.overview("").CanCheck {
		t.Error("offered without the permission")
	}
	w.core.denied = false
	contracts.AuditStatus(http.StatusServiceUnavailable)
	defer contracts.AuditStatus(http.StatusOK)
	ask("not recorded", "bob", 503)
	if w.overview("").Checking {
		t.Error("started without a record")
	}
	contracts.AuditStatus(http.StatusOK)
	recorded := func() (n int) {
		for _, e := range contracts.AuditEvents() {
			if e.Type == "scorecards.check.start" && e.Identity == "bob" && e.Resource["name"] == "ready" {
				n++
			}
		}
		return n
	}
	was := recorded()
	ask("allowed", "bob", http.StatusAccepted)
	ask("twice", "bob", http.StatusAccepted)
	if o := w.overview(""); !o.Checking || !o.CanCheck || recorded() != was+1 {
		t.Errorf("waiting: %+v, %d records", o, recorded()-was)
	}
	before := w.overview("").CheckedAt
	w.must(time.Second)
	if o := w.overview(""); o.Checking || o.CheckedAt == before {
		t.Errorf("done: %+v", o)
	}
	ask("at once again", "bob", 429)
	if rec := w.call("POST", "/api/scorecards/check?scorecard="+cardKind+":default/none", "", "bob"); rec.Code != 404 {
		t.Errorf("no such scorecard: %d", rec.Code)
	}
}

func TestPage(t *testing.T) {
	h := newHarness(t)
	rec := h.call("GET", "/scorecards/", "", "bob")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "assets/page.js") || !strings.Contains(rec.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") {
		t.Errorf("page: %d %v", rec.Code, rec.Header())
	}
	if rec := h.call("GET", "/scorecards", "", "bob"); rec.Code != 301 {
		t.Errorf("without the slash: %d", rec.Code)
	}
}
