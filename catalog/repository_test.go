package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

const repoFixture = `apiVersion: kigumi/v1
kind: Group
metadata: {name: pay}
spec: {}
---
apiVersion: kigumi/v1
kind: Repository
metadata: {name: payments}
spec: {type: git, url: "https://github.com/acme/payments", owner: pay}
---
apiVersion: kigumi/v1
kind: Repository
metadata: {name: payments, namespace: other-team}
spec: {type: git, url: "https://github.com/Acme/payments.git", sshUrl: "git@github.com:acme/payments.git", owner: "group:default/pay"}
---
apiVersion: kigumi/v1
kind: Repository
metadata: {name: legacy}
spec: {type: git, url: "https://github.com/acme/legacy", owner: pay, lifecycle: deprecated}
---
apiVersion: kigumi/v1
kind: System
metadata: {name: payments}
spec:
  owner: pay
  repositories: [{repository: payments}]
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: api}
spec:
  owner: pay
  repositories:
    - {repository: payments, path: services/api}
    - {repository: payments, path: services/api/internal}
    - {repository: legacy}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: worker}
spec:
  owner: pay
  repositories: [{repository: payments, path: services/worker/}]
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: other-api, namespace: other-team}
spec:
  owner: "group:default/pay"
  repositories: [{repository: "repository:other-team/payments", path: services/api}]
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: secret}
spec:
  owner: pay
  repositories: [{repository: payments, path: services/secret}]
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: findable}
spec:
  owner: pay
  repositories: [{repository: payments, path: services/findable}]
`

type lookupResp struct {
	Identity     string
	Repositories []map[string]any
	Entities     []struct {
		Entity     map[string]any
		Repository string
		Path       string
		Paths      []string
	}
	Unowned  []string
	Complete bool
}

func repoLookup(t *testing.T, s *server, body string) (int, lookupResp) {
	t.Helper()
	rec := call(s, "POST", "/_kigumi/cap/catalog.v1/repositories/lookup", body, testToken, userHdr, "tok.en.sig")
	var r lookupResp
	if rec.Code == 200 {
		if err := json.Unmarshal(rec.Body.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
	}
	return rec.Code, r
}

// rows are the answer's items as repository entity folder [paths].
func (r lookupResp) rows() []string {
	var out []string
	for _, it := range r.Entities {
		md := it.Entity["metadata"].(map[string]any)
		row := it.Repository + " " + md["namespace"].(string) + "/" + md["name"].(string) + " " + it.Path
		if it.Paths != nil {
			row += " " + strings.Join(it.Paths, ",")
		}
		if it.Entity["limited"] == true {
			row += " limited"
		}
		out = append(out, row)
	}
	return out
}

func TestRepositoryLookup(t *testing.T) {
	s, f := authzServer(t, repoFixture, "")
	f.deny = func(c map[string]any) bool {
		switch refOf(c) {
		case "component:default/secret":
			return true
		case "component:default/findable":
			return c["permission"] != permEntityDiscover
		}
		return false
	}

	// Every form of the URL; both Repositories of it; every folder once,
	// deepest first, the whole repository last.
	code, r := repoLookup(t, s, `{"url": "ssh://git@github.com/acme/payments.git"}`)
	want := []string{
		"repository:default/payments default/api services/api/internal",
		"repository:default/payments default/api services/api",
		"repository:default/payments default/findable services/findable limited",
		"repository:default/payments default/worker services/worker",
		"repository:other-team/payments other-team/other-api services/api",
		"repository:default/payments default/payments ",
	}
	if code != 200 || r.Identity != "github.com/acme/payments" || len(r.Repositories) != 2 || !slices.Equal(r.rows(), want) || r.Unowned != nil || !r.Complete {
		t.Fatalf("%d %+v\n%q", code, r, r.rows())
	}

	// Paths: each to the deepest folder holding it, per entity and
	// Repository; the rest unowned, as asked.
	code, r = repoLookup(t, s, `{"url": "https://github.com/acme/payments", "paths": ["services/api/internal/x.go", "services/api/main.go", "services/secret/k.go", "README.md", "services/apis/x"]}`)
	want = []string{
		"repository:default/payments default/api services/api/internal services/api/internal/x.go",
		"repository:default/payments default/api services/api services/api/main.go",
		"repository:other-team/payments other-team/other-api services/api services/api/internal/x.go,services/api/main.go",
		"repository:default/payments default/payments  services/api/internal/x.go,services/api/main.go,services/secret/k.go,README.md,services/apis/x",
	}
	if code != 200 || !slices.Equal(r.rows(), want) || len(r.Unowned) != 0 {
		t.Fatalf("%d\n%q\n%q", code, r.rows(), r.Unowned)
	}

	// Without the whole-repository System, a path only the hidden entity
	// holds is unowned; the limited entity's own paths are held.
	code, r = repoLookup(t, s, `{"url": "https://github.com/acme/payments", "paths": []}`)
	if code != 200 || len(r.Entities) != 0 || r.Unowned == nil {
		t.Errorf("no paths: %d %+v", code, r)
	}
	for _, e := range r.Repositories {
		if e["kind"] != "Repository" {
			t.Errorf("%v", e)
		}
	}

	for body, want := range map[string]int{
		`{"url": "https://github.com/acme/nothing"}`:                 404,
		`{"url": "ftp://x/y"}`:                                       400,
		`{"url": ""}`:                                                400,
		`{"url": "https://github.com/acme/payments", "x": 1}`:        400,
		`{"url": "https://github.com/acme/payments", "paths": [""]}`: 400,
		`{"url": "https://github.com/acme/payments", "paths": [` + strings.Repeat(`"a",`, 1000) + `"a"]}`: 400,
	} {
		if code, _ := repoLookup(t, s, body); code != want {
			t.Errorf("%.80s: %d, want %d", body, code, want)
		}
	}

	// A Repository the user may neither read nor find is none.
	f.deny = func(c map[string]any) bool { return strings.HasPrefix(refOf(c), "repository:") }
	if code, _ := repoLookup(t, s, `{"url": "https://github.com/acme/payments"}`); code != 404 {
		t.Errorf("hidden repositories: %d", code)
	}
	// Permissions that cannot be checked fail the lookup.
	f.status = 503
	if code, _ := repoLookup(t, s, `{"url": "https://github.com/acme/payments"}`); code != 503 {
		t.Errorf("no permissions: %d", code)
	}
}

// Who links a deprecated Repository is warned, on the link.
func TestRepositoryDeprecatedWarning(t *testing.T) {
	s, _ := authzServer(t, repoFixture, "")
	x := s.index()
	if !slices.ContainsFunc(x.problems, func(p Problem) bool {
		return p.Entity == "component:default/api" && p.Severity == "warning" && p.Field == "spec.repositories[2].repository" &&
			p.Message == "repository:default/legacy is deprecated: move to the repository that replaces it"
	}) {
		t.Errorf("%+v", x.problems)
	}
	// Two Repositories of one URL are no problem.
	for _, p := range x.problems {
		if strings.Contains(p.Entity, "repository:") {
			t.Errorf("%+v", p)
		}
	}
}

// A Repository's page shows where it is, where its credentials are kept and
// who is kept in it, as the user may see them; an entity's page its
// Repositories card, only when it names some.
func TestRepositoryCards(t *testing.T) {
	doc := repoFixture + `---
apiVersion: kigumi/v1
kind: Repository
metadata: {name: images}
spec:
  type: oci
  url: oci://ghcr.io/acme/payments
  owner: pay
  credentials: {read: {store: pay-secrets, key: registries/ghcr, property: pull}}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: plain}
spec: {owner: pay}
---
apiVersion: kigumi/v1
kind: SecretStore
metadata: {name: pay-secrets}
spec: {owner: pay, connection: vault, path: teams/pay}
`
	s, f := authzServer(t, doc, "")
	f.deny = denyRefs("component:default/secret", "component:default/findable")
	body := get(s, "/catalog/repository/default/payments", userHdr, "a.b.c").Body.String()
	for _, want := range []string{
		`<a href="https://github.com/acme/payments" target="_blank" rel="noopener noreferrer">https://github.com/acme/payments</a>`,
		`data-k-copy-text="https://github.com/acme/payments"`, "<code>github.com/acme/payments</code>",
		`aria-label="Used by"`, "<code>services/api/internal</code>", "<code>services/worker</code>", "Whole repository",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("payments page has no %q", want)
		}
	}
	for _, hidden := range []string{"services/secret", "services/findable", `aria-label="Repositories"`} {
		if strings.Contains(body, hidden) {
			t.Errorf("payments page shows %q", hidden)
		}
	}
	body = get(s, "/catalog/repository/default/images", userHdr, "a.b.c").Body.String()
	for _, want := range []string{"<code>oci://ghcr.io/acme/payments</code>", `<a href="/catalog/secretstore/default/pay-secrets">pay-secrets</a>: <code>registries/ghcr (pull)</code>`, "Nothing names this repository yet."} {
		if !strings.Contains(body, want) {
			t.Errorf("images page has no %q", want)
		}
	}
	f.deny = denyRefs("secretstore:default/pay-secrets")
	if b := get(s, "/catalog/repository/default/images", userHdr, "d.e.f").Body.String(); strings.Contains(b, "pay-secrets") || !strings.Contains(b, "<code>registries/ghcr (pull)</code>") {
		t.Error("the page names a store the viewer may not see, or lost the key")
	}
	if strings.Contains(body, `href="oci://`) {
		t.Error("an oci:// URL is a link")
	}
	body = get(s, "/catalog/component/default/api", userHdr, "a.b.c").Body.String()
	for _, want := range []string{`aria-label="Repositories"`, "<code>services/api/internal</code>", `k-tone-warning">Deprecated`} {
		if !strings.Contains(body, want) {
			t.Errorf("api page has no %q", want)
		}
	}
	if body := get(s, "/catalog/component/default/plain", userHdr, "a.b.c").Body.String(); strings.Contains(body, `aria-label="Repositories"`) {
		t.Error("a component naming no repository has a Repositories card")
	}
}
