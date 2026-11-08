package main

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
)

const (
	permLogRead = "workflow.log.read"

	// maxLogLines is the most lines one answer holds, which is also how many
	// of the end of a log are read first.
	maxLogLines = 5000
	// maxLogFile is the most of a log file read for a download.
	maxLogFile = 8 << 20
)

// logPart is part of a log: lines from line From (1-based) of Total.
type logPart struct {
	Lines []string `json:"lines"`
	From  int      `json:"from"`
	Total int      `json:"total"`
}

// logTarget reads and checks what both log endpoints take: the run (see
// target), the step (none for the run's own log) and stream, and that the
// user may read logs. It returns Dagu's path for the log. On failure it has
// answered.
func (s *server) logTarget(w http.ResponseWriter, r *http.Request) (*runTarget, string, bool) {
	q := r.URL.Query()
	name, stream := q.Get("step"), q.Get("stream")
	switch {
	case name != "" && !dagRE.MatchString(name):
		writeError(w, http.StatusBadRequest, "bad_step", "malformed step name")
		return nil, "", false
	case name != "" && stream != "stdout" && stream != "stderr":
		writeError(w, http.StatusBadRequest, "bad_stream", "stream must be stdout or stderr")
		return nil, "", false
	case name == "" && stream != "":
		writeError(w, http.StatusBadRequest, "bad_stream", "the run's log has no streams")
		return nil, "", false
	}
	t, ok := s.target(w, r)
	if !ok {
		return nil, "", false
	}
	may, err := s.mayReadLogs(r.Context(), t)
	switch {
	case err != nil:
		slog.WarnContext(r.Context(), "permission check failed", "err", err)
		writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "permissions cannot be checked")
		return nil, "", false
	case !may:
		writeError(w, http.StatusForbidden, "forbidden", "you may not read this entity's workflow logs")
		return nil, "", false
	}
	path := "/api/v1/dag-runs/" + url.PathEscape(t.dag) + "/" + url.PathEscape(t.id)
	if name != "" {
		path += "/steps/" + url.PathEscape(name)
	}
	return t, path + "/log", true
}

// mayReadLogs reports whether the user may read the logs of t's entity.
func (s *server) mayReadLogs(ctx context.Context, t *runTarget) (bool, error) {
	return s.authz.Allowed(ctx, t.identity, authz.Check{
		Permission: permLogRead,
		Resource:   &authz.Resource{Type: "catalog-entity", Ref: t.ref, Attributes: t.raw},
	})
}

// handleLogs serves GET /api<mount>/logs?ref=&dag=&id=&step=&stream=&offset=:
// part of a step's stdout or stderr, or of the run's own log without step.
// With offset (1-based) it is the lines from there, else the end of the log;
// at most maxLogLines either way.
func (s *server) handleLogs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	offset := 0
	if o := q.Get("offset"); o != "" {
		n, err := strconv.Atoi(o)
		if err != nil || n < 1 {
			writeError(w, http.StatusBadRequest, "bad_offset", "offset must be a line number from 1")
			return
		}
		offset = n
	}
	t, path, ok := s.logTarget(w, r)
	if !ok {
		return
	}
	dq := url.Values{}
	if offset > 0 {
		dq.Set("offset", strconv.Itoa(offset))
		dq.Set("limit", strconv.Itoa(maxLogLines))
	} else {
		dq.Set("tail", strconv.Itoa(maxLogLines))
	}
	if st := q.Get("stream"); st != "" {
		dq.Set("stream", st)
	}
	var raw struct {
		Content    string `json:"content"`
		LineCount  int    `json:"lineCount"`
		TotalLines int    `json:"totalLines"`
	}
	if err := s.daguGet(r.Context(), t.st.cfg, path+"?"+dq.Encode(), &raw); err != nil {
		daguFailed(w, r, err)
		return
	}
	ans := logPart{Lines: logLines(raw.Content, raw.LineCount), Total: raw.TotalLines}
	ans.From = offset
	if offset == 0 {
		ans.From = max(1, raw.TotalLines-len(ans.Lines)+1)
	}
	writeJSON(w, http.StatusOK, ans)
}

// logLines splits what Dagu sent into its n lines.
func logLines(content string, n int) []string {
	if n <= 0 {
		return []string{}
	}
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	if len(lines) > n && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// handleLogFile serves GET /api<mount>/log-file?ref=&dag=&id=&step=&stream=:
// the whole log, as text, for a download; at most maxLogFile of it.
func (s *server) handleLogFile(w http.ResponseWriter, r *http.Request) {
	t, path, ok := s.logTarget(w, r)
	if !ok {
		return
	}
	path += "/download"
	if st := r.URL.Query().Get("stream"); st != "" {
		path += "?stream=" + st
	}
	body, err := s.daguText(r.Context(), t.st.cfg, path)
	if err != nil {
		daguFailed(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Write(body)
}

// daguText reads path from Dagu with the read token, as text, at most
// maxLogFile of it.
func (s *server) daguText(ctx context.Context, c *config, path string) ([]byte, error) {
	body, err := s.daguRead(ctx, c, path, "text/plain")
	if err != nil {
		return nil, err
	}
	defer body.Close()
	return io.ReadAll(io.LimitReader(body, maxLogFile))
}
