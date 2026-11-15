package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi/spec/schedule"
)

// Policies mute and route by Schedule entities, the catalog's built-in
// kind for when something applies, read by ref and checked with
// spec/schedule, as the catalog checks them.

const (
	scheduleKind = "schedule"
	schedulesTTL = 30 * time.Second
)

// scheduleEntry is one schedule as read: usable, or why not.
type scheduleEntry struct {
	s   *schedule.Schedule
	err error
}

// scheduleCache holds the catalog's schedules by ref, read with the
// plugin's token and asked again after schedulesTTL; when the catalog
// cannot be asked, the last ones stay.
type scheduleCache struct {
	s *server

	mu      sync.Mutex
	byRef   map[string]scheduleEntry
	fetched time.Time
}

// get answers the schedule ref names, or why it cannot be used: the
// catalog has none of that name, or the catalog says it is wrong.
func (c *scheduleCache) get(ctx context.Context, ref string) (*schedule.Schedule, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.byRef == nil || c.s.now().Sub(c.fetched) >= schedulesTTL {
		m, err := c.s.fetchSchedules(ctx)
		switch {
		case err == nil:
			c.byRef, c.fetched = m, c.s.now()
		case c.byRef == nil:
			slog.Warn("cannot read schedules from the catalog; nothing is muted or kept from routes by them", "err", err)
			c.byRef, c.fetched = map[string]scheduleEntry{}, c.s.now().Add(-schedulesTTL+5*time.Second) // ask again soon
		default:
			slog.Warn("cannot read schedules from the catalog; keeping the last ones", "err", err)
		}
	}
	e, ok := c.byRef[ref]
	if !ok {
		return nil, resolveErr(errNoSchedule, "the catalog has no schedule %s", ref)
	}
	return e.s, e.err
}

// lookup is get for ctx, as policies ask for schedules.
func (c *scheduleCache) lookup(ctx context.Context) schedules {
	return func(ref string) (*schedule.Schedule, error) { return c.get(ctx, ref) }
}

// fetchSchedules reads every Schedule the catalog has, as the plugin.
func (s *server) fetchSchedules(ctx context.Context) (map[string]scheduleEntry, error) {
	out := map[string]scheduleEntry{}
	err := s.listEntities(ctx, scheduleKind, "", func(b json.RawMessage) {
		var e struct {
			Metadata struct {
				Name      string `json:"name"`
				Namespace string `json:"namespace"`
			} `json:"metadata"`
			Spec map[string]any `json:"spec"`
		}
		if json.Unmarshal(b, &e) != nil {
			return
		}
		ref := scheduleKind + ":" + e.Metadata.Namespace + "/" + e.Metadata.Name
		sc, err := schedule.Parse(e.Spec)
		if err != nil {
			err = fmt.Errorf("schedule %s cannot be used: %v", ref, err)
		}
		out[ref] = scheduleEntry{sc, err}
	})
	return out, err
}
