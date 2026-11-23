package main

import (
	"context"
	"sync"
	"time"
)

// A run Dagu did not start because a precondition of its DAG was not met,
// such as its kigumi gate saying not to run, Dagu calls aborted, as it
// does a run someone stopped; only its details tell them apart. Such a run
// is told of as workflow.v1 says, cancelled with the label skipped, and
// tells nobody it finished. Which aborted runs were skipped is remembered,
// as the plugin learns it, so a list of runs need not ask Dagu about each
// again; one it has not learnt, such as from before it started, a list
// looks up (learnSkips).

const (
	skippedLabel = "skipped"
	// maxSkips is how many aborted runs are remembered, the oldest
	// forgotten first; one forgotten is asked about again.
	maxSkips = 4096
)

// skips remembers whether aborted runs were skipped, by runID.
type skips struct {
	mu    sync.Mutex
	known map[string]bool
	order []string
}

// get answers whether the run was skipped, and whether that is known.
func (k *skips) get(key string) (skipped, known bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	skipped, known = k.known[key]
	return skipped, known
}

func (k *skips) put(key string, skipped bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.known == nil {
		k.known = map[string]bool{}
	}
	if _, ok := k.known[key]; !ok {
		if len(k.order) >= maxSkips {
			delete(k.known, k.order[0])
			k.order = k.order[1:]
		}
		k.order = append(k.order, key)
	}
	k.known[key] = skipped
}

// daguPrecondition is a precondition as Dagu details a run's: error is
// set when it was not met.
type daguPrecondition struct {
	Condition string `json:"condition"`
	Error     string `json:"error"`
}

// unmet is the error of the first precondition that was not met, or "".
func unmet(pre []daguPrecondition) string {
	for _, p := range pre {
		if p.Error != "" {
			return p.Error
		}
	}
	return ""
}

// skippedRun answers whether Dagu skipped the aborted run id of dag,
// asking Dagu about a run not yet known.
func (s *server) skippedRun(ctx context.Context, c *config, dag, id string) (bool, error) {
	key := runID(dag, id)
	if skipped, known := s.skips.get(key); known {
		return skipped, nil
	}
	var raw struct {
		Details struct {
			StatusLabel   string             `json:"statusLabel"`
			Preconditions []daguPrecondition `json:"preconditions"`
		} `json:"dagRunDetails"`
	}
	if err := s.daguGet(ctx, c, runPath(dag, id), &raw); err != nil {
		return false, err
	}
	skipped := word(raw.Details.StatusLabel) == "aborted" && unmet(raw.Details.Preconditions) != ""
	s.skips.put(key, skipped)
	return skipped, nil
}

// At most this many aborted runs of a list are looked up, this many at
// once, within this long: a list never waits long on telling them apart.
const (
	maxSkipLookups    = 20
	skipLookupsAtOnce = 4
	skipLookupBudget  = 2 * time.Second
)

// learnSkips looks up the aborted runs of a list the plugin has not told
// apart yet, such as runs from before it started, so they are listed as
// skipped or stopped. A run Dagu cannot tell of in time stays aborted.
func (s *server) learnSkips(ctx context.Context, c *config, runs []dagRun) {
	var todo []*dagRun
	for i := range runs {
		if word(runs[i].StatusLabel) != "aborted" {
			continue
		}
		if _, known := s.skips.get(runID(runs[i].Name, runs[i].DAGRunID)); !known && len(todo) < maxSkipLookups {
			todo = append(todo, &runs[i])
		}
	}
	if len(todo) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, skipLookupBudget)
	defer cancel()
	var wg sync.WaitGroup
	slots := make(chan struct{}, skipLookupsAtOnce)
	for _, r := range todo {
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer func() { <-slots; wg.Done() }()
			s.skippedRun(ctx, c, r.Name, r.DAGRunID)
		}()
	}
	wg.Wait()
}
