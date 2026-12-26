package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

// ruleSchema is a configuration kind's, as catalog-defaults' DefaultRule.
const ruleSchema = `x-kigumi-kind: DefaultRule
x-kigumi-api-version: defaults.kigumi/v1
type: object
`

const defaultsFixture = `apiVersion: kigumi/v1
kind: Group
metadata: {name: dev}
---
apiVersion: kigumi/v1
kind: Component
metadata:
  name: c1
  labels: {team: x}
spec: {type: service}
---
apiVersion: kigumi/v1
kind: Component
metadata:
  name: c2
  labels: {env: own}
spec: {type: service, lifecycle: production, owner: dev}
---
apiVersion: defaults.kigumi/v1
kind: DefaultRule
metadata: {name: env, namespace: kigumi-system}
spec: {env: dev}
---
apiVersion: defaults.kigumi/v1
kind: DefaultRule
metadata: {name: own, namespace: default}
spec: {}
`

const (
	envRule = "defaultrule.defaults.kigumi:kigumi-system/env"
	ownRule = "defaultrule.defaults.kigumi:default/own"
)

// defaultsConfig is the config fields for the DefaultRule kind and the
// kigumi-system global namespace.
func defaultsConfig(t *testing.T) string {
	dir := t.TempDir()
	writeFile(t, dir, "rule.yaml", ruleSchema)
	return `,"extraKindSchemas":[` + jsonString(dir) + `],"globalNamespaces":["kigumi-system"]`
}

// envFill fills the env label from the env rule among the inputs, as
// catalog-defaults would.
func envFill(mode string, e map[string]any, inputs []map[string]any) []map[string]any {
	for _, in := range inputs {
		if sentRefOf(in) == envRule {
			spec, _ := in["spec"].(map[string]any)
			return []map[string]any{{"path": []string{"metadata", "labels", "env"}, "value": spec["env"], "rule": envRule}}
		}
	}
	return nil
}

// replaceFile writes content to root/rel in one step, so a poll still
// running from the last tick never reads it half written.
func replaceFile(t *testing.T, root, rel, content string) {
	t.Helper()
	writeFile(t, root, rel+".tmp", content)
	if err := os.Rename(filepath.Join(root, rel+".tmp"), filepath.Join(root, rel)); err != nil {
		t.Fatal(err)
	}
}

func entityJSON(t *testing.T, s *server, path string) map[string]any {
	t.Helper()
	rec := call(s, "GET", "/_kigumi/cap/catalog.v1/entities/"+path, "", testToken)
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil || rec.Code != 200 {
		t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
	}
	return m
}

func dig(m map[string]any, path ...string) any {
	var v any = m
	for _, k := range path {
		mm, _ := v.(map[string]any)
		v = mm[k]
	}
	return v
}

// fillsOf is an entity answer's defaults, one line each: path, plugin, rule
// and "stale" when stale.
func fillsOf(m map[string]any) []string {
	var out []string
	ds, _ := m["defaults"].([]any)
	for _, d := range ds {
		f := d.(map[string]any)
		var path []string
		for _, p := range f["path"].([]any) {
			path = append(path, p.(string))
		}
		line := strings.Join(path, ".") + " " + f["plugin"].(string)
		if r, ok := f["rule"].(string); ok {
			line += " " + r
		}
		if f["stale"] == true {
			line += " stale"
		}
		out = append(out, line)
	}
	return out
}

// TestDefaultsOnLoad checks that the catalog asks the defaults providers in
// core's order with every entity but configuration kinds, as written, and
// the inputs of the kinds each lists; fills only what an entity leaves out,
// a map key by key and nothing an earlier provider filled; refuses fields
// outside the contract, values of the wrong type, and who may see an entity
// from a rule outside the global namespaces; records who filled what; and
// that queries, relations, the entity page and its Source view see what
// they should.
func TestDefaultsOnLoad(t *testing.T) {
	s, _ := newTestServer(t)
	c := coreOf(s)
	first := &testDefaulter{kinds: []string{"defaultrule.defaults.kigumi"}, fill: func(mode string, e map[string]any, in []map[string]any) []map[string]any {
		return append(envFill(mode, e, in),
			map[string]any{"path": []string{"spec", "lifecycle"}, "value": "experimental"},
			map[string]any{"path": []string{"metadata", "annotations"}, "value": map[string]any{"a": "1", "b": "2"}},
			map[string]any{"path": []string{"spec", "owner"}, "value": "dev", "rule": ownRule},
			map[string]any{"path": []string{"metadata", "name"}, "value": "renamed"},
			map[string]any{"path": []string{"metadata", "labels", "n"}, "value": 3},
			map[string]any{"path": []string{"metadata", "title"}, "value": nil},
		)
	}}
	later := &testDefaulter{fill: func(mode string, e map[string]any, in []map[string]any) []map[string]any {
		return []map[string]any{
			{"path": []string{"spec", "lifecycle"}, "value": "later"},
			{"path": []string{"spec", "owner"}, "value": "dev", "rule": envRule},
			{"path": []string{"metadata", "annotations", "b"}, "value": "later"},
		}
	}}
	c.setDefaulter("defs", first)
	c.setDefaulter("later", later)
	root := t.TempDir()
	writeFile(t, root, "all.yaml", defaultsFixture)
	configure(t, s, root, defaultsConfig(t))

	c1 := entityJSON(t, s, "component/default/c1")
	for path, want := range map[string]any{
		"metadata.labels.env":       "dev",
		"metadata.labels.team":      "x",
		"metadata.annotations.a":    "1",
		"metadata.annotations.b":    "2",
		"metadata.name":             "c1",
		"spec.lifecycle":            "experimental",
		"spec.owner":                "group:default/dev",
		"metadata.labels.n":         nil,
		"metadata.title":            nil,
		"metadata.annotations.miss": nil,
	} {
		if got := dig(c1, strings.Split(path, ".")...); got != want {
			t.Errorf("c1 %s = %v, want %v", path, got, want)
		}
	}
	wantFills := []string{
		"metadata.labels.env defs " + envRule,
		"spec.lifecycle defs",
		"metadata.annotations.a defs",
		"metadata.annotations.b defs",
		"spec.owner later " + envRule,
	}
	if got := fillsOf(c1); !reflect.DeepEqual(got, wantFills) {
		t.Errorf("c1 defaults\n got %q\nwant %q", got, wantFills)
	}
	// Relations come from the filled-in entity.
	if !strings.Contains(fmt.Sprint(c1["relations"]), "targetRef:group:default/dev type:ownedBy") {
		t.Errorf("relations %v", c1["relations"])
	}
	// The entity's own values win.
	c2 := entityJSON(t, s, "component/default/c2")
	if dig(c2, "metadata", "labels", "env") != "own" || dig(c2, "spec", "lifecycle") != "production" {
		t.Errorf("c2 overwritten: %v", c2)
	}
	if got := fillsOf(c2); strings.Contains(fmt.Sprint(got), "lifecycle") || strings.Contains(fmt.Sprint(got), "labels.env") || strings.Contains(fmt.Sprint(got), "owner") {
		t.Errorf("c2 defaults %q", got)
	}
	// Configuration kinds are neither sent nor filled in, but are inputs,
	// the same in every call.
	rule := entityJSON(t, s, "DefaultRule/kigumi-system/env")
	if rule["defaults"] != nil || dig(rule, "spec", "lifecycle") != nil {
		t.Errorf("rule filled in: %v", rule)
	}
	c.mu.Lock()
	sent, got, laterGot := fmt.Sprint(first.sent), fmt.Sprint(first.got), fmt.Sprint(later.got)
	c.mu.Unlock()
	if strings.Contains(sent, "defaultrule") || !strings.Contains(sent, "component:default/c1") || !strings.Contains(sent, "group:default/dev") {
		t.Errorf("sent %s", sent)
	}
	if got != "[["+ownRule+" "+envRule+"]]" && got != "[["+envRule+" "+ownRule+"]]" {
		t.Errorf("inputs %s", got)
	}
	c.mu.Lock()
	global := fmt.Sprint(first.global)
	c.mu.Unlock()
	if global != "[kigumi-system]" {
		t.Errorf("globalNamespaces sent %s", global)
	}
	if laterGot != "[[]]" {
		t.Errorf("inputs of a provider that lists none: %s", laterGot)
	}

	// Refused fills are problems of the entity, naming the provider.
	b := problemsJSON(t, s)
	for _, want := range []string{
		`"entity":"component:default/c1","field":"metadata.name","plugin":"defs"`,
		`"message":"not filled in: a label's value is a string","entity":"component:default/c1","field":"metadata.labels.n","plugin":"defs"`,
		`"message":"not filled in: a value is any JSON but null","entity":"component:default/c1","field":"metadata.title","plugin":"defs"`,
		`spec.owner decides who may see the entity, so it is filled in only by a rule in one of the catalog's globalNamespaces or by a provider's own configuration","entity":"component:default/c1","field":"spec.owner","plugin":"defs","rule":"` + ownRule + `"`,
	} {
		if !strings.Contains(b, want) {
			t.Errorf("no %s in\n%s", want, b)
		}
	}
	if strings.Contains(b, `"plugin":"later"`) {
		t.Errorf("a path filled before is a problem: %s", b)
	}

	// Queries and filters see the filled-in entity.
	rec := call(s, "GET", "/_kigumi/cap/catalog.v1/entities?label=env=dev", "", testToken)
	if !strings.Contains(rec.Body.String(), `"name":"c1"`) || strings.Contains(rec.Body.String(), `"name":"c2"`) {
		t.Errorf("label query: %s", rec.Body)
	}
	if !complete(t, s) {
		t.Error("not complete once every defaults provider answered")
	}

	// The page marks what was filled in, linking the rule.
	page := get(s, "/catalog/component/default/c1").Body.String()
	for _, want := range []string{
		`<dt>env</dt><dd>dev <a class="k-meta fill-mark" href="/catalog/defaultrule.defaults.kigumi/kigumi-system/env" title="Filled in by defs, rule ` + envRule + `">default<span class="k-sr">: Filled in by defs, rule ` + envRule + `</span></a></dd>`,
		`<dt>team</dt><dd>x</dd>`,
		`<dt>a</dt><dd>1 <span class="k-meta fill-mark" title="Filled in by defs">default<span class="k-sr">: Filled in by defs</span></span></dd>`,
		`<li><code>lifecycle</code> <span class="k-meta fill-mark" title="Filled in by defs">`,
		`<li><code>owner</code> <a class="k-meta fill-mark"`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("page: no %q in\n%s", want, page)
		}
	}
	// Its source keeps the entity as written.
	for _, format := range []string{"yaml", "json"} {
		src := get(s, "/catalog/component/default/c1/source?raw=1&format="+format).Body.String()
		if strings.Contains(src, "experimental") || strings.Contains(src, "env") || strings.Contains(src, "defaults") || !strings.Contains(src, "team") {
			t.Errorf("%s source shows what was filled in:\n%s", format, src)
		}
	}
	if p := get(s, "/catalog/component/default/c1/source").Body.String(); !strings.Contains(p, "without the 5 fields entity-defaults providers filled in") {
		t.Errorf("source page: %s", p)
	}
	if p := get(s, "/catalog/defaultrule.defaults.kigumi/kigumi-system/env/source").Body.String(); !strings.Contains(p, "As served by the catalog API") {
		t.Errorf("source page of an entity with nothing filled in: %s", p)
	}
	if bad := c.bad; len(bad) > 0 {
		t.Errorf("requests that broke the rules: %v", bad)
	}
}

// TestDefaultsCacheAndStale checks that an answer is kept per entity and
// inputs, so only what changed is sent; that a provider that cannot be
// asked gives its last answer, stale, for unchanged entities and none for
// changed ones, with one problem saying so; and that once it answers again
// its defaults are fresh without waiting for a source to change.
func TestDefaultsCacheAndStale(t *testing.T) {
	s, ft := newTestServer(t)
	c := coreOf(s)
	d := &testDefaulter{kinds: []string{"defaultrule.defaults.kigumi"}, fill: envFill}
	c.setDefaulter("defs", d)
	root := t.TempDir()
	writeFile(t, root, "all.yaml", defaultsFixture)
	configure(t, s, root, defaultsConfig(t))
	calls := func() int {
		c.mu.Lock()
		defer c.mu.Unlock()
		return len(d.sent)
	}
	lastSent := func() string {
		c.mu.Lock()
		defer c.mu.Unlock()
		return fmt.Sprint(d.sent[len(d.sent)-1])
	}
	if calls() != 1 {
		t.Fatalf("%d calls", calls())
	}
	// Nothing changed: not asked again.
	ft.tick()
	if calls() != 1 {
		t.Fatalf("asked again with nothing changed: %d calls", calls())
	}
	// A new entity alone is sent.
	replaceFile(t, root, "more.yaml", "apiVersion: kigumi/v1\nkind: Component\nmetadata: {name: c3}\nspec: {type: service}\n")
	ft.tick()
	if calls() != 2 || lastSent() != "[component:default/c3]" {
		t.Fatalf("%d calls, last %s", calls(), lastSent())
	}
	if got := dig(entityJSON(t, s, "component/default/c3"), "metadata", "labels", "env"); got != "dev" {
		t.Errorf("c3 env %v", got)
	}
	// Changed inputs: every entity is sent again.
	replaceFile(t, root, "all.yaml", strings.Replace(defaultsFixture, "spec: {env: dev}", "spec: {env: test}", 1))
	ft.tick()
	if calls() != 3 || !strings.Contains(lastSent(), "component:default/c1") || !strings.Contains(lastSent(), "component:default/c3") {
		t.Fatalf("%d calls, last %s", calls(), lastSent())
	}
	if got := dig(entityJSON(t, s, "component/default/c1"), "metadata", "labels", "env"); got != "test" {
		t.Errorf("c1 env %v after the rule changed", got)
	}

	// Unavailable: c3 changes, the rest do not.
	c.mu.Lock()
	d.status = 500
	c.mu.Unlock()
	replaceFile(t, root, "more.yaml", "apiVersion: kigumi/v1\nkind: Component\nmetadata: {name: c3}\nspec: {type: website}\n")
	ft.tick()
	c1 := entityJSON(t, s, "component/default/c1")
	if dig(c1, "metadata", "labels", "env") != "test" || !reflect.DeepEqual(fillsOf(c1), []string{"metadata.labels.env defs " + envRule + " stale"}) {
		t.Errorf("c1 while unavailable: %v %q", dig(c1, "metadata", "labels"), fillsOf(c1))
	}
	if c3 := entityJSON(t, s, "component/default/c3"); dig(c3, "metadata", "labels", "env") != nil || c3["defaults"] != nil {
		t.Errorf("c3 changed while unavailable: %v", c3)
	}
	want := `"message":"entity-defaults provider defs unavailable: 500 provider_unavailable: x; 3 entities use its last answer, 1 have none of its defaults"`
	if b := problemsJSON(t, s); !strings.Contains(b, want) {
		t.Errorf("no %s in %s", want, b)
	}
	// Still complete: it answered once, and its last answer stands.
	if !complete(t, s) {
		t.Error("not complete while a provider that answered is down")
	}
	// Back: the next round asks it, though no source changed.
	c.mu.Lock()
	d.status = 0
	c.mu.Unlock()
	ft.tick()
	if lastSent() != "[component:default/c3]" {
		t.Errorf("sent %s once back", lastSent())
	}
	if got := fillsOf(entityJSON(t, s, "component/default/c1")); !reflect.DeepEqual(got, []string{"metadata.labels.env defs " + envRule}) {
		t.Errorf("c1 once back %q", got)
	}
	if got := dig(entityJSON(t, s, "component/default/c3"), "metadata", "labels", "env"); got != "test" {
		t.Errorf("c3 once back %v", got)
	}
	if b := problemsJSON(t, s); strings.Contains(b, "unavailable") {
		t.Errorf("problem stays: %s", b)
	}
	// Again nothing to ask: no rebuild, no call.
	n := calls()
	before := s.index()
	ft.tick()
	if calls() != n || s.index() != before {
		t.Error("asked or rebuilt with nothing changed")
	}
}

// TestDefaultsEmptyFirstAnswerCompletes checks that a provider's first
// answer completes the catalog even when it fills nothing, so the index it
// builds is the same as the one before but for being complete.
func TestDefaultsEmptyFirstAnswerCompletes(t *testing.T) {
	soon := defaultsSoon
	defaultsSoon = 10 * time.Millisecond
	t.Cleanup(func() { defaultsSoon = soon })
	s, _ := newTestServer(t)
	c := coreOf(s)
	d := &testDefaulter{fill: func(string, map[string]any, []map[string]any) []map[string]any { return nil }, starting: true}
	c.setDefaulter("defs", d)
	root := t.TempDir()
	writeFile(t, root, "all.yaml", defaultsFixture)
	configure(t, s, root, defaultsConfig(t))
	if complete(t, s) {
		t.Fatal("complete before the defaults provider answered")
	}
	c.mu.Lock()
	d.starting = false
	c.mu.Unlock()
	eventually(t, "complete once the provider answered nothing", func() bool { return complete(t, s) })
}

// TestDefaultsStartingAndComplete checks that the catalog is not complete
// while a defaults provider has not answered since start, that one starting
// is not a problem but is asked again soon, without a source changing, and
// that a provider core lists later makes it incomplete until it answers.
func TestDefaultsStartingAndComplete(t *testing.T) {
	soon := defaultsSoon
	defaultsSoon = 10 * time.Millisecond
	t.Cleanup(func() { defaultsSoon = soon })
	s, ft := newTestServer(t)
	c := coreOf(s)
	d := &testDefaulter{kinds: []string{"defaultrule.defaults.kigumi"}, fill: envFill, starting: true}
	c.setDefaulter("defs", d)
	root := t.TempDir()
	writeFile(t, root, "all.yaml", defaultsFixture)
	configure(t, s, root, defaultsConfig(t))
	if complete(t, s) {
		t.Fatal("complete before the defaults provider answered")
	}
	if b := problemsJSON(t, s); strings.Contains(b, "defs") {
		t.Errorf("a provider starting is reported: %s", b)
	}
	c.mu.Lock()
	d.starting = false
	c.mu.Unlock()
	eventually(t, "defaults once started", func() bool {
		return dig(entityJSON(t, s, "component/default/c1"), "metadata", "labels", "env") == "dev"
	})
	if !complete(t, s) {
		t.Fatal("not complete once the provider answered")
	}

	// A provider listed later, failing, keeps it incomplete until it answers.
	c.setDefaulter("more", &testDefaulter{status: 500, fill: envFill})
	ft.tick()
	if complete(t, s) {
		t.Fatal("complete before a new provider answered")
	}
	c.mu.Lock()
	c.defaulters["more"].status = 0
	c.mu.Unlock()
	ft.tick()
	if !complete(t, s) {
		t.Fatal("not complete once the new provider answered")
	}
	// The list failing keeps the last answers, with a problem.
	c.mu.Lock()
	c.defaultsListStatus = 500
	c.mu.Unlock()
	ft.tick()
	if b := problemsJSON(t, s); !strings.Contains(b, "cannot list entity-defaults providers: 500 internal") {
		t.Errorf("list failure: %s", b)
	}
	if got := fillsOf(entityJSON(t, s, "component/default/c1")); !reflect.DeepEqual(got, []string{"metadata.labels.env defs " + envRule + " stale"}) {
		t.Errorf("c1 while the list fails: %q", got)
	}
}

// TestDefaultsProblems checks that what a provider says is wrong shows
// against the entity it names, with the provider, and against no entity
// when it names one the catalog does not have.
func TestDefaultsProblems(t *testing.T) {
	s, _ := newTestServer(t)
	c := coreOf(s)
	c.setDefaulter("defs", &testDefaulter{kinds: []string{"defaultrule.defaults.kigumi"}, fill: envFill, problems: []map[string]string{
		{"ref": envRule, "severity": "error", "message": "template does not parse", "field": "spec.env"},
		{"ref": "component:default/c1", "severity": "warning", "message": "two rules fill env"},
		{"ref": "component:default/gone", "severity": "error", "message": "about nothing"},
	}})
	root := t.TempDir()
	writeFile(t, root, "all.yaml", defaultsFixture)
	configure(t, s, root, defaultsConfig(t))
	b := problemsJSON(t, s)
	for _, want := range []string{
		`"line":19,"severity":"error","message":"template does not parse","entity":"` + envRule + `","field":"spec.env","plugin":"defs"}`,
		`"severity":"warning","message":"two rules fill env","entity":"component:default/c1","plugin":"defs"}`,
		`{"source":"defs","line":0,"severity":"error","message":"component:default/gone: about nothing","plugin":"defs"}`,
	} {
		if !strings.Contains(b, want) {
			t.Errorf("no %s in\n%s", want, b)
		}
	}
	if strings.Count(b, "template does not parse") != 1 {
		t.Errorf("a problem repeats: %s", b)
	}
}

// TestDefaultsFillTheKept checks that of several definitions of an entity
// the one the index keeps is the one sent and filled in.
func TestDefaultsFillTheKept(t *testing.T) {
	s, _ := newTestServer(t)
	c := coreOf(s)
	d := &testDefaulter{kinds: []string{"defaultrule.defaults.kigumi"}, fill: envFill}
	c.setDefaulter("defs", d)
	root := t.TempDir()
	writeFile(t, root, "all.yaml", defaultsFixture)
	writeFile(t, root, "z.yaml", "apiVersion: kigumi/v1\nkind: Component\nmetadata:\n  name: c1\n  labels: {team: dup}\nspec: {type: service}\n")
	configure(t, s, root, defaultsConfig(t))
	c1 := entityJSON(t, s, "component/default/c1")
	if dig(c1, "metadata", "labels", "team") != "x" || dig(c1, "metadata", "labels", "env") != "dev" {
		t.Errorf("c1 %v", dig(c1, "metadata", "labels"))
	}
	c.mu.Lock()
	sent := fmt.Sprint(d.sent)
	c.mu.Unlock()
	if strings.Count(sent, "component:default/c1") != 1 {
		t.Errorf("sent %s", sent)
	}
}

// TestDefaultsBatches checks that entities go in batches of at most 1000,
// each with the same inputs.
func TestDefaultsBatches(t *testing.T) {
	s, _ := newTestServer(t)
	c := coreOf(s)
	// The same problems in every batch, shown once.
	d := &testDefaulter{kinds: []string{"defaultrule.defaults.kigumi"}, fill: envFill, problems: []map[string]string{
		{"ref": envRule, "severity": "warning", "message": "said in every batch"},
		{"ref": "component:default/n0", "severity": "warning", "message": "about n0"},
	}}
	c.setDefaulter("defs", d)
	var b strings.Builder
	b.WriteString(defaultsFixture)
	for i := range 1001 {
		fmt.Fprintf(&b, "---\napiVersion: kigumi/v1\nkind: Component\nmetadata: {name: n%d}\nspec: {type: service}\n", i)
	}
	root := t.TempDir()
	writeFile(t, root, "all.yaml", b.String())
	configure(t, s, root, defaultsConfig(t))
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(d.sent) != 2 || len(d.sent[0]) != 1000 || len(d.sent[1]) != 1001+3-1000 || !slices.Equal(d.got[0], d.got[1]) || len(d.got[0]) != 2 {
		t.Errorf("batches of %d and inputs %v", len(d.sent), d.got)
	}
	if e := s.index().get("component:default/n1000"); e == nil || e.Metadata.Labels["env"] != "dev" {
		t.Error("the second batch is not filled in")
	}
	for _, msg := range []string{"said in every batch", "about n0"} {
		if n := strings.Count(fmt.Sprint(s.index().problems), msg); n != 1 {
			t.Errorf("%q shown %d times", msg, n)
		}
	}
}

// TestDefaultsOnCheck checks that catalog.v1 check fills in the proposed
// entities, in mode check, with the catalog's inputs merged with the files'
// (a file's replacing the catalog's), before the validators see them, and
// fails when a provider cannot be asked.
func TestDefaultsOnCheck(t *testing.T) {
	s, _ := newTestServer(t)
	c := coreOf(s)
	d := &testDefaulter{kinds: []string{"defaultrule.defaults.kigumi"}, fill: func(mode string, e map[string]any, in []map[string]any) []map[string]any {
		return append(envFill(mode, e, in), map[string]any{"path": []string{"metadata", "name"}, "value": "x"})
	}}
	c.setDefaulter("defs", d)
	c.setValidator("envs", &testValidator{kinds: []string{"component"}, check: func(mode string, e map[string]any) []map[string]string {
		return []map[string]string{{"severity": "warning", "message": fmt.Sprint("env ", dig(e, "metadata", "labels", "env"))}}
	}})
	root := t.TempDir()
	writeFile(t, root, "all.yaml", defaultsFixture)
	configure(t, s, root, defaultsConfig(t))

	files := `apiVersion: kigumi/v1
kind: Component
metadata: {name: new}
spec: {type: service}
---
apiVersion: defaults.kigumi/v1
kind: DefaultRule
metadata: {name: env, namespace: kigumi-system}
spec: {env: staging}
`
	check := func() []string {
		body, _ := json.Marshal(map[string]any{"files": []map[string]string{{"name": "new.yaml", "content": files}}})
		rec := call(s, "POST", "/_kigumi/cap/catalog.v1/check", string(body), testToken)
		var out struct{ Problems []checkProblem }
		json.Unmarshal(rec.Body.Bytes(), &out)
		var got []string
		for _, p := range out.Problems {
			got = append(got, fmt.Sprintf("%s:%d: %s: %s", p.File, p.Line, p.Severity, p.Message))
		}
		return got
	}
	got := check()
	for _, want := range []string{
		"new.yaml:1: warning: component:default/new: env staging (envs)",
		"new.yaml:1: error: component:default/new: metadata.name: not filled in: only metadata.labels, annotations, title, description, tags, links, access and spec may be filled in (defs)",
	} {
		if !slices.Contains(got, want) {
			t.Errorf("no %q in %q", want, got)
		}
	}
	c.mu.Lock()
	mode, sent := d.calls[len(d.calls)-1], fmt.Sprint(d.sent[len(d.sent)-1])
	c.mu.Unlock()
	// The files hold a rule, so the catalog's other entities go too, after
	// the files' own; only the files' are filled in.
	if mode != "check" || sent != "[component:default/new component:default/c1 component:default/c2 group:default/dev]" {
		t.Errorf("asked %s with %s", mode, sent)
	}
	for _, p := range got {
		if strings.Contains(p, "c1") {
			t.Errorf("an entity of the catalog reported: %s", p)
		}
	}
	// A file's entity goes once, in place of the catalog's.
	files = "apiVersion: kigumi/v1\nkind: Component\nmetadata: {name: c1}\nspec: {type: website}\n---\napiVersion: defaults.kigumi/v1\nkind: DefaultRule\nmetadata: {name: env, namespace: kigumi-system}\nspec: {env: staging}\n"
	check()
	c.mu.Lock()
	sent = fmt.Sprint(d.sent[len(d.sent)-1])
	c.mu.Unlock()
	if strings.Count(sent, "component:default/c1") != 1 {
		t.Errorf("sent %s", sent)
	}
	// Without an input kind in the files, only their entities go.
	files = "apiVersion: kigumi/v1\nkind: Component\nmetadata: {name: new}\nspec: {type: service}\n"
	check()
	c.mu.Lock()
	sent = fmt.Sprint(d.sent[len(d.sent)-1])
	c.mu.Unlock()
	if sent != "[component:default/new]" {
		t.Errorf("sent %s without a rule in the files", sent)
	}
	// Nothing of a check is kept.
	if s.index().get("component:default/new") != nil {
		t.Error("a checked entity is in the catalog")
	}
	c.mu.Lock()
	d.status = 500
	c.mu.Unlock()
	if got := check(); !slices.Contains(got, ":0: error: entity-defaults provider defs unavailable: 500 provider_unavailable: x") {
		t.Errorf("unavailable provider: %q", got)
	}
}

// TestDefaultsRuleOnlyCheck checks that a check of rules alone, which hold
// no entity to fill in, sends the catalog's entities so the provider can say
// what is wrong with the rules, shown at the rule's file and line, and that
// what it says of the catalog's own entities is left out.
func TestDefaultsRuleOnlyCheck(t *testing.T) {
	s, _ := newTestServer(t)
	c := coreOf(s)
	d := &testDefaulter{kinds: []string{"defaultrule.defaults.kigumi"}, fill: envFill, problems: []map[string]string{
		{"ref": "defaultrule.defaults.kigumi:kigumi-system/new", "severity": "error", "message": "template does not parse", "field": "spec.env"},
		{"ref": "component:default/c1", "severity": "warning", "message": "about the catalog's own"},
	}}
	c.setDefaulter("defs", d)
	root := t.TempDir()
	writeFile(t, root, "all.yaml", defaultsFixture)
	configure(t, s, root, defaultsConfig(t))
	files := "apiVersion: defaults.kigumi/v1\nkind: DefaultRule\nmetadata: {name: new, namespace: kigumi-system}\nspec: {env: x}\n"
	body, _ := json.Marshal(map[string]any{"files": []map[string]string{{"name": "rules.yaml", "content": files}}})
	b := call(s, "POST", "/_kigumi/cap/catalog.v1/check", string(body), testToken).Body.String()
	want := `{"file":"rules.yaml","line":1,"severity":"error","message":"defaultrule.defaults.kigumi:kigumi-system/new: spec.env: template does not parse (defs)"}`
	if !strings.Contains(b, want) || strings.Contains(b, "the catalog's own") {
		t.Errorf("check: %s", b)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(d.sent) != 2 || fmt.Sprint(d.sent[1]) != "[component:default/c1 component:default/c2 group:default/dev]" || d.calls[1] != "check" ||
		!slices.Contains(d.got[1], "defaultrule.defaults.kigumi:kigumi-system/new") {
		t.Errorf("asked %v with %v, inputs %v", d.calls, d.sent, d.got)
	}
}

// TestDefaultsCheckEffects checks that a check of rules says what they
// would change of the fields filled in on the catalog's other entities, by
// rule: fields filled that are not now, filled with another value, and no
// longer filled, at the rule's file and line when the files hold it; that
// a check of no rule says nothing of it, nor one a provider could not
// answer; and that only entities the caller may read count.
func TestDefaultsCheckEffects(t *testing.T) {
	const newRule = "defaultrule.defaults.kigumi:kigumi-system/new"
	const overRule = "defaultrule.defaults.kigumi:kigumi-system/over"
	fill := func(mode string, e map[string]any, in []map[string]any) []map[string]any {
		out := envFill(mode, e, in)
		for _, i := range in {
			switch sentRefOf(i) {
			case newRule:
				out = append(out, map[string]any{"path": []string{"metadata", "labels", "tier"}, "value": "gold", "rule": newRule})
			case overRule: // first, so it wins env
				out = append([]map[string]any{{"path": []string{"metadata", "labels", "env"}, "value": "dev", "rule": overRule}}, out...)
			}
		}
		return out
	}
	s, f := authzServer(t, defaultsFixture, defaultsConfig(t))
	c := coreOf(s)
	c.setDefaulter("defs", &testDefaulter{kinds: []string{"defaultrule.defaults.kigumi"}, fill: fill})
	applyAndWait(t, s, "{"+strings.TrimPrefix(defaultsConfig(t), ",")+"}")
	eventually(t, "env filled", func() bool {
		return dig(entityJSON(t, s, "component/default/c1"), "metadata", "labels", "env") == "dev"
	})
	check := func(user bool, files string) map[string]any {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"files": []map[string]string{{"name": "rules.yaml", "content": files}}})
		hdr := []string{}
		if user {
			hdr = []string{userHdr, "tok.en.sig"}
		}
		rec := call(s, "POST", "/_kigumi/cap/catalog.v1/check", string(body), testToken, hdr...)
		var m map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil || rec.Code != 200 {
			t.Fatalf("check: %d %s", rec.Code, rec.Body)
		}
		return m
	}
	effects := func(m map[string]any) string { // in checkEffect's field order
		b, _ := json.Marshal(m["defaults"])
		var es []checkEffect
		json.Unmarshal(b, &es)
		b, _ = json.Marshal(es)
		return string(b)
	}
	const env = "apiVersion: defaults.kigumi/v1\nkind: DefaultRule\nmetadata: {name: env, namespace: kigumi-system}\n"
	const added = "---\napiVersion: defaults.kigumi/v1\nkind: DefaultRule\nmetadata: {name: new, namespace: kigumi-system}\nspec: {}\n"

	// c1 and the group have env dev from the rule; c2 its own.
	got := effects(check(false, env+"spec: {env: prod}\n"+added))
	want := `[{"rule":"` + envRule + `","plugin":"defs","file":"rules.yaml","line":1,"entities":2,"filled":0,"changed":2,"unfilled":0,"examples":["component:default/c1","group:default/dev"]},` +
		`{"rule":"` + newRule + `","plugin":"defs","file":"rules.yaml","line":6,"entities":3,"filled":3,"changed":0,"unfilled":0,"examples":["component:default/c1","component:default/c2","group:default/dev"]}]`
	if got != want {
		t.Errorf("changed and added:\n got %s\nwant %s", got, want)
	}
	// A null value is refused, so the rule no longer fills env.
	got = effects(check(false, env+"spec: {}\n"))
	want = `[{"rule":"` + envRule + `","plugin":"defs","file":"rules.yaml","line":1,"entities":2,"filled":0,"changed":0,"unfilled":2,"examples":["component:default/c1","group:default/dev"]}]`
	if got != want {
		t.Errorf("unfilled:\n got %s\nwant %s", got, want)
	}
	// A rule filling env first takes it from the env rule, with the same value.
	got = effects(check(false, "apiVersion: defaults.kigumi/v1\nkind: DefaultRule\nmetadata: {name: over, namespace: kigumi-system}\nspec: {}\n"))
	want = `[{"rule":"` + envRule + `","plugin":"defs","entities":2,"filled":0,"changed":0,"unfilled":2,"examples":["component:default/c1","group:default/dev"]},` +
		`{"rule":"` + overRule + `","plugin":"defs","file":"rules.yaml","line":1,"entities":2,"filled":2,"changed":0,"unfilled":0,"examples":["component:default/c1","group:default/dev"]}]`
	if got != want {
		t.Errorf("taken over:\n got %s\nwant %s", got, want)
	}
	if got := effects(check(false, env+"spec: {env: dev}\n")); got != "[]" {
		t.Errorf("unchanged rule: %s", got)
	}
	if m := check(false, "apiVersion: kigumi/v1\nkind: Component\nmetadata: {name: c3}\nspec: {type: service}\n"); m["defaults"] != nil {
		t.Errorf("no rule in the files: %v", m["defaults"])
	}

	// Only what the caller may read.
	f.mu.Lock()
	f.deny = denyRefs("group:default/dev")
	f.mu.Unlock()
	got = effects(check(true, env+"spec: {env: prod}\n"))
	want = `[{"rule":"` + envRule + `","plugin":"defs","file":"rules.yaml","line":1,"entities":1,"filled":0,"changed":1,"unfilled":0,"examples":["component:default/c1"]}]`
	if got != want {
		t.Errorf("readable only:\n got %s\nwant %s", got, want)
	}

	// A provider that cannot answer leaves what would change unknown.
	c.mu.Lock()
	c.defaulters["defs"].status = 500
	c.mu.Unlock()
	if m := check(false, env+"spec: {env: prod}\n"); m["defaults"] != nil {
		t.Errorf("provider down: %v", m["defaults"])
	}
}

// TestDefaultsRuleRedacted checks that a fill's rule the user may not read
// is left out of the entity answer, like a relation to it.
func TestDefaultsRuleRedacted(t *testing.T) {
	s, f := authzServer(t, defaultsFixture, defaultsConfig(t))
	coreOf(s).setDefaulter("defs", &testDefaulter{kinds: []string{"defaultrule.defaults.kigumi"}, fill: envFill})
	applyAndWait(t, s, "{"+strings.TrimPrefix(defaultsConfig(t), ",")+"}")
	read := func() []string {
		var m map[string]any
		json.Unmarshal(userCall(s, "/_kigumi/cap/catalog.v1/entities/component/default/c1").Body.Bytes(), &m)
		return fillsOf(m)
	}
	if got := read(); !reflect.DeepEqual(got, []string{"metadata.labels.env defs " + envRule}) {
		t.Errorf("readable rule: %q", got)
	}
	f.mu.Lock()
	f.deny = denyRefs(envRule)
	f.mu.Unlock()
	if got := read(); !reflect.DeepEqual(got, []string{"metadata.labels.env defs"}) {
		t.Errorf("unreadable rule: %q", got)
	}
}

// TestFillIn checks the fill rules on documents: only where there is no
// value (a null is none), a map key by key, nothing past a value of the
// entity's own, an earlier fill first; and that the document given stays
// as it was.
func TestFillIn(t *testing.T) {
	doc := `apiVersion: kigumi/v1
kind: Component
metadata:
  name: c
  labels: {a: own}
  description: ~
spec: {type: service, deep: flat}
`
	var n yaml.Node
	if err := yaml.Unmarshal([]byte(doc), &n); err != nil {
		t.Fatal(err)
	}
	node := n.Content[0]
	e, msgs := decodeEntity(node, nil)
	fill := func(path string, value string, plugin string) pendingFill {
		return pendingFill{Path: strings.Split(path, "."), Value: json.RawMessage(value), Plugin: plugin}
	}
	f := fillIn(node, e, msgs, []pendingFill{
		fill("metadata.labels", `{"a":"x","b":"y"}`, "p1"),
		fill("metadata.description", `"filled"`, "p1"),
		fill("spec.deep.er", `1`, "p1"),
		fill("spec.new.sub", `{"k":true}`, "p1"),
		fill("metadata.labels.b", `"z"`, "p2"),
		fill("metadata.tags", `["t"]`, "p2"),
	}, nil, nil)
	if len(f.refused) != 0 || len(f.msgs) != 0 {
		t.Fatalf("%v %v", f.refused, f.msgs)
	}
	var got []string
	for _, d := range f.e.Defaults {
		got = append(got, strings.Join(d.Path, ".")+" "+d.Plugin)
	}
	want := []string{"metadata.labels.b p1", "metadata.description p1", "spec.new.sub.k p1", "metadata.tags p2"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("filled\n got %q\nwant %q", got, want)
	}
	if f.e.Metadata.Labels["a"] != "own" || f.e.Metadata.Labels["b"] != "y" || f.e.Metadata.Description != "filled" ||
		f.e.Spec["deep"] != "flat" || !slices.Equal(f.e.Metadata.Tags, []string{"t"}) || dig(f.e.Spec, "new", "sub", "k") != true {
		t.Errorf("entity %+v %v", f.e.Metadata, f.e.Spec)
	}
	if f.e.authored != e || e.Metadata.Labels["b"] != "" {
		t.Error("the entity as written is not kept as it was")
	}
	out, _ := yaml.Marshal(node)
	if strings.Contains(string(out), "filled") || strings.Contains(string(out), "new") {
		t.Errorf("the document given changed:\n%s", out)
	}
	// A configuration kind is never filled in.
	var rn yaml.Node
	yaml.Unmarshal([]byte("apiVersion: rbac.kigumi/v1\nkind: Policy\nmetadata: {name: p}\nspec: {}\n"), &rn)
	re := &Entity{APIVersion: "rbac.kigumi/v1", Kind: "Policy", Metadata: Metadata{Name: "p", Namespace: "default"}}
	if f := fillIn(rn.Content[0], re, nil, []pendingFill{fill("metadata.labels.a", `"x"`, "p")}, nil, nil); f.e != re || f.node != rn.Content[0] || len(f.refused) != 0 {
		t.Error("a configuration kind filled in")
	}
	// Nothing to fill in: the same document and entity.
	if f := fillIn(node, e, msgs, []pendingFill{fill("metadata.labels.a", `"x"`, "p")}, nil, nil); f.e != e || f.node != node {
		t.Error("copied with nothing filled in")
	}
}

// TestCheckFill checks what the catalog refuses of a fill.
func TestCheckFill(t *testing.T) {
	global := []string{"kigumi-system"}
	for _, tt := range []struct {
		path, value, rule, want string
	}{
		{"spec.lifecycle", `"x"`, "", ""},
		{"spec.owner", `"dev"`, "", ""},
		{"spec.owner", `"dev"`, envRule, ""},
		{"spec.owner", `"dev"`, ownRule, "spec.owner decides who may see the entity"},
		{"spec.owner", `"dev"`, "not a ref", "spec.owner decides who may see the entity"},
		{"metadata.access.read", `["g"]`, ownRule, "metadata.access decides who may see the entity"},
		{"metadata.access", `{}`, envRule, ""},
		{"metadata.labels.env", `"dev"`, ownRule, ""},
		{"metadata.labels", `{"a":"b"}`, "", ""},
		{"metadata.labels", `{"a":1}`, "", "a label's value is a string"},
		{"metadata.labels.a.b", `"x"`, "", "a label's value is a string"},
		{"metadata.annotations.a", `true`, "", "an annotation's value is a string"},
		{"metadata.title", `1`, "", "metadata.title is a string"},
		{"metadata.description", `"d"`, "", ""},
		{"metadata.tags", `["a"]`, "", ""},
		{"metadata.links", `[{"url":"https://x"}]`, "", ""},
		{"metadata.name", `"x"`, "", "only metadata.labels"},
		{"metadata.namespace", `"x"`, "", "only metadata.labels"},
		{"kind.x", `"x"`, "", "only metadata.labels"},
		{"spec", `{}`, "", "a path has 2 to 10 keys"},
		{"spec.a.b.c.d.e.f.g.h.i.j", `1`, "", "a path has 2 to 10 keys"},
		{"spec.", `1`, "", "a path's keys have 1 to 253 characters"},
		{"spec.x", `null`, "", "a value is any JSON but null"},
	} {
		_, msg := checkFill(pendingFill{Path: strings.Split(tt.path, "."), Value: json.RawMessage(tt.value), Rule: tt.rule}, global, nil)
		if tt.want == "" && msg != "" || !strings.Contains(msg, tt.want) {
			t.Errorf("%s = %s (rule %q): %q, want %q", tt.path, tt.value, tt.rule, msg, tt.want)
		}
	}
}

func TestHierarchyConfig(t *testing.T) {
	for cfg, want := range map[string]int{`{}`: 32, `{"hierarchy": {}}`: 32, `{"hierarchy": {"warnDepth": 8}}`: 8} {
		if c, err := parseConfig([]byte(cfg)); err != nil || c.WarnDepth != want {
			t.Errorf("%s: %v %v", cfg, c, err)
		}
	}
	for _, cfg := range []string{`{"hierarchy": {"warnDepth": 0}}`, `{"hierarchy": {"warnDepth": 10001}}`, `{"hierarchy": {"maxDepth": 3}}`} {
		if _, err := parseConfig([]byte(cfg)); err == nil {
			t.Errorf("%s: no error", cfg)
		}
	}
}

func TestGlobalNamespacesConfig(t *testing.T) {
	for cfg, want := range map[string]string{
		`{"globalNamespaces":["kigumi-system","platform"]}`:            "",
		`{"globalNamespaces":["kigumi-system","default"]}`:             `globalNamespaces[1]: default cannot be global: anyone who may add an entity there could set rules for every namespace`,
		`{"globalNamespaces":["Bad NS"]}`:                              `globalNamespaces[0]: "Bad NS" is not a namespace`,
		`{"globalNamespaces":["` + strings.Repeat(`a","`, 50) + `b"]}`: "at most 50",
	} {
		c, err := parseConfig([]byte(cfg))
		switch {
		case want == "" && (err != nil || len(c.GlobalNamespaces) != 2):
			t.Errorf("%s: %v", cfg, err)
		case want != "" && (err == nil || !strings.Contains(err.Error(), want)):
			t.Errorf("%s: %v, want %s", cfg, err, want)
		}
	}
}

// notGrants are the relation types of built-in ref fields that permission
// checks do not follow, which a team's rule may fill in its own namespace.
// A built-in kind with a relation type in neither list fails
// TestGuardedFields, so someone decides which it is.
var notGrants = []string{"dependsOn", "dependencyOf",
	"providesApi", "apiProvidedBy", "consumesApi", "apiConsumedBy", "documents", "documentedBy", "linksTo", "linkedFrom", "usesRepository", "repositoryOf",
	"runsAs", "runsFor", "triggeredBy", "triggers", "usesSecretStore", "secretStoreOf"}

// TestGuardedFields checks that every built-in ref field making an owner or
// membership relation, either way, is filled in only by a global rule or a
// provider's own configuration, from the kinds' schemas, so a kind gaining
// one is covered; and that the other ref fields are not.
func TestGuardedFields(t *testing.T) {
	global := []string{"kigumi-system"}
	try := func(kinds *catalogspec.KindSet, e *Entity, path []string, rule string) string {
		_, msg := checkFill(pendingFill{Path: append([]string{"spec"}, path...), Value: json.RawMessage(`"x"`), Rule: rule}, global, guardedFields(kinds, e))
		return msg
	}
	var guarded []string
	for _, f := range catalogspec.RefFields {
		name, _ := catalogspec.KindOf(f.Kind)
		e := &Entity{APIVersion: "kigumi/v1", Kind: name}
		path := strings.Split(strings.NewReplacer("[]", "", "{}", "").Replace(f.Name), ".")
		grant := slices.Contains(grantRelations, f.Relation) || slices.Contains(grantRelations, f.Inverse)
		if !grant && (!slices.Contains(notGrants, f.Relation) || !slices.Contains(notGrants, f.Inverse)) {
			t.Errorf("%s spec.%s makes %s/%s: add it to grantRelations or notGrants", f.Kind, f.Name, f.Relation, f.Inverse)
			continue
		}
		team := try(nil, e, path, ownRule)
		switch {
		case grant && !strings.Contains(team, "is filled in only by a rule in one of the catalog's globalNamespaces"):
			t.Errorf("%s spec.%s from a team's rule: %q", f.Kind, f.Name, team)
		case !grant && team != "":
			t.Errorf("%s spec.%s is guarded: %q", f.Kind, f.Name, team)
		case grant:
			guarded = append(guarded, f.Kind+" "+f.Name)
		}
		if msg := try(nil, e, path, envRule) + try(nil, e, path, ""); msg != "" {
			t.Errorf("%s spec.%s from a global rule or no rule: %q", f.Kind, f.Name, msg)
		}
	}
	// The ones that matter most, by name: who owns what and who is in which
	// group, and the system and environment policies select by. Group has no
	// children field; parent is its one side.
	for _, want := range []string{"group parent", "group members", "user memberOf", "serviceaccount memberOf", "component owner", "system owner", "component environment", "component system"} {
		if !slices.Contains(guarded, want) {
			t.Errorf("%s is not guarded: %v", want, guarded)
		}
	}
	// spec.owner is guarded by the schema, not only by name.
	if g := guardedFields(nil, &Entity{APIVersion: "kigumi/v1", Kind: "Component"}); !slices.ContainsFunc(g, func(p []string) bool { return slices.Equal(p, []string{"owner"}) }) {
		t.Errorf("component guarded %v", g)
	}
	// A map holding a guarded field, or a path under one, is guarded too.
	group := &Entity{APIVersion: "kigumi/v1", Kind: "Group"}
	_, msg := checkFill(pendingFill{Path: []string{"spec", "members"}, Value: json.RawMessage(`["a"]`), Rule: ownRule}, global, guardedFields(nil, group))
	if msg == "" {
		t.Error("spec.members from a team's rule")
	}

	// An extra kind's: the fields its schema gives an ownership or
	// membership relation, a list item's field as its whole list.
	k, err := catalogspec.ParseKind([]byte(`x-kigumi-kind: Pipeline
x-kigumi-api-version: pipes.acme.com/v1
type: object
properties:
  stewards:
    $ref: "https://kigumi.sadman.xyz/schemas/catalog/entity.yml#/$defs/refs"
    x-kigumi-default-kind: group
    x-kigumi-relation: ownedBy
    x-kigumi-inverse-relation: ownerOf
  stages:
    type: array
    items:
      type: object
      properties:
        crew:
          $ref: "https://kigumi.sadman.xyz/schemas/catalog/entity.yml#/$defs/ref"
          x-kigumi-default-kind: group
          x-kigumi-relation: hasMember
          x-kigumi-inverse-relation: memberOf
  feeds:
    $ref: "https://kigumi.sadman.xyz/schemas/catalog/entity.yml#/$defs/refs"
    x-kigumi-default-kind: component
    x-kigumi-relation: dependsOn
    x-kigumi-inverse-relation: dependencyOf
  keeps:
    $ref: "https://kigumi.sadman.xyz/schemas/catalog/entity.yml#/$defs/refs"
    x-kigumi-default-kind: component
    x-kigumi-relation: keeperOf
    x-kigumi-inverse-relation: ownedBy
  enrols:
    $ref: "https://kigumi.sadman.xyz/schemas/catalog/entity.yml#/$defs/refs"
    x-kigumi-default-kind: user
    x-kigumi-relation: hasMember
    x-kigumi-inverse-relation: enrolledBy
  admin:
    type: object
    properties:
      by:
        $ref: "https://kigumi.sadman.xyz/schemas/catalog/entity.yml#/$defs/ref"
        x-kigumi-default-kind: group
        x-kigumi-relation: ownedBy
        x-kigumi-inverse-relation: ownerOf
`))
	if err != nil {
		t.Fatal(err)
	}
	kinds, err := catalogspec.NewKindSet(k)
	if err != nil {
		t.Fatal(err)
	}
	pipe := &Entity{APIVersion: "pipes.acme.com/v1", Kind: "Pipeline"}
	// keeps is guarded by its inverse, enrols by its relation alone, and
	// admin.by under a map a fill may set whole.
	if g := guardedFields(kinds, pipe); fmt.Sprint(g) != "[[stewards] [stages] [keeps] [enrols] [admin by]]" {
		t.Errorf("pipeline guarded %v", g)
	}
	for path, guarded := range map[string]bool{"stewards": true, "stages": true, "keeps": true, "enrols": true, "admin": true, "admin.by": true, "feeds": false, "other": false} {
		if msg := try(kinds, pipe, strings.Split(path, "."), ownRule); (msg != "") != guarded {
			t.Errorf("pipeline spec.%s from a team's rule: %q", path, msg)
		}
	}
}

// TestGuardedOnLoad checks the guard as a load applies it: a team's rule
// may not put a group under another or add its members, a global rule may.
func TestGuardedOnLoad(t *testing.T) {
	s, _ := newTestServer(t)
	c := coreOf(s)
	c.setDefaulter("defs", &testDefaulter{fill: func(mode string, e map[string]any, in []map[string]any) []map[string]any {
		if sentRefOf(e) != "group:default/team" {
			return nil
		}
		return []map[string]any{
			{"path": []string{"spec", "parent"}, "value": "dev", "rule": ownRule},
			{"path": []string{"spec", "members"}, "value": []string{"alice"}, "rule": envRule},
		}
	}})
	root := t.TempDir()
	writeFile(t, root, "all.yaml", defaultsFixture+"---\napiVersion: kigumi/v1\nkind: Group\nmetadata: {name: team}\nspec: {}\n---\napiVersion: kigumi/v1\nkind: User\nmetadata: {name: alice}\nspec: {}\n")
	configure(t, s, root, defaultsConfig(t))
	team := entityJSON(t, s, "group/default/team")
	if dig(team, "spec", "parent") != nil || fmt.Sprint(dig(team, "spec", "members")) != "[user:default/alice]" {
		t.Errorf("team %v", team["spec"])
	}
	if !strings.Contains(fmt.Sprint(entityJSON(t, s, "user/default/alice")["relations"]), "memberOf") {
		t.Error("alice is not a member through the filled-in field")
	}
	if b := problemsJSON(t, s); !strings.Contains(b, `"message":"not filled in: spec.parent grants ownership or membership, so it is filled in only by a rule in one of the catalog's globalNamespaces or by a provider's own configuration","entity":"group:default/team","field":"spec.parent","plugin":"defs","rule":"`+ownRule+`"`) {
		t.Errorf("problems %s", b)
	}
}

// TestDefaultsInstances: an instance takes the owner and type of what it
// is an instance of, as defaults fill that one in, before the defaults
// providers are asked about it, so a rule sees them; an instance's own
// stay. The providers are asked about the instances after the rest, and
// a load that changes nothing asks about nothing again.
func TestDefaultsInstances(t *testing.T) {
	s, ft := newTestServer(t)
	team := &testDefaulter{fill: func(mode string, e map[string]any, in []map[string]any) []map[string]any {
		spec, _ := e["spec"].(map[string]any)
		meta, _ := e["metadata"].(map[string]any)
		var out []map[string]any
		if meta["name"] == "c0" {
			out = append(out, map[string]any{"path": []string{"spec", "owner"}, "value": "dev", "rule": envRule})
			out = append(out, map[string]any{"path": []string{"spec", "type"}, "value": "service"})
		}
		if owner, _ := spec["owner"].(string); owner != "" {
			_, name, _ := strings.Cut(owner, "/")
			out = append(out, map[string]any{"path": []string{"metadata", "labels", "team"}, "value": name})
		}
		return out
	}}
	coreOf(s).setDefaulter("team", team)
	root := t.TempDir()
	writeFile(t, root, "all.yaml", `apiVersion: kigumi/v1
kind: Group
metadata: {name: dev}
---
apiVersion: kigumi/v1
kind: Group
metadata: {name: ops}
---
apiVersion: kigumi/v1
kind: Environment
metadata: {name: prod}
spec: {owner: ops, tier: production}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: c0}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: c3}
spec: {type: service, owner: dev}
---
apiVersion: kigumi/v1
kind: Instance
metadata: {name: c0-prod}
spec: {instanceOf: c0, environment: prod}
---
apiVersion: kigumi/v1
kind: Instance
metadata: {name: c3-prod}
spec: {instanceOf: c3, environment: prod, type: worker, owner: ops}
`)
	configure(t, s, root, defaultsConfig(t))
	from := func(m map[string]any) []string {
		var out []string
		ds, _ := m["defaults"].([]any)
		for _, d := range ds {
			f := d.(map[string]any)
			line := fmt.Sprint(f["path"]) + " " + f["plugin"].(string)
			if fr, ok := f["from"].(string); ok {
				line += " from " + fr
			}
			out = append(out, line)
		}
		return out
	}
	i0 := entityJSON(t, s, "instance/default/c0-prod")
	for path, want := range map[string]any{"spec.owner": "group:default/dev", "spec.type": "service", "metadata.labels.team": "dev"} {
		if got := dig(i0, strings.Split(path, ".")...); got != want {
			t.Errorf("c0-prod %s = %v, want %v", path, got, want)
		}
	}
	want := []string{"[spec type] catalog from component:default/c0", "[spec owner] catalog from component:default/c0", "[metadata labels team] team"}
	if got := from(i0); !slices.Equal(got, want) {
		t.Errorf("c0-prod defaults\n got %q\nwant %q", got, want)
	}
	// Its own stay; a rule sees them.
	i3 := entityJSON(t, s, "instance/default/c3-prod")
	if dig(i3, "spec", "type") != "worker" || dig(i3, "spec", "owner") != "group:default/ops" || dig(i3, "metadata", "labels", "team") != "ops" {
		t.Errorf("c3-prod: %v", i3)
	}
	if got := from(i3); !slices.Equal(got, []string{"[metadata labels team] team"}) {
		t.Errorf("c3-prod defaults %q", got)
	}
	// The instances were sent after the rest, filled in.
	if n := len(team.sent); n != 2 || !slices.Contains(team.sent[n-1], "instance:default/c0-prod") || slices.Contains(team.sent[n-2], "instance:default/c0-prod") {
		t.Errorf("sent %q", team.sent)
	}
	// A new entity alone is sent: the instances' answers are kept too.
	c := coreOf(s)
	sent := func() [][]string {
		c.mu.Lock()
		defer c.mu.Unlock()
		return slices.Clone(team.sent)
	}
	before := len(sent())
	replaceFile(t, root, "more.yaml", "apiVersion: kigumi/v1\nkind: Component\nmetadata: {name: c9}\n")
	ft.tick()
	if got := sent()[before:]; len(got) != 1 || !slices.Equal(got[0], []string{"component:default/c9"}) {
		t.Errorf("after a new entity, sent %q", got)
	}
}

// TestDefaultsInstancesOnCheck: an instance a change adds takes the owner
// and type of what it is an instance of, here in the catalog, before the
// providers and validators see it, as on load.
func TestDefaultsInstancesOnCheck(t *testing.T) {
	s, _ := newTestServer(t)
	c := coreOf(s)
	c.setDefaulter("team", &testDefaulter{fill: func(mode string, e map[string]any, in []map[string]any) []map[string]any {
		if owner, _ := dig(e, "spec", "owner").(string); owner != "" {
			_, name, _ := strings.Cut(owner, "/")
			return []map[string]any{{"path": []string{"metadata", "labels", "team"}, "value": name}}
		}
		return nil
	}})
	c.setValidator("seen", &testValidator{kinds: []string{"instance"}, check: func(mode string, e map[string]any) []map[string]string {
		return []map[string]string{{"severity": "warning", "message": fmt.Sprint(dig(e, "spec", "owner"), " ", dig(e, "spec", "type"), " ", dig(e, "metadata", "labels", "team"))}}
	}})
	root := t.TempDir()
	writeFile(t, root, "all.yaml", `apiVersion: kigumi/v1
kind: Group
metadata: {name: dev}
---
apiVersion: kigumi/v1
kind: Environment
metadata: {name: prod}
spec: {owner: dev, tier: production}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: c3}
spec: {type: service, owner: dev}
`)
	configure(t, s, root, defaultsConfig(t))
	body, _ := json.Marshal(map[string]any{"files": []map[string]string{{"name": "new.yaml", "content": "apiVersion: kigumi/v1\nkind: Instance\nmetadata: {name: c3-prod}\nspec: {instanceOf: c3, environment: prod}\n"}}})
	rec := call(s, "POST", "/_kigumi/cap/catalog.v1/check", string(body), testToken)
	if want := "instance:default/c3-prod: group:default/dev service dev (seen)"; !strings.Contains(rec.Body.String(), want) {
		t.Errorf("no %q in %s", want, rec.Body)
	}
}
