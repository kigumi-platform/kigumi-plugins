package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

// The decision log keeps what each repository trigger decided about each
// change for a week, for the Workflow's team to see why a push started a
// run or did not. It holds the git host's login of who made a change,
// personal data, so nothing is kept longer.

const (
	// keepDecisions is how long a decision is kept.
	keepDecisions = 7 * 24 * time.Hour
	// maxDecisions bounds the decisions kept, the oldest going first.
	maxDecisions = 50000
	// pruneEvery is how often what is no longer kept goes.
	pruneEvery            = time.Hour
	defaultDecisionsLimit = 50
	maxDecisionsLimit     = 200
)

// triggersOff says why no trigger runs: the plugin runs without core.
const triggersOff = "triggers are off: the plugin isn't given core's address"

// storeTimeout bounds one write of what the triggers keep.
const storeTimeout = 5 * time.Second

// writeStoreError answers that the plugin's database can't be used now.
func writeStoreError(w http.ResponseWriter, r *http.Request, err error) {
	slog.WarnContext(r.Context(), "the plugin's records can't be used", "err", err)
	w.Header().Set("Retry-After", "5")
	writeError(w, http.StatusServiceUnavailable, "store_unavailable", "Couldn't use the plugin's records. Try again in a moment.")
}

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

// decisionLog is the decisions, which every replica adds to and reads.
type decisionLog struct {
	db  *store.DB
	now func() time.Time
}

// prune drops what is no longer kept.
func (l *decisionLog) prune(ctx context.Context) error {
	_, err := l.db.Exec(ctx, `DELETE FROM decisions WHERE at < ? OR seq <= (SELECT last FROM numbers WHERE name = 'decisions') - ?`,
		store.Nanos(l.now().Add(-keepDecisions)), maxDecisions)
	return err
}

// add keeps d. Without it a decision is still made: only its line in the
// activity is missing.
func (l *decisionLog) add(d decision) {
	d.Seq = 0
	if d.Time.IsZero() {
		d.Time = l.now().UTC()
	}
	b, _ := json.Marshal(d)
	ctx, cancel := context.WithTimeout(context.Background(), storeTimeout)
	defer cancel()
	err := l.db.Tx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE numbers SET last = last + 1 WHERE name = 'decisions'`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO decisions (seq, at, workflow, trigger_name, result, decision)
			SELECT last, ?, ?, ?, ?, ? FROM numbers WHERE name = 'decisions'`,
			store.Nanos(d.Time), d.Workflow, d.Trigger, d.Result, string(b))
		return err
	})
	if err != nil {
		slog.Warn("cannot keep a trigger's decision", "err", err)
	}
}

// run prunes every pruneEvery until ctx ends.
func (l *decisionLog) run(ctx context.Context) {
	t := time.NewTicker(pruneEvery)
	defer t.Stop()
	for {
		if err := l.prune(ctx); err != nil && ctx.Err() == nil {
			slog.Warn("cannot drop old trigger decisions", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// list answers a Workflow's decisions, newest first, those before seq when
// it is not 0, of the results and the trigger asked for when any, at most
// limit, and the seq to read on from, 0 at the end.
func (l *decisionLog) list(ctx context.Context, workflow string, before int64, limit int, results []string, trigger string) ([]decision, int64, error) {
	q, args := `SELECT seq, decision FROM decisions WHERE workflow = ? AND at >= ?`, []any{workflow, store.Nanos(l.now().Add(-keepDecisions))}
	if before != 0 {
		q, args = q+` AND seq < ?`, append(args, before)
	}
	if trigger != "" {
		q, args = q+` AND trigger_name = ?`, append(args, trigger)
	}
	if len(results) > 0 {
		q += ` AND result IN (?` + strings.Repeat(`, ?`, len(results)-1) + `)`
		for _, r := range results {
			args = append(args, r)
		}
	}
	out := []decision{}
	err := l.db.Each(ctx, q+` ORDER BY seq DESC LIMIT ?`, append(args, limit+1), func(scan func(...any) error) error {
		var (
			seq int64
			b   string
			d   decision
		)
		if err := scan(&seq, &b); err != nil {
			return err
		}
		if err := json.Unmarshal([]byte(b), &d); err != nil {
			return err
		}
		d.Seq = seq
		out = append(out, d)
		return nil
	})
	if err != nil {
		return nil, 0, err
	}
	if len(out) > limit {
		return out[:limit], out[limit-1].Seq, nil
	}
	return out, 0, nil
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
		writeError(w, http.StatusServiceUnavailable, "triggers_off", triggersOff)
		return
	}
	items, next, err := ev.log.list(r.Context(), strings.ToLower(ref), before, limit, want, trigger)
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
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
