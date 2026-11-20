package entitymatch_test

import (
	"encoding/json"
	"net/url"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/workflowfields"
)

const guidePath = "../../../guides/pickers.md"

var (
	codeRE = regexp.MustCompile("`([^`]+)`")
	attrRE = regexp.MustCompile(`([a-z-]+)="([^"]*)"`)
)

// region returns what guidePath has between the comment markers that open
// and close it, and fails when it has none.
func region(t *testing.T, open, close string) []string {
	t.Helper()
	b, err := os.ReadFile(guidePath)
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(string(b), open+"\n")
	rest, _, ok2 := strings.Cut(rest, close)
	if !ok || !ok2 {
		t.Fatalf("%s has nothing between %s and %s", guidePath, open, close)
	}
	var rows []string
	for line := range strings.Lines(rest) {
		if strings.HasPrefix(line, "|") && !strings.HasPrefix(line, "|---") {
			rows = append(rows, strings.TrimSpace(line))
		}
	}
	return rows[1:] // without the header
}

func cells(row string) []string {
	var out []string
	for c := range strings.SplitSeq(strings.Trim(row, "|"), "|") {
		out = append(out, strings.TrimSpace(c))
	}
	return out
}

// fixture reads the guide's table of entities, as the catalog would hand
// them to a selector, and the groups of alice, who is the user.
func fixture(t *testing.T) (map[string]entitymatch.Entity, *entitymatch.Identity) {
	t.Helper()
	ents := map[string]entitymatch.Entity{}
	parents := map[string][]string{}
	for _, row := range region(t, "<!-- fixture: read by go test in sdk/go/entitymatch -->", "<!-- /fixture -->") {
		c := cells(row)
		if len(c) != 7 {
			t.Fatalf("fixture row %q: %d cells", row, len(c))
		}
		ref := strings.Trim(c[0], "`")
		kind, rest, _ := strings.Cut(ref, ":")
		ns, name, _ := strings.Cut(rest, "/")
		e := entitymatch.Entity{
			APIVersion: "kigumi/v1", Kind: kind, Namespace: ns, Name: name,
			Type: c[1], Lifecycle: c[2], Tier: c[3],
			Tags: strings.Fields(c[5]),
		}
		e.Problems, e.ErrorProblems = atoi(t, c[4]), atoi(t, c[4])
		e.ProblemsKnown = true
		for rel := range strings.SplitSeq(c[6], "; ") {
			typ, targets, ok := strings.Cut(rel, " ")
			if !ok {
				continue
			}
			for target := range strings.SplitSeq(targets, ", ") {
				e.Relations = append(e.Relations, entitymatch.Relation{Type: typ, Target: target})
				if typ == "childOf" {
					parents[ref] = append(parents[ref], target)
				}
			}
		}
		ents[ref] = e
	}
	// An entity's tier is its environment's, once every environment is read.
	for ref, e := range ents {
		for _, r := range e.Relations {
			if r.Type == "inEnvironment" {
				e.Tier = ents[r.Target].Tier
			}
		}
		e.TierKnown = true
		ents[ref] = e
	}
	who := &entitymatch.Identity{
		Ref:     "user:default/alice",
		Groups:  []string{"group:default/payments", "group:default/platform"},
		Parents: func(g string) []string { return parents[g] },
	}
	return ents, who
}

func atoi(t *testing.T, s string) int {
	t.Helper()
	n, err := strconv.Atoi(s)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// Every selector of the guide's table is a selector a Workflow's field takes,
// selects exactly the entities the table lists from the guide's catalog for
// alice, and, with attributes, is the same selector as its query string.
func TestGuideSelectors(t *testing.T) {
	ents, alice := fixture(t)
	if len(ents) < 10 {
		t.Fatalf("%d entities in the fixture", len(ents))
	}
	rows := region(t, "<!-- selectors: each row is run by go test in sdk/go/entitymatch -->", "<!-- /selectors -->")
	if len(rows) < 8 {
		t.Fatalf("%d selectors", len(rows))
	}
	for _, row := range rows {
		c := cells(row)
		if len(c) != 4 {
			t.Fatalf("selectors row %q: %d cells", row, len(c))
		}
		want := slices.Sorted(slices.Values(strings.Split(strings.ReplaceAll(strings.Join(codeRefs(c[3]), ","), "`", ""), ",")))
		var field map[string]any
		if err := yaml.Unmarshal([]byte(codeRefs(c[1])[0]), &field); err != nil {
			t.Fatalf("%s: %v", c[0], err)
		}
		// Through the Workflow's own reading of a field, which checks the match.
		fields, err := workflowfields.Parse(map[string]any{"fields": map[string]any{"X": field}})
		if err != nil {
			t.Fatalf("%s: %v", c[0], err)
		}
		m := fields["X"].Match
		if err := m.Check(); err != nil {
			t.Fatalf("%s: %v", c[0], err)
		}
		var got []string
		for ref, e := range ents {
			if m.MatchesFor(e, alice) {
				got = append(got, ref)
			}
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s: selects %v, the guide says %v", c[0], got, want)
		}

		// As attributes: the same selector, or the guide says there is none.
		attrs := codeRefs(c[2])
		if strings.HasPrefix(c[2], "none") {
			// The guide may leave attributes out for a reason only: what an
			// attribute cannot say.
			if len(m.Not) == 0 && m.GroupDepth == 0 {
				t.Errorf("%s: no attributes for a selector that has them", c[0])
			}
			continue
		}
		q := url.Values{}
		for _, a := range attrRE.FindAllStringSubmatch(attrs[0], -1) {
			q.Set(a[1], a[2]) // an element has one value for each attribute
		}
		fromAttrs, err := entitymatch.FromParams(q)
		if err != nil {
			t.Fatalf("%s: %v", c[0], err)
		}
		if err := fromAttrs.Check(); err != nil {
			t.Errorf("%s: %v", c[0], err)
		}
		if !reflect.DeepEqual(fromAttrs, m) {
			a, _ := json.Marshal(fromAttrs)
			b, _ := json.Marshal(m)
			t.Errorf("%s: the attributes are %s, the field's selector is %s", c[0], a, b)
		}
		// And the selector's own query form says the same.
		if again, err := entitymatch.FromParams(m.Params()); err != nil || !reflect.DeepEqual(again, m) {
			t.Errorf("%s: the query form %v is not the selector: %v", c[0], m.Params(), err)
		}
	}
}

// codeRefs lists the code spans of a table cell.
func codeRefs(cell string) []string {
	var out []string
	for _, m := range codeRE.FindAllStringSubmatch(cell, -1) {
		out = append(out, m[1])
	}
	return out
}
