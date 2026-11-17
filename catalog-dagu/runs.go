package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
)

const (
	maxEntity     = 16 << 20
	maxDaguAnswer = 8 << 20
	defaultLimit  = 10
	maxLimit      = 50
	maxCursor     = 1024
)

var (
	// refRE is a full entity ref, kind:namespace/name.
	refRE = regexp.MustCompile(`^([a-z][a-z0-9]*):([a-z0-9][a-z0-9._-]*)/([A-Za-z0-9][A-Za-z0-9._-]*)$`)
	// cursorRE is what Dagu's opaque page cursors are made of.
	cursorRE = regexp.MustCompile(`^[A-Za-z0-9_=+/-]+$`)
)

// run is one Dagu run as the elements show it.
type run struct {
	DAG        string `json:"dag"`
	ID         string `json:"id"`
	Status     string `json:"status"`
	StartedAt  string `json:"startedAt,omitempty"`
	FinishedAt string `json:"finishedAt,omitempty"`
	Trigger    string `json:"trigger,omitempty"`
	URL        string `json:"url"`
	// Labels are the run's Dagu labels, key=value; for permission checks,
	// not shown.
	Labels []string `json:"-"`
}

type runsAnswer struct {
	// Selector is the Dagu label filter used, "" when the entity has none
	// of the fields the labels need.
	Selector string `json:"selector"`
	Runs     []run  `json:"runs"`
	// Next asks for the next page of older runs.
	Next string `json:"next,omitempty"`
	// Refresh says how often to ask again.
	Refresh refresh `json:"refresh"`
}

// handleRuns serves GET /api<mount>/runs?ref=<entity ref>&limit=&cursor=:
// the entity's Dagu runs, newest first. The entity is read from catalog.v1
// as the signed-in user, so only users who may read it get an answer, and
// the labels asked for come from it alone.
func (s *server) handleRuns(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use GET")
		return
	}
	st := s.state.Load()
	if st == nil {
		writeError(w, http.StatusServiceUnavailable, "not_configured", "the plugin is not configured")
		return
	}
	identity := r.Header.Get("X-Kigumi-Identity")
	if identity == "" {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "sign in first")
		return
	}
	q := r.URL.Query()
	m := refRE.FindStringSubmatch(q.Get("ref"))
	if m == nil {
		writeError(w, http.StatusBadRequest, "bad_ref", "ref must be kind:namespace/name")
		return
	}
	limit := defaultLimit
	if l := q.Get("limit"); l != "" {
		n, err := strconv.Atoi(l)
		if err != nil || n < 1 || n > maxLimit {
			writeError(w, http.StatusBadRequest, "bad_limit", fmt.Sprintf("limit must be 1 to %d", maxLimit))
			return
		}
		limit = n
	}
	cursor := q.Get("cursor")
	if cursor != "" && (len(cursor) > maxCursor || !cursorRE.MatchString(cursor)) {
		writeError(w, http.StatusBadRequest, "bad_cursor", "malformed cursor")
		return
	}

	e, raw, code, err := s.entity(r.Context(), identity, m[1], m[2], m[3])
	if err != nil {
		writeError(w, code, errorCode(code), err.Error())
		return
	}
	allowed, err := s.authz.Allowed(r.Context(), identity, authz.Check{
		Permission: permRunRead,
		Resource:   &authz.Resource{Type: "catalog-entity", Ref: m[0], Attributes: raw},
	})
	switch {
	case err != nil:
		slog.WarnContext(r.Context(), "permission check failed", "err", err)
		writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "permissions cannot be checked")
		return
	case !allowed:
		writeError(w, http.StatusForbidden, "forbidden", "you may not see this entity's workflow runs")
		return
	}
	sel, ok, err := selector(st.cfg.labelsOf(e), e)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, "bad_label", err.Error())
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if !ok {
		writeJSON(w, http.StatusOK, runsAnswer{Runs: []run{}, Refresh: st.cfg.refresh})
		return
	}
	ans, err := s.daguRuns(r.Context(), st.cfg, sel, limit, cursor)
	if err != nil {
		slog.WarnContext(r.Context(), "cannot list Dagu runs", "err", err)
		writeError(w, http.StatusBadGateway, "dagu_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, ans)
}

// handlePresence answers catalog-entity-ui.v1's presence call: whether the
// entity has runs the user may see, for the runs card and the Runs tab.
// Neither has anything for a user who may not read runs. When Dagu or the
// permission check fails it answers an error, so the catalog shows them.
func (s *server) handlePresence(w http.ResponseWriter, r *http.Request) {
	st := s.state.Load()
	identity := r.Header.Get("X-Kigumi-Identity")
	if st == nil || identity == "" {
		writeError(w, http.StatusServiceUnavailable, "not_configured", "not configured, or asked without a user")
		return
	}
	ref := r.URL.Query().Get("entity")
	m := refRE.FindStringSubmatch(ref)
	if m == nil {
		writeError(w, http.StatusBadRequest, "bad_entity", "entity must be kind:namespace/name")
		return
	}
	e, raw, code, err := s.entity(r.Context(), identity, m[1], m[2], m[3])
	if err != nil {
		writeError(w, code, errorCode(code), err.Error())
		return
	}
	answer := func(present bool) {
		p := map[string]bool{"present": present}
		writeJSON(w, http.StatusOK, map[string]any{"items": map[string]any{"runs": p, "workflows": p}})
	}
	allowed, err := s.authz.Allowed(r.Context(), identity, authz.Check{
		Permission: permRunRead,
		Resource:   &authz.Resource{Type: "catalog-entity", Ref: m[0], Attributes: raw},
	})
	switch {
	case err != nil:
		slog.WarnContext(r.Context(), "permission check failed", "err", err)
		writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "permissions cannot be checked")
		return
	case !allowed:
		answer(false)
		return
	}
	sel, ok, err := selector(st.cfg.labelsOf(e), e)
	if err != nil || !ok {
		answer(false)
		return
	}
	ans, err := s.daguRuns(r.Context(), st.cfg, sel, 1, "")
	if err != nil {
		slog.WarnContext(r.Context(), "cannot list Dagu runs", "err", err)
		writeError(w, http.StatusBadGateway, "dagu_error", err.Error())
		return
	}
	answer(len(ans.Runs) > 0)
}

// entity reads the entity from catalog.v1 as the user, also as it came for
// permission checks. On failure code is the status to answer with.
func (s *server) entity(ctx context.Context, identity, kind, ns, name string) (*entity, json.RawMessage, int, error) {
	if s.core == "" {
		return nil, nil, http.StatusServiceUnavailable, errors.New("the catalog cannot be reached")
	}
	u := s.core + "/_kigumi/cap/catalog.v1/entities/" + url.PathEscape(kind) + "/" + url.PathEscape(ns) + "/" + url.PathEscape(name)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, nil, http.StatusInternalServerError, err
	}
	req.Header.Set("Authorization", "Bearer "+s.coreToken)
	req.Header.Set("X-Kigumi-Identity", identity)
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, nil, http.StatusBadGateway, errors.New("the catalog cannot be reached")
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return nil, nil, http.StatusNotFound, errors.New("no such entity")
	case resp.StatusCode != http.StatusOK:
		return nil, nil, http.StatusBadGateway, errors.New("the catalog answered " + resp.Status)
	}
	var raw json.RawMessage
	var e entity
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxEntity)).Decode(&raw); err != nil || json.Unmarshal(raw, &e) != nil {
		return nil, nil, http.StatusBadGateway, errors.New("malformed entity")
	}
	return &e, raw, 0, nil
}

// daguRuns asks Dagu for the runs whose labels match sel.
func (s *server) daguRuns(ctx context.Context, c *config, sel string, limit int, cursor string) (*runsAnswer, error) {
	q := url.Values{"labels": {sel}, "limit": {strconv.Itoa(limit)}}
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	ans, err := s.daguList(ctx, c, q)
	if err != nil {
		return nil, err
	}
	ans.Selector = sel
	return ans, nil
}

// daguList asks Dagu for runs with the query q, with the read token.
func (s *server) daguList(ctx context.Context, c *config, q url.Values) (*runsAnswer, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.URL+"/api/v1/dag-runs?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if c.TokenFile != "" {
		tok, err := os.ReadFile(c.TokenFile)
		if err != nil {
			return nil, errors.New("cannot read the Dagu token file")
		}
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(tok)))
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, errors.New("Dagu cannot be reached")
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return nil, errors.New("Dagu refused the plugin's token")
	case resp.StatusCode != http.StatusOK:
		return nil, errors.New("Dagu answered " + resp.Status)
	}
	var out struct {
		DAGRuns []struct {
			Name        string   `json:"name"`
			DAGRunID    string   `json:"dagRunId"`
			StatusLabel string   `json:"statusLabel"`
			StartedAt   string   `json:"startedAt"`
			FinishedAt  string   `json:"finishedAt"`
			TriggerType string   `json:"triggerType"`
			Labels      []string `json:"labels"`
		} `json:"dagRuns"`
		NextCursor string `json:"nextCursor"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxDaguAnswer)).Decode(&out); err != nil {
		return nil, errors.New("malformed answer from Dagu")
	}
	ans := &runsAnswer{Runs: []run{}, Next: out.NextCursor, Refresh: c.refresh}
	for _, d := range out.DAGRuns {
		ans.Runs = append(ans.Runs, run{
			DAG:        d.Name,
			ID:         d.DAGRunID,
			Status:     d.StatusLabel,
			StartedAt:  d.StartedAt,
			FinishedAt: d.FinishedAt,
			Trigger:    d.TriggerType,
			Labels:     d.Labels,
			URL:        c.ExternalURL + "/dag-runs/" + url.PathEscape(d.Name) + "/" + url.PathEscape(d.DAGRunID),
		})
	}
	return ans, nil
}

func errorCode(status int) string {
	switch status {
	case http.StatusNotFound:
		return "not_found"
	case http.StatusServiceUnavailable:
		return "catalog_unavailable"
	}
	return "catalog_error"
}
