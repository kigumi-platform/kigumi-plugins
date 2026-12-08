package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
)

// The plugin validates its Role, RoleBinding and Policy entities
// (entity-validator.v1): a permission they name that no one declares
// grants nothing, since core denies every check of it, so it is a typo or
// a permission of a plugin that is not installed; and a plugin they name
// that kigumi.yml does not configure is a typo too. A proposed entity (catalog.v1 check, as kigumi
// catalog validate --server runs it before a merge) with one is an error,
// so the change does not merge; one the catalog has loaded is a warning,
// since a plugin that has not started yet has not declared its own.

const maxValidateBody = 8 << 20

func (s *server) handleValidatedKinds(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"items": []string{"role.rbac.kigumi", "rolebinding.rbac.kigumi", "policy.rbac.kigumi"}})
}

type validationProblem struct {
	Severity string `json:"severity"`
	Message  string `json:"message"`
	Field    string `json:"field,omitempty"`
}

func (s *server) handleValidate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Mode     string          `json:"mode"`
		Entities []catalogEntity `json:"entities"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxValidateBody)).Decode(&in); err != nil || (in.Mode != "load" && in.Mode != "check") {
		writeError(w, http.StatusBadRequest, "bad_request", `want {"mode": "load" or "check", "entities": [...]}`)
		return
	}
	decl, err := s.declared(r.Context())
	if err != nil {
		w.Header().Set("Retry-After", "30")
		writeError(w, http.StatusServiceUnavailable, "unavailable", "cannot read the declared permissions: "+err.Error())
		return
	}
	known := make(map[string]bool, len(decl))
	for _, d := range decl {
		known[d.Name] = true
	}
	plugins, err := s.configuredPlugins(r.Context())
	if err != nil {
		w.Header().Set("Retry-After", "30")
		writeError(w, http.StatusServiceUnavailable, "unavailable", "cannot read kigumi's plugins: "+err.Error())
		return
	}
	severity := "warning"
	if in.Mode == "check" {
		severity = "error"
	}
	items := []map[string]any{}
	for i := range in.Entities {
		e := &in.Entities[i]
		var ps []validationProblem
		for field, names := range namedPermissions(e) {
			var undeclared []string
			for _, n := range names {
				if !strings.Contains(n, "*") && !known[n] {
					undeclared = append(undeclared, n)
				}
			}
			if len(undeclared) > 0 && len(ps) < 50 {
				slices.Sort(undeclared)
				ps = append(ps, validationProblem{Severity: severity, Field: field, Message: clip(undeclaredMessage(undeclared))})
			}
		}
		for field, names := range namedPlugins(e) {
			var unknown []string
			for _, n := range names {
				if n != "*" && !plugins[n] {
					unknown = append(unknown, fmt.Sprintf("%q", n))
				}
			}
			if len(unknown) > 0 && len(ps) < 50 {
				msg := " is not a plugin kigumi.yml configures, so it grants nothing: use a plugin's name there"
				if len(unknown) > 1 {
					msg = " are not plugins kigumi.yml configures, so they grant nothing: use plugins' names there"
				}
				ps = append(ps, validationProblem{Severity: severity, Field: field, Message: clip(strings.Join(unknown, ", ") + msg)})
			}
		}
		if len(ps) > 0 {
			sortValidation(ps)
			items = append(items, map[string]any{"ref": e.ref(), "problems": ps})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// namedPermissions are the permission names e lists, by field: a Role's
// spec.permissions and each Policy rule's.
func namedPermissions(e *catalogEntity) map[string][]string {
	spec, _ := e.Spec.(map[string]any)
	out := map[string][]string{}
	switch strings.ToLower(e.Kind) {
	case "role":
		out["spec.permissions"] = strs(spec["permissions"])
	case "policy":
		rules, _ := spec["rules"].([]any)
		for i, r := range rules {
			rule, _ := r.(map[string]any)
			out[fmt.Sprintf("spec.rules[%d].permissions", i)] = strs(rule["permissions"])
		}
	}
	return out
}

// namedPlugins are the plugin names e lists, by field: a RoleBinding's
// spec.plugins and each Policy rule's.
func namedPlugins(e *catalogEntity) map[string][]string {
	spec, _ := e.Spec.(map[string]any)
	out := map[string][]string{}
	switch strings.ToLower(e.Kind) {
	case "rolebinding":
		if p := strs(spec["plugins"]); len(p) > 0 {
			out["spec.plugins"] = p
		}
	case "policy":
		rules, _ := spec["rules"].([]any)
		for i, r := range rules {
			rule, _ := r.(map[string]any)
			if p := strs(rule["plugins"]); len(p) > 0 {
				out[fmt.Sprintf("spec.rules[%d].plugins", i)] = p
			}
		}
	}
	return out
}

// configuredPlugins are the plugins kigumi.yml configures, as core lists
// them, running or not.
func (s *server) configuredPlugins(ctx context.Context) (map[string]bool, error) {
	if s.core == nil {
		return nil, fmt.Errorf("core's address is not known")
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.core.base+"/_kigumi/plugins", nil)
	if err != nil {
		return nil, err
	}
	client := s.core.client
	if client == nil {
		client = &http.Client{Transport: logs.Transport(nil)}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("core answered %d", resp.StatusCode)
	}
	var items []struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBodyBytes)).Decode(&items); err != nil {
		return nil, fmt.Errorf("core's answer is not valid: %v", err)
	}
	out := make(map[string]bool, len(items))
	for _, p := range items {
		out[p.Name] = true
	}
	return out, nil
}

func strs(v any) []string {
	list, _ := v.([]any)
	out := make([]string, 0, len(list))
	for _, x := range list {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func sortValidation(ps []validationProblem) {
	for i := 1; i < len(ps); i++ {
		for j := i; j > 0 && ps[j].Field < ps[j-1].Field; j-- {
			ps[j], ps[j-1] = ps[j-1], ps[j]
		}
	}
}
