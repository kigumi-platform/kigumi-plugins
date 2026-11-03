package main

import (
	"strings"
	"testing"
)

// The example catalog in examples/catalog must read without problems. The
// catalog plugin's tests check that its entities load and relate cleanly.
func TestExamplesRead(t *testing.T) {
	res, err := scanFiles("examples/catalog", defaultInclude, nil)
	if err != nil {
		t.Fatal(err)
	}
	docs, probs := readScanned("examples/catalog", res)
	if len(probs) != 0 {
		t.Fatalf("problems: %v", probs)
	}
	kinds := map[string]int{}
	for _, d := range docs {
		for _, k := range []string{"Group", "User", "System", "Component", "Role", "RoleBinding", "Policy"} {
			if strings.Contains(string(d.Document), `"kind":"`+k+`"`) {
				kinds[k]++
			}
		}
	}
	for _, k := range []string{"Group", "User", "System", "Component", "Role", "RoleBinding", "Policy"} {
		if kinds[k] == 0 {
			t.Errorf("no %s in the example catalog", k)
		}
	}
}
