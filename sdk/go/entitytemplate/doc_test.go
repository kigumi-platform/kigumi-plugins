package entitytemplate

import (
	"flag"
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "write the fields table of guides/expressions.md")

const guide = "../../../guides/expressions.md"

var (
	fieldsRE = regexp.MustCompile(`(?s)<!-- fields: made by go test -update in sdk/go/entitytemplate -->\n.*?<!-- /fields -->`)
	pipesRE  = regexp.MustCompile(`(?s)<!-- pipes: made by go test -update in sdk/go/entitytemplate -->\n.*?<!-- /pipes -->`)
)

// The fields and pipes tables of guides/expressions.md are Fields and
// Pipes: go test -update writes them, and a change to either without it
// fails here. Every field there parses, those of a group with a key filled
// in, and so does every pipe, those with a count given one.
func TestFieldsDocumented(t *testing.T) {
	var b strings.Builder
	b.WriteString("<!-- fields: made by go test -update in sdk/go/entitytemplate -->\n")
	b.WriteString("| Field | Value |\n|---|---|\n")
	for _, f := range Fields {
		fmt.Fprintf(&b, "| `{%s}` | %s |\n", f.Name, f.Means)
		example := strings.NewReplacer("<field above>", "spec.a", "<path>", "a.b", "<key>", "k", "<field>", "f").Replace(f.Name)
		if _, err := Parse("{"+example+"}", Values, Entities, Trigger); err != nil {
			t.Errorf("%s, as {%s}: %v", f.Name, example, err)
		}
	}
	b.WriteString("<!-- /fields -->")

	var pb strings.Builder
	pb.WriteString("<!-- pipes: made by go test -update in sdk/go/entitytemplate -->\n")
	pb.WriteString("| Pipe | Value |\n|---|---|\n")
	for _, p := range Pipes {
		written, example := p.Name, p.Name
		if p.Arg != "" {
			written, example = p.Name+":"+p.Arg, p.Name+":"+map[string]string{"<n>": "3", "<text>": "@"}[p.Arg]
		}
		fmt.Fprintf(&pb, "| `\\|%s` | %s |\n", written, strings.ReplaceAll(p.Means, "|", `\|`)) // a table cell takes | only escaped, in code too
		if _, err := Parse("{values.f|"+example+"}", Values); err != nil {
			t.Errorf("|%s: %v", p.Name, err)
		}
	}
	pb.WriteString("<!-- /pipes -->")

	doc, err := os.ReadFile(guide)
	if err != nil {
		t.Fatal(err)
	}
	if !fieldsRE.Match(doc) || !pipesRE.Match(doc) {
		t.Fatalf("%s has no fields or no pipes table between its markers", guide)
	}
	out := fieldsRE.ReplaceAllLiteralString(string(doc), b.String())
	out = pipesRE.ReplaceAllLiteralString(out, pb.String())
	if *update {
		if err := os.WriteFile(guide, []byte(out), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	if out != string(doc) {
		t.Errorf("the fields or pipes table of %s is not Fields and Pipes: run go test -update", guide)
	}
}
