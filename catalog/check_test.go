package main

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

type checkResp struct {
	Entities []checkEntity
	Problems []checkProblem
}

func checkCall(t *testing.T, s *server, files map[string]string, hdr ...string) (*httptest.ResponseRecorder, checkResp) {
	t.Helper()
	var in struct {
		Files []checkFile `json:"files"`
	}
	for _, name := range []string{"a.yaml", "b.yaml", "c.yaml"} {
		if c, ok := files[name]; ok {
			in.Files = append(in.Files, checkFile{name, c})
		}
	}
	b, _ := json.Marshal(in)
	rec := call(s, "POST", "/_kigumi/cap/catalog.v1/check", string(b), testToken, hdr...)
	var out checkResp
	if rec.Code == 200 {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
	}
	return rec, out
}

const liveCatalog = `apiVersion: kigumi/v1
kind: Group
metadata: {name: dev}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: payments}
spec: {owner: dev}
`

func TestCheck(t *testing.T) {
	s, _ := newTestServer(t)
	root := t.TempDir()
	writeFile(t, root, "all.yaml", liveCatalog)
	configure(t, s, root, `"extraKindSchemas": [`+jsonString("../permission-rbac/schemas")+`]`)

	component := func(name, spec string) string {
		return "apiVersion: kigumi/v1\nkind: Component\nmetadata: {name: " + name + "}\nspec: " + spec + "\n"
	}
	for _, tt := range []struct {
		name     string
		files    map[string]string
		entities []string // ref, or ref+" existing at <source>:<line>"
		problems []string // file:line: severity: message start
	}{
		{"new and clean", map[string]string{"a.yaml": component("ledger", "{owner: dev}")},
			[]string{"component:default/ledger"}, nil},
		{"existing", map[string]string{"a.yaml": component("payments", "{owner: dev}")},
			[]string{"component:default/payments existing at " + testSource + ":all.yaml:5"}, nil},
		{"ref to the catalog and to the files", map[string]string{
			"a.yaml": component("ledger", "{owner: ops, dependsOn: [payments, billing, ghost]}"),
			"b.yaml": "apiVersion: kigumi/v1\nkind: Group\nmetadata: {name: ops}\n---\n" + component("billing", "{owner: dev}")},
			[]string{"component:default/ledger", "group:default/ops", "component:default/billing"},
			[]string{"a.yaml:1: error: spec.dependsOn of component:default/ledger refers to missing entity component:default/ghost"}},
		{"duplicate among the files", map[string]string{"a.yaml": component("ledger", "{}"), "b.yaml": component("ledger", "{}")},
			[]string{"component:default/ledger"}, []string{"b.yaml:1: error: duplicate entity component:default/ledger, already defined in a.yaml:1"}},
		{"catalog rule", map[string]string{"a.yaml": "apiVersion: kigumi/v1\nkind: Servce\nmetadata: {name: x}\n"},
			nil, []string{`a.yaml:1: error: unknown kind "Servce"`}},
		{"contract warning", map[string]string{"a.yaml": "apiVersion: kigumi/v1\nkind: Workflow\nmetadata: {name: w}\nspec: {engine: x}\n"},
			[]string{"workflow:default/w"}, []string{"a.yaml:1: warning: spec: missing property 'workflow'"}},
		{"selector kinds", map[string]string{"a.yaml": "apiVersion: kigumi/v1\nkind: Workflow\nmetadata: {name: w}\nspec: {engine: x, workflow: w, targets: [{kinds: [role, polcy]}]}\n"},
			[]string{"workflow:default/w"}, []string{`a.yaml:1: warning: spec.targets[0].kinds[1]: unknown kind "polcy"; as written it selects nothing`}},
		{"extra kind", map[string]string{"a.yaml": "apiVersion: rbac.kigumi/v1\nkind: Role\nmetadata: {name: admin}\nspec: {permissions: ['*']}\n"},
			[]string{"role.rbac.kigumi:default/admin"}, nil},
		{"YAML error", map[string]string{"a.yaml": "kind: [\n"}, nil, []string{"a.yaml:0: error: "}},
		{"comment-only documents", map[string]string{"a.yaml": "# nothing\n---\n" + component("ledger", "{}")},
			[]string{"component:default/ledger"}, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rec, out := checkCall(t, s, tt.files)
			if rec.Code != 200 {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
			var ents []string
			for _, e := range out.Entities {
				s := e.Ref
				if e.Existing != nil {
					s += " existing at " + e.Existing.Source + ":" + itoa(e.Existing.Line)
				}
				ents = append(ents, s)
			}
			if strings.Join(ents, "\n") != strings.Join(tt.entities, "\n") {
				t.Errorf("entities\n%s\nwant\n%s", strings.Join(ents, "\n"), strings.Join(tt.entities, "\n"))
			}
			var probs []string
			for _, p := range out.Problems {
				probs = append(probs, p.File+":"+itoa(p.Line)+": "+p.Severity+": "+p.Message)
			}
			if len(probs) != len(tt.problems) {
				t.Fatalf("problems %q, want %q", probs, tt.problems)
			}
			for i, want := range tt.problems {
				if !strings.HasPrefix(probs[i], want) {
					t.Errorf("problem %q, want %q", probs[i], want)
				}
			}
		})
	}
	// Nothing was stored.
	if s.index().get("component:default/ledger") != nil {
		t.Error("a checked entity is in the catalog")
	}
}

func TestCheckBadRequests(t *testing.T) {
	s, _ := newTestServer(t)
	configure(t, s, t.TempDir(), "")
	many := `{"files": [` + strings.Repeat(`{"name": "a", "content": ""},`, 100) + `{"name": "a", "content": ""}]}`
	for name, body := range map[string]string{
		"not JSON":      "<",
		"no files":      `{"files": []}`,
		"unknown field": `{"files": [{"name": "a", "content": ""}], "dryRun": true}`,
		"no name":       `{"files": [{"content": ""}]}`,
		"too many":      many,
		"too large":     `{"files": [{"name": "a", "content": "` + strings.Repeat("x", 1<<20) + `"}]}`,
	} {
		if rec := call(s, "POST", "/_kigumi/cap/catalog.v1/check", body, testToken); rec.Code != 400 || !strings.Contains(rec.Body.String(), "bad_request") {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
}

// Of an existing entity the caller may not read, the answer says only
// that it exists; refs to it count as found.
func TestCheckUnreadable(t *testing.T) {
	s, f := authzServer(t, liveCatalog, "")
	f.deny = func(c map[string]any) bool { return refOf(c) == "component:default/payments" }
	files := map[string]string{
		"a.yaml": "apiVersion: kigumi/v1\nkind: Component\nmetadata: {name: payments}\nspec: {owner: dev}\n",
		"b.yaml": "apiVersion: kigumi/v1\nkind: Component\nmetadata: {name: ledger}\nspec: {owner: dev, dependsOn: [payments]}\n",
	}
	rec, out := checkCall(t, s, files, userHdr, "tok.en.sig")
	if rec.Code != 200 || len(out.Entities) != 2 || len(out.Problems) != 0 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if e := out.Entities[0].Existing; e == nil || e.Source != "" || e.Line != 0 {
		t.Errorf("unreadable existing %+v, want it with no source", e)
	}
	if strings.Contains(rec.Body.String(), "all.yaml") {
		t.Errorf("source of an unreadable entity shown: %s", rec.Body)
	}
	f.deny = nil
	if _, out := checkCall(t, s, files, userHdr, "tok.en.sig"); out.Entities[0].Existing == nil || out.Entities[0].Existing.Source == "" {
		t.Errorf("readable existing %+v", out.Entities[0].Existing)
	}
}

// What the catalog's index and check say of a selector's kinds is what its
// queries do with them: a kind it reports is one a query resolves to no
// kind, and the entity loads with the warning.
func TestSelectorKindsTieQueries(t *testing.T) {
	s, _ := newTestServer(t)
	root := t.TempDir()
	writeFile(t, root, "all.yaml", liveCatalog+"---\napiVersion: kigumi/v1\nkind: Workflow\nmetadata: {name: w}\nspec: {engine: x, workflow: w, fields: {A: {entity: {kinds: [group, grp]}}}}\n")
	configure(t, s, root, `"extraKindSchemas": [`+jsonString("../permission-rbac/schemas")+`]`)
	x := s.index()
	for _, k := range []string{"component", "Component", "component.kigumi", "compnent", "role", "Role.rbac.kigumi",
		"role.acme.com", "policy", "policy.rbac.kigumi", "nope.kigumi"} {
		reported := len(x.kinds.CheckSelector(map[string]any{"kinds": []any{k}})) > 0
		if none := x.filterKind(k) == "-"; reported != none {
			t.Errorf("%s: reported %v, but a query resolves it to no kind: %v", k, reported, none)
		}
	}
	if x.get("workflow:default/w") == nil {
		t.Fatal("the Workflow did not load")
	}
	var got []string
	for _, p := range x.problems {
		if p.Severity == "warning" && strings.Contains(p.Message, "kinds[") {
			got = append(got, p.Message)
		}
	}
	if want := `spec.fields.A.entity.kinds[1]: unknown kind "grp"; as written it selects nothing`; len(got) != 1 || got[0] != want {
		t.Errorf("load warnings %q, want %q", got, want)
	}
}
