package main

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/url"
	"os"
)

// entity-validator.v1: the catalog asks what is wrong with Webhook entities,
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
	writeJSON(w, http.StatusOK, map[string]any{"items": []string{webhookKind}})
}

func (s *server) handleValidate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Mode     string   `json:"mode"`
		Entities []entity `json:"entities"`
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
	for i := range in.Entities {
		e := &in.Entities[i]
		ref := webhookKind + ":" + e.Metadata.Namespace + "/" + e.Metadata.Name
		if ps := c.validate(e); len(ps) > 0 {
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
	for _, f := range []struct{ field, name string }{{"spec.urlSecret", h.URLSecret}, {"spec.signingSecret", h.SigningSecret}, {"spec.tokenSecret", h.TokenSecret}} {
		if f.name == "" {
			continue
		}
		p, err := c.secretPath(f.name)
		if err == nil {
			_, err = os.Stat(p)
		}
		switch {
		case errors.Is(err, fs.ErrNotExist):
			out = append(out, validationProblem{Severity: "error", Field: f.field, Message: "no secret " + f.name + " in notify-webhook's secretsDir, so sending fails; ask the platform team to add it"})
		case err != nil:
			out = append(out, validationProblem{Severity: "error", Field: f.field, Message: err.Error()})
		}
	}
	return out
}
