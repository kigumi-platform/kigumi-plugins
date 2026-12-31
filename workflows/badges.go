package main

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
)

const (
	badgeCapability = "badge.v1"
	// runsBadgeID is the entity badge of the runs tab.
	runsBadgeID = "runs"
	// triggersBadgeID is the Triggers tab's: pull requests from forks
	// waiting for approval.
	triggersBadgeID = "triggers"
	// badgeRuns is how many of each engine's latest runs the badge looks at.
	badgeRuns = 20
)

// active says a run's status is one still going.
func active(status any) bool {
	return status == "queued" || status == "waiting" || status == "running"
}

// handleBadges answers badge.v1: for an entity with the runs tab, how many
// of its latest runs are going, or that the latest one failed. Only the
// user's runs count, as the engines list them for the user. It has no
// global badges.
func (s *server) handleBadges(w http.ResponseWriter, r *http.Request) {
	identity := r.Header.Get("X-Kigumi-Identity")
	st := s.settings.Load()
	if identity == "" || s.core == "" || st == nil {
		writeError(w, http.StatusServiceUnavailable, "unavailable", "asked without a user, or core's address is not known")
		return
	}
	items := map[string]any{}
	ref := r.URL.Query().Get("entity")
	if ref == "" {
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
		return
	}
	t, ok := s.readTarget(w, r, identity, ref)
	if !ok {
		return
	}
	if matches(triggersMatch, t) && s.evaluator != nil {
		waiting, err := s.evaluator.approvalsOf(r.Context(), strings.ToLower(ref))
		if err != nil {
			writeStoreError(w, r, err)
			return
		}
		switch n := len(waiting); {
		case n == 1:
			items[triggersBadgeID] = map[string]any{"count": 1, "tone": "warning", "label": "1 pull request from a fork waiting for approval"}
		case n > 1:
			items[triggersBadgeID] = map[string]any{"count": n, "tone": "warning", "label": fmt.Sprintf("%d pull requests from forks waiting for approval", n)}
		}
	}
	if !matches(st.runs, t) {
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
		return
	}
	engs, err := s.engines(r.Context(), identity)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "engine_error", "the workflow engines couldn't be listed")
		return
	}
	var runs []map[string]any
	for _, p := range s.fanout(r.Context(), identity, engs, ref, nil, badgeRuns, &runsCursor{}, s.presenceTimeout) {
		if p != nil {
			runs = append(runs, p.items...)
		}
	}
	// Runs waiting at a step the user can approve come first, however old:
	// asked apart, as they may be older than the latest runs.
	waiting := 0
	for _, p := range s.fanout(r.Context(), identity, engs, ref, []string{"waiting"}, badgeRuns, &runsCursor{}, s.presenceTimeout) {
		for _, it := range p.items {
			if decidable(it) {
				waiting++
			}
		}
	}
	going := 0
	for _, it := range runs {
		if active(it["status"]) {
			going++
		}
	}
	slices.SortStableFunc(runs, func(a, b map[string]any) int {
		switch {
		case newer(a, b):
			return -1
		case newer(b, a):
			return 1
		}
		return 0
	})
	switch {
	case waiting == 1:
		items[runsBadgeID] = map[string]any{"subject": "Workflow runs", "icon": "rocket", "count": 1, "tone": "warning", "label": "1 run waiting for your approval"}
	case waiting > 1:
		items[runsBadgeID] = map[string]any{"subject": "Workflow runs", "icon": "rocket", "count": waiting, "tone": "warning", "label": fmt.Sprintf("%d runs waiting for your approval", waiting)}
	case going == 1:
		items[runsBadgeID] = map[string]any{"subject": "Workflow runs", "icon": "rocket", "count": 1, "tone": "info", "label": "1 run in progress"}
	case going > 1:
		items[runsBadgeID] = map[string]any{"subject": "Workflow runs", "icon": "rocket", "count": going, "tone": "info", "label": fmt.Sprintf("%d runs in progress", going)}
	case len(runs) > 0 && runs[0]["status"] == "failed":
		items[runsBadgeID] = map[string]any{"subject": "Workflow runs", "icon": "rocket", "text": "Failed", "tone": "danger", "label": "The latest run failed"}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// decidable says a run waits at a step the user can approve or reject.
func decidable(run map[string]any) bool {
	waits, _ := run["waits"].([]any)
	for _, w := range waits {
		if m, _ := w.(map[string]any); m["canDecide"] == true {
			return true
		}
	}
	return false
}
