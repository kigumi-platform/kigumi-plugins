package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/facts"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/findings"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/running"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/scanfile"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store/storetest"
	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
	"kigumi.sadman.xyz/kigumi/spec/plugintest"
)

const testToken = "test-token"

var contracts = plugintest.New(testToken).Provides(validatorCapability, facts.Capability, uiCapability, badgeCapability, calendarCapability).Config("README.md")

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	os.Exit(contracts.Main(m))
}

func digest(c string) string { return "sha256:" + strings.Repeat(c, 64) }

func thing(kind, name string, spec map[string]any, relations ...string) map[string]any {
	rels := []any{}
	for _, r := range relations {
		t, to, _ := strings.Cut(r, " ")
		rels = append(rels, map[string]any{"type": t, "targetRef": to})
	}
	return map[string]any{"apiVersion": "kigumi/v1", "kind": kind, "metadata": map[string]any{"name": name, "namespace": "default"}, "spec": spec, "relations": rels}
}

const (
	web, prod, dev = "component:default/web", "instance:default/web-prod", "instance:default/web-dev"
	code           = "repository:default/shop"
	imageName      = "ghcr.io/acme/web"
)

// shop is a service with an instance in production and one in development,
// and its code in a folder of a shared Repository.
func shop() []map[string]any {
	return []map[string]any{
		thing("Component", "web", map[string]any{"type": "service", "repositories": []any{map[string]any{"repository": "shop", "path": "services/web"}}}, "usesRepository repository:default/shop"),
		thing("Instance", "web-prod", map[string]any{}, "instanceOf component:default/web", "inEnvironment environment:default/prod"),
		thing("Instance", "web-dev", map[string]any{}, "instanceOf component:default/web", "inEnvironment environment:default/dev"),
		thing("Environment", "prod", map[string]any{"tier": "production"}),
		thing("Environment", "dev", map[string]any{"tier": "development"}),
		thing("Repository", "shop", map[string]any{"type": "git", "url": "https://git.example.com/acme/shop"}),
	}
}

// testWorld is a fake core with a deploy tool, a registry and two scanners.
type testWorld struct {
	t        *testing.T
	s        *server
	e        *engine
	url      string
	mu       sync.Mutex
	now      time.Time
	entities []map[string]any
	partly   bool                      // the catalog hasn't listed everything
	live     map[string]map[string]any // current, by entity
	down     map[string]bool           // capabilities, and sources by name
	checks   atomic.Int64              // how many permissions were asked about
	sources  []string
	found    map[string]map[string]findings.Item // by source, then image or entity
	reasons  map[string]findings.Reason          // by source and subject
	related  map[string]any                      // by digest
	asked    map[string]int
	hidden   map[string]bool                       // what people can't read
	make     func(of string) (findings.Item, bool) // for what isn't in found
	owners   map[string]string                     // in the outline, when it isn't team-web
	sent     []map[string]any                      // to notify.v1
}

func newTestWorld(t *testing.T, db *store.DB, entities ...map[string]any) *testWorld {
	w := &testWorld{t: t, now: time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC), entities: entities, live: map[string]map[string]any{}, down: map[string]bool{},
		sources: []string{"scans"}, found: map[string]map[string]findings.Item{}, reasons: map[string]findings.Reason{}, related: map[string]any{}, asked: map[string]int{}}
	srv := httptest.NewServer(contracts.Core(w))
	t.Cleanup(srv.Close)
	w.url = srv.URL
	w.s = w.replica(db)
	w.e = w.s.newEngine()
	w.s.pending.Miss()
	return w
}

func (w *testWorld) replica(db *store.DB) *server {
	w.t.Helper()
	s := newServer(testToken, db)
	s.now = func() time.Time { return w.now }
	s.setCore(w.url)
	if err := s.applyConfig([]byte(`{"kev": {"source": "off"}, "epss": {"source": "off"}}`)); err != nil {
		w.t.Fatal(err)
	}
	return s
}

func (w *testWorld) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	w.mu.Lock()
	defer w.mu.Unlock()
	path := strings.TrimPrefix(r.URL.Path, "/_kigumi/")
	body, _ := io.ReadAll(r.Body)
	var in struct{ Images, Entities []string }
	json.Unmarshal(body, &in)
	capability, rest, _ := strings.Cut(strings.TrimPrefix(path, "cap/"), "/")
	capability, provider, _ := strings.Cut(capability, "@")
	if w.down[capability] || w.down[provider] {
		writeError(rw, 503, "unavailable", "down")
		return
	}
	names := func(ns ...string) {
		items := []any{}
		for _, n := range ns {
			items = append(items, map[string]any{"name": n, "title": strings.ToUpper(n[:1]) + n[1:], "status": "ready"})
		}
		writeJSON(rw, 200, map[string]any{"items": items})
	}
	w.asked[path]++
	switch {
	case path == "providers/"+running.Deployments:
		names("deployer")
	case path == "providers/"+findings.Capability:
		names(w.sources...)
	case capability == "catalog.v1" && rest == "outline":
		items := []any{
			map[string]any{"ref": "group:default/shop", "title": "Shop", "ancestors": []string{}},
			map[string]any{"ref": "group:default/team-web", "title": "Web", "ancestors": []string{"group:default/shop"}},
			map[string]any{"ref": "group:default/team-api", "title": "API", "ancestors": []string{"group:default/shop"}}}
		if slices.Contains(r.URL.Query()["kind"], "component") { // a page asks
			for _, e := range w.entities {
				if ref := refOf(e); !w.hidden[ref] {
					owner := "group:default/team-web"
					if o, ok := w.owners[ref]; ok {
						owner = o
					}
					items = append(items, map[string]any{"ref": ref, "title": "", "owner": owner, "ancestors": []string{"system:default/shop"}})
				}
			}
		}
		writeJSON(rw, 200, map[string]any{"complete": !w.partly, "items": items})
	case capability == notifyCapability:
		var n map[string]any
		json.Unmarshal(body, &n)
		w.sent = append(w.sent, n)
		writeJSON(rw, 202, map[string]any{"recipients": 1})
	case path == "plugins":
		writeJSON(rw, 200, []any{map[string]any{"name": "security", "mount": "/safe"}})
	case capability == "catalog.v1" && rest == "entities/query": // by kinds alone
		var q struct {
			Selector struct{ Kinds []string }
		}
		json.Unmarshal(body, &q)
		items := []any{}
		for _, e := range w.entities {
			if r.Header.Get("X-Kigumi-Identity") != "" && w.hidden[refOf(e)] {
				continue
			}
			if slices.Contains(q.Selector.Kinds, catalogspec.KindRefOf(e["apiVersion"].(string), e["kind"].(string))) {
				items = append(items, e)
			}
		}
		writeJSON(rw, 200, map[string]any{"items": items, "total": len(items), "complete": !w.partly})
	case capability == "permission.v1": // alice may see everything
		var q struct{ Checks []any }
		json.Unmarshal(body, &q)
		results := []any{}
		w.checks.Add(int64(len(q.Checks)))
		for range q.Checks {
			results = append(results, map[string]any{"allow": r.Header.Get("X-Kigumi-Identity") == "alice"})
		}
		writeJSON(rw, 200, map[string]any{"results": results})
	case capability == "catalog.v1" && rest == "entities":
		items := []any{}
		for _, e := range w.entities {
			if catalogspec.KindRefOf(e["apiVersion"].(string), e["kind"].(string)) == r.URL.Query().Get("kind") {
				items = append(items, e)
			}
		}
		writeJSON(rw, 200, map[string]any{"items": items, "total": len(items), "complete": !w.partly})
	case capability == "catalog.v1":
		for _, e := range w.entities {
			if r.Header.Get("X-Kigumi-Identity") != "" && w.hidden[refOf(e)] {
				continue
			}
			if rest == "entities/"+strings.ToLower(e["kind"].(string))+"/default/"+e["metadata"].(map[string]any)["name"].(string) {
				writeJSON(rw, 200, e)
				return
			}
		}
		writeError(rw, 404, "not_found", "no such entity")
	case capability == running.Deployments:
		out := map[string]any{"source": map[string]any{"title": "Deployer"}, "items": []any{}}
		if c := w.live[r.URL.Query().Get("entity")]; c != nil {
			out["current"] = c
		}
		writeJSON(rw, 200, out)
	case rest == "images/relate":
		items := []any{}
		for _, i := range in.Images {
			_, d, _ := strings.Cut(i, "@")
			if rel, ok := w.related[d].(map[string]any); ok {
				items = append(items, map[string]any{"image": i, "index": rel["index"], "platforms": rel["platforms"]})
			}
		}
		writeJSON(rw, 200, map[string]any{"items": items})
	case capability == findings.Capability:
		a := findings.Answer{Items: []findings.Item{}}
		for _, n := range slices.Concat(in.Images, in.Entities) {
			w.asked[provider+" "+n]++
			f := findings.Failure{Reason: w.reasons[provider+" "+n]}
			it, ok := w.found[provider][n]
			if !ok && w.make != nil {
				it, ok = w.make(n)
			}
			it.Image, it.Entity = "", ""
			if strings.Contains(n, "@") {
				f.Image, it.Image = n, n
			} else {
				f.Entity, it.Entity = n, n
			}
			if f.Reason != "" {
				f.Message = findings.Reasons[f.Reason]
				a.Failures = append(a.Failures, f)
			} else if ok {
				it.Tidy()
				a.Items = append(a.Items, it)
			}
		}
		writeJSON(rw, 200, a)
	default:
		writeError(rw, 404, "capability_not_found", "no plugin provides it")
	}
}

func refOf(e map[string]any) string {
	return strings.ToLower(e["kind"].(string)) + ":default/" + e["metadata"].(map[string]any)["name"].(string)
}

// step works until nothing is due.
func (w *testWorld) step() {
	w.t.Helper()
	w.s.takeLists(context.Background())
	for range 200 {
		if err := w.e.work(context.Background()); err != nil {
			w.t.Fatal(err)
		}
		if !w.e.more {
			return
		}
	}
	w.t.Fatal("never done")
}

func (w *testWorld) later(d time.Duration) { w.now = w.now.Add(d) }

func (w *testWorld) deploy(ref, tag, digest string) {
	c := map[string]any{"id": ref + tag, "version": tag, "status": "succeeded", "startedAt": "2026-12-01T00:00:00Z",
		"images": []any{map[string]any{"image": imageName + ":" + tag, "digest": digest}}}
	w.live[ref] = c
	w.s.pending.Run(ref)
}

// scan is what a source has of a subject, as if it was scanned now.
func (w *testWorld) scan(source, of string, kinds []findings.Kind, fs ...findings.Finding) {
	for i := range fs {
		fs[i].Scan = "s"
	}
	if w.found[source] == nil {
		w.found[source] = map[string]findings.Item{}
	}
	w.found[source][of] = findings.Item{Scans: []findings.Scan{{ID: "s", Tool: source, Kinds: kinds, ObservedAt: w.now}}, Findings: fs}
	w.s.pending.Image(of)
}

func (w *testWorld) standing(ref string) *standing {
	w.t.Helper()
	have, err := w.s.snapshot(context.Background())
	if err != nil {
		w.t.Fatal(err)
	}
	if have.entities[ref] == nil || have.entities[ref].standing == nil {
		w.t.Fatalf("nobody worked out how %s stands", ref)
	}
	return have.entities[ref].standing
}

func call(h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testToken)
	rec := httptest.NewRecorder()
	contracts.Handler(h).ServeHTTP(rec, req)
	return rec
}

// facts are ref's, as scorecards gets them.
func (w *testWorld) facts(s *server, ref string) map[string]any {
	w.t.Helper()
	var names []string
	for _, f := range offeredFacts() {
		names = append(names, f.Name)
	}
	b, _ := json.Marshal(map[string]any{"entities": []string{ref}, "facts": names})
	rec := call(s, "POST", "/_kigumi/cap/fact-source.v1/facts/query", string(b))
	var a facts.Answer
	if err := json.Unmarshal(rec.Body.Bytes(), &a); err != nil || rec.Code != 200 {
		w.t.Fatalf("facts: %d %s", rec.Code, rec.Body)
	}
	out := map[string]any{}
	for _, i := range a.Items {
		for _, f := range i.Facts {
			out[strings.TrimPrefix(f.Name, factPrefix)] = f.Value
		}
	}
	return out
}

var vulnerabilities = []findings.Kind{findings.Vulnerability}

func vuln(id string, sev findings.Severity, pkg string) findings.Finding {
	name, version, _ := strings.Cut(pkg, "@")
	return findings.Finding{Kind: findings.Vulnerability, ID: id, Title: id, Description: "About " + id, Severity: sev, Package: &findings.Package{Name: name, Version: version, Purl: "pkg:npm/" + pkg}}
}

func onEach(t *testing.T, f func(t *testing.T, env *storetest.Env)) { storetest.Run(t, migrations, f) }

// recordedScan is what a real scanner found in node:20-bookworm-slim.
func recordedScan(t *testing.T, file string) []findings.Finding {
	t.Helper()
	b, err := os.ReadFile("../sdk/go/scanfile/testdata/" + file + ".cdx.json.gz")
	if err != nil {
		t.Fatal(err)
	}
	f, err := scanfile.Read(b)
	if err != nil {
		t.Fatal(err)
	}
	return f.Scans[0].Findings
}

// TestRealImage: of the several hundred problems that Trivy and Grype found
// in a common image, one has to be fixed now, and only Grype found it.
func TestRealImage(t *testing.T) {
	onEach(t, func(t *testing.T, env *storetest.Env) {
		w := newTestWorld(t, env.Open(t), shop()...)
		w.sources = []string{"grype", "trivy"}
		l := &lists{}
		for name, raw := range map[string]string{listKEV: someKEV, listEPSS: someEPSS} {
			body, _, err := takeList(name, strings.NewReader(raw))
			if err != nil {
				t.Fatal(err)
			}
			if l, err = l.with(name, body); err != nil {
				t.Fatal(err)
			}
		}
		w.s.lists.Store(l)
		w.s.usedLists[listKEV], w.s.usedLists[listEPSS] = -1, -1 // as if they were read
		w.deploy(prod, "1.0", digest("a"))
		image := imageName + "@" + digest("a")
		trivy, grype := recordedScan(t, "trivy"), recordedScan(t, "grype")
		w.scan("trivy", image, vulnerabilities, trivy...)
		w.step()
		if st := w.standing(web); st.FixNow != 0 || !st.Scanned {
			t.Errorf("by Trivy alone: %+v", st)
		}
		w.scan("grype", image, vulnerabilities, grype...)
		w.step()
		st := w.standing(web)
		total := st.FixNow + st.FixSoon + st.Plan + st.Later
		if st.FixNow != 1 || st.Plan == 0 {
			t.Errorf("by both: %+v", st)
		}
		if total >= len(trivy)+len(grype) || total < max(len(trivy), len(grype)) {
			t.Errorf("%d and %d are joined to %d", len(trivy), len(grype), total)
		}
		t.Logf("%d and %d are %d: %+v", len(trivy), len(grype), total, st.counts)
		have, _ := w.s.snapshot(t.Context())
		ps, err := w.s.problems(t.Context(), have.subjects[image])
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range ps {
			if _, attacked := l.attack(append(p.Aliases, p.ID)...); attacked && (p.ID != "CVE-2026-111497" || len(p.By) != 1 || p.By[0].Source != "grype") {
				t.Errorf("%s is attacked, found by %+v", p.ID, p.By)
			}
		}
	})
}

// TestStands: what counts where, and once.
func TestStands(t *testing.T) {
	onEach(t, func(t *testing.T, env *storetest.Env) {
		db := env.Open(t)
		w := newTestWorld(t, db, shop()...)
		old, newer := digest("a"), digest("b")
		w.deploy(prod, "1.0", old)
		w.deploy(dev, "1.1", newer)
		w.scan("scans", imageName+"@"+old, vulnerabilities, vuln("CVE-2026-1000", findings.Critical, "a@1"), vuln("CVE-2026-1001", findings.High, "b@1"))
		w.scan("scans", imageName+"@"+newer, vulnerabilities, vuln("CVE-2026-1000", findings.Critical, "a@2"), vuln("CVE-2026-1002", findings.Low, "c@1"))
		w.scan("scans", code, []findings.Kind{findings.Secret},
			findings.Finding{Kind: findings.Secret, ID: "aws-key", Title: "AWS key", Severity: findings.High, Location: &findings.Location{Path: "services/web/.env", Line: 1}},
			findings.Finding{Kind: findings.Secret, ID: "aws-key", Title: "AWS key", Severity: findings.High, Location: &findings.Location{Path: "tools/x.sh", Line: 1}})
		w.step()
		for ref, want := range map[string]counts{
			web:  {FixNow: 1, FixSoon: 1, Plan: 1, Later: 1, Critical: 1, High: 2, Secrets: 1},
			prod: {FixSoon: 1, Plan: 1, Critical: 1, High: 1},
			dev:  {Plan: 1, Later: 1, Critical: 1},
			code: {FixNow: 1, High: 1, Secrets: 1}, // in a folder that is no service's
		} {
			if st := w.standing(ref); st.counts != want || !st.Scanned && ref != code {
				t.Errorf("%s: %+v, want %+v", ref, st, want)
			}
		}
		// Another replica answers the same, and nobody is late on day one.
		other := w.replica(db)
		if env.Engine == store.Postgres {
			other = w.replica(env.Open(t))
		}
		f := w.facts(other, web)
		if f["scanned"] != true || f["fixNow"] != 1.0 || f["late"] != 0.0 || f["secrets"] != 1.0 || f["oldestScanAt"] == nil {
			t.Errorf("facts: %v", f)
		}
		if f := w.facts(other, prod); f["secrets"] != nil {
			t.Errorf("nobody looked for secrets there: %v", f)
		}
		// Eight days on, the secret is late: any replica can tell, whether or
		// not anybody works.
		w.later(8 * 24 * time.Hour)
		if f := w.facts(other, web); f["late"] != 1.0 || f["mostDaysLate"] != 1.0 {
			t.Errorf("after eight days: %v", f)
		}
		// It is fixed, and production gets the newer image.
		w.scan("scans", code, []findings.Kind{findings.Secret})
		w.deploy(prod, "1.1", newer)
		w.scan("scans", imageName+"@"+newer, vulnerabilities, vuln("CVE-2026-1000", findings.Critical, "a@2"), vuln("CVE-2026-1002", findings.Low, "c@1"))
		w.step()
		if st := w.standing(web); st.counts != (counts{FixSoon: 1, Later: 1, Critical: 1}) || st.Images != 1 {
			t.Errorf("after the fix: %+v", st)
		}
		// Its problem is the one it had, so its day stays.
		if st := w.standing(prod); st.Due[dayOf(w.now)-8+30] != 1 {
			t.Errorf("a deployment moved the due day: %v, today %d", st.Due, dayOf(w.now))
		}
		var rows int
		if err := db.Row(t.Context(), `SELECT COUNT(*) FROM days WHERE entity = ?`, []any{web}, &rows); err != nil || rows != 2 {
			t.Errorf("%d days of history, %v", rows, err)
		}
	})
}

// TestOnlyInstances: a tool can know what each instance runs, and no image.
// The component is scanned once each of them is.
func TestOnlyInstances(t *testing.T) {
	onEach(t, func(t *testing.T, env *storetest.Env) {
		w := newTestWorld(t, env.Open(t), shop()...)
		for _, ref := range []string{prod, dev} {
			w.live[ref] = map[string]any{"id": ref, "version": "1.0", "status": "succeeded", "startedAt": "2026-12-01T00:00:00Z"}
			w.s.pending.Run(ref)
		}
		w.scan("scans", prod, vulnerabilities, vuln("CVE-2026-1000", findings.Critical, "a@1"))
		w.scan("scans", dev, vulnerabilities)
		w.step()
		if st := w.standing(web); !st.Scanned || st.Unscanned != 0 || st.Critical != 1 {
			t.Errorf("both are scanned: %+v", st)
		}
		delete(w.found["scans"], dev)
		w.reasons["scans "+dev] = findings.NotScanned
		w.s.pending.Image(dev)
		w.step()
		if st := w.standing(web); st.Scanned || st.Unscanned != 1 || st.Critical != 1 {
			t.Errorf("one isn't scanned: %+v", st)
		}
	})
}

// TestAway: a source that is away never makes anything clean, and what
// isn't scanned is told as that.
func TestAway(t *testing.T) {
	onEach(t, func(t *testing.T, env *storetest.Env) {
		w := newTestWorld(t, env.Open(t), shop()...)
		image := imageName + "@" + digest("a")
		w.deploy(prod, "1.0", digest("a"))
		w.step()
		if f := w.facts(w.s, prod); f["scanned"] != false || f["fixSoon"] != nil || f["critical"] != nil {
			t.Errorf("not scanned: %v", f)
		}
		w.scan("scans", image, vulnerabilities, vuln("CVE-2026-1000", findings.Critical, "a@1"))
		w.step()
		if st := w.standing(prod); st.FixSoon != 1 {
			t.Fatalf("scanned: %+v", st)
		}
		w.down["scans"] = true
		w.later(25 * time.Hour)
		w.step()
		if st := w.standing(prod); st.FixSoon != 1 || !st.Scanned {
			t.Errorf("while its source is away: %+v", st)
		}
		if c, _ := w.s.health.Get(condSources); c.Status != health.False {
			t.Errorf("nobody is told that a source is away: %+v", c)
		}
		w.later(15 * 24 * time.Hour)
		w.step()
		if f := w.facts(w.s, prod); f["scanned"] != false || f["fixSoon"] != 1.0 || f["high"] != nil {
			t.Errorf("with a scan that is too old: %v", f)
		}
		w.down["scans"] = false
		w.reasons["scans "+image] = findings.NotScanned
		w.later(2 * time.Hour)
		w.step()
		if st := w.standing(prod); st.FixSoon != 0 || st.Scanned {
			t.Errorf("its scan was removed: %+v", st)
		}
		if c, _ := w.s.health.Get(condSources); c.Status != health.True {
			t.Errorf("the source is back: %+v", c)
		}
		// The deploy tool is away: what ran still counts.
		delete(w.reasons, "scans "+image)
		w.scan("scans", image, vulnerabilities, vuln("CVE-2026-1000", findings.Critical, "a@1"))
		w.down[running.Deployments] = true
		w.later(24 * time.Hour)
		w.step()
		if st := w.standing(prod); st.FixSoon != 1 {
			t.Errorf("without the deploy tool: %+v", st)
		}
	})
}

// TestNewSource: a tool installed later is asked at once.
func TestNewSource(t *testing.T) {
	w := newTestWorld(t, storeOf(t), shop()...)
	image := imageName + "@" + digest("a")
	w.deploy(prod, "1.0", digest("a"))
	w.scan("scans", image, vulnerabilities)
	w.found["other"] = map[string]findings.Item{image: {Scans: []findings.Scan{{ID: "s", Tool: "other", Kinds: vulnerabilities, ObservedAt: w.now}},
		Findings: []findings.Finding{func() findings.Finding { f := vuln("CVE-2026-1000", findings.Critical, "a@1"); f.Scan = "s"; return f }()}}}
	w.step()
	w.sources = append(w.sources, "other")
	w.later(2 * time.Minute)
	w.step()
	if st := w.standing(prod); st.FixSoon != 1 {
		t.Errorf("%+v", st)
	}
	// And one that is removed takes what it found with it.
	w.sources = w.sources[:1]
	w.later(25 * time.Hour)
	w.step()
	if st := w.standing(prod); st.FixSoon != 0 {
		t.Errorf("after it was removed: %+v", st)
	}
}

func storeOf(t *testing.T) *store.DB {
	t.Helper()
	db, err := store.Open(context.Background(), store.Options{DataDir: t.TempDir(), Migrations: migrations})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// TestPlatforms: a scan of the whole image counts for each platform, and one
// of another platform doesn't.
func TestPlatforms(t *testing.T) {
	index, amd, arm := digest("1"), digest("2"), digest("3")
	rel := map[string]any{"index": index, "platforms": []any{map[string]any{"platform": "linux/amd64", "digest": amd}, map[string]any{"platform": "linux/arm64", "digest": arm}}}
	for _, c := range []struct {
		name, runs, scanned, platform string
		counts                        bool
	}{
		{"runs a platform, the whole was scanned", amd, index, "", true},
		{"the scan of the whole looked at this platform", amd, index, "linux/amd64", true},
		{"the scan of the whole looked at another", arm, index, "linux/amd64", false},
		{"runs the whole, a platform was scanned", index, amd, "", true},
	} {
		w := newTestWorld(t, storeOf(t), shop()...)
		w.related = map[string]any{index: rel, amd: rel, arm: rel}
		w.deploy(prod, "1.0", c.runs)
		w.scan("scans", imageName+"@"+c.scanned, vulnerabilities, vuln("CVE-2026-1000", findings.Critical, "a@1"))
		it := w.found["scans"][imageName+"@"+c.scanned]
		it.Scans[0].Platform = c.platform
		w.step()
		if st := w.standing(prod); st.Scanned != c.counts || (st.FixSoon == 1) != c.counts {
			t.Errorf("%s: %+v", c.name, st)
		}
	}
}

// TestGone: what leaves the catalog goes, but only once all of it is listed.
func TestGone(t *testing.T) {
	w := newTestWorld(t, storeOf(t), shop()...)
	w.deploy(prod, "1.0", digest("a"))
	w.scan("scans", imageName+"@"+digest("a"), vulnerabilities, vuln("CVE-2026-1000", findings.Critical, "a@1"))
	w.step()
	all := w.entities
	w.entities, w.partly = nil, true
	w.later(2 * time.Hour)
	w.s.pending.Miss()
	if err := w.e.work(t.Context()); err == nil {
		t.Error("a catalog that isn't complete is fine")
	}
	if st := w.standing(web); st.FixSoon != 1 {
		t.Errorf("while the catalog starts: %+v", st)
	}
	w.entities, w.partly = append(slices.Clone(all[:1]), all[2:]...), false // without web-prod
	w.later(2 * time.Hour)
	w.s.pending.Miss()
	w.step()
	if st := w.standing(web); st.FixSoon != 0 {
		t.Errorf("without the instance: %+v", st)
	}
	have, _ := w.s.snapshot(t.Context())
	if have.entities[prod] != nil {
		t.Error("the instance is still there")
	}
	// A month on, nothing of the image is left.
	for range 3 {
		w.later(16 * 24 * time.Hour)
		w.step()
	}
	for _, table := range []string{"findings", "found", "vulnerabilities", "clocks"} {
		var n int
		if err := w.s.db.Row(t.Context(), `SELECT COUNT(*) FROM `+table, nil, &n); err != nil || n != 0 {
			t.Errorf("%s has %d rows left, %v", table, n, err)
		}
	}
}

func TestHeard(t *testing.T) {
	for _, c := range []struct {
		typ, subject               string
		entity, run, subject2, all bool
	}{
		{typ: findings.Changed, subject: imageName + "@" + digest("a"), subject2: true},
		{typ: findings.Changed, subject: "Component:default/web", subject2: true},
		{typ: findings.Changed, all: true},
		{typ: running.DeploymentChanged, subject: web, run: true},
		{typ: running.ImagePushed, subject: imageName, entity: true},
	} {
		s := &server{}
		s.heard(events.Received{Type: c.typ, Subject: c.subject, Data: []byte(`{"repositories": ["repository:default/web"]}`)})
		h := s.pending.Take()
		if (len(h.Entities) > 0) != c.entity || h.Runs[web] != c.run || (h.Images[strings.ToLower(c.subject)]) != c.subject2 || h.Missed != c.all {
			t.Errorf("%s about %q: %+v", c.typ, c.subject, h)
		}
	}
}
