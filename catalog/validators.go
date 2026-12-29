package main

import (
	"cmp"
	"context"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/core"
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

// validateSoon is when to validate again after a validator was still starting
// or gave no answer, twice as long each time it goes on, up to
// validateEvery; a variable for tests.
var validateSoon = 5 * time.Second

// validated is what the validators last said of the catalog's entities.
type validated struct {
	problems []Problem
	of       *index    // the index they were asked about
	all      bool      // every validator answered
	at       time.Time // when
}

// seen reports whether the validators were asked about the entity ref names.
func (v *validated) seen(ref string) bool { return v.of != nil && v.of.byRef[ref] != nil }

// keepValidated keeps what the validators said of x's entities.
func (s *server) keepValidated(x *index, probs []Problem, all bool) {
	s.validated.Store(&validated{problems: probs, of: x, all: all, at: time.Now()})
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
	soon := validateSoon
	for {
		select {
		case <-ctx.Done():
			return
		case <-kick:
		case <-t.C:
		}
		next := validateEvery
		if x := s.index(); x != nil {
			probs, again := s.validateIndex(ctx, x)
			if ctx.Err() == nil {
				s.keepValidated(x, probs, !again)
				s.countIndex(s.index())
				if !again {
					s.tellFacts(x)
				}
			}
			if again {
				next = soon
				soon = min(2*soon, validateEvery)
			} else {
				soon = validateSoon
			}
		}
		t.Reset(next)
	}
}

// validateIndex asks every validator about the entities of its kinds. again
// is whether to ask soon again: one is still starting, which is not
// reported, or gave no answer, which is.
func (s *server) validateIndex(ctx context.Context, x *index) (out []Problem, again bool) {
	vs, err := s.listValidators(ctx)
	if err != nil {
		slog.WarnContext(ctx, "cannot list entity validators", "err", err)
		return []Problem{loadError("", 0, "cannot list entity validators: "+err.Error(), "")}, true
	}
	for _, v := range vs {
		name := v.Name
		if v.Status == "starting" {
			again = true
			continue
		}
		got, err := s.runValidator(ctx, name, "load", "", x.entities, func(e *Entity) []string { return e.ancestors })
		result := "success"
		if err != nil {
			result = "error"
		}
		if ctx.Err() == nil {
			s.validatorRuns.WithLabelValues(name, result).Inc()
		}
		if err != nil {
			again = true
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
	return out, again
}

// runValidator sends name the entities of the kinds it validates, in
// batches, and answers its problems by ref.
//
// With them goes what each entity is inside, at any depth (ancestors), by
// ref, which an entity's JSON does not say, for rules that ask (within):
// those its ancestors field has, or, for proposed entities, ancestors
// answers.
//
// identity is the person who asked for a check, "" for none. Only a
// validator that asks for the caller is called for them, so the others get
// nothing they could act with.
func (s *server) runValidator(ctx context.Context, name, mode, identity string, ents []*Entity, ancestors func(*Entity) []string) (map[string][]validatorProblem, error) {
	ctx, cancel := context.WithTimeout(ctx, validateTimeout)
	defer cancel()
	var kinds struct {
		Items       []string `json:"items"`
		NeedsCaller bool     `json:"needsCaller"`
	}
	if err := s.askJSON(ctx, core.Path(validatorCapability, name, "/kinds"), "", nil, &kinds); err != nil {
		return nil, err
	}
	if !kinds.NeedsCaller {
		identity = ""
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
		if err := s.askJSON(ctx, core.Path(validatorCapability, name, "/validate"), identity, map[string]any{"mode": mode, "entities": batch, "ancestors": anc}, &ans); err != nil {
			return nil, err
		}
		for _, it := range ans.Items {
			out[it.Ref] = append(out[it.Ref], it.Problems...)
		}
	}
	return out, nil
}

// listValidators asks core for the entity-validator.v1 providers.
func (s *server) listValidators(ctx context.Context) ([]core.Provider, error) {
	return s.listProviders(ctx, validatorCapability)
}

// listProviders asks core for the providers of capability, in its order.
func (s *server) listProviders(ctx context.Context, capability string) ([]core.Provider, error) {
	ctx, cancel := context.WithTimeout(ctx, listTimeout)
	defer cancel()
	ps, err := s.sourceCalls().Providers(ctx, capability, "")
	return ps, answerError(err)
}

// askJSON asks a validator or defaults provider, for the person identity is
// of, or as the catalog without one: a GET, or with body a POST, which
// changes nothing there, so it may be asked twice.
func (s *server) askJSON(ctx context.Context, path, identity string, body, v any) error {
	r := core.Request{Path: path, Identity: identity, MaxAnswer: maxValidateAnswer}
	if body != nil {
		r.Method, r.Body, r.Repeatable = http.MethodPost, body, true
	}
	return tooLarge(answerError(s.sourceCalls().JSON(ctx, r, v)), maxValidateAnswer)
}

// kickValidation asks the validate loop to run soon; a run already asked
// for is enough.
func kickValidation(kick chan struct{}) {
	select {
	case kick <- struct{}{}:
	default:
	}
}
