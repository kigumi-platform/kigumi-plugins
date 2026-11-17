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

var fieldsRE = regexp.MustCompile(`(?s)<!-- fields: made by go test -update in sdk/go/entitytemplate -->\n.*?<!-- /fields -->`)

// The fields table of guides/expressions.md is Fields: go test -update
// writes it, and a change to Fields without it fails here. Every field
// there parses, those of a group with a key filled in.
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

	doc, err := os.ReadFile(guide)
	if err != nil {
		t.Fatal(err)
	}
	if !fieldsRE.Match(doc) {
		t.Fatalf("%s has no fields table between its markers", guide)
	}
	out := fieldsRE.ReplaceAllLiteralString(string(doc), b.String())
	if *update {
		if err := os.WriteFile(guide, []byte(out), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	if out != string(doc) {
		t.Errorf("the fields table of %s is not Fields: run go test -update", guide)
	}
}
