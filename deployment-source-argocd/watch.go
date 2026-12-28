package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/controller"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
)

// deploymentChanged is deployment-source.v1's own event type, which the
// plugin publishes for the tabs that show what it answers.
const deploymentChanged = "deployment-source.deployment.changed.v1"

const (
	// maxEventTo is core's limit of who one event is to.
	maxEventTo = 500
	pageSize   = 100 // the most catalog.v1 gives at once
	// everything is the controller's key for every entity the rules select.
	everything = "*"
)

// The conditions admins see besides Configured.
const (
	condReachable    = "ArgoCDReachable"
	condApplications = "ApplicationsFound"
	condWatching     = "Watching"
)

// entry is what the index holds of an entity a rule selects. An answer is
// never made of it, but of the entity as it is then: the index tells which
// entities an Application's change concerns, and how the rules do.
type entry struct {
	target *target
	owners []string
	parent string // what it is an instance of, whose grid shows it
}

// index are the entities the rules select, by ref, and the refs by the
// Application's name, per server.
type index struct {
	mu      sync.RWMutex
	entries map[string]entry
	byApp   map[string]map[string]bool // server id/name -> refs
	ready   bool                       // every entity was read once
}

func (x *index) put(ref string, e entry) (old entry, had bool) {
	x.mu.Lock()
	defer x.mu.Unlock()
	old, had = x.drop(ref)
	x.entries[ref] = e
	if e.target != nil {
		k := appKey(e.target.server, e.target.name)
		if x.byApp[k] == nil {
			x.byApp[k] = map[string]bool{}
		}
		x.byApp[k][ref] = true
	}
	return old, had
}

// drop forgets ref; x.mu is held.
func (x *index) drop(ref string) (entry, bool) {
	old, had := x.entries[ref]
	if had && old.target != nil {
		k := appKey(old.target.server, old.target.name)
		if delete(x.byApp[k], ref); len(x.byApp[k]) == 0 {
			delete(x.byApp, k)
		}
	}
	delete(x.entries, ref)
	return old, had
}

func (x *index) forget(ref string) (entry, bool) {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.drop(ref)
}

func (x *index) reset() {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.entries, x.byApp, x.ready = map[string]entry{}, map[string]map[string]bool{}, false
}

// of are the entities the Application's name concerns.
func (x *index) of(srv *argoServer, name string) map[string]entry {
	x.mu.RLock()
	defer x.mu.RUnlock()
	out := map[string]entry{}
	for ref := range x.byApp[appKey(srv, name)] {
		out[ref] = x.entries[ref]
	}
	return out
}

func (x *index) all() (map[string]entry, bool) {
	x.mu.RLock()
	defer x.mu.RUnlock()
	return maps.Clone(x.entries), x.ready
}

func appKey(srv *argoServer, name string) string { return srv.id + "/" + name }

// connect makes what talks to core on its own account, before a config
// starts what uses it.
func (s *server) connect(core string) {
	s.core = core
	s.events = events.NewPublisher(s.core, s.coreToken)
	s.status = catalog.NewStatusReporter(s.core, s.coreToken)
	s.entities = controller.New("entities", s.reconcile, controller.Options{MaxBackoff: 30 * time.Second})
	s.catalogWatch = catalog.NewWatcher(s.core, s.coreToken, catalog.WatcherOptions{})
	s.catalogWatch.On(nil, func(c catalog.Change) {
		if c.Name == "" {
			s.entities.Enqueue(everything) // which changed isn't told
			return
		}
		s.entities.Enqueue(strings.ToLower(c.Ref()))
	})
}

// watch keeps the index as the catalog has the entities, publishes the
// contract's event for those an Application's change concerns, and reports
// how the annotations and the servers do, until ctx ends.
func (s *server) watch(ctx context.Context) {
	go s.events.Run(ctx)
	go s.status.Run(ctx)
	go s.entities.Run(ctx)
	go s.catalogWatch.Run(ctx)
	s.entities.Enqueue(everything)
	go func() {
		t := time.NewTicker(noteEvery)
		defer t.Stop()
		for {
			s.note()
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
}

// noteEvery is how often the conditions and metrics are set.
var noteEvery = 5 * time.Second

// reconcile reads one entity again, or all of them.
func (s *server) reconcile(ctx context.Context, ref string) (controller.Result, error) {
	st := s.settings.Load()
	if st == nil {
		return controller.Result{RequeueAfter: time.Second}, nil
	}
	if ref == everything {
		return s.reindex(ctx, st)
	}
	if !refRE.MatchString(ref) || !slices.ContainsFunc(st.rules, func(r rule) bool { return r.match.MayMatchRef(ref) }) {
		return controller.Result{}, nil
	}
	full, err := s.catalog().ReadAsPlugin(ctx, ref)
	if isGone(err) {
		if _, had := s.index.forget(ref); had {
			s.status.Clear(ref)
		}
		return controller.Result{}, nil
	}
	if err != nil {
		return controller.Result{}, err
	}
	r, err := s.ruleFor(ctx, st, full)
	if err != nil {
		return controller.Result{}, err
	}
	if s.settings.Load() != st {
		return controller.Result{RequeueAfter: time.Millisecond}, nil // configured anew meanwhile
	}
	return controller.Result{}, s.hold(st, r, ref, full, true)
}

// hold puts the entity in the index, or takes it out when no rule selects
// it, and tells whoever watches it when that changes what is answered.
func (s *server) hold(st *settings, r *rule, ref string, full json.RawMessage, tell bool) error {
	if r == nil {
		if old, had := s.index.forget(ref); had {
			s.status.Clear(ref)
			s.tell("", map[string]entry{ref: old})
		}
		return nil
	}
	e, err := entityOf(full)
	if err != nil {
		return err
	}
	en := entry{target: s.target(st, r, e), owners: related(e, "ownedBy")}
	if p := related(e, "instanceOf"); len(p) > 0 {
		en.parent = p[0]
	}
	old, had := s.index.put(ref, en)
	s.report(ref, en, strings.TrimSpace(e.Metadata.Annotations[annotationPrefix+s.name]))
	if tell && had && !same(old.target, en.target) {
		s.tell("", map[string]entry{ref: en})
	}
	return nil
}

// same is whether two targets find the same Application.
func same(a, b *target) bool {
	x, _ := a.find()
	y, _ := b.find()
	return x == y
}

// report tells the entity's page how its annotation does: only that, as an
// entity its rule finds no Application for may just not be deployed by
// Argo CD.
func (s *server) report(ref string, en entry, annotation string) {
	if annotation == "" {
		s.status.Clear(ref)
		return
	}
	if en.target != nil && en.target.server.down() != nil {
		return // not known now
	}
	_, how := en.target.find()
	s.status.Report(ref, en.target.condition(clip(annotation, 320), how))
}

// reindex reads every entity the rules select, the first rule that does
// being its rule.
func (s *server) reindex(ctx context.Context, st *settings) (controller.Result, error) {
	seen := map[string]bool{}
	complete := true
	for i := range st.rules {
		r := &st.rules[i]
		cursor := ""
		for {
			page, err := s.catalog().QueryAsPlugin(ctx, catalog.Select{Selector: r.match, Limit: pageSize, Cursor: cursor})
			if errors.Is(err, catalog.ErrNoCatalog) {
				return controller.Result{RequeueAfter: 30 * time.Second}, nil
			}
			if err != nil {
				return controller.Result{}, err
			}
			complete = complete && page.Complete
			for _, raw := range page.Items {
				ref := refOf(raw)
				if ref == "" || seen[ref] {
					continue
				}
				seen[ref] = true
				if s.settings.Load() != st {
					return controller.Result{RequeueAfter: time.Millisecond}, nil
				}
				if err := s.hold(st, r, ref, raw, true); err != nil {
					slog.Warn("can't read an entity", "entity", ref, "err", err)
				}
			}
			if cursor = page.NextCursor; cursor == "" {
				break
			}
		}
	}
	if !complete {
		// The catalog still loads: what is not there yet is not gone.
		return controller.Result{RequeueAfter: catalog.DefaultRetry}, nil
	}
	all, _ := s.index.all()
	for ref := range all {
		if !seen[ref] {
			s.index.forget(ref)
			s.status.Clear(ref)
		}
	}
	s.index.mu.Lock()
	s.index.ready = true
	s.index.mu.Unlock()
	return controller.Result{}, nil
}

// refOf is the full ref of an entity as the catalog answers it.
func refOf(raw json.RawMessage) string {
	e, err := entityOf(raw)
	if err != nil {
		return ""
	}
	ns := e.Metadata.Namespace
	if ns == "" {
		ns = "default"
	}
	ref := strings.ToLower(entitymatch.KindRef(e.APIVersion, e.Kind) + ":" + ns + "/" + e.Metadata.Name)
	if !refRE.MatchString(ref) {
		return ""
	}
	return ref
}

// appChanged tells whoever watches the entities a is the Application of,
// and reports their annotations' state, which a new or a deleted
// Application changes.
func (s *server) appChanged(srv *argoServer, a *application) {
	about := map[string]entry{}
	for ref, en := range s.index.of(srv, a.key().name) {
		if en.target.namespace != "" && en.target.namespace != a.key().namespace {
			continue
		}
		about[ref] = en
		if en.target.annotated {
			_, how := en.target.find()
			s.status.Report(ref, en.target.condition(en.target.String(), how))
		}
	}
	s.tell(srv.id+"|"+a.Metadata.UID+"|"+a.Metadata.ResourceVersion, about)
}

func (t *target) String() string {
	if t.namespace == "" {
		return t.name
	}
	return t.namespace + "/" + t.name
}

// serverLoaded reports the annotations' state once the Applications are
// there to tell it.
func (s *server) serverLoaded(srv *argoServer) {
	all, _ := s.index.all()
	for ref, en := range all {
		if en.target != nil && en.target.server == srv && en.target.annotated {
			_, how := en.target.find()
			s.status.Report(ref, en.target.condition(en.target.String(), how))
		}
	}
}

// tell publishes the contract's event for each of the entities, and for an
// instance its component, whose grid shows it, to their owners; whoever
// else watches sees the change at the tab's next poll. what names the
// change: every replica tells of it, and a receiver knows by the event's
// id that it is the same. It never blocks.
func (s *server) tell(what string, about map[string]entry) {
	if s.events == nil || len(about) == 0 {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*catalogTimeout)
		defer cancel()
		to := map[string][]string{}
		for ref, en := range about {
			to[ref] = addNew(to[ref], en.owners...)
			if en.parent == "" {
				continue
			}
			to[en.parent] = addNew(to[en.parent], en.owners...)
			if full, err := s.catalog().ReadAsPlugin(ctx, en.parent); err == nil {
				if e, err := entityOf(full); err == nil {
					to[en.parent] = addNew(to[en.parent], related(e, "ownedBy")...)
				}
			}
		}
		var evs []events.Event
		for _, ref := range slices.Sorted(maps.Keys(to)) {
			if len(to[ref]) == 0 {
				continue
			}
			slices.Sort(to[ref])
			ev := events.Event{Type: deploymentChanged, Subject: ref, To: to[ref][:min(len(to[ref]), maxEventTo)]}
			if what != "" {
				sum := sha256.Sum256([]byte(what + "|" + ref))
				ev.ID = hex.EncodeToString(sum[:16])
			}
			evs = append(evs, ev)
		}
		s.events.Publish(evs...)
	}()
}

// note sets the conditions and the metrics.
func (s *server) note() {
	st := s.settings.Load()
	if st == nil {
		return
	}
	var down, empty []string
	for _, id := range st.order {
		srv := st.servers[id]
		err, n := srv.down(), srv.count()
		srv.mu.RLock()
		loading := !srv.read && srv.err == nil
		streaming, last := srv.err == nil && srv.read, srv.lastSync
		srv.mu.RUnlock()
		up := 0.0
		switch {
		case err == nil:
			up = 1
			if n == 0 {
				empty = append(empty, id)
			}
		case !loading:
			down = append(down, id+": "+err.Error())
		}
		s.m.up.WithLabelValues(id).Set(up)
		s.m.apps.WithLabelValues(id).Set(float64(n))
		s.m.watching.WithLabelValues(id).Set(b2f(streaming))
		if !last.IsZero() {
			s.m.synced.WithLabelValues(id).Set(float64(last.Unix()))
		}
	}
	if len(down) > 0 {
		s.health.Set(condReachable, false, "NotReachable", clip(strings.Join(down, "; "), 1000))
	} else {
		s.health.Set(condReachable, true, "Reachable", "")
	}
	if len(empty) > 0 {
		s.health.Set(condApplications, false, "NoApplications", "no applications can be read from "+strings.Join(empty, ", ")+": check that its token has the permission applications, get")
	} else {
		s.health.Set(condApplications, true, "Found", "")
	}
	if s.catalogWatch != nil {
		if s.catalogWatch.Live() {
			s.health.Set(condWatching, true, "Live", "")
		} else {
			s.health.Set(condWatching, false, "NotWatching", "changes to entities can't be heard now, so open tabs update at their next poll")
		}
	}
	all, ready := s.index.all()
	if !ready {
		return
	}
	counts := map[string]int{found: 0, missing: 0, ambiguous: 0, unmatched: 0}
	for _, en := range all {
		if en.target != nil && en.target.server.down() != nil {
			continue
		}
		_, how := en.target.find()
		counts[how]++
	}
	for how, n := range counts {
		s.m.entities.WithLabelValues(how).Set(float64(n))
	}
}

func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}
