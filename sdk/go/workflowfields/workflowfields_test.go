package workflowfields

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	sdkcatalog "kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
)

func mustParse(t *testing.T, fields string) map[string]Field {
	t.Helper()
	var spec map[string]any
	if err := json.Unmarshal([]byte(`{"fields":`+fields+`}`), &spec); err != nil {
		t.Fatal(err)
	}
	fs, err := Parse(spec)
	if err != nil {
		t.Fatal(err)
	}
	return fs
}

func TestParse(t *testing.T) {
	fs := mustParse(t, `{"ENV":{"entity":{"kinds":["environment"]}},"NOTIFY":{"entity":{"kinds":["user","group"]},"multiple":true},"FEW":{"entity":{"kinds":["user"]},"multiple":true,"maxItems":3}}`)
	if fs["ENV"].MaxItems != 1 || fs["NOTIFY"].MaxItems != DefaultMaxItems || fs["FEW"].MaxItems != 3 {
		t.Errorf("max items: %+v", fs)
	}
	if r := mustParse(t, `{"A":{"entity":{"kinds":["user"]},"requires":"workflows.field.use"},"B":{"entity":{"kinds":["user"]}}}`); r["A"].Requires != "workflows.field.use" || r["B"].Requires != "" {
		t.Errorf("requires: %+v", r)
	}
	// The whole selector is taken, with what only the catalog can tell.
	all := mustParse(t, `{"A":{"entity":{"kinds":["component"],"types":["service"],"tiers":["production"],"owners":["me","my-groups"],"relations":[{"type":"dependsOn","targets":["component:default/db"]}],"fields":{"spec.region":"eu-*"},"problems":"no-errors","groupDepth":2,"not":[{"lifecycles":["deprecated"]}]}}}`)
	if m := all["A"].Match; m.Tiers[0] != "production" || m.GroupDepth != 2 || m.Owners[1] != "my-groups" || m.Problems != "no-errors" || len(m.Not) != 1 {
		t.Errorf("selector: %+v", m)
	}
	if d := mustParse(t, `{"A":{"entity":{"kinds":["user"]},"discover":true},"B":{"entity":{"kinds":["user"]}}}`); !d["A"].Discover || d["B"].Discover {
		t.Errorf("discover: %+v", d)
	}
	if f := mustParse(t, `{"A":{"entity":{"kinds":["user"],"filter":"true"}}}`); f["A"].Match.Filter != "true" {
		t.Errorf("filter: %+v", f["A"].Match)
	}
	if fs, err := Parse(map[string]any{}); err != nil || len(fs) != 0 {
		t.Errorf("no fields: %v %v", fs, err)
	}
	for _, bad := range []string{
		`{"A":{}}`,
		`{"A":{"entity":{}}}`,
		`{"A":{"entity":{"kinds":["Not A Kind"]}}}`,
		`{"A":{"entity":{"kinds":["user"]},"maxItems":51}}`,
		`{"A":{"entity":{"kinds":["user"],"not":[{}]}}}`,
		`{"A B":{"entity":{"kinds":["user"]}}}`,
		`{"A":{"entity":{"kinds":["user"]},"other":1}}`,
		`{"A":{"entity":{"kinds":["user"],"colour":"red"}}}`,
		`{"A":{"entity":{"kinds":["user"],"tiers":["live"]}}}`,
		`{"A":{"entity":{"kinds":["user"],"filter":"true ||"}}}`,
		`{"A":{"entity":{"kinds":["user"],"not":[{"not":[{"types":["bot"]}]}]}}}`,
		`{"A":{"entity":{"kinds":["user"],"problems":"some"}}}`,
		`{"A":{"entity":{"kinds":["user"]},"requires":"Use"}}`,
		`{"A":{"entity":{"kinds":["user"]},"requires":"use"}}`,
		`{"A":{"entity":{"kinds":["user"]},"requires":"workflows.field.use now"}}`,
		`{"A":{"entity":{"kinds":["user"]},"requires":"workflows.field.use","discover":true}}`,
	} {
		var spec map[string]any
		json.Unmarshal([]byte(`{"fields":`+bad+`}`), &spec)
		if _, err := Parse(spec); err == nil {
			t.Errorf("%s: no error", bad)
		}
	}
}

func TestRefs(t *testing.T) {
	fs := mustParse(t, `{"ENV":{"entity":{"kinds":["Environment"]}},"TO":{"entity":{"kinds":["user","group"]},"multiple":true,"maxItems":2},"HOOK":{"entity":{"kinds":["outgoingwebhook.notify.kigumi"]}}}`)
	for _, c := range []struct {
		field, in string
		want      []string
		problem   string
	}{
		{"ENV", "prod", []string{"environment:default/prod"}, ""},
		{"ENV", "Kigumi-System/Prod", []string{"environment:kigumi-system/prod"}, ""},
		{"ENV", "environment:x/y", []string{"environment:x/y"}, ""},
		{"ENV", "a,b", nil, `"a,b" is not an entity ref`},
		{"ENV", "x/y/z", nil, "is not an entity ref"},
		{"HOOK", "ops", []string{"outgoingwebhook.notify.kigumi:default/ops"}, ""},
		{"TO", " alice , group:default/admins,user:default/alice ,", []string{"user:default/alice", "group:default/admins"}, ""},
		{"TO", "a,b,c", nil, "at most 2 entities"},
	} {
		got, problem := fs[c.field].Refs(c.in)
		if !reflect.DeepEqual(got, c.want) || c.problem == "" && problem != "" || c.problem != "" && !strings.Contains(problem, c.problem) {
			t.Errorf("%s %q: %v %q, want %v %q", c.field, c.in, got, problem, c.want, c.problem)
		}
	}
	if _, problem := fs["ENV"].Refs(3.0); problem == "" {
		t.Error("a number is refs")
	}
}

// catalogFake is a catalog that applies selectors as the real one does: for
// the person a token names, with tiers and problems it alone knows.
type catalogFake struct {
	t        *testing.T
	entities map[string]string // full ref to the entity's JSON
	tiers    map[string]string // full ref to its tier
	errors   map[string]int    // full ref to its error problems
	people   map[string]*entitymatch.Identity
	hidden   map[string][]string // token to the refs it may not read
	findable map[string][]string // token to the refs among hidden it may find
	full     []string            // refs read in full
	queries  []sdkcatalog.Select
	asked    []string // who asked, for each query
	reads    []string
	down     error
	views    map[string]string // full ref to the entity as people see it, {} when not set
}

func (c *catalogFake) readable(token, ref string) bool {
	_, ok := c.entities[ref]
	return ok && c.people[token] != nil && !slices.Contains(c.hidden[token], ref)
}

func (c *catalogFake) ReadAs(_ context.Context, ref, token string) (json.RawMessage, error) {
	c.reads = append(c.reads, token+" "+ref)
	if c.down != nil {
		return nil, c.down
	}
	if !c.readable(token, ref) {
		return nil, sdkcatalog.ErrNotFound
	}
	// The person's view may hide what the policy must still see.
	return json.RawMessage(cmp.Or(c.views[ref], c.entities[ref])), nil
}

func (c *catalogFake) QueryEntities(_ context.Context, token string, in sdkcatalog.Select) (*sdkcatalog.Page, error) {
	c.queries, c.asked = append(c.queries, in), append(c.asked, token)
	if c.down != nil {
		return nil, c.down
	}
	who := c.people[token]
	if who == nil {
		return nil, &sdkcatalog.Error{Status: 401, Code: "invalid_identity"}
	}
	refs := slices.Sorted(maps.Keys(c.entities))
	page := &sdkcatalog.Page{Complete: true}
	for _, ref := range refs {
		raw := json.RawMessage(c.entities[ref])
		limited := false
		if !c.readable(token, ref) {
			if !in.Discover || !slices.Contains(c.findable[token], ref) {
				continue
			}
			limited = true
		}
		e, err := entitymatch.FromJSON(raw)
		if err != nil {
			c.t.Fatal(err)
		}
		e.Tier, e.TierKnown = c.tiers[ref], true
		e.ErrorProblems, e.Problems, e.ProblemsKnown = c.errors[ref], c.errors[ref], true
		if !in.Selector.MatchesFor(e, who) {
			continue
		}
		if limited {
			// Only what finding shows.
			raw, _ = json.Marshal(map[string]any{"apiVersion": e.APIVersion, "kind": e.Kind, "metadata": map[string]any{"name": e.Name, "namespace": e.Namespace}, "limited": true})
		}
		page.Items = append(page.Items, raw)
	}
	return page, nil
}

func (c *catalogFake) ReadFull(_ context.Context, ref string) (json.RawMessage, error) {
	c.full = append(c.full, ref)
	if c.down != nil {
		return nil, c.down
	}
	raw, ok := c.entities[ref]
	if !ok {
		return nil, sdkcatalog.ErrNotFound
	}
	return json.RawMessage(raw), nil
}

func newCatalog(t *testing.T) *catalogFake {
	return &catalogFake{t: t,
		entities: map[string]string{
			"environment:default/prod":                  `{"apiVersion":"kigumi/v1","kind":"Environment","metadata":{"name":"prod"},"spec":{"tier":"production"}}`,
			"environment:default/staging":               `{"apiVersion":"kigumi/v1","kind":"Environment","metadata":{"name":"staging"},"spec":{"tier":"staging"}}`,
			"user:default/alice":                        `{"apiVersion":"kigumi/v1","kind":"User","metadata":{"name":"alice"}}`,
			"user:default/bob":                          `{"apiVersion":"kigumi/v1","kind":"User","metadata":{"name":"bob"}}`,
			"group:default/admins":                      `{"apiVersion":"kigumi/v1","kind":"Group","metadata":{"name":"admins"}}`,
			"group:default/ops":                         `{"apiVersion":"kigumi/v1","kind":"Group","metadata":{"name":"ops"}}`,
			"user:default/robot":                        `{"apiVersion":"kigumi/v1","kind":"User","metadata":{"name":"robot"},"spec":{"type":"bot"}}`,
			"component:default/web":                     `{"apiVersion":"kigumi/v1","kind":"Component","metadata":{"name":"web"},"spec":{"type":"website"}}`,
			"component:default/api":                     `{"apiVersion":"kigumi/v1","kind":"Component","metadata":{"name":"api"},"spec":{"type":"service"}}`,
			"component:team-b/api":                      `{"apiVersion":"kigumi/v1","kind":"Component","metadata":{"namespace":"team-b","name":"api"},"spec":{"type":"service"}}`,
			"outgoingwebhook.notify.kigumi:default/ops": `{"apiVersion":"notify.kigumi/v1","kind":"OutgoingWebhook","metadata":{"name":"ops"}}`,
		},
		tiers:  map[string]string{"environment:default/prod": "production", "environment:default/staging": "staging", "component:default/api": "production"},
		errors: map[string]int{"component:default/web": 2},
		people: map[string]*entitymatch.Identity{
			"alice": {Ref: "user:default/alice", Groups: []string{"group:default/admins"}},
			"bob":   {Ref: "user:default/bob", Groups: []string{"group:default/ops"}},
		},
		hidden:   map[string][]string{},
		findable: map[string][]string{},
	}
}

func TestResolve(t *testing.T) {
	fs := mustParse(t, `{"ENV":{"entity":{"kinds":["environment"]}},"TO":{"entity":{"kinds":["user","group"],"not":[{"types":["bot"]}]},"multiple":true},"SVC":{"entity":{"kinds":["component"],"types":["service"]}},"ME":{"entity":{"kinds":["user"]}}}`)
	cat := newCatalog(t)
	got, problems, err := Resolve(context.Background(), fs, map[string]any{"ENV": "prod", "TO": "alice,group:default/admins", "SVC": "api", "ME": "alice"}, cat, nil, "alice", Context{})
	if err != nil || len(problems) > 0 {
		t.Fatal(problems, err)
	}
	if want := map[string]string{"ENV": "environment:default/prod", "TO": "user:default/alice,group:default/admins", "SVC": "component:default/api", "ME": "user:default/alice"}; !reflect.DeepEqual(got.Values, want) {
		t.Errorf("values %v", got.Values)
	}
	if want := []string{"environment:default/prod", "user:default/alice", "component:default/api", "group:default/admins"}; !reflect.DeepEqual(got.Refs, want) {
		t.Errorf("refs %v", got.Refs)
	}
	// By ref: the permission provider reads them in full; nothing is read
	// in full here.
	if !reflect.DeepEqual(got.Context["ENV"], authz.Entity("environment:default/prod")) {
		t.Errorf("single field context %v", got.Context["ENV"])
	}
	if l, ok := got.Context["TO"].([]any); !ok || !reflect.DeepEqual(l, []any{authz.Entity("user:default/alice"), authz.Entity("group:default/admins")}) {
		t.Errorf("multiple field context %v", got.Context["TO"])
	}
	if len(cat.full) != 0 {
		t.Errorf("read in full: %v", cat.full)
	}
	// Every call was for the person, whom the catalog knows by the token.
	for _, who := range cat.asked {
		if who != "alice" {
			t.Errorf("asked as %q", who)
		}
	}
	for _, r := range cat.reads {
		if !strings.HasPrefix(r, "alice ") {
			t.Errorf("read as %q", r)
		}
	}

	_, problems, _ = Resolve(context.Background(), fs, map[string]any{"ENV": "dev", "TO": "alice,robot", "SVC": "web"}, cat, nil, "alice", Context{})
	for f, want := range map[string]string{"ENV": "no entity environment:default/dev", "TO": "user:default/robot is not one", "SVC": "component:default/web is not one"} {
		if !strings.Contains(problems[f], want) {
			t.Errorf("%s: %q", f, problems[f])
		}
	}

	cat.reads, cat.queries = nil, nil
	got, problems, _ = Resolve(context.Background(), fs, map[string]any{"ENV": "", "OTHER": "x"}, cat, nil, "alice", Context{})
	if len(problems) > 0 || len(got.Values) > 0 || len(cat.reads) > 0 || len(cat.queries) > 0 {
		t.Errorf("empty: %v %v %v %v", problems, got.Values, cat.reads, cat.queries)
	}

	down := errors.New("down")
	cat.down = down
	if _, _, err := Resolve(context.Background(), fs, map[string]any{"ENV": "prod"}, cat, nil, "alice", Context{}); !errors.Is(err, down) {
		t.Errorf("catalog down: %v", err)
	}
}

// me and my-groups are the person starting the run, as the catalog knows
// them from their identity: the same value is taken for one and not another.
func TestResolveMeAndMyGroups(t *testing.T) {
	fs := mustParse(t, `{
	  "MINE":{"entity":{"kinds":["group"],"owners":["my-groups"]}},
	  "MEMBER":{"entity":{"kinds":["group"],"relations":[{"type":"hasMember","targets":["me"]}]}}}`)
	cat := newCatalog(t)
	owned := func(ref string) string {
		return `{"apiVersion":"kigumi/v1","kind":"Group","metadata":{"name":"` + strings.TrimPrefix(ref, "group:default/") + `"},"relations":[{"type":"ownedBy","targetRef":"` + ref + `"},{"type":"hasMember","targetRef":"` + map[string]string{"group:default/admins": "user:default/alice", "group:default/ops": "user:default/bob"}[ref] + `"}]}`
	}
	cat.entities["group:default/admins"] = owned("group:default/admins")
	cat.entities["group:default/ops"] = owned("group:default/ops")
	ctx := context.Background()
	for _, c := range []struct {
		who, field, value string
		ok                bool
	}{
		{"alice", "MINE", "admins", true},
		{"alice", "MINE", "ops", false},
		{"bob", "MINE", "ops", true},
		{"bob", "MINE", "admins", false},
		{"alice", "MEMBER", "admins", true},
		{"alice", "MEMBER", "ops", false},
		{"bob", "MEMBER", "ops", true},
		{"bob", "MEMBER", "admins", false},
		{"mallory", "MINE", "admins", false}, // the catalog does not know them
	} {
		_, problems, err := Resolve(ctx, fs, map[string]any{c.field: c.value}, cat, nil, c.who, Context{})
		if err != nil || (len(problems) == 0) != c.ok {
			t.Errorf("%s %s=%s: %v %v, want ok %v", c.who, c.field, c.value, problems, err, c.ok)
		}
	}
	// The selector the catalog got is the field's, with me and my-groups as
	// written: the engine does not resolve them.
	if q := cat.queries[0].Selector; !reflect.DeepEqual(q.Owners, []string{"my-groups"}) || !reflect.DeepEqual(q.Kinds, []string{"group"}) {
		t.Errorf("queried with %+v", q)
	}
}

// tiers and problems are the catalog's to say: the engine cannot tell them
// from the entity, so it asks the catalog, and trusts only its answer.
func TestResolveTierAndProblemsByCatalog(t *testing.T) {
	fs := mustParse(t, `{
	  "ENV":{"entity":{"kinds":["environment"],"tiers":["production"]}},
	  "SVC":{"entity":{"kinds":["component"],"problems":"no-errors"}}}`)
	cat := newCatalog(t)
	ctx := context.Background()
	got, problems, err := Resolve(ctx, fs, map[string]any{"ENV": "prod", "SVC": "api"}, cat, nil, "alice", Context{})
	if err != nil || len(problems) > 0 || got.Values["ENV"] != "environment:default/prod" {
		t.Fatalf("%v %v %v", got, problems, err)
	}
	_, problems, _ = Resolve(ctx, fs, map[string]any{"ENV": "staging", "SVC": "web"}, cat, nil, "alice", Context{})
	if !strings.Contains(problems["ENV"], "is not one this field takes") || !strings.Contains(problems["SVC"], "is not one this field takes") {
		t.Errorf("tier and problems: %v", problems)
	}
	// What the catalog says about the tier changes the answer.
	cat.tiers["environment:default/staging"] = "production"
	_, problems, _ = Resolve(ctx, fs, map[string]any{"ENV": "staging"}, cat, nil, "alice", Context{})
	if len(problems) > 0 {
		t.Errorf("the catalog now says production: %v", problems)
	}
}

// Find asks with the field's selector narrowed to the value's namespace and
// name, and never more than the field takes.
func TestFind(t *testing.T) {
	fs := mustParse(t, `{
	  "ANY":{"entity":{"kinds":["component"],"types":["service"]}},
	  "WEB":{"entity":{"kinds":["component"],"names":["web-*","api"],"namespaces":["default","team-*"]}},
	  "HOOK":{"entity":{"kinds":["outgoingwebhook.notify.kigumi"]}}}`)
	cat := newCatalog(t)
	ctx := context.Background()

	raw, ok, err := fs["ANY"].Find(ctx, cat, "alice", "component:team-b/api", fs["ANY"].Match)
	if err != nil || !ok || !strings.Contains(string(raw), "team-b") {
		t.Fatalf("%s %v %v", raw, ok, err)
	}
	q := cat.queries[0].Selector
	if !reflect.DeepEqual(q.Namespaces, []string{"team-b"}) || !reflect.DeepEqual(q.Names, []string{"api"}) || !reflect.DeepEqual(q.Kinds, []string{"component"}) || !reflect.DeepEqual(q.Types, []string{"service"}) {
		t.Errorf("pinned %+v: the field's selector, narrowed to the entity", q)
	}
	// The field's own selector is not changed.
	if len(fs["ANY"].Match.Names) != 0 || len(fs["ANY"].Match.Namespaces) != 0 {
		t.Errorf("the field's selector was changed: %+v", fs["ANY"].Match)
	}

	// A namespace or name no pattern of the field takes is not asked.
	cat.queries = nil
	for _, ref := range []string{"component:default/other", "component:other/api"} {
		if _, ok, err := fs["WEB"].Find(ctx, cat, "alice", ref, fs["WEB"].Match); ok || err != nil {
			t.Errorf("%s: %v %v", ref, ok, err)
		}
	}
	if len(cat.queries) != 0 {
		t.Errorf("asked about what no pattern takes: %+v", cat.queries)
	}
	if _, ok, _ := fs["WEB"].Find(ctx, cat, "alice", "component:team-b/api", fs["WEB"].Match); !ok {
		t.Error("a name and namespace of the field's patterns")
	}

	// Another kind of the same name and namespace is not this one.
	if _, ok, _ := fs["ANY"].Find(ctx, cat, "alice", "user:default/alice", fs["ANY"].Match); ok {
		t.Error("a user is not a component")
	}
	// A kind alone names a kind of a group, which the entity's kind ref has.
	if _, ok, _ := fs["HOOK"].Find(ctx, cat, "alice", "outgoingwebhook:default/ops", fs["HOOK"].Match); !ok {
		t.Error("outgoingwebhook for outgoingwebhook.notify.kigumi")
	}
	if _, ok, _ := fs["HOOK"].Find(ctx, cat, "alice", "outgoingwebhook.notify.kigumi:default/ops", fs["HOOK"].Match); !ok {
		t.Error("outgoingwebhook.notify.kigumi")
	}
	// What the person may not read is not there.
	cat.hidden["alice"] = []string{"component:default/api"}
	if _, ok, _ := fs["ANY"].Find(ctx, cat, "alice", "component:default/api", fs["ANY"].Match); ok {
		t.Error("an entity the person may not read was found")
	}
	if _, ok, _ := fs["ANY"].Find(ctx, cat, "bob", "component:default/api", fs["ANY"].Match); !ok {
		t.Error("another person's reading")
	}
}

// authFake answers requires checks: it denies the refs in deny, and records
// every batch it is asked.
type authFake struct {
	deny    []string
	err     error
	batches [][]authz.Check
	who     []string
}

func (a *authFake) AllowedBatch(_ context.Context, identity string, checks []authz.Check) ([]bool, error) {
	a.batches, a.who = append(a.batches, checks), append(a.who, identity)
	if a.err != nil {
		return nil, a.err
	}
	allow := make([]bool, len(checks))
	for i, c := range checks {
		allow[i] = !slices.Contains(a.deny, c.Resource.Ref)
	}
	return allow, nil
}

// A field with requires has every value checked, all in one call as the
// person, with the question Check builds; a denied value is a problem that
// gives no reason, and is not resolved.
func TestResolveRequires(t *testing.T) {
	fs := mustParse(t, `{"ENV":{"entity":{"kinds":["environment"]},"requires":"workflows.field.use"},"TO":{"entity":{"kinds":["user","group"]},"multiple":true,"requires":"workflows.field.use"},"SVC":{"entity":{"kinds":["component"]}}}`)
	cat := newCatalog(t)
	cx := Context{Workflow: json.RawMessage(`{"kind":"Workflow"}`), Target: json.RawMessage(`{"kind":"Component"}`)}
	values := map[string]any{"ENV": "staging", "TO": "alice,group:default/admins", "SVC": "api"}

	a := &authFake{}
	got, problems, err := Resolve(context.Background(), fs, values, cat, a, "alice", cx)
	if err != nil || len(problems) > 0 {
		t.Fatal(problems, err)
	}
	if len(a.batches) != 1 || len(a.batches[0]) != 3 || a.who[0] != "alice" {
		t.Fatalf("batches %v as %v, want one of 3 checks (SVC has no requires) as alice", a.batches, a.who)
	}
	// The same question the picker asks, from Check.
	for i, c := range []struct{ field, ref string }{{"ENV", "environment:default/staging"}, {"TO", "user:default/alice"}, {"TO", "group:default/admins"}} {
		if want := fs[c.field].Check(c.ref, cx); !reflect.DeepEqual(a.batches[0][i], want) {
			t.Errorf("check %d is %+v, want %+v", i, a.batches[0][i], want)
		}
	}
	if len(got.Values) != 3 {
		t.Errorf("values %v", got.Values)
	}

	a = &authFake{deny: []string{"environment:default/prod", "group:default/admins"}}
	got, problems, err = Resolve(context.Background(), fs, map[string]any{"ENV": "prod", "TO": "alice,group:default/admins", "SVC": "api"}, cat, a, "alice", cx)
	if err != nil || len(a.batches) != 1 {
		t.Fatal(err, a.batches)
	}
	if problems["ENV"] != "you don't have permission to use environment:default/prod for this field" || problems["TO"] != "you don't have permission to use group:default/admins for this field" || len(problems) != 2 {
		t.Errorf("problems %v", problems)
	}
	if _, ok := got.Values["ENV"]; ok || got.Values["SVC"] != "component:default/api" || len(got.Refs) != 1 {
		t.Errorf("a denied field resolved: %v %v", got.Values, got.Refs)
	}

	// A value that fails before the check is not asked about; a field
	// without requires is never asked.
	a = &authFake{}
	_, problems, _ = Resolve(context.Background(), fs, map[string]any{"ENV": "dev", "SVC": "api"}, cat, a, "alice", cx)
	if len(a.batches) != 0 || problems["ENV"] == "" {
		t.Errorf("asked for what is not taken: %v %v", a.batches, problems)
	}

	// A check that cannot be answered is an error, so the engine refuses.
	down := errors.New("down")
	if _, _, err := Resolve(context.Background(), fs, values, cat, &authFake{err: down}, "alice", cx); !errors.Is(err, down) {
		t.Errorf("authorizer down: %v", err)
	}
}

// Check asks about the entity with the Workflow, the field and, only when
// there is one, the target, each by ref: the permission provider reads
// them in full.
func TestCheck(t *testing.T) {
	f := mustParse(t, `{"ENV":{"entity":{"kinds":["environment"]},"requires":"workflows.field.use"}}`)["ENV"]
	wf := json.RawMessage(`{"apiVersion":"kigumi/v1","kind":"Workflow","metadata":{"name":"promote","namespace":"default"}}`)
	c := f.Check("environment:default/prod", Context{Workflow: wf})
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"permission":"workflows.field.use","resource":{"type":"catalog-entity","ref":"environment:default/prod"},"context":{"field":"ENV","workflow":{"ref":"workflow:default/promote"}}}`
	if string(b) != want {
		t.Errorf("without a target: %s", b)
	}
	c = f.Check("environment:default/prod", Context{Workflow: wf, Target: json.RawMessage(`{"apiVersion":"kigumi/v1","kind":"Component","metadata":{"name":"api"}}`)})
	if fmt.Sprint(c.Context["target"]) != "map[ref:component:default/api]" {
		t.Errorf("target: %v", c.Context)
	}
}

// An entity field's filter is read with the Workflow, and the catalog is
// asked with it: Find and Resolve take what it selects for that person, and
// nothing it does not.
func TestFilterField(t *testing.T) {
	for name, in := range map[string]string{
		"syntax":   `{"A":{"entity":{"kinds":["component"],"filter":"entity."}}}`,
		"not bool": `{"A":{"entity":{"kinds":["component"],"filter":"1 + 1"}}}`,
		"in not":   `{"A":{"entity":{"kinds":["component"],"not":[{"filter":"entity."}]}}}`,
		"where":    `{"A":{"entity":{"kinds":["component"]},"where":{"filter":"true"}}}`,
	} {
		var spec map[string]any
		if err := json.Unmarshal([]byte(`{"fields":`+in+`}`), &spec); err != nil {
			t.Fatal(err)
		}
		if _, err := Parse(spec); err == nil || !strings.Contains(err.Error(), "filter") {
			t.Errorf("%s: %v", name, err)
		}
	}
	fs := mustParse(t, `{
	  "SVC":{"entity":{"kinds":["component"],"filter":"entity.spec.type == 'service' && user != null && user.ref == 'user:default/alice'"}},
	  "NOT":{"entity":{"kinds":["component"],"not":[{"filter":"entity.spec.type == 'service'"}]}},
	  "WHERE":{"entity":{"kinds":["component"],"filter":"entity.spec.type == 'service'"},"where":{"namespaces":["team-b"]}}}`)
	cat := newCatalog(t)
	ctx := context.Background()
	find := func(field, who, ref string) bool {
		f := fs[field]
		m, _, err := f.Selector(nil, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		_, ok, err := f.Find(ctx, cat, who, ref, m)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	for _, c := range []struct {
		field, who, ref string
		want            bool
	}{
		{"SVC", "alice", "component:default/api", true},
		{"SVC", "alice", "component:default/web", false},
		{"SVC", "bob", "component:default/api", false}, // user is bob
		{"NOT", "alice", "component:default/web", true},
		{"NOT", "alice", "component:default/api", false},
	} {
		if got := find(c.field, c.who, c.ref); got != c.want {
			t.Errorf("%s as %s: %s is %v", c.field, c.who, c.ref, got)
		}
	}
	// A where is added to the filter, which it does not change.
	m, waiting, err := fs["WHERE"].Selector(nil, nil, nil)
	if err != nil || len(waiting) > 0 || m.Filter != fs["WHERE"].Match.Filter || !reflect.DeepEqual(m.Namespaces, []string{"team-b"}) {
		t.Errorf("selector with where: %+v %v %v", m, waiting, err)
	}
	if find("WHERE", "alice", "component:default/api") || !find("WHERE", "alice", "component:team-b/api") {
		t.Error("where and filter must both hold")
	}
}

// A field with discover takes an entity the user may only find, as the
// catalog answers it to them: the run and the permission check get its ref
// (the permission provider reads it in full), and Limited names it. A field
// without discover, an entity not theirs to find, or one the selector does
// not take, is refused as one they may not read.
func TestResolveDiscover(t *testing.T) {
	fs := mustParse(t, `{"REPO":{"entity":{"kinds":["component"]},"discover":true},"PLAIN":{"entity":{"kinds":["component"]}},"SVC":{"entity":{"kinds":["component"],"types":["service"]},"discover":true}}`)
	cat := newCatalog(t)
	cat.hidden["bob"] = []string{"component:default/api", "component:default/web", "component:team-b/api"}
	cat.findable["bob"] = []string{"component:default/api", "component:default/web"}
	got, problems, err := Resolve(context.Background(), fs, map[string]any{"REPO": "api"}, cat, nil, "bob", Context{})
	if err != nil || len(problems) > 0 {
		t.Fatal(problems, err)
	}
	if got.Values["REPO"] != "component:default/api" || !slices.Equal(got.Limited, []string{"component:default/api"}) {
		t.Errorf("values %v limited %v", got.Values, got.Limited)
	}
	if !slices.Equal(got.Refs, []string{"component:default/api"}) || !reflect.DeepEqual(got.Context["REPO"], authz.Entity("component:default/api")) || len(cat.full) != 0 {
		t.Errorf("refs %v context %v, read in full %v", got.Refs, got.Context, cat.full)
	}
	if last := cat.queries[len(cat.queries)-1]; !last.Discover {
		t.Errorf("the catalog was not asked with discover: %+v", last)
	}
	for values, want := range map[string]string{
		"PLAIN=api":       "no entity component:default/api, or you don't have permission to read it",
		"REPO=team-b/api": "no entity component:team-b/api, or you don't have permission to read it",  // not theirs to find
		"SVC=web":         "no entity component:default/web, or you don't have permission to read it", // not a service
		"REPO=nope":       "no entity component:default/nope, or you don't have permission to read it",
	} {
		name, v, _ := strings.Cut(values, "=")
		cat.full, cat.queries = nil, nil
		_, problems, err := Resolve(context.Background(), fs, map[string]any{name: v}, cat, nil, "bob", Context{})
		if err != nil || problems[name] != want {
			t.Errorf("%s: %v %v, want %q", values, problems, err, want)
		}
		// A field without discover asks no more of one they may not read.
		if name == "PLAIN" && len(cat.queries) != 0 {
			t.Errorf("%s: asked the catalog %+v", values, cat.queries)
		}
		if len(cat.full) != 0 {
			t.Errorf("%s: read in full %v", values, cat.full)
		}
	}
	// A value they may read is taken as before, and is not limited.
	got, problems, err = Resolve(context.Background(), fs, map[string]any{"REPO": "api"}, cat, nil, "alice", Context{})
	if err != nil || len(problems) > 0 || got.Limited != nil || got.Values["REPO"] != "component:default/api" {
		t.Errorf("readable: %+v %v %v", got, problems, err)
	}
}
