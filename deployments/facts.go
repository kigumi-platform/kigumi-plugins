package main

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/facts"
)

// fact-source.v1: what the deploy tools tell of an entity and its instances,
// for scorecards. The plugin reads it as itself, through
// deployment-source.v1, so any deploy tool's plugin gives the same facts and
// policies say what may be read.

const (
	factSucceeded  = "deployments.lastSucceededAt"
	factProduction = "deployments.lastProductionAt"
	factFailing    = "deployments.failing"
	factHealthy    = "deployments.healthy"
	factInSync     = "deployments.inSync"

	// deploymentChanged is deployment-source.v1's own event.
	deploymentChanged = "deployment-source.deployment.changed.v1"
	// latest is how many deployments of a tool are looked at for the last
	// that ended.
	latest = 5
	// maxFactInstances bounds the work for one entity.
	maxFactInstances = 200
)

var factKinds = []string{"component", "instance", "resource"}

// offeredFacts are about the entity and all its instances.
func offeredFacts() []facts.Fact {
	const age = 6 * time.Hour
	return []facts.Fact{
		{Name: factSucceeded, Title: "Last deployed", Description: "When it was last deployed with success, in any environment.", Type: facts.Time, Kinds: factKinds, MaxAge: age},
		{Name: factProduction, Title: "Last deployed to production", Description: "When it was last deployed with success to an environment of the tier production.", Type: facts.Time, Kinds: factKinds, MaxAge: age},
		{Name: factFailing, Title: "Failing deployments", Description: "In how many places the latest deployment that ended has failed.", Type: facts.Number, Unit: "places", Kinds: factKinds, MaxAge: age},
		{Name: factHealthy, Title: "Healthy", Description: "Whether everything that is live is healthy, as the deploy tool sees it. Known only for a tool that watches health.", Type: facts.Boolean, Kinds: factKinds, MaxAge: age},
		{Name: factInSync, Title: "In sync", Description: "Whether everything that is live is what is declared, such as in git. Known only for a tool that compares them.", Type: facts.Boolean, Kinds: factKinds, MaxAge: age},
	}
}

// brief is what the facts read of a Deployment.
type brief struct {
	Status     string    `json:"status"`
	StartedAt  time.Time `json:"startedAt"`
	FinishedAt time.Time `json:"finishedAt"`
}

func (b *brief) at() time.Time {
	if b.FinishedAt.IsZero() {
		return b.StartedAt
	}
	return b.FinishedAt
}

// place is what facts read of one entity: where it runs, and what each
// deploy tool tells of it.
type place struct {
	environment string // the ref, "" for none
	instances   []string
	current     *brief // the newest of what is live
	failing     bool   // the latest that ended has failed
	health      tally
	sync        tally
}

// readFacts puts together what every deploy tool tells of ref and each of
// its instances. One that gives no answer, or not all of it, makes all of
// them unknown: what is missing may be the latest, or the one that failed.
func (s *server) readFacts(ctx context.Context, ref string) ([]facts.Value, []string, error) {
	providers, err := s.providers(ctx)
	if err != nil {
		return nil, nil, err
	}
	if len(providers) == 0 {
		return nil, nil, nil // no deploy tool: not known, rather than none
	}
	look := func(ref string) (*place, error) {
		return s.places.get(ref, func() (*place, error) { return s.readPlace(ctx, providers, ref) })
	}
	self, err := look(ref)
	if err != nil {
		return nil, nil, err
	}
	if len(self.instances) > maxFactInstances {
		return nil, nil, facts.Failed("It has too many instances to look at.")
	}
	of := slices.Clone(self.instances)
	var last, production *brief
	failing, health, synced := 0, tally{}, tally{}
	for i, target := range append([]string{ref}, self.instances...) {
		at := self
		if i > 0 {
			if at, err = look(target); err != nil {
				return nil, nil, err
			}
		}
		tier := ""
		if env := at.environment; env != "" {
			tier, err = s.tierOf.get(env, func() (string, error) {
				e, err := s.readAsPlugin(ctx, env)
				if err != nil {
					return "", err
				}
				return e.Spec.Tier, nil
			})
			if err != nil {
				return nil, nil, err
			}
			of = append(of, env)
		}
		if at.current != nil {
			last = newest(last, at.current)
			if tier == "production" {
				production = newest(production, at.current)
			}
		}
		if at.failing {
			failing++
		}
		health.join(at.health)
		synced.join(at.sync)
	}
	vs := []facts.Value{{Name: factFailing, Value: float64(failing)}, when(factSucceeded, last), when(factProduction, production)}
	if v, known := health.all(); known {
		vs = append(vs, facts.Value{Name: factHealthy, Value: v})
	}
	if v, known := synced.all(); known {
		vs = append(vs, facts.Value{Name: factInSync, Value: v})
	}
	return vs, of, nil
}

// readAsPlugin reads an entity as the plugin itself.
func (s *server) readAsPlugin(ctx context.Context, ref string) (*catalogEntity, error) {
	e, code, err := s.entity(ctx, "", ref)
	if code == http.StatusNotFound {
		return nil, facts.Failed("The deployments plugin can't read all of it.")
	}
	return e, err
}

func (s *server) readPlace(ctx context.Context, providers []string, ref string) (*place, error) {
	e, err := s.readAsPlugin(ctx, ref)
	if err != nil {
		return nil, err
	}
	p := &place{environment: e.Spec.Environment, instances: e.related("hasInstance")}
	if p.environment != "" && !strings.Contains(p.environment, ":") {
		p.environment = "environment:" + p.environment
	}
	said := make([]source, len(providers))
	each(len(providers), func(i int) { said[i] = s.ask(ctx, "", providers[i], ref, latest, "") })
	var ended *brief
	for _, a := range said {
		switch {
		case a.Forbidden:
			return nil, facts.Failed("The deployments plugin can't see its deployments.")
		case a.Error != "":
			return nil, facts.Away("Not every deploy tool answers: " + strings.TrimSuffix(a.Error, ".") + ".")
		case len(a.Warnings) > 0:
			return nil, facts.Away("Not every deploy tool answers: " + a.Warnings[0])
		}
		if b := readBrief(a.Current); b != nil {
			p.current = newest(p.current, b)
		}
		for _, it := range a.Items {
			if b := readBrief(it); b != nil && (b.Status == "succeeded" || b.Status == "failed") {
				ended = newest(ended, b)
				break
			}
		}
		p.health.add(a.Health, "degraded", "healthy", "progressing")
		p.sync.add(a.Sync, "out_of_sync", "synced")
	}
	p.failing = ended != nil && ended.Status == "failed"
	return p, nil
}

// memo keeps what was read, by ref: an instance is read for itself and for
// its component, and an environment for all that run in it.
type memo[T any] struct {
	mu      sync.Mutex
	kept    map[string]memoed[T]
	changes int
}

type memoed[T any] struct {
	v     T
	until time.Time
}

const (
	memoFor = 30 * time.Minute
	maxMemo = 200_000
)

func (m *memo[T]) get(ref string, read func() (T, error)) (T, error) {
	m.mu.Lock()
	k, ok := m.kept[ref]
	changes := m.changes
	m.mu.Unlock()
	now := time.Now()
	if ok && now.Before(k.until) {
		return k.v, nil
	}
	v, err := read()
	if err != nil {
		return v, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if changes == m.changes { // else it may be of before the change
		if m.kept == nil || len(m.kept) >= maxMemo {
			m.kept = map[string]memoed[T]{}
		}
		m.kept[ref] = memoed[T]{v, now.Add(memoFor)}
	}
	return v, nil
}

// forget drops ref, or everything for "".
func (m *memo[T]) forget(ref string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.changes++
	if ref == "" {
		m.kept = nil
	} else {
		delete(m.kept, ref)
	}
}

func readBrief(raw json.RawMessage) *brief {
	b := &brief{}
	if len(raw) == 0 || json.Unmarshal(raw, b) != nil || b.at().IsZero() {
		return nil
	}
	return b
}

func newest(a, b *brief) *brief {
	if a == nil || b.at().After(a.at()) {
		return b
	}
	return a
}

// when is the fact name with b's time, or none. It has no link: that could
// name an instance that not everyone who can read the component can.
func when(name string, b *brief) facts.Value {
	if b == nil {
		return facts.Value{Name: name}
	}
	return facts.Value{Name: name, Value: b.at()}
}

// tally counts what tools say of the places they watch.
type tally struct{ good, bad, unknown int }

// add counts status, a Deployments' health or sync, when the tool has one.
func (t *tally) add(raw json.RawMessage, bad string, good ...string) {
	var st struct {
		Status string `json:"status"`
	}
	switch {
	case len(raw) == 0 || json.Unmarshal(raw, &st) != nil:
	case st.Status == bad:
		t.bad++
	case slices.Contains(good, st.Status):
		t.good++
	default:
		t.unknown++
	}
}

func (t *tally) join(o tally) {
	t.good, t.bad, t.unknown = t.good+o.good, t.bad+o.bad, t.unknown+o.unknown
}

// all is whether every place is good, and whether that is known: one bad is
// enough to tell that not all are.
func (t *tally) all() (good, known bool) {
	return t.bad == 0, t.bad > 0 || t.good > 0 && t.unknown == 0
}

// runFacts hears what changes, so that facts are read again and scorecards
// told, until ctx ends.
func (s *server) runFacts(ctx context.Context) {
	s.events = events.NewPublisher(s.core, s.coreToken)
	go s.events.Run(ctx)
	deployments := events.NewInformer(s.core, s.coreToken, events.InformerOptions{
		Name: "deployments", Types: []string{deploymentChanged},
		List: func(context.Context) error { s.forgetFacts(); return nil }, // some may have gone unheard
		OnEvent: func(ev events.Received) {
			if ev.Subject != "" {
				s.factsChanged(strings.ToLower(ev.Subject))
			}
		},
	})
	go deployments.Run(ctx)
	go s.facts.Run(ctx, func(refs []string) { s.events.Publish(facts.ChangedEvents(refs)...) })
	w := catalog.NewWatcher(s.core, s.coreToken, catalog.WatcherOptions{})
	w.On(nil, func(c catalog.Change) {
		if c.Name == "" {
			s.forgetFacts()
			return
		}
		s.factsChanged(strings.ToLower(c.Ref()))
	})
	w.Run(ctx)
}

func (s *server) forgetFacts() {
	s.places.forget("")
	s.tierOf.forget("")
	s.facts.Reset()
}

// factsChanged tells scorecards of the entities whose facts were made of
// ref, and of ref itself when it has facts.
func (s *server) factsChanged(ref string) {
	s.places.forget(ref)
	s.tierOf.forget(ref)
	refs := slices.DeleteFunc(s.facts.Changed(ref), func(r string) bool {
		kind, _, _ := strings.Cut(r, ":")
		return !slices.Contains(factKinds, kind)
	})
	s.events.Publish(facts.ChangedEvents(refs)...)
}

// initFacts serves the capability.
func (s *server) initFacts() {
	s.facts = &facts.PerEntity{Read: s.readFacts, AtOnce: 16}
	(&facts.Source{Facts: offeredFacts, Read: s.facts.Answer}).Routes(s.mux)
}
