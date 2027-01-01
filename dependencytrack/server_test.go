package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/findings"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/toolprojects"
)

const (
	testToken = "test-token"
	alice     = "user:default/alice"
	checkout  = "component:default/checkout"
	prod      = "instance:default/checkout-production"
	staging   = "instance:default/checkout-staging"
)

var digestA, digestB = "sha256:" + strings.Repeat("a", 64), "sha256:" + strings.Repeat("b", 64)

func TestMain(m *testing.M) {
	timing = toolprojects.Timing{ReadEvery: time.Hour, ReadSoon: 50 * time.Millisecond, RetryMin: 10 * time.Millisecond, RetryMax: 50 * time.Millisecond, NoteEvery: 20 * time.Millisecond, TellEvery: 300 * time.Millisecond}
	os.Exit(contracts.Main(m))
}

// version is one of a project in the fake Dependency-Track.
type version struct {
	name, version     string
	classifier        string
	latest, inactive  bool
	uploaded          time.Time // zero without an SBOM
	analyzed          time.Time
	findings          []string
	violations        []string
	outdated, noCount int
}

// track is a fake Dependency-Track. What a real one answered is in testdata,
// and TestRecorded has it answer that.
type track struct {
	*httptest.Server
	mu       sync.Mutex
	paged    bool // as version 5 does; version 4 answers whole lists
	versions map[string]*version
	replace  map[string]string // path -> the answer
	down     int
	asked    map[string]int // by path and name
}

func found(id, component, severity, analysis string) string {
	return fmt.Sprintf(`{"component": {"name": %q, "version": "1.0", "purl": "pkg:npm/%s@1.0?type=x"}, "vulnerability": {"source": "GITHUB", "vulnId": %q, "title": "A hole", "severity": %q, "aliases": [{"cveId": "CVE-2026-7", "ghsaId": %q}]}, "analysis": {%s}, "matrix": "%s:%s"}`, component, component, id, severity, id, analysis, component, id)
}

func breaks(policy, state, component, license, analysis string) string {
	return fmt.Sprintf(`{"uuid": "%s-%s", "type": "LICENSE", "component": {"name": %q, "version": "1.0", "resolvedLicense": {"licenseId": %q, "name": "A license"}}, "policyCondition": {"policy": {"name": %q, "violationState": %q}}, "analysis": {%s}}`, policy, component, component, license, policy, state, analysis)
}

func newTrack(t *testing.T) *track {
	day := time.Now().Add(-24 * time.Hour).Truncate(time.Second)
	g := &track{replace: map[string]string{}, asked: map[string]int{}, versions: map[string]*version{
		"c-140": {name: "payments-checkout", version: "1.4.0", classifier: "CONTAINER", uploaded: day, analyzed: day,
			findings:   []string{found("GHSA-1", "left", "HIGH", `"isSuppressed": false`), found("GHSA-2", "right", "CRITICAL", `"state": "NOT_AFFECTED", "isSuppressed": true, "detail": "Never called"`)},
			violations: []string{breaks("Known", "WARN", "odd", "", ""), breaks("No AGPL", "FAIL", "ghost", "AGPL-3.0-only", ""), breaks("No AGPL", "FAIL", "fine", "AGPL-3.0-only", `"analysisState": "APPROVED"`)}, outdated: 2},
		"c-150": {name: "payments-checkout", version: "1.5.0", classifier: "CONTAINER", latest: true, uploaded: day.Add(time.Hour), analyzed: day.Add(time.Hour)},
		"s-20":  {name: "payments-solo", version: "2.0", classifier: "APPLICATION", uploaded: day, analyzed: day, violations: []string{breaks("No AGPL", "FAIL", "ghost", "AGPL-3.0-only", "")}},
		"l-1":   {name: "payments-library", version: "1", uploaded: day, analyzed: day},
		"l-2":   {name: "payments-library", version: "2", uploaded: day.Add(time.Hour), analyzed: day.Add(time.Hour)},
		"l-3":   {name: "payments-library", version: "3", uploaded: day.Add(2 * time.Hour), analyzed: day, inactive: true},
		"e-1":   {name: "payments-empty", version: "1.0"},
		"o-1":   {name: "orders-api", version: "1.0", uploaded: day, analyzed: day},
	}}
	g.Server = httptest.NewServer(http.HandlerFunc(g.serve))
	t.Cleanup(g.Close)
	return g
}

func (v *version) json(id string) string {
	out := map[string]any{"uuid": id, "name": v.name, "version": v.version, "classifier": v.classifier, "active": !v.inactive, "isLatest": v.latest}
	if !v.uploaded.IsZero() {
		out["lastBomImport"] = v.uploaded.UnixMilli()
		out["metrics"] = map[string]int{"components": 3, "critical": 1, "high": 1}
	}
	if !v.analyzed.IsZero() {
		out["lastVulnerabilityAnalysis"] = v.analyzed.UnixMilli()
	}
	b, _ := json.Marshal(out)
	return string(b)
}

func (g *track) serve(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	q := r.URL.Query()
	p := strings.TrimPrefix(r.URL.Path, "/api/v1")
	g.asked[strings.TrimSpace(p+" "+q.Get("name"))]++
	say := func(code int, body string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		w.Write([]byte(body))
	}
	list := func(items []string, paged bool) {
		w.Header().Set("X-Total-Count", strconv.Itoa(len(items)))
		if paged {
			size, _ := strconv.Atoi(q.Get("pageSize"))
			page, _ := strconv.Atoi(q.Get("pageNumber"))
			items = items[min((page-1)*size, len(items)):min(page*size, len(items))]
		}
		say(200, "["+strings.Join(items, ",")+"]")
	}
	one := func(ok func(*version) bool) {
		for id, v := range g.versions {
			if ok(v) {
				say(200, v.json(id))
				return
			}
		}
		say(404, "The project could not be found.")
	}
	id := p[strings.LastIndex(p, "/")+1:]
	v := g.versions[id]
	switch {
	case g.down != 0:
		say(g.down, "")
	case r.Header.Get("X-Api-Key") != "track-key":
		say(401, "")
	case g.replace[p] != "":
		if b := g.replace[p]; strings.HasPrefix(b, "[") {
			var n []json.RawMessage
			json.Unmarshal([]byte(b), &n)
			w.Header().Set("X-Total-Count", strconv.Itoa(len(n)))
		}
		say(200, g.replace[p])
	case p == "/project":
		var items []string
		for id, v := range g.versions {
			if v.name == q.Get("name") {
				items = append(items, v.json(id))
			}
		}
		list(items, false)
	case p == "/project/lookup":
		one(func(v *version) bool { return v.name == q.Get("name") && v.version == q.Get("version") })
	case strings.HasPrefix(p, "/project/latest/"):
		one(func(v *version) bool { return v.name == id && v.latest })
	case v == nil:
		say(404, "The project could not be found.")
	case strings.HasPrefix(p, "/project/"):
		say(200, v.json(id))
	case strings.HasPrefix(p, "/finding/project/"):
		list(v.findings, g.paged)
	case strings.HasPrefix(p, "/violation/project/"):
		list(v.violations, true)
	case strings.HasPrefix(p, "/component/project/") && q.Get("onlyOutdated") == "true":
		w.Header().Set("X-Total-Count", strconv.Itoa(v.outdated))
		say(200, "[]")
	default:
		say(404, "")
	}
}

func (g *track) set(f func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	f()
}

func (g *track) count(what string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.asked[what]
}

// world is the plugin with a fake core, whose catalog has entities and whose
// deploy tool has deployments, and a fake Dependency-Track.
type world struct {
	s         *server
	track     *track
	dir       string
	mu        sync.Mutex
	later     time.Duration // how far the plugin's clock is ahead
	entities  map[string]string
	deployed  map[string]string // what the deploy tool says runs
	noTool    bool              // it is away
	published []string
}

func entity(kind, name, owner, spec string, relations ...string) string {
	if owner != "" {
		owner = `"owner": "group:default/` + owner + `"`
	}
	var rs []string
	for _, r := range relations {
		typ, ref, _ := strings.Cut(r, " ")
		rs = append(rs, fmt.Sprintf(`{"type": %q, "targetRef": %q}`, typ, ref))
	}
	return `{"apiVersion": "kigumi/v1", "kind": "` + kind + `", "metadata": {"name": "` + name + `", "namespace": "default"}, "spec": {` + owner + spec + `}, "relations": [` + strings.Join(rs, ",") + `]}`
}

func annotated(e, project string) string {
	return strings.Replace(e, `"namespace": "default"`, `"namespace": "default", "annotations": {"kigumi/project.dependencytrack": "`+project+`"}`, 1)
}

const (
	head  = `{"secretsDir": %q, "servers": [{"id": "main", "url": %q, "webhookSecret": "hook", "read": {"source": "token", "token": {"file": "token"}}}], `
	rules = `"projects": [{"match": {"kinds": ["component"]}, "project": "{spec.owner|name}-{name}", "limits": ["{spec.owner|name}-*"]%s}]`
)

func deployment(id, version, images string) string {
	return fmt.Sprintf(`{"id": %q, "version": %q, "images": [%s]}`, id, version, images)
}

func image(tag, digest string) string {
	return fmt.Sprintf(`{"image": "registry.example.com/shop/checkout:%s", "digest": %q}`, tag, digest)
}

func newWorld(t *testing.T) *world {
	t.Helper()
	wd := &world{s: newServer(defaultPluginName, testToken), track: newTrack(t), dir: t.TempDir(),
		deployed: map[string]string{prod: deployment("1", "1.4.0", image("1.4.0", digestA)), staging: deployment("2", "v1.5.0", image("v1.5.0", digestB)),
			"component:default/solo": deployment("3", "2.0", "")},
		entities: map[string]string{
			checkout:                      entity("Component", "checkout", "payments", "", "hasInstance "+prod, "hasInstance "+staging),
			prod:                          entity("Instance", "checkout-production", "payments", "", "instanceOf "+checkout, "inEnvironment environment:default/production"),
			staging:                       entity("Instance", "checkout-staging", "payments", "", "instanceOf "+checkout, "inEnvironment environment:default/staging"),
			"component:default/solo":      entity("Component", "solo", "payments", ""),
			"component:default/library":   entity("Component", "library", "payments", ""),
			"component:default/empty":     entity("Component", "empty", "payments", ""),
			"component:default/unknown":   entity("Component", "unknown", "payments", ""),
			"component:default/spoof":     annotated(entity("Component", "spoof", "payments", ""), "orders-api"),
			"component:default/star":      annotated(entity("Component", "star", "payments", ""), "payments-*"),
			"component:default/ownerless": entity("Component", "ownerless", "", ""),
			"api:default/checkout":        entity("API", "checkout", "payments", ""),
		}}
	os.WriteFile(filepath.Join(wd.dir, "token"), []byte("track-key\n"), 0o600)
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
	return wd
}

// start configures the plugin, with more in its rule.
func (wd *world) start(t *testing.T, more string) *world {
	t.Helper()
	wd.configure(t, wd.config(fmt.Sprintf(rules, more)))
	return wd
}

func (wd *world) config(rest string) string {
	return fmt.Sprintf(head, wd.dir, wd.track.URL) + rest + "}"
}

func (wd *world) configure(t *testing.T, cfg string) {
	t.Helper()
	if code, body := wd.call("PUT", "/_kigumi/config", "", cfg); code != http.StatusNoContent {
		t.Fatal(code, body)
	}
}

func (wd *world) set(f func()) {
	wd.mu.Lock()
	defer wd.mu.Unlock()
	f()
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
	missing := func(code, message string) {
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprintf(w, `{"error": {"code": %q, "message": %q}}`, code, message)
	}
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
		w.WriteHeader(http.StatusNoContent)
	case p == "/_kigumi/providers/deployment-source.v1":
		w.Write([]byte(`{"items": [{"name": "deployer", "title": "Deployer"}]}`))
	case strings.HasPrefix(p, "/_kigumi/cap/deployment-source.v1@deployer/deployments"):
		ref := r.URL.Query().Get("entity")
		if wd.noTool {
			w.WriteHeader(http.StatusServiceUnavailable)
			w.Write([]byte(`{"error": {"code": "unavailable", "message": "away"}}`))
			return
		}
		d := wd.deployed[ref]
		if d == "" {
			missing("not_found", "no deployments")
			return
		}
		d = strings.Replace(d, "{", `{"status": "succeeded", "startedAt": "2026-12-01T10:00:00Z", `, 1)
		fmt.Fprintf(w, `{"current": %s, "items": [%s]}`, d, d)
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
		if e == "" || who == "user:default/carol" || who == "user:default/dave" && ref == prod {
			missing("not_found", "no such entity")
			return
		}
		w.Write([]byte(e))
	default:
		missing("capability_not_found", "none")
	}
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal("never: " + what)
}

// projectAs is what who sees of the entity, once its project was read.
func (wd *world) projectAs(t *testing.T, who, ref string) (q projectJSON) {
	t.Helper()
	eventually(t, "the project of "+ref, func() bool {
		code, body := wd.call("GET", "/api/dependencytrack/project?entity="+ref, who, "")
		q = projectJSON{}
		if err := json.Unmarshal([]byte(body), &q); code != 200 || err != nil {
			t.Fatal(ref, code, body)
		}
		return q.State != statePending
	})
	return q
}

func (wd *world) project(t *testing.T, ref string) projectJSON {
	t.Helper()
	return wd.projectAs(t, alice, ref)
}

// problems is what the plugin tells of entities or images.
func (wd *world) problems(t *testing.T, what string, refs ...string) (a findings.Answer) {
	t.Helper()
	b, _ := json.Marshal(map[string][]string{what: refs})
	eventually(t, "the problems of "+strings.Join(refs, " "), func() bool {
		code, body := wd.call("POST", "/_kigumi/cap/security-source.v1/findings/query", alice, string(b))
		a = findings.Answer{}
		if err := json.Unmarshal([]byte(body), &a); code != 200 || err != nil {
			t.Fatal(refs, code, body)
		}
		return !slices.ContainsFunc(a.Failures, func(f findings.Failure) bool { return f.Reason == findings.Pending })
	})
	return a
}

// facts are the entity's, by name. A time is there as text.
func (wd *world) facts(t *testing.T, ref string) map[string]any {
	t.Helper()
	code, body := wd.call("POST", "/_kigumi/cap/fact-source.v1/facts/query", "", `{"entities": ["`+ref+`"], "facts": ["licenses.violations", "licenses.warnings", "licenses.checkedAt"]}`)
	var a struct {
		Items []struct {
			Facts []struct {
				Name  string
				Value any
			}
		}
		Failures []any
	}
	if err := json.Unmarshal([]byte(body), &a); code != 200 || err != nil {
		t.Fatal(ref, code, body)
	}
	if len(a.Failures) > 0 {
		return map[string]any{"failed": true}
	}
	out := map[string]any{}
	for _, i := range a.Items {
		for _, f := range i.Facts {
			out[f.Name] = f.Value
		}
	}
	return out
}

func names(vs []versionJSON) string {
	var out []string
	for _, v := range vs {
		s := v.Version + " " + v.Because
		for _, r := range v.RunsIn {
			s += " " + strings.TrimPrefix(r.Environment, "environment:default/")
		}
		if !v.Found {
			s += " missing"
		}
		out = append(out, s)
	}
	return strings.Join(out, ", ")
}

// Each version that runs is shown, and where.
func TestVersions(t *testing.T) {
	wd := newWorld(t).start(t, "")
	for ref, want := range map[string]string{
		checkout:                    "1.4.0 deployed production, 1.5.0 deployed staging",
		prod:                        "1.4.0 deployed",
		staging:                     "1.5.0 deployed",
		"component:default/solo":    "2.0 deployed",
		"component:default/library": "2 latest", // 3 is no longer active
		"component:default/empty":   "",
	} {
		q := wd.project(t, ref)
		if got := names(q.Versions); got != want {
			t.Errorf("%s: %s %s, want %s", ref, got, q.Message, want)
		}
	}
	v := wd.project(t, prod).Versions[0]
	if *v.Total != (levelsJSON{Violations: 1, Warnings: 1}) || len(v.Violations) != 2 || v.Components != 3 || v.Outdated != 2 || v.Vulnerabilities == nil || v.Vulnerabilities.High != 1 {
		t.Errorf("%+v", v)
	}
	if x := v.Violations[0]; x != (violation{Type: "license", Policy: "No AGPL", Level: "violation", Component: "ghost", Version: "1.0", License: "AGPL-3.0-only"}) {
		t.Errorf("the worst isn't first: %+v", x)
	}
	if v.URL != wd.track.URL+"/projects/c-140/policyViolations" {
		t.Error(v.URL)
	}
	// That it runs somewhere is no secret, but where is.
	if got := names(wd.projectAs(t, "user:default/dave", checkout).Versions); got != "1.4.0 deployed, 1.5.0 deployed staging" {
		t.Error(got)
	}
	for ref, want := range map[string]string{
		"component:default/empty":     stateNoProject + " Its project in Dependency-Track has no SBOM yet. Upload one in the build.",
		"component:default/unknown":   stateNoProject + " Dependency-Track has no project payments-unknown that this entity can show.",
		"component:default/spoof":     stateNoProject + " Dependency-Track has no project orders-api that this entity can show.",
		"component:default/star":      stateNoProject + " This is no project name. Copy it from the project's page in Dependency-Track.",
		"component:default/ownerless": stateNoProject + " A field that names its project is empty: spec.owner, name.",
		"api:default/checkout":        stateNoProject + " It has no project in Dependency-Track.",
	} {
		if q := wd.project(t, ref); q.State+" "+q.Message != want {
			t.Errorf("%s: %s %s, want %s", ref, q.State, q.Message, want)
		}
	}
	if n := wd.track.count("/project orders-api"); n != 0 {
		t.Errorf("another team's project was asked for %d times", n)
	}
}

// A new deployment shows its own version's results, and one that isn't in
// Dependency-Track never shows those of another.
func TestDeployed(t *testing.T) {
	wd := newWorld(t).start(t, "")
	wd.project(t, checkout)
	wd.set(func() { wd.deployed[prod] = deployment("9", "1.9.0", image("1.9.0", digestB)) })
	eventually(t, "the new version", func() bool {
		wd.reread(t)
		return names(wd.project(t, prod).Versions) == "1.9.0 deployed missing"
	})
	a := wd.problems(t, "entities", prod)
	if len(a.Items) != 0 || len(a.Failures) != 1 || a.Failures[0].Reason != findings.NotScanned || !strings.Contains(a.Failures[0].Message, "no version 1.9.0 of payments-checkout") {
		t.Errorf("%+v", a)
	}
	if f := wd.facts(t, checkout); f["licenses.violations"] != nil {
		t.Errorf("half of it is known: %v", f)
	}
	// The deploy tool is away: what ran counts.
	wd.set(func() { wd.noTool = true })
	wd.reread(t)
	if got := names(wd.project(t, staging).Versions); got != "1.5.0 deployed" {
		t.Error(got)
	}
	// It is asked again soon.
	wd.set(func() {
		wd.noTool = false
		wd.deployed[prod] = deployment("10", "1.5.0", "")
	})
	eventually(t, "what runs now", func() bool { return names(wd.project(t, prod).Versions) == "1.5.0 deployed" })
}

// reread has every project read again, as a webhook does.
func (wd *world) reread(t *testing.T) {
	t.Helper()
	wd.rereadOne(t, "payments-checkout")
}

func (wd *world) rereadOne(t *testing.T, project string) {
	t.Helper()
	held := func() (p *snapshot) {
		wd.s.projects.Each(func(_, name string, d *snapshot) {
			if name == project {
				p = d
			}
		})
		return p
	}
	n, was := wd.track.count("/project "+project), held()
	code, body := wd.call("POST", "/_kigumi/cap/security-source.v1/tools/main/hooks", "", `{"notification": {"group": "BOM_PROCESSED", "subject": {"project": {"name": "`+project+`"}}}}`, "X-Webhook-Token", "test-hook-secret-0002")
	if code/100 != 2 {
		t.Fatal(code, body)
	}
	eventually(t, "another read", func() bool {
		wd.track.mu.Lock()
		down := wd.track.down != 0
		wd.track.mu.Unlock()
		return wd.track.count("/project "+project) > n && (down || held() != was)
	})
}

// While the deploy tool is away from the start, nothing is guessed.
func TestToolAway(t *testing.T) {
	wd := newWorld(t)
	wd.noTool = true
	wd.start(t, "")
	if q := wd.project(t, prod); q.State != stateUnavailable {
		t.Errorf("%+v", q)
	}
	if a := wd.problems(t, "entities", prod); len(a.Failures) != 1 || a.Failures[0].Reason != findings.Unavailable {
		t.Errorf("%+v", a)
	}
	if f := wd.facts(t, checkout); f["failed"] != true {
		t.Errorf("%v", f)
	}
	wd.set(func() { wd.noTool = false })
	eventually(t, "what runs", func() bool { return names(wd.project(t, prod).Versions) == "1.4.0 deployed" })
}

// A company can keep one version only, whatever runs.
func TestConfiguredVersion(t *testing.T) {
	wd := newWorld(t).start(t, `, "version": "1.5.0"`)
	for _, ref := range []string{checkout, prod} {
		if got := names(wd.project(t, ref).Versions); got != "1.5.0 configured" {
			t.Errorf("%s: %s", ref, got)
		}
	}
}

func TestFindings(t *testing.T) {
	for _, paged := range []bool{false, true} {
		wd := newWorld(t)
		wd.track.paged = paged
		wd.start(t, "")
		go wd.s.projects.Run(t.Context())
		a := wd.problems(t, "entities", checkout, prod, staging, "component:default/solo", "component:default/empty", "api:default/checkout")
		got := map[string]findings.Item{}
		for _, i := range a.Items {
			got[i.Entity] = i
		}
		if len(got) != 3 || len(a.Failures) != 1 || a.Failures[0].Entity != "component:default/empty" || a.Failures[0].Reason != findings.NotScanned {
			t.Fatalf("its instances answer for checkout, and nothing for an API: %+v", a)
		}
		i := got[prod]
		if len(i.Scans) != 1 || i.Scans[0].Version != "1.4.0" || i.Scans[0].Tool != "Dependency-Track" || len(i.Findings) != 2 || i.Truncated {
			t.Fatalf("%+v", i)
		}
		at := slices.IndexFunc(i.Findings, func(f findings.Finding) bool { return f.Package.Name == "right" })
		if f := i.Findings[1-at]; f.ID != "CVE-2026-7" || !slices.Contains(f.Aliases, "GHSA-1") || f.Severity != findings.High || f.Decision != nil {
			t.Errorf("%+v", f)
		}
		if f := i.Findings[at]; f.Decision == nil || f.Decision.State != findings.NotAffected || f.Decision.Reason != "Never called" {
			t.Errorf("%+v", f)
		}
		if s := got[staging]; len(s.Scans) != 1 || len(s.Findings) != 0 {
			t.Errorf("%+v", s)
		}
		// The image of a container's SBOM has the same, and one that nobody
		// runs isn't known.
		pinned := "registry.example.com/shop/checkout@"
		a = wd.problems(t, "images", pinned+digestA, pinned+digestB, pinned+"sha256:"+strings.Repeat("c", 64))
		if len(a.Items) != 2 || len(a.Failures) != 0 {
			t.Errorf("%+v", a)
		}
		// How many there are doesn't depend on who asked before.
		if v := wd.project(t, prod).Versions[0]; v.Vulnerabilities == nil {
			t.Errorf("%+v", v.Vulnerabilities)
		}
	}
}

// A list over several pages is read whole, whichever way it is answered.
func TestPages(t *testing.T) {
	for _, paged := range []bool{false, true} {
		wd := newWorld(t)
		wd.track.paged = paged
		v := wd.track.versions["c-140"]
		v.findings, v.violations = nil, nil
		for i := range 1203 {
			v.findings = append(v.findings, found(fmt.Sprint("GHSA-", i), fmt.Sprint("c", i), "LOW", ""))
			v.violations = append(v.violations, breaks("No AGPL", "FAIL", fmt.Sprint("c", i), "AGPL-3.0-only", ""))
		}
		wd.start(t, "")
		if a := wd.problems(t, "entities", prod); len(a.Items) != 1 || len(a.Items[0].Findings) != 1203 || a.Items[0].Truncated {
			t.Errorf("paged %v: %d items", paged, len(a.Items))
		}
		if q := wd.project(t, prod).Versions[0]; q.Total.Violations != 1203 || len(q.Violations) != maxViolations {
			t.Errorf("paged %v: %+v of them, %d shown", paged, q.Total, len(q.Violations))
		}
	}
}

func TestFacts(t *testing.T) {
	wd := newWorld(t).start(t, "")
	if code, body := wd.call("GET", "/_kigumi/cap/fact-source.v1/facts", "", ""); code != 200 || strings.Count(body, `"licenses.`) != 3 {
		t.Error(code, body)
	}
	wd.project(t, checkout)
	wd.project(t, "component:default/empty")
	if f := wd.facts(t, checkout); f["licenses.violations"] != 1.0 || f["licenses.warnings"] != 1.0 || f["licenses.checkedAt"] == nil {
		t.Errorf("%v", f)
	}
	if f := wd.facts(t, "component:default/empty"); len(f) != 3 || f["licenses.violations"] != nil {
		t.Errorf("no SBOM, no number: %v", f)
	}
	if f := wd.facts(t, "component:default/unknown"); len(f) != 0 {
		t.Errorf("%v", f)
	}
}

// An SBOM that was just uploaded is waited for, and one that never was
// analyzed isn't clean.
func TestAnalyzing(t *testing.T) {
	wd := newWorld(t)
	v := wd.track.versions["c-140"]
	v.uploaded, v.analyzed = time.Now(), time.Time{}
	wd.start(t, "")
	if q := wd.project(t, prod).Versions[0]; !q.Analyzing {
		t.Errorf("%+v", q)
	}
	code, body := wd.call("POST", "/_kigumi/cap/security-source.v1/findings/query", alice, `{"entities": ["`+prod+`"]}`)
	if code != 200 || !strings.Contains(body, `"pending"`) {
		t.Error(code, body)
	}
	wd.track.set(func() { v.analyzed = time.Now().Add(time.Second) })
	if a := wd.problems(t, "entities", prod); len(a.Items) != 1 {
		t.Errorf("it is read again soon: %+v", a)
	}
	wd.track.set(func() { v.uploaded, v.analyzed = time.Now().Add(-2*analyzing), time.Time{} })
	wd.reread(t)
	eventually(t, "that it wasn't analyzed", func() bool {
		a := wd.problems(t, "entities", prod)
		return len(a.Failures) == 1 && a.Failures[0].Reason == findings.NotScanned
	})
}

// What the real servers answered is read, and their webhooks are taken.
func TestRecorded(t *testing.T) {
	for _, v := range []string{"v4", "v5"} {
		t.Run(v, func(t *testing.T) {
			file := func(name string) string {
				b, err := os.ReadFile("testdata/" + v + "/" + name + ".json")
				if err != nil {
					t.Fatal(err)
				}
				return string(b)
			}
			var p project
			if err := json.Unmarshal([]byte(file("project")), &p); err != nil {
				t.Fatal(err)
			}
			wd := newWorld(t)
			wd.track.replace = map[string]string{"/project": "[" + file("project") + "]", "/project/lookup": file("project"),
				"/finding/project/" + p.UUID: file("findings"), "/violation/project/" + p.UUID: file("violations"), "/component/project/" + p.UUID: file("outdated")}
			wd.entities["component:default/receipts"] = entity("Component", "receipts", "dev", "")
			wd.deployed["component:default/receipts"] = deployment("7", "v1.4.0", "")
			wd.start(t, "")
			q := wd.project(t, "component:default/receipts")
			if len(q.Versions) != 1 || *q.Versions[0].Total != (levelsJSON{Violations: 1, Warnings: 1}) || q.Versions[0].Components != 3 || q.Versions[0].UploadedAt == nil || q.Versions[0].AnalyzedAt == nil {
				t.Fatalf("%+v", q)
			}
			if x := q.Versions[0].Violations[0]; x != (violation{Type: "license", Policy: "No AGPL", Level: "violation", Component: "ghost", Version: "1.0", License: "AGPL-3.0-only"}) {
				t.Errorf("%+v", x)
			}
			a := wd.problems(t, "entities", "component:default/receipts")
			if len(a.Items) != 1 || len(a.Items[0].Findings) != 3 {
				t.Fatalf("%+v", a)
			}
			for _, f := range a.Items[0].Findings {
				switch f.ID {
				case "INT-2":
					if f.Decision == nil || f.Decision.State != findings.NotAffected || f.Severity != findings.Critical {
						t.Errorf("%+v", f)
					}
				case "INT-3":
					if len(f.Scores) != 2 || f.Scores[0].Method != "CVSSv31" || f.Scores[0].Score != 9.8 || f.Scores[1].Vector != "AV:N/AC:L/Au:N/C:P/I:P/A:P" {
						t.Errorf("%+v", f.Scores)
					}
				}
			}
			for _, h := range []string{"bom", "violation", "audit"} {
				if name, err := hook.Project([]byte(file("webhook-" + h))); name != "dev-receipts" || err != nil {
					t.Errorf("%s is about %q, %v", h, name, err)
				}
			}
		})
	}
}

func TestHook(t *testing.T) {
	for body, want := range map[string]error{
		`{"notification": {"group": "GROUP_PROJECT_CREATED"}}`:               toolprojects.ErrIgnore,
		`{"notification": {"group": "DATASOURCE_MIRRORING", "subject": {}}}`: toolprojects.ErrIgnore,
	} {
		if _, err := hook.Project([]byte(body)); err != want {
			t.Errorf("%s: %v", body, err)
		}
	}
	for _, body := range []string{`{}`, `[]`, `x`} {
		if _, err := hook.Project([]byte(body)); err == nil || err == toolprojects.ErrIgnore {
			t.Errorf("%s: %v", body, err)
		}
	}
}

// While it is away, the last answer stays for a day.
func TestAway(t *testing.T) {
	wd := newWorld(t).start(t, "")
	wd.project(t, prod)
	wd.track.set(func() { wd.track.down = 503 })
	wd.reread(t)
	if q := wd.project(t, prod); q.State != stateKnown {
		t.Errorf("%+v", q)
	}
	wd.set(func() { wd.later = staleAfter + time.Hour })
	if q := wd.project(t, prod); q.State != stateUnavailable {
		t.Errorf("%+v", q)
	}
	if a := wd.problems(t, "entities", prod); len(a.Failures) != 1 || a.Failures[0].Reason != findings.Unavailable {
		t.Errorf("%+v", a)
	}
	if f := wd.facts(t, prod); f["failed"] != true {
		t.Errorf("%v", f)
	}
}

// Who can't see it gets no answer that tells.
func TestWhoSees(t *testing.T) {
	wd := newWorld(t).start(t, "")
	wd.project(t, checkout)
	path := "/api/dependencytrack/project?entity=" + checkout
	for who, want := range map[string]int{"": 401, "user:default/bob": 403, "user:default/carol": 404, alice: 200} {
		if code, body := wd.call("GET", path, who, ""); code != want {
			t.Errorf("%q: %d %s", who, code, body)
		}
	}
	if code, _ := wd.call("GET", "/api/dependencytrack/project?entity=x", alice, ""); code != 400 {
		t.Error(code)
	}
	for who, want := range map[string]string{alice: "true", "user:default/bob": "false"} {
		_, body := wd.call("GET", "/_kigumi/cap/catalog-entity-ui.v1/presence?entity="+checkout, who, "")
		if !strings.Contains(body, `"present":`+want) {
			t.Errorf("%s: %s", who, body)
		}
	}
}

func TestConfig(t *testing.T) {
	wd := newWorld(t)
	rule := fmt.Sprintf(rules, "")
	for cfg, want := range map[string]string{
		`{}`:                  "secretsDir is required",
		`{"secretsDir": "x"}`: "servers: 1 to 20 are required",
		wd.config(fmt.Sprintf(rules, `, "version": "{"`)):                                    "projects[0].version",
		wd.config(rule + `, "policies": {"enabled": false}, "findings": {"enabled": false}`): "both off",
		wd.config(rule + `, "quality": {}`):                                                  `unknown field "quality"`,
	} {
		code, body := wd.call("PUT", "/_kigumi/config", "", cfg)
		var e struct{ Error struct{ Message string } }
		json.Unmarshal([]byte(body), &e)
		if code != 400 || !strings.Contains(e.Error.Message, want) {
			t.Errorf("%s\n%d %s, want %s", cfg, code, e.Error.Message, want)
		}
	}
	wd.configure(t, wd.config(rule+`, "policies": {"enabled": false}`))
	if _, body := wd.call("GET", "/_kigumi/cap/catalog-entity-ui.v1/extensions", alice, ""); strings.Contains(body, "tab") {
		t.Error(body)
	}
}

func TestHealth(t *testing.T) {
	wd := newWorld(t)
	_, body := wd.call("GET", "/_kigumi/health", "", "")
	if !strings.Contains(body, health.Configured) {
		t.Error(body)
	}
	wd.start(t, "")
	wd.track.set(func() { wd.track.down = 401 })
	go wd.s.projects.Run(t.Context())
	wd.call("GET", "/api/dependencytrack/project?entity="+checkout, alice, "")
	eventually(t, "a condition", func() bool {
		code, body := wd.call("GET", "/_kigumi/health", "", "")
		return code == 200 && strings.Contains(body, `"DependencyTrackReachable","status":"False"`)
	})
}
