package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/timezone"
)

// A schedule paused through kigumi is an override, as in an incident, not
// configuration: Dagu keeps whether a DAG's schedule is paused, apart from
// the DAG file, and the plugin asks it once, never setting it again. What
// Dagu does not keep, who paused it, when, why and until when, the plugin
// keeps in pauses.json, and resumes the schedule at its until, unless it
// was resumed since: a pause it finds resumed, in kigumi or in Dagu, it
// forgets, so it resumes only its own.

const (
	pausesFileName = "pauses.json"
	maxPauseReason = 500
	// maxStatusMessage is entity-status.v1's limit of a message.
	maxStatusMessage = 500
	maxPauseFor      = 90 * 24 * time.Hour
	// pauseStale is how long a pause without until may last before its
	// status warns that it has no end.
	pauseStale = 7 * 24 * time.Hour
	// resumeEvery is how often pauses past their until are looked for, on
	// top of each one's own until, for one Dagu could not resume then;
	// resumeOverdue how late one may be before its status warns.
	resumeEvery   = 30 * time.Second
	resumeOverdue = 2 * time.Minute
)

// pauseRecord is one DAG's pause, as kigumi made it.
type pauseRecord struct {
	By     string     `json:"by"` // a user ref, such as user:default/alice
	At     time.Time  `json:"at"`
	Reason string     `json:"reason"`
	Until  *time.Time `json:"until,omitempty"`
}

// pause is workflow.v1's Pause.
type pause struct {
	Outside bool       `json:"outside"`
	By      string     `json:"by,omitempty"`
	At      *time.Time `json:"at,omitempty"`
	Reason  string     `json:"reason,omitempty"`
	Until   *time.Time `json:"until,omitempty"`
}

// pauses keeps the pauses by DAG, in pauses.json.
type pauses struct {
	path string

	mu sync.Mutex
	m  map[string]pauseRecord
	// kept tells resumePauses of a pause kept, whose until may come first.
	kept chan struct{}
}

func openPauses(dir string) (*pauses, error) {
	p := &pauses{path: filepath.Join(dir, pausesFileName), m: map[string]pauseRecord{}, kept: make(chan struct{}, 1)}
	b, err := os.ReadFile(p.path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return p, nil
	case err != nil:
		return nil, err
	}
	if err := json.Unmarshal(b, &p.m); err != nil {
		return nil, fmt.Errorf("%s: %w", p.path, err)
	}
	if p.m == nil {
		p.m = map[string]pauseRecord{}
	}
	return p, nil
}

// get is dag's pause, if kigumi made one. A nil pauses has none.
func (p *pauses) get(dag string) (pauseRecord, bool) {
	if p == nil {
		return pauseRecord{}, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	r, ok := p.m[dag]
	return r, ok
}

// set keeps dag's pause.
func (p *pauses) set(dag string, r pauseRecord) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	old, had := p.m[dag]
	p.m[dag] = r
	if err := p.save(); err != nil {
		if had {
			p.m[dag] = old
		} else {
			delete(p.m, dag)
		}
		return err
	}
	select {
	case p.kept <- struct{}{}:
	default:
	}
	return nil
}

// next is the earliest until of the pauses after now, if any.
func (p *pauses) next(now time.Time) (time.Time, bool) {
	if p == nil {
		return time.Time{}, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	var at time.Time
	for _, r := range p.m {
		if r.Until != nil && r.Until.After(now) && (at.IsZero() || r.Until.Before(at)) {
			at = *r.Until
		}
	}
	return at, !at.IsZero()
}

// keptSignal is p.kept, nil (never ready) for a nil pauses.
func (p *pauses) keptSignal() <-chan struct{} {
	if p == nil {
		return nil
	}
	return p.kept
}

// forget drops dag's pause; answers whether there was one. A nil pauses
// has none.
func (p *pauses) forget(dag string) (bool, error) {
	if p == nil {
		return false, nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	old, had := p.m[dag]
	if !had {
		return false, nil
	}
	delete(p.m, dag)
	if err := p.save(); err != nil {
		p.m[dag] = old
		return true, err
	}
	return true, nil
}

// due are the DAGs whose pause has an until at or before now.
func (p *pauses) due(now time.Time) map[string]pauseRecord {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	out := map[string]pauseRecord{}
	for dag, r := range p.m {
		if r.Until != nil && !r.Until.After(now) {
			out[dag] = r
		}
	}
	return out
}

// save writes the pauses, whole or not at all; p.mu is held.
func (p *pauses) save() error {
	b, err := json.Marshal(p.m)
	if err != nil {
		return err
	}
	tmp := p.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p.path)
}

// pauseOf is the Pause of dag's paused schedule: kigumi's, or one made
// outside it.
func (s *server) pauseOf(dag string) *pause {
	r, ok := s.pauses.get(dag)
	if !ok {
		return &pause{Outside: true}
	}
	at := r.At
	return &pause{By: r.By, At: &at, Reason: r.Reason, Until: r.Until}
}

// pauseRequest is suspendTrigger's body.
type pauseRequest struct {
	Suspended *bool      `json:"suspended"`
	Reason    *string    `json:"reason"`
	Until     *time.Time `json:"until"`
}

// check refuses a request workflow.v1 does not take: a pause needs a
// reason and may take an until up to maxPauseFor ahead; a resume takes
// neither.
func (q *pauseRequest) check(now time.Time) error {
	switch {
	case q.Suspended == nil:
		return errors.New("the body must be {suspended, reason, until}")
	case !*q.Suspended && (q.Reason != nil || q.Until != nil):
		return errors.New("a resume takes no reason or until")
	case !*q.Suspended:
		return nil
	case q.Reason == nil || strings.TrimSpace(*q.Reason) == "":
		return errors.New("reason: say why it is paused, for the workflow's team")
	case utf8.RuneCountInString(*q.Reason) > maxPauseReason:
		return fmt.Errorf("reason: at most %d characters", maxPauseReason)
	case q.Until != nil && !q.Until.After(now):
		return errors.New("until: a time ahead is required")
	case q.Until != nil && q.Until.After(now.Add(maxPauseFor)):
		return errors.New("until: at most 90 days ahead")
	}
	return nil
}

// resumePauses resumes, until ctx ends, each schedule paused through
// kigumi when its until comes, and every resumeEvery those Dagu could not
// resume then. A pause kept meanwhile has it look again at what comes
// first.
func (s *server) resumePauses(ctx context.Context) {
	for {
		s.resumeDue(ctx)
		wait := resumeEvery
		// One already due was not resumed: it waits for the next round.
		if at, ok := s.pauses.next(s.now()); ok {
			wait = min(wait, at.Sub(s.now()))
		}
		select {
		case <-ctx.Done():
			return
		case <-s.pauses.keptSignal():
		case <-time.After(wait):
		}
	}
}

// resumeDue resumes the schedules whose pause is due. One Dagu cannot be
// asked about now is tried at the next round; its status says it is late.
func (s *server) resumeDue(ctx context.Context) {
	c := s.cfg.Load()
	if c == nil {
		return
	}
	for dag, r := range s.pauses.due(s.now()) {
		d, code, err := s.describe(ctx, &call{cfg: c, dag: dag})
		switch {
		case code == http.StatusNotFound:
			s.pauses.forget(dag)
			continue
		case err != nil:
			slog.Warn("cannot resume a workflow schedule at its until yet; trying again", "dag", dag, "until", r.Until, "err", err)
			continue
		}
		if t := d.trigger(); t == nil || !t.Suspended {
			s.pauses.forget(dag) // resumed since, or no schedule any more
			continue
		}
		if cur, ok := s.pauses.get(dag); !ok || !cur.At.Equal(r.At) {
			continue // paused again since: that pause's until holds
		}
		status, msg, err := s.dagu(ctx, c, http.MethodPost, "/api/v1/dags/"+url.PathEscape(dag)+"/suspend", map[string]bool{"suspend": false}, nil)
		if err != nil || status != http.StatusOK {
			slog.Warn("cannot resume a workflow schedule at its until yet; trying again", "dag", dag, "until", r.Until, "status", status, "msg", msg, "err", err)
			continue
		}
		if _, err := s.pauses.forget(dag); err != nil {
			slog.Error("cannot forget a resumed pause", "dag", dag, "err", err)
		}
		slog.Info("schedule changed", "suspended", false, "by", "until", "pausedBy", r.By, "dag", dag)
		for _, e := range s.workflowsOf(ctx, dag) {
			if err := s.tellTrigger(ctx, &e, dag, false, "", false); err != nil {
				slog.Warn("cannot tell of a schedule changed", "err", err)
			}
		}
		s.triggerChanged(ctx, dag, false, "")
		s.kickStatus(ctx)
	}
}

// pauseMessage is the Scheduled condition's message and severity for
// dag's paused schedule.
func (s *server) pauseMessage(dag string) (string, string) {
	r, ok := s.pauses.get(dag)
	if !ok {
		return "Its schedule is paused in Dagu, outside kigumi, so it runs only when started manually", catalog.SeverityInfo
	}
	who := strings.TrimPrefix(strings.TrimPrefix(r.By, "user:"), "default/")
	msg := "Paused by " + who + " at " + timezone.Format(r.At, timezone.Org())
	severity := catalog.SeverityInfo
	now := s.now()
	switch {
	case r.Until == nil:
		msg += ", with no end set"
		if now.Sub(r.At) > pauseStale {
			severity = catalog.SeverityWarning
		}
	case now.After(r.Until.Add(resumeOverdue)):
		msg += ", to resume at " + timezone.Format(*r.Until, timezone.Org()) + ", but it hasn't resumed yet"
		severity = catalog.SeverityWarning
	default:
		msg += " until " + timezone.Format(*r.Until, timezone.Org())
	}
	msg += ": " + r.Reason
	if utf8.RuneCountInString(msg) > maxStatusMessage {
		msg = string([]rune(msg)[:maxStatusMessage-1]) + "…"
	}
	return msg, severity
}
