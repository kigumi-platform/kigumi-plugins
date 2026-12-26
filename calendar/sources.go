package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/core"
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
		results = append(results, sourceResult{source: p.Name, title: p.Title})
	}
	for i, p := range providers {
		r := &results[i]
		if !p.Ready() {
			r.err = fmt.Errorf("not ready (%s)", p.Status)
			continue
		}
		wg.Go(func() {
			r.ans, r.err = ask(p.Name, func() (*answer, time.Duration, error) { return s.askSource(ctx, v.raw, p.Name, w, entity) })
		})
	}
	wg.Wait()
	return append([]sourceResult{own}, results...)
}

// providers lists the calendar-source.v1 providers the viewer may access,
// in kigumi.yml order. None installed is none.
func (s *server) providers(ctx context.Context, raw string) ([]core.Provider, error) {
	ps, err := s.calls().Providers(ctx, sourceCapability, raw)
	if err != nil {
		return nil, answered("core", err)
	}
	return ps, nil
}

// askSource asks one provider for its events in w, and how long it says
// its answer may be kept.
func (s *server) askSource(ctx context.Context, raw, name string, w window, entity string) (*answer, time.Duration, error) {
	q := url.Values{"from": {w.from.Format(time.RFC3339)}, "to": {w.to.Format(time.RFC3339)}}
	if entity != "" {
		q.Set("entity", entity)
	}
	ans, err := s.calls().Do(ctx, core.Request{Path: core.Path(sourceCapability, name, "/events?"+q.Encode()), Identity: raw, MaxAnswer: maxAnswer})
	if err == nil {
		err = ans.Err()
	}
	if err != nil {
		return nil, -1, answered("", err)
	}
	a, err := decodeAnswer(ans.Body)
	return a, maxAge(ans.Header), err
}

// calls is the client of core and of other plugins' capabilities.
func (s *server) calls() *core.Client {
	return &core.Client{URL: s.core, Token: s.coreToken, HTTP: s.client}
}

// answered is err as people read it: who answered an error, and what.
func answered(who string, err error) error {
	var e *core.Error
	if !errors.As(err, &e) {
		return err
	}
	if who != "" {
		who += " "
	}
	if e.Message != "" {
		return fmt.Errorf("%sanswered %d: %s", who, e.Status, clean(e.Message, 300))
	}
	return fmt.Errorf("%sanswered HTTP %d", who, e.Status)
}
