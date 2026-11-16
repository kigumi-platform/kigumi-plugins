package main

import (
	"log/slog"
	"net/http"
	"strconv"
	"time"
)

// The plugin provides calendar-source.v1 with its schedule layers, for any
// plugin that reads calendar sources, and answers its own page with the
// same answer in-process: core lets a plugin provide a many-provider
// capability and use the others, and never lists it to itself.

// sourceMaxAge is how long callers may keep the schedule layers' answer.
const sourceMaxAge = 30 * time.Second

// handleSourceEvents answers calendar-source.v1 events: the schedules the
// user may read, as the catalog answers them for the user.
func (s *server) handleSourceEvents(w http.ResponseWriter, r *http.Request) {
	raw := r.Header.Get("X-Kigumi-Identity")
	if raw == "" {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "calendar-source.v1 answers for a user: X-Kigumi-Identity is required")
		return
	}
	q := r.URL.Query()
	win, err := parseWindow(q.Get("from"), q.Get("to"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_range", err.Error())
		return
	}
	entity := q.Get("entity")
	if entity != "" && (len(entity) > maxRef || !entityRefRE.MatchString(entity)) {
		writeError(w, http.StatusBadRequest, "bad_entity", "entity must be an entity ref in full form, such as group:default/platform")
		return
	}
	a, err := s.scheduleAnswer(r.Context(), raw, win, entity)
	if err != nil {
		slog.WarnContext(r.Context(), "cannot read the schedules", "err", err)
		writeError(w, http.StatusServiceUnavailable, "source_unavailable", "cannot read the catalog's schedules now: "+clean(err.Error(), 200))
		return
	}
	a.check(win)
	w.Header().Set("Cache-Control", "max-age="+strconv.Itoa(int(sourceMaxAge/time.Second)))
	writeJSON(w, http.StatusOK, a)
}
