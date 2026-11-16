package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/identity"
)

const (
	// sourceTimeout is how long a source has to answer; one slower is
	// shown as unavailable, so it cannot hold the page up.
	sourceTimeout = 10 * time.Second
	maxAnswer     = 16 << 20
)

// sourceResult is what one source answered, or why it did not.
type sourceResult struct {
	source string // the plugin
	ans    *answer
	err    error
}

// gather asks the plugin's own schedules and every calendar-source.v1
// provider the viewer may access, at once, for w, as the viewer.
func (s *server) gather(ctx context.Context, raw string, w window, entity string) []sourceResult {
	ctx, cancel := context.WithTimeout(ctx, sourceTimeout)
	defer cancel()
	own := sourceResult{source: s.name}
	var wg sync.WaitGroup
	wg.Go(func() { own.ans, own.err = s.scheduleAnswer(ctx, raw, w, entity) })
	providers, err := s.providers(ctx, raw)
	var results []sourceResult
	if err != nil {
		slog.WarnContext(ctx, "cannot list the calendar sources", "err", err)
		results = []sourceResult{{source: sourceCapability, err: fmt.Errorf("cannot list the calendar sources: %v", err)}}
	}
	for _, p := range providers {
		results = append(results, sourceResult{source: p.name})
	}
	for i, p := range providers {
		r := &results[i]
		if p.status != "ready" {
			r.err = fmt.Errorf("not ready (%s)", p.status)
			continue
		}
		wg.Go(func() { r.ans, r.err = s.askSource(ctx, raw, p.name, w, entity) })
	}
	wg.Wait()
	results = append([]sourceResult{own}, results...)
	for i := range results {
		r := &results[i]
		if r.err != nil {
			slog.WarnContext(ctx, "calendar source unavailable", "source", r.source, "err", r.err)
			continue
		}
		if dropped := r.ans.check(w); len(dropped) > 0 {
			slog.WarnContext(ctx, "calendar source answered what calendar-source.v1 does not allow; left out", "source", r.source, "dropped", dropped)
		}
	}
	return results
}

type provider struct{ name, status string }

// providers lists the calendar-source.v1 providers the viewer may access,
// in kigumi.yml order. None installed is none.
func (s *server) providers(ctx context.Context, raw string) ([]provider, error) {
	var list struct {
		Items []struct {
			Name   string `json:"name"`
			Status string `json:"status"`
		} `json:"items"`
	}
	code, body, err := s.coreGet(ctx, raw, "/_kigumi/providers/"+sourceCapability)
	switch {
	case err != nil:
		return nil, err
	case code != http.StatusOK:
		return nil, fmt.Errorf("core answered %s", errorMessage(code, body))
	}
	if err := json.Unmarshal(body, &list); err != nil {
		return nil, err
	}
	out := make([]provider, 0, len(list.Items))
	for _, it := range list.Items {
		out = append(out, provider{it.Name, it.Status})
	}
	return out, nil
}

// askSource asks one provider for its events in w.
func (s *server) askSource(ctx context.Context, raw, name string, w window, entity string) (*answer, error) {
	q := url.Values{"from": {w.from.Format(time.RFC3339)}, "to": {w.to.Format(time.RFC3339)}}
	if entity != "" {
		q.Set("entity", entity)
	}
	code, body, err := s.coreGet(ctx, raw, "/_kigumi/cap/"+sourceCapability+"@"+url.PathEscape(name)+"/events?"+q.Encode())
	switch {
	case err != nil:
		return nil, err
	case code != http.StatusOK:
		return nil, fmt.Errorf("answered %s", errorMessage(code, body))
	}
	return decodeAnswer(body)
}

// coreGet calls core as the plugin, for the viewer whose identity raw is.
func (s *server) coreGet(ctx context.Context, raw, path string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.core+path, nil)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+s.coreToken)
	req.Header.Set(identity.Header, raw)
	resp, err := s.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
	return resp.StatusCode, body, err
}

// errorMessage is the message of an error answer, or its status.
func errorMessage(code int, body []byte) string {
	var e struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &e) == nil && e.Error.Message != "" {
		return fmt.Sprintf("%d: %s", code, clean(e.Error.Message, 300))
	}
	return fmt.Sprintf("HTTP %d", code)
}
