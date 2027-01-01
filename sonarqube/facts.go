package main

import (
	"context"
	"errors"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/facts"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/findings"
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
		var t *target
		if en := s.index.get(ref); en != nil {
			t = en.target
		} else {
			var err error
			if t, _, _, err = s.resolve(ctx, st, ref); err != nil {
				return nil, err
			}
		}
		if t == nil {
			continue
		}
		h := t.look()
		if h.data == nil {
			if h.tried && !h.missing {
				out.Failures = append(out.Failures, facts.Failure{Entity: ref, Message: t.server.title + " can't be read right now."})
			} else if !h.tried {
				s.index.wait(ref, t)
			}
			continue
		}
		p := h.data
		var analyzed, passed any
		if !p.AnalyzedAt.IsZero() {
			analyzed = p.AnalyzedAt
		}
		if p.Gate != nil {
			passed = p.Gate.Passed
		}
		link := t.server.projectURL(t.key)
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
			e.Facts = append(e.Facts, facts.Value{Name: "quality." + f.name, Value: f.value, ObservedAt: h.at, URL: link})
		}
		out.Items = append(out.Items, e)
	}
	return out, nil
}

// wait notes that ref was asked about before its project was read, so who
// asked is told once it is.
func (x *index) wait(ref string, t *target) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.pending[ref] = t.server.id + "/" + t.key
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
	s.asked.Store(true)
	for _, ref := range refs {
		t, why, ok, err := s.resolve(ctx, st, ref)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		fail := func(r findings.Reason, message string) {
			out.Failures = append(out.Failures, findings.Failure{Entity: ref, Reason: r, Message: message})
		}
		if t == nil {
			fail(findings.NotScanned, why)
			continue
		}
		h := t.look()
		switch p := h.data; {
		case h.missing:
			fail(findings.NotScanned, t.notFound())
		case p == nil && !h.tried:
			s.index.wait(ref, t)
			fail(findings.Pending, "Its project in "+t.server.title+" is being read.")
		case p == nil && (statusOf(h.err) == 401 || statusOf(h.err) == 403):
			s.index.wait(ref, t)
			fail(findings.Refused, "kigumi doesn't have access to "+t.server.title+".")
		case p == nil:
			s.index.wait(ref, t)
			fail(findings.Unavailable, t.server.title+" can't be read right now.")
		case p.AnalyzedAt.IsZero():
			fail(findings.NotScanned, "Its project in "+t.server.title+" was never analyzed.")
		case p.Indexing:
			s.index.wait(ref, t)
			fail(findings.Pending, t.server.title+" is still preparing its list of problems.")
		default:
			out.Items = append(out.Items, findings.Item{Entity: ref, Findings: p.Findings, Truncated: p.More, Scans: []findings.Scan{{
				ID: scanID, Tool: "SonarQube", Kinds: []findings.Kind{findings.Code, findings.Secret, findings.Configuration},
				ObservedAt: p.AnalyzedAt.Truncate(time.Second), Version: p.Version, URL: t.server.projectURL(t.key)}}})
		}
	}
	return out, nil
}
