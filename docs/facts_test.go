package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/facts"
)

func TestFacts(t *testing.T) {
	wd := newWorld(t)
	ask := func() string {
		t.Helper()
		r := httptest.NewRequest("POST", "/_kigumi/cap/fact-source.v1/facts/query", strings.NewReader(`{"entities": ["component:default/receipts", "component:default/billing"], "facts": ["docs.count", "docs.pages", "docs.brokenLinks"]}`))
		r.Header.Set("Authorization", "Bearer "+testToken)
		rec := httptest.NewRecorder()
		contracts.Handler(wd.s).ServeHTTP(rec, r)
		var ans facts.Answer
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &ans) != nil {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		var out []string
		for _, it := range ans.Items {
			s := strings.TrimPrefix(it.Entity, "component:default/")
			for _, f := range it.Facts {
				b, _ := json.Marshal(f.Value)
				s += " " + string(b)
			}
			out = append(out, s)
		}
		for _, f := range ans.Failures {
			out = append(out, f.Message)
		}
		return strings.Join(out, ", ")
	}
	is := func(what, want string) {
		t.Helper()
		if got := ask(); got != want {
			t.Errorf("%s: %q, want %q", what, got, want)
		}
	}
	sweep := func() {
		t.Helper()
		if _, err := wd.s.sweep(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	list := httptest.NewRequest("GET", "/_kigumi/cap/fact-source.v1/facts", nil)
	list.Header.Set("Authorization", "Bearer "+testToken)
	offered := httptest.NewRecorder()
	contracts.Handler(wd.s).ServeHTTP(offered, list)
	if offered.Code != 200 || strings.Count(offered.Body.String(), `"name"`) != 3 {
		t.Errorf("%d %s", offered.Code, offered.Body)
	}
	is("at the start", "The docs haven't all been read yet., The docs haven't all been read yet.")
	wd.incomplete = true
	sweep()
	is("while the catalog is loading", "The docs haven't all been read yet., The docs haven't all been read yet.")
	wd.incomplete = false
	sweep()
	is("read", "receipts 3 3 0, billing 0 0 0")

	told := publishing(t, wd.s)
	sweep()
	wd.mu.Lock()
	wd.files["fs:handbook/secret"]["README.md"] = "# Secret\n\n[gone](missing.md)\n"
	wd.rev["fs:handbook/secret"] = "2"
	wd.mu.Unlock()
	sweep()
	is("with a broken link", "receipts 3 3 1, billing 0 0 0")
	wd.mu.Lock()
	delete(wd.files, "fs:handbook/secret")
	wd.mu.Unlock()
	sweep()
	is("with a doc that can't be read", "receipts 3, billing 0 0 0, Some of its docs can't be read.")
	if got := told(); !slices.Equal(got, []string{"component:default/receipts", "component:default/receipts"}) {
		t.Errorf("told of %q", got)
	}
}

// publishing gives s a publisher, and answers the subjects of the changed
// facts it was given once it is done.
func publishing(t *testing.T, s *server) func() []string {
	t.Helper()
	var mu sync.Mutex
	var subjects []string
	core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Events []events.Event `json:"events"`
		}
		json.NewDecoder(r.Body).Decode(&in)
		mu.Lock()
		defer mu.Unlock()
		for _, e := range in.Events {
			if e.Type == facts.Changed {
				subjects = append(subjects, e.Subject)
			}
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	t.Cleanup(core.Close)
	s.events = events.NewPublisher(core.URL, testToken)
	return func() []string {
		ctx, stop := context.WithCancel(t.Context())
		stop()
		s.events.Run(ctx) // sends what it has, and ends
		mu.Lock()
		defer mu.Unlock()
		return subjects
	}
}

// Each fact is in the plugin's docs, and in those of scorecards.
func TestFactsDocumented(t *testing.T) {
	for _, file := range []string{"README.md", "../scorecards/README.md"} {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range newWorld(t).s.offeredFacts() {
			if !strings.Contains(string(b), "`facts."+f.Name+"`") {
				t.Errorf("%s has no `facts.%s`", file, f.Name)
			}
		}
	}
}
