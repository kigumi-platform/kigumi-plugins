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
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/software"
)

const (
	pageSize = 100 // the most catalog.v1 gives at once
	// maxWithout bounds what is kept of entities without software.
	maxWithout = 200_000
	// reindexEvery is how often every entity is read again: no event tells
	// that the plugin may now read one, or what one refers to.
	reindexEvery = 10 * time.Minute
	// everything is the controller's key for every entity the rules select.
	everything = "*"
)

// The conditions admins see besides Configured.
const (
	condReachable = "PrometheusReachable"
	condQueries   = "QueriesAnswered"
	condWatching  = "Watching"
)

// entry is what the index holds of an entity a rule selects. An answer is
// never made of it, but of the entity as it is then: the index tells whose
// software changed, and how the rules do.
type entry struct {
	target    *target // nil when the rule gives none
	why       string  // then
	annotated bool
	// told is the software last known, "" for none yet.
	told string
}

type index struct {
	mu      sync.Mutex
	entries map[string]*entry
	pending map[string]bool // who was asked about before their metrics were read
	// without are those that were asked about when they had no software, or
	// couldn't be read. Whoever asked is told when they have. A new config
	// can be why, so it outlives one.
	without map[string]bool
	ready   bool // every entity was read once
}

func (x *index) reset() {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.entries, x.pending, x.ready = map[string]*entry{}, map[string]bool{}, false
	if x.without == nil {
		x.without = map[string]bool{}
	}
}

// hadNone notes that ref was asked about, and had no software.
func (x *index) hadNone(ref string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if len(x.without) < maxWithout {
		x.without[ref] = true
	}
}

func (x *index) forget(ref string) bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	had := x.entries[ref] != nil
	delete(x.entries, ref)
	delete(x.without, ref)
	return had
}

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
// contract's event for those whose software changed, and reports how the
// annotations and the servers do, until ctx ends.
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

func (s *server) drop(ref string) {
	if s.index.forget(ref) {
		s.status.Clear(ref)
	}
}

// hold puts the entity in the index, or takes it out when no rule selects
// it, and tells whoever watches it when that changes its software.
func (s *server) hold(st *settings, r *rule, ref string, full json.RawMessage) error {
	if r == nil {
		if s.index.forget(ref) {
			s.status.Clear(ref)
			s.tell(ref, "")
		}
		return nil
	}
	e, err := entityOf(full)
	if err != nil {
		return err
	}
	en := &entry{annotated: strings.TrimSpace(e.Metadata.Annotations[annotationPrefix+s.name]) != ""}
	en.target, en.why = s.target(st, r, e)
	s.index.mu.Lock()
	if old := s.index.entries[ref]; old != nil {
		en.told = old.told
	}
	s.index.entries[ref] = en
	s.index.mu.Unlock()
	s.look(ref, en)
	return nil
}

// look works out en's software again: it tells whoever watches the entity
// of a change, and the entity's page how its annotation does.
func (s *server) look(ref string, en *entry) {
	cond, conclusive := catalog.Condition{Type: catalog.ConditionReady, Status: "False", Severity: catalog.SeverityWarning, Reason: "LabelsInvalid", Message: en.why}, true
	if en.target != nil {
		parts, _, f := en.target.parts(s.now())
		if conclusive = f == nil; conclusive {
			b, _ := json.Marshal(parts)
			s.index.mu.Lock()
			asked := s.index.pending[ref]
			delete(s.index.pending, ref)
			// What stopped for a moment, such as in an upgrade, is no change.
			changed := len(parts) > 0 && en.told != string(b)
			// The first time is news only to who was told of none.
			first := en.told == "" && !s.index.without[ref]
			if len(parts) > 0 {
				delete(s.index.without, ref)
			}
			if changed {
				en.told = string(b)
			}
			s.index.mu.Unlock()
			if asked || changed && !first {
				s.tell(ref, string(b))
			}
			// One message for no metrics and for those it can't show: which it
			// is would tell what other teams have.
			cond.Reason, cond.Message = "MetricsNotFound", "No metrics with "+clip(en.target.String(), 300)+" were found that this entity can show. Check the labels, and ask your platform team which are allowed."
			if len(parts) > 0 {
				cond = catalog.Condition{Type: catalog.ConditionReady, Status: "True", Reason: "MetricsFound", Message: "Its version comes from the metrics with " + clip(en.target.String(), 300) + "."}
			}
		}
	}
	switch {
	case !en.annotated:
		// An entity its rule finds nothing for may just not be measured.
		s.status.Clear(ref)
	case conclusive:
		s.status.Report(ref, cond)
	}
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

// serverRead looks at the entities of a server again after it was read.
func (s *server) serverRead(p *promServer) {
	s.index.mu.Lock()
	all := maps.Clone(s.index.entries)
	s.index.mu.Unlock()
	for ref, en := range all {
		if en.target != nil && en.target.server == p {
			s.look(ref, en)
		}
	}
}

// tell publishes the contract's event for ref. Every replica does: by the
// event's id a receiver knows that it is the same.
func (s *server) tell(ref, what string) {
	if s.events == nil {
		return
	}
	sum := sha256.Sum256([]byte(ref + "|" + what + "|" + s.now().UTC().Format("2006-01-02T15")))
	s.events.Publish(events.Event{ID: hex.EncodeToString(sum[:16]), Type: software.Changed, Subject: ref})
}

// note sets the conditions and the metrics.
func (s *server) note() {
	st := s.settings.Load()
	if st == nil {
		return
	}
	var down, wrong []string
	for _, id := range st.order {
		p := st.servers[id]
		p.mu.RLock()
		tried, results := p.tried, maps.Clone(p.results)
		p.mu.RUnlock()
		if !tried {
			continue
		}
		up, oldest := 1.0, time.Time{}
		for _, q := range p.queries {
			r := results[q]
			if r == nil {
				continue
			}
			s.m.series.WithLabelValues(id, q.software).Set(float64(len(r.series)))
			if oldest.IsZero() || r.at.Before(oldest) {
				oldest = r.at
			}
			e := (*promError)(nil)
			switch {
			case r.err != nil && errors.As(r.err, &e) && e.status != 400 && e.status != 422:
				if up == 1 {
					down = append(down, id+": "+r.err.Error())
				}
				up = 0
			case r.err != nil:
				wrong = append(wrong, id+", "+q.software+": "+r.err.Error())
			case r.partial != "":
				wrong = append(wrong, id+", "+q.software+": the answer can lack some: "+r.partial)
			case r.unread > 0 && len(r.series) == 0 && q.pick == nil:
				wrong = append(wrong, id+", "+q.software+": no series has the label "+q.label)
			}
		}
		s.m.up.WithLabelValues(id).Set(up)
		if !oldest.IsZero() {
			s.m.read.WithLabelValues(id).Set(float64(oldest.Unix()))
		}
	}
	if len(down) > 0 {
		s.health.Set(condReachable, false, "NotReachable", clip(strings.Join(down, "; "), 1000))
	} else {
		s.health.Set(condReachable, true, "Reachable", "")
	}
	if len(wrong) > 0 {
		s.health.Set(condQueries, false, "QueryFailed", clip(strings.Join(wrong, "; "), 1000))
	} else {
		s.health.Set(condQueries, true, "Answered", "")
	}
	if s.catalogWatch != nil {
		if s.catalogWatch.Live() {
			s.health.Set(condWatching, true, "Live", "")
		} else {
			s.health.Set(condWatching, false, "NotWatching", "changes to entities can't be heard now, so changed software shows later")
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
		} else if parts, _, f := en.target.parts(s.now()); f == nil && len(parts) > 0 {
			counts[found]++
		} else if f == nil {
			counts[missing]++
		}
	}
	for how, n := range counts {
		s.m.entities.WithLabelValues(how).Set(float64(n))
	}
}
