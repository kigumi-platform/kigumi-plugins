package main

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/workflowruns"
)

// fallbackTTL is how long an answer is kept while a change to what it was
// made of cannot be heard: the Runs tab's refresh.
const fallbackTTL = 15 * time.Second

// watching is the condition that says whether changes are heard.
const watching = "Watching"

// deploymentChanged is deployment-source.v1's own event type, which the
// plugin publishes for the tabs that show what it answers.
const deploymentChanged = "deployment-source.deployment.changed.v1"

// maxEventTo is core's limit of who one event is to.
const maxEventTo = 500

// maxEventWorkflows bounds the Workflows whose owners an event is told to,
// as workflow.v1's event does.
const maxEventWorkflows = 20

// watch hears runs change on every engine (workflow.run.changed.v1) and
// entities change in the catalog, and drops the answers made of them, until
// ctx ends.
func (s *server) watch(ctx context.Context) {
	s.runWatch = events.NewInformer(s.core, s.coreToken, events.InformerOptions{
		Name:  "runs",
		Types: []string{workflowruns.RunChanged},
		// Listed again, the runs may have changed unheard.
		List:    func(context.Context) error { s.answers.clear(); return nil },
		OnEvent: s.runChanged,
	})
	s.catalogWatch = catalog.NewWatcher(s.core, s.coreToken, catalog.WatcherOptions{})
	s.workflows.Watch(s.catalogWatch, "workflow")
	s.catalogWatch.On(nil, s.entityChanged)
	s.events = events.NewPublisher(s.core, s.coreToken)
	go s.events.Run(ctx)
	go s.runWatch.Run(ctx)
	go s.catalogWatch.Run(ctx)
	go func() {
		t := time.NewTicker(5 * time.Second)
		defer t.Stop()
		for {
			s.noteWatching()
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
}

// runChanged drops the answers made of the run's entity or Workflows.
func (s *server) runChanged(ev events.Received) {
	var d workflowruns.RunChangedData
	if json.Unmarshal(ev.Data, &d) != nil {
		s.answers.clear() // a change it cannot read: drop everything
		return
	}
	refs := append([]string{strings.ToLower(ev.Subject), strings.ToLower(d.Entity)}, d.Workflows...)
	about := s.answers.drop(refs...)
	if d.Entity != "" {
		about = append(about, strings.ToLower(d.Entity))
	}
	// Who started it and its Workflows' owners watch it too, as the
	// engine's own event tells them.
	var people []string
	if d.StartedBy != "" {
		people = append(people, strings.ToLower(d.StartedBy))
	}
	s.tell(about, d.Workflows[:min(len(d.Workflows), maxEventWorkflows)], people)
}

// entityChanged drops the answers made of the entity; a Workflow's change
// may make another entity's runs deployments, or no longer, so it drops
// them all, as does a change it cannot name.
func (s *server) entityChanged(c catalog.Change) {
	if c.Name == "" || c.Of("workflow") {
		s.answers.clear()
		return
	}
	s.tell(s.answers.drop(strings.ToLower(c.Ref())), nil, nil)
}

// tell publishes deployment-source.deployment.changed.v1 for each of
// refs, to who is likely watching its tab: the entity's owners, the owners
// of workflows (the run's Workflows) and people (who started it); whoever
// else watches sees the change at the tab's next poll. It never blocks the
// watch: the catalog is read, and the events queued, aside.
func (s *server) tell(refs, workflows, people []string) {
	if s.events == nil || len(refs) == 0 {
		return
	}
	slices.Sort(refs)
	refs = slices.Compact(refs)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), catalogTimeout*2)
		defer cancel()
		owners := func(ref string) ([]string, bool) {
			full, err := s.catalog().ReadAsPlugin(ctx, ref)
			if err != nil {
				return nil, false // gone, or the catalog away: the tab's poll catches up
			}
			var to []string
			for _, rel := range relations(full) {
				if rel.Type == "ownedBy" {
					to = append(to, strings.ToLower(rel.TargetRef))
				}
			}
			return to, true
		}
		also := slices.Clone(people)
		for _, wf := range workflows {
			o, _ := owners(strings.ToLower(wf))
			also = append(also, o...)
		}
		var evs []events.Event
		for _, ref := range refs {
			to, ok := owners(ref)
			if !ok {
				continue
			}
			to = append(to, also...)
			slices.Sort(to)
			to = slices.Compact(to)
			if len(to) > 0 {
				evs = append(evs, events.Event{Type: deploymentChanged, Subject: ref, To: to[:min(len(to), maxEventTo)]})
			}
		}
		if len(evs) > 0 {
			s.events.PublishContext(ctx, evs...)
		}
	}()
}

// live is whether changes are heard now: the run events and the catalog's.
func (s *server) live() bool {
	return s.runWatch != nil && s.runWatch.Live() && s.catalogWatch.Live()
}

// ttl is how long an answer is kept now: cacheTTL while changes are heard,
// else no longer than fallbackTTL.
func (s *server) ttl(st *settings) time.Duration {
	if s.live() {
		return st.ttl
	}
	return min(st.ttl, fallbackTTL)
}

// noteWatching tells admins whether changes are heard.
func (s *server) noteWatching() {
	if s.live() {
		s.health.Set(watching, true, "Live", "")
		return
	}
	s.health.Set(watching, false, "NotWatching", "changes to runs and entities cannot be heard now, so answers are kept for 15s rather than cacheTTL")
}
