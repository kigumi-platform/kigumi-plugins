package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
	"kigumi.sadman.xyz/kigumi/spec/schedule"
)

// A group's notifications are routed by its NotificationPolicy, a catalog
// entity (kind NotificationPolicy, group notify.kigumi), so a team's
// routing is code, reviewed like any other: whether members get inbox
// copies, what the group takes, and routes to its email and its
// destinations, such as its Webhook entities. A group without one has the
// config's groupDefaults.

const (
	policyKind     = "notificationpolicy.notify.kigumi"
	policiesTTL    = 30 * time.Second
	policiesPage   = 1000
	maxPolicyPages = 100
	maxRoutes      = 20
	maxPolicyMatch = 20
	maxMutes       = 20
	maxSchedules   = 10 // of one mute or route
	maxMuteComment = 500
	routeEmail     = "email"
)

// policyMatcherNames are what a policy's matchers may compare: what the
// notification is, not who it goes to, which the policy decides.
var policyMatcherNames = []string{"plugin", "topic", "severity"}

// muteMatcherNames are what a mute's matchers may compare: also the
// channel, so a group can mute its email but not its pager.
var muteMatcherNames = []string{"plugin", "topic", "severity", "channel"}

// policy is a group's routing, as the hub applies it.
type policy struct {
	// Ref is the NotificationPolicy's ref; "" for groupDefaults.
	Ref   string `json:"ref,omitempty"`
	Group string `json:"group"`
	// Inbox is whether members get it in their inboxes.
	Inbox bool `json:"inbox"`
	// MinSeverity, Topics and Match are what the group takes, on every
	// channel: at least this severity, only these topics when any
	// ("<plugin>/<topic>"), and every matcher matching.
	MinSeverity string    `json:"minSeverity"`
	Topics      []string  `json:"topics"`
	Match       []matcher `json:"match"`
	// Routes send what the group takes on to its channels: every route
	// that matches, once each.
	Routes []route `json:"routes"`
	// Mute holds back what the group takes while its schedules are
	// active, as silences of the group's would.
	Mute []mute `json:"mute"`
	// Problems are what is wrong with the entity, such as a route to a
	// webhook the group may not use; each is logged and shown.
	Problems []string `json:"problems,omitempty"`
}

// route is one way out for what a group takes: to "email", the group's
// own address, or "<channel>/<destination>", with its own filter.
type route struct {
	To          string    `json:"to"`
	MinSeverity string    `json:"minSeverity,omitempty"`
	Topics      []string  `json:"topics,omitempty"`
	Match       []matcher `json:"match,omitempty"`
	// ActiveDuring, when set, are the schedules (full refs) the route
	// sends during: any of them active.
	ActiveDuring []string `json:"activeDuring,omitempty"`
	// MutedDuring are schedules (full refs) during which what the route
	// sends is held back: any of them active.
	MutedDuring []string `json:"mutedDuring,omitempty"`
	// Now is what the route does now by its schedules, as the groups list
	// shows it ("" elsewhere): routeSending, routeInactive (out of
	// ActiveDuring) or routeMuted (in MutedDuring).
	Now string `json:"now,omitempty"`
}

// What a route does now, by its schedules; out of activeDuring comes
// first, since the route does not apply at all.
const (
	routeSending  = "sending"
	routeInactive = "inactive"
	routeMuted    = "muted"
)

// nowAt answers what the route does at now: routeSending, routeInactive
// or routeMuted.
func (r *route) nowAt(now time.Time, sched schedules) string {
	switch {
	case !r.activeAt(now, sched):
		return routeInactive
	case r.mutedAt(now, sched):
		return routeMuted
	}
	return routeSending
}

// mute is a recurring silence of the group's: during any of its schedules
// (full refs), what matches is held back.
type mute struct {
	During  []string  `json:"during"`
	Match   []matcher `json:"match"`
	Comment string    `json:"comment"`
	// ActiveNow is whether it mutes now, as the groups list shows it; nil
	// elsewhere.
	ActiveNow *bool `json:"activeNow,omitempty"`
}

// schedules answers a schedule by full ref: nil for one the catalog does
// not have or cannot use, with why.
type schedules func(ref string) (*schedule.Schedule, error)

// active reports whether any of refs is active at now, a schedule that
// cannot be used counting as active when whenUnusable, else as not.
func active(refs []string, now time.Time, sched schedules, whenUnusable bool) bool {
	for _, ref := range refs {
		sc, err := sched(ref)
		if err != nil {
			if whenUnusable {
				return true
			}
			continue
		}
		if sc.Active(now) {
			return true
		}
	}
	return false
}

// activeAt reports whether the route sends at now: always without
// ActiveDuring; else while any of its schedules is active, one that
// cannot be used counting as active, so nothing is lost to a mistake.
func (r *route) activeAt(now time.Time, sched schedules) bool {
	return len(r.ActiveDuring) == 0 || active(r.ActiveDuring, now, sched, true)
}

// activeAt reports whether the mute is in force at now: while any of its
// schedules is active; one that cannot be used mutes nothing.
func (m *mute) activeAt(now time.Time, sched schedules) bool {
	return active(m.During, now, sched, false)
}

// mutedAt reports whether the route is muted at now: while any of its
// MutedDuring is active; one that cannot be used mutes nothing.
func (r *route) mutedAt(now time.Time, sched schedules) bool {
	return active(r.MutedDuring, now, sched, false)
}

// routeMuting answers, as "<policy ref> routes[<i>]", whether route i of p
// holds back d at now; "" when not, and never for a required topic.
func (p *policy) routeMuting(i int, d *subject, now time.Time, sched schedules) string {
	if d.Required || !p.Routes[i].mutedAt(now, sched) {
		return ""
	}
	return fmt.Sprintf("%s routes[%d]", p.Ref, i)
}

// muting answers which of p's mutes holds back d at now, as "<policy ref>
// mute[<i>]", "" for none; never a required topic.
func (p *policy) muting(d *subject, now time.Time, sched schedules) string {
	if d.Required {
		return ""
	}
	for i := range p.Mute {
		m := &p.Mute[i]
		if takes(d, "", nil, m.Match) && m.activeAt(now, sched) {
			return fmt.Sprintf("%s mute[%d]", p.Ref, i)
		}
	}
	return ""
}

// takes reports whether a filter of min, topics and match lets d through.
func takes(d *subject, min string, topics []string, match []matcher) bool {
	if min != "" && slices.Index(severities, d.Severity) < slices.Index(severities, min) {
		return false
	}
	if len(topics) > 0 && !slices.Contains(topics, d.Plugin+"/"+d.Topic) {
		return false
	}
	for i := range match {
		if !match[i].matches(d) {
			return false
		}
	}
	return true
}

// takes reports whether the group takes d; required topics it always
// takes.
func (p *policy) takes(d *subject) bool {
	return d.Required || takes(d, p.MinSeverity, p.Topics, p.Match)
}

// matches reports whether the route sends d on; required topics go on
// every route.
func (r *route) matches(d *subject) bool {
	return d.Required || takes(d, r.MinSeverity, r.Topics, r.Match)
}

// defaultPolicy is a group's routing without a NotificationPolicy.
func defaultPolicy(group string, d groupDefaults) *policy {
	p := &policy{Group: group, Inbox: d.Inbox, MinSeverity: d.MinSeverity, Topics: []string{}, Match: []matcher{}, Routes: []route{}, Mute: []mute{}}
	if d.Email {
		p.Routes = append(p.Routes, route{To: routeEmail})
	}
	return p
}

// groupDefaults are the config's routing for groups without a policy.
type groupDefaults struct {
	Inbox       bool   `json:"inbox"`
	MinSeverity string `json:"minSeverity"`
	Email       bool   `json:"email"`
}

// policyEntity is the part of a NotificationPolicy entity read here; the
// catalog gives spec.group as a full ref.
type policyEntity struct {
	Metadata struct {
		Name      string `json:"name"`
		Namespace string `json:"namespace"`
	} `json:"metadata"`
	Spec struct {
		Group       string    `json:"group"`
		Inbox       *bool     `json:"inbox"`
		MinSeverity string    `json:"minSeverity"`
		Topics      []string  `json:"topics"`
		Match       []matcher `json:"match"`
		Routes      []route   `json:"routes"`
		Mute        []mute    `json:"mute"`
	} `json:"spec"`
}

// readPolicy checks e. The catalog only warns about what the schema says
// is wrong, so what routing relies on is checked here; a policy that
// fails is no policy, and the group has the defaults, with the problem
// logged.
func readPolicy(e *policyEntity) (*policy, error) {
	var err error
	sp := e.Spec
	p := &policy{Ref: policyKind + ":" + e.Metadata.Namespace + "/" + e.Metadata.Name, Group: sp.Group, Inbox: sp.Inbox == nil || *sp.Inbox,
		MinSeverity: cmpOr(sp.MinSeverity, "info"), Topics: orEmpty(sp.Topics), Match: orEmpty(sp.Match), Routes: orEmpty(sp.Routes), Mute: orEmpty(sp.Mute)}
	if !isGroupRef(p.Group) {
		return nil, fmt.Errorf("spec.group %q is not a group", p.Group)
	}
	if err := checkFilter("spec", p.MinSeverity, p.Topics, p.Match); err != nil {
		return nil, err
	}
	if len(p.Routes) > maxRoutes {
		return nil, fmt.Errorf("spec.routes: at most %d", maxRoutes)
	}
	for i := range p.Routes {
		r := &p.Routes[i]
		where := fmt.Sprintf("spec.routes[%d]", i)
		if r.To != routeEmail && !strings.Contains(r.To, "/") {
			return nil, fmt.Errorf("%s.to %q: email, or <channel>/<destination> such as webhook/dev-pager", where, r.To)
		}
		if err := checkFilter(where, r.MinSeverity, r.Topics, r.Match); err != nil {
			return nil, err
		}
		if r.ActiveDuring != nil {
			if r.ActiveDuring, err = scheduleRefs(where+".activeDuring", r.ActiveDuring); err != nil {
				return nil, err
			}
		}
		if r.MutedDuring != nil {
			if r.MutedDuring, err = scheduleRefs(where+".mutedDuring", r.MutedDuring); err != nil {
				return nil, err
			}
		}
		r.Now = ""
	}
	if len(p.Mute) > maxMutes {
		return nil, fmt.Errorf("spec.mute: at most %d", maxMutes)
	}
	for i := range p.Mute {
		m := &p.Mute[i]
		where := fmt.Sprintf("spec.mute[%d]", i)
		if m.During, err = scheduleRefs(where+".during", m.During); err != nil {
			return nil, err
		}
		m.Match = orEmpty(m.Match)
		if len(m.Match) > maxPolicyMatch {
			return nil, fmt.Errorf("%s.match: at most %d", where, maxPolicyMatch)
		}
		if err := compileMatchers(where+".match", m.Match, muteMatcherNames); err != nil {
			return nil, err
		}
		if c := strings.TrimSpace(m.Comment); c == "" || len(m.Comment) > maxMuteComment {
			return nil, fmt.Errorf("%s.comment: say why, in 1 to %d characters", where, maxMuteComment)
		}
		m.ActiveNow = nil
	}
	return p, nil
}

// scheduleRefs checks a list of schedule refs and answers them in full, as
// the catalog writes refs: schedule:<namespace>/<name>, the namespace
// default when left out.
func scheduleRefs(where string, refs []string) ([]string, error) {
	if len(refs) == 0 || len(refs) > maxSchedules {
		return nil, fmt.Errorf("%s: 1 to %d schedules", where, maxSchedules)
	}
	out := make([]string, len(refs))
	for i, s := range refs {
		ref, err := catalogspec.ParseRef(s, "schedule")
		if err == nil && !strings.HasPrefix(ref, "schedule:") {
			err = fmt.Errorf("%q is not a schedule", s)
		}
		if err != nil {
			return nil, fmt.Errorf("%s[%d]: %v", where, i, err)
		}
		out[i] = ref
	}
	return out, nil
}

// checkFilter checks a policy's or route's filter and compiles its
// matchers.
func checkFilter(where, min string, topics []string, match []matcher) error {
	if min != "" && !slices.Contains(severities, min) {
		return fmt.Errorf("%s.minSeverity is info, warning or danger", where)
	}
	if len(topics) > maxGroupTopics {
		return fmt.Errorf("%s.topics: at most %d", where, maxGroupTopics)
	}
	for _, t := range topics {
		if !topicKeyRE.MatchString(t) {
			return fmt.Errorf("%s.topics: %q is not plugin/topic", where, t)
		}
	}
	if len(match) > maxPolicyMatch {
		return fmt.Errorf("%s.match: at most %d", where, maxPolicyMatch)
	}
	return compileMatchers(where+".match", match, policyMatcherNames)
}

// Why a route cannot be resolved; errNoDestination may be a destination
// still to come, as in a change that adds it with the policy.
var (
	errNoChannel     = errors.New("no such channel")
	errNoDestination = errors.New("no such destination")
	errNotAllowed    = errors.New("destination not allowed")
	errNoSchedule    = errors.New("no such schedule")
)

// resolveError is one of those, with its own message.
type resolveError struct {
	kind error
	msg  string
}

func (e *resolveError) Error() string        { return e.msg }
func (e *resolveError) Is(target error) bool { return target == e.kind }

func resolveErr(kind error, format string, a ...any) error {
	return &resolveError{kind, fmt.Sprintf(format, a...)}
}

// resolve is the channel and destination a route goes to: a destination
// without a namespace is in the policy's, when the channel names its
// destinations by namespace.
func (p *policy) resolve(r *route, chs []channel) (channel, string, string, error) {
	chID, dest, _ := strings.Cut(r.To, "/")
	ch, ok := channelByID(chs, chID)
	if !ok {
		return channel{}, chID, dest, resolveErr(errNoChannel, "no channel %s is installed", chID)
	}
	if !ch.has(dest) && !strings.Contains(dest, "/") && p.Ref != "" {
		_, rest, _ := strings.Cut(p.Ref, ":")
		ns, _, _ := strings.Cut(rest, "/")
		if ch.has(ns + "/" + dest) {
			dest = ns + "/" + dest
		}
	}
	switch {
	case !ch.has(dest):
		return ch, chID, dest, resolveErr(errNoDestination, "channel %s has no destination %s", chID, dest)
	case !ch.allows(dest, p.Group):
		return ch, chID, dest, resolveErr(errNotAllowed, "%s may not use %s/%s: it is another group's", p.Group, chID, dest)
	}
	return ch, chID, dest, nil
}

// routeProblem is what is wrong with one of a policy's routes.
type routeProblem struct {
	index int
	to    string
	err   error
}

func (rp routeProblem) Error() string { return "route to " + rp.to + ": " + rp.err.Error() }

// routeProblems are what is wrong with p's routes as the channels are now.
func (p *policy) routeProblems(chs []channel, email bool) []routeProblem {
	var out []routeProblem
	for i := range p.Routes {
		r := &p.Routes[i]
		if r.To == routeEmail {
			if !email {
				out = append(out, routeProblem{i, r.To, resolveErr(errNoChannel, "no email channel is installed")})
			}
			continue
		}
		if _, _, _, err := p.resolve(r, chs); err != nil {
			out = append(out, routeProblem{i, r.To, err})
		}
	}
	return out
}

// scheduleProblem is a schedule one of a policy's mutes or routes names
// that cannot be used: field is where, such as spec.mute[0].during[1].
type scheduleProblem struct {
	field string
	err   error
	mute  bool
}

func (sp scheduleProblem) Error() string { return sp.field + ": " + sp.message() }

// message is what is wrong and what the hub does instead.
func (sp scheduleProblem) message() string {
	if sp.mute {
		return sp.err.Error() + ", so it mutes nothing"
	}
	return sp.err.Error() + ", so the route sends at any time"
}

// scheduleProblems are the schedules p's mutes and routes name that cannot
// be used, as the catalog has them now.
func (p *policy) scheduleProblems(sched schedules) []scheduleProblem {
	var out []scheduleProblem
	for i := range p.Mute {
		for j, ref := range p.Mute[i].During {
			if _, err := sched(ref); err != nil {
				out = append(out, scheduleProblem{fmt.Sprintf("spec.mute[%d].during[%d]", i, j), err, true})
			}
		}
	}
	for i := range p.Routes {
		for j, ref := range p.Routes[i].ActiveDuring {
			if _, err := sched(ref); err != nil {
				out = append(out, scheduleProblem{fmt.Sprintf("spec.routes[%d].activeDuring[%d]", i, j), err, false})
			}
		}
		for j, ref := range p.Routes[i].MutedDuring {
			if _, err := sched(ref); err != nil {
				out = append(out, scheduleProblem{fmt.Sprintf("spec.routes[%d].mutedDuring[%d]", i, j), err, true})
			}
		}
	}
	return out
}

// problems adds what is wrong with p's routes and schedules as the
// channels and schedules are now.
func (p *policy) problems(chs []channel, email bool, sched schedules) {
	for _, rp := range p.routeProblems(chs, email) {
		p.Problems = append(p.Problems, rp.Error())
	}
	for _, sp := range p.scheduleProblems(sched) {
		p.Problems = append(p.Problems, sp.Error())
	}
}

// withNow is a copy of p for the groups list, with what each route does
// at now and whether each mute is in force.
func (p *policy) withNow(now time.Time, sched schedules) *policy {
	cp := *p
	cp.Problems = slices.Clone(p.Problems)
	cp.Routes = slices.Clone(p.Routes)
	cp.Mute = slices.Clone(p.Mute)
	for i := range cp.Routes {
		cp.Routes[i].Now = cp.Routes[i].nowAt(now, sched)
	}
	for i := range cp.Mute {
		on := cp.Mute[i].activeAt(now, sched)
		cp.Mute[i].ActiveNow = &on
	}
	return &cp
}

// policyCache holds the catalog's policies by group, read with the
// plugin's token and asked again after policiesTTL; when the catalog
// cannot be asked, the last ones stay.
type policyCache struct {
	s *server

	mu      sync.Mutex
	byGroup map[string]*policy
	fetched time.Time
}

// of answers group's policy, or nil for the defaults.
func (c *policyCache) of(ctx context.Context, group string) *policy {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.byGroup == nil || c.s.now().Sub(c.fetched) >= policiesTTL {
		ps, err := c.s.fetchPolicies(ctx, "")
		switch {
		case err == nil:
			c.byGroup, c.fetched = byGroup(ps), c.s.now()
		case c.byGroup == nil:
			slog.Warn("cannot read notification policies from the catalog; groups have the defaults", "err", err)
			c.byGroup, c.fetched = map[string]*policy{}, c.s.now().Add(-policiesTTL+5*time.Second) // ask again soon
		default:
			slog.Warn("cannot read notification policies from the catalog; keeping the last ones", "err", err)
		}
	}
	return c.byGroup[group]
}

// byGroup keeps the first policy of each group, by ref; another for the
// same group is logged and left out.
func byGroup(ps []*policy) map[string]*policy {
	out := map[string]*policy{}
	for _, p := range ps {
		if first, ok := out[p.Group]; ok {
			slog.Warn("a group has two notification policies; the first applies", "group", p.Group, "applies", first.Ref, "ignored", p.Ref)
			continue
		}
		out[p.Group] = p
	}
	return out
}

// fetchPolicies reads every NotificationPolicy the catalog has: as the
// plugin, or as the person whose identity raw is, so they see only those
// they may read. Policies that fail readPolicy are logged and left out.
func (s *server) fetchPolicies(ctx context.Context, raw string) ([]*policy, error) {
	var out []*policy
	err := s.listEntities(ctx, policyKind, raw, func(b json.RawMessage) {
		var e policyEntity
		if err := json.Unmarshal(b, &e); err != nil {
			slog.Warn("ignoring a notification policy that cannot be read", "err", err)
			return
		}
		p, err := readPolicy(&e)
		if err != nil {
			slog.Warn("ignoring a notification policy", "ref", policyKind+":"+e.Metadata.Namespace+"/"+e.Metadata.Name, "err", err)
			return
		}
		out = append(out, p)
	})
	return out, err
}

// listEntities calls each with every entity of kind the catalog has, as
// the plugin or as the person whose identity raw is. A catalog that does
// not load the kind has none.
func (s *server) listEntities(ctx context.Context, kind, raw string, each func(json.RawMessage)) error {
	if s.core == "" {
		return errors.New("core's address is not known")
	}
	for page, offset := 0, 0; ; page++ {
		if page == maxPolicyPages {
			return fmt.Errorf("too many %s entities", kind)
		}
		var ans struct {
			Items []json.RawMessage `json:"items"`
			Total int               `json:"total"`
		}
		q := url.Values{"kind": {kind}, "limit": {strconv.Itoa(policiesPage)}, "offset": {strconv.Itoa(offset)}}
		if _, err := s.coreGetAs(ctx, "/_kigumi/cap/catalog.v1/entities?"+q.Encode(), raw, &ans); err != nil {
			var ce *coreError
			if errors.As(err, &ce) && ce.status == http.StatusBadRequest {
				return nil // the catalog does not load the kind
			}
			return err
		}
		for _, it := range ans.Items {
			each(it)
		}
		offset += len(ans.Items)
		if len(ans.Items) == 0 || offset >= ans.Total {
			return nil
		}
	}
}

// policyOf answers group's routing: its policy, or the defaults.
func (s *server) policyOf(ctx context.Context, group string, cfg *config) *policy {
	if p := s.policies.of(ctx, group); p != nil {
		return p
	}
	return defaultPolicy(group, cfg.GroupDefaults)
}
