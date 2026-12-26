package main

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	specaudit "kigumi.sadman.xyz/kigumi/spec/audit"
)

// retention is how long the store keeps events: the first rule an event
// matches says how many days, else days.
type retention struct {
	days  int
	rules []retentionRule
}

// retentionRule keeps the events it matches for Days. Each of its lists
// that is set must match: a type (exact, or a prefix ending in *), a class
// or a severity.
type retentionRule struct {
	Types      []string `json:"types,omitempty"`
	Classes    []string `json:"classes,omitempty"`
	Severities []string `json:"severities,omitempty"`
	Days       int      `json:"days"`
}

const (
	maxRetentionDays  = 3650
	maxRetentionRules = 50
)

// typePattern is a type, or a prefix of types ending in *, as a rule or a
// hold names them.
var typePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,127}\*?$|^\*$`)

func (r retentionRule) check() error {
	if len(r.Types)+len(r.Classes)+len(r.Severities) == 0 {
		return errors.New("a rule needs types, classes or severities")
	}
	if r.Days < 1 || r.Days > maxRetentionDays {
		return fmt.Errorf("days is 1 to %d, got %d", maxRetentionDays, r.Days)
	}
	for _, t := range r.Types {
		if !typePattern.MatchString(t) {
			return fmt.Errorf("type %q: an event type, or a prefix of types ending in *", t)
		}
	}
	for _, c := range r.Classes {
		if !slices.Contains(specaudit.Classes, c) {
			return fmt.Errorf("class %q: one of %s", c, strings.Join(specaudit.Classes, ", "))
		}
	}
	for _, v := range r.Severities {
		if !slices.Contains(severities, v) {
			return fmt.Errorf("severity %q: one of %s", v, strings.Join(severities, ", "))
		}
	}
	return nil
}

// matches says whether the rule covers an event of this type, class and
// severity; past() says the same in SQL.
func (r retentionRule) matches(typ, class, severity string) bool {
	if len(r.Types) > 0 && !slices.ContainsFunc(r.Types, func(p string) bool { ok, _ := path.Match(p, typ); return ok }) {
		return false
	}
	if len(r.Classes) > 0 && !slices.Contains(r.Classes, class) {
		return false
	}
	return len(r.Severities) == 0 || slices.Contains(r.Severities, severity)
}

// daysFor is how many days an event of this type, class and severity is
// kept.
func (r retention) daysFor(typ, class, severity string) int {
	for _, rule := range r.rules {
		if rule.matches(typ, class, severity) {
			return rule.Days
		}
	}
	return r.days
}

// past is SQL true for an event (e) past its retention at now, with its
// arguments. The times are written out: PostgreSQL takes a parameter in a
// CASE for text.
func (r retention) past(now time.Time) (string, []any) {
	before := func(days int) string { return strconv.FormatInt(now.UnixNano()-int64(days)*int64(24*time.Hour), 10) }
	if len(r.rules) == 0 {
		return "e.time < " + before(r.days), nil
	}
	var b strings.Builder
	var args []any
	b.WriteString("e.time < CASE")
	in := func(col string, vs []string) string {
		args = append(args, anys(vs)...)
		return col + " IN (" + strings.TrimSuffix(strings.Repeat("?, ", len(vs)), ", ") + ")"
	}
	for _, rule := range r.rules {
		var conds []string
		if len(rule.Types) > 0 {
			var or []string
			for _, t := range rule.Types {
				or = append(or, `e.type LIKE ? ESCAPE '\'`)
				args = append(args, typeLike(t))
			}
			conds = append(conds, "("+strings.Join(or, " OR ")+")")
		}
		if len(rule.Classes) > 0 {
			conds = append(conds, in("e.class", rule.Classes))
		}
		if len(rule.Severities) > 0 {
			conds = append(conds, in("e.severity", rule.Severities))
		}
		b.WriteString(" WHEN " + strings.Join(conds, " AND ") + " THEN " + before(rule.Days))
	}
	b.WriteString(" ELSE " + before(r.days) + " END")
	return b.String(), args
}

func anys(vs []string) []any {
	out := make([]any, len(vs))
	for i, v := range vs {
		out[i] = v
	}
	return out
}
