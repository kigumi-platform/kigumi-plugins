package eventlog

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

// Core's limits: publishBatch events and about publishBytes of them in one
// call, MaxData bytes of data in one event.
const (
	publishBatch = 500
	publishBytes = 512 << 10
	MaxData      = 16 << 10
	// lookEvery is how often the publishing replica looks for events
	// another took. On SQLite there is no other.
	lookEvery = 2 * time.Second
)

// PublishOptions are told how publishing goes; each can be nil.
type PublishOptions struct {
	// State is told that everything is published (nil), or what core
	// answered when events have to wait.
	State func(waits error)
	// Published is told of each event core took, Skipped of each it
	// refused as wrong, which is only kept.
	Published, Skipped func(Event)
	// Shorten answers less data for an event with more than MaxData.
	// Core refuses it otherwise.
	Shorten func(Event) json.RawMessage
}

// Publish sends events to core in order, while no other replica does, until
// ctx ends, and counts them
// published only once core took them: a plugin stopped between Append and
// that publishes them when it starts again. Subscribers take each event
// once, by its id, so one sent twice is one event.
func (l *Log) Publish(ctx context.Context, p *events.Publisher, o PublishOptions) {
	all := ctx
	l.db.Lead(ctx, "eventlog", func(ctx context.Context) {
		l.publish(ctx, p, o)
		if o.State != nil && all.Err() == nil {
			o.State(nil) // another replica's to tell now
		}
	})
}

func (l *Log) publish(ctx context.Context, p *events.Publisher, o PublishOptions) {
	idle := time.Minute
	if l.db.Engine() == store.Postgres {
		idle = lookEvery
	}
	state := func(err error) {
		if o.State != nil {
			o.State(err)
		}
	}
	backoff := time.Second
	most := publishBatch
	for ctx.Err() == nil {
		evs, err := l.unpublished(ctx, most, publishBytes)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			state(err)
			select {
			case <-ctx.Done():
			case <-time.After(backoff):
			}
			backoff = min(backoff*2, time.Minute)
			continue
		}
		if len(evs) == 0 {
			state(nil)
			select {
			case <-ctx.Done():
			case <-l.wake:
			case <-time.After(idle):
			}
			continue
		}
		out := make([]events.Event, len(evs))
		for i, e := range evs {
			t := e.Time
			out[i] = events.Event{ID: e.ID, Type: e.Type, Subject: e.Subject, Time: &t, Data: e.Data}
			if len(e.Data) > MaxData && o.Shorten != nil {
				out[i].Data = o.Shorten(e)
			}
		}
		err = p.Send(ctx, out...)
		var refused *events.RefusedError
		switch {
		case errors.As(err, &refused):
			// One of them is wrong, by core: it takes all or none, so they
			// go in halves until the one is alone. Holding that one back
			// would hold back every event after.
			if len(evs) > 1 {
				most = len(evs) / 2
				continue
			}
			slog.Error("core refused an event; it isn't published", "err", err, "event", evs[0].ID, "type", evs[0].Type)
			if o.Skipped != nil {
				o.Skipped(evs[0])
			}
			most = publishBatch
		case err != nil:
			if ctx.Err() != nil {
				return
			}
			state(err)
			select {
			case <-ctx.Done():
			case <-time.After(max(backoff, events.RetryAfter(err))):
			}
			backoff = min(backoff*2, time.Minute)
			continue
		default:
			if o.Published != nil {
				for _, e := range evs {
					o.Published(e)
				}
			}
			most = min(most*2, publishBatch)
		}
		backoff = time.Second
		if err := l.markPublished(context.WithoutCancel(ctx), evs[len(evs)-1].Seq); err != nil {
			slog.Error("can't save how far events are published; some may be published again", "err", err)
		}
	}
}
