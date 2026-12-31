package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/findings"
	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

// The company's own decisions about problems: RiskAcceptance entities.

const acceptanceKind = "riskacceptance.security.kigumi"

// The limits of the kind, as its schema states them.
const (
	maxAccepted = 50 // packages, files and entities, of each
	maxReason   = 500
	maxLink     = 500
)

var (
	problemRE   = regexp.MustCompile(`^[^*\s]([^*]{0,254}[^*\s])?$`)
	packageRE   = regexp.MustCompile(`^pkg:[^@?#*]+/[^@?#*]+$`)
	fileRE      = regexp.MustCompile(`^[^/*][^*]*$`)
	acceptKinds = []string{"component", "instance", "resource", "repository"}
)

const (
	acceptRisk    = "acceptRisk"
	notAffected   = "notAffected"
	falsePositive = "falsePositive"
)

var decisions = []string{acceptRisk, notAffected, falsePositive}

// entity is an entity as catalog.v1 answers it: what the plugin reads of it.
type entity struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Metadata   struct {
		Name      string `json:"name"`
		Namespace string `json:"namespace"`
	} `json:"metadata"`
	Spec json.RawMessage `json:"spec"`
}

func readEntity(b json.RawMessage) (*entity, error) {
	e := &entity{}
	if err := json.Unmarshal(b, e); err != nil {
		return nil, err
	}
	if e.Metadata.Name == "" || e.Metadata.Namespace == "" {
		return nil, errors.New("an entity without a name or namespace")
	}
	return e, nil
}

func (e *entity) kindRef() string { return catalogspec.KindRefOf(e.APIVersion, e.Kind) }

func (e *entity) ref() string {
	return strings.ToLower(e.kindRef() + ":" + e.Metadata.Namespace + "/" + e.Metadata.Name)
}

type acceptanceSpec struct {
	Owner     string   `json:"owner"`
	Problem   string   `json:"problem"`
	Packages  []string `json:"packages,omitempty"`
	Files     []string `json:"files,omitempty"`
	AppliesTo struct {
		Entities []string           `json:"entities,omitempty"`
		Match    *entitymatch.Match `json:"match,omitempty"`
	} `json:"appliesTo"`
	Decision string `json:"decision"`
	Reason   string `json:"reason"`
	Until    string `json:"until,omitempty"`
	Link     string `json:"link,omitempty"`
}

// acceptance is a RiskAcceptance as it is applied, and as the database
// keeps it.
type acceptance struct {
	Ref  string         `json:"ref"`
	Spec acceptanceSpec `json:"spec"`
	// Global says that it is in one of globalNamespaces, so it can be for
	// anything.
	Global   bool     `json:"global,omitempty"`
	Entities []string `json:"entities"` // what it is for, sorted
	Since    day      `json:"since"`    // from which day it was taken as it is
	Until    day      `json:"until,omitempty"`
}

// terms are what makes it another decision, for which the days start again.
func (a *acceptance) terms() string {
	b, _ := json.Marshal([]any{a.Spec.Owner, a.Spec.Problem, a.Spec.Packages, a.Spec.Files, a.Spec.Decision, a.Until, a.Global})
	return string(b)
}

func (a *acceptance) over(today day) bool { return a.Until != 0 && a.Until < today }

// finding is something wrong with a RiskAcceptance.
type finding struct {
	field, msg string
	warning    bool
	stops      bool // it isn't applied at all
}

func parseDay(s string) (day, error) {
	t, err := time.Parse(time.DateOnly, s)
	if err != nil {
		return 0, err
	}
	return dayOf(t), nil
}

// readAcceptance reads a RiskAcceptance by itself. It is nil when nothing
// of it can be read.
func readAcceptance(e *entity, c *config, today day) (*acceptance, []finding) {
	a := &acceptance{Ref: e.ref(), Global: slices.Contains(c.GlobalNamespaces, e.Metadata.Namespace), Since: today}
	dec := json.NewDecoder(bytes.NewReader(e.Spec))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&a.Spec); err != nil {
		return nil, []finding{{field: "spec", msg: strings.TrimPrefix(err.Error(), "json: "), stops: true}}
	}
	sp := &a.Spec
	var out []finding
	bad := func(field, format string, args ...any) {
		out = append(out, finding{field: field, msg: fmt.Sprintf(format, args...), stops: true})
	}
	if owner, err := catalogspec.ParseRef(sp.Owner, "group"); err != nil || sp.Owner == "" {
		bad("spec.owner", "a group, or a user such as user:alice, who answers for the decision")
	} else {
		sp.Owner = strings.ToLower(owner)
	}
	if !problemRE.MatchString(sp.Problem) {
		bad("spec.problem", "one problem, such as CVE-2027-1234 or the id of a tool's rule; there is no wildcard")
	}
	for i, p := range sp.Packages {
		if !packageRE.MatchString(p) {
			bad(fmt.Sprintf("spec.packages[%d]", i), "a package URL without a version, such as pkg:deb/debian/xz-utils")
		}
	}
	for i, f := range sp.Files {
		if !fileRE.MatchString(f) || slices.Contains(strings.Split(f, "/"), "..") {
			bad(fmt.Sprintf("spec.files[%d]", i), "a file from the root of the Repository, or a folder that ends in /")
		}
	}
	if max(len(sp.Packages), len(sp.Files), len(sp.AppliesTo.Entities)) > maxAccepted {
		bad("spec", "at most %d packages, files and entities", maxAccepted)
	}
	if !slices.Contains(decisions, sp.Decision) {
		bad("spec.decision", "one of %s", strings.Join(decisions, ", "))
	}
	if strings.TrimSpace(sp.Reason) == "" {
		bad("spec.reason", "say why, for whoever looks at it later")
	}
	if sp.Link != "" && !strings.HasPrefix(sp.Link, "https://") {
		bad("spec.link", "an https address")
	}
	switch until, err := parseDay(sp.Until); {
	case sp.Until == "" && sp.Decision == acceptRisk:
		bad("spec.until", "a risk is accepted until a day, so that someone looks at it again")
	case sp.Until == "":
	case err != nil:
		bad("spec.until", "a day, such as 2027-03-31")
	default:
		a.Until = until
		most := slices.Max(c.acceptFor())
		if a.over(today) {
			out = append(out, finding{field: "spec.until", warning: true, msg: "it has ended, so the problem counts again: remove it, or give it a later day if it is still needed"})
		} else if sp.Decision == acceptRisk && int(until-today) > most {
			bad("spec.until", "a risk can be accepted for at most %d days, so until %s", most, today+day(most))
		}
	}
	switch m := sp.AppliesTo.Match; {
	case (m == nil) == (len(sp.AppliesTo.Entities) == 0):
		bad("spec.appliesTo", "either entities or match")
	case m != nil:
		if err := checkMatch(m); err != nil {
			bad("spec.appliesTo.match", "%v", err)
		}
	default:
		for i, s := range sp.AppliesTo.Entities {
			ref, err := catalogspec.ParseRef(s, "component")
			ref = strings.ToLower(ref)
			if kind, _, _ := strings.Cut(ref, ":"); err != nil || !slices.Contains(acceptKinds, kind) {
				bad(fmt.Sprintf("spec.appliesTo.entities[%d]", i), "a Component, Instance, Resource or Repository")
				continue
			}
			sp.AppliesTo.Entities[i] = ref
		}
	}
	return a, out
}

func checkMatch(m *entitymatch.Match) error {
	if len(m.Kinds) == 0 {
		return errors.New("kinds: needed")
	}
	for _, k := range m.Kinds {
		if !slices.Contains(acceptKinds, k) {
			return fmt.Errorf("kinds: %q is not one of %s", k, strings.Join(acceptKinds, ", "))
		}
	}
	if err := m.Check(); err != nil {
		return err
	}
	if m.UsesIdentity() {
		return errors.New("me and my-groups are the person looking, and a decision is the same for everyone")
	}
	return nil
}

func stopped(fs []finding) bool {
	return slices.ContainsFunc(fs, func(f finding) bool { return f.stops })
}

// belongs tells whose an entity is.
type belongs struct {
	// owners are ref's, false when nobody knows ref.
	owners func(ctx context.Context, ref string) ([]string, bool, error)
	groups map[string][]string // what each group is in, at any depth
	// selects are the refs a selector takes.
	selects func(ctx context.Context, m entitymatch.Match) ([]string, error)
}

func (b *belongs) owns(owner string, owners []string) bool {
	return slices.ContainsFunc(owners, func(o string) bool { return o == owner || slices.Contains(b.groups[o], owner) })
}

// resolve finds what a is for. A team decides only about what is its own.
func (b *belongs) resolve(ctx context.Context, a *acceptance) (out []finding, err error) {
	a.Entities = []string{}
	refs, named := a.Spec.AppliesTo.Entities, true
	if m := a.Spec.AppliesTo.Match; m != nil {
		if refs, err = b.selects(ctx, *m); err != nil {
			return nil, err
		}
		named = false
	}
	for i, ref := range refs {
		field := fmt.Sprintf("spec.appliesTo.entities[%d]", i)
		owners, known, err := b.owners(ctx, ref)
		switch {
		case err != nil:
			return nil, err
		case !known:
			if named {
				out = append(out, finding{field: field, warning: true, msg: "the catalog has no " + ref})
			}
			continue
		case !a.Global && !b.owns(a.Spec.Owner, owners):
			if named {
				out = append(out, finding{field: field, msg: fmt.Sprintf("%s doesn't own %s, so it can't decide about it; it isn't applied there", a.Spec.Owner, ref)})
			}
			continue
		}
		a.Entities = append(a.Entities, ref)
	}
	slices.Sort(a.Entities)
	a.Entities = slices.Compact(a.Entities)
	return out, nil
}

// selects asks the catalog what m takes.
func (s *server) selects(ctx context.Context, m entitymatch.Match) (out []string, err error) {
	for cursor := ""; ; {
		page, err := s.catalog.QueryAsPlugin(ctx, catalog.Select{Selector: m, Limit: 100, Cursor: cursor})
		if err != nil {
			return nil, fmt.Errorf("the catalog can't be searched: %w", err)
		}
		if !page.Complete {
			return nil, errors.New("the catalog has not listed everything yet")
		}
		for _, b := range page.Items {
			if e, err := readEntity(b); err == nil {
				out = append(out, e.ref())
			}
		}
		if cursor = page.NextCursor; cursor == "" {
			return out, nil
		}
	}
}

// Why a decision doesn't count for a problem it is about.
const (
	whyPlatform = "platform" // only administrators can decide at this level
	whyLate     = "late"     // it was accepted for too long at this level
	whyFiles    = "files"    // it is in a file, and none was named
)

// outcome is what became of a RiskAcceptance for an entity.
type outcome struct {
	Why   string `json:"why,omitempty"` // "" when it counts
	Level level  `json:"level"`
	Ends  day    `json:"ends,omitempty"` // the last day it counts there
}

// note keeps the outcome that asks most of people.
func note(all map[string]outcome, ref string, o outcome) {
	was, ok := all[ref]
	if !ok || was.Why == "" && (o.Why != "" || o.Ends != 0 && (was.Ends == 0 || o.Ends < was.Ends)) {
		all[ref] = o
	}
}

// about says whether a is about p, wherever it is.
func (a *acceptance) about(p *problem) bool {
	is := func(id string) bool { return strings.EqualFold(id, a.Spec.Problem) }
	if !is(p.ID) && !slices.ContainsFunc(p.Aliases, is) {
		return false
	}
	if len(a.Spec.Packages) > 0 {
		pkg := packageOf(p.Package)
		if !slices.ContainsFunc(a.Spec.Packages, func(s string) bool { return packageOf(&findings.Package{Purl: s}) == pkg }) {
			return false
		}
	}
	return len(a.Spec.Files) == 0 || p.Location != nil && slices.ContainsFunc(a.Spec.Files, func(f string) bool {
		return f == p.Location.Path || strings.HasSuffix(f, "/") && strings.HasPrefix(p.Location.Path, f)
	})
}

// counts is whether a counts for p at level l, which it reached on a day.
func (a *acceptance) counts(p *problem, l level, reached, today day, c *config) outcome {
	o := outcome{Level: l, Ends: a.Until}
	if a.Spec.Decision == acceptRisk { // a shorter limit counts from when the problem got worse
		o.Ends = min(a.Until, max(a.Since, reached)+day(c.acceptFor()[l]))
	}
	switch {
	case !a.Global && slices.Contains(c.platformOnly(), l):
		o.Why = whyPlatform
	case p.Kind != findings.Vulnerability && p.Location != nil && len(a.Spec.Files) == 0:
		o.Why = whyFiles
	case o.Ends != 0 && o.Ends < today:
		o.Why = whyLate
	}
	return o
}
