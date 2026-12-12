package main

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
)

// statusCatalog stands in for the catalog's entity-status.v1: the Ready
// condition of each entity, gone when cleared.
type statusCatalog struct {
	mu  sync.Mutex
	got map[string]catalog.Condition
	n   int // reports
}

func newStatusCatalog(t *testing.T, s *server) *statusCatalog {
	sc := &statusCatalog{got: map[string]catalog.Condition{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ref := strings.TrimPrefix(r.URL.Path, "/_kigumi/cap/entity-status.v1/entities/")
		var in struct{ Conditions []catalog.Condition }
		json.NewDecoder(r.Body).Decode(&in)
		sc.mu.Lock()
		sc.n++
		delete(sc.got, ref)
		if r.Method == http.MethodPut {
			if len(in.Conditions) != 1 || in.Conditions[0].Type != catalog.ConditionReady {
				t.Errorf("%s: %+v, want Ready alone", ref, in.Conditions)
			}
			sc.got[ref] = in.Conditions[0]
		}
		sc.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	s.status = catalog.NewStatusReporter(srv.URL, "tok", catalog.WithStatusResend(0))
	go s.status.Run(ctx)
	return sc
}

// after waits until n reports have come, and answers the conditions.
func (sc *statusCatalog) after(t *testing.T, n int) map[string]catalog.Condition {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		sc.mu.Lock()
		if sc.n >= n {
			defer sc.mu.Unlock()
			return maps.Clone(sc.got)
		}
		sc.mu.Unlock()
		if time.Now().After(deadline) {
			t.Fatalf("%d reports, want %d", sc.n, n)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestReadyStatus(t *testing.T) {
	f := newFakeCatalog(t)
	s := &server{}
	sc := newStatusCatalog(t, s)
	l := catLoader(f, []string{"ns"})
	l.onBuilt = s.reportBuilt
	const good, bad, worse, gone = "role.rbac.kigumi/ns/good", "role.rbac.kigumi/ns/bad", "role.rbac.kigumi/ns/worse", "role.rbac.kigumi/ns/gone"

	f.set(roleEnt("ns", "good"), roleEnt("ns", "gone"))
	l.Reload(context.Background())
	got := sc.after(t, 2)
	if c := got[good]; c.Status+" "+c.Reason != "True InForce" || got[gone].Reason != "InForce" {
		t.Fatalf("%+v", got)
	}

	// One invalid document holds every other back.
	f.set(roleEnt("ns", "good"), roleEnt("ns", "gone"), ent("Role", "ns", "bad", map[string]any{"permissions": []string{"NOPE"}}),
		ent("Role", "ns", "worse", map[string]any{"permissions": []string{"NOPE", "ALSO"}}))
	l.Reload(context.Background())
	got = sc.after(t, 6)
	if c := got[bad]; c.Status+" "+c.Reason+" "+c.Severity != "False Invalid " || strings.Contains(c.Message, "more problems") {
		t.Errorf("bad: %+v", c)
	}
	if c := got[worse]; c.Reason != "Invalid" || !strings.Contains(c.Message, "(and 1 more problems)") {
		t.Errorf("worse: %+v", c)
	}
	if c := got[good]; c.Status+" "+c.Reason+" "+c.Severity != "False Held Warning" || !strings.Contains(c.Message, "2 other policy documents have problems") {
		t.Errorf("good: %+v", c)
	}

	// Fixed, and two no longer read: in force, and forgotten. Four
	// reports: good and bad, and gone and worse cleared, in any order.
	f.set(roleEnt("ns", "good"), roleEnt("ns", "bad"))
	l.Reload(context.Background())
	got = sc.after(t, 10)
	if got[good].Reason != "InForce" || got[bad].Reason != "InForce" {
		t.Errorf("%+v", got)
	}
	for _, ref := range []string{gone, worse} {
		if _, ok := got[ref]; ok {
			t.Errorf("%s still reported: %+v", ref, got[ref])
		}
	}
}
