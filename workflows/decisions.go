package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
)

// The decision log keeps what each repository trigger decided about each
// change for a week, for the Workflow's team to see why a push started a
// run or did not. It holds the git host's login of who made a change,
// personal data, so nothing is kept longer.

const (
	decisionsFile = "trigger-decisions.jsonl"
	// keepDecisions is how long a decision is kept.
	keepDecisions = 7 * 24 * time.Hour
	// maxDecisions bounds the decisions kept, the oldest going first.
	maxDecisions = 50000
	// compactEvery is how often the file is written again without what
	// is no longer kept.
	compactEvery          = time.Hour
	defaultDecisionsLimit = 50
	maxDecisionsLimit     = 200
)

// The results of a decision.
const (
	resultStarted = "started"
	resultSkipped = "skipped"
	resultFailed  = "failed"
	resultWaiting = "waiting"
)

// results is every result, as the API's result filter takes them.
var results = []string{resultStarted, resultWaiting, resultFailed, resultSkipped}

// decision is what one trigger decided about one change, for one entity
// when it starts a run per entity.
type decision struct {
	Seq         int64     `json:"seq"`
	Time        time.Time `json:"time"`
	Workflow    string    `json:"workflow"`
	Trigger     string    `json:"trigger"`
	Event       string    `json:"event"`
	Type        string    `json:"type"` // push, pullRequest, tag, image, workflowRun or a delivery event's, such as service.deployed
	Ref         string    `json:"ref"`
	SHA         string    `json:"sha,omitempty"`
	Image       string    `json:"image,omitempty"`  // an image push's oci:// URL
	Digest      string    `json:"digest,omitempty"` // and its digest, where the registry sent one
	PullRequest int       `json:"pullRequest,omitempty"`
	Actor       string    `json:"actor,omitempty"`
	Entity      string    `json:"entity,omitempty"`
	// EntityHidden says the reader can't read the entity, so it is left
	// out of what they are answered.
	EntityHidden bool `json:"entityHidden,omitempty"`
	// Subject is the entity a delivery event is about, with what else
	// tells one event from another; SubjectHidden says the reader may not
	// see them.
	Subject       string `json:"subject,omitempty"`
	SubjectHidden bool   `json:"subjectHidden,omitempty"`
	Outcome       string `json:"outcome,omitempty"`
	Environment   string `json:"environment,omitempty"`
	Result        string `json:"result"`
	Reason        string `json:"reason"`
	Message       string `json:"message,omitempty"`
	Run           string `json:"run,omitempty"`
	Engine        string `json:"engine,omitempty"`
}

// resultOf is a reason's result.
func resultOf(reason string) string {
	switch {
	case reason == reasonStarted:
		return resultStarted
	case reason == reasonForkApproval, reason == reasonQueued, reason == reasonDebounced:
		return resultWaiting
	case slices.Contains(problemReasons, reason):
		return resultFailed
	}
	return resultSkipped
}

// decisionLog is the decisions, in memory and appended to a file.
type decisionLog struct {
	path string
	now  func() time.Time

	mu   sync.Mutex
	all  []decision // oldest first
	seq  int64
	file *os.File
}

func openDecisionLog(dir string, now func() time.Time) (*decisionLog, error) {
	l := &decisionLog{path: filepath.Join(dir, decisionsFile), now: now}
	f, err := os.Open(l.path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return nil, err
	default:
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64*1024), 1<<20)
		for sc.Scan() {
			var d decision
			if json.Unmarshal(sc.Bytes(), &d) == nil {
				l.all = append(l.all, d)
				l.seq = max(l.seq, d.Seq)
			}
		}
		f.Close()
	}
	if err := l.compact(); err != nil {
		return nil, err
	}
	return l, nil
}

// compact drops what is no longer kept and writes the file again.
func (l *decisionLog) compact() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.prune()
	var b []byte
	for _, d := range l.all {
		line, _ := json.Marshal(d)
		b = append(append(b, line...), '\n')
	}
	if err := writeFileAtomic(l.path, b); err != nil {
		return err
	}
	if l.file != nil {
		l.file.Close()
	}
	f, err := os.OpenFile(l.path, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	l.file = f
	return nil
}

func (l *decisionLog) prune() {
	cut := l.now().Add(-keepDecisions)
	i := 0
	for i < len(l.all) && (l.all[i].Time.Before(cut) || len(l.all)-i > maxDecisions) {
		i++
	}
	l.all = slices.Delete(l.all, 0, i)
}

// add keeps d.
func (l *decisionLog) add(d decision) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.seq++
	d.Seq = l.seq
	l.all = append(l.all, d)
	if len(l.all) > maxDecisions {
		l.prune()
	}
	line, _ := json.Marshal(d)
	if l.file != nil {
		if _, err := l.file.Write(append(line, '\n')); err != nil {
			slog.Warn("cannot keep a trigger's decision", "err", err)
		}
	}
}

// run compacts the file every compactEvery until ctx ends.
func (l *decisionLog) run(ctx context.Context) {
	t := time.NewTicker(compactEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			l.mu.Lock()
			if l.file != nil {
				l.file.Close()
				l.file = nil
			}
			l.mu.Unlock()
			return
		case <-t.C:
			if err := l.compact(); err != nil {
				slog.Warn("cannot write the trigger decisions again", "err", err)
			}
		}
	}
}

// list answers a Workflow's decisions, newest first, those before seq when
// it is not 0, at most limit, and the seq to read on from, 0 at the end.
func (l *decisionLog) list(workflow string, before int64, limit int, keep ...func(decision) bool) ([]decision, int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := []decision{}
	for i := len(l.all) - 1; i >= 0; i-- {
		d := l.all[i]
		if d.Workflow != workflow || before != 0 && d.Seq >= before || len(keep) > 0 && !keep[0](d) {
			continue
		}
		if len(out) == limit {
			return out, out[len(out)-1].Seq
		}
		out = append(out, d)
	}
	return out, 0
}

// handleTriggerActivity answers a Workflow's trigger decisions to a user who
// may read it.
func (s *server) handleTriggerActivity(w http.ResponseWriter, r *http.Request, identity, ns, name string) {
	q := r.URL.Query()
	limit := defaultDecisionsLimit
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > maxDecisionsLimit {
			writeError(w, http.StatusBadRequest, "bad_limit", "limit must be 1 to "+strconv.Itoa(maxDecisionsLimit))
			return
		}
		limit = n
	}
	var before int64
	if v := q.Get("cursor"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 1 {
			writeError(w, http.StatusBadRequest, "bad_cursor", "malformed cursor")
			return
		}
		before = n
	}
	want := q["result"]
	for _, v := range want {
		if !slices.Contains(results, v) {
			writeError(w, http.StatusBadRequest, "bad_result", "result is one of "+strings.Join(results, ", "))
			return
		}
	}
	trigger := q.Get("trigger")
	ref := "workflow:" + ns + "/" + name
	cat := &catalog.Client{Core: s.core, Token: s.coreToken, HTTP: s.client}
	_, err := cat.ReadAs(r.Context(), ref, identity)
	switch {
	case errors.Is(err, catalog.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "no such workflow")
		return
	case err != nil:
		slog.WarnContext(r.Context(), "cannot read the catalog", "err", err)
		writeError(w, http.StatusServiceUnavailable, "catalog_error", "the catalog cannot be read")
		return
	}
	ev := s.evaluator
	if ev == nil {
		writeError(w, http.StatusServiceUnavailable, "triggers_off", "repository triggers are off: the plugin has no data directory")
		return
	}
	items, next := ev.log.list(strings.ToLower(ref), before, limit, func(d decision) bool {
		return (len(want) == 0 || slices.Contains(want, d.Result)) && (trigger == "" || d.Trigger == trigger)
	})
	refs := make([]string, 0, len(items))
	for _, d := range items {
		for _, ref := range []string{d.Entity, d.Subject} {
			if ref != "" {
				refs = append(refs, ref)
			}
		}
	}
	readable := s.readableRefs(r.Context(), identity, refs)
	s.hideDeliveries(r, identity, items, readable)
	for i := range items {
		if items[i].Message == "" {
			items[i].Message = reasonText[items[i].Reason]
		}
		if items[i].Entity != "" && !readable[items[i].Entity] {
			items[i].Entity, items[i].EntityHidden = "", true
		}
	}
	ans := map[string]any{"items": items}
	if next != 0 {
		ans["nextCursor"] = strconv.FormatInt(next, 10)
	}
	writeJSON(w, http.StatusOK, ans)
}

// readableRefs says which of refs identity can read in full: an entity it
// may only find, or not at all, is left out of what it is answered, as
// the catalog leaves it out.
func (s *server) readableRefs(ctx context.Context, identity string, refs []string) map[string]bool {
	out := map[string]bool{}
	cat := &catalog.Client{Core: s.core, Token: s.coreToken, HTTP: s.client}
	for _, ref := range refs {
		if _, seen := out[ref]; seen {
			continue
		}
		raw, err := cat.ReadAs(ctx, ref, identity)
		out[ref] = err == nil && !catalog.Limited(raw)
	}
	return out
}
