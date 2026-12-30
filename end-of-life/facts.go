package main

import (
	"context"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/facts"
)

// fact-source.v1: how long what a service runs is supported, for scorecards.

const factPrefix = "endOfLife."

func offeredFacts() []facts.Fact {
	const age = 24 * time.Hour
	number := func(name, title, description string) facts.Fact {
		return facts.Fact{Name: factPrefix + name, Title: title, Description: description, Type: facts.Number, Unit: "days", Kinds: runKinds, MaxAge: age}
	}
	return []facts.Fact{
		{Name: factPrefix + "softwareKnown", Title: "Software known", Description: "Whether it is known what software all of it that runs contains.", Type: facts.Boolean, Kinds: runKinds, MaxAge: age},
		{Name: factPrefix + "ended", Title: "Software out of support", Description: "The software it runs that isn't supported any more, such as PHP 7.4.", Type: facts.Strings, Kinds: runKinds, MaxAge: age},
		number(daysAll, "Support left", "For how many days all of its software is still supported, by the company's dates where it has any. Below 0 once support has ended, none when no end is announced."),
		number(daysOS, "Operating system support left", "The same for its operating systems. None when it has none."),
		number(daysRuntime, "Runtime support left", "The same for its languages and runtimes, such as Java and Node.js. None when it has none."),
		number(daysDatabase, "Database support left", "The same for the databases it runs. None when it runs none."),
		number(daysVendor, "Vendor support left", "For how many days all of its software is still supported by whoever makes it, without the company's own dates."),
	}
}

// readFacts answers what is known. With a part of it unknown, only what is
// certain anyway is told: software out of support is, whatever else runs.
func (s *server) readFacts(ctx context.Context, q facts.Query) (*facts.Answer, error) {
	v, err := s.current(ctx)
	if err != nil {
		return nil, err
	}
	now := s.now()
	out := &facts.Answer{}
	for _, ref := range q.Entities {
		st := v.entities[ref]
		if st == nil {
			continue
		}
		vs := []facts.Value{{Name: factPrefix + "softwareKnown", Value: st.known, ObservedAt: now}}
		f := st.facts
		if f.Known || len(f.Ended) > 0 {
			vs = append(vs, facts.Value{Name: factPrefix + "ended", Value: f.Ended, ObservedAt: now})
		}
		for _, name := range []string{daysAll, daysOS, daysRuntime, daysDatabase, daysVendor} {
			switch d := f.Days[name]; {
			case d != nil && (f.Known || *d < 0):
				vs = append(vs, facts.Value{Name: factPrefix + name, Value: float64(*d), ObservedAt: now})
			case d == nil && f.Known:
				vs = append(vs, facts.Value{Name: factPrefix + name, ObservedAt: now})
			}
		}
		out.Items = append(out.Items, facts.EntityFacts{Entity: ref, Facts: vs})
	}
	return out, nil
}
