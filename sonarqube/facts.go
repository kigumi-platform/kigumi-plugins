package main

import (
	"context"
	"errors"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/facts"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/findings"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/toolprojects"
)

// fact-source.v1: how good an entity's code is, for scorecards. The names
// say nothing of SonarQube, so that another tool can give the same.

var factKinds = []string{"component", "api", "resource", "system", "repository"}

func offeredFacts() []facts.Fact {
	fact := func(name, title, description string, typ facts.Type, unit string) facts.Fact {
		return facts.Fact{Name: "quality." + name, Title: title, Description: description, Type: typ, Unit: unit, Kinds: factKinds, MaxAge: staleAfter}
	}
	return []facts.Fact{
		fact("gatePassed", "Quality gate passed", "Whether its code passes the quality gate. None without a gate or an analysis.", facts.Boolean, ""),
		fact("coverage", "Test coverage", "How much of its code the tests run, in percent. None when it isn't measured.", facts.Number, "percent"),
		fact("newCoverage", "Test coverage of new code", "How much of its new code the tests run, in percent. None without new code to cover.", facts.Number, "percent"),
		fact("duplication", "Duplicated code", "How much of its code is there more than once, in percent.", facts.Number, "percent"),
		fact("reliabilityRating", "Reliability rating", "A to E, where A is best: how bad its worst bug is.", facts.String, ""),
		fact("maintainabilityRating", "Maintainability rating", "A to E, where A is best: how much work its maintainability problems are, for its size.", facts.String, ""),
		fact("analyzedAt", "Last analysis", "When its code was last analyzed. None when it never was.", facts.Time, ""),
	}
}

// letter is a rating as people know it, from 1 to 5.
func letter(v *float64) any {
	if v == nil || *v < 1 || *v > 5 {
		return nil
	}
	return string("ABCDE"[int(*v)-1])
}

func orNil(v *float64) any {
	if v == nil {
		return nil
	}
	return *v
}

func (s *server) readFacts(ctx context.Context, q facts.Query) (*facts.Answer, error) {
	st := s.settings.Load()
	if st == nil {
		return nil, errors.New("not configured yet")
	}
	out := &facts.Answer{}
	if !st.quality {
		return out, nil
	}
	for _, ref := range q.Entities {
		t, err := s.projects.Known(ctx, ref)
		if err != nil {
			return nil, err
		}
		if t == nil {
			continue
		}
		h := s.projects.Look(t)
		if h.Data == nil {
			if h.Tried && !h.Missing {
				out.Failures = append(out.Failures, facts.Failure{Entity: ref, Message: "Couldn't reach " + t.Title + "."})
			} else if !h.Tried {
				s.projects.Tell(ref, t)
			}
			continue
		}
		p := h.Data
		var analyzed, passed any
		if !p.AnalyzedAt.IsZero() {
			analyzed = p.AnalyzedAt
		}
		if p.Gate != nil {
			passed = p.Gate.Passed
		}
		link := s.link(t)
		e := facts.EntityFacts{Entity: ref}
		for _, f := range []struct {
			name  string
			value any
		}{
			{"gatePassed", passed},
			{"coverage", orNil(p.number("coverage"))},
			{"newCoverage", orNil(p.number("new_coverage"))},
			{"duplication", orNil(p.number("duplicated_lines_density"))},
			{"reliabilityRating", letter(p.either("software_quality_reliability_rating", "reliability_rating"))},
			{"maintainabilityRating", letter(p.either("software_quality_maintainability_rating", "sqale_rating"))},
			{"analyzedAt", analyzed},
		} {
			e.Facts = append(e.Facts, facts.Value{Name: "quality." + f.name, Value: f.value, ObservedAt: h.At, URL: link})
		}
		out.Items = append(out.Items, e)
	}
	return out, nil
}

// readFindings answers security-source.v1. An entity that no rule selects is
// in neither list.
func (s *server) readFindings(ctx context.Context, refs []string) (*findings.Answer, error) {
	st := s.settings.Load()
	if st == nil {
		return nil, errors.New("not configured yet")
	}
	out := &findings.Answer{}
	if !st.findings {
		return out, nil
	}
	for _, ref := range refs {
		found, err := s.projects.Resolve(ctx, ref)
		if err != nil {
			return nil, err
		}
		if !found.Selected {
			continue
		}
		fail := func(r findings.Reason, message string) {
			out.Failures = append(out.Failures, findings.Failure{Entity: ref, Reason: r, Message: message})
		}
		t := found.Target
		if t == nil {
			fail(findings.NotScanned, found.Why)
			continue
		}
		h := s.projects.Look(t)
		switch p := h.Data; {
		case h.Missing:
			fail(findings.NotScanned, t.NotFound())
		case p == nil && !h.Tried:
			s.projects.Tell(ref, t)
			fail(findings.Pending, "Its project in "+t.Title+" is being read.")
		case p == nil && (toolprojects.Status(h.Err) == 401 || toolprojects.Status(h.Err) == 403):
			s.projects.Tell(ref, t)
			fail(findings.Refused, "kigumi doesn't have access to "+t.Title+".")
		case p == nil:
			s.projects.Tell(ref, t)
			fail(findings.Unavailable, "Couldn't reach "+t.Title+".")
		case p.AnalyzedAt.IsZero():
			fail(findings.NotScanned, "Its project in "+t.Title+" was never analyzed.")
		case p.Indexing:
			s.projects.Tell(ref, t)
			fail(findings.Pending, t.Title+" is still preparing its list of problems.")
		default:
			out.Items = append(out.Items, findings.Item{Entity: ref, Findings: p.Findings, Truncated: p.More, Scans: []findings.Scan{{
				ID: scanID, Tool: "SonarQube", Kinds: []findings.Kind{findings.Code, findings.Secret, findings.Configuration},
				ObservedAt: p.AnalyzedAt.Truncate(time.Second), Version: p.Version, URL: s.link(t)}}})
		}
	}
	return out, nil
}
