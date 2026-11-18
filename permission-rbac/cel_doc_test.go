package main

import (
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"cel.dev/cel-go/cel"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/celx"
)

// The Conditions section of docs/policies.md is the reference for what a
// when may use: every variable of the CEL environment is in its table and
// every name in the table is a variable, every function of ours is
// described, user has the keys the table names, and the cost limit is the
// one conditions get.
func TestCELDocumented(t *testing.T) {
	b, err := os.ReadFile("docs/policies.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(b)
	start := strings.Index(doc, "\n## Conditions (CEL)\n")
	if start < 0 {
		t.Fatal("docs/policies.md has no Conditions (CEL) section")
	}
	section := doc[start+1:]
	if end := strings.Index(section, "\n## "); end >= 0 {
		section = section[:end]
	}

	var documented, userKeys []string
	nameRE := regexp.MustCompile("`([A-Za-z_][A-Za-z0-9_]*)`")
	for line := range strings.Lines(section) {
		if !strings.HasPrefix(line, "| `") {
			continue
		}
		first, rest, _ := strings.Cut(strings.TrimPrefix(line, "|"), "|")
		for _, m := range nameRE.FindAllStringSubmatch(first, -1) {
			documented = append(documented, m[1])
		}
		if strings.TrimSpace(first) == "`user`" {
			for _, m := range nameRE.FindAllStringSubmatch(rest, -1) {
				userKeys = append(userKeys, m[1])
			}
		}
	}
	// user has the keys its row names, and only those.
	if len(userKeys) == 0 {
		t.Error("docs/policies.md does not name user's keys")
	}
	conds := []string{"size(user) == " + strconv.Itoa(len(userKeys))}
	for _, k := range userKeys {
		conds = append(conds, "has(user."+k+")")
	}
	ps := &PolicySet{}
	for _, cond := range conds {
		prog, _, err := compileWhen(cond)
		if err != nil {
			t.Fatal(err)
		}
		if ok, err := ps.evalWhen(prog, Identity{Sub: "user:alice"}, Check{Permission: "x"}); err != nil || !ok {
			t.Errorf("%s: %v %v; user's keys are not those docs/policies.md names", cond, ok, err)
		}
	}
	var vars []string
	for _, v := range celEnv.Variables() {
		vars = append(vars, v.Name())
	}
	for _, v := range vars {
		if !slices.Contains(documented, v) {
			t.Errorf("CEL variable %s is not in the table of docs/policies.md", v)
		}
	}
	for _, v := range documented {
		if !slices.Contains(vars, v) {
			t.Errorf("docs/policies.md names %s, which conditions do not have", v)
		}
	}

	// The functions every kigumi expression has are in guides/expressions.md,
	// from sdk/go/celx; this section links there and describes its own.
	if !strings.Contains(section, "(../../guides/expressions.md#functions)") {
		t.Error("docs/policies.md does not link to the functions of guides/expressions.md")
	}
	base, err := cel.NewEnv(celx.Options()...)
	if err != nil {
		t.Fatal(err)
	}
	for name := range celEnv.Functions() {
		if !base.HasFunction(name) && !strings.Contains(section, "`"+name+"(") {
			t.Errorf("CEL function %s is not described in docs/policies.md", name)
		}
	}
	if !strings.Contains(section, "cost of "+strconv.Itoa(celx.CostLimit)) {
		t.Errorf("docs/policies.md does not give the cost limit, %d", celx.CostLimit)
	}
}
