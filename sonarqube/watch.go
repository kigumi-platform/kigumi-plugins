package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/audit"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/controller"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/facts"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/findings"
)

const (
	pageSize = 100 // the most catalog.v1 gives at once
	// reindexEvery is how often every entity is read again: no event tells
	// that the plugin may now read one, or what one refers to.
	reindexEvery = 10 * time.Minute
	// everything is the controller's key for every entity the rules select.
	everything = "*"
)

// The conditions admins see besides Configured.
const (
	condReachable = "SonarQubeReachable"
	condToken     = "TokenValid"
	condWatching  = "Watching"

	// expiresSoon is how long before its end a token is told of.
	expiresSoon = 14 * 24 * time.Hour
)

// How an entity's project was found; also the metric's results.
const (
	found     = "found"
	missing   = "missing"   // not there, or not this entity's
	unmatched = "unmatched" // the rule gives no project, such as for an empty field
)

// entry is what the index holds of an entity a rule selects. What people and
// contracts are told is made of the entity as it is then: the index tells
// whose project changed, and how the rules do.
type entry struct {
	target    *target // nil when the rule gives none
	why       string  // then
	annotated bool
}

type index struct {
	mu      sync.Mutex
	entries map[string]*entry
	pending map[string]string // who was asked about before its project was read, and which
	ready   bool              // every entity was read once
}

func (x *index) reset() {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.entries, x.pending, x.ready = map[string]*entry{}, map[string]string{}, false
}

func (x *index) get(ref string) *entry {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.entries[ref]
}

// put holds en for ref, nil for nothing any more, and answers what it held.
func (x *index) put(ref string, en *entry) *entry {
	x.mu.Lock()
	old := x.entries[ref]
	if en == nil {
		delete(x.entries, ref)
	} else {
		x.entries[ref] = en
	}
	x.mu.Unlock()
	return old
}

// connect makes what talks to core on its own account, before a config
// starts what uses it.
func (s *server) connect(core string) {
	s.core = core
	s.events = events.NewPublisher(s.core, s.coreToken)
	s.status = catalog.NewStatusReporter(s.core, s.coreToken)
	s.audit = audit.New(s.core, s.coreToken)
	s.entities = controller.New("entities", s.reconcile, controller.Options{MaxBackoff: 30 * time.Second})
	s.catalogWatch = catalog.NewWatcher(s.core, s.coreToken, catalog.WatcherOptions{})
	s.catalogWatch.On(nil, func(c catalog.Change) {
		if c.Name == "" {
			s.entities.Enqueue(everything) // which changed isn't told
			return
		}
		s.entities.Enqueue(strings.ToLower(c.Ref()))
	})
	// A webhook reaches one replica, and each reads at a time of its own:
	// they tell each other.
	s.projectWatch = events.NewInformer(core, s.coreToken, events.InformerOptions{Name: "projects", Types: []string{s.projectChanged()}, Resync: -1,
		List: func(context.Context) error { return nil },
		OnEvent: func(ev events.Received) {
			id, key, _ := strings.Cut(ev.Subject, "/")
			if st := s.settings.Load(); st != nil && st.servers[id] != nil {
				st.servers[id].again(key)
			}
		}})
}

// watch keeps the index as the catalog has the entities, publishes the
// contracts' events for those whose project changed, and reports how the
// annotations and the servers do, until ctx ends.
func (s *server) watch(ctx context.Context) {
	go s.events.Run(ctx)
	go s.status.Run(ctx)
	go s.entities.Run(ctx)
	go s.catalogWatch.Run(ctx)
	go s.projectWatch.Run(ctx)
	go s.audit.Run(ctx)
	go s.refused.run(ctx, s)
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
		s.drop(ref)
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
	return controller.Result{}, s.hold(st, r, ref, full)
}

// drop forgets an entity that is gone, or that no rule selects any more.
func (s *server) drop(ref string) {
	old := s.index.put(ref, nil)
	if old == nil {
		return
	}
	if old.target != nil && old.target.allowed {
		old.target.server.unuse(old.target.key, ref)
	}
	s.status.Clear(ref)
	s.tell(ref)
}

// hold puts the entity in the index, or takes it out when no rule selects
// it, and tells whoever watches it when that gives it another project.
func (s *server) hold(st *settings, r *rule, ref string, full json.RawMessage) error {
	if r == nil {
		s.drop(ref)
		return nil
	}
	e, err := entityOf(full)
	if err != nil {
		return err
	}
	en := &entry{annotated: s.annotation(e) != ""}
	en.target, en.why = s.target(st, r, e)
	old := s.index.put(ref, en)
	if old == nil || !en.target.same(old.target) {
		if old != nil && old.target != nil && old.target.allowed {
			old.target.server.unuse(old.target.key, ref)
		}
		if en.target != nil && en.target.allowed {
			en.target.server.use(en.target.key, ref)
		}
		if old != nil {
			s.tell(ref)
		}
	}
	s.report(ref, en)
	return nil
}

// report tells the entity's page how its annotation does. Without one, the
// entity may just have no project.
func (s *server) report(ref string, en *entry) {
	if !en.annotated {
		s.status.Clear(ref)
		return
	}
	c := catalog.Condition{Type: catalog.ConditionReady, Status: "False", Severity: catalog.SeverityWarning, Reason: "ProjectInvalid", Message: en.why}
	if en.target != nil {
		switch h := en.target.look(); {
		case h.data != nil:
			c = catalog.Condition{Type: catalog.ConditionReady, Status: "True", Reason: "ProjectFound", Message: "Its code quality comes from the project " + clip(en.target.key, 300) + "."}
		case h.missing:
			c.Reason, c.Message = "ProjectNotFound", en.target.notFound()+" Check the key, and ask your platform team which are allowed."
		default:
			return // not known yet
		}
	}
	s.status.Report(ref, c)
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
				if err := s.hold(st, r, ref, raw); err != nil {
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
	s.index.mu.Lock()
	refs := slices.Collect(maps.Keys(s.index.entries))
	s.index.ready = true
	s.index.mu.Unlock()
	for _, ref := range refs {
		if !seen[ref] {
			s.drop(ref)
		}
	}
	return controller.Result{RequeueAfter: reindexEvery}, nil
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

// projectRead tells whoever watches the project's entities when it changed,
// and those that were asked about while it was not known.
func (s *server) projectRead(v *sonarServer, key string, ok, changed bool) {
	id := v.id + "/" + key
	if changed && s.events != nil {
		s.events.Publish(events.Event{Type: s.projectChanged(), Subject: id})
	}
	refs := v.usedBy(key)
	var tell []string
	if ok {
		s.index.mu.Lock()
		for ref, of := range s.index.pending {
			if of == id {
				tell = append(tell, ref)
				delete(s.index.pending, ref)
			}
		}
		s.index.mu.Unlock()
	}
	if changed {
		tell = refs
	}
	s.tell(tell...)
	for _, ref := range refs {
		if en := s.index.get(ref); en != nil {
			s.report(ref, en)
		}
	}
}

// tell publishes the contracts' events for refs.
func (s *server) tell(refs ...string) {
	st := s.settings.Load()
	if s.events == nil || st == nil || len(refs) == 0 {
		return
	}
	if st.findings {
		for _, ref := range refs {
			s.events.Publish(events.Event{Type: findings.Changed, Subject: ref})
		}
	}
	if st.quality {
		s.events.Publish(facts.ChangedEvents(refs)...)
	}
}

// note sets the conditions and the metrics.
func (s *server) note() {
	st := s.settings.Load()
	if st == nil {
		return
	}
	var down, ends []string
	expired := false
	for _, id := range st.order {
		v := st.servers[id]
		v.mu.Lock()
		err, read, total := v.lastErr, 0, len(v.projects)
		var last time.Time
		for _, h := range v.projects {
			if h.data != nil {
				read++
			}
			if h.at.After(last) {
				last = h.at
			}
		}
		v.mu.Unlock()
		s.m.projects.WithLabelValues(id).Set(float64(read))
		if total > 0 && (err != nil || !last.IsZero()) {
			up := 1.0
			if err != nil {
				up = 0
				down = append(down, id+": "+err.Error())
			}
			s.m.up.WithLabelValues(id).Set(up)
		}
		if !last.IsZero() {
			s.m.read.WithLabelValues(id).Set(float64(last.Unix()))
		}
		if until := v.client.expiry(); !until.IsZero() {
			s.m.expires.WithLabelValues(id).Set(float64(until.Unix()))
			if left := until.Sub(s.now()); left <= 0 {
				expired = true
				ends = append(ends, id+": the token has expired")
			} else if left < expiresSoon {
				ends = append(ends, id+": the token expires on "+until.UTC().Format("2006-01-02"))
			}
		} else {
			s.m.expires.DeleteLabelValues(id)
		}
	}
	if len(down) > 0 {
		s.health.Set(condReachable, false, "NotReachable", clip(strings.Join(down, "; "), 1000))
	} else {
		s.health.Set(condReachable, true, "Reachable", "")
	}
	switch {
	case expired:
		s.health.Set(condToken, false, "Expired", clip(strings.Join(ends, "; "), 1000))
	case len(ends) > 0:
		s.health.Set(condToken, false, "ExpiresSoon", clip(strings.Join(ends, "; "), 1000)+". Make a new one and put it in its file")
	default:
		s.health.Set(condToken, true, "Valid", "")
	}
	if s.catalogWatch != nil {
		if s.catalogWatch.Live() {
			s.health.Set(condWatching, true, "Live", "")
		} else {
			s.health.Set(condWatching, false, "NotWatching", "changes to entities can't be heard now, so they show later")
		}
	}
	s.index.mu.Lock()
	all, ready := maps.Clone(s.index.entries), s.index.ready
	s.index.mu.Unlock()
	if !ready {
		return
	}
	counts := map[string]int{found: 0, missing: 0, unmatched: 0}
	for _, en := range all {
		if en.target == nil {
			counts[unmatched]++
			continue
		}
		switch h := en.target.look(); {
		case h.data != nil:
			counts[found]++
		case h.missing:
			counts[missing]++
		}
	}
	for how, n := range counts {
		s.m.entities.WithLabelValues(how).Set(float64(n))
	}
}
