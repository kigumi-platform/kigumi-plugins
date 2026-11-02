package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"
)

const (
	permEntityRead   = "catalog.entity.read"
	permProblemsRead = "catalog.problems.read"
	typeEntity       = "catalog-entity"

	authorizeChunk   = 1000 // most checks core accepts in one call
	authorizeTimeout = 2 * time.Second
	maxAuthzResponse = 4 << 20
)

var errPermissionUnavailable = errors.New("permission check unavailable")

type authzResource struct {
	Type       string  `json:"type"`
	Ref        string  `json:"ref"`
	Attributes *Entity `json:"attributes,omitempty"`
}

type authzCheck struct {
	Permission string         `json:"permission"`
	Resource   *authzResource `json:"resource,omitempty"`
}

// authorize asks the permission.v1 provider, through core, about checks on
// behalf of the user identified by identity (the X-Kigumi-Identity token, sent
// on unchanged). enforced is false when nobody provides permission.v1, in which
// case permissions are off. Every other failure is an error and must be treated
// as a denial.
func (s *server) authorize(ctx context.Context, identity string, checks []authzCheck) (allow []bool, enforced bool, err error) {
	if s.core == "" || s.noProvider.Load() {
		return nil, false, nil
	}
	allow = make([]bool, 0, len(checks))
	for start := 0; start < len(checks); start += authorizeChunk {
		chunk := checks[start:min(start+authorizeChunk, len(checks))]
		res, provided, err := s.authorizeChunk(ctx, identity, chunk)
		if err != nil {
			return nil, true, err
		}
		if !provided {
			if start > 0 {
				return nil, true, fmt.Errorf("%w: provider disappeared mid-request", errPermissionUnavailable)
			}
			s.noProvider.Store(true)
			return nil, false, nil
		}
		allow = append(allow, res...)
	}
	return allow, true, nil
}

func (s *server) authorizeChunk(ctx context.Context, identity string, chunk []authzCheck) ([]bool, bool, error) {
	body, err := json.Marshal(map[string]any{"checks": chunk})
	if err != nil {
		return nil, true, err
	}
	ctx, cancel := context.WithTimeout(ctx, authorizeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.core+"/_kigumi/cap/permission.v1/authorize", bytes.NewReader(body))
	if err != nil {
		return nil, true, err
	}
	req.Header.Set("Authorization", "Bearer "+s.coreToken)
	req.Header.Set("Content-Type", "application/json")
	if identity != "" {
		req.Header.Set("X-Kigumi-Identity", identity)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, true, fmt.Errorf("%w: %v", errPermissionUnavailable, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAuthzResponse))
	if err != nil {
		return nil, true, fmt.Errorf("%w: %v", errPermissionUnavailable, err)
	}
	if resp.StatusCode == http.StatusNotFound {
		var e struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		if json.Unmarshal(raw, &e) == nil && e.Error.Code == "capability_not_found" {
			return nil, false, nil
		}
	}
	if resp.StatusCode != http.StatusOK {
		return nil, true, fmt.Errorf("%w: core answered %d", errPermissionUnavailable, resp.StatusCode)
	}
	var out struct {
		Results []struct {
			Allow *bool `json:"allow"`
		} `json:"results"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || len(out.Results) != len(chunk) {
		return nil, true, fmt.Errorf("%w: malformed response", errPermissionUnavailable)
	}
	allow := make([]bool, len(chunk))
	for i, r := range out.Results {
		if r.Allow == nil {
			return nil, true, fmt.Errorf("%w: malformed response", errPermissionUnavailable)
		}
		allow[i] = *r.Allow
	}
	return allow, true, nil
}

// filterReadable returns the entities the user may read, in order. Without a
// permission provider it returns them all.
func (s *server) filterReadable(ctx context.Context, identity string, entities []*Entity) ([]*Entity, error) {
	if s.core == "" || s.noProvider.Load() || len(entities) == 0 {
		return entities, nil
	}
	checks := make([]authzCheck, len(entities))
	for i, e := range entities {
		checks[i] = authzCheck{permEntityRead, &authzResource{typeEntity, e.Ref(), e}}
	}
	allow, enforced, err := s.authorize(ctx, identity, checks)
	if err != nil {
		slog.Error("permission check failed", "err", err)
		return nil, err
	}
	if !enforced {
		return entities, nil
	}
	out := make([]*Entity, 0, len(entities))
	for i, e := range entities {
		if allow[i] {
			out = append(out, e)
		}
	}
	return out, nil
}

// allowed reports whether the user holds a global permission (no resource).
// Without a permission provider everything is allowed.
func (s *server) allowed(ctx context.Context, identity, permission string) (bool, error) {
	allow, enforced, err := s.authorize(ctx, identity, []authzCheck{{Permission: permission}})
	if err != nil {
		slog.Error("permission check failed", "err", err)
		return false, err
	}
	return !enforced || allow[0], nil
}
