package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/core"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/running"
)

const (
	validatorCapability = "entity-validator.v1"
	maxValidateBody     = 32 << 20
	maxMessageOut       = 500 // the longest message entity-validator.v1 takes
	maxProblems         = 50  // the most it takes for one entity
	maxTried            = 20  // services a proposed decision is tried on
)

type validated struct {
	Severity string `json:"severity"`
	Message  string `json:"message"`
	Field    string `json:"field,omitempty"`
}

func (s *server) handleValidatedKinds(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"items": []string{acceptanceKind}, "needsCaller": true})
}

// handleValidate checks RiskAcceptances with what applies them. What it
// says of a proposed one can tell which problems a service has, so it says
// that only to who can see them. What it says of the catalog's own is for
// everyone who can read them, so it names no service.
func (s *server) handleValidate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Mode     string            `json:"mode"`
		Entities []json.RawMessage `json:"entities"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxValidateBody)).Decode(&in); err != nil || (in.Mode != "load" && in.Mode != "check") {
		writeError(w, http.StatusBadRequest, "bad_request", `want {"mode": "load" or "check", "entities": [...]}`)
		return
	}
	var mine []*entity
	sent := map[string]json.RawMessage{}
	for i, b := range in.Entities {
		e, err := readEntity(b)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", fmt.Sprintf("entities[%d]: %v", i, err))
			return
		}
		sent[e.ref()] = b
		if e.kindRef() == acceptanceKind {
			mine = append(mine, e)
		}
	}
	items := []map[string]any{}
	if len(mine) > 0 {
		s.metrics.validations.WithLabelValues(in.Mode).Inc()
		found, err := s.validate(r.Context(), mine, sent, in.Mode == "check", r.Header.Get(core.IdentityHeader))
		if err != nil {
			w.Header().Set("Retry-After", strconv.Itoa(int(catalog.DefaultRetry.Seconds())))
			writeError(w, http.StatusServiceUnavailable, "unavailable", "RiskAcceptances can't be checked now: "+err.Error())
			return
		}
		for _, e := range mine {
			var ps []validated
			for _, f := range found[e.ref()] {
				p := validated{"error", f.msg, f.field}
				if f.warning {
					p.Severity = "warning"
				} else if f.stops {
					p.Message += "; it is not applied until this is fixed"
				}
				p.Message = clip(p.Message, maxMessageOut)
				ps = append(ps, p)
			}
			if len(ps) > 0 {
				items = append(items, map[string]any{"ref": e.ref(), "problems": ps[:min(len(ps), maxProblems)]})
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// validate tells what is wrong with each of ents. For the catalog's own it
// goes by what became of them; proposed ones are tried.
func (s *server) validate(ctx context.Context, ents []*entity, sent map[string]json.RawMessage, proposed bool, identity string) (map[string][]finding, error) {
	have, err := s.snapshot(ctx)
	if err != nil {
		return nil, err
	}
	applied, err := s.acceptances(ctx)
	if err != nil {
		return nil, err
	}
	groups, err := s.catalog.Outline(ctx, "", nil, "group")
	if err != nil {
		return nil, err
	}
	who := &belongs{groups: groupsOf(groups), selects: s.selects, owners: func(ctx context.Context, ref string) ([]string, bool, error) {
		return s.ownersOf(ctx, &have, sent, ref)
	}}
	out, all := map[string][]finding{}, maps.Clone(applied)
	c, today := s.config(), dayOf(s.now())
	for _, e := range ents {
		a, fs := readAcceptance(e, c, today)
		delete(all, e.ref())
		if a != nil && !stopped(fs) {
			was := applied[a.Ref]
			if was != nil && was.terms() == a.terms() {
				a.Since = was.Since
			}
			if !proposed && was != nil && a.Spec.AppliesTo.Match != nil && mustJSON(was.Spec) == mustJSON(a.Spec) {
				a.Entities = was.Entities // as the catalog loads, nothing is searched again
			} else {
				more, err := who.resolve(ctx, a)
				if err != nil {
					return nil, err
				}
				fs = append(fs, more...)
			}
			if !a.over(today) {
				all[a.Ref] = a
			}
		}
		out[e.ref()] = fs
	}
	var w *world
	for _, e := range ents {
		a := all[e.ref()]
		if a == nil {
			continue
		}
		add := func(f finding) { out[a.Ref] = append(out[a.Ref], f) }
		if a.Spec.AppliesTo.Match != nil && proposed {
			add(finding{field: "spec.appliesTo.match", warning: true, msg: fmt.Sprintf("it is for %d of the catalog's entities", len(a.Entities))})
		}
		for _, ref := range slices.Sorted(maps.Keys(all)) {
			if b := all[ref]; ref != a.Ref && strings.EqualFold(b.Spec.Problem, a.Spec.Problem) && slices.ContainsFunc(a.Entities, func(of string) bool { return slices.Contains(b.Entities, of) }) {
				add(finding{field: "spec.problem", warning: true, msg: "there is already a decision about it: " + ref})
				break
			}
		}
		see := map[string]bool{}
		if proposed {
			if see, err = s.canSee(ctx, identity, a.Entities[:min(len(a.Entities), maxAccepted)]); err != nil {
				return nil, fmt.Errorf("permissions can't be checked: %w", err)
			}
			if len(see) < len(a.Entities) {
				add(finding{field: "spec.appliesTo", warning: true, msg: fmt.Sprintf("whether it counts was tried only where you have %s, on %d of %d", s.permRead(), len(see), len(a.Entities))})
			}
		}
		results, tried := map[string]map[string]outcome{}, true
		if proposed {
			if w == nil {
				tiers, _ := s.tiers.Load(ctx)
				if tiers == nil {
					return nil, errors.New("the catalog has not listed the Environments yet")
				}
				w = newWorld(have, have.asMap(), tiers, all, c, s.lists.Load(), s.now())
				w.problems = s.problems
				w.clocks = func(ctx context.Context, place string) (map[string]*clock, error) {
					cs, _, err := s.clocks(ctx, place)
					return cs, err
				}
			}
			done := map[string]bool{}
			for _, ref := range a.Entities {
				if !see[ref] {
					tried = false
					continue
				}
				if k := have.entities[ref]; k != nil && k.parent != "" {
					ref = k.parent
				}
				if done[ref] {
					continue
				}
				if len(done) == maxTried {
					tried = false
					break
				}
				done[ref] = true
				ks, err := w.work(ctx, ref)
				if err != nil {
					return nil, err
				}
				for _, k := range ks {
					results[k.entity] = k.standing.Outcomes
				}
			}
		} else {
			tried = applied[a.Ref] != nil
			for _, ref := range a.Entities {
				if k := have.entities[ref]; k != nil && k.standing != nil {
					results[ref] = k.standing.Outcomes
				} else if !strings.HasPrefix(ref, "repository:") {
					tried = false // nobody has looked yet
				}
			}
		}
		about, short, not := false, 0, map[string]int{}
		for _, ref := range a.Entities {
			o, ok := results[ref][a.Ref]
			if !ok || proposed && !see[ref] {
				continue
			}
			about = true
			switch {
			case proposed:
				if msg := o.tell(ref, a, c); msg != "" {
					add(finding{field: "spec", msg: msg})
				}
			case o.Why != "":
				not[o.Why]++
			case o.Ends != 0 && o.Ends < a.Until:
				short++
			}
		}
		for _, why := range slices.Sorted(maps.Keys(not)) {
			add(finding{field: "spec", msg: fmt.Sprintf("it isn't applied in %d of the %d it is for: %s", not[why], len(a.Entities), whys[why])})
		}
		if short > 0 {
			add(finding{field: "spec.until", warning: true, msg: fmt.Sprintf("in %d of the %d it is for it ends earlier, because the problem is more urgent there", short, len(a.Entities))})
		}
		if !about && tried && len(a.Entities) > 0 {
			add(finding{field: "spec.problem", warning: true, msg: "nothing it is for has this problem now; check the id, the packages and the files, or remove it"})
		}
	}
	return out, nil
}

var levelTitles = [...]string{later: "Later", plan: "Plan", fixSoon: "Fix soon", fixNow: "Fix now"}

// whys say why a decision doesn't count, to anyone.
var whys = map[string]string{
	whyPlatform: "only administrators can decide about a problem this urgent, in one of the plugin's globalNamespaces",
	whyFiles:    "the problem is in a file, so name it in files",
	whyLate:     "a risk this urgent can't be accepted for so long, and its days are over",
}

func (s *server) permRead() string { return s.name + ".finding.read" }

// permImages is for a job that scans everything, so it is on nothing in
// particular.
func (s *server) permImages() string { return s.name + ".image.read" }

// canSee are those of refs whose problems the caller can see: none for a
// check that nobody asked for.
func (s *server) canSee(ctx context.Context, identity string, refs []string) (map[string]bool, error) {
	out := map[string]bool{}
	if identity == "" || len(refs) == 0 {
		return out, nil
	}
	checks := make([]authz.Check, len(refs))
	for i, ref := range refs {
		checks[i] = s.mayRead(ref)
	}
	allow, err := s.authz.AllowedBatch(ctx, identity, checks)
	if err != nil {
		return nil, err
	}
	for i, ref := range refs {
		if allow[i] {
			out[ref] = true
		}
	}
	return out, nil
}

// tell says what is different for ref from what a says, "" for nothing.
func (o outcome) tell(ref string, a *acceptance, c *config) string {
	switch o.Why {
	case whyPlatform:
		return fmt.Sprintf("the problem is %s in %s, where only administrators can decide, in one of the plugin's globalNamespaces; it isn't applied there", levelTitles[o.Level], ref)
	case whyFiles:
		return fmt.Sprintf("in %s the problem is in a file: name it in files, so that the same mistake elsewhere still counts; it isn't applied there", ref)
	case whyLate:
		return fmt.Sprintf("the problem is %s in %s, where a risk can be accepted for %d days; they were over on %s, so it counts again", levelTitles[o.Level], ref, c.acceptFor()[o.Level], o.Ends)
	}
	if o.Ends != 0 && o.Ends < a.Until {
		return fmt.Sprintf("the problem is %s in %s, where a risk can be accepted for %d days, so only until %s", levelTitles[o.Level], ref, c.acceptFor()[o.Level], o.Ends)
	}
	return ""
}

// ownersOf are ref's: as sent with it, as last looked at, or as the catalog
// has it.
func (s *server) ownersOf(ctx context.Context, have *records, sent map[string]json.RawMessage, ref string) ([]string, bool, error) {
	b := sent[ref]
	if k := have.entities[ref]; b == nil && k != nil {
		if p := have.entities[k.parent]; len(k.owners) == 0 && p != nil {
			return p.owners, true, nil
		}
		return k.owners, true, nil
	}
	if b == nil {
		var err error
		if b, err = s.catalog.ReadAsPlugin(ctx, ref); errors.Is(err, catalog.ErrNotFound) {
			return nil, false, nil
		} else if err != nil {
			return nil, false, err
		}
	}
	t, r, err := running.Read(b)
	switch {
	case err != nil:
		return nil, false, err
	case r != nil:
		return r.Owners, true, nil
	case t == nil:
		return nil, false, nil
	case len(t.Owners) == 0 && t.Parent != "" && t.Parent != ref:
		return s.ownersOf(ctx, have, sent, t.Parent)
	}
	return t.Owners, true, nil
}
