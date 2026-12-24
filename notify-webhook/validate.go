package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/teamsecret"
)

// entity-validator.v1: the catalog asks what is wrong with outgoing webhook entities,
// and gets what readWebhook and the send path would refuse, so a team
// learns of it in review rather than from a failed delivery.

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
	writeJSON(w, http.StatusOK, map[string]any{"items": []string{webhookKind, subscriptionKind}})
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
		writeError(w, http.StatusServiceUnavailable, "unavailable", "the webhook channel is not configured yet")
		return
	}
	items := []map[string]any{}
	for _, raw := range in.Entities {
		var head struct {
			Kind string `json:"kind"`
		}
		_ = json.Unmarshal(raw, &head)
		var ref string
		var ps []validationProblem
		if strings.EqualFold(head.Kind, "EventSubscription") {
			var e subEntity
			if err := json.Unmarshal(raw, &e); err != nil {
				continue
			}
			ref, ps = e.ref(), s.validateSubscription(r.Context(), &e)
		} else {
			var e entity
			if err := json.Unmarshal(raw, &e); err != nil {
				continue
			}
			ref, ps = webhookKind+":"+e.Metadata.Namespace+"/"+e.Metadata.Name, c.validate(&e)
		}
		if len(ps) > 0 {
			items = append(items, map[string]any{"ref": ref, "problems": ps})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// validate answers what keeps e from being used: what readWebhook refuses,
// a URL outside allowedUrls and a secret the secrets directory lacks. A
// secret's presence is all that is looked at, never what it holds.
func (c *config) validate(e *entity) []validationProblem {
	h, err := readWebhook(e)
	if err != nil {
		return []validationProblem{{Severity: "error", Message: err.Error()}}
	}
	var out []validationProblem
	if h.URL != "" {
		if u, err := url.Parse(h.URL); err == nil {
			if ok, _ := c.allowed(u); !ok {
				out = append(out, validationProblem{Severity: "error", Field: "spec.url", Message: u.Hostname() + " is not in notify-webhook's allowedUrls, so nothing is sent; ask the platform team to allow it"})
			}
		}
	}
	secrets := []struct{ field, name string }{{"spec.urlSecret", h.URLSecret}, {"spec.signingSecret", h.SigningSecret}}
	for _, f := range h.namedSecrets() {
		secrets = append(secrets, struct{ field, name string }{f[0], f[1]})
	}
	for i, hd := range h.Headers {
		secrets = append(secrets, struct{ field, name string }{fmt.Sprintf("spec.headers[%d].valueSecret", i), hd.ValueSecret})
	}
	for _, f := range secrets {
		if f.name == "" {
			continue
		}
		ok, err := teamsecret.Exists(c.SecretsDir, h.Groups[0], f.name)
		switch {
		case err == nil && !ok:
			out = append(out, validationProblem{Severity: "error", Field: f.field, Message: "no secret " + f.name + " in " + teamsecret.Folder(h.Groups[0]) + " of notify-webhook's secretsDir, so sending fails; ask the platform team to add it"})
		case err != nil:
			out = append(out, validationProblem{Severity: "error", Field: f.field, Message: err.Error()})
		}
	}
	return out
}

// validateSubscription answers what keeps e from sending that is known
// without the catalog, which asks while it loads: what readSubscription
// refuses, types that name nothing that may leave kigumi, and kigumi.yml
// not letting the plugin export. Whether its outgoing webhook and account are there
// and its owner's shows on its Ready condition.
func (s *server) validateSubscription(ctx context.Context, e *subEntity) []validationProblem {
	sub, err := readSubscription(e)
	if err != nil {
		return []validationProblem{{Severity: "error", Message: err.Error()}}
	}
	var out []validationProblem
	for _, p := range append(s.typeProblems(ctx, sub), s.headerProblems(ctx, sub)...) {
		out = append(out, validationProblem{Severity: "warning", Field: p.field, Message: p.message})
	}
	if s.exporter != nil && s.exporter.refused.Load() {
		out = append(out, validationProblem{Severity: "warning", Message: "kigumi.yml doesn't let " + s.name + " export events (plugins[].exportEvents), so nothing is sent"})
	}
	return out
}
