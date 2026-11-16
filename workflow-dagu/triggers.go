package main

import (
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

const maxSuspend = 1 << 10

// handleSuspend pauses or resumes the DAG's schedule, which Dagu keeps
// apart from the DAG file, so pausing does not fight where the schedule is
// kept. Who did it is logged, and the Workflow's team told.
func (s *server) handleSuspend(w http.ResponseWriter, r *http.Request) {
	c, ok := s.begin(w, r)
	if !ok {
		return
	}
	var req struct {
		Suspended *bool `json:"suspended"`
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, maxSuspend))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || req.Suspended == nil {
		writeError(w, http.StatusBadRequest, "bad_request", "the body must be {suspended}")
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
		writeError(w, http.StatusForbidden, "forbidden", "you may not pause or resume this workflow's schedule")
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
	if t.Suspended != *req.Suspended {
		status, _, err := s.dagu(r.Context(), c.cfg, http.MethodPost, "/api/v1/dags/"+url.PathEscape(c.dag)+"/suspend", map[string]bool{"suspend": *req.Suspended}, nil)
		switch {
		case err != nil:
			writeError(w, http.StatusBadGateway, "upstream_error", "Dagu cannot be reached")
			return
		case status == http.StatusNotFound:
			writeError(w, http.StatusNotFound, "not_found", "Dagu has no workflow "+c.dag)
			return
		case status != http.StatusOK:
			writeError(w, http.StatusBadGateway, "upstream_error", "Dagu answered "+http.StatusText(status))
			return
		}
		slog.InfoContext(r.Context(), "schedule changed", "suspended", *req.Suspended, "by", subject(c.identity),
			"workflow", "workflow:"+namespace(c.entity)+"/"+c.entity.Metadata.Name, "dag", c.dag)
		if err := s.tellTrigger(r, c, *req.Suspended); err != nil {
			slog.WarnContext(r.Context(), "cannot tell of a schedule changed", "err", err)
		}
		if d, code, err = s.describe(r.Context(), c); err != nil {
			writeError(w, code, errorCode(code), err.Error())
			return
		}
		if t = d.trigger(); t == nil {
			writeError(w, http.StatusBadGateway, "upstream_error", "the DAG has no schedule any more")
			return
		}
	}
	t.CanSuspend = true
	writeJSON(w, http.StatusOK, t)
}

// tellTrigger tells the Workflow's team who paused or resumed its schedule.
func (s *server) tellTrigger(r *http.Request, c *call, suspended bool) error {
	to := teams(c.entity)
	if len(to) == 0 {
		return nil
	}
	what := c.entity.Metadata.Name
	if c.entity.Metadata.Title != "" {
		what = c.entity.Metadata.Title
	}
	who := strings.TrimPrefix(strings.TrimPrefix(subject(c.identity), "user:"), "default/")
	if who == "" {
		return errors.New("the identity names nobody")
	}
	in := c.cfg.EngineTitle
	title, body := what+" paused", "Paused by "+who+": its schedule in "+in+" starts no runs until it is resumed."
	if !suspended {
		title, body = what+" resumed", "Resumed by "+who+": its schedule in "+in+" starts runs again."
	}
	return s.notify(r.Context(), map[string]any{"to": to, "topic": topicTrigger, "title": title, "body": body, "severity": "info",
		"dedupeKey": fmt.Sprintf("%s/%s/%t/%d", c.dag, scheduleTrigger, suspended, time.Now().UnixNano()),
		"labels":    map[string]string{"dag": c.dag, "workflow": "workflow:" + namespace(c.entity) + "/" + c.entity.Metadata.Name}})
}
