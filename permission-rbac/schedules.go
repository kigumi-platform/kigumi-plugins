package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"kigumi.sadman.xyz/kigumi/spec/schedule"
)

// schedulesSource is the problem source for the catalog's Schedules.
const schedulesSource = "catalog:schedules"

// scheduleSet is the catalog's Schedules by ref, read for activeDuring. A
// Schedule whose spec cannot be read is there with its error.
type scheduleSet map[string]scheduleEntry

type scheduleEntry struct {
	s   *schedule.Schedule
	err error
}

// scheduleRef is a Schedule a condition names as a literal, with where.
type scheduleRef struct {
	ref   string
	where Problem
}

// schedules lists every Schedule of the catalog, in all namespaces. key
// changes when any of them does, and complete says the catalog had read
// every source.
func (c *coreClient) schedules(ctx context.Context) (set scheduleSet, key string, complete bool, err error) {
	es, complete, probs, err := c.list(ctx, "schedule", nil)
	if errors.Is(err, errNoCatalogProvider) {
		return nil, "", false, errors.New("no catalog.v1 provider")
	}
	if err != nil {
		return nil, "", false, err
	}
	if len(probs) > 0 {
		return nil, "", false, fmt.Errorf("%s: %s", probs[0].Source, probs[0].Message)
	}
	set = scheduleSet{}
	specs := map[string]json.RawMessage{}
	for _, e := range es {
		m, _ := e.Spec.(map[string]any)
		s, err := schedule.Parse(m)
		set[e.ref()] = scheduleEntry{s, err}
		specs[e.ref()], _ = json.Marshal(e.Spec)
	}
	refs := make([]string, 0, len(specs))
	for r := range specs {
		refs = append(refs, r)
	}
	sort.Strings(refs)
	h := sha256.New()
	for _, r := range refs {
		fmt.Fprintf(h, "%s\x00%s\n", r, specs[r])
	}
	return set, hex.EncodeToString(h.Sum(nil)), complete, nil
}

// needsSchedules reports whether a condition calls activeDuring.
func (ps *PolicySet) needsSchedules() bool { return ps != nil && ps.usesSchedules }

// useSchedules gives the set the catalog's Schedules, before it is
// published, and returns a problem for each Schedule a condition names that
// is not there or cannot be used. set is nil when they are unavailable.
func (ps *PolicySet) useSchedules(set scheduleSet) []Problem {
	ps.schedules = set
	if set == nil {
		return nil
	}
	var probs []Problem
	for _, r := range ps.scheduleRefs {
		if _, err := ps.activeDuring(r.ref, time.Time{}); err != nil {
			p := r.where
			p.Message += ": " + err.Error()
			probs = append(probs, p)
		}
	}
	return probs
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
	r := NormalizeRef(s, "schedule")
	kind, _, _, ok := parseRef(r)
	switch {
	case !ok:
		return false, fmt.Errorf("activeDuring(%q): not a Schedule ref", s)
	case kind != "schedule":
		return false, fmt.Errorf("activeDuring(%q): %s is not a Schedule", s, r)
	case ps == nil || ps.schedules == nil:
		return false, fmt.Errorf("activeDuring(%q): the catalog's Schedules are unavailable", s)
	}
	e, ok := ps.schedules[r]
	switch {
	case !ok:
		return false, fmt.Errorf("activeDuring(%q): the catalog has no %s", s, r)
	case e.err != nil:
		return false, fmt.Errorf("activeDuring(%q): %s cannot be read: %v", s, r, e.err)
	}
	return e.s.Active(t), nil
}
