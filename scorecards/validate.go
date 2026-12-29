package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
)

const (
	maxMessageOut = 500 // the longest message entity-validator.v1 takes
	maxProblems   = 50  // the most it takes for one entity
)

type problem struct {
	Severity string `json:"severity"`
	Message  string `json:"message"`
	Field    string `json:"field,omitempty"`
}

func (s *server) handleValidatedKinds(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"items": ownKinds})
}

// handleValidate checks the plugin's own kinds, as sent and against each
// other. For a change (mode check), it also tells what merging it would do
// to the catalog's scorecards and to the levels of what they rate.
func (s *server) handleValidate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Mode     string            `json:"mode"`
		Entities []json.RawMessage `json:"entities"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxValidateBody)).Decode(&in); err != nil || (in.Mode != "load" && in.Mode != "check") {
		writeError(w, http.StatusBadRequest, "bad_request", `want {"mode": "load" or "check", "entities": [...]}`)
		return
	}
	var mine []*entity
	sent := map[string]bool{}
	for i, b := range in.Entities {
		e, err := readEntity(b)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", fmt.Sprintf("entities[%d]: %v", i, err))
			return
		}
		sent[e.ref()] = true
		if slices.Contains(ownKinds, e.kindRef()) {
			mine = append(mine, e)
		}
	}
	items := []map[string]any{}
	if len(mine) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
		return
	}
	now, ok := s.loadSet(w, r)
	if !ok {
		return
	}
	start := time.Now()
	next := now.with(mine, s.now())
	var pv *preview
	if in.Mode == "check" {
		var done func()
		pv, done = s.newPreview(r.Context(), now, next, sent)
		defer done()
	}
	var found []problem
	for _, e := range mine {
		var ps []problem
		stopped := false
		for _, f := range next.findings[e.ref()] {
			if f.away && in.Mode == "load" {
				continue // the scorecard is fine; the plugin's status names the source
			}
			p := problem{Severity: "error", Field: f.field, Message: f.msg}
			if f.warning {
				p.Severity = "warning"
			}
			if f.stops {
				stopped = true
				p.Message += "; it is not applied until it is fixed"
			}
			p.Message = clip(p.Message, maxMessageOut)
			ps = append(ps, p)
		}
		if pv != nil && !stopped {
			ps = append(ps, pv.of(e)...)
		}
		if len(ps) > 0 {
			ps = ps[:min(len(ps), maxProblems)]
			items = append(items, map[string]any{"ref": e.ref(), "problems": ps})
			found = append(found, ps...)
		}
	}
	s.metrics.validated(r.Context(), in.Mode, start, found)
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// splitProblem splits an error such as "spec.levels[0].id: what" into its
// path and what; one without a path is all message.
func splitProblem(s string) (path, msg string) {
	if p, m, ok := strings.Cut(s, ": "); ok && strings.HasPrefix(p, "spec.") && !strings.ContainsAny(p, " ") {
		return p, m
	}
	return "", s
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}
