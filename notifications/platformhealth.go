package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	records "kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

// Platform health: the hub reads core's status, every plugin's and core's
// own conditions, and tells the groups platformHealth.routes names when one
// has a problem for platformHealth.delay, again every remindEvery while it
// lasts, and once it is well again for as long. A problem is a plugin core
// does not see ready, or a condition False but of severity Info. Plugins
// only report their conditions; the hub is the one that tells, as
// Alertmanager is to Prometheus, for kigumis without one.

const (
	healthTopicID = "platform-health"
	// healthSubjectCore is core's name in routes and notices.
	healthSubjectCore = "core"
	// healthStatusType is the condition a plugin's status as core sees
	// it is told as: False when it is not ready.
	healthStatusType = "Healthy"
	// condPlatformHealth is the hub's own condition about telling.
	condPlatformHealth = "PlatformHealth"

	defaultHealthDelay  = 2 * time.Minute
	defaultHealthRemind = 4 * time.Hour
	maxHealthDelay      = time.Hour
	maxHealthRemind     = 7 * day
	maxHealthRoutes     = 50
	maxHealthGlobs      = 20
	// healthEvery is how often the hub reads core's status.
	healthEvery = 30 * time.Second
	// healthUnreadable is how many reads in a row may fail before the
	// hub says it cannot tell.
	healthUnreadable = 3
)

var topicPlatformHealth = topic{ID: healthTopicID, Title: "Platform health",
	Description: "A plugin or core has a problem an administrator should look at, and when it is well again"}

// platformHealth is the platformHealth config.
type platformHealth struct {
	Routes      []healthRoute
	Delay       time.Duration
	RemindEvery time.Duration // 0 is never
}

// healthRoute sends the problems of the plugins and conditions it matches,
// as severe as MinSeverity, to To.
type healthRoute struct {
	Plugins     []string `json:"plugins"`    // globs of plugin names, core for core's own; none is every one
	Conditions  []string `json:"conditions"` // globs of condition types, Healthy for the status; none is every one
	MinSeverity string   `json:"minSeverity"`
	To          []string `json:"to"`
}

func (r healthRoute) matches(subject, typ, severity string) bool {
	glob := func(gs []string, v string) bool {
		return len(gs) == 0 || slices.ContainsFunc(gs, func(g string) bool { ok, _ := path.Match(g, v); return ok })
	}
	return glob(r.Plugins, subject) && glob(r.Conditions, typ) && severityRank(severity) >= severityRank(r.MinSeverity)
}

func severityRank(s string) int { return slices.Index(severities, s) }

// parsePlatformHealth validates the platformHealth config; nil raw is off.
func parsePlatformHealth(raw json.RawMessage) (platformHealth, error) {
	p := platformHealth{Delay: defaultHealthDelay, RemindEvery: defaultHealthRemind}
	if len(raw) == 0 {
		return p, nil
	}
	var in struct {
		Routes      []healthRoute `json:"routes"`
		Delay       *string       `json:"delay"`
		RemindEvery *string       `json:"remindEvery"`
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return p, fmt.Errorf("invalid platformHealth: %w", err)
	}
	dur := func(name string, v *string, to *time.Duration, max time.Duration) error {
		if v == nil {
			return nil
		}
		d, err := time.ParseDuration(*v)
		if err != nil || d < 0 || d > max {
			return fmt.Errorf("invalid platformHealth.%s %q: a duration from 0s to %s, such as 2m", name, *v, max)
		}
		*to = d
		return nil
	}
	if err := dur("delay", in.Delay, &p.Delay, maxHealthDelay); err != nil {
		return p, err
	}
	if err := dur("remindEvery", in.RemindEvery, &p.RemindEvery, maxHealthRemind); err != nil {
		return p, err
	}
	if len(in.Routes) > maxHealthRoutes {
		return p, fmt.Errorf("invalid platformHealth.routes: at most %d", maxHealthRoutes)
	}
	for i, r := range in.Routes {
		where := fmt.Sprintf("platformHealth.routes[%d]", i)
		if len(r.To) == 0 || len(r.To) > maxTo {
			return p, fmt.Errorf("invalid %s.to: 1 to %d users or groups", where, maxTo)
		}
		for _, ref := range r.To {
			if !refRE.MatchString(ref) {
				return p, fmt.Errorf("invalid %s.to: %q is not a user or group ref, such as group:default/admins", where, ref)
			}
		}
		for _, gs := range [][]string{r.Plugins, r.Conditions} {
			if len(gs) > maxHealthGlobs {
				return p, fmt.Errorf("invalid %s: at most %d plugins and %d conditions", where, maxHealthGlobs, maxHealthGlobs)
			}
			for _, g := range gs {
				if _, err := path.Match(g, ""); err != nil || g == "" {
					return p, fmt.Errorf("invalid %s: %q is not a glob, such as audit-sink-*", where, g)
				}
			}
		}
		r.MinSeverity = cmp.Or(r.MinSeverity, "warning")
		if r.MinSeverity != "warning" && r.MinSeverity != "danger" {
			return p, fmt.Errorf("invalid %s.minSeverity: warning or danger", where)
		}
		in.Routes[i] = r
	}
	p.Routes = in.Routes
	return p, nil
}

// healthProblem is one thing wrong now: a plugin not ready, or a
// condition False.
type healthProblem struct {
	Subject, Type, Reason, Message string
	Severity                       string // warning or danger
}

func (p healthProblem) key() string { return p.Subject + "/" + p.Type }

// healthStatus is what the hub reads of core's /_kigumi/status.
type healthStatus struct {
	Items []struct {
		Name, Status, Message string
		Conditions            []healthCondition
	}
	Core struct{ Conditions []healthCondition }
}

type healthCondition struct{ Type, Status, Reason, Message, Severity string }

// problems are what st says is wrong, by key.
func (st *healthStatus) problems() map[string]healthProblem {
	out := map[string]healthProblem{}
	add := func(subject string, cs []healthCondition) {
		for _, c := range cs {
			if c.Status != "False" {
				continue
			}
			sev := map[string]string{"": "danger", "Error": "danger", "Warning": "warning"}[c.Severity]
			if sev == "" {
				continue // Info: no problem
			}
			p := healthProblem{Subject: subject, Type: c.Type, Reason: c.Reason, Message: c.Message, Severity: sev}
			out[p.key()] = p
		}
	}
	add(healthSubjectCore, st.Core.Conditions)
	for _, it := range st.Items {
		// A degraded plugin waits for a provider: what is wrong there is
		// told of the provider, or by this one's own Dependencies condition.
		if it.Status != "ready" && it.Status != "degraded" {
			sev := "danger"
			if it.Status == "starting" {
				sev = "warning"
			}
			p := healthProblem{Subject: it.Name, Type: healthStatusType, Reason: strings.ToUpper(it.Status[:1]) + it.Status[1:],
				Message: cmp.Or(it.Message, "Core sees it "+it.Status), Severity: sev}
			out[p.key()] = p
		}
		add(it.Name, it.Conditions)
	}
	return out
}

// healthEntry is what the hub keeps of one problem, across restarts.
type healthEntry struct {
	Problem  healthProblem `json:"problem"`
	Since    time.Time     `json:"since"`              // when the hub first saw it
	WellAt   time.Time     `json:"wellAt,omitzero"`    // when it first saw it gone, zero while it lasts
	Notified bool          `json:"notified,omitempty"` // whether it was told
	// Told is the severity it was told at: worse is told again.
	Told string `json:"told,omitempty"`
	// Resolved is a told problem well again for delay, kept until that
	// is told too.
	Resolved bool `json:"resolved,omitempty"`
}

// healthState is the hub's record of problems, and when each subject was
// last told of, for reminders.
type healthState struct {
	Entries map[string]*healthEntry
	Told    map[string]time.Time
}

// healthWatch tells of problems; see the top of this file.
type healthWatch struct {
	s    *server
	kept *records.Mirror

	mu       sync.Mutex
	st       healthState
	failures int    // reads of the status in a row that failed
	link     string // the Status page, "" when no plugin serves ui.v1
}

func newHealthWatch(s *server) *healthWatch {
	return &healthWatch{s: s, kept: records.NewMirror(s.db, "platform_health"),
		st: healthState{Entries: map[string]*healthEntry{}, Told: map[string]time.Time{}}}
}

// How each part of the state is named in the table.
const (
	keptProblem = "problem:"
	keptTold    = "told:"
)

// load reads what the replica that watched before kept.
func (w *healthWatch) load(ctx context.Context) error {
	all, err := w.kept.Load(ctx)
	if err != nil {
		return err
	}
	st := healthState{Entries: map[string]*healthEntry{}, Told: map[string]time.Time{}}
	for k, v := range all {
		if key, ok := strings.CutPrefix(k, keptProblem); ok {
			e := &healthEntry{}
			if err := json.Unmarshal([]byte(v), e); err != nil {
				return fmt.Errorf("platform health, %s: %w", k, err)
			}
			st.Entries[key] = e
		} else if subject, ok := strings.CutPrefix(k, keptTold); ok {
			if st.Told[subject], err = time.Parse(time.RFC3339Nano, v); err != nil {
				return fmt.Errorf("platform health, %s: %w", k, err)
			}
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.st, w.failures = st, 0
	return nil
}

// run reads core's status every healthEvery until ctx ends.
func (w *healthWatch) run(ctx context.Context) {
	for {
		err := w.load(ctx)
		if err == nil {
			break
		}
		if ctx.Err() == nil {
			slog.Warn("cannot read what platform health told; trying again", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
	// Another replica's to say, once this one no longer watches.
	defer w.s.health.SetStatus(condPlatformHealth, health.True, "Standby", "")
	t := time.NewTicker(healthEvery)
	defer t.Stop()
	for {
		w.tick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// tick reads the status once and tells what is due.
func (w *healthWatch) tick(ctx context.Context) {
	cfg := w.s.config()
	h := &w.s.health
	if len(cfg.PlatformHealth.Routes) == 0 {
		h.SetStatus(condPlatformHealth, health.True, "Off", "No platformHealth.routes: plugins' problems are not told by notification")
		return
	}
	var st healthStatus
	err := w.s.coreGet(ctx, "/_kigumi/status", &st)
	w.mu.Lock()
	if err != nil {
		w.failures++
		fails := w.failures
		w.mu.Unlock()
		slog.WarnContext(ctx, "cannot read core's status for platform health", "err", err)
		if fails >= healthUnreadable {
			h.SetStatus(condPlatformHealth, health.False, "StatusUnreadable", "Couldn't read core's status, so problems can't be reported: "+err.Error())
		}
		return
	}
	w.failures = 0
	w.mu.Unlock()
	w.findLink(ctx)
	at := w.s.now()
	notices := w.observe(st.problems(), cfg.PlatformHealth, at)
	failed, bad := 0, map[string]bool{}
	for _, n := range notices {
		if err := w.send(ctx, n); err != nil {
			failed++
			bad[n.subject] = true
			slog.WarnContext(ctx, "cannot tell of platform health", "subject", n.subject, "err", err)
		}
	}
	// A subject is told when every notice of it went; else all are sent
	// again at the next tick, replacing those that went in each inbox
	// (one dedupe key a subject).
	var told []string
	for _, n := range notices {
		if !bad[n.subject] && !slices.Contains(told, n.subject) {
			told = append(told, n.subject)
		}
	}
	w.markTold(told, at)
	if failed > 0 {
		h.SetStatus(condPlatformHealth, health.False, "SendFailed", fmt.Sprintf("%d platform health notifications could not be routed; they are tried again", failed))
		return
	}
	h.SetStatus(condPlatformHealth, health.True, "Watching", "Reads core's status every 30 seconds")
}

// healthNotice is one notification to send.
type healthNotice struct {
	subject  string
	to       []string
	state    string // problem, reminder or resolved
	active   []healthProblem
	resolved []healthProblem
}

// observe takes the problems now, keeps them and answers what to tell
// whom. A notice that cannot be sent is due again at the next tick:
// observe marks problems told only through markTold.
func (w *healthWatch) observe(now map[string]healthProblem, cfg platformHealth, at time.Time) []healthNotice {
	w.mu.Lock()
	defer w.mu.Unlock()
	es := w.st.Entries
	for k, p := range now {
		e := es[k]
		if e == nil {
			es[k] = &healthEntry{Problem: p, Since: at}
			continue
		}
		e.Problem, e.WellAt = p, time.Time{}
	}
	var gone []*healthEntry
	for k, e := range es {
		if _, ok := now[k]; ok {
			continue
		}
		if e.WellAt.IsZero() {
			e.WellAt = at
		}
		switch {
		case at.Sub(e.WellAt) < cfg.Delay:
		case !e.Notified:
			delete(es, k) // never told: nothing to say
		default:
			e.Resolved = true
			gone = append(gone, e)
		}
	}
	// By subject: what is due, what still lasts that was told, what
	// went away.
	type bySubject struct{ due, told, gone []*healthEntry }
	subs := map[string]*bySubject{}
	sub := func(s string) *bySubject {
		if subs[s] == nil {
			subs[s] = &bySubject{}
		}
		return subs[s]
	}
	for _, e := range es {
		switch {
		case e.Resolved:
		case e.WellAt.IsZero() && e.worse() && at.Sub(e.Since) >= cfg.Delay:
			sub(e.Problem.Subject).due = append(sub(e.Problem.Subject).due, e)
		case e.Notified:
			sub(e.Problem.Subject).told = append(sub(e.Problem.Subject).told, e)
		}
	}
	for _, e := range gone {
		sub(e.Problem.Subject).gone = append(sub(e.Problem.Subject).gone, e)
	}
	var out []healthNotice
	for subject, b := range subs {
		remind := len(b.told) > 0 && cfg.RemindEvery > 0 && at.Sub(w.st.Told[subject]) >= cfg.RemindEvery
		if len(b.due) == 0 && len(b.gone) == 0 && !remind {
			continue
		}
		state := "reminder"
		switch {
		case len(b.due) > 0:
			state = "problem"
		case len(b.gone) > 0:
			state = "resolved"
		}
		// Each route takes what it matches; routes to the same people
		// send one notice.
		byTo := map[string]*healthNotice{}
		for _, r := range cfg.Routes {
			var active, resolved []healthProblem
			for _, e := range append(slices.Clone(b.due), b.told...) {
				if e.WellAt.IsZero() && r.matches(subject, e.Problem.Type, e.Problem.Severity) {
					active = append(active, e.Problem)
				}
			}
			for _, e := range b.gone {
				if r.matches(subject, e.Problem.Type, e.Problem.Severity) {
					resolved = append(resolved, e.Problem)
				}
			}
			// A route only hears of a subject when what changed is
			// its: a new problem, one gone, or a reminder.
			mine := len(resolved) > 0 || remind && len(active) > 0
			for _, e := range b.due {
				mine = mine || r.matches(subject, e.Problem.Type, e.Problem.Severity)
			}
			if !mine {
				continue
			}
			to := slices.Sorted(slices.Values(r.To))
			key := strings.Join(to, ",")
			n := byTo[key]
			if n == nil {
				n = &healthNotice{subject: subject, to: to}
				byTo[key] = n
			}
			n.active = mergeProblems(n.active, active)
			n.resolved = mergeProblems(n.resolved, resolved)
		}
		for _, n := range byTo {
			n.state = state
			if len(n.active) == 0 {
				n.state = "resolved"
			}
			out = append(out, *n)
		}
		if len(byTo) == 0 {
			// No route takes it: nothing to tell, now or later.
			w.told(subject, at)
		}
	}
	slices.SortFunc(out, func(a, b healthNotice) int {
		return cmp.Or(strings.Compare(a.subject, b.subject), strings.Compare(strings.Join(a.to, ","), strings.Join(b.to, ",")))
	})
	w.save()
	return out
}

// markTold records that the subjects' notices went at at.
func (w *healthWatch) markTold(subjects []string, at time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, s := range subjects {
		w.told(s, at)
	}
	w.save()
}

// told marks subject's due problems told and forgets its resolved ones;
// w.mu held.
func (w *healthWatch) told(subject string, at time.Time) {
	lasts := false
	for k, e := range w.st.Entries {
		if e.Problem.Subject != subject {
			continue
		}
		switch {
		case e.Resolved:
			delete(w.st.Entries, k)
		case e.WellAt.IsZero():
			if e.worse() && w.due(e, at) {
				e.Notified, e.Told = true, e.Problem.Severity
			}
			lasts = lasts || e.Notified
		default:
			lasts = lasts || e.Notified
		}
	}
	if lasts {
		w.st.Told[subject] = at
	} else {
		delete(w.st.Told, subject)
	}
}

// worse says whether e is not told yet, or worse than it was told at.
func (e *healthEntry) worse() bool {
	return !e.Notified || severityRank(e.Problem.Severity) > severityRank(e.Told)
}

// due says whether e has lasted the delay at at; w.mu held.
func (w *healthWatch) due(e *healthEntry, at time.Time) bool {
	return at.Sub(e.Since) >= w.s.config().PlatformHealth.Delay
}

func mergeProblems(a, b []healthProblem) []healthProblem {
	for _, p := range b {
		if !slices.ContainsFunc(a, func(x healthProblem) bool { return x.key() == p.key() }) {
			a = append(a, p)
		}
	}
	slices.SortFunc(a, func(x, y healthProblem) int { return strings.Compare(x.Type, y.Type) })
	return a
}

// save keeps the state; a failure is logged, and the state kept in
// memory, so at worst a restart tells a problem again. w.mu held.
func (w *healthWatch) save() {
	all := map[string]string{}
	for k, e := range w.st.Entries {
		b, _ := json.Marshal(e)
		all[keptProblem+k] = string(b)
	}
	for subject, at := range w.st.Told {
		all[keptTold+subject] = at.UTC().Format(time.RFC3339Nano)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := w.kept.Save(ctx, all); err != nil {
		slog.Warn("cannot keep what platform health told; trying again at the next look", "err", err)
	}
}

// findLink finds the Status page: the ui.v1 provider's mount + /status.
func (w *healthWatch) findLink(ctx context.Context) {
	var ps []struct {
		Mount    string
		Provides []string
	}
	if err := w.s.coreGet(ctx, "/_kigumi/plugins", &ps); err != nil {
		return
	}
	link := ""
	for _, p := range ps {
		if slices.Contains(p.Provides, "ui.v1") && strings.HasPrefix(p.Mount, "/") {
			link = strings.TrimRight(p.Mount, "/") + "/status"
		}
	}
	w.mu.Lock()
	w.link = link
	w.mu.Unlock()
}

// send routes n as the hub's own notification.
func (w *healthWatch) send(ctx context.Context, n healthNotice) error {
	s := w.s
	cfg := s.config()
	to, groups, err := s.recipients(ctx, n.to, cfg.MaxRecipients)
	if err != nil {
		return err
	}
	if len(to) == 0 && len(groups) == 0 {
		return nil
	}
	w.mu.Lock()
	link := w.link
	w.mu.Unlock()
	t := topicPlatformHealth
	t.Plugin = s.name
	title, body, severity := healthText(n)
	var types []string
	for _, p := range append(slices.Clone(n.active), n.resolved...) {
		types = append(types, p.Type)
	}
	labels := map[string]string{"plugin": n.subject, "state": n.state, "conditions": clip(strings.Join(types, ","), maxLabelValue)}
	note := sent{note: note{Plugin: s.name, Topic: t.ID, Title: title, Body: body, Link: link, Severity: severity,
		Key: "platform-health/" + n.subject, Labels: labels, At: s.now().UTC()}, ID: newID(), Topic: t, Groups: groups}
	if _, err := s.route(ctx, to, note, cfg); err != nil {
		return err
	}
	s.metrics.healthNotices.WithLabelValues(n.state).Inc()
	slog.InfoContext(ctx, "platform health told", "audit", true, "subject", n.subject, "state", n.state, "to", n.to, "recipients", len(to))
	return nil
}

// healthText is a notice's title, body and severity.
func healthText(n healthNotice) (title, body, severity string) {
	line := func(p healthProblem) string {
		s := "- " + p.Type + " is False"
		if p.Type == healthStatusType {
			s = "- " + strings.ToLower(p.Reason)
		} else if p.Reason != "" {
			s += " (" + p.Reason + ")"
		}
		if p.Message != "" {
			s += ": " + p.Message
		}
		return s
	}
	var b strings.Builder
	severity = "info"
	for _, p := range n.active {
		if severityRank(p.Severity) > severityRank(severity) {
			severity = p.Severity
		}
	}
	switch {
	case len(n.active) == 0:
		title = n.subject + " is well again"
	case len(n.active) == 1 && n.active[0].Type == healthStatusType:
		title = n.subject + " is " + strings.ToLower(n.active[0].Reason)
	case len(n.active) == 1:
		title = n.subject + ": " + n.active[0].Type + " is False"
	default:
		title = fmt.Sprintf("%s has %d problems", n.subject, len(n.active))
	}
	if n.state == "reminder" {
		title = "Still: " + title
	}
	if len(n.active) > 0 {
		b.WriteString("Now:\n")
		for _, p := range n.active {
			b.WriteString(clip(line(p), 400) + "\n")
		}
	}
	if len(n.resolved) > 0 {
		b.WriteString("Well again:\n")
		for _, p := range n.resolved {
			b.WriteString("- " + p.Type + "\n")
		}
	}
	return clip(title, maxTitle), clip(strings.TrimSpace(b.String()), maxBody), severity
}
