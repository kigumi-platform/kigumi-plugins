package catalog

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
)

// EntityChanged is the type of the catalog's event that entities changed,
// as the catalog plugin publishes it under its default name. A plugin
// that watches it lists it in its manifest's events.subscribes.
const EntityChanged = "catalog.entity.changed.v1"

// The kinds of Change.
const (
	Created = "created"
	Updated = "updated"
	Deleted = "deleted"
	// Many is more than the catalog tells one by one: list the kind again.
	Many = "many"
	// Relist is the Watcher's own: it may have missed changes, as when it
	// starts, after core restarted or on its resync, so list again
	// whatever kind.
	Relist = "relist"
)

// Change is a change the catalog told of: a hint to read again, never the
// entity itself.
type Change struct {
	// Kind is the kind ref, such as component or policy.rbac.kigumi;
	// KindName the kind as entities spell it, such as Component or Policy.
	// Both are empty for Relist.
	Kind      string `json:"kind"`
	KindName  string `json:"kindName"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Change    string `json:"change"`
	// TraceParent is the trace of the work that changed the entity, as
	// the event carried it, or "": a handler that queues work for it
	// carries it on (see Context and controller's EnqueueTraced), so that
	// work joins the trace.
	TraceParent string `json:"-"`
}

// Context is ctx with the change's trace, as events.Received's.
func (c Change) Context(ctx context.Context) context.Context {
	return logs.WithTraceParent(ctx, c.TraceParent)
}

// Ref is the entity's ref, kind:namespace/name, or "" for Many and
// Relist.
func (c Change) Ref() string {
	if c.Name == "" {
		return ""
	}
	return c.Kind + ":" + c.Namespace + "/" + c.Name
}

// Of reports whether c may concern an entity of kind, as a Query names it
// (component, Component or policy.rbac.kigumi): Relist concerns every
// kind. A bare kind name matches it in every group, which at worst reads
// one kind again for nothing.
func (c Change) Of(kind string) bool {
	return c.Change == Relist || kind == "" || strings.EqualFold(kind, c.Kind) || strings.EqualFold(kind, c.KindName)
}

// WatcherOptions say what a Watcher watches.
type WatcherOptions struct {
	// Type is the event type; "" is EntityChanged. A catalog configured
	// under another name publishes <name>.entity.changed.v1.
	Type string
	// Resync is how often it calls every handler with Relist by itself;
	// 0 is events.DefaultResync.
	Resync time.Duration
	// HTTP watches; it must have no Timeout. Nil is a client without one.
	HTTP *http.Client
	Log  *slog.Logger
}

// Watcher hears the catalog's entity changes through core's event hub and
// calls the handlers registered for their kinds, so a plugin learns of a
// change in moments rather than when its cache expires. Events are hints:
// a handler reads the catalog again, and keeps its own periodic reading
// too, which heals any it missed. Register with On or Cache.Watch, then
// run Run.
type Watcher struct {
	inf *events.Informer

	mu       sync.Mutex
	handlers []handler
}

type handler struct {
	kinds []string
	fn    func(Change)
}

// NewWatcher makes a Watcher for core (KIGUMI_CORE) and token
// (KIGUMI_TOKEN).
func NewWatcher(core, token string, opts WatcherOptions) *Watcher {
	w := &Watcher{}
	typ := opts.Type
	if typ == "" {
		typ = EntityChanged
	}
	log := opts.Log
	if log == nil {
		log = slog.Default()
	}
	w.inf = events.NewInformer(core, token, events.InformerOptions{
		Name:   "catalog",
		Types:  []string{typ},
		Resync: opts.Resync,
		HTTP:   opts.HTTP,
		Log:    log,
		List: func(context.Context) error {
			w.tell(Change{Change: Relist})
			return nil
		},
		OnEvent: func(ev events.Received) {
			var c Change
			if json.Unmarshal(ev.Data, &c) != nil || c.Change == "" {
				c = Change{Change: Relist} // a change it cannot read: read everything again
			}
			c.TraceParent = ev.TraceParent
			w.tell(c)
		},
	})
	return w
}

// On calls fn with each change that may concern one of kinds (as a Query
// names them; none is every kind), and with Relist. fn runs on the
// Watcher's goroutine, in order: it must not block long, so it marks
// something to read again, or queues a key.
func (w *Watcher) On(kinds []string, fn func(Change)) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.handlers = append(w.handlers, handler{kinds, fn})
}

func (w *Watcher) tell(c Change) {
	w.mu.Lock()
	hs := append([]handler(nil), w.handlers...)
	w.mu.Unlock()
	for _, h := range hs {
		if len(h.kinds) == 0 || anyKind(c, h.kinds) {
			h.fn(c)
		}
	}
}

func anyKind(c Change, kinds []string) bool { return slices.ContainsFunc(kinds, c.Of) }

// Run watches until ctx ends. A nil Watcher returns at once.
func (w *Watcher) Run(ctx context.Context) {
	if w == nil {
		return
	}
	w.inf.Run(ctx)
}

// Live reports whether the watch stream is open now: while it is not,
// only the handlers' own periodic reading keeps them current.
func (w *Watcher) Live() bool { return w != nil && w.inf.Live() }

// Watch has the cache read the catalog again at its next Load after any
// change that may concern one of kinds, as Invalidate does. A nil w does
// nothing, leaving the cache to its TTL.
func (c *Cache[T]) Watch(w *Watcher, kinds ...string) {
	if w == nil {
		return
	}
	w.On(kinds, func(Change) { c.Invalidate() })
}

// Invalidate has the next Load read the catalog again, keeping what the
// cache holds until then, so a failed read loses nothing. It never waits,
// not even on a Load in flight: one read since starts after it.
func (c *Cache[T]) Invalidate() { c.stale.Store(true) }
