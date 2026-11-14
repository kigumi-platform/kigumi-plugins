package main

import (
	"os"
	"slices"
	"testing"

	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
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
	x := loadAll(examples, nil, rbacKinds(t))
	if len(x.problems) != 0 {
		t.Fatalf("problems: %v", x.problems)
	}
	for _, ref := range []string{
		"group:default/admins", "group:default/dev", "user:default/alice", "user:default/bob",
		"user:default/carol", "system:default/billing", "component:default/payments", "component:default/ledger",
		"role.rbac.kigumi:kigumi-system/payments-maintainer", "rolebinding.rbac.kigumi:kigumi-system/dev-payments-maintainers",
		"policy.rbac.kigumi:kigumi-system/restricted-admins-only",
	} {
		if x.get(ref) == nil {
			t.Errorf("missing %s", ref)
		}
	}
	if alice := x.get("user:default/alice"); alice != nil && !slices.Contains(alice.Relations, Relation{"memberOf", "group:default/admins"}) {
		t.Errorf("alice relations = %v, want memberOf group:default/admins", alice.Relations)
	}
	if carol := x.get("user:default/carol"); carol != nil && !slices.Contains(carol.Relations, Relation{"memberOf", "group:default/dev"}) {
		t.Errorf("carol relations = %v, want memberOf group:default/dev", carol.Relations)
	}
	if p := x.get("component:default/payments"); p != nil && p.Metadata.Access == nil {
		t.Error("payments lost metadata.access")
	}
	// Without their schemas the policy documents are problems, not silently dropped.
	if x := loadAll(examples, nil, nil); len(x.problems) != 3 {
		t.Errorf("without the rbac schemas: %d problems, want 3: %v", len(x.problems), x.problems)
	}
}

// The demo's git catalog refers to entities of the example catalog; merged,
// with the example catalog first as in the demo, they load cleanly and the
// relations cross sources.
func TestDemoCatalogsMerge(t *testing.T) {
	const gitCatalog = "../examples/demo/git-catalog"
	for _, dir := range []string{examples, gitCatalog} {
		if _, err := os.Stat(dir); err != nil {
			t.Skip("demo catalog not found:", err)
		}
	}
	var sources []*sourceState
	for _, src := range [][2]string{{"catalog-source-fs", examples}, {"catalog-source-git", gitCatalog}} {
		docs, probs, err := parseDocuments(src[0], readSourceDir(src[1]))
		if err != nil {
			t.Fatal(err)
		}
		sources = append(sources, &sourceState{name: src[0], docs: docs, problems: probs})
	}
	x := buildFromSources("", sources, rbacKinds(t))
	if len(x.problems) != 0 {
		t.Fatalf("problems: %v", x.problems)
	}
	n := x.get("component:default/notifications")
	if n == nil || n.Source != "catalog-source-git:notifications.yaml" {
		t.Fatalf("%+v", n)
	}
	for _, want := range []Relation{{"ownedBy", "group:default/dev"}, {"dependsOn", "component:default/payments"}, {"partOf", "system:default/billing"}} {
		if !slices.Contains(n.Relations, want) {
			t.Errorf("notifications lacks %v: %v", want, n.Relations)
		}
	}
	if carol := x.get("user:default/carol"); carol != nil && !slices.Contains(carol.Relations, Relation{"memberOf", "group:default/dev"}) {
		t.Errorf("carol relations = %v, want memberOf group:default/dev", carol.Relations)
	}
	if p := x.get("component:default/payments"); !slices.Contains(p.Relations, Relation{"dependencyOf", "component:default/notifications"}) {
		t.Errorf("payments relations: %v", p.Relations)
	}
}

// rbacKinds are permission-rbac's kinds, from the schemas it ships.
func rbacKinds(t *testing.T) *catalogspec.KindSet {
	t.Helper()
	kinds, err := readKinds([]string{"../permission-rbac/schemas"})
	if err != nil || len(kinds) != 3 {
		t.Fatal(kinds, err)
	}
	set, err := catalogspec.NewKindSet(kinds...)
	if err != nil {
		t.Fatal(err)
	}
	return set
}
