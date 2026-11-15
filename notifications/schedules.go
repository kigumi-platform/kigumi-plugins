package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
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

// scheduleCache holds the catalog's schedules by ref.
type scheduleCache struct {
	catalog.Cache[map[string]scheduleEntry]
}

func newScheduleCache(s *server) *scheduleCache {
	return &scheduleCache{catalog.Cache[map[string]scheduleEntry]{What: "schedules", TTL: schedulesTTL, Now: s.clock, Fetch: s.fetchSchedules}}
}

// get answers the schedule ref names, or why it cannot be used: the
// catalog has none of that name, or the catalog says it is wrong; or,
// while the catalog has not read every source, that whether it has one
// is not known.
func (c *scheduleCache) get(ctx context.Context, ref string) (*schedule.Schedule, error) {
	m, complete := c.Load(ctx)
	e, ok := m[ref]
	switch {
	case ok:
		return e.s, e.err
	case !complete:
		return nil, resolveErr(errScheduleUnknown, "the catalog has not read every source yet, so whether it has schedule %s is not known", ref)
	}
	return nil, resolveErr(errNoSchedule, "the catalog has no schedule %s", ref)
}

// lookup is get for ctx, as policies ask for schedules.
func (c *scheduleCache) lookup(ctx context.Context) schedules {
	return func(ref string) (*schedule.Schedule, error) { return c.get(ctx, ref) }
}

// fetchSchedules reads every Schedule the catalog has, as the plugin, and
// whether the catalog's answer is complete.
func (s *server) fetchSchedules(ctx context.Context) (map[string]scheduleEntry, bool, error) {
	out := map[string]scheduleEntry{}
	complete, err := s.catalog.List(ctx, catalog.Query{Kind: scheduleKind}, "", func(b json.RawMessage) {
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
	if errors.Is(err, catalog.ErrNoCatalog) {
		return out, true, nil // nothing to route by
	}
	return out, complete, err
}
