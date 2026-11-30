package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
)

// What the hub observes about the entities it routes by shows on their
// pages (entity-status.v1): each NotificationPolicy's Ready (whether it
// routes as written) and Muting (whether it holds anything back now), and
// each Schedule's Active (whether it is on now). Schedules turn on and off
// by the clock, so they are read again when the next one does, at the
// latest every statusEvery, as well as at each change the catalog tells
// of.

const (
	statusEvery      = time.Minute
	statusRetry      = 5 * time.Second // after a failure, doubling up to statusEvery
	maxStatusMessage = 500
)

// reconcileStatus reports at each kick and every statusEvery until ctx
// ends; after a failure, such as while the catalog starts, sooner.
func (s *server) reconcileStatus(ctx context.Context, kick <-chan struct{}) {
	retry := statusRetry
	for {
		wait := statusEvery
		if at, ok := s.nextScheduleChange(ctx); ok {
			wait = min(wait, at.Sub(s.clock()))
		}
		if err := s.reportStatus(ctx); err != nil && ctx.Err() == nil {
			if !errors.Is(err, errIncomplete) {
				slog.Warn("cannot report the status of notification policies; trying again", "err", err, "in", retry)
			}
			wait, retry = min(wait, retry), min(retry*2, statusEvery)
		} else {
			retry = statusRetry
		}
		select {
		case <-ctx.Done():
			return
		case <-kick:
		case <-time.After(wait):
		}
	}
}

// errIncomplete is a report made while the catalog has not read every
// source: some entities may not be reported yet.
var errIncomplete = errors.New("the catalog has not read every source yet")

// reportStatus reports every policy and schedule the catalog has now.
func (s *server) reportStatus(ctx context.Context) error {
	if s.status == nil || s.config() == nil {
		return nil
	}
	now := s.clock()
	scheds, complete := s.schedules.Load(ctx)
	if complete {
		for ref, e := range scheds {
			if e.err != nil {
				s.status.Remove(ref, "Active")
				continue
			}
			c := catalog.Condition{Type: "Active", Status: "False", Reason: "OutOfWindow", Message: "Not on now", Severity: catalog.SeverityInfo}
			if e.s.Active(now) {
				c = catalog.Condition{Type: "Active", Status: "True", Reason: "InWindow", Message: "On now"}
			}
			s.status.Report(ref, c)
		}
	}
	chs := s.channels.all(ctx)
	_, email := byAddress(chs, "email")
	sched := s.schedules.lookup(ctx)
	listed, err := s.catalog.List(ctx, catalog.Query{Kind: policyKind}, "", func(b json.RawMessage) {
		var e policyEntity
		if json.Unmarshal(b, &e) != nil {
			return
		}
		ref := policyKind + ":" + e.Metadata.Namespace + "/" + e.Metadata.Name
		p, err := readPolicy(&e)
		if err != nil {
			s.status.Remove(ref, "Muting")
			s.status.Report(ref, catalog.Condition{Type: catalog.ConditionReady, Status: "False", Reason: "Invalid",
				Message: clip(err.Error()+"; the group has the defaults until it is fixed", maxStatusMessage)})
			return
		}
		s.status.Report(ref, policyReady(s.validatePolicy(ctx, p, chs, email, false), p.Group), policyMuting(p, now, sched))
	})
	switch {
	case errors.Is(err, catalog.ErrNoCatalog):
		return nil
	case err == nil && (!complete || !listed || !s.channels.settled()):
		// A channel still starting may make a policy's route look broken.
		return errIncomplete
	}
	return err
}

// nextScheduleChange is when the next of the catalog's schedules turns on
// or off, within statusEvery, if any does.
func (s *server) nextScheduleChange(ctx context.Context) (time.Time, bool) {
	scheds, _ := s.schedules.Load(ctx)
	now := s.clock()
	var next time.Time
	for _, e := range scheds {
		if e.s == nil {
			continue
		}
		for _, sp := range e.s.Spans(now, now.Add(statusEvery)) {
			// The range cuts spans: a start at now or an end at its end is
			// not a change.
			for _, t := range []time.Time{sp.Start, sp.End} {
				if t.After(now) && t.Before(now.Add(statusEvery)) && (next.IsZero() || t.Before(next)) {
					next = t
				}
			}
		}
	}
	return next, !next.IsZero()
}

// policyReady is a policy's Ready condition from its problems.
func policyReady(ps []validationProblem, group string) catalog.Condition {
	if len(ps) == 0 {
		return catalog.Condition{Type: catalog.ConditionReady, Status: "True", Reason: "InEffect", Message: "Routes what " + group + " is sent"}
	}
	reason, severity := "ScheduleProblem", catalog.SeverityWarning // it still routes, at any time
	switch f := ps[0].Field; {
	case f == "spec.group":
		reason, severity = "Ignored", catalog.SeverityError
	case strings.HasPrefix(f, "spec.routes[") && strings.HasSuffix(f, "].to"):
		reason, severity = "RouteBroken", catalog.SeverityError
	}
	msg := ps[0].Message
	if ps[0].Field != "" {
		msg = ps[0].Field + ": " + msg
	}
	if len(ps) > 1 {
		msg += fmt.Sprintf(" (and %d more problems)", len(ps)-1)
	}
	return catalog.Condition{Type: catalog.ConditionReady, Status: "False", Reason: reason, Message: clip(msg, maxStatusMessage), Severity: severity}
}

// policyMuting is whether p holds anything back at now by its schedules.
func policyMuting(p *policy, now time.Time, sched schedules) catalog.Condition {
	var muting []string
	unknown := false
	for i := range p.Mute {
		switch p.Mute[i].nowAt(now, sched) {
		case muteMuting:
			muting = append(muting, fmt.Sprintf("mute[%d] (during %s)", i, strings.Join(names(p.Mute[i].During), ", ")))
		case nowUnknown:
			unknown = true
		}
	}
	for i := range p.Routes {
		switch p.Routes[i].nowAt(now, sched) {
		case routeMuted:
			muting = append(muting, fmt.Sprintf("the route to %s (muted during %s)", p.Routes[i].To, strings.Join(names(p.Routes[i].MutedDuring), ", ")))
		case nowUnknown:
			unknown = true
		}
	}
	switch {
	case len(muting) > 0:
		return catalog.Condition{Type: "Muting", Status: "True", Reason: "WindowOpen", Message: clip("Holding back now: "+strings.Join(muting, "; "), maxStatusMessage)}
	case unknown:
		return catalog.Condition{Type: "Muting", Status: "Unknown", Reason: "SchedulesUnknown", Message: "The catalog has not read every source yet, so some schedules are not known"}
	}
	return catalog.Condition{Type: "Muting", Status: "False", Reason: "Idle", Message: "Nothing is held back now", Severity: catalog.SeverityInfo}
}

// names are schedule refs as people write them: their names.
func names(refs []string) []string {
	out := make([]string, len(refs))
	for i, r := range refs {
		out[i] = r[strings.LastIndex(r, "/")+1:]
	}
	return out
}
