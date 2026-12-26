package main

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

// twoSources configures s with sources a (groups) and b (a component owned
// by a group in a and depending on a component in a).
func twoSources(t *testing.T, s *server) (rootA, rootB string) {
	t.Helper()
	rootA, rootB = t.TempDir(), t.TempDir()
	writeFile(t, rootA, "org.yaml", group("team-a")+"---\napiVersion: kigumi/v1\nkind: Component\nmetadata: {name: ledger}\nspec: {owner: team-a}\n")
	writeFile(t, rootB, "services/payments.yaml", "apiVersion: kigumi/v1\nkind: Component\nmetadata: {name: payments}\nspec: {owner: team-a, dependsOn: [ledger]}\n")
	coreOf(s).setSources("catalog-source-fs", rootA, "catalog-source-git", rootB)
	applyAndWait(t, s, `{}`)
	return rootA, rootB
}

// complete is what the entities list says of whether every source has
// answered.
func complete(t *testing.T, s *server) bool {
	t.Helper()
	var ans struct {
		Complete *bool `json:"complete"`
	}
	rec := call(s, "GET", "/_kigumi/cap/catalog.v1/entities", "", testToken)
	if err := json.Unmarshal(rec.Body.Bytes(), &ans); err != nil || ans.Complete == nil {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	return *ans.Complete
}

func problemTexts(x *index) []string {
	var out []string
	for _, p := range x.problems {
		out = append(out, p.Source+":"+itoa(p.Line)+" "+p.Message)
	}
	return out
}

func TestSourcesMergedWithCrossSourceRelations(t *testing.T) {
	s, _ := newTestServer(t)
	twoSources(t, s)
	x := s.index()
	if len(x.problems) != 0 {
		t.Fatalf("problems: %v", problemTexts(x))
	}
	p := x.get("component:default/payments")
	if p == nil || p.Source != "catalog-source-git:services/payments.yaml" || p.Line != 1 {
		t.Fatalf("%+v", p)
	}
	if g := x.get("group:default/team-a"); g == nil || g.Source != "catalog-source-fs:org.yaml" {
		t.Fatalf("%+v", g)
	}
	if !slices.Contains(p.Relations, Relation{"ownedBy", "group:default/team-a"}) || !slices.Contains(p.Relations, Relation{"dependsOn", "component:default/ledger"}) {
		t.Fatalf("payments relations: %v", p.Relations)
	}
	if l := x.get("component:default/ledger"); !slices.Contains(l.Relations, Relation{"dependencyOf", "component:default/payments"}) {
		t.Fatalf("ledger relations: %v", l.Relations)
	}
	if g := x.get("group:default/team-a"); !slices.Contains(g.Relations, Relation{"ownerOf", "component:default/payments"}) {
		t.Fatalf("group relations: %v", g.Relations)
	}
	if bad := coreOf(s).bad; len(bad) != 0 {
		t.Fatalf("calls without the plugin token or with an identity: %v", bad)
	}

	// The UI says where each entity came from.
	body := get(s, "/catalog/component/default/payments").Body.String()
	if !strings.Contains(body, "catalog-source-git:services/payments.yaml:1") {
		t.Errorf("entity page does not show the source")
	}
	if body := get(s, "/catalog/component/default/payments/source").Body.String(); !strings.Contains(body, "catalog-source-git:services/payments.yaml:1") {
		t.Errorf("source page does not show the source")
	}
}

func TestDuplicateAcrossSourcesFirstSourceWins(t *testing.T) {
	s, _ := newTestServer(t)
	rootA, rootB := t.TempDir(), t.TempDir()
	writeFile(t, rootA, "z.yaml", group("dup"))
	writeFile(t, rootB, "a.yaml", "# leading comment\n"+group("dup"))
	coreOf(s).setSources("first", rootA, "second", rootB)
	applyAndWait(t, s, `{}`)
	x := s.index()
	if e := x.get("group:default/dup"); e == nil || e.Source != "first:z.yaml" {
		t.Fatalf("%+v", e)
	}
	got := problemTexts(x)
	if len(got) != 1 || got[0] != "second:a.yaml:2 duplicate entity group:default/dup, already defined in first:z.yaml:1" {
		t.Fatalf("%v", got)
	}
	// The duplicate is a problem of the entity that won.
	if p := x.problems[0]; p.Entity != "group:default/dup" {
		t.Errorf("entity %q", p.Entity)
	}
}

func TestDuplicateWithinSourceFirstLocationWins(t *testing.T) {
	s, _ := newTestServer(t)
	root := t.TempDir()
	dup := "apiVersion: kigumi/v1\nkind: Component\nmetadata: {name: svc, title: %s}\n"
	writeFile(t, root, "b/x.yaml", strings.Replace(dup, "%s", "second", 1))
	writeFile(t, root, "a/x.yaml", strings.Replace(dup, "%s", "first", 1))
	configure(t, s, root, "")
	x := s.index()
	if e := x.get("component:default/svc"); e == nil || e.Metadata.Title != "first" {
		t.Fatalf("%+v", e)
	}
	if got := problemTexts(x); len(got) != 1 || !strings.Contains(got[0], testSource+":b/x.yaml:1 duplicate") || !strings.Contains(got[0], testSource+":a/x.yaml:1") {
		t.Fatalf("%v", got)
	}
}

func TestFailingSourceKeepsLastDocuments(t *testing.T) {
	s, ft := newTestServer(t)
	twoSources(t, s)
	c := coreOf(s)
	if !complete(t, s) {
		t.Fatal("not complete with every source answered")
	}
	c.setFail("catalog-source-git", 503)
	ft.tick()
	x := s.index()
	if x.get("component:default/payments") == nil {
		t.Fatal("documents of a failing source dropped")
	}
	if !complete(t, s) {
		t.Fatal("not complete while a source that answered fails: its documents are kept")
	}
	if got := problemTexts(x); len(got) != 1 || got[0] != "catalog-source-git:0 source catalog-source-git unavailable: 503 provider_unavailable: x" {
		t.Fatalf("%v", got)
	}
	// Still failing the same way: nothing to rebuild.
	ft.tick()
	if s.index() != x {
		t.Fatal("rebuilt without a change")
	}
	c.setFail("catalog-source-git", 0)
	ft.tick()
	if got := problemTexts(s.index()); len(got) != 0 {
		t.Fatalf("problem kept after recovery: %v", got)
	}
}

func TestSourceNeverAnsweredIsProblemAndHealthy(t *testing.T) {
	s, ft := newTestServer(t)
	c := coreOf(s)
	c.setSources("down", t.TempDir())
	c.setFail("down", 502)
	applyAndWait(t, s, `{}`)
	if got := problemTexts(s.index()); len(got) != 1 || !strings.Contains(got[0], "source down unavailable: 502") {
		t.Fatalf("%v", got)
	}
	// It answered, with an error: the catalog is ready, without it.
	if code := call(s, "GET", "/_kigumi/health", "", testToken).Code; code != 200 {
		t.Fatalf("health %d", code)
	}
	// But its entities are missing, so the list says it is not complete.
	if complete(t, s) {
		t.Fatal("complete before a source answered")
	}
	c.setFail("down", 0)
	ft.tick()
	if !complete(t, s) {
		t.Fatal("not complete once the source answered")
	}
}

func TestSourceAddedLaterIsNotCompleteUntilItAnswers(t *testing.T) {
	s, ft := newTestServer(t)
	rootA, rootB := twoSources(t, s)
	c := coreOf(s)
	c.setSources("catalog-source-fs", rootA)
	ft.tick()
	c.setSources("catalog-source-fs", rootA, "catalog-source-git", rootB)
	c.setFail("catalog-source-git", 503)
	ft.tick()
	if complete(t, s) {
		t.Fatal("complete before the added source answered")
	}
	c.setFail("catalog-source-git", 0)
	ft.tick()
	if !complete(t, s) {
		t.Fatal("not complete once the added source answered")
	}
}

func TestBadAnswerIsProblem(t *testing.T) {
	s, _ := newTestServer(t)
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/_kigumi/providers/catalog-source.v1":
			w.Write([]byte(`{"items":[{"name":"odd","status":"ready"}]}`))
			return
		case strings.HasPrefix(r.URL.Path, "/_kigumi/providers/"):
			w.Write([]byte(`{"items":[]}`))
			return
		}
		w.Write([]byte(`{"items": [`))
	}))
	t.Cleanup(bad.Close)
	s.sourceCore = bad.URL
	applyAndWait(t, s, `{}`)
	if got := problemTexts(s.index()); len(got) != 1 || !strings.Contains(got[0], "source odd unavailable: malformed answer") {
		t.Fatalf("%v", got)
	}
}

// Every source gone at once, as while the only one is replaced, takes
// nothing away: the entities stay, with a problem that says why, until a
// source is there again.
func TestEverySourceGone(t *testing.T) {
	s, ft := newTestServer(t)
	rootA, rootB := twoSources(t, s)
	coreOf(s).setSources()
	ft.tick()
	x := s.index()
	if x.get("component:default/payments") == nil || x.get("component:default/ledger") == nil {
		t.Fatal("the entities went with their sources")
	}
	if got := problemTexts(x); !strings.Contains(strings.Join(got, "\n"), "no catalog source is installed") {
		t.Errorf("problems %q", got)
	}
	coreOf(s).setSources("catalog-source-fs", rootA, "catalog-source-git", rootB)
	ft.tick()
	if x = s.index(); len(x.problems) != 0 || !x.complete || x.get("component:default/payments") == nil {
		t.Errorf("back: complete %v, problems %q", x.complete, problemTexts(x))
	}
}

// A catalog that never had a source can't say what is absent.
func TestNoSource(t *testing.T) {
	s, _ := newTestServer(t)
	applyAndWait(t, s, "{}")
	if s.index().complete {
		t.Error("complete without a source")
	}
}

func TestSourceRemovedFromListIsDropped(t *testing.T) {
	s, ft := newTestServer(t)
	rootA, _ := twoSources(t, s)
	coreOf(s).setSources("catalog-source-fs", rootA)
	ft.tick()
	x := s.index()
	if x.get("component:default/payments") != nil || x.get("component:default/ledger") == nil {
		t.Fatal("entities of a removed source still listed")
	}
}

func TestUnchangedSourceAnswers304AndNothingIsRebuilt(t *testing.T) {
	s, ft := newTestServer(t)
	root := t.TempDir()
	writeFile(t, root, "a.yaml", group("one"))
	configure(t, s, root, "")
	first := s.index()
	ft.tick()
	ft.tick()
	if s.index() != first {
		t.Fatal("rebuilt without a change")
	}
	calls, full := coreOf(s).counts(testSource)
	if calls < 3 || full != 1 {
		t.Fatalf("%d calls, %d full answers: If-None-Match not sent", calls, full)
	}
}

func TestNotHealthyUntilEverySourceAnswered(t *testing.T) {
	s, _ := newTestServer(t)
	c := coreOf(s)
	c.setSources("slow", t.TempDir())
	hold := make(chan struct{})
	c.mu.Lock()
	c.hold = hold
	c.mu.Unlock()
	if err := s.applyConfig([]byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	eventually(t, "documents call", func() bool { n, _ := c.counts("slow"); return n == 1 })
	if code := call(s, "GET", "/_kigumi/health", "", testToken).Code; code != 503 {
		t.Fatalf("health %d while a source has not answered", code)
	}
	if code := call(s, "GET", "/_kigumi/cap/catalog.v1/entities", "", testToken).Code; code != 503 {
		t.Fatalf("entities %d before the first poll", code)
	}
	close(hold)
	eventually(t, "healthy", func() bool { return call(s, "GET", "/_kigumi/health", "", testToken).Code == 200 })
}

func TestProviderListFailure(t *testing.T) {
	s, ft := newTestServer(t)
	c := coreOf(s)
	root := t.TempDir()
	writeFile(t, root, "a.yaml", group("one"))
	c.setSources(testSource, root)
	c.mu.Lock()
	c.listStatus = 503
	c.mu.Unlock()
	applyAndWait(t, s, `{}`)
	if got := problemTexts(s.index()); len(got) != 1 || !strings.Contains(got[0], ":0 cannot list catalog sources: 503 starting") {
		t.Fatalf("%v", got)
	}
	if code := call(s, "GET", "/_kigumi/health", "", testToken).Code; code != 503 {
		t.Fatalf("health %d before the sources were listed", code)
	}
	if complete(t, s) {
		t.Fatal("complete before the sources were listed")
	}
	c.mu.Lock()
	c.listStatus = 0
	c.mu.Unlock()
	ft.tick()
	if s.index().get("group:default/one") == nil || len(s.index().problems) != 0 {
		t.Fatalf("%v", problemTexts(s.index()))
	}
	if code := call(s, "GET", "/_kigumi/health", "", testToken).Code; code != 200 {
		t.Fatalf("health %d", code)
	}

	// A later failure keeps the sources it knew.
	c.mu.Lock()
	c.listStatus = 503
	c.mu.Unlock()
	ft.tick()
	if s.index().get("group:default/one") == nil || len(s.index().problems) != 1 {
		t.Fatalf("%v", problemTexts(s.index()))
	}
	if !complete(t, s) {
		t.Fatal("not complete after a later listing failure: the known sources answered")
	}
}

func TestSourceProblemsAreListed(t *testing.T) {
	s, _ := newTestServer(t)
	root := t.TempDir()
	writeFile(t, root, "ok.yaml", group("one"))
	writeFile(t, root, "broken.yaml", "kind: [unclosed\n")
	configure(t, s, root, "")
	got := problemTexts(s.index())
	if len(got) != 1 || !strings.HasPrefix(got[0], testSource+":broken.yaml:0 invalid YAML") {
		t.Fatalf("%v", got)
	}
}

func TestNoCoreIsProblem(t *testing.T) {
	s, _ := newTestServer(t)
	s.sourceCore = ""
	applyAndWait(t, s, `{}`)
	// Neither the sources nor the defaults providers can be listed.
	if got := problemTexts(s.index()); len(got) != 2 || !strings.Contains(got[0], "KIGUMI_CORE is not set") || !strings.Contains(got[1], "entity-defaults providers: unavailable: KIGUMI_CORE is not set") {
		t.Fatalf("%v", got)
	}
}

func TestDocumentsKeepYAMLTypes(t *testing.T) {
	raw := `{"items":[
	  {"location":"a.yaml","line":3,"document":{"apiVersion":"kigumi/v1","kind":"Component","metadata":{"name":"x","labels":{"n":"1"}},"spec":{"replicas":3,"ratio":0.5,"big":12345678901234567,"on":true,"owner":"team-a"}}},
	  {"location":"a.yaml","line":9,"document":null},
	  {"location":"b.yaml","line":1,"document":["not","a","mapping"]},
	  {"location":"c.yaml","line":1,"document":{"apiVersion":"kigumi/v1","kind":"Group","metadata":{"name":["x"]}}}
	],"problems":[{"location":"d.yaml","line":2,"message":"invalid YAML: bad"}]}`
	docs, probs, err := parseDocuments("src", []byte(raw))
	if err != nil || len(docs) != 3 || len(probs) != 1 || probs[0] != loadError("src:d.yaml", 2, "invalid YAML: bad", "") {
		t.Fatalf("%v %d %v", err, len(docs), probs)
	}
	x := buildFromSources("", []*sourceState{{name: "src", docs: docs, problems: probs}}, nil, nil)
	e := x.get("component:default/x")
	if e == nil || e.Line != 3 || e.Source != "src:a.yaml" {
		t.Fatalf("%+v", e)
	}
	if e.Spec["replicas"] != 3 || e.Spec["ratio"] != 0.5 || e.Spec["big"] != 12345678901234567 || e.Spec["on"] != true || e.Spec["owner"] != "group:default/team-a" {
		t.Fatalf("spec types: %#v", e.Spec)
	}
	got := strings.Join(problemTexts(x), "\n")
	for _, want := range []string{"src:b.yaml:1 document is not a mapping", "src:c.yaml:1 invalid entity: unmarshal errors:\n  cannot unmarshal !!seq into string"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	b, _ := json.Marshal(e)
	if !strings.Contains(string(b), `"replicas":3}`) {
		t.Errorf("%s", b)
	}
}

// A definition of higher precedence wins wherever its source is, and the
// others yield to it without a problem; one of the same precedence is still
// a duplicate.
func TestPrecedenceAcrossSources(t *testing.T) {
	user := func(title, prec string) string {
		p := ""
		if prec != "" {
			p = `,"precedence":"` + prec + `"`
		}
		return `{"location":"` + title + `","line":1` + p + `,"document":{"apiVersion":"kigumi/v1","kind":"User","metadata":{"name":"carol","title":"` + title + `"}}}`
	}
	src := func(name string, items ...string) *sourceState {
		docs, probs, err := parseDocuments(name, []byte(`{"items":[`+strings.Join(items, ",")+`],"problems":[]}`))
		if err != nil {
			t.Fatal(err)
		}
		return &sourceState{name: name, docs: docs, problems: probs}
	}
	tests := []struct {
		name      string
		sources   []*sourceState
		want      string
		wantProbs []string
	}{
		{"curated after observed", []*sourceState{src("signins", user("seen", "observed")), src("files", user("people", ""))}, "people", nil},
		{"curated before observed", []*sourceState{src("files", user("people", "curated")), src("signins", user("seen", "observed"))}, "people", nil},
		{"synced over observed", []*sourceState{src("signins", user("seen", "observed")), src("ldap", user("dir", "synced"))}, "dir", nil},
		{"two observed", []*sourceState{src("a", user("one", "observed")), src("b", user("two", "observed"))}, "one",
			[]string{"b:two:1 duplicate entity user:default/carol, already defined in a:one:1"}},
		{"unknown precedence is curated", []*sourceState{src("a", user("odd", "loud")), src("b", user("seen", "observed"))}, "odd",
			[]string{`a:odd:1 unknown precedence "loud"; taken as curated`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			x := buildFromSources("", tt.sources, nil, nil)
			if e := x.get("user:default/carol"); e == nil || e.Metadata.Title != tt.want {
				t.Fatalf("%+v", e)
			}
			if len(x.entities) != 1 {
				t.Errorf("%d entities", len(x.entities))
			}
			if got := problemTexts(x); strings.Join(got, "|") != strings.Join(tt.wantProbs, "|") {
				t.Errorf("problems %q", got)
			}
		})
	}
}

// A source's history fields reach the entity, its API answer and its page;
// ones that cannot be used are left out with a problem.
func TestHistory(t *testing.T) {
	doc := func(fields string) string {
		return `{"items":[{"location":"svc.yaml","line":1` + fields + `,"document":{"apiVersion":"kigumi/v1","kind":"Component","metadata":{"name":"svc"}}}],"problems":[]}`
	}
	docs, probs, err := parseDocuments("git", []byte(doc(`,"createdAt":"2026-03-02T10:00:00+09:00","createdBy":"Alice A","updatedAt":"2026-11-10T08:00:00Z","updatedBy":"Bob"`)))
	if err != nil || len(probs) != 0 {
		t.Fatal(err, probs)
	}
	s, _ := newTestServer(t)
	s.idx.Store(buildFromSources("", []*sourceState{{name: "git", docs: docs}}, nil, nil))
	now = func() time.Time { return time.Date(2026, 11, 13, 9, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { now = time.Now })

	rec := get(s, "/catalog/component/default/svc")
	for _, want := range []string{
		`<dt>Created</dt><dd title="Mar 2, 2026, 01:00 UTC">Mar 2, 2026 by Alice A</dd>`,
		`<dt>Updated</dt><dd title="Nov 10, 2026, 08:00 UTC">3 days ago by Bob</dd>`,
	} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("page lacks %s", want)
		}
	}
	rec = call(s, "GET", "/_kigumi/cap/catalog.v1/entities/component/default/svc", "", testToken)
	var e struct{ History map[string]string }
	if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil || e.History["createdAt"] != "2026-03-02T01:00:00Z" || e.History["updatedBy"] != "Bob" {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}

	_, probs, _ = parseDocuments("git", []byte(doc(`,"createdAt":"yesterday","updatedBy":"a\nb"`)))
	if len(probs) != 2 {
		t.Errorf("%v", probs)
	}
	if docs, _, _ := parseDocuments("git", []byte(doc(""))); docs[0].history != nil {
		t.Errorf("history without fields: %+v", docs[0].history)
	}
}

func TestAgo(t *testing.T) {
	at := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	for d, want := range map[time.Duration]string{
		10 * time.Second:     "just now",
		time.Minute:          "1 minute ago",
		5 * time.Hour:        "5 hours ago",
		30 * 24 * time.Hour:  "30 days ago",
		400 * 24 * time.Hour: "Jan 2, 2026",
	} {
		if got := ago(d, at); got != want {
			t.Errorf("%v: %q, want %q", d, got, want)
		}
	}
}

// A workflow's kigumi/created-by and kigumi/created-with show on the
// Metadata card, as links when the catalog has them.
func TestOrigin(t *testing.T) {
	docs, _, err := parseDocuments("git", []byte(`{"items":[
	 {"location":"svc.yaml","line":1,"document":{"apiVersion":"kigumi/v1","kind":"Component","metadata":{"name":"svc",
	  "annotations":{"kigumi/created-by":"user:default/alice","kigumi/created-with":"workflow:default/new-service"}}}},
	 {"location":"alice.yaml","line":1,"document":{"apiVersion":"kigumi/v1","kind":"User","metadata":{"name":"alice"},"spec":{"profile":{"displayName":"Alice A"}}}}],
	 "problems":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	s, _ := newTestServer(t)
	s.idx.Store(buildFromSources("", []*sourceState{{name: "git", docs: docs}}, nil, nil))
	body := get(s, "/catalog/component/default/svc").Body.String()
	for _, want := range []string{
		`<dt>Created by</dt><dd><kigumi-entity-ref ref="user:default/alice" source="catalog/entity"><a href="/catalog/user/default/alice">Alice A</a></kigumi-entity-ref></dd>`,
		`<dt>Created with</dt><dd>workflow:default/new-service <span class="k-muted">(not in catalog)</span></dd>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %s", want)
		}
	}
}

// A problem at the place an entity was loaded from is about that entity; one
// elsewhere, about none.
func TestProblemEntities(t *testing.T) {
	e := &Entity{APIVersion: "kigumi/v1", Kind: "Group", Metadata: Metadata{Name: "g", Namespace: "default"}, Spec: map[string]any{}, Source: "s:a.yaml", Line: 3}
	x := buildIndex([]*Entity{e}, []Problem{
		loadError("s:a.yaml", 3, "editUrl bad", ""),
		loadError("s:a.yaml", 9, "invalid YAML", ""),
		loadError("s:b.yaml", 3, "elsewhere", ""),
		loadError("s", 0, "source s unavailable", ""),
		loadError("s:a.yaml", 9, "named", "group:default/other"),
	})
	got := map[string]string{}
	for _, p := range x.problems {
		got[p.Message] = p.Entity
	}
	want := map[string]string{"editUrl bad": "group:default/g", "invalid YAML": "", "elsewhere": "", "source s unavailable": "", "named": "group:default/other"}
	if !maps.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// What a source cannot read is an error; what the catalog loads anyway,
// leaving a field out or taking a default, a warning.
func TestSourceProblemSeverity(t *testing.T) {
	raw := `{"items":[{"location":"a.yaml","line":1,"editUrl":"javascript:x","precedence":"loud","createdAt":"yesterday",` +
		`"document":{"apiVersion":"kigumi/v1","kind":"Component","metadata":{"name":"a"}}}],"problems":[{"location":"b.yaml","line":2,"message":"invalid YAML"}]}`
	_, probs, err := parseDocuments("src", []byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, p := range probs {
		got[p.Message] = p.Severity
	}
	want := map[string]string{
		"invalid YAML": "error",
		"editUrl must be an http or https URL; no Edit link":      "warning",
		`unknown precedence "loud"; taken as curated`:             "warning",
		`createdAt "yesterday" is not an RFC 3339 time; left out`: "warning",
	}
	if !maps.Equal(got, want) {
		t.Errorf("%v\nwant %v", got, want)
	}
}

// What the entity contract says of a loaded entity is a warning about it,
// the same words catalog.v1 check gives for its file: the entity loads all
// the same. An entity the catalog cannot read gets its error only.
func TestSchemaWarningsOnEntities(t *testing.T) {
	raw := `{"items":[
	  {"location":"w.yaml","line":1,"document":{"apiVersion":"kigumi/v1","kind":"Workflow","metadata":{"name":"w"},"spec":{"type":"operations","owner":"dev","engine":"e","workflow":"w","targets":[{"kinds":["component"],"colour":"red"}]}}},
	  {"location":"ok.yaml","line":1,"document":{"apiVersion":"kigumi/v1","kind":"Group","metadata":{"name":"dev"},"spec":{"type":"team"}}},
	  {"location":"bad.yaml","line":1,"document":{"apiVersion":"kigumi/v1","kind":"Group","metadata":{"name":["x"]}}}
	]}`
	docs, _, err := parseDocuments("src", []byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	schema, err := entitySchema()
	if err != nil {
		t.Fatal(err)
	}
	x := buildFromSources("", []*sourceState{{name: "src", docs: docs}}, nil, schema)
	if x.get("workflow:default/w") == nil {
		t.Fatal("an entity the contract warns about is not loaded")
	}
	var got []string
	for _, p := range x.problems {
		got = append(got, p.Severity+" "+p.Entity+" "+p.Message)
	}
	want := "warning workflow:default/w spec.targets[0]: additional properties 'colour' not allowed"
	if !slices.Contains(got, want) {
		t.Errorf("problems %q lack %q", got, want)
	}
	for _, g := range got {
		if strings.Contains(g, "group:default/dev") || strings.HasPrefix(g, "warning") && strings.Contains(g, "bad.yaml") {
			t.Errorf("unexpected problem %q", g)
		}
	}
	if n := len(got); n != 2 {
		t.Errorf("%d problems %q, want the warning and bad.yaml's error", n, got)
	}
}
