package main

import (
	"strings"
	"testing"
	"time"
)

const factQuery = `{"entities": ["component:default/good", "component:default/bad", "component:default/gone"], "facts": ["catalog.errors", "catalog.warnings"]}`

// The catalog offers how many problems an entity has, but only once every
// validator has answered: a problem that is missing is no pass.
func TestFacts(t *testing.T) {
	s, _ := newTestServer(t)
	c := coreOf(s)
	c.setValidator("lifecycles", &testValidator{kinds: []string{"component"}, check: lifecycleRule})
	root := t.TempDir()
	writeFile(t, root, "all.yaml", validated2)
	configure(t, s, root, "")
	ask := func() string {
		rec := call(s, "POST", "/_kigumi/cap/fact-source.v1/facts/query", factQuery, testToken)
		if rec.Code != 200 {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		return rec.Body.String()
	}
	// The first round after a load, which goes on by itself.
	for deadline := time.Now().Add(10 * time.Second); s.validated.Load() == nil || !s.validated.Load().all; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the validators were not asked")
		}
	}
	got := ask()
	for _, want := range []string{
		`{"entity":"component:default/good","facts":[{"name":"catalog.errors","value":0,"observedAt":"`,
		`{"entity":"component:default/bad","facts":[{"name":"catalog.errors","value":1,"observedAt":"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("no %s in %s", want, got)
		}
	}
	if strings.Contains(got, "gone") || strings.Count(got, `"catalog.warnings","value":1`) != 1 {
		t.Errorf("%s", got)
	}
	// One that doesn't answer leaves its problems out, so nothing is known.
	s.keepValidated(s.index(), nil, false)
	if got := ask(); strings.Contains(got, "observedAt") || !strings.Contains(got, "haven't all answered") {
		t.Errorf("with a validator away: %s", got)
	}
	s.validated.Store(nil)
	if got := ask(); strings.Contains(got, "observedAt") {
		t.Errorf("before the validators: %s", got)
	}
	if rec := call(s, "GET", "/_kigumi/cap/fact-source.v1/facts", "", testToken); rec.Code != 200 || strings.Contains(rec.Body.String(), `"user"`) || !strings.Contains(rec.Body.String(), `"component"`) {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}
