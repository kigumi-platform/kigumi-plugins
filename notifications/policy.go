package main

import (
	"context"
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
	routeEmail     = "email"
)

// policyMatcherNames are what a policy's matchers may compare: what the
// notification is, not who it goes to, which the policy decides.
var policyMatcherNames = []string{"plugin", "topic", "severity"}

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
	p := &policy{Group: group, Inbox: d.Inbox, MinSeverity: d.MinSeverity, Topics: []string{}, Match: []matcher{}, Routes: []route{}}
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
	} `json:"spec"`
}

// readPolicy checks e. The catalog only warns about what the schema says
// is wrong, so what routing relies on is checked here; a policy that
// fails is no policy, and the group has the defaults, with the problem
// logged.
func readPolicy(e *policyEntity) (*policy, error) {
	sp := e.Spec
	p := &policy{Ref: policyKind + ":" + e.Metadata.Namespace + "/" + e.Metadata.Name, Group: sp.Group, Inbox: sp.Inbox == nil || *sp.Inbox,
		MinSeverity: cmpOr(sp.MinSeverity, "info"), Topics: orEmpty(sp.Topics), Match: orEmpty(sp.Match), Routes: orEmpty(sp.Routes)}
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
	}
	return p, nil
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

// problems adds what is wrong with p's routes as the channels are now.
func (p *policy) problems(chs []channel, email bool) {
	for _, rp := range p.routeProblems(chs, email) {
		p.Problems = append(p.Problems, rp.Error())
	}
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
	if s.core == "" {
		return nil, errors.New("core's address is not known")
	}
	var out []*policy
	for page, offset := 0, 0; ; page++ {
		if page == maxPolicyPages {
			return nil, errors.New("too many notification policies")
		}
		var ans struct {
			Items []policyEntity `json:"items"`
			Total int            `json:"total"`
		}
		q := url.Values{"kind": {policyKind}, "limit": {strconv.Itoa(policiesPage)}, "offset": {strconv.Itoa(offset)}}
		if _, err := s.coreGetAs(ctx, "/_kigumi/cap/catalog.v1/entities?"+q.Encode(), raw, &ans); err != nil {
			var ce *coreError
			if errors.As(err, &ce) && ce.status == http.StatusBadRequest {
				// The catalog does not load the kind: no policies.
				return out, nil
			}
			return nil, err
		}
		for i := range ans.Items {
			p, err := readPolicy(&ans.Items[i])
			if err != nil {
				e := &ans.Items[i]
				slog.Warn("ignoring a notification policy", "ref", policyKind+":"+e.Metadata.Namespace+"/"+e.Metadata.Name, "err", err)
				continue
			}
			out = append(out, p)
		}
		offset += len(ans.Items)
		if len(ans.Items) == 0 || offset >= ans.Total {
			return out, nil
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
