package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/facts"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/software"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store/storetest"
)

func digest(c string) string { return "sha256:" + strings.Repeat(c, 64) }

func thing(kind, name string, spec map[string]any, relations ...string) map[string]any {
	rels := []any{}
	for _, r := range relations {
		t, to, _ := strings.Cut(r, " ")
		rels = append(rels, map[string]any{"type": t, "targetRef": to})
	}
	return map[string]any{"apiVersion": "kigumi/v1", "kind": kind, "metadata": map[string]any{"name": name, "namespace": "default"}, "spec": spec, "relations": rels}
}

// world is a fake core with a deploy tool, a registry and a source of
// software.
type world struct {
	*harness
	e        *engine
	now      time.Time
	live     map[string]map[string]any // current, by entity
	down     map[string]bool           // capabilities
	digests  map[string]string         // by image with its tag
	tags     []any
	contents map[string]*software.Contents // by digest
	failures map[string]software.Reason
	asked    map[string]int // capabilities, and digests
}

func newWorld(t *testing.T, entities ...map[string]any) *world {
	w := &world{harness: newHarness(t), now: time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC), live: map[string]map[string]any{}, down: map[string]bool{},
		digests: map[string]string{}, contents: map[string]*software.Contents{}, failures: map[string]software.Reason{}, asked: map[string]int{}}
	w.s.now = func() time.Time { return w.now }
	w.cat.entities = entities
	provider := func(name string) func(*http.Request, []byte) (int, any) {
		return func(*http.Request, []byte) (int, any) {
			return 200, map[string]any{"items": []any{map[string]any{"name": name, "title": strings.ToUpper(name[:1]) + name[1:], "status": "ready"}}}
		}
	}
	guard := func(capability string, f func(*http.Request, []byte) any) func(*http.Request, []byte) (int, any) {
		return func(r *http.Request, b []byte) (int, any) {
			w.asked[capability]++
			if len(r.Header.Values("X-Kigumi-Identity")) > 0 {
				t.Errorf("%s was asked for a person", capability)
			}
			if w.down[capability] {
				return 503, map[string]any{"error": map[string]any{"code": "unavailable", "message": "down"}}
			}
			return 200, f(r, b)
		}
	}
	images := func(b []byte) []string {
		var in struct{ Images []string }
		json.Unmarshal(b, &in)
		return in.Images
	}
	w.cat.others = map[string]func(*http.Request, []byte) (int, any){
		"providers/" + deploymentCapability: provider("deployer"),
		"providers/" + software.Capability:  provider("registry"),
		"cap/" + deploymentCapability + "@deployer/deployments": guard(deploymentCapability, func(r *http.Request, _ []byte) any {
			out := map[string]any{"source": map[string]any{"title": "Deployer"}, "items": []any{}}
			if c := w.live[r.URL.Query().Get("entity")]; c != nil {
				out["current"] = c
			}
			return out
		}),
		"cap/registry.v1/images/resolve": guard(registryCapability, func(_ *http.Request, b []byte) any {
			items := []any{}
			for _, i := range images(b) {
				if d := w.digests[i]; d != "" {
					items = append(items, map[string]any{"image": i, "digest": d})
				}
			}
			return map[string]any{"items": items}
		}),
		"cap/registry.v1/repositories/default/web-image/tags": guard(registryCapability, func(*http.Request, []byte) any {
			return map[string]any{"image": "ghcr.io/acme/web", "items": w.tags}
		}),
		"cap/" + software.Capability + "@registry/software/query": guard(software.Capability, func(_ *http.Request, b []byte) any {
			a := software.Answer{Items: []software.Contents{}}
			for _, i := range images(b) {
				_, d, _ := strings.Cut(i, "@")
				w.asked[d]++
				if c := w.contents[d]; c != nil {
					c := *c
					c.Image = i
					a.Items = append(a.Items, c)
				} else if r := w.failures[d]; r != "" {
					a.Failures = append(a.Failures, software.Failure{Image: i, Reason: r, Message: software.Reasons[r]})
				}
			}
			return a
		}),
	}
	w.e = &engine{s: w.s, looked: map[string]time.Time{}}
	w.s.pending.miss()
	return w
}

func (w *world) step() {
	w.t.Helper()
	if err := w.e.work(context.Background()); err != nil {
		w.t.Fatal(err)
	}
}

func deployedAs(id, version string, images ...any) map[string]any {
	c := map[string]any{"id": id, "version": version, "status": "succeeded", "startedAt": "2026-12-01T00:00:00Z"}
	if len(images) > 0 {
		c["images"] = images
	}
	return c
}

func img(name, digest string) map[string]any {
	m := map[string]any{"image": name}
	if digest != "" {
		m["digest"] = digest
	}
	return m
}

func php(version string) *software.Contents {
	return &software.Contents{Method: software.SBOM, OS: &software.OS{Name: "debian", Version: "12"},
		Software: []software.Part{{Name: "php", Version: version, Purl: "pkg:generic/php@" + version}}}
}

// facts are ref's, as scorecards gets them.
func (w *world) facts(ref string) map[string]any {
	w.t.Helper()
	b, _ := json.Marshal(map[string]any{"entities": []string{ref}, "facts": func() (ns []string) {
		for _, f := range offeredFacts() {
			ns = append(ns, f.Name)
		}
		return
	}()})
	rec := w.call("POST", "/_kigumi/cap/fact-source.v1/facts/query", string(b))
	if rec.Code != 200 {
		w.t.Fatalf("facts: %d %s", rec.Code, rec.Body)
	}
	var a facts.Answer
	if err := json.Unmarshal(rec.Body.Bytes(), &a); err != nil {
		w.t.Fatal(err)
	}
	out := map[string]any{}
	for _, i := range a.Items {
		for _, f := range i.Facts {
			out[strings.TrimPrefix(f.Name, factPrefix)] = f.Value
		}
	}
	return out
}

func (w *world) state(ref string) *standing {
	w.t.Helper()
	v, err := w.s.current(context.Background())
	if err != nil {
		w.t.Fatal(err)
	}
	if v.entities[ref] == nil {
		w.t.Fatalf("%s isn't known", ref)
	}
	return v.entities[ref]
}

const web, prod, dev = "component:default/web", "instance:default/web-prod", "instance:default/web-dev"

func webAndInstances() []map[string]any {
	return []map[string]any{
		thing("Component", "web", map[string]any{"type": "service"}, "usesRepository repository:default/web-image"),
		thing("Instance", "web-prod", map[string]any{}, "instanceOf "+web, "inEnvironment environment:default/prod"),
		thing("Instance", "web-dev", map[string]any{}, "instanceOf "+web, "inEnvironment environment:default/dev"),
		thing("Repository", "web-image", map[string]any{"type": "oci", "url": "oci://ghcr.io/acme/web"}),
	}
}

// A component stands as the worst of what its instances run, and a digest
// two of them run is asked for once.
func TestComponentIsItsInstances(t *testing.T) {
	w := newWorld(t, webAndInstances()...)
	w.live[prod] = deployedAs("1", "1.0", img("ghcr.io/acme/web:1.0", digest("a")))
	w.live[dev] = deployedAs("2", "2.0", img("ghcr.io/acme/web:2.0", digest("b")), img("ghcr.io/acme/web:1.0", digest("a")))
	w.contents[digest("a")], w.contents[digest("b")] = php("7.4.33"), php("8.4.1")
	w.step()
	w.step()
	if n := w.asked[digest("a")]; n != 1 {
		t.Errorf("asked %d times for one image", n)
	}
	for ref, want := range map[string]string{web: stateEnded, prod: stateEnded, dev: stateEnded} {
		if st := w.state(ref); st.state != want || st.how != howDeployed || !st.known {
			t.Errorf("%s: %+v", ref, st)
		}
	}
	f := w.facts(web)
	if f["softwareKnown"] != true || f["runtimeDaysLeft"].(float64) >= 0 || f["osDaysLeft"].(float64) <= 0 || f["databaseDaysLeft"] != nil {
		t.Errorf("%v", f)
	}
	if e, _ := f["ended"].([]any); len(e) != 1 || e[0] != "PHP 7.4" {
		t.Errorf("ended: %v", f["ended"])
	}
	if _, told := f["databaseDaysLeft"]; !told {
		t.Error("having no database isn't told")
	}
}

// With a part unknown, only what is certain anyway is told.
func TestPartUnknown(t *testing.T) {
	w := newWorld(t, webAndInstances()...)
	w.live[prod] = deployedAs("1", "1.0", img("ghcr.io/acme/web:1.0", digest("a")), img("ghcr.io/acme/proxy:1", digest("c")))
	w.contents[digest("a")] = php("8.4.1")
	w.failures[digest("c")] = software.NoSoftware
	w.step()
	f := w.facts(web)
	if _, told := f["daysLeft"]; told || f["softwareKnown"] != false || len(f) != 1 {
		t.Errorf("fine, with a part unknown: %v", f)
	}
	w.contents[digest("a")] = php("7.4.33")
	w.s.pending.add(&w.s.pending.images, "ghcr.io/acme/web@"+digest("a"))
	w.step()
	if f := w.facts(web); f["softwareKnown"] != false || f["ended"] == nil || f["daysLeft"].(float64) >= 0 {
		t.Errorf("not ended, with a part unknown: %v", f)
	}
}

// A tag's digest is the one it had when the deployment was first seen.
func TestMovedTag(t *testing.T) {
	w := newWorld(t, webAndInstances()...)
	w.live[prod] = deployedAs("1", "1.0", img("ghcr.io/acme/web:1.0", ""))
	w.digests["ghcr.io/acme/web:1.0"] = digest("a")
	w.step()
	w.digests["ghcr.io/acme/web:1.0"] = digest("b")
	w.s.pending.add(&w.s.pending.runs, prod)
	w.step()
	if u := w.state(prod).images[0]; u.Digest != digest("a") || !u.ByTag {
		t.Errorf("%+v", u)
	}
	w.live[prod] = deployedAs("2", "1.0", img("ghcr.io/acme/web:1.0", ""))
	w.s.pending.add(&w.s.pending.runs, prod)
	w.step()
	if u := w.state(prod).images[0]; u.Digest != digest("b") {
		t.Errorf("a new deployment: %+v", u)
	}
}

// Without images, the version can be a tag; without deployments, the newest
// image is shown until something is deployed.
func TestWhichImage(t *testing.T) {
	w := newWorld(t, webAndInstances()...)
	w.tags = []any{map[string]any{"name": "3.0", "kind": "helm", "digest": digest("d")}, map[string]any{"name": "2.0", "kind": "index", "digest": digest("b")}}
	w.contents[digest("b")] = php("8.4.1")
	w.step()
	if st := w.state(web); st.how != howNewest || len(st.images) != 1 || st.images[0].Image != "ghcr.io/acme/web:2.0" {
		t.Errorf("no deployments: %+v", st)
	}
	if st := w.state(prod); st.how != "" || st.message == "" || st.known {
		t.Errorf("an instance never deployed: %+v", st)
	}
	w.live[prod] = deployedAs("1", "1.0")
	w.digests["ghcr.io/acme/web:1.0"] = digest("a")
	w.s.pending.add(&w.s.pending.runs, prod)
	w.step()
	if st := w.state(web); st.how != howDeployed || len(st.images) != 1 || st.images[0].Digest != digest("a") || !st.images[0].ByTag {
		t.Errorf("by its version: %+v", st)
	}
	w.live[prod] = deployedAs("2", "never-pushed")
	w.s.pending.add(&w.s.pending.runs, prod)
	w.step()
	if st := w.state(prod); st.how != "" || !strings.Contains(st.message, "tagged with the version") {
		t.Errorf("a version without an image: %+v", st)
	}
}

// What was known stays while a source is down, for maxAgeDays.
func TestDeployToolDown(t *testing.T) {
	w := newWorld(t, webAndInstances()...)
	w.live[prod] = deployedAs("1", "1.0", img("ghcr.io/acme/web:1.0", digest("a")))
	w.contents[digest("a")] = php("7.4.33")
	w.step()
	w.down[deploymentCapability], w.down[software.Capability] = true, true
	w.now = w.now.Add(29 * 24 * time.Hour)
	w.step()
	if st := w.state(web); st.state != stateEnded || !st.known {
		t.Errorf("after 29 days: %+v", st)
	}
	w.now = w.now.Add(2 * 24 * time.Hour)
	w.step()
	if st := w.state(web); st.state != stateUnknown || st.known || !strings.Contains(w.state(prod).message, "Deployer can't tell") {
		t.Errorf("after 31 days: %+v", st)
	}
	if f := w.facts(web); len(f) != 1 || f["softwareKnown"] != false {
		t.Errorf("after 31 days: %v", f)
	}
	w.down = map[string]bool{}
	w.now = w.now.Add(2 * time.Hour)
	w.step()
	if st := w.state(web); st.state != stateEnded || !st.known {
		t.Errorf("back: %+v", st)
	}
}

// Nothing goes before the catalog has listed everything.
func TestGone(t *testing.T) {
	w := newWorld(t, webAndInstances()...)
	w.live[prod] = deployedAs("1", "1.0", img("ghcr.io/acme/web:1.0", digest("a")))
	w.contents[digest("a")] = php("7.4.33")
	w.step()
	all := w.cat.entities
	w.cat.entities, w.cat.incomplete = all[3:], true
	w.now = w.now.Add(2 * time.Hour)
	w.s.pending.miss()
	if err := w.e.work(context.Background()); err == nil {
		t.Error("an incomplete catalog is no reason to wait")
	}
	w.state(web)
	w.cat.incomplete = false
	w.step()
	if v, err := w.s.current(context.Background()); err != nil || len(v.entities) != 0 {
		t.Errorf("%v, %v", v.entities, err)
	}
	// An archived component takes its instances with it, and comes back.
	w.cat.entities = all
	w.now = w.now.Add(2 * time.Hour)
	w.step()
	w.state(prod)
	all[0]["spec"].(map[string]any)["lifecycle"] = "archived"
	w.s.pending.add(&w.s.pending.entities, web)
	w.step()
	if v, _ := w.s.current(context.Background()); len(v.entities) != 0 {
		t.Errorf("archived: %v", v.entities)
	}
}

// The day changes how things stand, without anyone asking a source again.
func TestDayPasses(t *testing.T) {
	w := newWorld(t, webAndInstances()...)
	w.live[prod] = deployedAs("1", "1.0", img("ghcr.io/acme/web:1.0", digest("a")))
	w.contents[digest("a")] = php("7.4.33")
	w.cat.entities = append(w.cat.entities, softwareSupport("php", map[string]any{"software": "php",
		"versions": []any{map[string]any{"version": "7", "supportedUntil": "2026-12-31", "reason": "The move takes until the end of the year."}}}))
	w.s.support.Invalidate()
	w.step()
	w.step()
	st := w.state(web)
	if st.state != stateSoon || w.facts(web)["runtimeDaysLeft"] != 1.0 || w.facts(web)["vendorDaysLeft"].(float64) >= 0 {
		t.Errorf("a day before: %s %v", st.state, w.facts(web))
	}
	asked := w.asked[digest("a")]
	w.now = w.now.Add(48 * time.Hour)
	if st := w.state(web); st.state != stateEnded || w.facts(web)["daysLeft"] != -1.0 {
		t.Errorf("a day after: %s %v", st.state, w.facts(web))
	}
	if w.asked[digest("a")] != asked {
		t.Error("the image was asked for again")
	}
}

// A check tells how many would stand another way.
func TestPreview(t *testing.T) {
	w := newWorld(t, webAndInstances()...)
	w.live[prod] = deployedAs("1", "1.0", img("ghcr.io/acme/web:1.0", digest("a")))
	w.contents[digest("a")] = php("7.4.33")
	w.step()
	php := softwareSupport("php", map[string]any{"software": "php", "versions": versions("7.4")})
	const ref = supportKind + ":kigumi-system/php"
	if ps := w.validate("check", php)[ref]; len(ps) != 1 || ps[0].Severity != "warning" || !strings.Contains(ps[0].Message, "1 from out of support to getting security fixes only") {
		t.Errorf("%+v", ps)
	}
	if ps := w.validate("load", php)[ref]; len(ps) != 0 {
		t.Errorf("as it loads: %+v", ps)
	}
}

// Facts wait for the dates: nothing is fine, or ended, without them.
func TestFactsWithoutDates(t *testing.T) {
	w := newWorld(t)
	w.s.usedDates.Store(0)
	if rec := w.call("POST", "/_kigumi/cap/fact-source.v1/facts/query", `{"entities": ["component:default/web"], "facts": ["endOfLife.ended"]}`); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	if rec := w.call("GET", "/_kigumi/cap/fact-source.v1/facts", ""); rec.Code != 200 {
		t.Errorf("the list: %d %s", rec.Code, rec.Body)
	}
}

// What one replica finds, the others answer, and one that starts later too.
func TestReplicasAnswer(t *testing.T) {
	storetest.Run(t, migrations, func(t *testing.T, env *storetest.Env) {
		w := newWorld(t, webAndInstances()...)
		start := replicas(t, env)
		var all []*server
		for range 2 {
			s := start(`{"globalNamespaces": ["kigumi-system"], "dates": {"source": "off"}}`)
			s.setCore(w.s.catalog.Core)
			s.now = w.s.now
			s.setDates(testDates(t))
			s.usedDates.Store(1)
			all = append(all, s)
		}
		w.s, w.e.s = all[0], all[0]
		stands := func(s *server) string {
			t.Helper()
			v, err := s.current(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if v.entities[web] == nil {
				return ""
			}
			return v.entities[web].state
		}
		if got := stands(all[1]); got != "" {
			t.Fatalf("%s before anyone looked", got)
		}
		w.live[prod] = deployedAs("1", "1.0", img("ghcr.io/acme/web:1.0", digest("a")))
		w.contents[digest("a")], w.contents[digest("b")] = php("7.4.33"), php("8.4.1")
		w.s.pending.miss()
		w.step()
		for i, s := range all {
			if got := stands(s); got != stateEnded {
				t.Errorf("replica %d: %q", i, got)
			}
		}
		// The other one takes over.
		w.live[prod] = deployedAs("2", "2.0", img("ghcr.io/acme/web:2.0", digest("b")))
		other := &engine{s: all[1], looked: map[string]time.Time{}}
		all[1].pending.miss()
		if err := other.work(t.Context()); err != nil {
			t.Fatal(err)
		}
		for i, s := range all {
			if got := stands(s); got != stateSecurity {
				t.Errorf("replica %d after the next deployment: %q", i, got)
			}
		}
		// What is gone is dropped once every replica had time to see it.
		w.cat.entities = nil
		all[1].pending.miss()
		w.now = w.now.Add(listEvery)
		if err := other.work(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := stands(all[0]); got != "" {
			t.Errorf("gone, and still %q", got)
		}
		w.now = w.now.Add(goneFor + time.Hour)
		if err := other.work(t.Context()); err != nil {
			t.Fatal(err)
		}
		var n int
		if err := all[0].db.Row(t.Context(), `SELECT COUNT(*) FROM entities`, nil, &n); err != nil || n != 0 {
			t.Errorf("%d rows left, %v", n, err)
		}
	})
}

// BenchmarkView is how long it takes to work out how a large company stands:
// 50,000 components with an instance each, on 5,000 images.
func BenchmarkView(b *testing.B) {
	d := testDates(b)
	cfg, _ := parseConfig([]byte("{}"))
	m := newMatcher(d, compile(nil, cfg, d), cfg.Count)
	now := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	have := records{entities: map[string]*kept{}, images: map[string]*keptImage{}}
	for i := range 5000 {
		u := use{Image: fmt.Sprintf("ghcr.io/acme/s%d:1", i), Digest: digest("a")}
		have.images[u.pinned()] = &keptImage{known: true, hits: m.identify(php("8.4.1"))}
	}
	for i := range 50000 {
		c, in := fmt.Sprintf("component:default/c%d", i), fmt.Sprintf("instance:default/c%d", i)
		have.entities[c] = &kept{entity: c, looked: now}
		have.entities[in] = &kept{entity: in, parent: c, how: howDeployed, looked: now, uses: []use{{Image: fmt.Sprintf("ghcr.io/acme/s%d:1", i%5000), Digest: digest("a")}}}
	}
	key := viewKey{today: now.Format(day), dates: d, cfg: cfg}
	judged := map[judgedKey][]line{}
	makeView(have, m, key, now, nil, judged)
	b.ResetTimer()
	for b.Loop() {
		if v := makeView(have, m, key, now, judged, nil); len(v.entities) != 100000 {
			b.Fatal(len(v.entities))
		}
	}
}
