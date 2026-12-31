package main

import (
	"context"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/facts"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/running"
)

// fact-source.v1: how a service stands, for scorecards.

const factPrefix = "security."

func offeredFacts() []facts.Fact {
	// Each is worked out at least once a day.
	const age = 48 * time.Hour
	fact := func(name, title, description string, typ facts.Type, unit string) facts.Fact {
		return facts.Fact{Name: factPrefix + name, Title: title, Description: description, Type: typ, Unit: unit, Kinds: running.Kinds, MaxAge: age}
	}
	return []facts.Fact{
		fact("scanned", "Scanned", "Whether all the images it runs were scanned for vulnerabilities lately.", facts.Boolean, ""),
		fact("oldestScanAt", "Oldest scan", "When the image that was scanned longest ago was scanned.", facts.Time, ""),
		fact("fixNow", "Problems to fix now", "Security problems that are known to be attacked, and secrets in its code.", facts.Number, "problems"),
		fact("fixSoon", "Problems to fix soon", "Security problems in production that are critical or likely to be attacked.", facts.Number, "problems"),
		fact("late", "Late problems", "Security problems that should have been fixed by now.", facts.Number, "problems"),
		fact("mostDaysLate", "Days late", "For how many days the longest overdue security problem is late. 0 when none is.", facts.Number, "days"),
		fact("critical", "Critical problems", "Security problems a tool rates critical.", facts.Number, "problems"),
		fact("high", "High problems", "Security problems a tool rates high, and none critical.", facts.Number, "problems"),
		fact("accepted", "Accepted problems", "Security problems that need no fix, as somebody decided: the risk is accepted, they can't be used here, or the tool is wrong.", facts.Number, "problems"),
		fact("secrets", "Secrets in code", "Passwords, keys and tokens found in its files.", facts.Number, "secrets"),
	}
}

// readFacts answers what is known. With a part of it not scanned, a number
// is told only when it is above 0: that much is certain anyway.
func (s *server) readFacts(ctx context.Context, q facts.Query) (*facts.Answer, error) {
	s.recMu.Lock()
	defer s.recMu.Unlock()
	if err := s.follow(ctx); err != nil {
		return nil, err
	}
	today := dayOf(s.now())
	out := &facts.Answer{}
	for _, ref := range q.Entities {
		k := s.records.entities[ref]
		if k == nil || k.standing == nil {
			continue
		}
		st := k.standing
		vs := []facts.Value{{Name: factPrefix + "scanned", Value: st.Scanned, ObservedAt: st.At}}
		if !st.Oldest.IsZero() {
			vs = append(vs, facts.Value{Name: factPrefix + "oldestScanAt", Value: st.Oldest, ObservedAt: st.At})
		}
		late, most := st.late(today)
		for _, f := range []struct {
			name string
			n    int
		}{{"fixNow", st.FixNow}, {"fixSoon", st.FixSoon}, {"late", late}, {"mostDaysLate", most}, {"critical", st.Critical}, {"high", st.High}, {"accepted", st.Accepted + st.InTools}, {"secrets", st.Secrets}} {
			known := st.Scanned
			if f.name == "secrets" {
				known = st.Searched
			}
			if known || f.n > 0 {
				vs = append(vs, facts.Value{Name: factPrefix + f.name, Value: float64(f.n), ObservedAt: st.At})
			}
		}
		out.Items = append(out.Items, facts.EntityFacts{Entity: ref, Facts: vs})
	}
	return out, nil
}
