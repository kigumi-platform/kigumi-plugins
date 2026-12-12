package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// entity-validator.v1 for ServiceAccount entities: a trust rule
// (spec.federation) this plugin would not apply as written shows as a
// problem on the account, and fails kigumi catalog validate --server, so
// its team learns before a pipeline is refused. The checks are the ones
// handleExchange applies.

const maxValidateBody = 16 << 20

// problem is one entity-validator.v1 Problem.
type problem struct {
	Severity string `json:"severity"`
	Message  string `json:"message"`
	Field    string `json:"field,omitempty"`
}

func handleValidatedKinds(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"items": []string{"serviceaccount"}})
}

func (s *server) handleValidate(w http.ResponseWriter, r *http.Request) {
	cfg := s.config()
	if cfg == nil {
		writeError(w, http.StatusServiceUnavailable, "not_configured", "the plugin has not received its configuration yet")
		return
	}
	var in struct {
		Mode     string `json:"mode"`
		Entities []struct {
			Kind     string `json:"kind"`
			Metadata struct {
				Name      string `json:"name"`
				Namespace string `json:"namespace"`
			} `json:"metadata"`
			Spec struct {
				Federation []trustRule `json:"federation"`
			} `json:"spec"`
		} `json:"entities"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxValidateBody)).Decode(&in); err != nil || (in.Mode != "load" && in.Mode != "check") {
		writeError(w, http.StatusBadRequest, "bad_request", `want {"mode": "load" or "check", "entities": [...]}`)
		return
	}
	items := []map[string]any{}
	for _, e := range in.Entities {
		if !strings.EqualFold(e.Kind, "ServiceAccount") {
			continue
		}
		if ps := validateRules(cfg.Federation, e.Spec.Federation); len(ps) > 0 {
			items = append(items, map[string]any{"ref": accountPrefix + e.Metadata.Namespace + "/" + e.Metadata.Name, "problems": ps})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// validateRules are the problems of an account's trust rules under fed,
// at most 50.
func validateRules(fed federationConfig, rules []trustRule) []problem {
	var out []problem
	add := func(sev, field, format string, a ...any) {
		if len(out) < 50 {
			out = append(out, problem{Severity: sev, Field: field, Message: fmt.Sprintf(format, a...)})
		}
	}
	names := map[string]bool{}
	for i, rule := range rules {
		at := fmt.Sprintf("spec.federation[%d]", i)
		if rule.Name != "" {
			if names[rule.Name] {
				add("warning", at+".name", "another rule has this name, so tokens and logs cannot tell them apart")
			}
			names[rule.Name] = true
		}
		is, ok := fed.issuerFor(rule.Issuer)
		if !ok {
			add("error", at+".issuer", "%s is not an issuer this site accepts, so the rule accepts nothing; ask the operators to accept it, or use one they do", rule.Issuer)
			continue
		}
		claims, err := parseClaims(rule.RawClaims)
		if err != nil || len(claims) == 0 {
			add("error", at+".claims", "the rule names no claims, or not as patterns or lists of them, so it accepts nothing")
			continue
		}
		rule.claims = claims
		if n := rule.unpinned(is); n != "" {
			add("error", at+".claims."+n, "pin claim %s with a value, not * alone: this site requires it in every rule for %s, so the rule accepts nothing", n, is.Name)
		}
		if max := int(fed.MaxLifetime.Minutes()); rule.MaxLifetimeMinutes > max {
			add("warning", at+".maxLifetimeMinutes", "longer than this site allows; its tokens last %d minutes", max)
		}
		for j, sc := range rule.Scopes {
			if !scopeRE.MatchString(sc) {
				add("error", fmt.Sprintf("%s.scopes[%d]", at, j), "%q is not a scope, a plugin name or * then :read or :write; a job asking for the rule's scopes is refused", sc)
			}
		}
		for j, p := range rule.Permissions {
			if !permissionRE.MatchString(p) {
				add("error", fmt.Sprintf("%s.permissions[%d]", at, j), "%q is not a permission name", p)
			}
		}
	}
	return out
}
