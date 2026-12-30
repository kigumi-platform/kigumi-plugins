package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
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
	writeJSON(w, http.StatusOK, map[string]any{"items": []string{supportKind}})
}

// handleValidate checks SoftwareSupports, as sent and against those the
// catalog has.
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
	for i, b := range in.Entities {
		e, err := readEntity(b)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", fmt.Sprintf("entities[%d]: %v", i, err))
			return
		}
		if e.kindRef() == supportKind {
			mine = append(mine, e)
		}
	}
	items := []map[string]any{}
	if len(mine) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
		return
	}
	// Another one for the same software may be among what isn't listed yet.
	now, complete := s.support.Load(r.Context())
	if !complete {
		w.Header().Set("Retry-After", strconv.Itoa(int(catalog.DefaultRetry.Seconds())))
		writeError(w, http.StatusServiceUnavailable, "unavailable", "the catalog has not listed every SoftwareSupport yet")
		return
	}
	next := slices.Clone(mine)
	for _, e := range now.ents {
		if !slices.ContainsFunc(mine, func(m *entity) bool { return m.ref() == e.ref() }) {
			next = append(next, e)
		}
	}
	rs := compile(next, s.config(), s.dates.Load())
	var found []problem
	previewed := in.Mode != "check"
	for _, e := range mine {
		var ps []problem
		for _, f := range rs.findings[e.ref()] {
			p := problem{Severity: "error", Field: f.field, Message: f.msg + "; it is not applied until this is fixed"}
			if f.warning {
				p.Severity, p.Message = "warning", f.msg
			}
			p.Message = clip(p.Message, maxMessageOut)
			ps = append(ps, p)
		}
		// Once for all of the change, on the first that applies.
		if !previewed && slices.ContainsFunc(rs.inOrder, func(r *supportRule) bool { return r.ref == e.ref() }) {
			previewed = true
			msg, err := s.preview(r.Context(), rs)
			if err != nil {
				msg = "which services this would change can't be told now: " + err.Error()
			}
			if msg != "" {
				ps = append(ps, problem{Severity: "warning", Message: clip(msg, maxMessageOut)})
			}
		}
		if len(ps) > 0 {
			ps = ps[:min(len(ps), maxProblems)]
			items = append(items, map[string]any{"ref": e.ref(), "problems": ps})
			found = append(found, ps...)
		}
	}
	s.metrics.validated(in.Mode, found)
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}
