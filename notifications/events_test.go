package main

import (
	"context"
	"testing"
	"time"
)

// published waits for core to have n events and answers them as
// "<type> <subject> <to>".
func (g *rig) published(n int) []string {
	g.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		g.core.mu.Lock()
		evs := append([]map[string]any(nil), g.core.events...)
		g.core.mu.Unlock()
		if len(evs) >= n || time.Now().After(deadline) {
			var out []string
			for _, e := range evs {
				to, _ := e["to"].([]any)
				var tos string
				for _, t := range to {
					tos += t.(string)
				}
				out = append(out, e["type"].(string)+" "+e["subject"].(string)+" "+tos)
			}
			return out
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Each change to an inbox, saved, publishes notifications.inbox.changed.v1
// about its user, to them alone, with nothing of the notification in it.
func TestInboxChangedEvents(t *testing.T) {
	g := newRig(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go g.s.events.Run(ctx)
	const changed = "notifications.inbox.changed.v1 user:default/alice user:default/alice"
	if rec := g.send("auth-token", expiring); rec.Code != 202 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if got := g.published(1); len(got) != 1 || got[0] != changed {
		t.Fatalf("send: %q", got)
	}
	g.do("POST", "/api/notifications/notifications/read", `{"all":true}`, &alice, nil)
	if got := g.published(2); len(got) != 2 || got[1] != changed {
		t.Fatalf("read: %q", got)
	}
	if err := g.s.store.expire(t.Context(), g.now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := g.published(3); len(got) != 3 || got[2] != changed {
		t.Fatalf("expire: %q", got)
	}
	g.core.mu.Lock()
	for _, e := range g.core.events {
		if _, ok := e["data"]; ok {
			t.Errorf("an event with data: %v", e)
		}
	}
	g.core.mu.Unlock()
}

// The manifest declares the type, browser-visible, as core requires to
// take it.
func TestManifestDeclaresInboxChanged(t *testing.T) {
	g := newRig(t)
	ev := g.s.manifest()["events"].(map[string]any)["publishes"].([]map[string]any)
	if len(ev) != 1 || ev[0]["type"] != g.s.inboxChanged() || ev[0]["visibility"] != "browser" {
		t.Errorf("%v", ev)
	}
}
