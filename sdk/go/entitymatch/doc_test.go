package entitymatch

import (
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"cel.dev/cel-go/cel"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/celx"
)

const expressionsGuide = "../../../guides/expressions.md"

// The filter section of guides/expressions.md is what a filter does: its
// examples are true of the entity it describes, for the user it describes,
// it is in the guide's table of where CEL is, and it gives the cost limit
// that is applied. A filter has every function celx adds.
func TestFilterDocumented(t *testing.T) {
	b, err := os.ReadFile(expressionsGuide)
	if err != nil {
		t.Fatal(err)
	}
	doc := string(b)
	if !strings.Contains(doc, "[CEL](#selector-filters) |") || !strings.Contains(doc, "\n### Selector filters\n") {
		t.Error("guides/expressions.md has no selector filters row in its table of where, or no section")
	}
	_, section, _ := strings.Cut(doc, "\n### Selector filters\n")
	section, _, _ = strings.Cut(section, "\n## ")
	if !strings.Contains(section, "limited to "+strconv.Itoa(celx.CostLimit)) {
		t.Errorf("the section does not give the cost limit, %d", celx.CostLimit)
	}
	for _, word := range []string{"`entity`", "`user`", "`null`", "fails closed", "`not`"} {
		if !strings.Contains(section, word) {
			t.Errorf("the section does not mention %s", word)
		}
	}
	_, table, ok := strings.Cut(section, "<!-- filters: each example is run by go test in sdk/go/entitymatch -->\n")
	table, _, ok2 := strings.Cut(table, "<!-- /filters -->")
	if !ok || !ok2 {
		t.Fatal("no filters table")
	}
	e := Entity{
		APIVersion: "kigumi/v1", Kind: "Component", Name: "payments", Type: "service",
		Spec:      map[string]any{"type": "service", "region": "eu-west", "owner": "dev", "environment": "prod"},
		Relations: []Relation{{"dependsOn", "resource:default/db"}},
		EnvTier: func(r string) (string, error) {
			if r == "environment:default/prod" {
				return "production", nil
			}
			return "", os.ErrNotExist
		},
		AncestorsOf: func(r string) ([]string, error) {
			return map[string][]string{"resource:default/db": {"system:default/billing", "domain:default/commerce"}}[r], nil
		},
	}
	who := &Identity{Ref: "user:default/alice", Groups: []string{"group:default/dev"}}
	cell := regexp.MustCompile("`([^`]+)`")
	rows := 0
	for line := range strings.Lines(table) {
		cols := strings.Split(strings.TrimSpace(line), " | ")
		if len(cols) != 2 || strings.HasPrefix(cols[0], "| Selects") {
			continue
		}
		m := cell.FindStringSubmatch(cols[1])
		if m == nil {
			continue
		}
		rows++
		f := Match{Filter: m[1]}
		if err := f.CheckWithFilter(); err != nil {
			t.Errorf("%s: %v", m[1], err)
		}
		if !f.MatchesFor(e, who) {
			t.Errorf("%s: not true of the entity the guide describes", m[1])
		}
	}
	if rows < 4 {
		t.Errorf("%d examples", rows)
	}
	env, err := filterEnv()
	if err != nil {
		t.Fatal(err)
	}
	shared, err := cel.NewEnv(celx.Options()...)
	if err != nil {
		t.Fatal(err)
	}
	for name := range shared.Functions() {
		if !env.HasFunction(name) {
			t.Errorf("a filter does not have %s", name)
		}
	}
}
