package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// stateNames are the states as a sentence has them.
var stateNames = map[string]string{
	stateSupported: "supported", stateSecurity: "getting security fixes only", stateSoon: "ending soon",
	stateEnded: "out of support", stateNoEnd: "without an announced end", stateUnknown: "not known",
}

// preview tells how many components and resources stand another way once
// next applies, ” for none. It names counts, never entities, since a
// check's output goes to whoever reads the pipeline's log.
func (s *server) preview(ctx context.Context, next *rules) (string, error) {
	now, err := s.current(ctx)
	if err != nil {
		return "", err
	}
	have, err := s.snapshot(ctx)
	if err != nil {
		return "", err
	}
	then := makeView(have, newMatcher(now.key.dates, next, now.key.cfg.Count), now.key, s.now().UTC(), nil, nil)
	moves := map[[2]string]int{}
	total := 0
	for ref, was := range now.entities {
		if is := then.entities[ref]; is != nil && was.parent == "" && is.state != was.state {
			moves[[2]string{was.state, is.state}]++
			total++
		}
	}
	if total == 0 {
		return "", nil
	}
	var parts []string
	for m, n := range moves {
		parts = append(parts, fmt.Sprintf("%d from %s to %s", n, stateNames[m[0]], stateNames[m[1]]))
	}
	slices.Sort(parts)
	what := "components and resources stand"
	if total == 1 {
		what = "component or resource stands"
	}
	return fmt.Sprintf("merged, this would change how %d %s: %s", total, what, strings.Join(parts, ", ")), nil
}
