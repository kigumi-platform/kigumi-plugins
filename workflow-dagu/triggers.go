package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// The topic of a schedule paused or resumed, declared with the others.
const topicTrigger = "trigger-changed"

const maxSuspend = 4 << 10

// handleSuspend pauses or resumes the DAG's schedule, which Dagu keeps
// apart from the DAG file, so pausing does not fight where the schedule is
// kept. A pause takes a reason and may take an until (see pauses.go).
// Pausing a schedule paused already keeps the new reason and until. Who
// did it is logged, and the Workflow's team told.
func (s *server) handleSuspend(w http.ResponseWriter, r *http.Request) {
	c, ok := s.begin(w, r)
	if !ok {
		return
	}
	var req pauseRequest
	dec := json.NewDecoder(io.LimitReader(r.Body, maxSuspend))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "the body must be {suspended, reason, until}")
		return
	}
	if err := req.check(s.now()); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if r.PathValue("id") != scheduleTrigger {
		writeError(w, http.StatusNotFound, "not_found", "no such trigger")
		return
	}
	may, err := s.may(r.Context(), c, permTriggerManage)
	switch {
	case err != nil:
		slog.WarnContext(r.Context(), "permission check failed", "err", err)
		writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "permissions cannot be checked")
		return
	case !may:
		writeError(w, http.StatusForbidden, "forbidden", "you don't have permission to pause or resume this workflow's schedule")
		return
	}
	if *req.Suspended && s.pauses == nil {
		writeError(w, http.StatusConflict, "no_data_dir", "this engine keeps no pauses: it has no data directory")
		return
	}
	d, code, err := s.describe(r.Context(), c)
	if err != nil {
		writeError(w, code, errorCode(code), err.Error())
		return
	}
	t := d.trigger()
	if t == nil {
		writeError(w, http.StatusNotFound, "not_found", "the workflow's DAG has no schedule")
		return
	}
	by := subject(c.identity)
	if *req.Suspended {
		// Kept before Dagu is asked, so the pause is never Dagu's alone.
		rec := pauseRecord{By: by, At: s.now().UTC(), Reason: strings.TrimSpace(*req.Reason), Until: req.Until}
		if rec.Until != nil {
			u := rec.Until.UTC()
			rec.Until = &u
		}
		if err := s.pauses.set(c.dag, rec); err != nil {
			slog.ErrorContext(r.Context(), "cannot keep a pause", "dag", c.dag, "err", err)
			writeError(w, http.StatusInternalServerError, "internal", "the pause cannot be kept")
			return
		}
	}
	was := t.Suspended
	changed := was != *req.Suspended
	if changed {
		status, _, err := s.dagu(r.Context(), c.cfg, http.MethodPost, "/api/v1/dags/"+url.PathEscape(c.dag)+"/suspend", map[string]bool{"suspend": *req.Suspended}, nil)
		switch {
		case err != nil:
			s.undoPause(c.dag, *req.Suspended, t.Suspended)
			writeError(w, http.StatusBadGateway, "upstream_error", "Dagu is unreachable")
			return
		case status == http.StatusNotFound:
			s.undoPause(c.dag, *req.Suspended, t.Suspended)
			writeError(w, http.StatusNotFound, "not_found", "Dagu has no workflow "+c.dag)
			return
		case status != http.StatusOK:
			s.undoPause(c.dag, *req.Suspended, t.Suspended)
			writeError(w, http.StatusBadGateway, "upstream_error", "Dagu answered "+http.StatusText(status))
			return
		}
	}
	if !*req.Suspended {
		if _, err := s.pauses.forget(c.dag); err != nil {
			slog.ErrorContext(r.Context(), "cannot forget a pause", "dag", c.dag, "err", err)
		}
	}
	// What Dagu has now, read back: what it says is what is answered.
	if d, code, err = s.describe(r.Context(), c); err != nil {
		writeError(w, code, errorCode(code), err.Error())
		return
	}
	if t = s.triggerOf(d, c.dag, c.entity); t == nil {
		writeError(w, http.StatusBadGateway, "upstream_error", "the DAG has no schedule any more")
		return
	}
	if t.Suspended != *req.Suspended {
		s.undoPause(c.dag, *req.Suspended, was)
		writeError(w, http.StatusBadGateway, "upstream_error", "Dagu didn't apply the schedule change")
		return
	}
	attrs := []any{"suspended", *req.Suspended, "by", by, "workflow", workflowRef(c.entity), "dag", c.dag}
	if *req.Suspended {
		attrs = append(attrs, "reason", strings.TrimSpace(*req.Reason))
		if req.Until != nil {
			attrs = append(attrs, "until", req.Until.UTC())
		}
	}
	if changed || *req.Suspended {
		slog.InfoContext(r.Context(), "schedule changed", attrs...)
		if err := s.tellTrigger(r.Context(), c.entity, c.dag, *req.Suspended, by, !changed); err != nil {
			slog.WarnContext(r.Context(), "cannot tell of a schedule changed", "err", err)
		}
		s.triggerChanged(r.Context(), c.dag, *req.Suspended, by)
		s.kickStatus(r.Context())
	}
	t.CanSuspend = true
	writeJSON(w, http.StatusOK, t)
}

// undoPause forgets the pause kept for a pause Dagu did not make, unless
// the schedule was paused already.
func (s *server) undoPause(dag string, pausing, wasPaused bool) {
	if pausing && !wasPaused {
		s.pauses.forget(dag)
	}
}

// tellTrigger tells e's team who paused or resumed its schedule, by a user
// ref, or "" when it resumed by itself at its until; again when only the
// reason or until of a pause changed.
func (s *server) tellTrigger(ctx context.Context, e *entity, dag string, suspended bool, by string, again bool) error {
	to := teams(e)
	if len(to) == 0 {
		return nil
	}
	what := e.Metadata.Name
	if e.Metadata.Title != "" {
		what = e.Metadata.Title
	}
	who := strings.TrimPrefix(strings.TrimPrefix(by, "user:"), "default/")
	var title, body string
	var timestamps map[string]time.Time
	switch {
	case suspended:
		if who == "" {
			return errors.New("the identity names nobody")
		}
		title, body = what+" paused", "Paused by "+who
		if again {
			title, body = what+" pause changed", "Pause changed by "+who
		}
		rec, _ := s.pauses.get(dag)
		if rec.Until != nil {
			body += " until {until}"
			timestamps = map[string]time.Time{"until": *rec.Until}
		} else {
			body += " until it is resumed"
		}
		body += ": " + rec.Reason
	case who == "":
		title, body = what+" resumed", "Resumed automatically, as planned; its schedule starts runs again."
	default:
		title, body = what+" resumed", "Resumed by "+who+": its schedule starts runs again."
	}
	n := map[string]any{"to": to, "topic": topicTrigger, "title": title, "body": body, "severity": "info",
		"dedupeKey": fmt.Sprintf("%s/%s/%t/%d", dag, scheduleTrigger, suspended, time.Now().UnixNano()),
		"labels":    map[string]string{"dag": dag, "workflow": workflowRef(e)}}
	if timestamps != nil {
		n["timestamps"] = timestamps
	}
	return s.notify(ctx, n)
}
