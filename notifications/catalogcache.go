package main

import (
	"context"
	"time"
)

// catalogWait is how long after the plugin starts a send waits, with 503,
// for the catalog to have read every source and the channels to answer
// completely; after it, the hub routes with what it has.
const catalogWait = 2 * time.Minute

// routingKnown reports whether what the hub routes by is complete: the
// policies and schedules, so a group or schedule missing is missing, not
// in a source the catalog has not read yet (a complete catalog also has
// every group's members and every person's address), and the channels,
// so a channel or destination missing is not one still starting or
// loading.
func (s *server) routingKnown(ctx context.Context) bool {
	_, policies := s.policies.Load(ctx)
	_, schedules := s.schedules.Load(ctx)
	return policies && schedules && s.channels.known(ctx)
}

// clock is s.now, for the caches, as tests replace it.
func (s *server) clock() time.Time { return s.now() }
