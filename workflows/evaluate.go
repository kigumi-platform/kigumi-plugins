package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/core"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitytemplate"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/serviceaccount"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/workflowruns"
	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

// The evaluator reads what the scm plugin heard of, in order, from its
// event log (scm.v1 listEvents) at a cursor kept in the data directory:
// core's events only wake it, so an event missed while the plugin was down,
// or between core's events, is read all the same. For each change it asks
// each Workflow trigger (match), then, for one that matches, starts the run
// as the trigger's service account, which it assumes for the Workflow,
// with an id made from the event, the trigger and the entity: an event
// read twice starts nothing twice. Every decision goes to the decision log.

const (
	scmEventsPath      = "/_kigumi/cap/scm.v1/events"
	cursorFile         = "scm-cursor"
	registryEventsPath = "/_kigumi/cap/registry.v1/events"
	registryCursorFile = "registry-cursor"
	// eventsPage is how many events one read of the scm log takes.
	eventsPage = 100
	// pollEvery is how often the log is read without a wake-up, for an
	// event core's stream did not bring.
	pollEvery = 30 * time.Second
	// workflowsTTL is how long the Workflows with triggers are kept
	// without a catalog change heard.
	workflowsTTL = 5 * time.Minute
	// maxLookupPaths is catalog.v1 lookupRepository's limit of paths.
	maxLookupPaths = 1000
	// maxTriggerFiles bounds the files a run is told matched.
	maxTriggerFiles = 100
	// defaultFanOut is fanOut.max when a trigger does not set it.
	defaultFanOut = 20
)

// startRetries are the waits between tries when the engine, core or the
// catalog cannot be reached: about two minutes, after which the decision
// is StartFailed. The event or run waits on disk meanwhile (retry.go), and
// the other triggers go on.
var startRetries = []time.Duration{time.Second, 5 * time.Second, 15 * time.Second, 30 * time.Second, time.Minute}

// errRetry is a failure worth trying again: something could not be reached.
var errRetry = errors.New("unavailable")

// triggerSpec is a Workflow's repository trigger.
type triggerSpec = catalogspec.Trigger

// triggerWorkflow is a Workflow with repository triggers.
type triggerWorkflow struct {
	ref      string // workflow:<namespace>/<name>
	e        entity
	owners   []string // its ownedBy relations, lowercase
	triggers []catalogspec.Trigger
}

// condTriggers is the plugin's condition that says whether it reads the
// scm plugin's events; condImages the registry plugin's, and
// condDeliveries the delivery events tools send.
const (
	condTriggers = "RepositoryEvents"
	condImages   = "ImageEvents"
)

// feed is an event log the evaluator reads, at a cursor of its own: the
// scm plugin's changes, the registry plugin's image pushes and the
// delivery events tools send, whose plugins need not be installed.
type feed struct {
	name     string // its capability's, without the version
	path     string // its listEvents
	file     string // where its cursor is kept
	cond     string // the plugin's condition about it
	what     string // what its events are, for people
	types    []string
	optional bool
	cursor   string // under evaluator.mu
	// since is when triggers came on for the feed: the plugin's first
	// start, or when the log lost what it had not read. Its events from
	// before start nothing, also when the first read is cut short and goes
	// on after a restart: it is kept beside the cursor. Under evaluator.mu.
	since time.Time
}

func newFeeds() (scm, registry, deliveries *feed) {
	return &feed{name: "scm", path: scmEventsPath, file: cursorFile, cond: condTriggers, what: "repository changes", types: scmEvents},
		&feed{name: "registry", path: registryEventsPath, file: registryCursorFile, cond: condImages, what: "image pushes", types: registryEvents, optional: true},
		&feed{name: "cdevents", path: deliveryEventsPath, file: deliveryCursorFile, cond: condDeliveries, what: "delivery events", types: deliveryEvents, optional: true}
}

// evaluator starts the runs of Workflows' repository triggers.
type evaluator struct {
	s   *server
	dir string
	// bg is the work started for a request or a decision that outlives
	// it: approving and notifying. Tests wait for it.
	bg      sync.WaitGroup
	assume  *serviceaccount.Assumer
	log     *decisionLog
	retries []time.Duration
	poke    chan struct{}
	runPoke chan struct{}
	// chains are runs' changes, for workflowRun triggers; chainRelist
	// asks to catch up on them.
	chains      chan runChange
	chainRelist chan struct{}

	workflows catalog.Cache[[]triggerWorkflow]

	// scm, registry and deliveries are the event logs it reads.
	scm, registry, deliveries *feed

	mu       sync.Mutex
	problems map[string]map[string]string // workflow ref → trigger → the last problem
	state    triggerState                 // see runstate.go
	rates    map[string][]time.Time       // workflow#trigger → its runs' starts in the last minute
}

func newEvaluator(s *server, dir string) (*evaluator, error) {
	log, err := openDecisionLog(dir, s.now)
	if err != nil {
		return nil, err
	}
	e := &evaluator{s: s, dir: dir, assume: serviceaccount.NewAssumer(s.core, s.coreToken, s.client), log: log,
		retries: startRetries, poke: make(chan struct{}, 1), runPoke: make(chan struct{}, 1), chains: make(chan runChange, chainQueue), chainRelist: make(chan struct{}, 1), problems: map[string]map[string]string{}}
	if err := e.loadState(); err != nil {
		return nil, err
	}
	e.workflows = catalog.Cache[[]triggerWorkflow]{What: "Workflows with triggers", TTL: workflowsTTL, Fetch: e.fetchWorkflows, Now: func() time.Time { return s.now() }}
	e.scm, e.registry, e.deliveries = newFeeds()
	for _, f := range e.feeds() {
		if b, err := os.ReadFile(filepath.Join(dir, f.file)); err == nil {
			f.cursor = strings.TrimSpace(string(b))
		}
		b, err := os.ReadFile(filepath.Join(dir, f.file+sinceSuffix))
		if err == nil {
			f.since, err = time.Parse(time.RFC3339Nano, strings.TrimSpace(string(b)))
		}
		if err != nil && f.cursor == "" {
			e.setSince(f, s.now())
		}
	}
	return e, nil
}

// sinceSuffix is what a feed's since is kept as, after its cursor's file.
const sinceSuffix = "-since"

func (e *evaluator) setSince(f *feed, t time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	f.since = t.Truncate(time.Second) // as coarse as event times may be
	if err := writeFileAtomic(filepath.Join(e.dir, f.file+sinceSuffix), []byte(f.since.UTC().Format(time.RFC3339Nano))); err != nil {
		slog.Warn("cannot keep since when the "+f.name+" events count", "err", err)
	}
}

// run reads the scm log whenever woken and every pollEvery, until ctx ends,
// and then waits for what it started, so the state on disk is written last.
func (e *evaluator) run(ctx context.Context) {
	var wg sync.WaitGroup
	defer wg.Wait()
	w := catalog.NewWatcher(e.s.core, e.s.coreToken, catalog.WatcherOptions{})
	e.workflows.Watch(w, "workflow")
	wg.Go(func() { w.Run(ctx) })
	for _, f := range e.feeds() {
		inf := events.NewInformer(e.s.core, e.s.coreToken, events.InformerOptions{
			Name:    f.name,
			Types:   f.types,
			List:    func(context.Context) error { e.wake(); return nil },
			OnEvent: func(events.Received) { e.wake() },
		})
		wg.Go(func() { inf.Run(ctx) })
	}
	// A run that changed may be one a trigger started: its key's next may
	// start. Events wake the sweep; the ticker heals what they missed.
	runs := events.NewInformer(e.s.core, e.s.coreToken, events.InformerOptions{
		Name:    "runs",
		Types:   []string{workflowruns.RunChanged},
		List:    func(context.Context) error { poke(e.runPoke); poke(e.chainRelist); return nil },
		OnEvent: e.runChanged,
	})
	wg.Go(func() { e.runChains(ctx) })
	wg.Go(func() { runs.Run(ctx) })
	wg.Go(func() { e.log.run(ctx) })
	wg.Go(func() {
		t := time.NewTicker(sweepEvery)
		defer t.Stop()
		for {
			e.sweep(ctx)
			e.retryWaiting(ctx)
			e.releaseDue(ctx)
			e.withdrawStale(ctx)
			e.pruneChained()
			select {
			case <-ctx.Done():
				return
			case <-e.runPoke:
			case <-t.C:
			}
		}
	})
	t := time.NewTicker(pollEvery)
	defer t.Stop()
	for {
		e.catchUp(ctx)
		select {
		case <-ctx.Done():
			return
		case <-e.poke:
		case <-t.C:
		}
	}
}

func poke(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

func (e *evaluator) wake() { poke(e.poke) }

// scmEvent is an event of the scm log.
type scmEvent struct {
	ID      string          `json:"id"`
	Type    string          `json:"type"`
	Time    time.Time       `json:"time"`
	Subject string          `json:"subject"`
	Data    json.RawMessage `json:"data"`
}

func (e *evaluator) feeds() []*feed { return []*feed{e.scm, e.registry, e.deliveries} }

// catchUp reads every feed.
func (e *evaluator) catchUp(ctx context.Context) {
	for _, f := range e.feeds() {
		e.catchUpFeed(ctx, f)
	}
}

// catchUpFeed evaluates a feed's events after its cursor, page by page,
// keeping the cursor after each page. Changes from before triggers were on
// (f.since) start nothing; by their time, not by what the log has when it
// is first read, which may be later: a change that came while the catalog
// was still being read is not one of them. A page can be empty and not the
// last, when the log looked at many events that aren't the plugin's.
func (e *evaluator) catchUpFeed(ctx context.Context, f *feed) {
	e.mu.Lock()
	since := f.since
	e.mu.Unlock()
	for ctx.Err() == nil {
		e.mu.Lock()
		cur := f.cursor
		e.mu.Unlock()
		wfs, complete := e.workflows.Load(ctx)
		if !complete {
			e.s.health.Set(f.cond, false, "CatalogIncomplete", "Waiting for the catalog to read every source")
			return // the events wait in the log
		}
		items, next, code, err := e.readEvents(ctx, f, cur)
		switch {
		case code == http.StatusNotFound && f.optional:
			// Its plugin isn't installed: nothing to read.
			e.s.health.Set(f.cond, true, "NotInstalled", "")
			return
		case code == http.StatusGone:
			// Older than the log keeps: those changes cannot be read again.
			slog.WarnContext(ctx, f.what+" were missed: "+f.name+".v1 no longer keeps them; start the runs by hand")
			e.s.triggerMissed.Inc()
			e.s.health.Set(f.cond, false, "EventsMissed", upperFirst(f.what)+" were missed while the plugin was away")
			e.setSince(f, e.s.now())
			e.setCursor(f, "")
			return // the next read begins now: what the log keeps from before starts nothing
		case err != nil:
			slog.WarnContext(ctx, "cannot read "+f.what, "err", err)
			msg := "Couldn't read " + f.what + ". Trying again"
			if code != 0 {
				msg = "Couldn't read " + f.what + ": " + err.Error() + ". Trying again"
			}
			e.s.health.Set(f.cond, false, "EventsUnavailable", msg)
			return
		}
		e.s.health.Set(f.cond, true, "Reading", "")
		for _, ev := range items {
			if ctx.Err() != nil {
				return // stopping: the page is read again at the next start
			}
			if ev.Time.Before(since) {
				continue // from before triggers were on
			}
			e.evaluate(ctx, ev, wfs)
		}
		if ctx.Err() != nil {
			return
		}
		e.setCursor(f, next)
		if next == "" || next == cur {
			return
		}
	}
}

func upperFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func (e *evaluator) setCursor(f *feed, c string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	f.cursor = c
	if err := writeFileAtomic(filepath.Join(e.dir, f.file), []byte(c)); err != nil {
		slog.Warn("cannot keep where the "+f.name+" events were read to", "err", err)
	}
}

// readEvents reads a page of a feed's log after cursor, as the plugin.
func (e *evaluator) readEvents(ctx context.Context, f *feed, cursor string) ([]scmEvent, string, int, error) {
	var (
		code int
		body []byte
		err  error
	)
	// A page over what is read at once is asked for again with fewer
	// events, down to one.
	for limit := eventsPage; ; limit = max(limit/5, 1) {
		q := url.Values{"limit": {strconv.Itoa(limit)}}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		// A feed can do without its plugin (f.optional): 404 is then none.
		var ans *core.Answer
		if ans, err = e.s.coreAnswer(ctx, http.MethodGet, "", f.path+"?"+q.Encode(), nil); err == nil {
			code, body = ans.Status, ans.Body
		}
		if limit == 1 || !errors.Is(err, core.ErrTooLarge) {
			break
		}
	}
	if err != nil {
		return nil, "", 0, err
	}
	if code != http.StatusOK {
		return nil, "", code, fmt.Errorf("%s.v1 answered %d", f.name, code)
	}
	var out struct {
		Items      []scmEvent `json:"items"`
		NextCursor string     `json:"nextCursor"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, "", code, fmt.Errorf("%s.v1 answered something that is not events: %v", f.name, err)
	}
	return out.Items, out.NextCursor, code, nil
}

// fetchWorkflows reads the Workflows with repository triggers, as the
// plugin; a trigger that does not parse is left out (the catalog shows the
// Workflow's problem).
func (e *evaluator) fetchWorkflows(ctx context.Context) ([]triggerWorkflow, bool, error) {
	var out []triggerWorkflow
	cat := &catalog.Client{Core: e.s.core, Token: e.s.coreToken, HTTP: e.s.client}
	complete, err := cat.List(ctx, catalog.Query{Kind: "workflow"}, "", func(b json.RawMessage) {
		var raw struct {
			Spec      map[string]any `json:"spec"`
			Relations []struct {
				Type      string `json:"type"`
				TargetRef string `json:"targetRef"`
			} `json:"relations"`
		}
		var w triggerWorkflow
		if json.Unmarshal(b, &raw) != nil || json.Unmarshal(b, &w.e) != nil {
			return
		}
		w.triggers, _ = catalogspec.ParseTriggers(raw.Spec)
		if len(w.triggers) == 0 {
			return
		}
		w.ref = "workflow:" + namespace(&w.e) + "/" + w.e.Metadata.Name
		for _, r := range raw.Relations {
			if r.Type == "ownedBy" {
				w.owners = append(w.owners, strings.ToLower(r.TargetRef))
			}
		}
		for _, t := range w.triggers {
			if msg := unreadable(t); msg != "" {
				e.problem(strings.ToLower(w.ref), t.Name, msg)
			}
		}
		out = append(out, w)
	})
	return out, complete, err
}

// unreadable is what of a trigger the catalog hid from the plugin, which
// can't read it: the service account its runs start as, or the Repository
// it follows, which a closed catalog leaves out of what the plugin reads,
// as for a ref to an entity that isn't there. "" when nothing is.
func unreadable(t catalogspec.Trigger) string {
	const grant = ": grant the workflows plugin catalog.entity.read on them (see README, Triggers)"
	switch {
	case t.ServiceAccount == "":
		return "The workflows plugin can't read its service account" + grant
	case t.WorkflowRun == nil && t.Event == nil && t.Repository.Ref == "" && !t.Repository.FromTargets:
		return "The workflows plugin can't read its Repository" + grant
	}
	return ""
}

// problem puts a trigger's problem on its Workflow's status, as a decision
// would, without a decision: no change was read.
func (e *evaluator) problem(workflow, trigger, msg string) {
	e.mu.Lock()
	probs := e.problems[workflow]
	if probs == nil {
		probs = map[string]string{}
		e.problems[workflow] = probs
	}
	before := maps2str(probs)
	probs[trigger] = trigger + ": " + msg
	after := maps2str(probs)
	e.mu.Unlock()
	if before != after {
		e.s.status.Report(workflow, triggersCondition(after))
	}
}

func namespace(e *entity) string { return cmp.Or(e.Metadata.Namespace, "default") }

// accountRef is the full ref of a trigger's serviceAccount.
func accountRef(s string) string {
	s = strings.ToLower(strings.TrimPrefix(s, "serviceaccount:"))
	if !strings.Contains(s, "/") {
		s = "default/" + s
	}
	return "serviceaccount:" + s
}

// repositoryRef is the full ref of a trigger's repository.ref.
func repositoryRef(s string) string {
	s = strings.ToLower(strings.TrimPrefix(s, "repository:"))
	if !strings.Contains(s, "/") {
		s = "default/" + s
	}
	return "repository:" + s
}

// evaluate asks every trigger about the event and starts what matches.
func (e *evaluator) evaluate(ctx context.Context, ev scmEvent, wfs []triggerWorkflow) {
	if !ev.Time.IsZero() {
		defer func() { e.s.triggerLag.Observe(e.s.now().Sub(ev.Time).Seconds()) }()
	}
	if deliveryKind(ev.Type) != "" {
		e.evaluateDelivery(ctx, ev, wfs)
		return
	}
	c, err := readChange(ev)
	if err != nil || eventKind(ev.Type) == "" {
		slog.WarnContext(ctx, "ignoring an scm event that cannot be read", "event", ev.ID, "type", ev.Type)
		return
	}
	repos := lowerAll(c.Repositories)
	if pr := c.PullRequest; pr != nil && (pr.Action == "closed" || pr.Action == "merged") {
		e.closePullRequest(ev, &c)
	}
	for _, w := range wfs {
		for _, t := range w.triggers {
			if t.Repository.Ref != "" && !slices.Contains(repos, repositoryRef(t.Repository.Ref)) {
				continue // another repository's
			}
			d := changeDecision(e.s.now(), ev, &c, w, t)
			reason, files, known := match(&t, ev.Type, &c)
			if reason == reasonForkApproval {
				e.awaitApproval(w, t, forkApproval(ev, &c), d)
				continue
			}
			if reason != reasonStarted {
				e.s.triggerDecisions.WithLabelValues(reason).Inc()
				// A change of a kind the trigger takes none of, or one to a
				// repository fromTargets may not hold, is not kept: only
				// counted.
				if reason != reasonNotListening && t.Repository.Ref != "" {
					d.Reason = reason
					e.record(w, t, d)
				}
				continue
			}
			e.decide(ctx, ev, w, t, func(ctx context.Context) { e.start(ctx, ev, &c, repos, w, t, files, known, d, false) })
		}
	}
}

// changeDecision is a decision about a change, yet to be made.
func changeDecision(now time.Time, ev scmEvent, c *change, w triggerWorkflow, t catalogspec.Trigger) decision {
	d := decision{Time: now.UTC(), Workflow: strings.ToLower(w.ref), Trigger: t.Name, Event: ev.ID, Type: eventKind(ev.Type),
		Ref: shortRef(c.Ref), SHA: c.After, Actor: c.Actor.Login}
	if c.PullRequest != nil {
		d.PullRequest = c.PullRequest.Number
	}
	if c.Image != nil {
		d.Image, d.Digest = c.URL, c.Image.Digest
	}
	return d
}

// record keeps a decision and keeps the Workflow's TriggersReady
// condition.
func (e *evaluator) record(w triggerWorkflow, t catalogspec.Trigger, d decision) {
	e.recordRef(w.ref, t.Name, d)
}

func (e *evaluator) recordRef(workflow, trigger string, d decision) {
	d.Result = resultOf(d.Reason)
	d.Workflow = strings.ToLower(workflow)
	e.log.add(d)
	ref := d.Workflow
	e.mu.Lock()
	probs := e.problems[ref]
	if probs == nil {
		probs = map[string]string{}
		e.problems[ref] = probs
	}
	before := maps2str(probs)
	switch {
	case slices.Contains(problemReasons, d.Reason):
		probs[trigger] = trigger + ": " + d.Message
	case d.Reason == reasonStarted:
		delete(probs, trigger)
	}
	after := maps2str(probs)
	e.mu.Unlock()
	if before != after || d.Reason == reasonStarted {
		e.s.status.Report(ref, triggersCondition(after))
	}
}

func maps2str(m map[string]string) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var b strings.Builder
	for _, k := range keys {
		if b.Len() > 0 {
			b.WriteString("; ")
		}
		b.WriteString(m[k])
	}
	return b.String()
}

// conditionTriggersReady is the Workflow condition that says whether its
// repository triggers start runs.
const conditionTriggersReady = "TriggersReady"

func triggersCondition(problems string) catalog.Condition {
	if problems == "" {
		return catalog.Condition{Type: conditionTriggersReady, Status: "True", Reason: reasonStarted}
	}
	return catalog.Condition{Type: conditionTriggersReady, Status: "False", Reason: "TriggerFailed", Message: truncate(problems, 500), Severity: catalog.SeverityWarning}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-1] + "…"
}

// start starts the trigger's runs for a change it matched, files being
// those that matched its paths, known false when the files changed are not
// known in full.
// approved says someone approved them: approval: required doesn't wait.
func (e *evaluator) start(ctx context.Context, ev scmEvent, c *change, repos []string, w triggerWorkflow, t catalogspec.Trigger, files []string, known bool, d decision, approved bool) {
	fail := func(reason, msg string) {
		if undecided(ctx, reason) {
			return
		}
		e.s.triggerDecisions.WithLabelValues(reason).Inc()
		d.Reason, d.Message = reason, msg
		e.record(w, t, d)
	}
	if suspended, _ := w.e.suspendedAt(e.s.now()); suspended {
		fail(reasonSuspended, "The Workflow is suspended")
		return
	}
	if msg := unreadable(t); msg != "" {
		fail(reasonAccount, msg)
		return
	}
	account := accountRef(t.ServiceAccount)
	token, reason, msg := e.takeOn(ctx, w, account)
	if reason != "" {
		fail(reason, msg)
		return
	}
	cat := &catalog.Client{Core: e.s.core, Token: e.s.coreToken, HTTP: e.s.client}

	// The runs: one for the Workflow, or one per entity that holds a file.
	type run struct {
		entity *target
		repo   string
	}
	var runs []run
	if t.Target == "matchedEntities" {
		var lookupPaths []string
		if known {
			lookupPaths = files
		}
		var items []catalog.LookupFolder
		err := e.retry(ctx, func() error {
			var err error
			items, err = lookup(ctx, cat, c.URL, lookupPaths, token)
			return err
		})
		if err != nil {
			fail(reasonStartFailed, unreachable(ctx, "Couldn't ask the catalog what the change touches", err))
			return
		}
		seen := map[string]bool{}
		for _, it := range items {
			repo := strings.ToLower(it.Repository)
			if t.Repository.Ref != "" && repo != repositoryRef(t.Repository.Ref) || !slices.Contains(repos, repo) {
				continue
			}
			var tg target
			if json.Unmarshal(it.Entity, &tg) != nil || tg.Metadata.Name == "" || seen[strings.ToLower(tg.ref())] {
				continue
			}
			seen[strings.ToLower(tg.ref())] = true
			if tg.Metadata.Namespace == "" {
				tg.Metadata.Namespace = "default"
			}
			if !w.e.appliesTo(&tg, &catalogAsker{ctx: ctx, cat: cat, identity: token, t: &tg}) {
				continue
			}
			runs = append(runs, run{entity: &tg, repo: repo})
		}
		max := cmp.Or(t.FanOut.Max, defaultFanOut)
		switch {
		case len(runs) == 0:
			fail(reasonNoEntities, "No entity the Workflow targets holds a file the change touches")
			return
		case len(runs) > max:
			fail(reasonFanOut, fmt.Sprintf("The change touches %d entities, more than fanOut.max %d: no runs started", len(runs), max))
			return
		}
	} else {
		repo := repositoryRef(t.Repository.Ref)
		err := e.retry(ctx, func() error {
			_, err := cat.ReadAs(ctx, repo, token)
			if err != nil && !errors.Is(err, catalog.ErrNotFound) {
				return fmt.Errorf("%w: %v", errRetry, err)
			}
			return err
		})
		switch {
		case errors.Is(err, catalog.ErrNotFound):
			fail(reasonRepository, account+" can't read "+repo)
			return
		case err != nil:
			fail(reasonStartFailed, unreachable(ctx, "Couldn't read "+repo, err))
			return
		}
		runs = []run{{repo: repo}}
	}

	// when, for each run; then approval, for the runs left.
	if t.When != "" {
		var kept []run
		for _, r := range runs {
			rd := d
			if r.entity != nil {
				rd.Entity = strings.ToLower(r.entity.ref())
			}
			ok, err := evalWhen(t.When, whenData(triggerData(ev, c, t, r.repo, files, known), c), r.entity)
			switch {
			case err != nil:
				rd.Reason, rd.Message = reasonConditionFailed, "Its when couldn't be worked out: "+err.Error()
			case !ok:
				rd.Reason, rd.Message = reasonCondition, "Its when is false"
			default:
				kept = append(kept, r)
				continue
			}
			e.s.triggerDecisions.WithLabelValues(rd.Reason).Inc()
			e.record(w, t, rd)
		}
		if runs = kept; len(runs) == 0 {
			return
		}
	}
	types, paused, err := e.fieldTypes(ctx, w, token)
	switch {
	case err != nil && errors.Is(err, errRetry):
		fail(reasonStartFailed, unreachable(ctx, "Couldn't read the workflow from its engine, "+w.e.Spec.Engine, err))
		return
	case err != nil:
		fail(reasonWorkflowNotReady, err.Error())
		return
	case paused:
		// Pausing is the engine's: kigumi reads it and starts nothing.
		fail(reasonPaused, "The workflow is paused in its engine, "+w.e.Spec.Engine+": nothing starts until it's resumed there")
		return
	}
	for _, r := range runs {
		rd := d
		data := triggerData(ev, c, t, r.repo, files, known)
		values := withValues(t.With, r.entity, data, types)
		body := map[string]any{"id": runID(ev.ID, w.ref, t.Name, r.entity), "values": values,
			"trigger": t.Name, "cause": ev.ID, "triggerData": data}
		if r.entity != nil {
			body["entity"] = r.entity.ref()
			rd.Entity = strings.ToLower(r.entity.ref())
		}
		rd.Run, rd.Engine = body["id"].(string), w.e.Spec.Engine
		entity := ""
		if r.entity != nil {
			entity = strings.ToLower(r.entity.ref())
		}
		e.launch(ctx, w, t, account, token, concurrencyKey(w, t, c, entity), body, statusFor(t, c, r.repo), rd)
	}
}

// takeOn assumes a trigger's account for the Workflow, answering its token,
// or the reason and message of a decision when it can't.
func (e *evaluator) takeOn(ctx context.Context, w triggerWorkflow, account string) (string, string, string) {
	var (
		token string
		acct  serviceaccount.Account
	)
	err := e.retry(ctx, func() error {
		var err error
		token, acct, err = e.assume.Assume(ctx, account, w.ref)
		if errors.Is(err, serviceaccount.ErrUnavailable) {
			return fmt.Errorf("%w: %v", errRetry, err)
		}
		return err
	})
	switch {
	case errors.Is(err, errRetry):
		return "", reasonStartFailed, unreachable(ctx, "Couldn't take on "+account, err)
	case errors.Is(err, serviceaccount.ErrNoAccount):
		return "", reasonAccount, "There's no service account " + account
	case err != nil:
		return "", reasonAccount, "The workflows plugin can't start runs as " + account + ": its spec.assumableBy has to name the plugin, and kigumi.yml has to let the plugin assume accounts"
	case len(w.owners) == 0:
		return "", reasonAccount, "The workflows plugin can't read the Workflow's owner, so it can't tell whether " + account + " is the owner's: grant the plugin catalog.entity.read on groups and users (see README, Triggers)"
	case !slices.Contains(w.owners, strings.ToLower(acct.Owner)):
		return "", reasonAccount, account + " belongs to " + cmp.Or(acct.Owner, "nobody") + ", not to the Workflow's owner"
	}
	return token, "", ""
}

// retry calls f until it succeeds or fails for good, waiting e.retries
// between tries that failed with errRetry. In an attempt, which is tried
// again as a whole, it calls f once.
func (e *evaluator) retry(ctx context.Context, f func() error) error {
	err := f()
	if attemptOf(ctx) != nil {
		return err
	}
	for _, wait := range e.retries {
		if err == nil || !errors.Is(err, errRetry) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(wait):
		}
		err = f()
	}
	return err
}

// lookup asks the catalog, as the account, which entities hold paths, at
// most maxLookupPaths at a time; without paths, every entity in the
// repository.
func lookup(ctx context.Context, cat *catalog.Client, repoURL string, paths []string, identity string) ([]catalog.LookupFolder, error) {
	var out []catalog.LookupFolder
	for {
		chunk := paths[:min(len(paths), maxLookupPaths)]
		ans, err := cat.LookupRepository(ctx, repoURL, chunk, identity)
		if err != nil {
			var ce *catalog.Error
			if errors.As(err, &ce) && ce.Status < 500 {
				return nil, err
			}
			return nil, fmt.Errorf("%w: %v", errRetry, err)
		}
		out = append(out, ans.Entities...)
		paths = paths[len(chunk):]
		if len(paths) == 0 {
			return out, nil
		}
	}
}

// fieldTypes reads the workflow's form as the account: each field's type,
// so a with value is sent as the field takes it.
// fieldTypes reads the workflow from its engine, as the trigger's account:
// its fields' types, and whether the engine has it paused, when a
// trigger's runs start nothing.
func (e *evaluator) fieldTypes(ctx context.Context, w triggerWorkflow, token string) (map[string]string, bool, error) {
	path := "/_kigumi/cap/workflow.v1@" + w.e.Spec.Engine + "/workflows/" + url.PathEscape(namespace(&w.e)) + "/" + url.PathEscape(w.e.Metadata.Name)
	var (
		code int
		body []byte
	)
	err := e.retry(ctx, func() error {
		var err error
		code, body, err = e.s.coreCall(ctx, http.MethodGet, token, path, nil)
		if err == nil && code >= 500 {
			err = fmt.Errorf("the engine answered %d", code)
		}
		if err != nil {
			return fmt.Errorf("%w: %v", errRetry, err)
		}
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	if code != http.StatusOK {
		return nil, false, fmt.Errorf("The engine can't show the workflow to the service account (%d): %s", code, errorMessage(body))
	}
	var ans struct {
		Suspended bool `json:"suspended"`
		Fields    []struct {
			Name string `json:"name"`
			Type string `json:"type"`
		} `json:"fields"`
	}
	json.Unmarshal(body, &ans)
	types := map[string]string{}
	for _, f := range ans.Fields {
		types[f.Name] = f.Type
	}
	return types, ans.Suspended, nil
}

// startRun starts one run as the account; it answers the decision's reason
// and message, and the run's id in its engine. StartFailed is worth trying
// again.
func (e *evaluator) startRun(ctx context.Context, engine, ns, name, token string, body map[string]any) (string, string, string) {
	b, _ := json.Marshal(body)
	path := "/_kigumi/cap/workflow.v1@" + engine + "/workflows/" + url.PathEscape(ns) + "/" + url.PathEscape(name) + "/runs"
	code, ans, err := e.s.coreCall(ctx, http.MethodPost, token, path, b)
	switch {
	case err != nil:
		return reasonStartFailed, unreachable(ctx, "Couldn't start the run in "+engine, err), ""
	case code >= 500 || code == http.StatusTooManyRequests:
		return reasonStartFailed, fmt.Sprintf("Couldn't start the run: %s answered %d", engine, code), ""
	case code >= 200 && code < 300:
		// runId is the run's id for getRun and the rest, which may not be
		// the id asked for.
		var run struct {
			ID    string `json:"id"`
			RunID string `json:"runId"`
		}
		json.Unmarshal(ans, &run)
		return reasonStarted, "", cmp.Or(run.RunID, run.ID)
	case code == http.StatusNotFound:
		return reasonWorkflowNotReady, "The engine has no such workflow: " + errorMessage(ans), ""
	default:
		return reasonDenied, errorMessage(ans), ""
	}
}

// errorMessage is the message of an error answer.
func errorMessage(body []byte) string {
	var e struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	json.Unmarshal(body, &e)
	return truncate(cmp.Or(e.Error.Message, strings.TrimSpace(string(body))), 300)
}

// runID is the run's id: the same for the same event, Workflow, trigger and
// entity, so an event read twice starts the run once.
func runID(event, workflow, trigger string, t *target) string {
	h := sha256.New()
	io.WriteString(h, event+"\n"+workflow+"\n"+trigger+"\n")
	if t != nil {
		io.WriteString(h, strings.ToLower(t.ref()))
	}
	return "trg-" + hex.EncodeToString(h.Sum(nil))[:40]
}

// triggerData is what a run is told of the change, as KIGUMI_TRIGGER, and
// the trigger fields of its with templates.
func triggerData(ev scmEvent, c *change, t catalogspec.Trigger, repo string, files []string, known bool) map[string]any {
	d := map[string]any{
		"trigger":       t.Name,
		"event":         eventKind(ev.Type),
		"eventId":       ev.ID,
		"repository":    repo,
		"url":           c.URL,
		"ref":           shortRef(c.Ref),
		"fullRef":       c.Ref,
		"sha":           c.After,
		"filesComplete": known,
	}
	if c.Before != "" {
		d["before"] = c.Before
	}
	if c.Forced {
		d["forced"] = true
	}
	if c.Created {
		d["created"] = true
	}
	if c.Actor.Login != "" {
		d["actor"] = c.Actor.Login
	}
	if known {
		d["filesMatched"] = files[:min(len(files), maxTriggerFiles)]
		d["filesMatchedTotal"] = len(files)
	}
	if pr := c.PullRequest; pr != nil {
		d["number"] = pr.Number
		d["pullRequest"] = map[string]any{"number": pr.Number, "action": pr.Action, "source": pr.Source, "draft": pr.Draft, "title": pr.Title, "href": pr.Href}
	}
	if im := c.Image; im != nil {
		d["image"], d["tag"], d["registry"] = c.URL, im.Tag, im.Registry
		delete(d, "sha")
		delete(d, "fullRef")
		delete(d, "filesComplete")
		if im.Digest != "" {
			d["digest"] = im.Digest
		}
		if im.MediaType != "" {
			d["mediaType"] = im.MediaType
		}
	}
	return d
}

// withValues fills in a trigger's with for a run: a template that does
// not fill in is left out, as prefill's is; a value goes as its field's type.
func withValues(with map[string]string, t *target, data map[string]any, types map[string]string) map[string]any {
	values := map[string]any{}
	for field, src := range with {
		tpl, err := entitytemplate.Parse(src, entitytemplate.Trigger)
		if err != nil {
			continue // the Workflow's problems say so
		}
		v, ok := tpl.ExpandWith(func(f string) string {
			if k, ok := strings.CutPrefix(f, entitytemplate.Trigger+"."); ok {
				switch x := data[k].(type) {
				case string:
					return x
				case int:
					return strconv.Itoa(x)
				}
				return ""
			}
			if t == nil {
				return ""
			}
			return entitytemplate.Get(&t.Entity, nil, nil, f)
		})
		if !ok {
			continue
		}
		values[field] = typed(v, types[field])
	}
	return values
}

// typed is v as a field of type typ takes it.
func typed(v, typ string) any {
	switch typ {
	case "integer", "number":
		if n, err := strconv.ParseFloat(v, 64); err == nil {
			return n
		}
	case "boolean":
		if b, err := strconv.ParseBool(v); err == nil {
			return b
		}
	}
	return v
}

// writeFileAtomic writes b to path through a temporary file, so a crash
// leaves the old or the new.
func writeFileAtomic(path string, b []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := io.Copy(tmp, bytes.NewReader(b)); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// startTriggers starts the evaluator, which needs a data directory: without
// one, repository triggers start nothing, and the plugin's condition says so.
func (s *server) startTriggers(ctx context.Context, dataDir string) error {
	s.health.SetSeverity(condTriggers, health.SeverityWarning)
	s.health.SetSeverity(condImages, health.SeverityWarning)
	s.health.SetSeverity(condDeliveries, health.SeverityWarning)
	if dataDir == "" {
		slog.Warn("no data directory (KIGUMI_DATA_DIR): Workflows' repository triggers start nothing")
		s.health.Set(condTriggers, false, "NoDataDirectory", "Repository triggers are off: the plugin has no data directory")
		s.health.Set(condImages, false, "NoDataDirectory", "Image triggers are off: the plugin has no data directory")
		s.health.Set(condDeliveries, false, "NoDataDirectory", "Event triggers are off: the plugin has no data directory")
		return nil
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return err
	}
	e, err := newEvaluator(s, dataDir)
	if err != nil {
		return err
	}
	s.evaluator = e
	go func() {
		defer close(s.triggersDone)
		e.run(ctx)
		e.bg.Wait()
	}()
	return nil
}
