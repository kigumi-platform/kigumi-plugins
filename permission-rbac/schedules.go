package main

import (
	"fmt"
	"time"

	"kigumi.sadman.xyz/kigumi/spec/schedule"
)

// scheduleFeed is the catalog's Schedules, which activeDuring reads.
var scheduleFeed = &feed{
	kind: "schedule", title: "Schedule", fn: activeDuringFn,
	unavailable: "activeDuring is an error, so deny rules that call it deny and allow rules that call it grant nothing",
	parse:       func(spec map[string]any) (any, error) { return schedule.Parse(spec) },
}

func (ps *PolicySet) now() time.Time {
	if ps != nil && ps.clock != nil {
		return ps.clock()
	}
	return time.Now()
}

// activeDuring says whether the Schedule s names is active at t. s is a ref
// as ref() reads it, with kind schedule by default. A Schedule the catalog
// does not have, or one whose spec cannot be read, is an error: a deny rule
// that asks then denies, a rule that grants grants nothing.
func (ps *PolicySet) activeDuring(s string, t time.Time) (bool, error) {
	v, err := ps.lookup(scheduleFeed, s)
	if err != nil {
		return false, fmt.Errorf("activeDuring(%q): %w", s, err)
	}
	return v.(*schedule.Schedule).Active(t), nil
}
