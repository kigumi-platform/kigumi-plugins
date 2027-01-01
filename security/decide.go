package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/audit"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
)

// The replica that works finds what the RiskAcceptances are for, records in
// the audit trail what changed, and keeps them for the others.

const (
	acceptancesTTL = 5 * time.Minute
	maxAudited     = 100 // entities an audit event names
)

// acceptances are the company's, as the catalog has them.
type acceptances struct{ ents []*entity }

// acceptedFrom is what they were last worked out from.
type acceptedFrom struct {
	list   *acceptances
	config *config
	today  day
}

func (s *server) fetchAcceptances(ctx context.Context) (*acceptances, bool, error) {
	out := &acceptances{}
	complete, err := s.catalog.List(ctx, catalog.Query{Kind: acceptanceKind}, "", func(b json.RawMessage) {
		e, err := readEntity(b)
		if err != nil {
			slog.Warn("ignoring an entity that can't be read", "kind", acceptanceKind, "err", err)
			return
		}
		out.ents = append(out.ents, e)
	})
	if err != nil {
		return nil, false, err
	}
	return out, complete, nil
}

func groupsOf(o *catalog.Outline) map[string][]string {
	out := map[string][]string{}
	for _, g := range o.Items {
		out[strings.ToLower(g.Ref)] = g.Ancestors
	}
	return out
}

// accept brings the RiskAcceptances up to date. Until the catalog has listed
// all of them, those that were applied last stay, and no new one is.
func (e *engine) accept(ctx context.Context, now time.Time) error {
	s := e.s
	if e.accepted == nil {
		all, err := s.acceptances(ctx)
		if err != nil {
			return err
		}
		e.accepted = all
	}
	list, complete := s.accepts.Load(ctx)
	if !complete || !e.what.Complete {
		return errors.New("the catalog has not listed every RiskAcceptance yet")
	}
	from := acceptedFrom{list, s.config(), dayOf(now)}
	if from == e.seen {
		return nil
	}
	who := &belongs{selects: s.selects, owners: func(_ context.Context, ref string) ([]string, bool, error) {
		if r := e.what.Repositories[ref]; r != nil {
			return r.Owners, true, nil
		}
		t := e.what.Targets[ref]
		if t == nil {
			return nil, false, nil
		}
		if p := e.what.Targets[t.Parent]; len(t.Owners) == 0 && p != nil {
			return p.Owners, true, nil
		}
		return t.Owners, true, nil
	}}
	if len(list.ents) > 0 {
		groups, err := s.catalog.Outline(ctx, "", e.groups, "group")
		if err != nil {
			return fmt.Errorf("the groups can't be read: %w", err)
		}
		if !groups.Complete {
			return errors.New("the catalog has not listed every Group yet")
		}
		e.groups, who.groups = groups, groupsOf(groups)
	}
	next, why := map[string]*acceptance{}, map[string]string{}
	for _, ent := range list.ents {
		a, fs := readAcceptance(ent, from.config, from.today)
		switch {
		case a == nil || stopped(fs):
			why[ent.ref()] = "invalid"
			continue
		case a.over(from.today):
			why[ent.ref()] = "expired"
			continue
		}
		if _, err := who.resolve(ctx, a); err != nil {
			return err
		}
		if was := e.accepted[a.Ref]; was != nil && was.terms() == a.terms() {
			a.Since = was.Since
		}
		next[a.Ref] = a
	}
	c := &change{accepted: map[string]*acceptance{}}
	var evs []audit.Event
	for _, ref := range slices.Sorted(maps.Keys(next)) {
		was, a := e.accepted[ref], next[ref]
		if was == nil {
			evs = append(evs, s.auditOf(typeAccepted, a, ""))
		} else if x, y := mustJSON(was), mustJSON(a); x != y {
			evs = append(evs, s.auditOf(typeChanged, a, ""))
		} else {
			continue
		}
		c.accepted[ref] = a
	}
	for _, ref := range slices.Sorted(maps.Keys(e.accepted)) {
		if next[ref] == nil {
			evs = append(evs, s.auditOf(typeEnded, e.accepted[ref], cmp.Or(why[ref], "removed")))
			c.accepted[ref] = nil
		}
	}
	if len(evs) > 0 {
		// Nothing is accepted without a trace.
		if err := s.audit.Record(ctx, nil, evs...); err != nil {
			return fmt.Errorf("a RiskAcceptance can't be recorded in the audit log: %w", err)
		}
		if err := s.save(ctx, c); err != nil {
			return err
		}
	}
	for ref := range c.accepted {
		for _, a := range []*acceptance{e.accepted[ref], next[ref]} {
			if a == nil {
				continue
			}
			for _, of := range a.Entities {
				if t := e.what.Targets[of]; t != nil {
					of = cmp.Or(t.Parent, of)
				}
				e.families[of] = true
			}
		}
	}
	e.accepted, e.seen = next, from
	return nil
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

const (
	typeAccepted = "accepted"
	typeChanged  = "changed"
	typeEnded    = "ended"
)

func (s *server) auditType(what string) string { return s.name + ".risk." + what }

func (s *server) auditOf(what string, a *acceptance, why string) audit.Event {
	kind, rest, _ := strings.Cut(a.Ref, ":")
	ns, name, _ := strings.Cut(rest, "/")
	data := map[string]any{"problem": a.Spec.Problem, "decision": a.Spec.Decision, "owner": a.Spec.Owner,
		"entities": a.Entities[:min(len(a.Entities), maxAudited)], "total": len(a.Entities)}
	for k, v := range map[string]string{"until": a.Until.String(), "link": a.Spec.Link, "why": why} {
		if v != "" {
			data[k] = v
		}
	}
	return audit.Event{Type: s.auditType(what), Outcome: audit.Success, Data: data,
		Resource: &audit.Resource{Type: "catalog-entity", Kind: kind, Namespace: ns, Name: name}}
}
