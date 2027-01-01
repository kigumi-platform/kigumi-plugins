// Package toolprojects is for a plugin that shows what a tool, such as
// SonarQube or Dependency-Track, has of each entity's project there. It holds
// what such plugins do alike: the config's servers and rules, whose project
// an entity may show, reading each project again and again, the tool's
// webhook, and the events, conditions and metrics about all that.
//
//	p := toolprojects.New(toolprojects.Options[snapshot]{Plugin: "sonarqube", ...})
//	p.Connect(core, token)
//	p.Configure(toolprojects.Config[snapshot]{Servers: ..., Rules: ..., Read: read})
//	go p.Run(ctx)
//	...
//	found, err := p.Resolve(ctx, "component:default/checkout")
//	state := p.Look(found.Target)
//
// The plugin has a function that reads one project, and shows what it read.
package toolprojects

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/audit"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/controller"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
)

const (
	pageSize = 100 // the most catalog.v1 gives at once
	// reindexEvery is how often every entity is read again: no event tells
	// that the plugin may now read one, or what one refers to.
	reindexEvery = 10 * time.Minute
	// everything is the controller's key for every entity the rules select.
	everything = "*"

	// CondWatching is the condition that changes to entities are heard, and
	// CondToken that the servers' tokens are valid.
	CondWatching = "Watching"
	CondToken    = "TokenValid"
	// expiresSoon is how long before its end a token is told of.
	expiresSoon = 14 * 24 * time.Hour
)

// How an entity's project was found: the metric's results.
const (
	found     = "found"
	missing   = "missing"   // not there, or not this entity's
	unmatched = "unmatched" // the rule gives no project, such as for an empty field
)

// Timing is how often things happen. What is 0 has its default; tests give
// shorter ones.
type Timing struct {
	ReadEvery time.Duration // a project, 15 minutes
	ReadSoon  time.Duration // one that Soon is true for, 30 seconds
	RetryMin  time.Duration // after a failure, 5 seconds
	RetryMax  time.Duration // after many, 5 minutes
	NoteEvery time.Duration // the conditions and metrics, 5 seconds
	TellEvery time.Duration // the audit trail of webhooks refused, a minute
}

// Options are what a plugin is made with. Those without a comment that says
// otherwise are required.
type Options[T any] struct {
	// Plugin is its configured name.
	Plugin string
	Tool   Tool
	// Catalog reads entities as the plugin.
	Catalog func() *catalog.Client
	Health  *health.Conditions
	Metrics *metrics.Registry
	Hook    Hook
	// Events are the contracts' events that tell that what the plugin has of
	// entities changed.
	Events func(refs []string) []events.Event
	// About is what comes from a project, for the entity's status, such as
	// "code quality".
	About string

	// Instances gives an instance the project of what it is one of.
	Instances bool
	// ByEntity says that what is read depends on the entities a project is
	// read for, so that it is read again for a new one.
	ByEntity bool
	// Also are the entities besides those of the index that data is about;
	// nil for none.
	Also func(data *T) []string
	// Soon says that data isn't all there yet, such as while the tool still
	// works on it; nil for never.
	Soon func(data *T) bool
	// Expires is when a server's token ends, zero when that isn't known.
	// Nil for a tool that doesn't tell: there is no condition then.
	Expires func(server string) time.Time
	// Subscribe are more events whose subjects are entities to look at
	// again, such as of their deployments.
	Subscribe []string

	Now    func() time.Time // nil for time.Now
	Timing Timing
}

// Server is one server in the config.
type Server struct {
	ID, Title string
	Secret    string // the file with its webhook's secret, "" for none
}

// Config is what Configure takes.
type Config[T any] struct {
	Servers    []Server
	Rules      *Rules
	SecretsDir string
	// Read reads a project for entities, nil when it is missing: not there,
	// or not for this token.
	Read func(ctx context.Context, server, project string, entities []string) (*T, error)
}

type config[T any] struct {
	Config[T]
	servers map[string]*server[T]
	stop    context.CancelFunc // ends the servers' loops
	stopped sync.WaitGroup
}

// end stops reading the servers and waits until none is.
func (c *config[T]) end() {
	c.stop()
	c.stopped.Wait()
}

// entry is what the index holds of an entity a rule selects. What people and
// contracts are told is made of the entity as it is then: the index tells
// whose project changed, and how the rules do.
type entry struct {
	target    *Target // nil when the rule gives none
	why       string  // then
	annotated bool
}

// Projects are the projects of a tool that entities have.
type Projects[T any] struct {
	opts   Options[T]
	config atomic.Pointer[config[T]]

	mu      sync.Mutex
	entries map[string]*entry
	pending map[string]string // who was asked about before its project was read, and which
	ready   bool              // every entity was read once

	// Set by Connect, nil until then.
	entities     *controller.Controller
	catalogWatch *catalog.Watcher
	events       *events.Publisher
	projectWatch *events.Informer
	status       *catalog.StatusReporter
	audit        *audit.Recorder
	refused      refusals

	m struct {
		up, projects, read, expires, entities *prometheus.GaugeVec
		webhooks                              *prometheus.CounterVec
	}
}

// New makes the projects of a tool. It reads nothing before Connect and
// Configure.
func New[T any](o Options[T]) *Projects[T] {
	if o.Now == nil {
		o.Now = time.Now
	}
	for _, d := range []struct {
		to *time.Duration
		v  time.Duration
	}{{&o.Timing.ReadEvery, 15 * time.Minute}, {&o.Timing.ReadSoon, 30 * time.Second}, {&o.Timing.RetryMin, 5 * time.Second}, {&o.Timing.RetryMax, 5 * time.Minute}, {&o.Timing.NoteEvery, 5 * time.Second}, {&o.Timing.TellEvery, time.Minute}} {
		if *d.to == 0 {
			*d.to = d.v
		}
	}
	p := &Projects[T]{opts: o}
	p.reset()
	o.Health.SetSeverity(CondWatching, health.SeverityWarning)
	r, tool := o.Metrics, o.Tool.Name
	p.m.up = r.Gauge("server_up", "Whether "+tool+" answers, 1 or 0.", "server")
	p.m.projects = r.Gauge("projects", "Projects read from "+tool+", of those that entities use.", "server")
	p.m.read = r.Gauge("last_read_timestamp_seconds", "When a project was last read from "+tool+".", "server")
	p.m.entities = r.Gauge("entities", "Entities the rules select, by how finding their project went.", "result")
	p.m.webhooks = r.Counter("webhooks_total", "Webhooks received, by what became of them.", "server", "result")
	if o.Expires != nil {
		o.Health.SetSeverity(CondToken, health.SeverityWarning)
		p.m.expires = r.Gauge("token_expiry_timestamp_seconds", "When the token for "+tool+" expires. Left out when "+tool+" doesn't tell.", "server")
	}
	return p
}

// Reachable is the condition that the servers answer, such as
// SonarQubeReachable.
func (t Tool) Reachable() string { return strings.ReplaceAll(t.Name, "-", "") + "Reachable" }

// Changed is the event a plugin's replicas tell each other with: the
// manifest's events have it in publishes and subscribes.
func Changed(plugin string) string { return plugin + ".project.changed.v1" }

// Event is the manifest's entry for Changed in events.publishes.
func Event(plugin string, tool Tool) map[string]any {
	return map[string]any{"type": Changed(plugin), "visibility": "plugins",
		"description": "A project in " + tool.Name + " changed; subject is the server's id and the project's " + tool.Key + ". The plugin's replicas tell each other"}
}

func (p *Projects[T]) changed() string { return Changed(p.opts.Plugin) }

func (p *Projects[T]) reset() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.entries, p.pending, p.ready = map[string]*entry{}, map[string]string{}, false
}

func (p *Projects[T]) get(ref string) *entry {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.entries[ref]
}

// put holds en for ref, nil for nothing any more, and answers what it held.
func (p *Projects[T]) put(ref string, en *entry) *entry {
	p.mu.Lock()
	defer p.mu.Unlock()
	old := p.entries[ref]
	if en == nil {
		delete(p.entries, ref)
	} else {
		p.entries[ref] = en
	}
	return old
}

// Connect makes what talks to core on the plugin's own account, before a
// config starts what uses it.
func (p *Projects[T]) Connect(core, token string) {
	p.events = events.NewPublisher(core, token)
	p.status = catalog.NewStatusReporter(core, token)
	p.audit = audit.New(core, token)
	p.entities = controller.New("entities", p.reconcile, controller.Options{MaxBackoff: 30 * time.Second})
	p.catalogWatch = catalog.NewWatcher(core, token, catalog.WatcherOptions{})
	p.catalogWatch.On(nil, func(c catalog.Change) {
		if c.Name == "" {
			p.entities.Enqueue(everything) // which changed isn't told
			return
		}
		p.entities.Enqueue(strings.ToLower(c.Ref()))
	})
	// A webhook reaches one replica, and each reads at a time of its own:
	// they tell each other.
	p.projectWatch = events.NewInformer(core, token, events.InformerOptions{Name: "projects", Types: append([]string{p.changed()}, p.opts.Subscribe...), Resync: -1,
		List: func(context.Context) error { return nil },
		OnEvent: func(ev events.Received) {
			if ev.Type != p.changed() {
				p.entities.Enqueue(strings.ToLower(ev.Subject))
				return
			}
			id, project, _ := strings.Cut(ev.Subject, "/")
			if c := p.config.Load(); c != nil && c.servers[id] != nil {
				c.servers[id].again(project)
			}
		}})
}

// Configure starts reading the servers of c. Those of the config before are
// read no more.
func (p *Projects[T]) Configure(c Config[T]) {
	ctx, cancel := context.WithCancel(context.Background())
	n := &config[T]{Config: c, servers: map[string]*server[T]{}, stop: cancel}
	for _, s := range c.Servers {
		v := &server[T]{Server: s, p: p, c: n, projects: map[string]*held[T]{}}
		v.loop = controller.New("projects", v.reconcile, controller.Options{Workers: atOnce, BaseBackoff: p.opts.Timing.RetryMin, MaxBackoff: p.opts.Timing.RetryMax})
		n.servers[s.ID] = v
	}
	old := p.config.Swap(n)
	if old != nil {
		old.end()
		for id := range old.servers {
			if n.servers[id] == nil {
				for _, g := range []*prometheus.GaugeVec{p.m.up, p.m.projects, p.m.read, p.m.expires} {
					if g != nil {
						g.DeleteLabelValues(id)
					}
				}
			}
		}
	}
	p.reset()
	for _, v := range n.servers {
		n.stopped.Go(func() { v.loop.Run(ctx) })
	}
	if p.entities != nil {
		p.entities.Enqueue(everything)
	}
}

// Stop ends what the config started, as the plugin does.
func (p *Projects[T]) Stop() {
	if c := p.config.Load(); c != nil {
		c.end()
	}
}

// Run keeps the index as the catalog has the entities, publishes events for
// those whose project changed, and reports how the annotations and the
// servers do, until ctx ends.
func (p *Projects[T]) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for _, run := range []func(context.Context){p.events.Run, p.status.Run, p.entities.Run, p.catalogWatch.Run, p.projectWatch.Run, p.audit.Run,
		func(ctx context.Context) { p.refused.run(ctx, p.audit, p.opts.Timing.TellEvery) }} {
		wg.Go(func() { run(ctx) })
	}
	p.entities.Enqueue(everything)
	t := time.NewTicker(p.opts.Timing.NoteEvery)
	defer t.Stop()
	for ctx.Err() == nil {
		p.note()
		select {
		case <-ctx.Done():
		case <-t.C:
		}
	}
	wg.Wait()
}

// Look is what is known of t's project. It is read when it wasn't yet.
func (p *Projects[T]) Look(t *Target) State[T] {
	if !t.allowed {
		return State[T]{Tried: true, Missing: true}
	}
	c := p.config.Load()
	if c == nil || c.servers[t.Server] == nil {
		return State[T]{} // configured anew meanwhile
	}
	return c.servers[t.Server].look(t.Project, t.entity)
}

// Each calls f with what is known of every project that was read.
func (p *Projects[T]) Each(f func(server, project string, data *T)) {
	c := p.config.Load()
	if c == nil {
		return
	}
	for id, v := range c.servers {
		v.mu.Lock()
		all := map[string]*T{}
		for project, h := range v.projects {
			if h.Data != nil && p.opts.Now().Sub(h.At) <= StaleAfter {
				all[project] = h.Data
			}
		}
		v.mu.Unlock()
		for project, data := range all {
			f(id, project, data)
		}
	}
}

// Ready says whether every project of the index was tried once: what isn't
// known then isn't there.
func (p *Projects[T]) Ready() bool {
	p.mu.Lock()
	ready := p.ready
	p.mu.Unlock()
	c := p.config.Load()
	if !ready || c == nil {
		return false
	}
	for _, v := range c.servers {
		v.mu.Lock()
		for _, h := range v.projects {
			ready = ready && h.Tried
		}
		v.mu.Unlock()
	}
	return ready
}

// Tell has Events told of ref once t's project is read: somebody asked about
// it before.
func (p *Projects[T]) Tell(ref string, t *Target) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pending[ref] = t.id()
}

// reconcile reads one entity again, or all of them.
func (p *Projects[T]) reconcile(ctx context.Context, ref string) (controller.Result, error) {
	c := p.config.Load()
	if c == nil {
		return controller.Result{RequeueAfter: time.Second}, nil
	}
	if ref == everything {
		return p.reindex(ctx, c)
	}
	if !IsRef(ref) {
		return controller.Result{}, nil
	}
	if p.opts.Instances && strings.HasPrefix(ref, "instance:") {
		full, err := p.opts.Catalog().ReadAsPlugin(ctx, ref)
		if errors.Is(err, catalog.ErrNotFound) {
			return controller.Result{}, nil // the next read of its project finds out
		}
		if err != nil {
			return controller.Result{}, err
		}
		if parent := parentOf(full); parent != "" {
			if en := p.get(parent); en != nil && en.target != nil && en.target.allowed {
				c.servers[en.target.Server].again(en.target.Project)
			}
			return controller.Result{}, nil
		}
	}
	if !slices.ContainsFunc(c.Rules.list, func(r rule) bool { return r.match.MayMatchRef(ref) }) {
		return controller.Result{}, nil
	}
	full, err := p.opts.Catalog().ReadAsPlugin(ctx, ref)
	if errors.Is(err, catalog.ErrNotFound) {
		p.drop(c, ref)
		return controller.Result{}, nil
	}
	if err != nil {
		return controller.Result{}, err
	}
	r, err := p.ruleFor(ctx, c, full)
	if err != nil {
		return controller.Result{}, err
	}
	if p.config.Load() != c {
		return controller.Result{RequeueAfter: time.Millisecond}, nil // configured anew meanwhile
	}
	if err := p.hold(c, r, ref, full); err != nil {
		return controller.Result{}, err
	}
	if en := p.get(ref); p.opts.ByEntity && en != nil && en.target != nil && en.target.allowed {
		c.servers[en.target.Server].again(en.target.Project)
	}
	return controller.Result{}, nil
}

// drop forgets an entity that is gone, or that no rule selects any more.
func (p *Projects[T]) drop(c *config[T], ref string) {
	old := p.put(ref, nil)
	if old == nil {
		return
	}
	if old.target != nil && old.target.allowed {
		c.servers[old.target.Server].unuse(old.target.Project, ref)
	}
	p.status.Clear(ref)
	p.tell(ref)
}

// hold puts the entity in the index, or takes it out when no rule selects
// it, and tells whoever watches it when that gives it another project.
func (p *Projects[T]) hold(c *config[T], r *rule, ref string, full json.RawMessage) error {
	if r == nil {
		p.drop(c, ref)
		return nil
	}
	e, err := entityOf(full)
	if err != nil {
		return err
	}
	en := &entry{annotated: p.annotation(e) != ""}
	en.target, en.why = p.target(c, r, ref, e)
	old := p.put(ref, en)
	if old == nil || !en.target.same(old.target) {
		if old != nil && old.target != nil && old.target.allowed {
			c.servers[old.target.Server].unuse(old.target.Project, ref)
		}
		if en.target != nil && en.target.allowed {
			c.servers[en.target.Server].use(en.target.Project, ref)
		}
		if old != nil {
			p.tell(ref)
		}
	}
	p.report(ref, en)
	return nil
}

// report tells the entity's page how its annotation does. Without one, the
// entity may just have no project.
func (p *Projects[T]) report(ref string, en *entry) {
	if !en.annotated {
		p.status.Clear(ref)
		return
	}
	c := catalog.Condition{Type: catalog.ConditionReady, Status: "False", Severity: catalog.SeverityWarning, Reason: "ProjectInvalid", Message: en.why}
	if en.target != nil {
		switch h := p.Look(en.target); {
		case h.Data != nil:
			c = catalog.Condition{Type: catalog.ConditionReady, Status: "True", Reason: "ProjectFound", Message: "Its " + p.opts.About + " comes from the project " + Clip(en.target.Project, 300) + "."}
		case h.Missing:
			c.Reason, c.Message = "ProjectNotFound", en.target.NotFound()+" Check the "+p.opts.Tool.Key+", and ask your platform team which are allowed."
		default:
			return // not known yet
		}
	}
	p.status.Report(ref, c)
}

// reindex reads every entity the rules select, the first rule that does
// being its rule.
func (p *Projects[T]) reindex(ctx context.Context, c *config[T]) (controller.Result, error) {
	seen := map[string]bool{}
	complete := true
	for i := range c.Rules.list {
		r := &c.Rules.list[i]
		cursor := ""
		for {
			page, err := p.opts.Catalog().QueryAsPlugin(ctx, catalog.Select{Selector: r.match, Limit: pageSize, Cursor: cursor})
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
				if p.config.Load() != c {
					return controller.Result{RequeueAfter: time.Millisecond}, nil
				}
				if p.opts.Instances && parentOf(raw) != "" {
					continue // it has the project of what it is one of
				}
				if err := p.hold(c, r, ref, raw); err != nil {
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
	p.mu.Lock()
	refs := slices.Collect(maps.Keys(p.entries))
	p.ready = true
	p.mu.Unlock()
	for _, ref := range refs {
		if !seen[ref] {
			p.drop(c, ref)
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
	if !IsRef(ref) {
		return ""
	}
	return ref
}

// projectRead tells whoever watches the project's entities when it changed,
// and those that were asked about while it was not known.
func (p *Projects[T]) projectRead(v *server[T], project string, ok, changed bool) {
	id := v.ID + "/" + project
	refs := v.usedBy(project)
	var tell []string
	if ok {
		p.mu.Lock()
		for ref, of := range p.pending {
			if of == id {
				tell = append(tell, ref)
				delete(p.pending, ref)
			}
		}
		p.mu.Unlock()
	}
	if changed {
		p.publish(events.Event{Type: p.changed(), Subject: id})
		tell = append(tell, refs...)
		if data := v.data(project); data != nil && p.opts.Also != nil {
			tell = append(tell, p.opts.Also(data)...)
		}
	}
	slices.Sort(tell)
	p.tell(slices.Compact(tell)...)
	for _, ref := range refs {
		if en := p.get(ref); en != nil && p.status != nil {
			p.report(ref, en)
		}
	}
}

func (p *Projects[T]) publish(evs ...events.Event) {
	if p.events != nil {
		p.events.Publish(evs...)
	}
}

// tell publishes the contracts' events for refs.
func (p *Projects[T]) tell(refs ...string) {
	if len(refs) > 0 {
		p.publish(p.opts.Events(refs)...)
	}
}

// note sets the conditions and the metrics.
func (p *Projects[T]) note() {
	c := p.config.Load()
	if c == nil {
		return
	}
	var down, ends []string
	expired := false
	for _, s := range c.Servers {
		id, v := s.ID, c.servers[s.ID]
		v.mu.Lock()
		err, read, total := v.lastErr, 0, len(v.projects)
		var last time.Time
		for _, h := range v.projects {
			if h.Data != nil {
				read++
			}
			if h.At.After(last) {
				last = h.At
			}
		}
		v.mu.Unlock()
		p.m.projects.WithLabelValues(id).Set(float64(read))
		if total > 0 && (err != nil || !last.IsZero()) {
			up := 1.0
			if err != nil {
				up = 0
				down = append(down, id+": "+err.Error())
			}
			p.m.up.WithLabelValues(id).Set(up)
		}
		if !last.IsZero() {
			p.m.read.WithLabelValues(id).Set(float64(last.Unix()))
		}
		if p.opts.Expires == nil {
			continue
		}
		if until := p.opts.Expires(id); !until.IsZero() {
			p.m.expires.WithLabelValues(id).Set(float64(until.Unix()))
			if left := until.Sub(p.opts.Now()); left <= 0 {
				expired = true
				ends = append(ends, id+": the token has expired")
			} else if left < expiresSoon {
				ends = append(ends, id+": the token expires on "+until.UTC().Format("2006-01-02"))
			}
		} else {
			p.m.expires.DeleteLabelValues(id)
		}
	}
	set, reachable := p.opts.Health.Set, p.opts.Tool.Reachable()
	if len(down) > 0 {
		set(reachable, false, "NotReachable", Clip(strings.Join(down, "; "), 1000))
	} else {
		set(reachable, true, "Reachable", "")
	}
	switch {
	case p.opts.Expires == nil:
	case expired:
		set(CondToken, false, "Expired", Clip(strings.Join(ends, "; "), 1000))
	case len(ends) > 0:
		set(CondToken, false, "ExpiresSoon", Clip(strings.Join(ends, "; "), 1000)+". Make a new one and put it in its file")
	default:
		set(CondToken, true, "Valid", "")
	}
	if p.catalogWatch != nil {
		if p.catalogWatch.Live() {
			set(CondWatching, true, "Live", "")
		} else {
			set(CondWatching, false, "NotWatching", "changes to entities can't be heard now, so they show later")
		}
	}
	p.mu.Lock()
	all, ready := maps.Clone(p.entries), p.ready
	p.mu.Unlock()
	if !ready {
		return
	}
	counts := map[string]int{found: 0, missing: 0, unmatched: 0}
	for _, en := range all {
		if en.target == nil {
			counts[unmatched]++
			continue
		}
		switch h := p.Look(en.target); {
		case h.Data != nil:
			counts[found]++
		case h.Missing:
			counts[missing]++
		}
	}
	for how, n := range counts {
		p.m.entities.WithLabelValues(how).Set(float64(n))
	}
}
