package main

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/facts"
)

// factsOf asks for every fact of ref, and is them as name=value, sorted, or
// why there are none.
func (wd *world) factsOf(t *testing.T, ref string) string {
	t.Helper()
	var names []string
	for _, f := range offeredFacts() {
		names = append(names, f.Name)
	}
	q, _ := json.Marshal(facts.Query{Entities: []string{ref}, Facts: names})
	rec := wd.call("POST", "/_kigumi/cap/fact-source.v1/facts/query", string(q))
	if rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	var ans facts.Answer
	decodeBody(t, rec, &ans)
	var out []string
	for _, it := range ans.Items {
		for _, v := range it.Facts {
			b, _ := json.Marshal(v.Value)
			out = append(out, strings.TrimPrefix(v.Name, "deployments.")+"="+strings.Trim(string(b), `"`))
		}
	}
	for _, f := range ans.Failures {
		out = append(out, f.Message)
	}
	slices.Sort(out)
	return strings.Join(out, " ")
}

func TestFacts(t *testing.T) {
	wd := newWorld(t)
	wd.asPlugin = true
	is := func(what, ref, want string) {
		t.Helper()
		wd.s.forgetFacts()
		if got := wd.factsOf(t, ref); got != want {
			t.Errorf("%s:\n got %s\nwant %s", what, got, want)
		}
	}
	if rec := wd.call("GET", "/_kigumi/cap/fact-source.v1/facts", ""); rec.Code != 200 || strings.Count(rec.Body.String(), `"name"`) != 5 {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	const at = "2026-11-30T10:00:00Z"
	// Itself, dev, qa and production, whose latest deployment failed; dev is
	// degraded and out of sync.
	is("a component and its instances", "component:default/receipts", "failing=1 healthy=false inSync=false lastProductionAt="+at+" lastSucceededAt="+at)
	is("production", "instance:default/receipts-prod", "failing=1 lastProductionAt="+at+" lastSucceededAt="+at)
	is("another environment", "instance:default/receipts-qa", "failing=0 lastProductionAt=null lastSucceededAt="+at)
	is("only deploying", "component:default/solo", "failing=0 lastProductionAt=null lastSucceededAt=null")
	is("never", "component:default/quiet", "failing=0 lastProductionAt=null lastSucceededAt=null")
	is("no such entity", "component:default/gone", "The deployments plugin can't read all of it.")

	wd.set(func() { wd.denied = "environment/kigumi-system/prod" })
	is("an environment it can't read", "component:default/receipts", "The deployments plugin can't read all of it.")
	wd.set(func() { wd.denied = ""; wd.down["argo"] = 503 })
	is("a tool down", "component:default/quiet", "Not every deploy tool answers: the tool is down.")
	wd.set(func() { wd.down["argo"] = 403 })
	is("not granted", "component:default/quiet", "The deployments plugin can't see its deployments.")
	wd.set(func() { delete(wd.down, "argo"); wd.noList = true })
	is("no list of tools", "component:default/quiet", "The facts can't be read right now.")
	wd.set(func() {
		wd.noList = false
		wd.sources["argo"]["component:default/quiet"] = `{"source": {"title": "Argo CD"}, "items": [], "warnings": ["The cluster eu can't be read."]}`
	})
	is("a tool that reads only some", "component:default/quiet", "Not every deploy tool answers: The cluster eu can't be read.")
}

// What is kept is read again once an instance of it changed.
func TestFactsChange(t *testing.T) {
	wd := newWorld(t)
	wd.asPlugin = true
	wd.s.events = events.NewPublisher(wd.s.core, testToken)
	const ref = "component:default/receipts"
	before := wd.factsOf(t, ref)
	wd.set(func() { delete(wd.sources["dagu"], "instance:default/receipts-prod") })
	if got := wd.factsOf(t, ref); got != before {
		t.Errorf("not kept: %s", got)
	}
	wd.s.factsChanged("instance:default/receipts-prod")
	if got := wd.factsOf(t, ref); got == before || !strings.Contains(got, "lastProductionAt=null") {
		t.Errorf("after the change: %s", got)
	}
	if got := wd.s.facts.Changed("environment:kigumi-system/prod"); !slices.Contains(got, ref) {
		t.Errorf("an environment changes %v", got)
	}
}

// Each fact is in the plugin's docs, and in those of scorecards.
func TestFactsDocumented(t *testing.T) {
	for _, file := range []string{"README.md", "../scorecards/README.md"} {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range offeredFacts() {
			if !strings.Contains(string(b), "`facts."+f.Name+"`") {
				t.Errorf("%s has no `facts.%s`", file, f.Name)
			}
		}
	}
}

// An instance is read once, for itself and for its component.
func TestFactsShared(t *testing.T) {
	wd := newWorld(t)
	wd.asPlugin = true
	for _, ref := range []string{"component:default/receipts", "instance:default/receipts-prod", "instance:default/receipts-dev"} {
		wd.factsOf(t, ref)
	}
	if n := len(wd.asked); n != 8 { // two tools, about the component and three instances
		t.Errorf("asked %d times: %q", n, wd.asked)
	}
}
