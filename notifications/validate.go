package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// entity-validator.v1: the catalog asks what is wrong with
// NotificationPolicy entities, and gets what the hub would ignore or route
// differently than written, so a team learns of it in review rather than
// from a page that never came.

const (
	validatorCapability = "entity-validator.v1"
	validatePath        = "/_kigumi/cap/" + validatorCapability
	maxValidateBody     = 32 << 20
)

type validationProblem struct {
	Severity string `json:"severity"`
	Message  string `json:"message"`
	Field    string `json:"field,omitempty"`
}

func (s *server) handleValidatedKinds(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"items": []string{policyKind}})
}

func (s *server) handleValidate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Mode     string         `json:"mode"`
		Entities []policyEntity `json:"entities"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxValidateBody)).Decode(&in); err != nil || (in.Mode != "load" && in.Mode != "check") {
		writeError(w, http.StatusBadRequest, "bad_request", `want {"mode": "load" or "check", "entities": [...]}`)
		return
	}
	chs := s.channels.all(r.Context())
	_, email := byAddress(chs, "email")
	items := []map[string]any{}
	for i := range in.Entities {
		e := &in.Entities[i]
		ref := policyKind + ":" + e.Metadata.Namespace + "/" + e.Metadata.Name
		var ps []validationProblem
		p, err := readPolicy(e)
		if err != nil {
			field, msg := splitProblem(err.Error())
			ps = append(ps, validationProblem{Severity: "error", Field: field, Message: msg + "; the group has the defaults until it is fixed"})
		} else {
			ps = s.validatePolicy(r.Context(), p, chs, email, in.Mode == "check")
		}
		if len(ps) > 0 {
			items = append(items, map[string]any{"ref": ref, "problems": ps})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// validatePolicy answers what the hub would do otherwise than p says: a
// second policy for its group, which is ignored, routes that cannot send,
// and schedules its mutes and routes name that cannot be used. A
// destination or schedule the hub does not know may come with the same
// change, so in a check it is a warning.
func (s *server) validatePolicy(ctx context.Context, p *policy, chs []channel, email, check bool) []validationProblem {
	var out []validationProblem
	if first := s.policies.of(ctx, p.Group); first != nil && first.Ref != p.Ref {
		out = append(out, validationProblem{Severity: "error", Field: "spec.group",
			Message: fmt.Sprintf("%s has a notification policy already, %s; only one applies, so this one is ignored", p.Group, first.Ref)})
	}
	for _, rp := range p.routeProblems(chs, email) {
		sev := "error"
		if check && errors.Is(rp.err, errNoDestination) {
			sev = "warning"
		}
		out = append(out, validationProblem{Severity: sev, Field: fmt.Sprintf("spec.routes[%d].to", rp.index), Message: rp.err.Error() + ", so nothing is sent this way"})
	}
	for _, sp := range p.scheduleProblems(s.schedules.lookup(ctx)) {
		sev := "error"
		if check && errors.Is(sp.err, errNoSchedule) {
			sev = "warning"
		}
		out = append(out, validationProblem{Severity: sev, Field: sp.field, Message: sp.message()})
	}
	return out
}

// splitProblem splits an error of readPolicy, "spec.mute[0].match: what",
// into its path and what; one without a path is all message.
func splitProblem(s string) (path, msg string) {
	if p, m, ok := strings.Cut(s, ": "); ok && strings.HasPrefix(p, "spec.") && !strings.ContainsAny(p, " ") {
		return p, m
	}
	return "", s
}
