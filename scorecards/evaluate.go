package main

import "slices"

// status is what became of a check on an entity.
type status string

const (
	passed        status = "pass"
	failed        status = "fail"
	notKnown      status = "unknown"
	exempted      status = "exempt"
	notApplicable status = "notApplicable"
	upcoming      status = "upcoming" // it starts to count later
)

// checkResult is one check's.
type checkResult struct {
	check  *check
	status status
	why    string // when unknown
}

// state is what is known of an entity's level.
type state string

const (
	rated         state = "rated" // at a level, or below the first
	notEnoughData state = "notEnoughData"
	noneApply     state = "notApplicable" // no check is for the entity
)

// result is an entity's on a scorecard.
type result struct {
	state  state
	level  int // the index of its level, -1 below the first
	score  int // 0 to 100, -1 while nothing is known
	checks []checkResult
}

// evaluate measures e, with what is known of its facts. exempt are the ids
// of the checks it is exempt from.
//
// A level is reached when every check that names it or a level below passes
// or is exempt; with the method score, the score must reach its minScore
// too. An unknown check of a level keeps an entity below it, as nothing
// shows that it belongs there, but counts neither way in the score.
func (c *card) evaluate(e map[string]any, known map[string]factValue, exempt []string, w *world) *result {
	r := &result{state: rated, level: -1, score: -1}
	blocked := len(c.scale.levels) // the lowest level that a check keeps it from
	var pass, sure, all int        // weights: that pass, that are known, that apply
	today := day(w.now)
	for _, k := range c.checks {
		st, why := k.status(e, known, w)
		if (st == failed || st == notKnown) && slices.Contains(exempt, k.id) {
			st, why = exempted, ""
		}
		if st != notApplicable && k.startsOn.After(today) {
			st, why = upcoming, ""
		}
		r.checks = append(r.checks, checkResult{k, st, why})
		switch st {
		case notApplicable, upcoming:
			continue
		case passed, exempted:
			pass, sure = pass+k.weight, sure+k.weight
		case failed:
			sure += k.weight
		}
		all += k.weight
		if (st == failed || st == notKnown) && k.level >= 0 {
			blocked = min(blocked, k.level)
		}
	}
	if all == 0 {
		r.state = noneApply
		return r
	}
	if sure > 0 {
		r.score = pass * 100 / sure // rounded down, so 89.9 is no 90
	}
	if c.method == byChecks {
		r.level = blocked - 1
		return r
	}
	if sure*100 < all*c.minKnown {
		r.state = notEnoughData
		return r
	}
	for i, l := range c.scale.levels[:blocked] {
		if r.score >= *l.MinScore {
			r.level = i
		}
	}
	return r
}

func (k *check) status(e map[string]any, known map[string]factValue, w *world) (status, string) {
	if k.when != nil {
		switch v, why := k.when.eval(e, known, w); v {
		case no:
			return notApplicable, ""
		case unknown:
			return notKnown, why
		}
	}
	switch v, why := k.pass.eval(e, known, w); v {
	case yes:
		return passed, ""
	case no:
		return failed, ""
	default:
		return notKnown, why
	}
}

// label is what people see as r's level on c.
func (c *card) label(r *result) string {
	switch {
	case r.state == notEnoughData:
		return "Not enough data"
	case r.state == noneApply:
		return "Not applicable"
	case r.level < 0:
		return c.scale.unrated
	}
	return c.scale.levels[r.level].Title
}

// key tells r's level from others by its id, so a new title is no change.
func (c *card) key(r *result) string {
	if r.state != rated || r.level < 0 {
		return string(r.state)
	}
	return "level:" + c.scale.levels[r.level].ID
}
