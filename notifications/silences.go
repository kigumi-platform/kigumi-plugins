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
	clockSkew       = time.Minute // a browser's clock may be a little ahead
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
	// ReplacedBy is the silence that took over when someone changed what
	// this one matches while it was in force.
	ReplacedBy string `json:"replacedBy,omitempty"`
	// Revision counts its changes, so that two people changing it at once
	// don't undo each other's.
	Revision int `json:"revision"`
	// ChangedBy and Changed are of the last change.
	ChangedBy string     `json:"changedBy,omitempty"`
	Changed   *time.Time `json:"changedAt,omitempty"`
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

// check validates the silence as made or changed at now and compiles its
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
	case s.Ends.Sub(maxTime(s.Starts, now)) > maxSilenceFor+clockSkew:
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
	return ss.db.Tx(ctx, func(tx *records.Tx) error { return insertSilence(tx, s) })
}

func insertSilence(tx *records.Tx, s *silence) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO silences (id, created, ends, silence) VALUES (?, ?, ?, ?)`, s.ID, records.Nanos(s.Created), records.Nanos(s.Ends), string(b))
	return err
}

func updateSilence(tx *records.Tx, s *silence) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`UPDATE silences SET ends = ?, silence = ? WHERE id = ?`, records.Nanos(s.Ends), string(b), s.ID)
	return err
}

// lockSilence answers silence id for a change in tx, which keeps others
// from changing it meanwhile: errNotFound when there is none or may
// refuses it, errEnded, with the silence, once it has ended.
func lockSilence(tx *records.Tx, id string, now time.Time, may func(*silence) bool) (*silence, error) {
	n, err := tx.Exec(`UPDATE silences SET ends = ends WHERE id = ?`, records.Text(id))
	if err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, errNotFound
	}
	var s *silence
	err = tx.Each(`SELECT silence FROM silences WHERE id = ?`, []any{id}, func(scan func(...any) error) (err error) {
		s, err = scanSilence(scan)
		return err
	})
	switch {
	case err != nil:
		return nil, err
	case s == nil || !may(s):
		return nil, errNotFound
	case s.state(now) == "expired":
		return s, errEnded
	}
	return s, nil
}

// end ends silence id at now, by user, when may allows it.
func (ss *silences) end(ctx context.Context, id, by string, now time.Time, may func(*silence) bool) (silence, error) {
	var ended silence
	err := ss.db.Tx(ctx, func(tx *records.Tx) error {
		s, err := lockSilence(tx, id, now, may)
		if s != nil {
			ended = *s
		}
		if err != nil {
			return err
		}
		s.endNow(by, now)
		ended = *s
		return updateSilence(tx, s)
	})
	return ended, err
}

func (s *silence) endNow(by string, now time.Time) {
	s.Ends, s.EndedBy = now, by
	if s.Starts.After(now) {
		s.Starts = now
	}
}

// silenceChange is what may change of a silence; whose it is may not.
type silenceChange struct {
	Matchers []matcher
	Starts   time.Time // zero to keep it
	Ends     time.Time
	Comment  string
	Revision int // the one the change was made from
}

// change changes silence id at now, by user, when may allows it, and
// answers it before and after. In force, its start stays; and when what it
// matches changes, it ends and a new one with newID takes over at once, so
// that the record says what was held back when.
func (ss *silences) change(ctx context.Context, id, newID, by string, c silenceChange, now time.Time, may func(*silence) bool) (before, after silence, err error) {
	err = ss.db.Tx(ctx, func(tx *records.Tx) error {
		s, err := lockSilence(tx, id, now, may)
		if err != nil {
			return err
		}
		if s.Revision != c.Revision {
			return errChanged
		}
		before = *s
		next := *s
		next.Matchers, next.Ends, next.Comment = c.Matchers, c.Ends, c.Comment
		active := s.state(now) == "active"
		switch {
		case c.Starts.IsZero(), active && !c.Starts.After(now): // it may have started while the form was open
		case active:
			return invalidSilence{errors.New("the silence has started, so its start can't change")}
		default:
			next.Starts = maxTime(c.Starts, now)
		}
		if err := next.check(now); err != nil {
			return invalidSilence{err}
		}
		if active && !slices.EqualFunc(s.Matchers, next.Matchers, sameMatcher) {
			next.ID, next.Starts, next.Created, next.By = newID, now, now, by
			next.Revision, next.ChangedBy, next.Changed = 0, "", nil
			after = next
			s.endNow(by, now)
			s.ReplacedBy = newID
			if err := updateSilence(tx, s); err != nil {
				return err
			}
			return insertSilence(tx, &next)
		}
		next.Revision++
		next.ChangedBy, next.Changed = by, &now
		after = next
		return updateSilence(tx, &next)
	})
	return before, after, err
}

func sameMatcher(a, b matcher) bool { return a.Name == b.Name && a.Op == b.Op && a.Value == b.Value }

// invalidSilence is a change the caller has to correct.
type invalidSilence struct{ error }

var (
	errNotFound = errors.New("not found")
	errEnded    = errors.New("ended already")
	errChanged  = errors.New("changed meanwhile")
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

// visible answers the silences may lets someone see: the newest first, or
// of those that ended, the last to end first. state is "current" for those
// in force or to come, "expired" for the ended, "" for all.
func (ss *silences) visible(ctx context.Context, state string, now time.Time, may func(*silence) bool) ([]silence, error) {
	all, err := ss.all(ctx)
	if err != nil {
		return nil, err
	}
	var out []silence
	for _, s := range slices.Backward(all) {
		if may(s) && (state == "" || (state == "expired") == (s.state(now) == "expired")) {
			out = append(out, *s)
		}
	}
	if state == "expired" {
		slices.SortStableFunc(out, func(a, b silence) int { return b.Ends.Compare(a.Ends) })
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
	Description: "Someone else silenced notifications for you, or for a group you are in, or changed such a silence"}

// tellSilenced tells those a silence holds back for, other than by, who
// made it, or changed it from was: a group's members (and the group's own
// channels), or the person an administrator silenced for. Telling is best
// effort: the silence stands.
func (s *server) tellSilenced(ctx context.Context, prefix string, x, was *silence, by string) {
	if x.Scope == scopeGlobal || x.Scope == scopeUser && x.Owner == by {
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
	to = slices.DeleteFunc(to, func(r recipient) bool { return r.User == by })
	if len(to) == 0 && len(groups) == 0 {
		return
	}
	who := refName(by)
	if p, err := s.people.get(ctx, by); err == nil && p.Name != "" {
		who = named(p.Name, by)
	}
	whom := "you"
	if x.Scope == scopeGroup {
		whom = refName(x.Owner)
		if len(groups) == 1 && groups[0].Name != "" {
			whom = named(groups[0].Name, x.Owner)
		}
	}
	var what []string
	for _, m := range x.Matchers {
		what = append(what, m.Name+" "+m.Op+" "+m.Value)
	}
	when, times := "Until {ends}: ", map[string]time.Time{"ends": x.Ends}
	if x.Starts.After(s.now()) {
		when, times["starts"] = "From {starts} until {ends}: ", x.Starts
	}
	t := topicSilenceMade
	t.Plugin = s.name
	// A change's notice takes the place of the one about it before.
	title, key := who+" silenced notifications for "+whom, x.ID
	if was != nil {
		title, key = who+" changed the silence for "+whom, was.ID
	}
	n := sent{note: note{Plugin: s.name, Topic: t.ID, Title: title,
		Body: when + strings.Join(what, ", ") + ".\nWhy: " + x.Comment, Timestamps: times,
		Link: prefix + "/silences/", Severity: "info", Key: "silence-" + key, Labels: map[string]string{"silence": x.ID}, At: s.now().UTC()},
		ID: newID(), Topic: t, Groups: groups}
	if _, err := s.route(ctx, to, n, cfg); err != nil {
		slog.WarnContext(ctx, "cannot tell about a silence", "silence", x.ID, "err", err)
	}
}

// named is ref's display name, with its namespace outside the default one,
// where another may have the same name.
func named(name, ref string) string {
	if short := refName(ref); strings.Contains(short, "/") {
		return name + " (" + short + ")"
	}
	return name
}

// refName is a ref's name without its kind and the default namespace.
func refName(ref string) string {
	_, rest, _ := strings.Cut(ref, ":")
	return strings.TrimPrefix(rest, "default/")
}
