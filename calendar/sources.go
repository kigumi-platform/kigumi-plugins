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
	// ownTitle heads the plugin's own layers: the catalog's schedules.
	ownTitle = "Schedules"
)

// sourceResult is what one source answered, or why it did not.
type sourceResult struct {
	source string // the plugin
	title  string // its name for people
	ans    *answer
	err    error
}

// gather asks the plugin's own schedules and every calendar-source.v1
// provider the viewer may access, at once, for w, as the viewer. Each
// answer is checked once and kept for ttl, so a page opened again soon
// asks no source again.
func (s *server) gather(ctx context.Context, v viewer, w window, entity string, ttl time.Duration) []sourceResult {
	// A source's answer may be shared with other requests, so asking it is
	// not cut short when this one goes away.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sourceTimeout)
	defer cancel()
	key := viewerKey(v) + "\x00" + w.from.Format(time.RFC3339) + "\x00" + w.to.Format(time.RFC3339) + "\x00" + entity
	ask := func(source string, fetch func() (*answer, time.Duration, error)) (*answer, error) {
		return s.cache.get(source+"\x00"+key, ttl, func() (*answer, time.Duration, error) {
			start := time.Now()
			a, age, err := fetch()
			if err != nil {
				s.metrics.asked(ctx, source, start, err, 0)
				slog.WarnContext(ctx, "calendar source unavailable", "source", source, "err", err)
				return nil, age, err
			}
			dropped := a.check(w)
			s.metrics.asked(ctx, source, start, nil, len(dropped))
			if len(dropped) > 0 {
				slog.WarnContext(ctx, "calendar source answered what calendar-source.v1 does not allow; left out", "source", source, "dropped", dropped)
			}
			return a, age, nil
		})
	}
	own := sourceResult{source: s.name, title: ownTitle}
	var wg sync.WaitGroup
	wg.Go(func() {
		own.ans, own.err = ask(s.name, func() (*answer, time.Duration, error) {
			a, err := s.scheduleAnswer(ctx, v.raw, w, entity)
			return a, -1, err
		})
	})
	providers, err := s.providers(ctx, v.raw)
	var results []sourceResult
	if err != nil {
		slog.WarnContext(ctx, "cannot list the calendar sources", "err", err)
		results = []sourceResult{{source: sourceCapability, title: "Calendar sources", err: fmt.Errorf("cannot list the calendar sources: %v", err)}}
	}
	for _, p := range providers {
		results = append(results, sourceResult{source: p.name, title: p.title})
	}
	for i, p := range providers {
		r := &results[i]
		if p.status != "ready" {
			r.err = fmt.Errorf("not ready (%s)", p.status)
			continue
		}
		wg.Go(func() {
			r.ans, r.err = ask(p.name, func() (*answer, time.Duration, error) { return s.askSource(ctx, v.raw, p.name, w, entity) })
		})
	}
	wg.Wait()
	return append([]sourceResult{own}, results...)
}

type provider struct{ name, title, status string }

// providers lists the calendar-source.v1 providers the viewer may access,
// in kigumi.yml order. None installed is none.
func (s *server) providers(ctx context.Context, raw string) ([]provider, error) {
	var list struct {
		Items []struct {
			Name   string `json:"name"`
			Title  string `json:"title"`
			Status string `json:"status"`
		} `json:"items"`
	}
	code, _, body, err := s.coreGet(ctx, raw, "/_kigumi/providers/"+sourceCapability)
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
		out = append(out, provider{it.Name, it.Title, it.Status})
	}
	return out, nil
}

// askSource asks one provider for its events in w, and how long it says
// its answer may be kept.
func (s *server) askSource(ctx context.Context, raw, name string, w window, entity string) (*answer, time.Duration, error) {
	q := url.Values{"from": {w.from.Format(time.RFC3339)}, "to": {w.to.Format(time.RFC3339)}}
	if entity != "" {
		q.Set("entity", entity)
	}
	code, hdr, body, err := s.coreGet(ctx, raw, "/_kigumi/cap/"+sourceCapability+"@"+url.PathEscape(name)+"/events?"+q.Encode())
	switch {
	case err != nil:
		return nil, -1, err
	case code != http.StatusOK:
		return nil, -1, fmt.Errorf("answered %s", errorMessage(code, body))
	}
	a, err := decodeAnswer(body)
	return a, maxAge(hdr), err
}

// coreGet calls core as the plugin, for the viewer whose identity raw is.
func (s *server) coreGet(ctx context.Context, raw, path string) (int, http.Header, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.core+path, nil)
	if err != nil {
		return 0, nil, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+s.coreToken)
	req.Header.Set(identity.Header, raw)
	resp, err := s.client.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
	return resp.StatusCode, resp.Header, body, err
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
