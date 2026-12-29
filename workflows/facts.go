package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/core"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/facts"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/workflowruns"
)

// fact-source.v1: how an entity's workflow runs went, for scorecards. The
// plugin reads the runs as itself, through workflow.v1, so any engine gives
// the same facts and policies say what may be read.

const (
	factRun       = "runs.lastStartedAt"
	factSucceeded = "runs.lastSucceededAt"
	factFailed    = "runs.lastFailed"
	// factRuns is how many runs of an engine are looked at for the last
	// that ended.
	factRuns = 10
)

var factKinds = []string{"system", "component", "instance", "resource", "api", "repository", "workflow"}

func offeredFacts() []facts.Fact {
	const age = 6 * time.Hour
	return []facts.Fact{
		{Name: factRun, Title: "Last run", Description: "When a workflow last started for it, of the runs the engines keep.", Type: facts.Time, Kinds: factKinds, MaxAge: age},
		{Name: factSucceeded, Title: "Last successful run", Description: "When a workflow run for it last succeeded, of the runs the engines keep.", Type: facts.Time, Kinds: factKinds, MaxAge: age},
		{Name: factFailed, Title: "Last run failed", Description: "Whether the latest run for it that ended has failed.", Type: facts.Boolean, Kinds: factKinds, MaxAge: age},
	}
}

func (s *server) initFacts() {
	s.facts = &facts.PerEntity{Read: s.readFacts}
	(&facts.Source{Facts: offeredFacts, Read: s.facts.Answer}).Routes(s.mux)
}

// readFacts asks every engine about ref's runs. One that gives no answer
// makes all of them unknown: its run may be the latest.
func (s *server) readFacts(ctx context.Context, ref string) ([]facts.Value, []string, error) {
	engs, err := s.engines(ctx, "")
	if err != nil {
		return nil, nil, err
	}
	if len(engs) == 0 {
		return nil, nil, nil // no engine: not known, rather than none
	}
	kind, rest, _ := strings.Cut(ref, ":")
	ns, name, _ := strings.Cut(rest, "/")
	code, _, err := s.coreCall(ctx, http.MethodGet, "", core.Path("catalog.v1", "", "/entities/"+url.PathEscape(kind)+"/"+url.PathEscape(ns)+"/"+url.PathEscape(name)), nil)
	switch {
	case err != nil:
		return nil, nil, err
	case code == http.StatusNotFound || code == http.StatusForbidden:
		return nil, nil, facts.Failed("The workflows plugin can't read it.")
	case code != http.StatusOK:
		return nil, nil, facts.Away("The catalog isn't responding.")
	}
	last, _, err := s.factRunsOf(ctx, engs, ref, nil, factRuns)
	if err != nil {
		return nil, nil, err
	}
	succeeded := slices.DeleteFunc(slices.Clone(last), func(r map[string]any) bool { return r["status"] != "succeeded" })
	sure := true
	if len(succeeded) == 0 && len(last) > 0 {
		if succeeded, sure, err = s.factRunsOf(ctx, engs, ref, []string{"succeeded"}, 1); err != nil {
			return nil, nil, err
		}
	}
	vs := []facts.Value{{Name: factRun}}
	started := slices.DeleteFunc(slices.Clone(last), func(r map[string]any) bool { return r["startedAt"] == nil })
	if len(started) > 0 {
		vs[0].Value = timeOf(started[0], "startedAt")
	}
	switch {
	case !sure:
	case len(succeeded) > 0:
		vs = append(vs, facts.Value{Name: factSucceeded, Value: timeOf(succeeded[0], "finishedAt", "startedAt")})
	default:
		vs = append(vs, facts.Value{Name: factSucceeded})
	}
	i := slices.IndexFunc(last, func(r map[string]any) bool { return r["status"] == "succeeded" || r["status"] == "failed" })
	switch {
	case i >= 0:
		vs = append(vs, facts.Value{Name: factFailed, Value: last[i]["status"] == "failed"})
	case len(last) == 0:
		vs = append(vs, facts.Value{Name: factFailed}) // no run at all
	}
	return vs, nil, nil
}

// factRunsOf are the newest runs of ref from every engine, newest first. Not
// sure is an engine that has more runs but gave none in statuses, as one
// that does not filter by them.
func (s *server) factRunsOf(ctx context.Context, engs []core.Provider, ref string, statuses []string, limit int) (out []map[string]any, sure bool, err error) {
	sure = true
	pages := s.fanout(ctx, "", engs, ref, statuses, limit, &runsCursor{}, s.engineTimeout)
	for _, p := range pages {
		switch {
		case p.refused:
			return nil, false, facts.Failed("The workflows plugin can't see its runs on " + p.eng.Label() + ".")
		case p.down:
			return nil, false, facts.Away(p.eng.Label() + " isn't responding.")
		case len(p.items) == 0 && p.more:
			sure = false
		}
		out = append(out, p.items...)
	}
	slices.SortStableFunc(out, func(a, b map[string]any) int {
		switch {
		case newer(a, b):
			return -1
		case newer(b, a):
			return 1
		}
		return 0
	})
	return out, sure, nil
}

// timeOf is the first of run r's times keys that it has, or nil.
func timeOf(r map[string]any, keys ...string) any {
	for _, k := range keys {
		if v, ok := r[k].(string); ok {
			if t, err := time.Parse(time.RFC3339, v); err == nil {
				return t
			}
		}
	}
	return nil
}

// runFacts hears of runs that change, so that facts are read again and
// scorecards told, until ctx ends.
func (s *server) runFacts(ctx context.Context) {
	s.events = events.NewPublisher(s.core, s.coreToken)
	go s.events.Run(ctx)
	go s.facts.Run(ctx, func(refs []string) { s.events.Publish(facts.ChangedEvents(refs)...) })
	events.NewInformer(s.core, s.coreToken, events.InformerOptions{
		Name: "facts", Types: []string{workflowruns.RunChanged},
		List:    func(context.Context) error { s.facts.Reset(); return nil }, // some may have gone unheard
		OnEvent: s.factsChanged,
	}).Run(ctx)
}

// factsChanged tells scorecards of the entity and the Workflows of a run
// that changed.
func (s *server) factsChanged(ev events.Received) {
	var d struct {
		Entity    string   `json:"entity"`
		Workflows []string `json:"workflows"`
	}
	_ = json.Unmarshal(ev.Data, &d)
	refs := append([]string{ev.Subject, d.Entity}, d.Workflows...)
	for i, r := range refs {
		refs[i] = strings.ToLower(r)
	}
	refs = slices.DeleteFunc(refs, func(r string) bool {
		kind, _, _ := strings.Cut(r, ":")
		return !slices.Contains(factKinds, kind)
	})
	s.events.Publish(facts.ChangedEvents(s.facts.Changed(refs...))...)
}
