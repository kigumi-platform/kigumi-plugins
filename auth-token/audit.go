package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/audit"
)

// What the plugin records in core's audit trail: its own types, named after
// it (audit.types), and cli-login.v1's and token-exchange.v1's, which their
// contracts declare. A token is recorded made before it is handed over: when
// the trail cannot take that, the token ends and the request is answered
// 503. A token ending is recorded without waiting, never held up.

// The plugin's own audit types, after its name.
func (s *server) typeCreate() string { return s.name + ".token.create" }
func (s *server) typeEnd() string    { return s.name + ".token.end" }
func (s *server) typeRename() string { return s.name + ".token.rename" }
func (s *server) typeLookup() string { return s.name + ".token.lookup" }
func (s *server) typeAnswer() string { return s.name + ".login.answer" }

// Contract types.
const (
	typeCLIIssue  = "cli-login.token.issue"
	typeCLIRevoke = "cli-login.token.revoke"
	typeExchange  = "token-exchange.token.exchange"
)

// auditTypes are the manifest's audit.types.
func (s *server) auditTypes() []map[string]any {
	str := func(d string) map[string]any { return map[string]any{"type": "string", "description": d} }
	list := func(d string) map[string]any {
		return map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": d}
	}
	schema := func(props map[string]any) map[string]any {
		return map[string]any{"type": "object", "additionalProperties": false, "properties": props}
	}
	owner := str("Whom the token acts as: a user or a service account.")
	return []map[string]any{
		{"type": s.typeCreate(), "class": "account_change", "severity": "medium", "activity": "create", "resource": "token",
			"description": "An API token was made on the API tokens pages, for its maker or a service account.",
			"schema": schema(map[string]any{
				"owner":         owner,
				"scopes":        list("The scopes it holds."),
				"permissions":   list("The permissions it is narrowed to; none for all its owner's."),
				"expiresInDays": map[string]any{"type": "integer", "description": "How many days it lasts."},
			})},
		{"type": s.typeEnd(), "class": "account_change", "severity": "medium", "activity": "delete", "resource": "token",
			"description": "An API token ended before it expired: revoked, reported leaked, unused, its account gone, replaced or signed out.",
			"when":        "When someone revokes a token or reports it leaked, and when the plugin ends one unused, of a removed account, or replaced by signing the same tool in again.",
			"schema": schema(map[string]any{
				"owner":      owner,
				"reason":     map[string]any{"type": "string", "enum": []string{endRevoked, endLeaked, endUnused, endRemoved, endReplaced, endSignedOut}, "description": "Why it ended."},
				"replacedBy": str("The id of the token that replaced it."),
			})},
		{"type": s.typeRename(), "class": "account_change", "severity": "low", "activity": "update", "resource": "token",
			"description": "An API token was renamed.",
			"schema":      schema(map[string]any{"owner": owner}),
			"changes":     map[string]any{"name": map[string]any{"description": "The token's name, \"\" for none."}}},
		{"type": s.typeLookup(), "class": "api_activity", "severity": "medium", "activity": "read", "resource": "token",
			"description": "Someone looked up which token a token value is, such as one found leaked.",
			"schema":      schema(map[string]any{"owner": owner})},
		{"type": s.typeAnswer(), "class": "authentication", "severity": "medium", "activity": "logon", "resource": "login",
			"description": "A person approved or denied a command-line tool's sign-in as them.",
			"schema": schema(map[string]any{
				"answer": map[string]any{"type": "string", "enum": []string{"approved", "denied"}, "description": "What they answered."},
				"flow":   str("loopback or device."),
				"client": str("The tool and host that asked, such as kigumi on laptop-7."),
			})},
	}
}

// tokenResource is the token rec as an event's resource.
func tokenResource(id string) *audit.Resource { return &audit.Resource{Type: "token", ID: id} }

// recordIssued records evs of rec, a token just made, before it is handed
// over. When the trail cannot take them it ends the token, answers 503 and
// reports false: no credential leaves unrecorded.
func (s *server) recordIssued(w http.ResponseWriter, r *http.Request, rec *record, evs ...audit.Event) bool {
	err := s.audit.Record(r.Context(), r, evs...)
	if err == nil {
		return true
	}
	if _, endErr := s.store.endTokens(context.WithoutCancel(r.Context()), selection{ids: []string{rec.ID}}, endRevoked, ""); endErr != nil {
		slog.ErrorContext(r.Context(), "cannot end a token the audit trail did not record", "token", rec.ID, "err", endErr)
	}
	slog.ErrorContext(r.Context(), "token not handed over: the audit trail did not record it", "audit", true, "token", rec.ID, "owner", rec.Owner.Sub, "err", err)
	if errors.Is(err, audit.ErrUnavailable) {
		writeError(w, http.StatusServiceUnavailable, "audit_unavailable", "the audit trail cannot record the token now, so it was not made; try again shortly")
	} else {
		writeError(w, http.StatusInternalServerError, "internal", "cannot record the token; it was not made")
	}
	return false
}

// reportEnded reports tokens that ended for reason; r is the request that
// ended them, nil for the plugin's own sweeps.
func (s *server) reportEnded(r *http.Request, gone []record, reason, replacedBy string) {
	if len(gone) == 0 {
		return
	}
	evs := make([]audit.Event, len(gone))
	for i, rec := range gone {
		data := map[string]any{"owner": rec.Owner.Sub, "reason": reason}
		if replacedBy != "" {
			data["replacedBy"] = replacedBy
		}
		evs[i] = audit.Event{Type: s.typeEnd(), Outcome: audit.Success, Resource: tokenResource(rec.ID), Data: data}
	}
	s.report(r, evs...)
}

// report queues evs; r is the request acted on, nil for the plugin's own
// work.
func (s *server) report(r *http.Request, evs ...audit.Event) {
	if r == nil {
		s.audit.Report(context.Background(), nil, evs...)
		return
	}
	s.audit.Report(r.Context(), r, evs...)
}

// reportDenied reports that the caller was refused typ.
func (s *server) reportDenied(r *http.Request, typ, reason string, res *audit.Resource) {
	s.report(r, audit.Event{Type: typ, Outcome: audit.Denied, Reason: reason, Resource: res})
}

// clientName is a tool as an event names it.
func clientName(t loginClient) string {
	if t.Host == "" {
		return t.Name
	}
	return t.Name + " on " + t.Host
}

// reasonOf makes a refusal's result an event's reason.
func reasonOf(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_':
			return r
		case r >= 'A' && r <= 'Z':
			return r + 'a' - 'A'
		}
		return '_'
	}, s)
}

// exchangeActor is the CI job a token exchange was asked for, as the
// account it asked to act as.
func exchangeActor(account string, sub subject) *audit.Actor {
	a := &audit.Actor{Type: "anonymous", Credential: &audit.Credential{Type: "federation"}}
	if isAccount(account) {
		a.Type, a.Sub = "serviceaccount", account
	}
	if sub.issuer.Issuer != "" {
		f := &audit.Federation{Issuer: sub.issuer.Issuer}
		f.Subject, _ = sub.claims["sub"].(string)
		f.JTI, _ = sub.claims["jti"].(string)
		if f.Subject != "" {
			a.Federation = f
		}
	}
	return a
}
