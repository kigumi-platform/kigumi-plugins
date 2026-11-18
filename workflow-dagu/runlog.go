package main

import (
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/workflowruns"
)

// maxLogFile is the most of a log read for a download.
const maxLogFile = 8 << 20

// logRequest is what getRunLog and getRunLogFile take besides the run.
type logRequest struct {
	step   string // "" for the run's own log
	stream string // stdout or stderr
	offset *int   // 0-based, nil for the tail
}

// logQuery reads and checks the query of a log call. On failure it has
// answered.
func logQuery(w http.ResponseWriter, r *http.Request, paged bool) (logRequest, bool) {
	q := r.URL.Query()
	req := logRequest{step: q.Get("step"), stream: q.Get("stream")}
	switch {
	case req.step != "" && !stepRE.MatchString(req.step):
		writeError(w, http.StatusBadRequest, "bad_step", "malformed step name")
		return req, false
	case req.stream == "":
		req.stream = "stdout"
	case req.stream != "stdout" && req.stream != "stderr":
		writeError(w, http.StatusBadRequest, "bad_stream", "stream must be stdout or stderr")
		return req, false
	}
	if o := q.Get("offset"); paged && o != "" {
		n, err := strconv.Atoi(o)
		if err != nil || n < 0 {
			writeError(w, http.StatusBadRequest, "bad_offset", "offset must be a line number from 0")
			return req, false
		}
		req.offset = &n
	}
	return req, true
}

// logTarget checks what both log calls need: the run is one of the entity's
// and the user may read the entity's runs and logs. It returns Dagu's path
// for the log. The run's own log has no streams but one, so another is a log
// it does not keep. On failure it has answered.
func (s *server) logTarget(w http.ResponseWriter, r *http.Request, c *config, identity string, req logRequest) (string, bool) {
	dag, id, ok := runOf(w, r)
	if !ok {
		return "", false
	}
	sc, ok := s.openScope(w, r, c, identity, r.URL.Query().Get("entity"))
	if !ok {
		return "", false
	}
	// Reading a run is needed too: logs are not a way round it.
	held, ok := s.require(w, r, sc, workflowruns.PermRunRead, workflowruns.PermLogRead)
	if !ok {
		return "", false
	}
	if !held[workflowruns.PermLogRead] {
		writeError(w, http.StatusForbidden, "forbidden", "you do not hold "+workflowruns.PermLogRead+" on this entity")
		return "", false
	}
	if _, ok := s.ownRun(w, r, sc, dag, id); !ok {
		return "", false
	}
	if req.step == "" && req.stream != "stdout" {
		writeError(w, http.StatusNotFound, "not_found", "the run's own log has no "+req.stream)
		return "", false
	}
	path := runPath(dag, id)
	if req.step != "" {
		path += "/steps/" + url.PathEscape(req.step)
	}
	w.Header().Set("Cache-Control", "no-store")
	return path + "/log", true
}

// handleRunLog serves getRunLog: a page of the log of the run, or of one
// step's stdout or stderr. Dagu numbers lines from 1 and answers
// them with its own offset and limit or tail, so a page is asked for at
// most workflowruns.MaxLogLines lines, and never more of the log than that
// is read.
func (s *server) handleRunLog(w http.ResponseWriter, r *http.Request) {
	c, identity, ok := s.caller(w, r)
	if !ok {
		return
	}
	req, ok := logQuery(w, r, true)
	if !ok {
		return
	}
	path, ok := s.logTarget(w, r, c, identity, req)
	if !ok {
		return
	}
	dq := url.Values{}
	if req.offset != nil {
		dq.Set("offset", strconv.Itoa(*req.offset+1))
		dq.Set("limit", strconv.Itoa(workflowruns.MaxLogLines))
	} else {
		dq.Set("tail", strconv.Itoa(workflowruns.MaxLogLines))
	}
	if req.step != "" {
		dq.Set("stream", req.stream)
	}
	var raw struct {
		Content    string `json:"content"`
		TotalLines int    `json:"totalLines"`
	}
	if err := s.daguGet(r.Context(), c, path+"?"+dq.Encode(), &raw); err != nil {
		daguFailed(w, r, err)
		return
	}
	lines := workflowruns.Lines(raw.Content)
	var page workflowruns.LogPage
	if req.offset != nil {
		first := 0
		page = workflowruns.Page(lines, &first)
		page.From = min(*req.offset, raw.TotalLines)
	} else {
		page = workflowruns.Page(lines, nil)
		page.From = max(0, raw.TotalLines-len(page.Lines))
	}
	page.Total = max(raw.TotalLines, page.From+len(page.Lines))
	writeJSON(w, http.StatusOK, page)
}

// fileNameChars are what a downloaded log's name is made of.
var fileNameChars = regexp.MustCompile(`[^A-Za-z0-9_.-]+`)

// handleRunLogFile serves getRunLogFile: the whole log, as text, for a
// download; at most maxLogFile of it.
func (s *server) handleRunLogFile(w http.ResponseWriter, r *http.Request) {
	c, identity, ok := s.caller(w, r)
	if !ok {
		return
	}
	req, ok := logQuery(w, r, false)
	if !ok {
		return
	}
	path, ok := s.logTarget(w, r, c, identity, req)
	if !ok {
		return
	}
	path += "/download"
	if req.step != "" {
		path += "?stream=" + req.stream
	}
	body, err := s.daguRead(r.Context(), c, path, "text/plain")
	if err != nil {
		daguFailed(w, r, err)
		return
	}
	defer body.Close()
	name := r.PathValue("id")
	if req.step != "" {
		name += "-" + req.step + "-" + req.stream
	}
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Disposition", `attachment; filename="`+strings.Trim(fileNameChars.ReplaceAllString(name, "_"), "_")+`.log"`)
	io.Copy(w, io.LimitReader(body, maxLogFile))
}
