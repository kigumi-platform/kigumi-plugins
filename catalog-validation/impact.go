package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
)

// maxImpact bounds the catalog entities a proposed rule is tried on.
const maxImpact = 20000

// maxImpactNamespaces bounds the namespaces an impact names.
const maxImpactNamespaces = 5

// selected are the refs of the catalog's entities r's match takes in the
// namespaces it checks, as the catalog applies it (as the plugin, so all of
// them), at most maxImpact.
func (s *server) selected(ctx context.Context, r *rule, global bool) (map[string]bool, error) {
	m := r.match
	if !global {
		m.Namespaces = []string{r.namespace}
	}
	out := map[string]bool{}
	cursor := ""
	for len(out) < maxImpact {
		page, err := s.catalog.QueryAsPlugin(ctx, catalog.Select{Selector: m, Limit: 100, Cursor: cursor})
		if err != nil {
			return nil, err
		}
		for _, b := range page.Items {
			if e, err := readEntity(b); err == nil {
				out[e.ref()] = true
			}
		}
		if cursor = page.NextCursor; cursor == "" {
			break
		}
	}
	return out, nil
}

// severityRank orders outcomes: passing (or not checked), a warning, an
// error.
var severityRank = map[string]int{"": 0, "warning": 1, "error": 2}

// impact says what r, a rule a change proposes, would newly fail among the
// catalog's entities once merged in place of old, the catalog's rule by
// its ref (nil for a new one): those that pass now, or fail it with a
// warning that becomes an error. Entities the change has are left out, as
// they are checked as proposed. It is a warning on the rule, so the change
// may still merge: a rule can roll out as a warning first. It names
// counts and namespaces, never entities, since a check's output goes to
// whoever reads the pipeline's log. nil when it fails nothing new.
func (s *server) impact(ctx context.Context, v *validation, old, r *rule, inChange map[string]bool) *problem {
	merged := &validation{cfg: v.cfg, batch: v.batch, envs: v.envs, envsComplete: v.envsComplete, hierarchy: v.hierarchy}
	// The entities listed do not say what they are inside: a rule with
	// within takes those the catalog says its match selects.
	inside := map[*rule]map[string]bool{}
	for _, x := range []*rule{r, old} {
		if x == nil || !x.match.UsesWithin() {
			continue
		}
		refs, err := s.selected(ctx, x, merged.global(x))
		if err != nil {
			return &problem{Severity: "warning", Message: clip("cannot tell what this rule would fail among the catalog's entities: "+err.Error(), maxMessageOut)}
		}
		inside[x] = refs
	}
	outcome := func(r *rule, e *entity) string {
		if r == nil {
			return ""
		}
		if refs, ok := inside[r]; ok && !refs[e.ref()] || !ok && !r.applies(e, merged.global(r)) {
			return ""
		}
		if ok, err := r.check(e, merged.envTier, merged.ancestors); err == nil && ok {
			return ""
		}
		return r.severity
	}
	q := catalog.Query{}
	if !merged.global(r) {
		q.Namespace = r.namespace
	}
	bySeverity, byNamespace := map[string]int{}, map[string]int{}
	tried, complete := 0, true
	for _, kind := range r.kinds {
		q.Kind = kind
		done, err := s.catalog.List(ctx, q, "", func(b json.RawMessage) {
			e, err := readEntity(b)
			if err != nil || inChange[e.ref()] || tried == maxImpact {
				return
			}
			tried++
			if now := outcome(r, e); severityRank[now] > severityRank[outcome(old, e)] {
				bySeverity[now]++
				byNamespace[e.Metadata.Namespace]++
			}
		})
		if err != nil {
			return &problem{Severity: "warning", Message: clip("cannot tell what this rule would fail among the catalog's entities: "+err.Error(), maxMessageOut)}
		}
		complete = complete && done
	}
	n := bySeverity["error"] + bySeverity["warning"]
	if n == 0 {
		return nil
	}
	var sev []string
	if c := bySeverity["error"]; c > 0 {
		sev = append(sev, plural(c, "as an error", "as errors"))
	}
	if c := bySeverity["warning"]; c > 0 {
		sev = append(sev, plural(c, "as a warning", "as warnings"))
	}
	spaces := make([]string, 0, len(byNamespace))
	for ns := range byNamespace {
		spaces = append(spaces, ns)
	}
	slices.SortFunc(spaces, func(a, b string) int { return cmp.Or(byNamespace[b]-byNamespace[a], strings.Compare(a, b)) })
	var where []string
	for _, ns := range spaces[:min(len(spaces), maxImpactNamespaces)] {
		where = append(where, fmt.Sprintf("%d in %s", byNamespace[ns], ns))
	}
	if more := len(spaces) - maxImpactNamespaces; more > 0 {
		where = append(where, plural(more, "more namespace", "more namespaces"))
	}
	msg := fmt.Sprintf("merged, this rule would newly fail %s now in the catalog, %s: %s",
		plural(n, "entity", "entities"), strings.Join(sev, " and "), strings.Join(where, ", "))
	switch {
	case tried == maxImpact:
		msg += fmt.Sprintf("; of the first %d tried, so there may be more", maxImpact)
	case !complete:
		msg += "; the catalog has not read every source, so there may be more"
	}
	if bySeverity["error"] > 0 {
		msg += ". To let their owners fix them first, merge it with severity warning and make it an error later"
	}
	return &problem{Severity: "warning", Message: clip(msg+".", maxMessageOut)} // on the rule itself, so naming no rule
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}
