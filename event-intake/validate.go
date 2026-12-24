package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/teamsecret"
)

// entity-validator.v1: the catalog asks what is wrong with IncomingWebhook
// entities, and gets what readHook and a request would refuse, so a team
// learns of it in review rather than from a tool's failed deliveries.

const (
	validatorCapability = "entity-validator.v1"
	maxValidateBody     = 32 << 20
)

type validationProblem struct {
	Severity string `json:"severity"`
	Message  string `json:"message"`
	Field    string `json:"field,omitempty"`
}

func (s *server) handleValidatedKinds(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"items": []string{hookKind}})
}

func (s *server) handleValidate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Mode     string            `json:"mode"`
		Entities []json.RawMessage `json:"entities"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxValidateBody)).Decode(&in); err != nil || (in.Mode != "load" && in.Mode != "check") {
		writeError(w, http.StatusBadRequest, "bad_request", `want {"mode": "load" or "check", "entities": [...]}`)
		return
	}
	c := s.config()
	if c == nil {
		w.Header().Set("Retry-After", "60")
		writeError(w, http.StatusServiceUnavailable, "unavailable", "event-intake is starting; try again")
		return
	}
	items := []map[string]any{}
	for _, raw := range in.Entities {
		var e hookEntity
		if err := json.Unmarshal(raw, &e); err != nil {
			continue
		}
		if ps := s.validate(r.Context(), c, &e); len(ps) > 0 {
			items = append(items, map[string]any{"ref": e.ref(), "problems": ps})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// validate answers what keeps e from taking requests: what readHook
// refuses, a secret the owner's folder lacks, and an account that isn't
// the owner's or doesn't name the plugin. A secret's presence is all that
// is looked at, never what it holds.
func (s *server) validate(ctx context.Context, c *config, e *hookEntity) []validationProblem {
	h, err := readHook(e)
	if err != nil {
		return []validationProblem{{Severity: "error", Message: err.Error()}}
	}
	var out []validationProblem
	name := h.Verify.secretName()
	switch ok, err := teamsecret.Exists(c.SecretsDir, h.Owner, name); {
	case errors.Is(err, teamsecret.ErrNoDir):
		out = append(out, validationProblem{Severity: "error", Field: "spec.verify", Message: "event-intake has no secretsDir, so no request can be checked; ask the platform team to set it"})
	case err == nil && !ok:
		out = append(out, validationProblem{Severity: "error", Field: "spec.verify", Message: "There's no secret " + name + " in " + h.Owner + "'s folder of event-intake's secrets; ask the platform team to add it"})
	}
	raw, err := s.catalog.ReadAsPlugin(ctx, h.Account)
	switch {
	case errors.Is(err, catalog.ErrNotFound):
		out = append(out, validationProblem{Severity: "error", Field: "spec.serviceAccount", Message: "There's no service account " + h.Account})
	case err == nil:
		var a struct {
			Spec struct {
				Owner       string   `json:"owner"`
				AssumableBy []string `json:"assumableBy"`
			} `json:"spec"`
		}
		_ = json.Unmarshal(raw, &a)
		switch {
		case a.Spec.Owner != h.Owner:
			out = append(out, validationProblem{Severity: "error", Field: "spec.serviceAccount", Message: h.Account + " is " + a.Spec.Owner + "'s: an incoming webhook sends as an account its owner owns"})
		case !slices.Contains(a.Spec.AssumableBy, s.name):
			out = append(out, validationProblem{Severity: "error", Field: "spec.serviceAccount", Message: h.Account + " doesn't name " + s.name + " in spec.assumableBy, so nothing can be sent as it"})
		}
	}
	return out
}
