package main

import (
	"context"
	"time"
)

// catalogWait is how long after the plugin starts a send waits, with 503,
// for the catalog to have read every source; after it, the hub routes with
// what the catalog has.
const catalogWait = 2 * time.Minute

// catalogKnown reports whether the policies and schedules the hub routes
// by are complete answers, so a group or schedule missing is missing, not
// in a source the catalog has not read yet. A complete catalog also has
// every group's members and every person's address.
func (s *server) catalogKnown(ctx context.Context) bool {
	_, policies := s.policies.Load(ctx)
	_, schedules := s.schedules.Load(ctx)
	return policies && schedules
}

// clock is s.now, for the caches, as tests replace it.
func (s *server) clock() time.Time { return s.now() }
