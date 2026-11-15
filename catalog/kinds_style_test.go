package main

import (
	"strings"
	"testing"

	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

// TestKindStyles checks that every built-in kind has its own colour and
// graph icon, so a kind added to the contract is not drawn as another
// group's.
func TestKindStyles(t *testing.T) {
	layout, _ := templateFS.ReadFile("templates/layout.html")
	relations, _ := templateFS.ReadFile("templates/relations.html")
	for _, k := range catalogspec.Kinds {
		k := strings.ToLower(k)
		if kindClass(k) != "kind-"+k {
			t.Errorf("%s is drawn as %s", k, kindClass(k))
		}
		if !strings.Contains(string(layout), ".kind-"+k+" { --c: ") {
			t.Errorf("no colour for %s in layout.html", k)
		}
		if !strings.Contains(string(relations), `<symbol id="kind-`+k+`"`) {
			t.Errorf("no icon for %s in relations.html", k)
		}
	}
	if kindClass("policy.rbac.kigumi") != "kind-other" {
		t.Error("another group's kind is not grey")
	}
}
