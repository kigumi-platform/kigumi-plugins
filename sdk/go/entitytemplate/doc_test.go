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
	partsRE  = regexp.MustCompile(`(?s)<!-- parts: made by go test -update in sdk/go/entitytemplate -->\n.*?<!-- /parts -->`)
)

// The fields and parts tables of guides/expressions.md are Fields and
// Parts: go test -update writes them, and a change to either without it
// fails here. Every field there parses, those of a group with a key filled
// in, and so does every part.
func TestFieldsDocumented(t *testing.T) {
	var b strings.Builder
	b.WriteString("<!-- fields: made by go test -update in sdk/go/entitytemplate -->\n")
	b.WriteString("| Field | Value |\n|---|---|\n")
	for _, f := range Fields {
		fmt.Fprintf(&b, "| `{%s}` | %s |\n", f.Name, f.Means)
		example := strings.NewReplacer("<path>", "a.b", "<key>", "k", "<field>", "f").Replace(f.Name)
		if _, err := Parse("{"+example+"}", Values); err != nil {
			t.Errorf("%s, as {%s}: %v", f.Name, example, err)
		}
	}
	b.WriteString("<!-- /fields -->")

	var pb strings.Builder
	pb.WriteString("<!-- parts: made by go test -update in sdk/go/entitytemplate -->\n")
	pb.WriteString("| Part | Value |\n|---|---|\n")
	for _, p := range Parts {
		fmt.Fprintf(&pb, "| `\\|%s` | %s |\n", p.Name, p.Means) // a table cell takes | only escaped, in code too
		if _, err := Parse("{values.f|"+p.Name+"}", Values); err != nil {
			t.Errorf("|%s: %v", p.Name, err)
		}
	}
	pb.WriteString("<!-- /parts -->")

	doc, err := os.ReadFile(guide)
	if err != nil {
		t.Fatal(err)
	}
	if !fieldsRE.Match(doc) || !partsRE.Match(doc) {
		t.Fatalf("%s has no fields or no parts table between its markers", guide)
	}
	out := fieldsRE.ReplaceAllLiteralString(string(doc), b.String())
	out = partsRE.ReplaceAllLiteralString(out, pb.String())
	if *update {
		if err := os.WriteFile(guide, []byte(out), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	if out != string(doc) {
		t.Errorf("the fields or parts table of %s is not Fields and Parts: run go test -update", guide)
	}
}
