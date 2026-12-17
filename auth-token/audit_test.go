package main

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi/spec/plugintest"
)

// eventsOf are the audit events the plugin reported about token id.
func eventsOf(id string) []plugintest.AuditEvent {
	return slices.DeleteFunc(contracts.AuditEvents(), func(e plugintest.AuditEvent) bool { return e.Resource["id"] != id })
}

// A token's life is in the audit trail: made, renamed and revoked, each
// as the person whose request it was.
func TestAuditTokenLifecycle(t *testing.T) {
	g := newRig(t)
	_, id := g.create(alice, `{"name":"ci","scopes":["*:read"]}`)
	if rec := g.do("PATCH", "/api/tokens/tokens/"+id, `{"name":"ci-2"}`, &alice, nil); rec.Code != http.StatusOK {
		t.Fatalf("rename: %d %s", rec.Code, rec.Body)
	}
	if rec := g.do("DELETE", "/api/tokens/tokens/"+id+"?reason=leaked", "", &alice, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("revoke: %d %s", rec.Code, rec.Body)
	}
	g.flushAudit()
	var got []string
	for _, e := range eventsOf(id) {
		if e.Identity == "" {
			t.Errorf("%s: no identity, so core would record the plugin as the actor", e.Type)
		}
		got = append(got, e.Type+" "+e.Outcome+" "+asString(e.Data["owner"])+" "+asString(e.Data["reason"]))
		if e.Type == "auth-token.token.rename" {
			if len(e.Changes) != 1 || e.Changes[0].Field != "name" || e.Changes[0].From != "ci" || e.Changes[0].To != "ci-2" ||
				e.Resource["owner"] != "user:default/alice" {
				t.Errorf("rename: changes %+v, resource %v", e.Changes, e.Resource)
			}
		}
	}
	want := []string{
		"auth-token.token.create success user:default/alice ",
		"auth-token.token.rename success user:default/alice ",
		"auth-token.token.end success user:default/alice leaked",
	}
	if !slices.Equal(got, want) {
		t.Errorf("events\n %v\nwant\n %v", got, want)
	}
}

// A token the audit trail cannot record is not handed over: the request is
// answered 503 and the token never works.
func TestAuditRefusesUnrecordedToken(t *testing.T) {
	g := newRig(t)
	contracts.AuditStatus(http.StatusServiceUnavailable)
	rec := g.do("POST", "/api/tokens/tokens", `{"name":"x"}`, &alice, nil)
	contracts.AuditStatus(http.StatusOK)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "audit_unavailable") || strings.Contains(rec.Body.String(), tokenPrefix) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	list := g.do("GET", "/api/tokens/tokens", "", &alice, nil)
	if strings.Contains(list.Body.String(), `"status":"active"`) {
		t.Errorf("a token left in force: %s", list.Body)
	}
}

// A person without the permission to make tokens is recorded denied.
func TestAuditDenied(t *testing.T) {
	g := newRig(t)
	g.core.perms = map[string]bool{}
	before := len(contracts.AuditEvents())
	if rec := g.do("POST", "/api/tokens/tokens", `{}`, &bob, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	g.flushAudit()
	evs := contracts.AuditEvents()[before:]
	if len(evs) != 1 || evs[0].Type != "auth-token.token.create" || evs[0].Outcome != "denied" || evs[0].Reason != "forbidden" {
		t.Errorf("%+v", evs)
	}
}

func asString(v any) string { s, _ := v.(string); return s }

// A tool polling for its sign-in is not recorded; a wrong verifier is, as
// a denial by someone unknown.
func TestAuditCLIPolling(t *testing.T) {
	g := newRig(t)
	p := newPKCE("poll")
	st := g.start(startBody(flowLoopback, p, "laptop-7", `"scopes":["*:read"]`), "192.0.2.7")
	before := len(contracts.AuditEvents())
	for range 3 {
		g.now = g.now.Add(6 * time.Second)
		if code, e, _ := g.tokenFor(st.LoginID, p, ""); code != 400 || e != "authorization_pending" {
			t.Fatalf("%d %s", code, e)
		}
	}
	if code, e, _ := g.tokenFor(st.LoginID, newPKCE("wrong"), ""); code != 400 || e != "invalid_grant" {
		t.Fatalf("%d %s", code, e)
	}
	g.flushAudit()
	evs := contracts.AuditEvents()[before:]
	if len(evs) != 1 || evs[0].Type != "cli-login.token.issue" || evs[0].Outcome != "denied" || evs[0].Reason != "invalid_grant" || evs[0].Actor["type"] != "anonymous" {
		t.Errorf("%+v", evs)
	}
}
