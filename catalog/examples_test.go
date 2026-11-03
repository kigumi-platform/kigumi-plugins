package main

import (
	"os"
	"slices"
	"testing"
)

// examples is the example catalog kept with catalog-source-fs, which the demo
// serves through this plugin.
const examples = "../catalog-source-fs/examples/catalog"

// The example catalog must load cleanly, with the policy kinds the
// permission-rbac catalog source reads.
func TestExamplesLoad(t *testing.T) {
	if _, err := os.Stat(examples); err != nil {
		t.Skip("example catalog not found:", err)
	}
	x := loadAll(examples, nil, []string{"Role", "RoleBinding", "Policy"})
	if len(x.problems) != 0 {
		t.Fatalf("problems: %v", x.problems)
	}
	for _, ref := range []string{
		"group:default/admins", "group:default/dev", "user:default/alice", "user:default/bob",
		"system:default/billing", "component:default/payments", "component:default/ledger",
		"role:kigumi-system/payments-maintainer", "rolebinding:kigumi-system/dev-payments-maintainers",
		"policy:kigumi-system/restricted-admins-only",
	} {
		if x.get(ref) == nil {
			t.Errorf("missing %s", ref)
		}
	}
	if alice := x.get("user:default/alice"); alice != nil && !slices.Contains(alice.Relations, Relation{"memberOf", "group:default/admins"}) {
		t.Errorf("alice relations = %v, want memberOf group:default/admins", alice.Relations)
	}
	if p := x.get("component:default/payments"); p != nil && p.Metadata.Access == nil {
		t.Error("payments lost metadata.access")
	}
	// Without extraKinds the policy documents are problems, not silently dropped.
	if x := loadAll(examples, nil, nil); len(x.problems) != 3 {
		t.Errorf("without extraKinds: %d problems, want 3: %v", len(x.problems), x.problems)
	}
}
