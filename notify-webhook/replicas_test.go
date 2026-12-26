package main

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog/observed"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store/storetest"
)

// replicas are n rigs on one PostgreSQL schema.
func replicas(t *testing.T, n int) []*rig {
	t.Helper()
	e := &storetest.Env{}
	e.Opts.URL, e.Opts.Migrations = storetest.Schema(t), migrations
	var gs []*rig
	for range n {
		gs = append(gs, newRigOn(t, t.TempDir(), e.Open(t)))
	}
	return gs
}

// TestReplicasRateLimit: an outgoing webhook's budget is one for all
// replicas, and a changed limit applies at once.
func TestReplicasRateLimit(t *testing.T) {
	gs := replicas(t, 2)
	for _, g := range gs {
		g.configure(g.config(`,"sendsPerMinute":2`))
	}
	for i, want := range []int{202, 202, 429, 429} {
		if rec := gs[i%2].deliver(fmt.Sprint("d", i), "default/ops"); rec.Code != want {
			t.Errorf("%d: %d %s", i, rec.Code, rec.Body)
		}
	}
	if rec := gs[1].deliver("other", "default/hidden"); rec.Code != http.StatusAccepted {
		t.Errorf("another webhook: %d", rec.Code)
	}
	for _, g := range gs {
		g.configure(g.config(`,"sendsPerMinute":60`))
		g.now = g.now.Add(time.Second)
	}
	if rec := gs[0].deliver("d9", "default/ops"); rec.Code != http.StatusAccepted {
		t.Errorf("with a higher limit: %d", rec.Code)
	}
}

// TestReplicasStatus: a replica that sent nothing, or sent before another
// did, reports how the last delivery went all the same.
func TestReplicasStatus(t *testing.T) {
	gs := replicas(t, 2)
	gs[0].statuses(0)
	gs[1].statuses(0)
	if rec := gs[0].deliver("s1", "default/ops"); rec.Code != http.StatusAccepted {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	gs[1].hooks[0] = hook("ops", "group:default/dev", map[string]any{"url": gs[1].hook.srv.URL + "/gone"})
	gs[1].s.hooks.Invalidate()
	if rec := gs[1].deliver("s2", "default/ops"); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	for i, g := range gs {
		wait := g.statuses(1)
		if err := observed.Read(t.Context(), g.s.db, g.s.status); err != nil {
			t.Fatal(err)
		}
		if c := wait()[webhookKind+"/default/ops Delivering"]; c.Reason != "Rejected" {
			t.Errorf("replica %d reports %+v", i, c)
		}
	}

	// Removed, its condition goes with it.
	gs[0].hooks = gs[0].hooks[1:]
	gs[0].s.hooks.Invalidate()
	gs[0].s.hooks.Load(t.Context())
	var n int
	if err := gs[1].s.db.Row(t.Context(), `SELECT count(*) FROM observed`, nil, &n); err != nil || n != 0 {
		t.Errorf("%d kept: %v", n, err)
	}
}
