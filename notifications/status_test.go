package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
)

// statusOf waits until the fake catalog has n entities' statuses, then
// answers them by "kind/namespace/name type" as "<status> <reason>".
func (g *rig) statusOf(n int) map[string]string {
	g.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		g.core.mu.Lock()
		if len(g.core.statuses) >= n || time.Now().After(deadline) {
			out := map[string]string{}
			for ref, cs := range g.core.statuses {
				for typ, c := range cs {
					out[ref+" "+typ] = strings.TrimSpace(c.Status + " " + c.Reason + " " + c.Severity)
					if strings.Contains(c.Message, "Holding back") {
						out[ref+" "+typ+" message"] = c.Message
					}
				}
			}
			g.core.mu.Unlock()
			return out
		}
		g.core.mu.Unlock()
		time.Sleep(time.Millisecond)
	}
}

func TestPolicyStatus(t *testing.T) {
	g := muteRig(t)
	g.policy("dev", `{"group":"group:default/dev","routes":[{"to":"email"},{"to":"webhook/chat","mutedDuring":["on"]}],
		"mute":[{"during":["off"],"comment":"weekends"}]}`)
	g.policy("dev-again", `{"group":"group:default/dev","routes":[{"to":"email"}]}`)
	g.policy("broken-route", `{"group":"group:default/ops","routes":[{"to":"webhook/nope"}]}`)
	g.policy("broken-schedule", `{"group":"group:default/sre","routes":[{"to":"email"}],"mute":[{"during":["broken"],"comment":"x"}]}`)
	g.policy("muted", `{"group":"group:default/infra","routes":[{"to":"email"}],"mute":[{"during":["on"],"comment":"now"}]}`)
	g.policy("invalid", `{"group":"group:default/qa","routes":[{"to":"email","minSeverity":"loud"}]}`)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	g.s.status = catalog.NewStatusReporter(g.core.srv.URL, testToken, catalog.WithStatusResend(0))
	go g.s.status.Run(ctx)
	if err := g.s.reportStatus(ctx); err != nil {
		t.Fatal(err)
	}
	got := g.statusOf(8) // 6 policies, schedules on and off
	const k = "notificationpolicy.notify.kigumi/default/"
	for key, want := range map[string]string{
		k + "dev Ready":                  "True InEffect",
		k + "muted Muting":               "True WindowOpen",
		k + "dev Muting":                 "True WindowOpen",
		k + "dev-again Ready":            "False Ignored Error",
		k + "broken-route Ready":         "False RouteBroken Error",
		k + "broken-route Muting":        "False Idle Info",
		k + "broken-schedule Ready":      "False ScheduleProblem Warning",
		k + "invalid Ready":              "False Invalid",
		k + "invalid Muting":             "",
		"schedule/default/on Active":     "True InWindow",
		"schedule/default/off Active":    "False OutOfWindow Info",
		"schedule/default/broken Active": "",
	} {
		if got[key] != want {
			t.Errorf("%s = %q, want %q", key, got[key], want)
		}
	}
	if m := got[k+"dev Muting message"]; m != "Holding back now: the route to webhook/chat (muted during on)" {
		t.Errorf("message %q", m)
	}

	// The clock moves the window: reported again, no longer muting.
	g.now = g.now.Add(2 * time.Hour)
	g.s.reportStatus(ctx)
	deadline := time.Now().Add(5 * time.Second)
	for g.statusOf(8)[k+"dev Muting"] != "False Idle Info" && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := g.statusOf(8); got[k+"dev Muting"] != "False Idle Info" || got["schedule/default/on Active"] != "False OutOfWindow Info" {
		t.Errorf("after the window: %v", got)
	}

	// While the catalog has not read every source, it tries again soon.
	g.core.mu.Lock()
	g.core.incomplete = map[string]bool{policyKind: true}
	g.core.mu.Unlock()
	if err := g.s.reportStatus(ctx); !errors.Is(err, errIncomplete) {
		t.Errorf("incomplete: %v", err)
	}

	// A policy that becomes invalid no longer says whether it mutes.
	g.core.mu.Lock()
	g.core.incomplete = nil
	g.core.mu.Unlock()
	g.policy("dev-again", `{"group":"group:default/dev","routes":[{"to":"email","minSeverity":"loud"}]}`)
	g.s.reportStatus(ctx)
	deadline = time.Now().Add(5 * time.Second)
	for g.statusOf(8)[k+"dev-again Ready"] != "False Invalid" && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := g.statusOf(8); got[k+"dev-again Ready"] != "False Invalid" || got[k+"dev-again Muting"] != "" {
		t.Errorf("invalid after valid: %v", got)
	}
}
