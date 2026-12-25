package main

import (
	"strings"
	"testing"
)

// A push heard while core is away is published after a restart, once.
func TestCoreAwayAndRestart(t *testing.T) {
	g := newRig(t)
	g.set(func() { g.coreDown = true })
	g.harbor("harbor-push.json", "harbor-secret")
	g.settle()
	g.set(func() { g.coreDown = false })
	g.start()
	g.waitEvents(1)
	if rec := g.harbor("harbor-push.json", "harbor-secret"); !strings.Contains(rec.Body.String(), `"duplicate":true`) {
		t.Errorf("sent again: %s", rec.Body)
	}
	g.settle()
	g.waitEvents(1)
}

// A push dropped, such as before its Repository was in the catalog, can be
// sent again from the registry.
func TestDroppedSentAgain(t *testing.T) {
	g := newRig(t)
	g.set(func() { g.archived = true })
	g.harbor("harbor-push.json", "harbor-secret")
	g.settle()
	g.waitEvents(0)
	g.set(func() { g.archived = false })
	g.harbor("harbor-push.json", "harbor-secret")
	g.waitEvents(1)
}
