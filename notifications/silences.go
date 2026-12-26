package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"time"

	records "kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

// A silence holds back the deliveries it matches while it is in force,
// as Alertmanager's silences hold back alerts. Each has a scope: a
// person's own silences cover only their own copies, a group's only what
// reaches people through it and its own channels, and global ones (for
// administrators) everything. Only global silences cover required topics.
const (
	scopeUser   = "user"
	scopeGroup  = "group"
	scopeGlobal = "global"

	maxSilenceFor   = 90 * day
	maxMatchers     = 10
	maxMatcherValue = 200
	maxComment      = 500
)

// Matcher fields a silence can test, besides label.<key>.
var matcherNames = []string{"plugin", "topic", "severity", "channel", "recipient", "group"}

var labelMatcher = regexp.MustCompile(`^label\.[a-z][a-z0-9.-]{0,62}$`)

type matcher struct {
	Name  string `json:"name"`
	Op    string `json:"op"` // =, !=, =~, !~
	Value string `json:"value"`

	re *regexp.Regexp
}

type silence struct {
	ID       string    `json:"id"`
	Scope    string    `json:"scope"`
	Owner    string    `json:"owner,omitempty"` // the user or group; "" for global
	Matchers []matcher `json:"matchers"`
	Starts   time.Time `json:"startsAt"`
	Ends     time.Time `json:"endsAt"`
	Comment  string    `json:"comment"`
	By       string    `json:"createdBy"`
	Created  time.Time `json:"createdAt"`
	// EndedBy is who ended it early, if anyone did.
	EndedBy string `json:"endedBy,omitempty"`
}

// state is pending, active or expired at now.
func (s *silence) state(now time.Time) string {
	switch {
	case !now.Before(s.Ends):
		return "expired"
	case now.Before(s.Starts):
		return "pending"
	}
	return "active"
}

// check validates the silence for creation at now and compiles its
// regexes.
func (s *silence) check(now time.Time) error {
	if len(s.Matchers) == 0 || len(s.Matchers) > maxMatchers {
		return fmt.Errorf("a silence has 1 to %d matchers", maxMatchers)
	}
	if err := compileMatchers("", s.Matchers, matcherNames); err != nil {
		return err
	}
	switch {
	case !s.Ends.After(s.Starts):
		return errors.New("endsAt must be after startsAt")
	case !s.Ends.After(now):
		return errors.New("endsAt is in the past")
	case s.Ends.Sub(maxTime(s.Starts, now)) > maxSilenceFor:
		return fmt.Errorf("a silence lasts at most %d days", int(maxSilenceFor/day))
	case len(s.Comment) > maxComment || strings.TrimSpace(s.Comment) == "":
		return fmt.Errorf("say why, in 1 to %d characters (comment)", maxComment)
	}
	return nil
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// compileMatchers checks matchers, which may compare names or labels,
// and compiles their regular expressions. where prefixes the errors.
func compileMatchers(where string, ms []matcher, names []string) error {
	if where != "" {
		where += ": "
	}
	for i := range ms {
		m := &ms[i]
		if !slices.Contains(names, m.Name) && !labelMatcher.MatchString(m.Name) {
			return fmt.Errorf("%smatcher %q: name is one of %s or label.<key>", where, m.Name, strings.Join(names, ", "))
		}
		if len(m.Value) > maxMatcherValue {
			return fmt.Errorf("%smatcher %s: value has at most %d characters", where, m.Name, maxMatcherValue)
		}
		switch m.Op {
		case "=", "!=":
		case "=~", "!~":
			re, err := regexp.Compile("^(?:" + m.Value + ")$")
			if err != nil {
				return fmt.Errorf("%smatcher %s: %v", where, m.Name, err)
			}
			m.re = re
		default:
			return fmt.Errorf("%smatcher %s: op is =, !=, =~ or !~", where, m.Name)
		}
	}
	return nil
}

// subject is one delivery as silences see it.
type subject struct {
	Plugin, Topic, Severity, Channel string
	Recipient                        string // the person, or the group for a group's own channel
	Group                            string // the group it goes through, "" when direct
	Labels                           map[string]string
	Required                         bool
}

func (m *matcher) value(d *subject) string {
	switch m.Name {
	case "plugin":
		return d.Plugin
	case "topic":
		return d.Topic
	case "severity":
		return d.Severity
	case "channel":
		return d.Channel
	case "recipient":
		return d.Recipient
	case "group":
		return d.Group
	}
	return d.Labels[strings.TrimPrefix(m.Name, "label.")]
}

func (m *matcher) matches(d *subject) bool {
	v := m.value(d)
	switch m.Op {
	case "=":
		return v == m.Value
	case "!=":
		return v != m.Value
	case "=~":
		return m.re.MatchString(v)
	default:
		return !m.re.MatchString(v)
	}
}

// covers reports whether the silence holds back d at now: in force, in
// scope and every matcher matching.
func (s *silence) covers(d *subject, now time.Time) bool {
	if s.state(now) != "active" {
		return false
	}
	switch s.Scope {
	case scopeUser:
		if d.Required || d.Recipient != s.Owner {
			return false
		}
	case scopeGroup:
		if d.Required || d.Group != s.Owner && d.Recipient != s.Owner {
			return false
		}
	}
	for i := range s.Matchers {
		if !s.Matchers[i].matches(d) {
			return false
		}
	}
	return true
}

// silences keeps them in the database.
type silences struct{ db *records.DB }

// all answers every silence, oldest first, ready to match.
func (ss *silences) all(ctx context.Context) ([]*silence, error) {
	var out []*silence
	err := ss.db.Each(ctx, `SELECT silence FROM silences ORDER BY created, id`, nil, func(scan func(...any) error) error {
		s, err := scanSilence(scan)
		if err == nil {
			out = append(out, s)
		}
		return err
	})
	return out, err
}

func scanSilence(scan func(...any) error) (*silence, error) {
	var (
		b string
		s silence
	)
	if err := scan(&b); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(b), &s); err != nil {
		return nil, err
	}
	for i := range s.Matchers {
		if m := &s.Matchers[i]; m.Op == "=~" || m.Op == "!~" {
			var err error
			if m.re, err = regexp.Compile("^(?:" + m.Value + ")$"); err != nil {
				return nil, fmt.Errorf("silence %s: %w", s.ID, err)
			}
		}
	}
	return &s, nil
}

func (ss *silences) add(ctx context.Context, s *silence) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	_, err = ss.db.Exec(ctx, `INSERT INTO silences (id, created, ends, silence) VALUES (?, ?, ?, ?)`, s.ID, records.Nanos(s.Created), records.Nanos(s.Ends), string(b))
	return err
}

// end ends silence id at now, by user, when may allows it.
func (ss *silences) end(ctx context.Context, id, by string, now time.Time, may func(*silence) bool) (silence, error) {
	var ended silence
	err := ss.db.Tx(ctx, func(tx *records.Tx) error {
		// The update keeps others from ending it at the same time.
		n, err := tx.Exec(`UPDATE silences SET ends = ends WHERE id = ?`, records.Text(id))
		if err != nil {
			return err
		}
		if n == 0 {
			return errNotFound
		}
		var s *silence
		err = tx.Each(`SELECT silence FROM silences WHERE id = ?`, []any{id}, func(scan func(...any) error) (err error) {
			s, err = scanSilence(scan)
			return err
		})
		switch {
		case err != nil:
			return err
		case s == nil || !may(s):
			return errNotFound
		case s.state(now) == "expired":
			ended = *s
			return errEnded
		}
		s.Ends, s.EndedBy = now, by
		if s.Starts.After(now) {
			s.Starts = now
		}
		b, err := json.Marshal(s)
		if err != nil {
			return err
		}
		ended = *s
		_, err = tx.Exec(`UPDATE silences SET ends = ?, silence = ? WHERE id = ?`, records.Nanos(s.Ends), string(b), id)
		return err
	})
	return ended, err
}

var (
	errNotFound = errors.New("not found")
	errEnded    = errors.New("ended already")
)

// silencedBy answers the id of the silence among all that holds back d at
// now, "" for none.
func silencedBy(all []*silence, d *subject, now time.Time) string {
	for _, s := range all {
		if s.covers(d, now) {
			if d.Required {
				slog.Warn("a global silence held back a required notification", "audit", true, "silence", s.ID, "plugin", d.Plugin, "topic", d.Topic, "recipient", d.Recipient)
			}
			return s.ID
		}
	}
	return ""
}

// visible answers the silences may lets someone see, newest first.
func (ss *silences) visible(ctx context.Context, may func(*silence) bool) ([]silence, error) {
	all, err := ss.all(ctx)
	if err != nil {
		return nil, err
	}
	var out []silence
	for _, s := range slices.Backward(all) {
		if may(s) {
			out = append(out, *s)
		}
	}
	return out, nil
}

// prune forgets silences that ended before cut.
func (ss *silences) prune(ctx context.Context, cut time.Time) error {
	_, err := ss.db.Exec(ctx, `DELETE FROM silences WHERE ends < ?`, records.Nanos(cut))
	return err
}

// topicSilenceMade is the hub's own topic: a silence someone made for you
// or a group of yours.
var topicSilenceMade = topic{ID: "silence-made", Title: "Silence made for you or your group",
	Description: "Someone else silenced notifications for you, or for a group you are in"}

// tellSilenced tells those a silence holds back for, other than who made
// it: a group's members (and the group's own channels), or the person an
// administrator silenced for. Telling is best effort: the silence stands.
func (s *server) tellSilenced(ctx context.Context, prefix string, x *silence) {
	if x.Scope == scopeGlobal || x.Scope == scopeUser && x.Owner == x.By {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	cfg := s.config()
	to, groups, err := s.recipients(ctx, []string{x.Owner}, cfg.MaxRecipients)
	if err != nil {
		slog.WarnContext(ctx, "cannot tell about a silence", "silence", x.ID, "err", err)
		return
	}
	to = slices.DeleteFunc(to, func(r recipient) bool { return r.User == x.By })
	if len(to) == 0 && len(groups) == 0 {
		return
	}
	by := refName(x.By)
	if p, err := s.people.get(ctx, x.By); err == nil && p.Name != "" {
		by = p.Name
	}
	whom := "you"
	if x.Scope == scopeGroup {
		whom = refName(x.Owner)
		if len(groups) == 1 && groups[0].Name != "" {
			whom = groups[0].Name
		}
	}
	var what []string
	for _, m := range x.Matchers {
		what = append(what, m.Name+" "+m.Op+" "+m.Value)
	}
	t := topicSilenceMade
	t.Plugin = s.name
	n := sent{note: note{Plugin: s.name, Topic: t.ID, Title: by + " silenced notifications for " + whom,
		Body: "Until {ends}: " + strings.Join(what, ", ") + ".\nWhy: " + x.Comment, Timestamps: map[string]time.Time{"ends": x.Ends},
		Link: prefix + "/silences/", Severity: "info", Key: "silence-" + x.ID, Labels: map[string]string{"silence": x.ID}, At: s.now().UTC()},
		ID: newID(), Topic: t, Groups: groups}
	if _, err := s.route(ctx, to, n, cfg); err != nil {
		slog.WarnContext(ctx, "cannot tell about a silence", "silence", x.ID, "err", err)
	}
}

// refName is a ref's name without its kind and the default namespace.
func refName(ref string) string {
	_, rest, _ := strings.Cut(ref, ":")
	return strings.TrimPrefix(rest, "default/")
}
