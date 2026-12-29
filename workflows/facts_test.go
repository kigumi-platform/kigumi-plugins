package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/facts"
)

func TestFacts(t *testing.T) {
	engines := map[string]*fakeEngine{"dagu": {title: "Dagu"}, "argo": {title: "Argo"}}
	var none atomic.Bool
	core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Kigumi-Identity") != "" {
			t.Errorf("%s not called as the plugin", r.URL.Path)
		}
		switch p := r.URL.Path; {
		case p == "/_kigumi/providers/workflow.v1" && none.Load():
			w.Write([]byte(`{"items": []}`))
		case p == "/_kigumi/providers/workflow.v1":
			w.Write([]byte(`{"items": [{"name": "dagu", "title": "Dagu"}, {"name": "argo", "title": "Argo"}]}`))
		case p == "/_kigumi/cap/catalog.v1/entities/component/default/receipts":
			w.Write([]byte(serviceEntity))
		case strings.HasPrefix(p, "/_kigumi/cap/workflow.v1@"):
			name, rest, _ := strings.Cut(strings.TrimPrefix(p, "/_kigumi/cap/workflow.v1@"), "/")
			engines[name].serve(w, r, "/"+rest)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(core.Close)
	s := newServer(testToken, testDB(t, t.TempDir()))
	s.core = core.URL
	s.events = events.NewPublisher(core.URL, testToken)
	is := func(what, ref, want string) {
		t.Helper()
		r := httptest.NewRequest("POST", "/_kigumi/cap/fact-source.v1/facts/query", strings.NewReader(fmt.Sprintf(`{"entities": [%q], "facts": ["runs.lastStartedAt", "runs.lastSucceededAt", "runs.lastFailed"]}`, ref)))
		r.Header.Set("Authorization", "Bearer "+testToken)
		rec := httptest.NewRecorder()
		contracts.Handler(s).ServeHTTP(rec, r)
		var ans facts.Answer
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &ans) != nil {
			t.Fatalf("%s: %d %s", what, rec.Code, rec.Body)
		}
		var out []string
		for _, it := range ans.Items {
			for _, f := range it.Facts {
				b, _ := json.Marshal(f.Value)
				out = append(out, strings.TrimPrefix(f.Name, "runs.")+"="+strings.Trim(string(b), `"`))
			}
		}
		for _, f := range ans.Failures {
			out = append(out, f.Message)
		}
		if got := strings.Join(out, " "); got != want {
			t.Errorf("%s:\n got %s\nwant %s", what, got, want)
		}
	}
	with := func(status string, r map[string]any) map[string]any { r["status"] = status; return r }
	again := func() { s.factsChanged(events.Received{Subject: runsEntity}) }

	list := httptest.NewRequest("GET", "/_kigumi/cap/fact-source.v1/facts", nil)
	list.Header.Set("Authorization", "Bearer "+testToken)
	offered := httptest.NewRecorder()
	contracts.Handler(s).ServeHTTP(offered, list)
	if offered.Code != 200 || strings.Count(offered.Body.String(), `"name"`) != 3 {
		t.Errorf("%d %s", offered.Code, offered.Body)
	}
	is("no run", runsEntity, "lastStartedAt=null lastSucceededAt=null lastFailed=null")
	engines["dagu"].set(func(e *fakeEngine) {
		e.runs = []map[string]any{with("running", run("d3", 30)), with("failed", run("d2", 20)), run("d1", 10)}
	})
	engines["argo"].set(func(e *fakeEngine) { e.runs = []map[string]any{run("a1", 15)} })
	is("kept", runsEntity, "lastStartedAt=null lastSucceededAt=null lastFailed=null")
	again()
	is("runs of two engines", runsEntity, "lastStartedAt=2026-11-18T10:30:00Z lastSucceededAt=2026-11-18T10:15:00Z lastFailed=true")

	// The last that succeeded is further back than those looked at: this
	// engine doesn't filter, and the plugin asks for a page of one.
	engines["argo"].set(func(e *fakeEngine) { e.runs = nil })
	engines["dagu"].set(func(e *fakeEngine) {
		e.runs = nil
		for i := range factRuns + 2 {
			e.runs = append(e.runs, with("failed", run(fmt.Sprintf("d%d", i), 59-i)))
		}
	})
	again()
	is("an engine that doesn't filter", runsEntity, "lastStartedAt=2026-11-18T10:59:00Z lastFailed=true")

	engines["dagu"].set(func(e *fakeEngine) { e.runs, e.status = nil, 503 })
	again()
	is("an engine down", runsEntity, "Dagu isn't responding.")
	engines["dagu"].set(func(e *fakeEngine) { e.status = 403 })
	is("not granted", runsEntity, "The workflows plugin can't see its runs on Dagu.")
	engines["dagu"].set(func(e *fakeEngine) { e.status = 404 })
	is("an engine that lists no runs", runsEntity, "lastStartedAt=null lastSucceededAt=null lastFailed=null")
	is("no such entity", "component:default/gone", "The workflows plugin can't read it.")
	none.Store(true)
	again()
	is("no engine", runsEntity, "")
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
