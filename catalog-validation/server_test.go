package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi/spec/plugintest"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"

	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

const testToken = "test-token"

// contracts checks every response the tests get against the plugin
// protocol and entity-validator.v1.
var contracts = plugintest.New(testToken).Provides("entity-validator.v1").Config("README.md")

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	os.Exit(contracts.Main(m))
}

// fakeCatalog answers catalog.v1 lists from its entities.
type fakeCatalog struct {
	mu         sync.Mutex
	entities   []map[string]any
	incomplete bool
	status     int // when not 0, every list fails with it
	lists      []string
	// ancestors are what each entity is inside, by ref, for the queries
	// the plugin makes, as the plugin; queries counts them.
	ancestors map[string][]string
	queries   int
}

func (f *fakeCatalog) set(es ...map[string]any) { f.mu.Lock(); f.entities = es; f.mu.Unlock() }

func (f *fakeCatalog) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.URL.Path == "/_kigumi/cap/catalog.v1/entities/query" {
		f.query(w, r)
		return
	}
	if r.URL.Path == "/_kigumi/cap/catalog.v1/ancestors" {
		if f.status != 0 {
			writeError(w, f.status, "x", "x")
			return
		}
		items := []map[string]any{}
		for ref, as := range f.ancestors {
			items = append(items, map[string]any{"ref": ref, "ancestors": as})
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items, "complete": !f.incomplete})
		return
	}
	kind := r.URL.Query().Get("kind")
	f.lists = append(f.lists, kind)
	if f.status != 0 {
		writeError(w, f.status, "x", "x")
		return
	}
	items := []map[string]any{}
	for _, e := range f.entities {
		ns := r.URL.Query().Get("namespace")
		if catalogspec.KindRefOf(e["apiVersion"].(string), e["kind"].(string)) == kind && (ns == "" || e["metadata"].(map[string]any)["namespace"] == ns) {
			items = append(items, e)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "total": len(items), "complete": !f.incomplete})
}

// query is catalog.v1's queryEntities as the plugin, over all the
// entities, with their ancestors.
func (f *fakeCatalog) query(w http.ResponseWriter, r *http.Request) {
	f.queries++
	var in struct{ Selector entitymatch.Match }
	if r.Header.Get("X-Kigumi-Identity") != "" || json.NewDecoder(r.Body).Decode(&in) != nil || f.status != 0 {
		writeError(w, cmp.Or(f.status, http.StatusBadRequest), "x", "x")
		return
	}
	items := []map[string]any{}
	for _, e := range f.entities {
		b, _ := json.Marshal(e)
		m, err := entitymatch.FromJSON(b)
		if err != nil {
			continue
		}
		m.Ancestors, m.AncestorsKnown = f.ancestors[catalogspec.KindRefOf(m.APIVersion, m.Kind)+":"+m.Namespace+"/"+m.Name], true
		if in.Selector.Matches(m) {
			items = append(items, e)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (f *fakeCatalog) listed(kind string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, k := range f.lists {
		if k == kind {
			n++
		}
	}
	return n
}

func ent(apiVersion, kind, ns, name string, spec map[string]any) map[string]any {
	return map[string]any{"apiVersion": apiVersion, "kind": kind,
		"metadata": map[string]any{"name": name, "namespace": ns, "labels": map[string]any{}}, "spec": spec}
}

func comp(ns, name, typ, env string) map[string]any {
	spec := map[string]any{"owner": "group:" + ns + "/dev", "type": typ}
	if env != "" {
		spec["environment"] = env
	}
	return ent("kigumi/v1", "Component", ns, name, spec)
}

func environment(ns, name, tier string) map[string]any {
	return ent("kigumi/v1", "Environment", ns, name, map[string]any{"owner": "group:default/admins", "tier": tier})
}

// validationRule is a ValidationRule; extra fields go into its spec.
func validationRule(ns, name string, kinds []any, expression, message string, extra map[string]any) map[string]any {
	spec := map[string]any{"owner": "group:default/admins", "match": map[string]any{"kinds": kinds}, "expression": expression, "message": message}
	for k, v := range extra {
		spec[k] = v
	}
	return ent("validation.kigumi/v1", "ValidationRule", ns, name, spec)
}

type harness struct {
	t   *testing.T
	s   *server
	cat *fakeCatalog
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	cat := &fakeCatalog{}
	srv := httptest.NewServer(cat)
	t.Cleanup(srv.Close)
	s := newServer(testToken)
	s.catalog.Core = srv.URL
	if err := s.applyConfig([]byte(`{"globalNamespaces": ["kigumi-system"]}`)); err != nil {
		t.Fatal(err)
	}
	return &harness{t, s, cat}
}

func (h *harness) call(method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testToken)
	rec := httptest.NewRecorder()
	contracts.Handler(h.s).ServeHTTP(rec, req)
	return rec
}

// validate sends the entities and answers the problems by ref.
func (h *harness) validate(mode string, es ...map[string]any) map[string][]problem {
	h.t.Helper()
	return h.validateIn(mode, nil, es...)
}

// validateIn is validate with what the entities are inside, by ref, as
// the catalog sends it; nil, as an older catalog, sends none.
func (h *harness) validateIn(mode string, ancestors map[string][]string, es ...map[string]any) map[string][]problem {
	h.t.Helper()
	body := map[string]any{"mode": mode, "entities": es}
	if ancestors != nil {
		body["ancestors"] = ancestors
	}
	b, _ := json.Marshal(body)
	rec := h.call("POST", "/_kigumi/cap/entity-validator.v1/validate", string(b))
	if rec.Code != http.StatusOK {
		h.t.Fatalf("validate: %d %s", rec.Code, rec.Body)
	}
	var out struct {
		Items []struct {
			Ref      string    `json:"ref"`
			Problems []problem `json:"problems"`
		} `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		h.t.Fatal(err)
	}
	got := map[string][]problem{}
	for _, it := range out.Items {
		got[it.Ref] = it.Problems
	}
	return got
}

func (h *harness) kinds() []string {
	h.t.Helper()
	rec := h.call("GET", "/_kigumi/cap/entity-validator.v1/kinds", "")
	var out struct{ Items []string }
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		h.t.Fatalf("kinds: %d %s", rec.Code, rec.Body)
	}
	return out.Items
}

// The demo's kinds of rule: a field a kind must have, everywhere; a naming
// pattern for production; a team's own convention, in its namespace only.
var (
	needsEnv = validationRule("kigumi-system", "services-name-environment", []any{"component"},
		`has(entity.spec.environment)`, "A service must name the Environment it runs in.",
		map[string]any{"match": map[string]any{"kinds": []any{"component"}, "types": []any{"Service"}}, "field": "spec.environment"})
	prodNames = validationRule("kigumi-system", "production-names", []any{"component", "resource"},
		`tier(entity) != "production" || !entity.metadata.name.endsWith("-dev")`, "Nothing in production is named -dev.",
		map[string]any{"severity": "warning"})
	teamPrefix = validationRule("team-a", "prefix", []any{"component"},
		`entity.metadata.name.startsWith("a-")`, "team-a's components start with a-.", nil)
)

func TestValidate(t *testing.T) {
	h := newHarness(t)
	h.cat.set(needsEnv, prodNames, teamPrefix, environment("kigumi-system", "prod", "production"), environment("kigumi-system", "dev", "development"))
	if got, want := h.kinds(), []string{ruleKind, "environment", "component", "resource"}; !slices.Equal(got, want) {
		t.Errorf("kinds %v, want %v", got, want)
	}
	got := h.validate("load",
		comp("default", "receipts", "service", "environment:kigumi-system/prod"),
		comp("default", "nowhere", "service", ""),
		comp("default", "lib", "library", ""),
		comp("default", "receipts-dev", "service", "environment:kigumi-system/prod"),
		comp("default", "fine-dev", "service", "environment:kigumi-system/dev"),
		comp("team-a", "b-thing", "library", ""),
		comp("team-a", "a-thing", "library", ""),
		comp("team-b", "b-thing", "library", ""),
	)
	want := map[string][]problem{
		"component:default/nowhere":      {{"error", "A service must name the Environment it runs in.", "spec.environment", ruleKind + ":kigumi-system/services-name-environment"}},
		"component:default/receipts-dev": {{"warning", "Nothing in production is named -dev.", "", ruleKind + ":kigumi-system/production-names"}},
		"component:team-a/b-thing":       {{"error", "team-a's components start with a-.", "", ruleKind + ":team-a/prefix"}},
	}
	if !equalProblems(got, want) {
		t.Errorf("got %v\nwant %v", got, want)
	}
}

func equalProblems(a, b map[string][]problem) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if !slices.Equal(v, b[k]) {
			return false
		}
	}
	return true
}

// A rule checks the matches it has: types in any case, namespaces, labels.
func TestMatch(t *testing.T) {
	h := newHarness(t)
	labelled := func(ns, name string, labels map[string]any) map[string]any {
		e := comp(ns, name, "Service", "")
		e["metadata"].(map[string]any)["labels"] = labels
		return e
	}
	r := validationRule("kigumi-system", "r", []any{"component"}, `false`, "no.",
		map[string]any{"match": map[string]any{"kinds": []any{"component"}, "types": []any{"service"}, "namespaces": []any{"default", "ops"}, "labels": map[string]any{"pci": "*", "tier": "gold"}}})
	h.cat.set(r)
	got := h.validate("load",
		labelled("default", "yes", map[string]any{"pci": "x", "tier": "gold"}),
		labelled("ops", "yes", map[string]any{"pci": "", "tier": "gold"}),
		labelled("other", "ns", map[string]any{"pci": "x", "tier": "gold"}),
		labelled("default", "silver", map[string]any{"pci": "x", "tier": "silver"}),
		labelled("default", "nopci", map[string]any{"tier": "gold"}),
		ent("kigumi/v1", "Resource", "default", "kind", map[string]any{"type": "service"}),
	)
	if len(got) != 2 || got["component:default/yes"] == nil || got["component:ops/yes"] == nil {
		t.Errorf("%v", got)
	}
}

// A rule that cannot tell fails closed, with why. In check mode, an
// Environment it cannot see may come with the same change: a warning.
func TestCannotCheck(t *testing.T) {
	h := newHarness(t)
	h.cat.set(prodNames, validationRule("kigumi-system", "env-set", []any{"resource"}, `entity.spec.environment != ""`, "Name an environment.", nil))
	// Named -dev, so the rule needs the tier to tell.
	gone := comp("default", "x-dev", "service", "environment:kigumi-system/gone")
	got := h.validate("load", gone, ent("kigumi/v1", "Resource", "default", "db", map[string]any{}))
	if p := got["component:default/x-dev"]; len(p) != 1 || p[0].Severity != "warning" || !strings.Contains(p[0].Message, `the rule could not check it: tier("environment:kigumi-system/gone"): the catalog has no environment:kigumi-system/gone`) {
		t.Errorf("unknown environment: %v", p)
	}
	if p := got["resource:default/db"]; len(p) != 1 || p[0].Severity != "error" || !strings.Contains(p[0].Message, "Name an environment.; the rule could not check it: no such key: environment") {
		t.Errorf("missing field: %v", p)
	}
	// Proposed: an unknown Environment is a warning even for an error
	// rule, and one proposed with it counts.
	h.cat.set(validationRule("kigumi-system", "prod-only", []any{"component"}, `tier(entity) == "production"`, "Production only.", nil))
	h.s.rules.Forget()
	got = h.validate("check", comp("default", "x", "service", "environment:kigumi-system/new"))
	if p := got["component:default/x"]; len(p) != 1 || p[0].Severity != "warning" {
		t.Errorf("check, unseen: %v", p)
	}
	got = h.validate("load", comp("default", "x", "service", "environment:kigumi-system/new"))
	if p := got["component:default/x"]; len(p) != 1 || p[0].Severity != "error" {
		t.Errorf("load, unseen: %v", p)
	}
	got = h.validate("check", comp("default", "x", "service", "environment:kigumi-system/new"), environment("kigumi-system", "new", "production"))
	if len(got) != 0 {
		t.Errorf("check, proposed together: %v", got)
	}
	// An Environment without a usable tier is not unseen: an error.
	h.cat.set(validationRule("kigumi-system", "prod-only", []any{"component"}, `tier(entity) == "production"`, "Production only.", nil), environment("kigumi-system", "odd", "prod"))
	h.s.envs.Forget()
	got = h.validate("check", comp("default", "x", "service", "environment:kigumi-system/odd"))
	if p := got["component:default/x"]; len(p) != 1 || p[0].Severity != "error" || !strings.Contains(p[0].Message, `environment:kigumi-system/odd has no tier: tier "prod" is not one of`) {
		t.Errorf("bad tier: %v", p)
	}
}

// A rule is validated too: one that cannot be applied says why, and is
// not applied; one that names namespaces it can never check says so.
func TestRuleProblems(t *testing.T) {
	h := newHarness(t)
	broken := validationRule("kigumi-system", "broken", []any{"component"}, `entity.metadata.name.size(`, "x", nil)
	notBool := validationRule("kigumi-system", "not-bool", []any{"component"}, `entity.metadata.name`, "x", nil)
	badKind := validationRule("kigumi-system", "bad-kind", []any{"Component"}, `true`, "x", nil)
	reach := validationRule("team-a", "reach", []any{"component"}, `true`, "x",
		map[string]any{"match": map[string]any{"kinds": []any{"component"}, "namespaces": []any{"team-a", "team-b"}}})
	global := validationRule("kigumi-system", "global", []any{"component"}, `true`, "x",
		map[string]any{"match": map[string]any{"kinds": []any{"component"}, "namespaces": []any{"team-b"}}})
	// A key the selector does not have, and a kind the plugin, which
	// matches kind refs as written, never takes, are not applied either:
	// the one would check more than meant, the other nothing.
	misspelt := validationRule("kigumi-system", "misspelt", []any{"component"}, `true`, "x",
		map[string]any{"match": map[string]any{"kinds": []any{"component"}, "nmes": []any{"pay-*"}}})
	groupless := validationRule("kigumi-system", "groupless", []any{"policy"}, `true`, "x", nil)
	h.cat.set(broken, notBool, badKind, reach, global, misspelt, groupless)
	got := h.validate("load", broken, notBool, badKind, reach, global, misspelt, groupless, comp("default", "c", "service", ""))
	for ref, want := range map[string]string{
		ruleKind + ":kigumi-system/broken":    "spec.expression: ERROR",
		ruleKind + ":kigumi-system/bad-kind":  `spec.match.kinds: "Component" is not a kind ref`,
		ruleKind + ":kigumi-system/misspelt":  `spec: unknown field "nmes"`,
		ruleKind + ":kigumi-system/groupless": `spec.match.kinds[0]: "policy" is not a built-in kind`,
		ruleKind + ":team-a/reach":            "a rule in namespace team-a checks team-a only, never team-b; to check other namespaces, put it in one of catalog-validation's globalNamespaces (kigumi-system)",
	} {
		if p := got[ref]; len(p) != 1 || !strings.HasPrefix(p[0].Field+": "+p[0].Message, want) && !strings.Contains(p[0].Message, want) {
			t.Errorf("%s: %v", ref, p)
		}
	}
	if p := got[ruleKind+":kigumi-system/groupless"]; len(p) != 1 || p[0].Field != "spec.match.kinds[0]" {
		t.Errorf("the problem's field: %v", p)
	}
	if got[ruleKind+":team-a/reach"][0].Severity != "warning" || len(got) != 6 {
		t.Errorf("%v", got)
	}
	// What only evaluating shows, such as a field that is not a bool, is a
	// problem on what it checks.
	if p := got["component:default/c"]; len(p) != 1 || !strings.HasSuffix(p[0].Message, "the rule could not check it: the expression did not give a bool") || p[0].Rule != ruleKind+":kigumi-system/not-bool" {
		t.Errorf("not a bool: %v", p)
	}
	// One that is not a bool when compiled is a problem on the rule.
	h.cat.set(validationRule("kigumi-system", "string", []any{"component"}, `"x"`, "x", nil))
	h.s.rules.Forget()
	if p := h.validate("load", validationRule("kigumi-system", "string", []any{"component"}, `"x"`, "x", nil))[ruleKind+":kigumi-system/string"]; len(p) != 1 || p[0].Field != "spec.expression" || p[0].Message != "must give a bool, not string; the rule is not applied until it is fixed" {
		t.Errorf("string: %v", p)
	}
}

// Until the catalog has once listed every rule, the plugin says it cannot
// check: passing what a missing rule fails would let it merge.
func TestRulesUnavailable(t *testing.T) {
	h := newHarness(t)
	h.cat.incomplete = true
	h.cat.set(needsEnv)
	body, _ := json.Marshal(map[string]any{"mode": "check", "entities": []any{comp("default", "c", "service", "")}})
	for _, c := range []struct{ method, path, body string }{
		{"GET", "/_kigumi/cap/entity-validator.v1/kinds", ""},
		{"POST", "/_kigumi/cap/entity-validator.v1/validate", string(body)},
	} {
		if rec := h.call(c.method, c.path, c.body); rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" {
			t.Errorf("%s: %d %s", c.path, rec.Code, rec.Body)
		}
	}
	// Complete once, it keeps them while the catalog fails.
	h.cat.incomplete = false
	h.s.rules.Forget()
	if got := h.validate("load", comp("default", "c", "service", "")); len(got) != 1 {
		t.Errorf("%v", got)
	}
	h.cat.status = http.StatusBadGateway
	h.s.now = func() time.Time { return time.Now().Add(time.Hour) }
	if got := h.validate("load", comp("default", "c", "service", "")); len(got) != 1 {
		t.Errorf("catalog failing: %v", got)
	}
}

// Environments are read only while a rule calls tier.
func TestEnvironmentsOnlyForTier(t *testing.T) {
	h := newHarness(t)
	h.cat.set(needsEnv, environment("kigumi-system", "prod", "production"))
	h.validate("load", comp("default", "c", "service", "environment:kigumi-system/prod"))
	if n := h.cat.listed("environment"); n != 0 || slices.Contains(h.kinds(), "environment") {
		t.Errorf("%d Environment lists without tier", n)
	}
	h.cat.set(prodNames, environment("kigumi-system", "prod", "production"))
	h.s.rules.Forget()
	h.validate("load", comp("default", "c", "service", "environment:kigumi-system/prod"))
	if n := h.cat.listed("environment"); n == 0 {
		t.Error("Environments not read for tier")
	}
}

func TestRequests(t *testing.T) {
	h := newHarness(t)
	h.cat.set()
	req := httptest.NewRequest("GET", "/_kigumi/manifest", nil)
	rec := httptest.NewRecorder()
	contracts.Handler(h.s).ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("no token: %d", rec.Code)
	}
	if rec := h.call("GET", "/_kigumi/manifest", ""); rec.Code != http.StatusOK {
		t.Errorf("manifest: %d", rec.Code)
	}
	if rec := h.call("GET", "/_kigumi/health", ""); rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "WaitingForConfig") {
		t.Errorf("health before config: %d %s", rec.Code, rec.Body)
	}
	for body, code := range map[string]int{
		`{"globalNamespaces": ["kigumi-system"]}`:            http.StatusNoContent,
		`{"globalNamespaces": ["Not A Namespace"]}`:          http.StatusBadRequest,
		`{"globalNamespaces": ["kigumi-system", "default"]}`: http.StatusBadRequest,
		`{"other": 1}`: http.StatusBadRequest,
	} {
		if rec := h.call("PUT", "/_kigumi/config", body); rec.Code != code {
			t.Errorf("config %s: %d %s", body, rec.Code, rec.Body)
		}
	}
	// A config it refused after one it took leaves it configured.
	if rec := h.call("GET", "/_kigumi/health", ""); rec.Code != http.StatusOK {
		t.Errorf("health: %d %s", rec.Code, rec.Body)
	}
	for _, body := range []string{`{"mode": "x", "entities": []}`, `nope`, `{"mode": "load", "entities": [1]}`} {
		if rec := h.call("POST", "/_kigumi/cap/entity-validator.v1/validate", body); rec.Code != http.StatusBadRequest {
			t.Errorf("validate %s: %d", body, rec.Code)
		}
	}
	if rec := h.call("GET", "/nope", ""); rec.Code != http.StatusNotFound {
		t.Errorf("unknown path: %d", rec.Code)
	}
}

func TestPrintManifest(t *testing.T) {
	var out, errOut bytes.Buffer
	env := map[string]string{"KIGUMI_PLUGIN_NAME": "renamed"}
	if code := realMain([]string{"--manifest"}, func(k string) string { return env[k] }, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	var m struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(out.Bytes(), &m); err != nil || m.Name != "renamed" {
		t.Fatalf("%v %q: %s", err, m.Name, out.String())
	}
}

// While the catalog has not listed every Environment, one it lacks may
// still come: tier says so rather than that it does not exist.
func TestEnvironmentsIncomplete(t *testing.T) {
	h := newHarness(t)
	h.cat.set(validationRule("kigumi-system", "prod-only", []any{"component"}, `tier(entity) == "production"`, "Production only.", nil))
	h.kinds() // the rules, complete; no Environments read yet
	h.cat.incomplete = true
	got := h.validate("load", comp("default", "x", "service", "environment:kigumi-system/prod"))
	if p := got["component:default/x"]; len(p) != 1 || !strings.Contains(p[0].Message, "the catalog has not listed every Environment yet") {
		t.Errorf("%v", p)
	}
}

// An entity gets at most the problems entity-validator.v1 takes.
func TestProblemsCapped(t *testing.T) {
	h := newHarness(t)
	var rules []map[string]any
	for i := range maxProblems + 5 {
		rules = append(rules, validationRule("kigumi-system", "r"+strconv.Itoa(i), []any{"component"}, `false`, "no.", nil))
	}
	h.cat.set(rules...)
	if p := h.validate("load", comp("default", "x", "service", ""))["component:default/x"]; len(p) != maxProblems {
		t.Errorf("%d problems", len(p))
	}
}
