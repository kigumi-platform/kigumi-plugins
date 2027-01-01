package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/findings"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/toolprojects"
)

const testToken = "test-token"

var realNow = time.Now

func TestMain(m *testing.M) {
	timing = toolprojects.Timing{ReadEvery: time.Hour, RetryMin: 10 * time.Millisecond, RetryMax: 50 * time.Millisecond, NoteEvery: 20 * time.Millisecond, TellEvery: 300 * time.Millisecond}
	os.Exit(contracts.Main(m))
}

// sonar is a fake SonarQube. It answers what a real one did (testdata), and
// as it did for a project that the token can't browse: only the component
// says so, and the rest is empty.
type sonar struct {
	*httptest.Server
	mu        sync.Mutex
	files     map[string]string
	projects  map[string]string // key -> "", or "empty", "forbidden", "file", "indexing"
	replace   map[string]string // path -> the answer
	down      int
	asked     map[string]int // by path and project
	expires   string
	standard  bool
	cloud     bool
	lastQuery string
}

func newSonar(t *testing.T) *sonar {
	g := &sonar{files: map[string]string{}, replace: map[string]string{}, asked: map[string]int{}, expires: "2099-01-10T00:00:00+0000", projects: map[string]string{
		"payments-checkout": "", "payments-empty": "empty", "payments-closed": "forbidden", "payments-checkout:app.py": "file", "payments-big": "indexing",
		"orders-api": "", "legacy": ""}}
	for _, f := range []string{"show", "measures", "issues", "metrics", "emptyshow"} {
		b, err := os.ReadFile("testdata/" + f + ".json")
		if err != nil {
			t.Fatal(err)
		}
		g.files[f] = string(b)
	}
	g.Server = httptest.NewServer(http.HandlerFunc(g.serve))
	t.Cleanup(g.Close)
	return g
}

func (g *sonar) serve(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	q := r.URL.Query()
	key := q.Get("component") + q.Get("components") + q.Get("componentKeys")
	g.asked[strings.TrimSpace(r.URL.Path+" "+key)]++
	say := func(code int, body string) {
		w.Header().Set("Content-Type", "application/json")
		if code == 200 && g.expires != "" {
			w.Header().Set("SonarQube-Authentication-Token-Expiration", g.expires)
		}
		w.WriteHeader(code)
		w.Write([]byte(strings.ReplaceAll(body, "payments-checkout", key)))
	}
	how, there := g.projects[key]
	switch p := r.URL.Path; {
	case g.down != 0:
		say(g.down, "")
	case r.Header.Get("Authorization") != "Bearer sonar-token":
		say(401, "")
	case g.replace[p] != "":
		say(200, g.replace[p])
	case p == "/api/metrics/search":
		say(200, g.files["metrics"])
	case p == "/api/v2/clean-code-policy/mode" && g.cloud:
		say(404, `{"errors":[{"msg":"Unknown url"}]}`)
	case p == "/api/v2/clean-code-policy/mode":
		say(200, fmt.Sprintf(`{"mode":%q,"modified":false}`, map[bool]string{true: "STANDARD_EXPERIENCE", false: "MQR"}[g.standard]))
	case p == "/api/components/show" && !there:
		say(404, `{"errors":[{"msg":"Component key '`+key+`' not found"}]}`)
	case p == "/api/components/show" && how == "forbidden":
		say(403, `{"errors":[{"msg":"Insufficient privileges"}]}`)
	case p == "/api/components/show" && how == "empty":
		say(200, strings.ReplaceAll(g.files["emptyshow"], "payments-empty", key))
	case p == "/api/components/show" && how == "file":
		say(200, strings.Replace(g.files["show"], `"TRK"`, `"FIL"`, 1))
	case p == "/api/components/show" && how == "indexing":
		say(200, strings.Replace(g.files["show"], `"needIssueSync": false`, `"needIssueSync": true`, 1))
	case p == "/api/components/show":
		say(200, g.files["show"])
	case p == "/api/measures/component" && how != "" && how != "indexing":
		say(200, `{"component": {"key": "x", "measures": []}}`)
	case p == "/api/measures/component":
		for _, m := range strings.Split(q.Get("metricKeys"), ",") {
			if !strings.Contains(g.files["metrics"], `"`+m+`"`) {
				say(404, `{"errors":[{"msg":"The following metric keys are not found: `+m+`"}]}`)
				return
			}
		}
		say(200, g.files["measures"])
	case p == "/api/issues/search" && how != "":
		say(200, `{"total": 0, "issues": [], "components": [], "rules": []}`)
	case p == "/api/issues/search":
		g.lastQuery = r.URL.RawQuery
		say(200, g.files["issues"])
	default:
		say(404, "")
	}
}

func (g *sonar) set(f func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	f()
}

func (g *sonar) count(what string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.asked[what]
}

// world is the plugin with a fake core, whose catalog has entities, and a
// fake SonarQube.
type world struct {
	s         *server
	sonar     *sonar
	dir       string
	mu        sync.Mutex
	later     time.Duration // how far the plugin's clock is ahead
	entities  map[string]string
	published []string
	status    map[string]string // by path, the last report
}

func entity(kind, name, owner, annotation string) string {
	if annotation != "" {
		annotation = `, "annotations": {"kigumi/project.sonarqube": "` + annotation + `"}`
	}
	if owner != "" {
		owner = `"owner": "group:default/` + owner + `"`
	}
	return `{"apiVersion": "kigumi/v1", "kind": "` + kind + `", "metadata": {"name": "` + name + `", "namespace": "default"` + annotation + `}, "spec": {` + owner + `}}`
}

const (
	head     = `{"secretsDir": %q, "servers": [{"id": "main", "url": %q, "webhookSecret": "hook", "read": {"source": "token", "token": {"file": "token"}}}], `
	projects = `"projects": [{"match": {"kinds": ["component"]}, "project": "{spec.owner|name}-{name}", "limits": ["{spec.owner|name}-*"]}]`
)

func newWorld(t *testing.T) *world {
	t.Helper()
	wd := &world{s: newServer(defaultPluginName, testToken), sonar: newSonar(t), dir: t.TempDir(), status: map[string]string{}, entities: map[string]string{
		"component:default/checkout":  entity("Component", "checkout", "payments", ""),
		"component:default/empty":     entity("Component", "empty", "payments", ""),
		"component:default/closed":    entity("Component", "closed", "payments", ""),
		"component:default/big":       entity("Component", "big", "payments", ""),
		"component:default/unknown":   entity("Component", "unknown", "payments", ""),
		"component:default/renamed":   entity("Component", "renamed", "payments", "payments-checkout"),
		"component:default/file":      entity("Component", "file", "payments", "payments-checkout:app.py"),
		"component:default/spoof":     entity("Component", "spoof", "payments", "orders-api"),
		"component:default/star":      entity("Component", "star", "payments", "payments-*"),
		"component:default/ownerless": entity("Component", "ownerless", "", ""),
		"component:default/other":     entity("Component", "other", "orders", ""),
		"api:default/checkout":        entity("API", "checkout", "payments", ""),
	}}
	os.WriteFile(filepath.Join(wd.dir, "token"), []byte("sonar-token\n"), 0o600)
	os.WriteFile(filepath.Join(wd.dir, "hook"), []byte("test-hook-secret-0002\ntest-hook-secret-0001\n"), 0o600)
	wd.s.now = func() time.Time {
		wd.mu.Lock()
		defer wd.mu.Unlock()
		return time.Now().Add(wd.later)
	}
	core := httptest.NewServer(contracts.Core(http.HandlerFunc(wd.core)))
	t.Cleanup(core.Close)
	wd.s.connect(core.URL)
	t.Cleanup(wd.s.projects.Stop)
	wd.configure(t, wd.config(projects))
	return wd
}

func (wd *world) config(rest string) string {
	return fmt.Sprintf(head, wd.dir, wd.sonar.URL) + rest + "}"
}

func (wd *world) configure(t *testing.T, cfg string) {
	t.Helper()
	if code, body := wd.call("PUT", "/_kigumi/config", "", cfg); code != http.StatusNoContent {
		t.Fatal(code, body)
	}
}

// call calls the plugin as core does.
func (wd *world) call(method, path, who, body string, headers ...string) (int, string) {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	if who != "" {
		r.Header.Set("X-Kigumi-Identity", who)
	}
	for i := 0; i < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	contracts.Handler(wd.s).ServeHTTP(w, r)
	return w.Code, w.Body.String()
}

func (wd *world) core(w http.ResponseWriter, r *http.Request) {
	wd.mu.Lock()
	defer wd.mu.Unlock()
	who, p := r.Header.Get("X-Kigumi-Identity"), r.URL.Path
	switch {
	case p == "/_kigumi/cap/permission.v1/authorize":
		var in struct {
			Checks []struct{ Permission string } `json:"checks"`
		}
		json.NewDecoder(r.Body).Decode(&in)
		var res []string
		for range in.Checks {
			res = append(res, fmt.Sprintf(`{"allow": %t}`, who != "user:default/bob"))
		}
		fmt.Fprintf(w, `{"results": [%s]}`, strings.Join(res, ","))
	case p == "/_kigumi/events" && r.Method == http.MethodPost:
		var in struct {
			Events []struct{ Type, Subject string } `json:"events"`
		}
		json.NewDecoder(r.Body).Decode(&in)
		for _, e := range in.Events {
			wd.published = append(wd.published, e.Type+" "+e.Subject)
		}
		w.WriteHeader(http.StatusAccepted)
		w.Write([]byte(`{"accepted": 1}`))
	case strings.HasPrefix(p, "/_kigumi/cap/entity-status.v1/"):
		var raw json.RawMessage
		json.NewDecoder(r.Body).Decode(&raw)
		wd.status[p[strings.LastIndex(p, "/")+1:]] = string(raw)
		w.WriteHeader(http.StatusNoContent)
	case p == "/_kigumi/cap/catalog.v1/entities/query":
		var items []string
		for ref, e := range wd.entities {
			if strings.HasPrefix(ref, "component:") {
				items = append(items, e)
			}
		}
		fmt.Fprintf(w, `{"items": [%s], "total": %d, "complete": true}`, strings.Join(items, ","), len(items))
	case strings.HasPrefix(p, "/_kigumi/cap/catalog.v1/entities/"):
		ref := strings.Replace(strings.TrimPrefix(p, "/_kigumi/cap/catalog.v1/entities/"), "/", ":", 1)
		e := wd.entities[ref]
		if e == "" || who == "user:default/carol" {
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"error": {"code": "not_found", "message": "no such entity"}}`))
			return
		}
		w.Write([]byte(e))
	default:
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte(`{"error": {"code": "capability_not_found", "message": "none"}}`))
	}
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal("never: " + what)
}

const alice = "user:default/alice"

// quality is the entity's, once its project was read.
func (wd *world) quality(t *testing.T, ref string) (q qualityJSON) {
	t.Helper()
	eventually(t, "the project of "+ref, func() bool {
		code, body := wd.call("GET", "/api/sonarqube/quality?entity="+ref, alice, "")
		q = qualityJSON{}
		if err := json.Unmarshal([]byte(body), &q); code != 200 || err != nil {
			t.Fatal(ref, code, body)
		}
		return q.State != statePending
	})
	return q
}

// problems is what the plugin tells of one entity: its findings, or why not.
func (wd *world) problems(t *testing.T, ref string) (a findings.Answer) {
	t.Helper()
	eventually(t, "the problems of "+ref, func() bool {
		code, body := wd.call("POST", "/_kigumi/cap/security-source.v1/findings/query", alice, `{"entities": ["`+ref+`"]}`)
		a = findings.Answer{}
		if err := json.Unmarshal([]byte(body), &a); code != 200 || err != nil {
			t.Fatal(ref, code, body)
		}
		return len(a.Failures) == 0 || a.Failures[0].Reason != findings.Pending || strings.HasSuffix(ref, "/big")
	})
	return a
}

// What a real SonarQube answered is shown.
func TestQuality(t *testing.T) {
	wd := newWorld(t)
	for _, ref := range []string{"component:default/checkout", "component:default/renamed"} {
		q := wd.quality(t, ref)
		if q.State != stateMeasured || q.Gate == nil || q.Gate.Passed || q.Gate.FewLines || len(q.Gate.Conditions) != 3 {
			t.Fatalf("%s: %+v", ref, q)
		}
		if c := q.Gate.Conditions[0]; c.Name != "Coverage on New Code" || c.Type != "PERCENT" || !c.AtLeast || c.Limit != 80 || *c.Value != 33.3 || c.Passed {
			t.Errorf("%+v", c)
		}
		if !q.Gate.Conditions[2].Passed {
			t.Errorf("what failed isn't first: %+v", q.Gate.Conditions)
		}
		if q.Reliability.Rating != "C" || q.Maintainability.Rating != "A" || *q.Reliability.Issues.Overall != 2 || *q.Coverage.New != 33.3 || q.Lines == nil || q.AnalyzedAt == nil || q.NewSince == nil {
			t.Errorf("%+v", q)
		}
		if q.Security == nil || q.Security.Rating != "E" {
			t.Errorf("nothing shows its security problems: %+v", q.Security)
		}
		if q.Project.URL != wd.sonar.URL+"/dashboard?id=payments-checkout" {
			t.Error(q.Project)
		}
	}
	for ref, want := range map[string]string{
		"component:default/empty":     stateNotAnalyzed + " ",
		"component:default/unknown":   stateNoProject + " SonarQube has no project payments-unknown that this entity can show.",
		"component:default/closed":    stateNoProject + " SonarQube has no project payments-closed that this entity can show.",
		"component:default/file":      stateNoProject + " SonarQube has no project payments-checkout:app.py that this entity can show.",
		"component:default/spoof":     stateNoProject + " SonarQube has no project orders-api that this entity can show.",
		"component:default/star":      stateNoProject + " This is no project key. Copy it from the project's page in SonarQube.",
		"component:default/ownerless": stateNoProject + " A field that names its project is empty: spec.owner, name.",
		"api:default/checkout":        stateNoProject + " It has no project in SonarQube.",
	} {
		if q := wd.quality(t, ref); q.State+" "+q.Message != want {
			t.Errorf("%s: %s %s, want %s", ref, q.State, q.Message, want)
		}
	}
	// Another team's project isn't even asked for.
	if n := wd.sonar.count("/api/components/show orders-api"); n != 0 {
		t.Errorf("orders-api was asked for %d times", n)
	}
	// Its rating doesn't depend on who asked for the problems before.
	wd.problems(t, "component:default/checkout")
	if q := wd.quality(t, "component:default/checkout"); q.Security == nil || q.Security.Rating == "" {
		t.Errorf("no security rating: %+v", q.Security)
	}
}

// SonarQube before software qualities, or set to rate as then.
func TestStandardExperience(t *testing.T) {
	wd := newWorld(t)
	wd.sonar.set(func() {
		wd.sonar.standard = true
		m := wd.sonar.files["measures"]
		wd.sonar.files["measures"] = strings.Replace(m, `"metric": "reliability_rating",
    "value": "3.0"`, `"metric": "reliability_rating",
    "value": "2.0"`, 1)
		if m == wd.sonar.files["measures"] {
			m = strings.Join(strings.Fields(m), "")
			i := strings.Index(m, `"metric":"reliability_rating","value":"3.0"`)
			if i < 0 {
				t.Fatal("no reliability_rating in testdata")
			}
			wd.sonar.files["measures"] = strings.Replace(m, `"metric":"reliability_rating","value":"3.0"`, `"metric":"reliability_rating","value":"2.0"`, 1)
		}
	})
	if q := wd.quality(t, "component:default/checkout"); q.Reliability.Rating != "B" {
		t.Errorf("%+v", q.Reliability)
	}
}

func TestOldServer(t *testing.T) {
	wd := newWorld(t)
	wd.sonar.set(func() {
		wd.sonar.files["metrics"] = `{"metrics": [{"key": "reliability_rating", "name": "Reliability Rating", "type": "RATING"}, {"key": "ncloc", "name": "Lines of Code", "type": "INT"}], "total": 2}`
		wd.sonar.files["measures"] = `{"component": {"measures": [{"metric": "reliability_rating", "value": "4.0"}, {"metric": "ncloc", "value": "12"}, {"metric": "new_coverage", "periods": [{"index": 1, "value": "50.0"}]}]}}`
		wd.sonar.cloud = true // doesn't tell its mode
	})
	q := wd.quality(t, "component:default/checkout")
	if q.State != stateMeasured || q.Gate != nil || q.Reliability.Rating != "D" || q.Maintainability != nil || *q.Coverage.New != 50 || q.Coverage.Overall != nil {
		t.Errorf("%+v", q)
	}
}

func TestFindings(t *testing.T) {
	wd := newWorld(t)
	a := wd.problems(t, "component:default/checkout")
	if len(a.Items) != 1 || len(a.Items[0].Findings) != 4 || len(a.Items[0].Scans) != 1 {
		t.Fatalf("%+v", a)
	}
	if s := a.Items[0].Scans[0]; s.Tool != "SonarQube" || s.Version == "" || len(s.Kinds) != 3 || s.ObservedAt.IsZero() {
		t.Errorf("%+v", s)
	}
	var got []string
	for _, f := range a.Items[0].Findings {
		line := fmt.Sprintf("%s %s %s %s:%d %s", f.ID, f.Kind, f.Severity, f.Location.Path, f.Location.Line, f.Title)
		if f.Decision != nil {
			line += " | " + f.Decision.State + ": " + f.Decision.Reason
		}
		if !strings.Contains(f.URL, "/project/issues?id=payments-checkout&open="+f.Key) {
			t.Error(f.URL)
		}
		got = append(got, line)
	}
	slices.Sort(got)
	want := []string{
		"python:S2068 secret medium settings.py:3 Credentials should not be hard-coded",
		"python:S2245 code medium app.py:15 Make sure that using this pseudorandom number generator is safe here. | falsePositive: The command is a constant",
		"python:S4790 code high app.py:7 Make sure that hashing data is safe here. | accepted: Only used for cache names",
		"secrets:S6290 secret critical settings.py:2 Amazon Web Services credentials should not be disclosed",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got\n%s", strings.Join(got, "\n"))
	}
	// Zero issues of a project that can't be read is not a clean one.
	for ref, want := range map[string]findings.Reason{
		"component:default/closed": findings.NotScanned, "component:default/empty": findings.NotScanned, "component:default/spoof": findings.NotScanned,
		"component:default/star": findings.NotScanned, "component:default/big": findings.Pending,
	} {
		if a := wd.problems(t, ref); len(a.Items) != 0 || len(a.Failures) != 1 || a.Failures[0].Reason != want {
			t.Errorf("%s: %+v, want %s", ref, a, want)
		}
	}
	if a := wd.problems(t, "api:default/checkout"); len(a.Items)+len(a.Failures) != 0 {
		t.Errorf("of no rule: %+v", a)
	}
}

// A list that ends early or is too long is never taken for all.
func TestManyIssues(t *testing.T) {
	wd := newWorld(t)
	wd.sonar.set(func() { wd.sonar.replace["/api/issues/search"] = `{"total": 700, "issues": []}` })
	if a := wd.problems(t, "component:default/checkout"); len(a.Failures) != 1 || a.Failures[0].Reason != findings.Unavailable {
		t.Errorf("%+v", a)
	}
	var b strings.Builder
	for i := range issuesPage {
		fmt.Fprintf(&b, `,{"key": "k%d", "rule": "go:S1", "message": "m", "severity": "MAJOR", "issueStatus": "OPEN"}`, i)
	}
	wd.sonar.set(func() {
		wd.sonar.replace["/api/issues/search"] = `{"total": 20000, "issues": [` + b.String()[1:] + `]}`
	})
	eventually(t, "the issues there are", func() bool {
		a := wd.problems(t, "component:default/checkout")
		return len(a.Items) == 1 && a.Items[0].Truncated
	})
}

func TestFacts(t *testing.T) {
	wd := newWorld(t)
	wd.quality(t, "component:default/checkout")
	wd.quality(t, "component:default/empty")
	names := `["quality.gatePassed", "quality.coverage", "quality.newCoverage", "quality.duplication", "quality.reliabilityRating", "quality.maintainabilityRating", "quality.analyzedAt"]`
	code, body := wd.call("POST", "/_kigumi/cap/fact-source.v1/facts/query", "", `{"entities": ["component:default/checkout", "component:default/empty", "component:default/unknown"], "facts": `+names+`}`)
	var a struct {
		Items []struct {
			Entity string
			Facts  []struct {
				Name  string
				Value any
			}
		}
	}
	if err := json.Unmarshal([]byte(body), &a); code != 200 || err != nil || len(a.Items) != 2 {
		t.Fatal(code, body)
	}
	got := map[string]any{}
	for _, i := range a.Items {
		for _, f := range i.Facts {
			got[i.Entity+" "+strings.TrimPrefix(f.Name, "quality.")] = f.Value
		}
	}
	if code, body := wd.call("GET", "/_kigumi/cap/fact-source.v1/facts", "", ""); code != 200 || strings.Count(body, `"name":"quality.`) != 7 {
		t.Error(code, body)
	}
	const c, e = "component:default/checkout ", "component:default/empty "
	if got[c+"gatePassed"] != false || got[c+"newCoverage"] != 33.3 || got[c+"reliabilityRating"] != "C" || got[c+"maintainabilityRating"] != "A" || got[c+"duplication"] != 0.0 || got[c+"analyzedAt"] == nil {
		t.Errorf("%v", got)
	}
	if v, ok := got[e+"analyzedAt"]; !ok || v != nil || got[e+"gatePassed"] != nil {
		t.Errorf("never analyzed: %v", got)
	}
}

func TestPeople(t *testing.T) {
	wd := newWorld(t)
	wd.quality(t, "component:default/checkout")
	const q = "/api/sonarqube/quality?entity=component:default/checkout"
	for who, want := range map[string]int{alice: 200, "user:default/bob": 403, "user:default/carol": 404, "": 401} {
		if code, body := wd.call("GET", q, who, ""); code != want {
			t.Errorf("%q: %d %s, want %d", who, code, body, want)
		}
	}
	if code, _ := wd.call("GET", "/api/sonarqube/quality?entity=nonsense", alice, ""); code != 400 {
		t.Error(code)
	}
	present := func(who, ref string) bool {
		code, body := wd.call("GET", "/_kigumi/cap/catalog-entity-ui.v1/presence?entity="+ref, who, "")
		if code != 200 {
			t.Fatal(code, body)
		}
		return strings.Count(body, `"present":true`) == 2
	}
	wd.quality(t, "component:default/unknown")
	if !present(alice, "component:default/checkout") || present("user:default/bob", "component:default/checkout") || present(alice, "component:default/unknown") || !present(alice, "component:default/spoof") {
		t.Error("wrong tabs")
	}
	if code, body := wd.call("GET", "/_kigumi/cap/catalog-entity-ui.v1/extensions", "", ""); code != 200 || strings.Count(body, `"kinds":["component"]`) != 2 {
		t.Error(code, body)
	}
	if code, body := wd.call("GET", "/sonarqube/assets/quality.js", "", ""); code != 200 || !strings.Contains(body, "sonarqube-summary") {
		t.Error(code)
	}
}

// Each half can be off.
func TestHalves(t *testing.T) {
	wd := newWorld(t)
	wd.configure(t, wd.config(projects+`, "findings": {"enabled": false}`))
	before := wd.sonar.count("/api/issues/search payments-checkout")
	if q := wd.quality(t, "component:default/checkout"); q.State != stateMeasured {
		t.Errorf("%+v", q)
	}
	if a := wd.problems(t, "component:default/checkout"); len(a.Items)+len(a.Failures) != 0 || wd.sonar.count("/api/issues/search payments-checkout") != before {
		t.Errorf("findings are off: %+v", a)
	}
	wd.configure(t, wd.config(projects+`, "quality": {"enabled": false}`))
	if _, body := wd.call("GET", "/_kigumi/cap/catalog-entity-ui.v1/extensions", "", ""); !strings.Contains(body, `"items":[]`) {
		t.Error(body)
	}
	if a := wd.problems(t, "component:default/checkout"); len(a.Items) != 1 {
		t.Errorf("%+v", a)
	}
}

// In SonarQube Cloud, a token can read every public project.
func TestCloudOrganization(t *testing.T) {
	wd := newWorld(t)
	wd.sonar.set(func() { wd.sonar.cloud = true })
	cloud := strings.Replace(wd.config(projects), `"webhookSecret"`, `"organization": "acme", "webhookSecret"`, 1)
	show := wd.sonar.files["show"]
	wd.sonar.set(func() {
		wd.sonar.files["show"] = strings.Replace(show, `"qualifier"`, `"organization": "somebody", "qualifier"`, 1)
	})
	wd.configure(t, cloud)
	if q := wd.quality(t, "component:default/checkout"); q.State != stateNoProject {
		t.Errorf("of another organization: %+v", q)
	}
	wd.sonar.set(func() {
		wd.sonar.files["show"] = strings.Replace(show, `"qualifier"`, `"organization": "acme", "qualifier"`, 1)
	})
	wd.configure(t, strings.Replace(cloud, `"organization"`, `"title": "Cloud", "organization"`, 1)) // the same one is not taken again
	if a := wd.problems(t, "component:default/checkout"); len(a.Items) != 1 {
		t.Errorf("%+v", a)
	}
	if q := wd.sonar.lastQuery; !strings.Contains(q, "componentKeys=payments-checkout") || !strings.Contains(q, "organization=acme") {
		t.Error(q)
	}
}

func (wd *world) heard(what string) bool {
	wd.mu.Lock()
	defer wd.mu.Unlock()
	return slices.Contains(wd.published, what)
}

// A webhook has its project read at once, and only its secret lets it.
func TestWebhook(t *testing.T) {
	wd := newWorld(t)
	go wd.s.projects.Run(t.Context())
	wd.quality(t, "component:default/checkout")
	eventually(t, "the index", func() bool {
		_, body := wd.call("GET", "/_kigumi/metrics", "", "")
		return strings.Contains(body, `sonarqube_entities{result="found"} 4`)
	})
	body, err := os.ReadFile("testdata/webhook.json")
	if err != nil {
		t.Fatal(err)
	}
	const (
		path = "/_kigumi/cap/security-source.v1/tools/main/hooks"
		// As the real one signed it, with the older secret of the file.
		signature = "90fa565451e06a32098a19135b3d714ea6629d8f75efcf9311c68b850be09035"
	)
	for _, c := range []struct {
		name, path, body, signature string
	}{
		{"none", path, string(body), ""},
		{"wrong", path, string(body), strings.Repeat("0", 64)},
		{"changed", path, string(body) + " ", signature},
		{"unknown tool", strings.Replace(path, "main", "other", 1), string(body), signature},
	} {
		if code, _ := wd.call("POST", c.path, "", c.body, hook.Signature, c.signature); code != 401 {
			t.Errorf("%s: %d", c.name, code)
		}
	}
	eventually(t, "the audit events", func() bool {
		got := map[string]int{} // in one event or more, as the minute is short here
		for _, e := range contracts.AuditEvents() {
			if n, ok := e.Data["count"].(float64); ok {
				got[fmt.Sprint(e.Type, " ", e.Data["tool"], " ", e.Data["reason"])] += int(n)
			}
		}
		return got[toolprojects.AuditRefuse+" main bad_secret"] == 3 && got[toolprojects.AuditRefuse+" unknown no_secret"] == 1
	})
	before := wd.sonar.count("/api/components/show payments-checkout")
	wd.sonar.set(func() {
		wd.sonar.files["measures"] = strings.ReplaceAll(wd.sonar.files["measures"], "ERROR", "OK")
	})
	if code, got := wd.call("POST", path, "", string(body), hook.Signature, signature); code != 202 {
		t.Fatal(code, got)
	}
	eventually(t, "the new analysis", func() bool {
		q := wd.quality(t, "component:default/checkout")
		return q.Gate.Passed && wd.sonar.count("/api/components/show payments-checkout") > before
	})
	for _, e := range []string{"sonarqube.project.changed.v1 main/payments-checkout", "fact-source.facts.changed.v1 component:default/checkout",
		"security-source.findings.changed.v1 component:default/renamed"} {
		eventually(t, e, func() bool { return wd.heard(e) })
	}
}

// tellAnalyzed sends the webhook of a real SonarQube.
func (wd *world) tellAnalyzed(t *testing.T) {
	t.Helper()
	body, err := os.ReadFile("testdata/webhook.json")
	if err != nil {
		t.Fatal(err)
	}
	if code, got := wd.call("POST", "/_kigumi/cap/security-source.v1/tools/main/hooks", "", string(body), hook.Signature, "90fa565451e06a32098a19135b3d714ea6629d8f75efcf9311c68b850be09035"); code != 202 {
		t.Fatal(code, got)
	}
}

// The page of an entity with the annotation tells how it does, and one text
// is for a project that isn't there and for another team's.
func TestAnnotationStatus(t *testing.T) {
	wd := newWorld(t)
	go wd.s.projects.Run(t.Context())
	for name, want := range map[string]string{
		"renamed": "ProjectFound", "spoof": "SonarQube has no project orders-api that this entity can show. Check the key, and ask your platform team which are allowed.",
		"star": "ProjectInvalid", "file": "ProjectNotFound",
	} {
		eventually(t, name+" "+want, func() bool {
			wd.mu.Lock()
			defer wd.mu.Unlock()
			return strings.Contains(wd.status[name], want)
		})
	}
	wd.mu.Lock()
	defer wd.mu.Unlock()
	if s := wd.status["unknown"]; strings.Contains(s, "Project") {
		t.Errorf("without an annotation: %s", s)
	}
}

// What was read still counts while SonarQube is away, for a day.
func TestAway(t *testing.T) {
	wd := newWorld(t)
	go wd.s.projects.Run(t.Context())
	wd.quality(t, "component:default/checkout")
	cond := func(name string) (c health.Condition) {
		code, body := wd.call("GET", "/_kigumi/health", "", "")
		var h struct{ Conditions []health.Condition }
		if json.Unmarshal([]byte(body), &h) != nil || code != 200 {
			t.Fatal(code, body)
		}
		for _, c := range h.Conditions {
			if c.Type == name {
				return c
			}
		}
		return c
	}
	eventually(t, "reachable", func() bool {
		return cond(tool.Reachable()).Status == "True" && cond(toolprojects.CondToken).Status == "True"
	})
	wd.sonar.set(func() { wd.sonar.down = 401 })
	wd.tellAnalyzed(t)
	eventually(t, "the refused token", func() bool { return strings.Contains(cond(tool.Reachable()).Message, "main: it refused the token") })
	if q := wd.quality(t, "component:default/checkout"); q.State != stateMeasured {
		t.Errorf("%+v", q)
	}
	wd.mu.Lock()
	wd.later = staleAfter + time.Minute
	wd.mu.Unlock()
	if q := wd.quality(t, "component:default/checkout"); q.State != stateUnavailable {
		t.Errorf("%+v", q)
	}
	if a := wd.problems(t, "component:default/checkout"); len(a.Failures) != 1 || a.Failures[0].Reason != findings.Refused {
		t.Errorf("%+v", a)
	}
	wd.sonar.set(func() { wd.sonar.down, wd.sonar.expires = 0, wd.s.now().Add(5*24*time.Hour).Format(sonarTime) })
	eventually(t, "it is back", func() bool { return wd.quality(t, "component:default/checkout").State == stateMeasured })
	eventually(t, "the token's end", func() bool {
		c := cond(toolprojects.CondToken)
		return c.Status == "False" && c.Reason == "ExpiresSoon" && strings.Contains(c.Message, "main: the token expires on ")
	})
}

func TestConfig(t *testing.T) {
	dir := t.TempDir()
	server := `{"id": "a", "url": "https://sonar.example.com", "read": {"source": "token", "token": {"file": "a"}}}`
	rule := `{"match": {"kinds": ["component"]}, "project": "{name}", "limits": ["*"]}`
	cfg := func(server, rule, more string) string {
		return `{"secretsDir": "` + dir + `", "servers": [` + server + `], "projects": [` + rule + `]` + more + `}`
	}
	if _, err := parseConfig([]byte(cfg(server, rule, ""))); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ cfg, want string }{
		{`{}`, "secretsDir is required"},
		{cfg("", rule, ""), "servers: 1 to"},
		{cfg(server, "", ""), "projects: 1 to"},
		{cfg(server+","+server, rule, ""), "a twice"},
		{cfg(server, rule, `, "quality": {"enabled": false}, "findings": {"enabled": false}`), "both off"},
		{cfg(strings.Replace(server, "sonar.example.com", "sonarcloud.io", 1), rule, ""), "organization is required"},
		{cfg(strings.Replace(server, `"file": "a"`, `"file": "../a"`, 1), rule, ""), "file name in secretsDir"},
		{cfg(strings.Replace(server, `"read"`, `"webhookSecret": "x/y", "read"`, 1), rule, ""), "webhookSecret"},
		{cfg(strings.Replace(server, "https://", "ftp://", 1), rule, ""), "http or https"},
		{cfg(server, strings.Replace(rule, `, "limits": ["*"]`, "", 1), ""), "limits: 1 to"},
		{cfg(server, strings.Replace(rule, `["*"]`, `["a b"]`, 1), ""), "not a project's key or pattern"},
		{cfg(server, strings.Replace(rule, `"{name}"`, `"{nope}"`, 1), ""), "project:"},
		{cfg(server+","+strings.Replace(server, `"a"`, `"b"`, 1), rule, ""), "server is required"},
		{cfg(server, strings.Replace(rule, `"project"`, `"server": "b", "project"`, 1), ""), "no server has the id"},
		{cfg(server, strings.Replace(rule, `"project"`, `"extra": 1, "project"`, 1), ""), "extra"},
	} {
		if _, err := parseConfig([]byte(c.cfg)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %s", c.cfg, err, c.want)
		}
	}
}
