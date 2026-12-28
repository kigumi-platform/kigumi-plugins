package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestReads(t *testing.T) {
	for when, want := range map[string][]string{
		`resource.spec.owner == "x"`:                                            {"spec.owner"},
		`resource.?spec.?group.orValue("") == "x"`:                              {"spec.group"},
		`resource["spec"]["owner"] == "x"`:                                      {"spec.owner"},
		`has(resource.metadata.labels.team)`:                                    {"metadata.labels.team"},
		`resource.metadata.labels["example.com/team"] == "x"`:                   {"metadata.labels"}, // a dot in the key
		`resource.spec[permission] == "x"`:                                      {"spec"},            // known only when asked
		`resource.metadata.tags.exists(t, t == resource.spec.type)`:             {"metadata.tags", "spec.type"},
		`resource.spec.a == "x" || resource.spec == {}`:                         {"spec"}, // the one above it covers it
		`ownerDepth >= 0`:                                                       {"spec.owner"},
		`tier(resource.spec.environment) == "production"`:                       {"spec.environment"},
		`"x" in user.groups`:                                                    {},
		`[resource.kind, "b"].size() > 1 && {"k": resource.spec.b}.size() == 1`: {"kind", "spec.b"},
		`resource == {}`:                                                        nil,
		`within("group:default/x")`:                                             nil,
		`resource.map(k, k).size() > 0`:                                         nil,
	} {
		_, uses, err := compileWhen(when)
		if err != nil {
			t.Errorf("%s: %v", when, err)
			continue
		}
		if got := uses.reads.list(); !slices.Equal(got, want) || (got == nil) != (want == nil) {
			t.Errorf("%s reads %q, want %q", when, got, want)
		}
	}
}

// What rules read of the ref, by which the catalog asks once for all that
// look the same to them.
func TestReadsRef(t *testing.T) {
	for rule, want := range map[string][]string{
		``:                                          {},
		`resources: {types: [catalog-entity]}`:      {},
		`resources: {kinds: [group]}`:               {"kind"},
		`resources: {namespaces: [default]}`:        {"namespace"},
		`resources: {refs: ["group:default/x"]}`:    {},
		`when: 'resourceRef.startsWith("group:")'`:  {"kind", "name", "namespace"},
		`when: 'within("group:default/x")'`:         {"kind", "name", "namespace"},
		`when: 'resource.spec.owner == "x"'`:        {},
		`when: '["a"].exists(a, a == resourceRef)'`: {"kind", "name", "namespace"},
	} {
		for kind, spec := range map[string]string{
			"Policy":      "rules:\n    - {effect: allow, subjects: [\"*\"], permissions: [a.read], " + rule + "}",
			"RoleBinding": "{role: r, subjects: [\"*\"], " + rule + "}",
		} {
			r := newRig(t)
			doc := "apiVersion: rbac.kigumi/v1\nkind: Role\nmetadata: {name: r}\nspec: {permissions: [a.read]}\n---\napiVersion: rbac.kigumi/v1\nkind: " + kind + "\nmetadata: {name: p}\nspec:\n  " + spec + "\n"
			r.configure(t, map[string]string{"p.yaml": doc}, "")
			rec := call(r.s, "POST", "/_kigumi/cap/permission.v1/authorize", `{"checks":[{"permission":"a.read"}]}`, testToken,
				"X-Kigumi-Identity", r.token(t, "user:default/bob"), trustRootHeader, "true")
			var a struct{ ReadsRef, NamedRefs []string }
			json.Unmarshal(rec.Body.Bytes(), &a)
			if rec.Code != 200 || a.ReadsRef == nil || !slices.Equal(a.ReadsRef, want) {
				t.Errorf("%s with %q: %d reads %#v of the ref, want %q", kind, rule, rec.Code, a.ReadsRef, want)
			}
			if named := strings.Contains(rule, "refs:"); named != slices.Equal(a.NamedRefs, []string{"group:default/x"}) || !named && a.NamedRefs != nil {
				t.Errorf("%s with %q names %q", kind, rule, a.NamedRefs)
			}
		}
	}
}

// An answer names the rules it was made by, to the trust root alone, and not
// when a rule that applies depends on the time.
func TestAnswerRevision(t *testing.T) {
	const rules = `apiVersion: rbac.kigumi/v1
kind: Policy
metadata: {name: p}
spec:
  rules:
    - {effect: allow, subjects: ["*"], permissions: [a.read], when: 'resource.spec.owner == "x"'}
    - {effect: allow, subjects: ["*"], permissions: [b.read], when: 'now > timestamp("2020-01-01T00:00:00Z")'}
    - {effect: allow, subjects: [group:default/x], permissions: [a.read], when: 'now > timestamp("2020-01-01T00:00:00Z")'}
`
	setup := func(rules string) *rig {
		r := newRig(t)
		r.configure(t, map[string]string{"p.yaml": rules}, "")
		r.s.grantingRevision.Store(new(string))
		return r
	}
	type answer struct {
		Revision string
		Reads    []string
	}
	ask := func(r *rig, permission string, trusted bool, groups ...string) (a answer) {
		hdr := []string{"X-Kigumi-Identity", r.token(t, "user:default/bob", groups...)}
		if trusted {
			hdr = append(hdr, trustRootHeader, "true")
		}
		rec := call(r.s, "POST", "/_kigumi/cap/permission.v1/authorize", `{"checks":[{"permission":"`+permission+`"}]}`, testToken, hdr...)
		if rec.Code != 200 {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		json.Unmarshal(rec.Body.Bytes(), &a)
		return a
	}
	r := setup(rules)
	a := ask(r, "a.read", true)
	if a.Revision == "" || !slices.Equal(a.Reads, []string{"metadata.access", "spec.owner"}) {
		t.Errorf("%+v", a)
	}
	if b := ask(setup(rules), "a.read", true); b.Revision != a.Revision {
		t.Error("another replica with the same rules answers another revision")
	}
	if b := ask(setup(rules+"    - {effect: deny, subjects: [\"*\"], permissions: [c.read]}\n"), "a.read", true); b.Revision == a.Revision || b.Revision == "" {
		t.Error("other rules answer the same revision")
	}
	if b := ask(r, "b.read", true); b.Revision != "" || b.Reads == nil {
		t.Errorf("a rule by the time: %+v", b)
	}
	if b := ask(r, "a.read", true, "group:default/x"); b.Revision != "" {
		t.Error("a rule by the time applies to this person")
	}
	if b := ask(r, "a.read", false); b.Revision != "" || b.Reads != nil {
		t.Errorf("outside the trust root: %+v", b)
	}
	g := "implied now"
	r.s.grantingRevision.Store(&g)
	if b := ask(r, "a.read", true); b.Revision == a.Revision {
		t.Error("other implied permissions answer the same revision")
	}
}
