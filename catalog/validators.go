package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"time"
)

// entity-validator.v1: plugins that own kinds check what the entity
// contract cannot, such as a policy routing to another group's webhook. The
// catalog loads every entity the contract allows and shows what the
// validators say against those entities, with its own problems; it never
// refuses an entity for them. catalog.v1 check asks them too, so a
// pipeline fails before the files merge.

const (
	validatorCapability = "entity-validator.v1"
	validateTimeout     = 15 * time.Second
	validateEvery       = time.Minute // validators' own state changes too
	validateBatch       = 1000
	maxValidateAnswer   = 16 << 20
)

// validateSoon is when to validate again after a validator was still
// starting; a variable for tests.
var validateSoon = 5 * time.Second

// validated is what the validators last said of the catalog's entities.
type validated struct {
	problems []Problem
}

// validatorProblem is one problem a validator reports.
type validatorProblem struct {
	Severity string `json:"severity"`
	Message  string `json:"message"`
	Field    string `json:"field,omitempty"`
	Rule     string `json:"rule,omitempty"`
}

// text is the problem in one line, as a check reports it: what, where and
// who says so.
func (p validatorProblem) text(ref, plugin string) string {
	msg := ref + ": "
	if p.Field != "" {
		msg += p.Field + ": "
	}
	by := plugin
	if p.Rule != "" {
		by += ", rule " + p.Rule
	}
	return msg + p.Message + " (" + by + ")"
}

// problem is p in the catalog's problems, of the entity e.
func (p validatorProblem) problem(e *Entity, plugin string) Problem {
	return Problem{Source: e.Source, Line: e.Line, Severity: cmp.Or(p.Severity, "error"), Message: p.Message,
		Entity: e.Ref(), Field: p.Field, Plugin: plugin, Rule: p.Rule}
}

// problems are x's problems and what the validators last said of its
// entities.
func (s *server) problems(x *index) []Problem {
	v := s.validated.Load()
	if v == nil || len(v.problems) == 0 {
		return x.problems
	}
	out := slices.Clip(x.problems)
	for _, p := range v.problems {
		if p.Entity == "" || x.byRef[p.Entity] != nil {
			out = append(out, p)
		}
	}
	return out
}

// validateLoop asks the validators about the current index whenever a new
// one is published (kick) and every validateEvery, until ctx ends.
func (s *server) validateLoop(ctx context.Context, kick <-chan struct{}) {
	t := time.NewTimer(validateEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-kick:
		case <-t.C:
		}
		next := validateEvery
		if x := s.index(); x != nil {
			probs, starting := s.validateIndex(ctx, x)
			if ctx.Err() == nil {
				s.validated.Store(&validated{probs})
				s.countIndex(s.index())
			}
			if starting {
				next = validateSoon
			}
		}
		t.Reset(next)
	}
}

// validateIndex asks every validator about the entities of its kinds. One
// still starting is left for a moment later (starting), not reported.
func (s *server) validateIndex(ctx context.Context, x *index) (out []Problem, starting bool) {
	vs, err := s.listValidators(ctx)
	if err != nil {
		slog.WarnContext(ctx, "cannot list entity validators", "err", err)
		return []Problem{loadError("", 0, "cannot list entity validators: "+err.Error(), "")}, false
	}
	for _, v := range vs {
		name := v.Name
		if v.Status == "starting" {
			starting = true
			continue
		}
		got, err := s.runValidator(ctx, name, "load", x.entities, func(e *Entity) []string { return e.ancestors })
		result := "success"
		if err != nil {
			result = "error"
		}
		if ctx.Err() == nil {
			s.validatorRuns.WithLabelValues(name, result).Inc()
		}
		if err != nil {
			slog.WarnContext(ctx, "entity validator unavailable", "validator", name, "err", err)
			out = append(out, loadError("", 0, "entity validator "+name+" unavailable: "+err.Error(), ""))
			continue
		}
		for _, e := range x.entities {
			for _, p := range got[e.Ref()] {
				out = append(out, p.problem(e, name))
			}
		}
	}
	return out, starting
}

// runValidator sends name the entities of the kinds it validates, in
// batches, and answers its problems by ref.
//
// With them goes what each entity is inside, at any depth (ancestors), by
// ref, which an entity's JSON does not say, for rules that ask (within):
// those its ancestors field has, or, for proposed entities, ancestors
// answers.
func (s *server) runValidator(ctx context.Context, name, mode string, ents []*Entity, ancestors func(*Entity) []string) (map[string][]validatorProblem, error) {
	ctx, cancel := context.WithTimeout(ctx, validateTimeout)
	defer cancel()
	base := "/_kigumi/cap/" + validatorCapability + "@" + url.PathEscape(name)
	var kinds struct {
		Items []string `json:"items"`
	}
	if err := s.coreJSON(ctx, http.MethodGet, base+"/kinds", nil, &kinds); err != nil {
		return nil, err
	}
	var mine []*Entity
	for _, e := range ents {
		if slices.Contains(kinds.Items, e.KindRef()) {
			mine = append(mine, e)
		}
	}
	out := map[string][]validatorProblem{}
	for len(mine) > 0 {
		batch := mine[:min(len(mine), validateBatch)]
		mine = mine[len(batch):]
		var ans struct {
			Items []struct {
				Ref      string             `json:"ref"`
				Problems []validatorProblem `json:"problems"`
			} `json:"items"`
		}
		anc := map[string][]string{}
		for _, e := range batch {
			if a := ancestors(e); len(a) > 0 {
				anc[e.Ref()] = a
			}
		}
		if err := s.coreJSON(ctx, http.MethodPost, base+"/validate", map[string]any{"mode": mode, "entities": batch, "ancestors": anc}, &ans); err != nil {
			return nil, err
		}
		for _, it := range ans.Items {
			out[it.Ref] = append(out[it.Ref], it.Problems...)
		}
	}
	return out, nil
}

// validatorInfo is an entity-validator.v1 or entity-defaults.v1 provider
// as core lists it.
type validatorInfo struct {
	Name   string `json:"name"`
	Status string `json:"status"`
}

// listValidators asks core for the entity-validator.v1 providers.
func (s *server) listValidators(ctx context.Context) ([]validatorInfo, error) {
	return s.listProviders(ctx, validatorCapability)
}

// listProviders asks core for the providers of capability, in its order.
func (s *server) listProviders(ctx context.Context, capability string) ([]validatorInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, listTimeout)
	defer cancel()
	var out struct {
		Items []validatorInfo `json:"items"`
	}
	if err := s.coreJSON(ctx, http.MethodGet, "/_kigumi/providers/"+capability, nil, &out); err != nil {
		return nil, err
	}
	var vs []validatorInfo
	for _, it := range out.Items {
		if it.Name != "" && !slices.ContainsFunc(vs, func(v validatorInfo) bool { return v.Name == it.Name }) {
			vs = append(vs, it)
		}
	}
	return vs, nil
}

// coreJSON calls core as the plugin, with body as JSON when not nil, and
// reads a 200 answer into v.
func (s *server) coreJSON(ctx context.Context, method, path string, body, v any) error {
	if s.sourceCore == "" {
		return errors.New("KIGUMI_CORE is not set")
	}
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, s.sourceCore+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+s.coreToken)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := s.sourceClient.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxValidateAnswer+1))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return answerError(resp.StatusCode, raw)
	}
	if len(raw) > maxValidateAnswer {
		return fmt.Errorf("answer larger than %d MiB", maxValidateAnswer>>20)
	}
	return json.Unmarshal(raw, v)
}

// kickValidation asks the validate loop to run soon; a run already asked
// for is enough.
func kickValidation(kick chan struct{}) {
	select {
	case kick <- struct{}{}:
	default:
	}
}
