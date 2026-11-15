package main

import (
	"encoding/json"
	"maps"
	"net/http"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
)

// incomplete makes the catalog answer kinds (policies and schedules when
// none) as one that has not read every source, when on, else as one that
// has, and makes the hub ask it again.
func (g *rig) incomplete(on bool, kinds ...string) {
	if len(kinds) == 0 {
		kinds = []string{policyKind, scheduleKind}
	}
	g.core.mu.Lock()
	if g.core.incomplete == nil {
		g.core.incomplete = map[string]bool{}
	}
	for _, k := range kinds {
		g.core.incomplete[k] = on
	}
	g.core.mu.Unlock()
	g.s.policies.Forget()
	g.s.schedules.Forget()
}

// TestSendWaitsForCompleteCatalog checks that, until the catalog has read
// every source, a send is answered 503 to be tried again, so no group is
// routed by the defaults or past a mute only because its policy or
// schedule is in a source not read yet; and that after catalogWait the hub
// routes with what it has.
func TestSendWaitsForCompleteCatalog(t *testing.T) {
	g := muteRig(t)
	g.policy("dev", `{"group":"group:default/dev","routes":[{"to":"email"}],"mute":[{"during":["on"],"comment":"quiet"}]}`)
	g.incomplete(true)
	const body = `{"to":["group:default/dev"],"topic":"token-expiring","title":"One","dedupeKey":"1"}`
	rec := g.send("auth-token", body)
	if rec.Code != http.StatusServiceUnavailable || errCode(t, rec) != "unavailable" || rec.Header().Get("Retry-After") != "5" {
		t.Fatalf("%d %q %s", rec.Code, rec.Header().Get("Retry-After"), rec.Body)
	}
	if ds := g.deliveries(""); len(ds) != 0 {
		t.Fatalf("delivered while the catalog was incomplete: %v", ds)
	}

	g.core.mu.Lock()
	g.core.incomplete = nil
	g.core.mu.Unlock()
	g.now = g.now.Add(catalog.DefaultRetry)
	if rec := g.send("auth-token", body); rec.Code != http.StatusAccepted {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if got, want := byTo(g, "One"), map[string]string{"email": "silenced notificationpolicy.notify.kigumi:default/dev mute[0]", "inbox": "silenced notificationpolicy.notify.kigumi:default/dev mute[0]"}; !maps.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}

	// A catalog that stays incomplete past catalogWait is routed with.
	g.incomplete(true)
	g.now = g.s.started.Add(catalogWait)
	if rec := g.send("auth-token", `{"to":["group:default/dev"],"topic":"token-expiring","title":"Two","dedupeKey":"2"}`); rec.Code != http.StatusAccepted {
		t.Fatalf("after catalogWait: %d %s", rec.Code, rec.Body)
	}
}

// TestEitherIncompleteWaits checks that sends wait, and the groups list is
// not complete, while either the policies or the schedules are incomplete.
func TestEitherIncompleteWaits(t *testing.T) {
	for _, kind := range []string{policyKind, scheduleKind} {
		g := muteRig(t)
		g.policy("dev", `{"group":"group:default/dev","routes":[{"to":"email"}]}`)
		g.incomplete(true, kind)
		if rec := g.send("auth-token", `{"to":["group:default/dev"],"topic":"token-expiring","title":"One"}`); rec.Code != http.StatusServiceUnavailable {
			t.Errorf("%s incomplete: send %d", kind, rec.Code)
		}
		var out struct {
			Complete bool `json:"complete"`
		}
		rec := g.do("GET", "/api/notifications/groups", "", &alice, nil)
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.Complete {
			t.Errorf("%s incomplete: groups %s", kind, rec.Body)
		}
	}
}

// TestCompleteAnswerOutlivesIncomplete checks that an incomplete answer,
// such as from a catalog just restarted, never replaces a complete one,
// and that before any complete answer the incomplete one is the best known.
func TestCompleteAnswerOutlivesIncomplete(t *testing.T) {
	g := muteRig(t)
	g.policy("dev", `{"group":"group:default/dev","routes":[{"to":"email"}]}`)
	if g.s.policies.of(t.Context(), "group:default/dev") == nil {
		t.Fatal("policy not read")
	}
	g.core.mu.Lock()
	g.core.incomplete, g.core.policies = map[string]bool{policyKind: true}, []map[string]any{}
	g.core.mu.Unlock()
	g.now = g.now.Add(policiesTTL)
	if g.s.policies.of(t.Context(), "group:default/dev") == nil {
		t.Fatal("an incomplete answer replaced a complete one")
	}
	if _, complete := g.s.policies.Load(t.Context()); !complete {
		t.Fatal("not complete while keeping a complete answer")
	}
	g.core.mu.Lock()
	g.core.incomplete = nil
	g.core.mu.Unlock()
	g.now = g.now.Add(catalog.DefaultRetry)
	if g.s.policies.of(t.Context(), "group:default/dev") != nil {
		t.Fatal("a complete answer did not replace the last one")
	}

	g.policy("dev", `{"group":"group:default/dev","routes":[{"to":"email"}]}`)
	g.incomplete(true)
	if g.s.policies.of(t.Context(), "group:default/dev") == nil {
		t.Fatal("the best known answer not used before a complete one")
	}
	if _, complete := g.s.policies.Load(t.Context()); complete {
		t.Fatal("complete from an incomplete answer")
	}
}

// TestUnknownSchedulesWhileIncomplete checks that the groups list says a
// route's or mute's schedule the catalog has not listed yet is unknown,
// not missing, and that the list is not complete.
func TestUnknownSchedulesWhileIncomplete(t *testing.T) {
	g := muteRig(t)
	g.policy("dev", `{"group":"group:default/dev","routes":[{"to":"email","activeDuring":["later"]},{"to":"webhook/chat","mutedDuring":["on"]},{"to":"webhook/pager","mutedDuring":["later"]}],
		"mute":[{"during":["later"],"comment":"a"},{"during":["on"],"comment":"b"}]}`)
	groups := func() (bool, *policy) {
		t.Helper()
		rec := g.do("GET", "/api/notifications/groups", "", &alice, nil)
		var out struct {
			Items    []groupItem `json:"items"`
			Complete bool        `json:"complete"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || len(out.Items) != 1 {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		return out.Complete, out.Items[0].Policy
	}
	g.incomplete(true)
	complete, p := groups()
	if complete || p.Routes[0].Now != nowUnknown || p.Routes[1].Now != routeMuted || p.Routes[2].Now != nowUnknown || p.Mute[0].Now != nowUnknown || p.Mute[1].Now != muteMuting || len(p.Problems) != 0 {
		t.Errorf("incomplete: complete %v, %+v", complete, p)
	}
	g.incomplete(false)
	complete, p = groups()
	if !complete || p.Routes[0].Now != routeSending || p.Routes[2].Now != routeSending || p.Mute[0].Now != muteIdle || len(p.Problems) != 3 {
		t.Errorf("complete: complete %v, %+v", complete, p)
	}
}

// TestNoCatalogNothingToWaitFor checks that without a catalog installed
// sends are not held back waiting for one.
func TestNoCatalogNothingToWaitFor(t *testing.T) {
	g := newRig(t)
	g.core.noCatalog = true
	if rec := g.send("auth-token", `{"to":["user:default/alice"],"topic":"token-expiring","title":"One"}`); rec.Code != http.StatusAccepted {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

// TestSendWaitsForChannels checks that sends wait while a channel is still
// starting or has not listed every destination, and that a channel's
// incomplete answer takes no destination away from a complete one.
func TestSendWaitsForChannels(t *testing.T) {
	for _, tt := range []struct {
		name string
		set  func(*fakeChannel, bool)
	}{
		{"starting", func(c *fakeChannel, on bool) { c.starting = on }},
		{"incomplete", func(c *fakeChannel, on bool) { c.incomplete = on }},
	} {
		g := muteRig(t)
		g.policy("dev", `{"group":"group:default/dev","routes":[{"to":"webhook/chat"}]}`)
		g.core.mu.Lock()
		tt.set(&g.core.channels[1], true)
		g.core.mu.Unlock()
		const body = `{"to":["group:default/dev"],"topic":"token-expiring","title":"One","dedupeKey":"1"}`
		if rec := g.send("auth-token", body); rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s: %d %s", tt.name, rec.Code, rec.Body)
		}
		g.core.mu.Lock()
		tt.set(&g.core.channels[1], false)
		g.core.mu.Unlock()
		g.now = g.now.Add(channelsRetry)
		if rec := g.send("auth-token", body); rec.Code != http.StatusAccepted {
			t.Fatalf("%s, then ready: %d %s", tt.name, rec.Code, rec.Body)
		}
		if got := byTo(g, "One"); got["webhook/chat"] != "pending" {
			t.Errorf("%s: %v", tt.name, got)
		}
	}

	g := muteRig(t)
	g.policy("dev", `{"group":"group:default/dev","routes":[{"to":"webhook/chat"}]}`)
	g.s.channels.all(t.Context())
	g.core.mu.Lock()
	g.core.channels[1].incomplete, g.core.channels[1].destinations = true, nil
	g.core.mu.Unlock()
	g.now = g.now.Add(channelsTTL)
	if rec := g.send("auth-token", `{"to":["group:default/dev"],"topic":"token-expiring","title":"Two"}`); rec.Code != http.StatusAccepted {
		t.Fatalf("after a complete answer: %d %s", rec.Code, rec.Body)
	}
	if got := byTo(g, "Two"); got["webhook/chat"] != "pending" {
		t.Errorf("an incomplete answer took a destination away: %v", got)
	}
}
