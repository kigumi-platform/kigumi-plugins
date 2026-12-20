package main

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi/spec/plugintest"
)

const testToken = "test-token"

// contracts checks every response the tests get against the plugin
// protocol and entity-defaults.v1.
var contracts = plugintest.New(testToken).Provides("entity-defaults.v1").Config("README.md")

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	os.Exit(contracts.Main(m))
}

func ent(apiVersion, kind, ns, name string, spec map[string]any) map[string]any {
	return map[string]any{"apiVersion": apiVersion, "kind": kind,
		"metadata": map[string]any{"name": name, "namespace": ns}, "spec": spec}
}

func comp(ns, name, typ string) map[string]any {
	return ent("kigumi/v1", "Component", ns, name, map[string]any{"owner": "group:" + ns + "/dev", "type": typ})
}

func withLabels(e map[string]any, labels map[string]any) map[string]any {
	e["metadata"].(map[string]any)["labels"] = labels
	return e
}

// defaultRule is a DefaultRule; extra fields go into its spec.
func defaultRule(ns, name string, kinds []any, set map[string]any, extra map[string]any) map[string]any {
	spec := map[string]any{"owner": "group:default/admins", "match": map[string]any{"kinds": kinds}, "set": set}
	for k, v := range extra {
		spec[k] = v
	}
	return ent("defaults.kigumi/v1", "DefaultRule", ns, name, spec)
}

func labels(kv ...string) map[string]any {
	m := map[string]any{}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	return map[string]any{"metadata": map[string]any{"labels": m}}
}

func specSet(kv ...any) map[string]any {
	m := map[string]any{}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i].(string)] = kv[i+1]
	}
	return map[string]any{"spec": m}
}

type harness struct {
	t *testing.T
	s *server
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	return &harness{t, newServer(testToken)}
}

func (h *harness) call(method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testToken)
	rec := httptest.NewRecorder()
	contracts.Handler(h.s).ServeHTTP(rec, req)
	return rec
}

type answer struct {
	Items []struct {
		Ref string `json:"ref"`
		Set []fill `json:"set"`
	} `json:"items"`
	Problems []problem `json:"problems"`
	raw      string
}

// fills is the answer's fills by entity ref, each as "path=value (rule)".
func (a *answer) fills() map[string][]string {
	out := map[string][]string{}
	for _, it := range a.Items {
		for _, f := range it.Set {
			v, _ := json.Marshal(f.Value)
			out[it.Ref] = append(out[it.Ref], strings.Join(f.Path, ".")+"="+string(v)+" ("+strings.TrimPrefix(f.Rule, ruleKind+":")+")")
		}
	}
	return out
}

// problemsOf is the answer's problems about ref.
func (a *answer) problemsOf(ref string) []problem {
	var out []problem
	for _, p := range a.Problems {
		if p.Ref == ref {
			out = append(out, p)
		}
	}
	return out
}

// defaults sends the entities, with rules as inputs, as a catalog whose
// global namespace is kigumi-system.
func (h *harness) defaults(mode string, rules []map[string]any, es ...map[string]any) *answer {
	h.t.Helper()
	if rules == nil {
		rules = []map[string]any{}
	}
	b, _ := json.Marshal(map[string]any{"mode": mode, "entities": es, "inputs": rules, "globalNamespaces": []string{"kigumi-system"}})
	rec := h.call("POST", "/_kigumi/cap/entity-defaults.v1/defaults", string(b))
	if rec.Code != http.StatusOK {
		h.t.Fatalf("defaults: %d %s", rec.Code, rec.Body)
	}
	a := &answer{raw: rec.Body.String()}
	if err := json.Unmarshal(rec.Body.Bytes(), a); err != nil {
		h.t.Fatal(err)
	}
	return a
}

func rref(ns, name string) string { return ruleKind + ":" + ns + "/" + name }

func TestInputs(t *testing.T) {
	h := newHarness(t)
	rec := h.call("GET", "/_kigumi/cap/entity-defaults.v1/inputs", "")
	var out struct{ Items []string }
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil || !slices.Equal(out.Items, []string{"defaultrule.defaults.kigumi"}) {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}

// Strings are templates against the entity as sent; numbers, bools and
// lists are filled in as written; a map recurses.
func TestDefaults(t *testing.T) {
	h := newHarness(t)
	r := defaultRule("kigumi-system", "env", []any{"component"}, map[string]any{
		"metadata": map[string]any{"labels": map[string]any{"env": "{namespace|afterlast:-}", "team": "{labels.team|uppercase}"},
			"title": "{name|titlecase}", "tags": []any{"go", "pci"}},
		"spec": map[string]any{"lifecycle": "production", "replicas": json.Number("3"), "public": false,
			"ports": []any{json.Number("80"), json.Number("443")}, "profile": map[string]any{"email": "{name}@corp.com"}},
	}, nil)
	a := h.defaults("load", []map[string]any{r},
		withLabels(comp("payments-prod", "receipts-api", "service"), map[string]any{"team": "pay"}),
		comp("default", "lib", "library"))
	want := map[string][]string{
		"component:payments-prod/receipts-api": {
			`metadata.labels.env="prod" (kigumi-system/env)`,
			`metadata.labels.team="PAY" (kigumi-system/env)`,
			`metadata.tags=["go","pci"] (kigumi-system/env)`,
			`metadata.title="Receipts Api" (kigumi-system/env)`,
			`spec.lifecycle="production" (kigumi-system/env)`,
			`spec.ports=[80,443] (kigumi-system/env)`,
			`spec.profile.email="receipts-api@corp.com" (kigumi-system/env)`,
			`spec.public=false (kigumi-system/env)`,
			`spec.replicas=3 (kigumi-system/env)`,
		},
		// No team label: no fill for it, which is no error; no "-" in the
		// namespace: afterlast gives nothing.
		"component:default/lib": {
			`metadata.tags=["go","pci"] (kigumi-system/env)`,
			`metadata.title="Lib" (kigumi-system/env)`,
			`spec.lifecycle="production" (kigumi-system/env)`,
			`spec.ports=[80,443] (kigumi-system/env)`,
			`spec.profile.email="lib@corp.com" (kigumi-system/env)`,
			`spec.public=false (kigumi-system/env)`,
			`spec.replicas=3 (kigumi-system/env)`,
		},
	}
	if got := a.fills(); !equalFills(got, want) {
		t.Errorf("got %v\nwant %v", got, want)
	}
	if len(a.Problems) != 0 {
		t.Errorf("problems: %v", a.Problems)
	}
	// The fill's path is one key per step, so a key with dots or slashes
	// needs no escaping.
	r = defaultRule("kigumi-system", "k8s", []any{"component"}, map[string]any{"metadata": map[string]any{"labels": map[string]any{"app.kubernetes.io/name": "{name}"}}}, nil)
	a = h.defaults("load", []map[string]any{r}, comp("default", "x", "service"))
	if len(a.Items) != 1 || !slices.Equal(a.Items[0].Set[0].Path, []string{"metadata", "labels", "app.kubernetes.io/name"}) {
		t.Errorf("%s", a.raw)
	}
}

func equalFills(a, b map[string][]string) bool {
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

// A template that does not parse is an error on the rule, which is then
// not applied at all.
func TestTemplateDoesNotParse(t *testing.T) {
	h := newHarness(t)
	bad := defaultRule("kigumi-system", "bad", []any{"component"}, map[string]any{
		"metadata": map[string]any{"labels": map[string]any{"env": "{namespace | afterlast:-}", "ok": "fine"}}}, nil)
	unknown := defaultRule("kigumi-system", "unknown", []any{"component"}, specSet("x", "{values.TEAM}"), nil)
	a := h.defaults("load", []map[string]any{bad, unknown}, comp("payments-prod", "x", "service"))
	if len(a.Items) != 0 {
		t.Errorf("a rule that does not parse filled in: %v", a.fills())
	}
	if p := a.problemsOf(rref("kigumi-system", "bad")); len(p) != 1 || p[0].Severity != "error" || p[0].Field != "spec.set.metadata.labels.env" ||
		!strings.Contains(p[0].Message, "unknown field {namespace }") || !strings.HasSuffix(p[0].Message, "the rule is not applied until it is fixed") {
		t.Errorf("bad: %v", p)
	}
	if p := a.problemsOf(rref("kigumi-system", "unknown")); len(p) != 1 || p[0].Field != "spec.set.spec.x" || !strings.Contains(p[0].Message, "unknown field {values.TEAM}") {
		t.Errorf("values are a form's, not an entity's: %v", p)
	}
}

// Only what describes an entity can be set; anything else is an error on
// the rule, whose other fields still apply.
func TestAllowedPaths(t *testing.T) {
	h := newHarness(t)
	r := defaultRule("kigumi-system", "r", []any{"component"}, map[string]any{
		"kind":       "Resource",
		"apiVersion": "x/v1",
		"status":     map[string]any{"a": "b"},
		"metadata": map[string]any{
			"name": "renamed", "namespace": "elsewhere", "uid": "1",
			"labels":      map[string]any{"good": "yes", "num": json.Number("1"), "deep": map[string]any{"x": "y"}},
			"annotations": "not-a-map",
			"title":       json.Number("5"),
			"description": "fine",
			"tags":        []any{"go", json.Number("1")},
			"links":       "x",
			"access":      map[string]any{"teams": []any{"group:default/ops"}},
		},
		"spec": map[string]any{"lifecycle": "production", "gone": nil, "empty": map[string]any{}},
	}, nil)
	a := h.defaults("load", []map[string]any{r}, comp("default", "c", "service"))
	want := []string{
		`metadata.access.teams=["group:default/ops"] (kigumi-system/r)`,
		`metadata.description="fine" (kigumi-system/r)`,
		`metadata.labels.good="yes" (kigumi-system/r)`,
		`spec.lifecycle="production" (kigumi-system/r)`,
	}
	if got := a.fills()["component:default/c"]; !slices.Equal(got, want) {
		t.Errorf("got %v\nwant %v", got, want)
	}
	byField := map[string]string{}
	for _, p := range a.problemsOf(rref("kigumi-system", "r")) {
		if p.Severity != "error" || !strings.HasSuffix(p.Message, "this field is not set, the rule's others are") {
			t.Errorf("%v", p)
		}
		byField[p.Field] = p.Message
	}
	for field, msg := range map[string]string{
		"spec.set.kind":                 "kind cannot be set",
		"spec.set.apiVersion":           "apiVersion cannot be set",
		"spec.set.status":               "status cannot be set",
		"spec.set.metadata.name":        "metadata.name cannot be set",
		"spec.set.metadata.namespace":   "metadata.namespace cannot be set",
		"spec.set.metadata.uid":         "metadata.uid cannot be set",
		"spec.set.metadata.labels.num":  "a label's or annotation's value is a string",
		"spec.set.metadata.labels.deep": "a label's or annotation's value is a string",
		"spec.set.metadata.annotations": "metadata.annotations is a map",
		"spec.set.metadata.title":       "metadata.title is a string",
		"spec.set.metadata.tags":        "metadata.tags is a list of strings",
		"spec.set.metadata.links":       "metadata.links is a list",
		"spec.set.spec.gone":            "null fills nothing in",
		"spec.set.spec.empty":           "an empty map fills nothing in",
	} {
		if !strings.HasPrefix(byField[field], msg) {
			t.Errorf("%s: %q, want %q", field, byField[field], msg)
		}
		delete(byField, field)
	}
	if len(byField) != 0 {
		t.Errorf("unexpected problems: %v", byField)
	}
}

// A global rule fills in every namespace; a team's, its own only, and
// never who may see an entity.
func TestScope(t *testing.T) {
	h := newHarness(t)
	global := defaultRule("kigumi-system", "g", []any{"component"}, map[string]any{
		"spec": map[string]any{"owner": "group:kigumi-system/platform"}, "metadata": map[string]any{"access": map[string]any{"public": true}}}, nil)
	team := defaultRule("team-a", "t", []any{"component"}, map[string]any{
		"spec":     map[string]any{"owner": "group:team-a/dev", "system": "system:team-a/a"},
		"metadata": map[string]any{"access": map[string]any{"public": true}, "labels": map[string]any{"team": "a"}},
	}, map[string]any{"match": map[string]any{"kinds": []any{"component"}, "namespaces": []any{"team-a", "team-b"}}})
	a := h.defaults("load", []map[string]any{global, team}, comp("team-a", "x", "service"), comp("team-b", "y", "service"))
	want := map[string][]string{
		"component:team-a/x": {
			`metadata.labels.team="a" (team-a/t)`,
			`spec.system="system:team-a/a" (team-a/t)`,
			`metadata.access.public=true (kigumi-system/g)`,
			`spec.owner="group:kigumi-system/platform" (kigumi-system/g)`,
		},
		"component:team-b/y": {
			`metadata.access.public=true (kigumi-system/g)`,
			`spec.owner="group:kigumi-system/platform" (kigumi-system/g)`,
		},
	}
	if got := a.fills(); !equalFills(got, want) {
		t.Errorf("got %v\nwant %v", got, want)
	}
	ps := a.problemsOf(rref("team-a", "t"))
	fields := map[string]problem{}
	for _, p := range ps {
		fields[p.Field] = p
	}
	for _, f := range []string{"spec.set.spec.owner", "spec.set.metadata.access.public"} {
		if p := fields[f]; p.Severity != "error" || !strings.Contains(p.Message, "decides who may see an entity, so only a rule in one of the catalog's globalNamespaces (kigumi-system) may set it") {
			t.Errorf("%s: %v", f, p)
		}
	}
	if p := fields["spec.match.namespaces"]; p.Severity != "warning" || !strings.Contains(p.Message, "a rule in namespace team-a fills in team-a only, never team-b") {
		t.Errorf("namespaces: %v", p)
	}
	if len(ps) != 3 || len(a.Problems) != 3 {
		t.Errorf("%v", a.Problems)
	}
}

// Configuration kinds are never filled in, and a rule that matches only
// them says it fills in nothing.
func TestConfigKinds(t *testing.T) {
	h := newHarness(t)
	only := defaultRule("kigumi-system", "only", []any{"validationrule.validation.kigumi", "policy.rbac.kigumi"}, specSet("x", "y"), nil)
	some := defaultRule("kigumi-system", "some", []any{"component", "policy.rbac.kigumi"}, specSet("x", "y"), nil)
	a := h.defaults("load", []map[string]any{only, some},
		ent("rbac.kigumi/v1", "Policy", "default", "p", map[string]any{}),
		ent("defaults.kigumi/v1", "DefaultRule", "default", "d", map[string]any{}),
		comp("default", "c", "service"))
	if got := a.fills(); !equalFills(got, map[string][]string{"component:default/c": {`spec.x="y" (kigumi-system/some)`}}) {
		t.Errorf("%v", got)
	}
	if p := a.problemsOf(rref("kigumi-system", "only")); len(p) != 1 || p[0].Severity != "warning" || p[0].Field != "spec.match.kinds" || !strings.HasSuffix(p[0].Message, "so this rule fills in nothing") {
		t.Errorf("only: %v", p)
	}
	if p := a.problemsOf(rref("kigumi-system", "some")); len(p) != 1 || p[0].Severity != "warning" || !strings.HasPrefix(p[0].Message, "policy.rbac.kigumi: configuration kinds") {
		t.Errorf("some: %v", p)
	}
	if !configKind("validationrule.validation.kigumi") || configKind("component") || configKind("thing.kigumi") || configKind("webhook.example.com") {
		t.Error("configKind")
	}
}

// Rules in the entity's own namespace come first, then global ones, each
// by ref; a loser says so once per winner and field, naming no entity.
func TestPrecedence(t *testing.T) {
	h := newHarness(t)
	platformA := defaultRule("kigumi-system", "a-lifecycle", []any{"component"}, specSet("lifecycle", "production", "tier", "gold"), nil)
	platformB := defaultRule("kigumi-system", "b-lifecycle", []any{"component"}, specSet("lifecycle", "experimental"), nil)
	team := defaultRule("team-a", "lifecycle", []any{"component"}, specSet("lifecycle", "beta"), nil)
	// A field within another's overlaps it: the catalog could not fill in
	// both.
	nested := defaultRule("kigumi-system", "c-nested", []any{"component"}, specSet("tier", map[string]any{"level": "1"}), nil)
	// A template with no value for an entity loses nothing there.
	quiet := defaultRule("kigumi-system", "0-quiet", []any{"component"}, specSet("lifecycle", "{labels.none}"), nil)
	rules := []map[string]any{nested, team, platformB, quiet, platformA}
	var ents []map[string]any
	for i := range 12 {
		ents = append(ents, comp("team-a", "a"+strconv.Itoa(i), "service"))
	}
	ents = append(ents, comp("team-b", "b", "service"))
	a := h.defaults("load", rules, ents...)
	got := a.fills()
	if want := []string{`spec.lifecycle="beta" (team-a/lifecycle)`, `spec.tier="gold" (kigumi-system/a-lifecycle)`}; !slices.Equal(got["component:team-a/a3"], want) {
		t.Errorf("team-a: %v", got["component:team-a/a3"])
	}
	if want := []string{`spec.lifecycle="production" (kigumi-system/a-lifecycle)`, `spec.tier="gold" (kigumi-system/a-lifecycle)`}; !slices.Equal(got["component:team-b/b"], want) {
		t.Errorf("team-b: %v", got["component:team-b/b"])
	}
	tail := " instead, on the entities both fill in, as it comes first: rules in an entity's own namespace before global ones, each by ref; leave the field out of one of them, or narrow its match"
	want := []problem{
		{rref("kigumi-system", "a-lifecycle"), "warning", "spec.lifecycle comes from rule " + rref("team-a", "lifecycle") + tail, "spec.set.spec.lifecycle"},
		{rref("kigumi-system", "b-lifecycle"), "warning", "spec.lifecycle comes from rule " + rref("kigumi-system", "a-lifecycle") + tail, "spec.set.spec.lifecycle"},
		{rref("kigumi-system", "b-lifecycle"), "warning", "spec.lifecycle comes from rule " + rref("team-a", "lifecycle") + tail, "spec.set.spec.lifecycle"},
		{rref("kigumi-system", "c-nested"), "warning", "spec.tier.level comes from rule " + rref("kigumi-system", "a-lifecycle") + tail, "spec.set.spec.tier.level"},
	}
	if !slices.Equal(a.Problems, want) {
		t.Errorf("got %v\nwant %v", a.Problems, want)
	}
}

// when is compiled once per rule; one that does not compile is an error on
// the rule; one that fails on an entity leaves it alone, said once.
func TestWhen(t *testing.T) {
	h := newHarness(t)
	prod := defaultRule("kigumi-system", "prod", []any{"component"}, specSet("lifecycle", "production"), map[string]any{"when": `entity.metadata.namespace.endsWith("-prod")`})
	broken := defaultRule("kigumi-system", "broken", []any{"component"}, specSet("a", "b"), map[string]any{"when": `entity.metadata.name.size(`})
	notBool := defaultRule("kigumi-system", "not-bool", []any{"component"}, specSet("a", "b"), map[string]any{"when": `"x"`})
	tier := defaultRule("kigumi-system", "tier", []any{"component"}, specSet("a", "b"), map[string]any{"when": `tier(entity) == "production"`})
	within := defaultRule("kigumi-system", "within", []any{"component"}, specSet("a", "b"), map[string]any{"when": `within(entity, "domain:commerce")`})
	missing := defaultRule("kigumi-system", "missing", []any{"component"}, specSet("c", "d"), map[string]any{"when": `entity.spec.system == "system:default/x"`})
	costly := defaultRule("kigumi-system", "costly", []any{"component"}, specSet("e", "f"),
		map[string]any{"when": `[1,2,3,4,5,6,7,8,9,10].all(a, [1,2,3,4,5,6,7,8,9,10].all(b, [1,2,3,4,5,6,7,8,9,10].all(c, [1,2,3,4,5,6,7,8,9,10].all(d, a+b+c+d > 0))))`})
	typed := defaultRule("kigumi-system", "typed", []any{"component"}, specSet("g", "h"), map[string]any{"when": `entity.spec.type > 1`})
	withSystem := comp("default", "s", "service")
	withSystem["spec"].(map[string]any)["system"] = "system:default/x"
	a := h.defaults("load", []map[string]any{prod, broken, notBool, tier, within, missing, costly, typed},
		comp("pay-prod", "p", "service"), comp("pay-dev", "d", "service"), comp("default", "n", "service"), withSystem)
	want := map[string][]string{
		"component:pay-prod/p": {`spec.lifecycle="production" (kigumi-system/prod)`},
		"component:default/s":  {`spec.c="d" (kigumi-system/missing)`},
	}
	if got := a.fills(); !equalFills(got, want) {
		t.Errorf("got %v\nwant %v", got, want)
	}
	for ref, w := range map[string]struct{ severity, msg string }{
		rref("kigumi-system", "broken"):   {"error", "ERROR"},
		rref("kigumi-system", "not-bool"): {"error", "must give a bool, not string; the rule is not applied until it is fixed"},
		rref("kigumi-system", "tier"):     {"error", "tier isn't available here"},
		rref("kigumi-system", "within"):   {"error", "within isn't available here"},
		rref("kigumi-system", "missing"):  {"warning", "when fails on some entities, which this rule leaves alone: a field it reads is missing; read one that may be with has() or .?field.orValue()"},
		rref("kigumi-system", "typed"):    {"warning", "when fails on some entities, which this rule leaves alone: a value it reads has a type it does not take"},
		rref("kigumi-system", "costly"):   {"warning", "when fails on some entities, which this rule leaves alone: it does more work than the cost limit of 10000 allows"},
	} {
		if p := a.problemsOf(ref); len(p) != 1 || p[0].Severity != w.severity || p[0].Field != "spec.when" || !strings.Contains(p[0].Message, w.msg) {
			t.Errorf("%s: %v", ref, p)
		}
	}
}

// A rule that cannot be applied says why; one with a match the plugin
// cannot tell is not applied either.
func TestRuleProblems(t *testing.T) {
	h := newHarness(t)
	for name, c := range map[string]struct {
		spec map[string]any
		want string
	}{
		"no owner":      {map[string]any{"match": map[string]any{"kinds": []any{"component"}}, "set": specSet("a", "b")}, "spec.owner: required"},
		"no set":        {map[string]any{"owner": "admins", "match": map[string]any{"kinds": []any{"component"}}}, "spec.set: required"},
		"no kinds":      {map[string]any{"owner": "admins", "match": map[string]any{}, "set": specSet("a", "b")}, "spec.match.kinds: 1 to 20"},
		"bad kind":      {map[string]any{"owner": "admins", "match": map[string]any{"kinds": []any{"Component"}}, "set": specSet("a", "b")}, `spec.match.kinds: "Component" is not a kind ref`},
		"groupless":     {map[string]any{"owner": "admins", "match": map[string]any{"kinds": []any{"policy"}}, "set": specSet("a", "b")}, `spec.match.kinds[0]: "policy" is not a built-in kind`},
		"misspelt":      {map[string]any{"owner": "admins", "match": map[string]any{"kinds": []any{"component"}, "nmes": []any{"x"}}, "set": specSet("a", "b")}, `: spec: unknown field "nmes"`},
		"unknown key":   {map[string]any{"owner": "admins", "match": map[string]any{"kinds": []any{"component"}}, "set": specSet("a", "b"), "sett": 1}, `: spec: unknown field "sett"`},
		"me":            {map[string]any{"owner": "admins", "match": map[string]any{"kinds": []any{"component"}, "owners": []any{"me"}}, "set": specSet("a", "b")}, "spec.match: me and my-groups"},
		"tiers":         {map[string]any{"owner": "admins", "match": map[string]any{"kinds": []any{"component"}, "tiers": []any{"production"}}, "set": specSet("a", "b")}, "spec.match: tiers can't be matched here"},
		"within":        {map[string]any{"owner": "admins", "match": map[string]any{"kinds": []any{"component"}, "within": []any{"domain:commerce"}}, "set": specSet("a", "b")}, "spec.match: within can't be matched here"},
		"problems":      {map[string]any{"owner": "admins", "match": map[string]any{"kinds": []any{"component"}, "problems": "none"}, "set": specSet("a", "b")}, "spec.match: problems can't be matched here"},
		"owners":        {map[string]any{"owner": "admins", "match": map[string]any{"kinds": []any{"component"}, "owners": []any{"dev"}}, "set": specSet("a", "b")}, "spec.match: owners, systems, environments and relations can't be matched here"},
		"not systems":   {map[string]any{"owner": "admins", "match": map[string]any{"kinds": []any{"component"}, "not": []any{map[string]any{"systems": []any{"x"}}}}, "set": specSet("a", "b")}, "spec.match: owners, systems"},
		"filter":        {map[string]any{"owner": "admins", "match": map[string]any{"kinds": []any{"component"}, "filter": "true"}, "set": specSet("a", "b")}, "spec.match.filter is not supported here"},
		"long when":     {map[string]any{"owner": "admins", "match": map[string]any{"kinds": []any{"component"}}, "set": specSet("a", "b"), "when": strings.Repeat(" ", maxWhen) + "true"}, "spec.when: at most 2000 characters"},
		"set not a map": {map[string]any{"owner": "admins", "match": map[string]any{"kinds": []any{"component"}}, "set": "x"}, `: spec: cannot unmarshal string`},
	} {
		r := ent("defaults.kigumi/v1", "DefaultRule", "kigumi-system", "r", c.spec)
		a := h.defaults("load", []map[string]any{r}, comp("default", "c", "service"))
		p := a.problemsOf(rref("kigumi-system", "r"))
		if len(p) != 1 || p[0].Severity != "error" || !strings.Contains(p[0].Field+": "+p[0].Message, c.want) || len(a.Items) != 0 {
			t.Errorf("%s: %v %v", name, p, a.fills())
		}
	}
	// Too many fields to set.
	set := map[string]any{}
	for i := range maxSet + 1 {
		set["f"+strconv.Itoa(i)] = "x"
	}
	a := h.defaults("load", []map[string]any{defaultRule("kigumi-system", "big", []any{"component"}, map[string]any{"spec": set}, nil)}, comp("default", "c", "service"))
	if p := a.problemsOf(rref("kigumi-system", "big")); len(p) != 1 || p[0].Field != "spec.set" || len(a.Items) != 0 {
		t.Errorf("big: %v", p)
	}
	// Too deep.
	deep := map[string]any{"x": "y"}
	for range maxPath {
		deep = map[string]any{"k": deep}
	}
	a = h.defaults("load", []map[string]any{defaultRule("kigumi-system", "deep", []any{"component"}, map[string]any{"spec": deep}, nil)}, comp("default", "c", "service"))
	if p := a.problemsOf(rref("kigumi-system", "deep")); len(p) != 1 || !strings.HasPrefix(p[0].Message, "at most 10 keys deep") {
		t.Errorf("deep: %v", p)
	}
}

// The answer depends only on the request, and comes in the same order
// however the request orders the rules or the keys of set.
func TestDeterministic(t *testing.T) {
	h := newHarness(t)
	set := map[string]any{"spec": map[string]any{}, "metadata": map[string]any{"labels": map[string]any{}}}
	for i := range 30 {
		set["spec"].(map[string]any)["f"+strconv.Itoa(i)] = "v"
		set["metadata"].(map[string]any)["labels"].(map[string]any)["l"+strconv.Itoa(i)] = "{name}"
	}
	var rules []map[string]any
	for i := range 8 {
		rules = append(rules, defaultRule("kigumi-system", "r"+strconv.Itoa(i), []any{"component"}, set, nil))
	}
	first := h.defaults("load", rules, comp("default", "c", "service"), comp("team", "d", "service")).raw
	for range 10 {
		slices.Reverse(rules)
		if got := h.defaults("load", rules, comp("default", "c", "service"), comp("team", "d", "service")).raw; got != first {
			t.Fatalf("answers differ:\n%s\n%s", got, first)
		}
	}
	// A ref sent twice counts once: its first.
	a := h.defaults("load", []map[string]any{
		defaultRule("kigumi-system", "dup", []any{"component"}, specSet("a", "1"), nil),
		defaultRule("kigumi-system", "dup", []any{"component"}, specSet("a", "2"), nil),
	}, comp("default", "c", "service"))
	if got := a.fills()["component:default/c"]; !slices.Equal(got, []string{`spec.a="1" (kigumi-system/dup)`}) || len(a.Problems) != 0 {
		t.Errorf("dup: %v %v", got, a.Problems)
	}
}

// Mode check answers as load does, for proposed entities, and logs that it
// was a check.
func TestCheckMode(t *testing.T) {
	h := newHarness(t)
	var logs bytes.Buffer
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil))) })
	rules := []map[string]any{defaultRule("kigumi-system", "r", []any{"component"}, labels("env", "{namespace|afterlast:-}"), nil),
		defaultRule("team-a", "o", []any{"component"}, specSet("owner", "x"), nil)}
	load := h.defaults("load", rules, comp("team-a", "c", "service"))
	if !strings.Contains(logs.String(), "loaded entities") || strings.Contains(logs.String(), "proposed") {
		t.Errorf("load logs: %s", logs.String())
	}
	logs.Reset()
	check := h.defaults("check", rules, comp("team-a", "c", "service"))
	if check.raw != load.raw || len(check.Items) != 1 || len(check.Problems) != 1 {
		t.Errorf("check %s\nload %s", check.raw, load.raw)
	}
	if !strings.Contains(logs.String(), "proposed entities") || strings.Contains(logs.String(), "loaded") {
		t.Errorf("check logs: %s", logs.String())
	}
}

// An entity gets at most the fills entity-defaults.v1 takes, and an answer
// at most its problems.
func TestCapped(t *testing.T) {
	h := newHarness(t)
	var rules []map[string]any
	for i := range 2 {
		set := map[string]any{}
		for j := range maxSet {
			set["r"+strconv.Itoa(i)+"f"+strconv.Itoa(j)] = "x"
		}
		rules = append(rules, defaultRule("kigumi-system", "r"+strconv.Itoa(i), []any{"component"}, map[string]any{"spec": set}, nil))
	}
	a := h.defaults("load", rules, comp("default", "c", "service"))
	if len(a.Items) != 1 || len(a.Items[0].Set) != maxFills {
		t.Errorf("%d items", len(a.Items))
	}
	if p := a.problemsOf("component:default/c"); len(p) != 1 || p[0].Severity != "warning" {
		t.Errorf("%v", p)
	}
	rules = nil
	for i := range maxProblems + 5 {
		rules = append(rules, defaultRule("kigumi-system", "bad"+strconv.Itoa(i), []any{"component"}, specSet("a", "{x}"), nil))
	}
	if a := h.defaults("load", rules, comp("default", "c", "service")); len(a.Problems) != maxProblems {
		t.Errorf("%d problems", len(a.Problems))
	}
}

func TestRequests(t *testing.T) {
	h := newHarness(t)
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
		`{}`: http.StatusNoContent,
		`{"globalNamespaces": ["kigumi-system"]}`: http.StatusBadRequest, // the catalog's, sent with each request
		`{"other": 1}`: http.StatusBadRequest,
		`[]`:           http.StatusBadRequest,
	} {
		if rec := h.call("PUT", "/_kigumi/config", body); rec.Code != code {
			t.Errorf("config %s: %d %s", body, rec.Code, rec.Body)
		}
	}
	// A config it refused after one it took leaves it configured.
	if rec := h.call("GET", "/_kigumi/health", ""); rec.Code != http.StatusOK {
		t.Errorf("health: %d %s", rec.Code, rec.Body)
	}
	c := `{"apiVersion":"kigumi/v1","kind":"Component","metadata":{"name":"c","namespace":"default"},"spec":{}}`
	g := `, "globalNamespaces": []`
	many := `{"mode":"load","inputs":[],"globalNamespaces":["kigumi-system"],"entities":[` + strings.Repeat(c+",", maxEntities) + c + `]}`
	var tooManyGlobal []string
	for i := range maxGlobal + 1 {
		tooManyGlobal = append(tooManyGlobal, `"ns`+strconv.Itoa(i)+`"`)
	}
	for _, body := range []string{
		`nope`,
		`{"mode": "x", "entities": [` + c + `], "inputs": []` + g + `}`,
		`{"mode": "load", "entities": [], "inputs": []` + g + `}`,
		`{"mode": "load", "entities": [` + c + `]` + g + `}`,
		`{"mode": "load", "entities": [` + c + `], "inputs": null` + g + `}`,
		`{"mode": "load", "entities": [1], "inputs": []` + g + `}`,
		`{"mode": "load", "entities": [{"apiVersion":"kigumi/v1","kind":"Component","metadata":{"name":"c"},"spec":{}}], "inputs": []` + g + `}`,
		`{"mode": "load", "entities": [{"apiVersion":"kigumi/v1","kind":"Component","metadata":{"name":"c","namespace":"default"}}], "inputs": []` + g + `}`,
		`{"mode": "load", "entities": [` + c + `], "inputs": [{"kind":"DefaultRule"}]` + g + `}`,
		`{"mode": "load", "entities": [` + c + `], "inputs": []}`,
		`{"mode": "load", "entities": [` + c + `], "inputs": [], "globalNamespaces": null}`,
		`{"mode": "load", "entities": [` + c + `], "inputs": [], "globalNamespaces": "kigumi-system"}`,
		`{"mode": "load", "entities": [` + c + `], "inputs": [], "globalNamespaces": ["Not A Namespace"]}`,
		`{"mode": "load", "entities": [` + c + `], "inputs": [], "globalNamespaces": [` + strings.Join(tooManyGlobal, ",") + `]}`,
		many,
	} {
		if rec := h.call("POST", "/_kigumi/cap/entity-defaults.v1/defaults", body); rec.Code != http.StatusBadRequest {
			t.Errorf("defaults %.80s: %d %s", body, rec.Code, rec.Body)
		}
	}
	if rec := h.call("POST", "/_kigumi/cap/entity-defaults.v1/defaults", strings.Replace(many, c+",", "", 1)); rec.Code != http.StatusOK {
		t.Errorf("1000 entities: %d", rec.Code)
	}
	if rec := h.call("GET", "/nope", ""); rec.Code != http.StatusNotFound {
		t.Errorf("unknown path: %d", rec.Code)
	}
}

// The global namespaces are the request's, the catalog's one list: a rule
// is global in one answer and a team's in the next as the request says.
func TestGlobalFromRequest(t *testing.T) {
	h := newHarness(t)
	r := `{"apiVersion":"defaults.kigumi/v1","kind":"DefaultRule","metadata":{"name":"r","namespace":"ops"},"spec":{"owner":"admins","match":{"kinds":["component"]},"set":{"spec":{"x":"y"}}}}`
	c := `{"apiVersion":"kigumi/v1","kind":"Component","metadata":{"name":"c","namespace":"default"},"spec":{}}`
	for globals, want := range map[string]int{`["ops"]`: 1, `[]`: 0, `["kigumi-system", "ops"]`: 1} {
		rec := h.call("POST", "/_kigumi/cap/entity-defaults.v1/defaults", `{"mode":"load","entities":[`+c+`],"inputs":[`+r+`],"globalNamespaces":`+globals+`}`)
		var a answer
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &a) != nil || len(a.Items) != want {
			t.Errorf("%s: %d %s", globals, rec.Code, rec.Body)
		}
	}
}

// A load sends its entities in batches with the same inputs: a problem
// about a rule must not depend on which entities a batch holds, so the
// catalog, which shows identical problems once, shows each once. The same
// entities answer the same problems in one batch or split into two, and
// batches alike answer alike.
func TestBatches(t *testing.T) {
	h := newHarness(t)
	rules := []map[string]any{
		defaultRule("kigumi-system", "a", []any{"component"}, specSet("lifecycle", "production"), nil),
		defaultRule("kigumi-system", "b", []any{"component"}, specSet("lifecycle", "beta"), nil),
		defaultRule("team-a", "c", []any{"component"}, specSet("lifecycle", "{spec.type}"), nil),
		defaultRule("kigumi-system", "w", []any{"component"}, specSet("system", "x"), map[string]any{"when": `entity.spec.tier > 1`}),
	}
	var first, second []map[string]any
	for i := range 6 {
		first = append(first, comp("team-a", "a"+strconv.Itoa(i), "service"))
		e := comp("team-b", "b"+strconv.Itoa(i), "library")
		e["spec"].(map[string]any)["tier"] = strconv.Itoa(i) // a string: no overload of >, whatever its value
		second = append(second, e)
	}
	second = append(second, comp("team-a", "z", "website"))
	one := h.defaults("load", rules, first...)
	two := h.defaults("load", rules, second...)
	all := h.defaults("load", rules, append(slices.Clone(first), second...)...)
	union := append(slices.Clone(one.Problems), two.Problems...)
	slices.SortFunc(union, func(a, b problem) int { return strings.Compare(a.Ref+a.Field+a.Message, b.Ref+b.Field+b.Message) })
	union = slices.Compact(union)
	if !slices.Equal(union, all.Problems) {
		t.Errorf("batches %v\nall %v", union, all.Problems)
	}
	// a and b lose to c, b to a; w fails as a field is missing (team-a),
	// and as a type is wrong (team-b).
	if len(all.Problems) != 5 || len(one.Problems) != 3 {
		t.Errorf("%v", all.Problems)
	}
	// Batches of different entities alike answer alike.
	if other := h.defaults("load", rules, comp("team-a", "q", "service"), comp("team-a", "r", "tool")); !slices.Equal(other.Problems, one.Problems) {
		t.Errorf("alike batches: %v\n%v", other.Problems, one.Problems)
	}
	for _, p := range all.Problems {
		for _, e := range append(first, second...) {
			if name := e["metadata"].(map[string]any)["name"].(string); strings.Contains(p.Message, "/"+name) || strings.Contains(p.Message, " "+name) {
				t.Errorf("names an entity: %v", p)
			}
		}
	}
}

func TestPrintManifest(t *testing.T) {
	var out, errOut bytes.Buffer
	env := map[string]string{"KIGUMI_PLUGIN_NAME": "renamed"}
	if code := realMain([]string{"--manifest"}, func(k string) string { return env[k] }, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	var m struct {
		Name     string   `json:"name"`
		Provides []string `json:"provides"`
		Requires []string `json:"requires"`
		Config   struct {
			AdditionalProperties *bool          `json:"additionalProperties"`
			Properties           map[string]any `json:"properties"`
		} `json:"configSchema"`
	}
	if err := json.Unmarshal(out.Bytes(), &m); err != nil || m.Name != "renamed" || !slices.Equal(m.Provides, []string{"entity-defaults.v1"}) || m.Requires != nil ||
		m.Config.AdditionalProperties == nil || *m.Config.AdditionalProperties || len(m.Config.Properties) != 0 {
		t.Fatalf("%v %+v: %s", err, m, out.String())
	}
}
