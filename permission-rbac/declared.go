package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
)

const declaredPath = "/_kigumi/permissions"

// Declared is a permission core lists at /_kigumi/permissions: core's, a
// contract's (Capability) or a plugin's own (Plugin).
type Declared struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Resource    string   `json:"resource,omitempty"`
	Implies     []string `json:"implies,omitempty"`
	Plugin      string   `json:"plugin,omitempty"`
	Capability  string   `json:"capability,omitempty"`
}

// declaredCache keeps core's list and its ETag, so a page view costs core a
// 304 when nothing changed.
type declaredCache struct {
	mu    sync.Mutex
	etag  string
	items []Declared
}

// declared fetches the permissions core lists. Decisions use only what
// they imply (granting); the rest is for display and warnings.
func (s *server) declared(ctx context.Context) ([]Declared, error) {
	if s.core == nil {
		return nil, fmt.Errorf("core's address is not known")
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.core.base+declaredPath, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+s.core.token)
	s.decl.mu.Lock()
	etag, items := s.decl.etag, s.decl.items
	s.decl.mu.Unlock()
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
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
	switch resp.StatusCode {
	case http.StatusNotModified:
		return items, nil
	case http.StatusOK:
	default:
		return nil, fmt.Errorf("core answered %d", resp.StatusCode)
	}
	var body struct {
		Items []Declared `json:"items"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBodyBytes)).Decode(&body); err != nil {
		return nil, fmt.Errorf("core's answer is not valid: %v", err)
	}
	s.decl.mu.Lock()
	s.decl.etag, s.decl.items = resp.Header.Get("ETag"), body.Items
	s.decl.mu.Unlock()
	return body.Items, nil
}

// DeclaredView is a declared permission and what grants or denies it.
type DeclaredView struct {
	Declared
	// Roles are the roles with a pattern matching it; Rules the policy rules
	// naming it, as "policy #index (effect)".
	Roles []string `json:"roles"`
	Rules []string `json:"rules"`
}

// addDeclared fills v's declared permissions, and warns about every concrete
// permission name in ps that no plugin declares. Patterns with "*" are not
// warned about.
func addDeclared(v *PoliciesView, ps *PolicySet, decl []Declared) {
	known := map[string]bool{}
	for _, d := range decl {
		known[d.Name] = true
		dv := DeclaredView{Declared: d, Roles: []string{}, Rules: []string{}}
		for _, r := range v.Roles {
			if matchesAny(r.Permissions, d.Name) {
				dv.Roles = append(dv.Roles, r.Name)
			}
		}
		for _, p := range v.Policies {
			for _, r := range p.Rules {
				if matchesAny(r.Permissions, d.Name) {
					dv.Rules = append(dv.Rules, fmt.Sprintf("%s #%d (%s)", p.Name, r.Index, r.Effect))
				}
			}
		}
		v.Declared = append(v.Declared, dv)
	}
	warn := func(src string, line int, name string) {
		if strings.Contains(name, "*") || known[name] {
			return
		}
		v.Warnings = append(v.Warnings, Problem{Source: src, Line: line, Message: undeclaredMessage([]string{name})})
	}
	for _, r := range ps.Roles {
		for _, p := range r.Permissions {
			warn(r.Source, r.Line, p)
		}
	}
	for _, p := range ps.Policies {
		for _, r := range p.Rules {
			for _, name := range r.Permissions {
				warn(p.Source, r.Line, name)
			}
		}
	}
	sort.SliceStable(v.Warnings, func(i, j int) bool {
		a, b := v.Warnings[i], v.Warnings[j]
		if a.Source != b.Source {
			return a.Source < b.Source
		}
		return a.Line < b.Line
	})
}
