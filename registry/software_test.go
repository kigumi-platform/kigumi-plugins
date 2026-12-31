package main

import (
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/software"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store/storetest"
)

const softwarePath = "/_kigumi/cap/software-source.v1/software/query"

func spdxOf(name, version string) map[string]any {
	return map[string]any{"spdxVersion": "SPDX-2.3", "creationInfo": map[string]any{"created": "2026-12-01T10:00:00Z", "creators": []string{"Tool: syft-v1.58.0"}},
		"packages": []any{map[string]any{"name": name, "versionInfo": version, "externalRefs": []any{map[string]any{"referenceType": "purl", "referenceLocator": "pkg:deb/debian/" + name + "@" + version + "?distro=debian-12.15"}}}}}
}

func statementOf(predicate map[string]any, digests ...string) map[string]any {
	var sub []any
	for _, d := range digests {
		sub = append(sub, map[string]any{"digest": map[string]string{"sha256": strings.TrimPrefix(d, "sha256:")}})
	}
	return map[string]any{"_type": "https://in-toto.io/Statement/v1", "predicateType": "https://spdx.dev/Document", "subject": sub, "predicate": predicate}
}

func bundleOf(statement map[string]any) map[string]any {
	b, _ := json.Marshal(statement)
	return map[string]any{"mediaType": "application/vnd.dev.sigstore.bundle.v0.3+json", "dsseEnvelope": map[string]any{"payload": base64.StdEncoding.EncodeToString(b), "payloadType": "application/vnd.in-toto+json"}}
}

// holder puts a manifest with one layer, and answers the manifest's digest.
func (f *fakeOCI) holder(configType, layerType string, annotations map[string]string, layer any) string {
	d := f.put(layerType, layer)
	return f.put(mtOCIManifest, map[string]any{"schemaVersion": 2, "mediaType": mtOCIManifest, "config": map[string]any{"mediaType": configType},
		"layers": []any{map[string]any{"mediaType": layerType, "digest": d, "size": len(f.blobs[d][1]), "annotations": annotations}}})
}

// built is an index as BuildKit pushes it: an image, and what the build
// attests of it.
func (f *fakeOCI) built(attested any) (index, image string) {
	image = f.image("amd64", "2026-12-20T10:00:00Z")
	arm := f.image("arm64", "2026-12-20T10:00:01Z")
	ms := []any{
		map[string]any{"mediaType": mtOCIManifest, "digest": arm, "platform": map[string]string{"os": "linux", "architecture": "arm64"}},
		map[string]any{"mediaType": mtOCIManifest, "digest": image, "platform": map[string]string{"os": "linux", "architecture": "amd64"}},
	}
	if attested != nil {
		att := f.holder(mtOCIConfig, "application/vnd.in-toto+json", map[string]string{inTotoType: "https://spdx.dev/Document"}, attested)
		ms = append(ms, map[string]any{"mediaType": mtOCIManifest, "digest": att, "platform": map[string]string{"os": "unknown", "architecture": "unknown"},
			"annotations": map[string]string{buildkitType: "attestation-manifest", buildkitDigest: image}})
	}
	return f.put(mtOCIIndex, map[string]any{"schemaVersion": 2, "mediaType": mtOCIIndex, "manifests": ms}), image
}

func (g *rig) software(images ...string) software.Answer {
	g.t.Helper()
	b, _ := json.Marshal(map[string]any{"images": images})
	rec := g.do("POST", softwarePath, "alice", nil, string(b))
	if rec.Code != http.StatusOK {
		g.t.Fatalf("software: %d %s", rec.Code, rec.Body)
	}
	var a software.Answer
	json.Unmarshal(rec.Body.Bytes(), &a)
	return a
}

// told is an answer in a line: what each image contains, or why not.
func told(a software.Answer) string {
	var out []string
	for _, c := range a.Items {
		var parts []string
		for _, p := range c.Software {
			parts = append(parts, p.Name+" "+p.Version)
		}
		out = append(out, strings.Join(parts, "+"))
	}
	for _, f := range a.Failures {
		out = append(out, string(f.Reason))
	}
	return strings.Join(out, ", ")
}

// An SBOM is found however tools keep it.
func TestWhereSBOMsAre(t *testing.T) {
	g, f, _ := tagRig(t)
	name := f.host() + "/acme/app@"
	single := func(n int) string { return f.image("amd64", fmt.Sprintf("2026-12-0%dT00:00:00Z", n)) }
	refer := func(to, manifest, artifactType string, annotations map[string]string) {
		f.refers[to] = append(f.refers[to], map[string]any{"mediaType": mtOCIManifest, "digest": manifest, "artifactType": artifactType, "annotations": annotations})
	}
	bundleType3 := "application/vnd.dev.sigstore.bundle.v0.3+json"
	bundled := func(to, version, created string) {
		m := f.holder("application/vnd.oci.empty.v1+json", bundleType3, nil, bundleOf(statementOf(spdxOf("bundled", version), to)))
		refer(to, m, bundleType3, map[string]string{bundleType: "https://spdx.dev/Document/v2.3", createdAt: created})
	}

	build, _ := f.built(statementOf(spdxOf("built", "1")))
	bundled(build, "9", "2026-12-21T00:00:00Z") // the build's own wins

	newest := single(1)
	bundled(newest, "1", "2026-12-01T00:00:00Z")
	bundled(newest, "2", "2026-12-02T00:00:00Z")
	refer(newest, "sha256:"+strings.Repeat("0", 64), bundleType3, map[string]string{bundleType: "https://slsa.dev/provenance/v1", createdAt: "2026-12-03T00:00:00Z"})

	harbor := single(2)
	refer(harbor, f.holder(harborSBOM, "application/vnd.oci.image.layer.v1.tar", nil, spdxOf("harbor", "1")), harborSBOM, nil)

	raw := single(3)
	refer(raw, f.holder("application/vnd.oci.empty.v1+json", "application/spdx+json", nil, spdxOf("raw", "1")), "application/spdx+json", nil)

	cosign := single(4)
	payload, _ := json.Marshal(statementOf(spdxOf("cosign", "1"), cosign))
	f.tag("acme/app", strings.Replace(cosign, ":", "-", 1)+".att", f.holder(mtOCIConfig, "application/vnd.dsse.envelope.v1+json", map[string]string{cosignType: "https://spdx.dev/Document"},
		map[string]any{"payload": base64.StdEncoding.EncodeToString(payload)}))

	copied := single(5) // attests another image
	refer(copied, f.holder("x/y", bundleType3, nil, bundleOf(statementOf(spdxOf("copied", "1"), cosign))), bundleType3, nil)

	odd := single(6)
	refer(odd, f.holder("x/y", "application/spdx+json", nil, map[string]any{"spdxVersion": "SPDX-3.0"}), "application/spdx+json", nil)

	bare, _ := f.built(nil)
	chart := f.put(mtOCIManifest, map[string]any{"schemaVersion": 2, "mediaType": mtOCIManifest, "config": map[string]any{"mediaType": mtHelmConfig}})

	for what, c := range map[string][2]string{
		"BuildKit's attestation": {build, "built 1"},
		"the newest bundle":      {newest, "bundled 2"},
		"Harbor's":               {harbor, "harbor 1"},
		"a bare SBOM":            {raw, "raw 1"},
		"cosign's .att":          {cosign, "cosign 1"},
		"another image's":        {copied, "no_software"},
		"an unknown format":      {odd, "unreadable"},
		"no SBOM":                {bare, "no_software"},
		"a chart":                {chart, "no_software"},
		"an image that is gone":  {"sha256:" + strings.Repeat("9", 64), "not_found"},
	} {
		if got := told(g.software(name + c[0])); got != c[1] {
			t.Errorf("%s: %s, want %s", what, got, c[1])
		}
	}
	a := g.software(name + build)
	if c := a.Items[0]; c.Platform != "linux/amd64" || c.OS == nil || c.OS.Name != "debian" || c.OS.Version != "12.15" || c.Tool != "syft 1.58.0" || c.Method != "sbom" || c.Image != name+build {
		t.Errorf("contents %+v, OS %v", c, c.OS)
	}
	// Registries nobody configured are nobody's here; one whose access isn't
	// set up is said to be.
	d := "@sha256:" + strings.Repeat("1", 64)
	if a := g.software("other.example.com/a/b"+d, "123456789012.dkr.ecr.eu-west-1.amazonaws.com/a/b"+d); told(a) != "refused" {
		t.Errorf("elsewhere: %+v", a)
	}
}

// Without the referrers API, tools tag what refers to an image.
func TestReferrersTag(t *testing.T) {
	g, f, _ := tagRig(t)
	f.noReferrers = true
	img := f.image("amd64", "2026-12-07T00:00:00Z")
	m := f.holder("application/vnd.oci.empty.v1+json", "application/spdx+json", nil, spdxOf("tagged", "1"))
	f.tag("acme/app", strings.Replace(img, ":", "-", 1), f.put(mtOCIIndex, map[string]any{"schemaVersion": 2, "mediaType": mtOCIIndex, "manifests": []any{map[string]any{"mediaType": mtOCIManifest, "digest": m, "artifactType": "application/spdx+json"}}}))
	if got := told(g.software(f.host() + "/acme/app@" + img)); got != "tagged 1" {
		t.Errorf("got %s", got)
	}
}

// What was read is kept: over a restart, and while the registry is away. One
// without an SBOM is looked at again, and its SBOM published.
func TestSoftwareKept(t *testing.T) {
	g, f, _ := tagRig(t)
	img := f.image("amd64", "2026-12-08T00:00:00Z")
	name := f.host() + "/acme/app@" + img
	if got := told(g.software(name)); got != "no_software" {
		t.Fatalf("first: %s", got)
	}
	f.refers[img] = []any{map[string]any{"mediaType": mtOCIManifest, "digest": f.holder("x/y", "application/spdx+json", nil, spdxOf("late", "1")), "artifactType": "application/spdx+json"}}
	if got := told(g.software(name)); got != "no_software" {
		t.Errorf("asked again at once: %s", got)
	}
	g.ahead.Add(int64(2 * time.Hour))
	if got := told(g.software(name)); got != "late 1" {
		t.Errorf("two hours later: %s", got)
	}
	g.waitSubject(name)

	g.cfg = g.lastCfg
	g.start()
	f.status.Store(http.StatusInternalServerError)
	asked := f.asked.Load()
	if got := told(g.software(name)); got != "late 1" {
		t.Errorf("after a restart, registry away: %s", got)
	}
	g.ahead.Add(int64(8 * 24 * time.Hour))
	if got := told(g.software(name)); got != "late 1" {
		t.Errorf("due, registry away: %s", got)
	}
	if f.asked.Load() != asked {
		t.Error("read more")
	}
}

// A slow registry doesn't hold the answer up, and what it had is published.
func TestSoftwarePending(t *testing.T) {
	defer func(d time.Duration) { waitFor = d }(waitFor)
	waitFor = 50 * time.Millisecond
	g, f, _ := tagRig(t)
	img, _ := f.built(statementOf(spdxOf("slow", "1")))
	name := f.host() + "/acme/app@" + img
	hold := make(chan struct{})
	h := f.srv.Config.Handler
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/blobs/") {
			<-hold
		}
		h.ServeHTTP(w, r)
	})
	if got := told(g.software(name)); got != "pending" {
		t.Errorf("first: %s", got)
	}
	close(hold)
	g.waitSubject(name)
	if got := told(g.software(name)); got != "slow 1" {
		t.Errorf("then: %s", got)
	}
}

// A registry that has had enough is left alone as long as it asks.
func TestTooManyRequests(t *testing.T) {
	g, f, _ := tagRig(t)
	img, _ := f.built(statementOf(spdxOf("busy", "1")))
	name := f.host() + "/acme/app@" + img
	f.status.Store(http.StatusTooManyRequests)
	if a := g.software(name); told(a) != "unavailable" || !strings.Contains(a.Failures[0].Message, "too many requests") {
		t.Errorf("limited: %+v", a)
	}
	f.status.Store(0)
	if got := told(g.software(name)); got != "unavailable" || f.asked.Load() != 0 {
		t.Errorf("asked while it was to be left alone: %s", got)
	}
	g.ahead.Add(int64(6 * time.Minute))
	if got := told(g.software(name)); got != "busy 1" {
		t.Errorf("later: %s", got)
	}
}

// A redirect to where a registry keeps its blobs doesn't get the
// credential, and what comes back must be what the digest names.
func TestBlobsElsewhere(t *testing.T) {
	g, f, _ := tagRig(t)
	img, _ := f.built(statementOf(spdxOf("moved", "1")))
	var leaked, wrong bool
	other := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leaked = leaked || r.Header.Get("Authorization") != ""
		if wrong {
			io.WriteString(w, "{}")
			return
		}
		io.WriteString(w, f.blobs[r.URL.Query().Get("d")][1])
	}))
	other.TLS = f.srv.TLS.Clone()
	other.StartTLS()
	defer other.Close()
	h := f.srv.Config.Handler
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if i := strings.Index(r.URL.Path, "/blobs/"); i > 0 && r.Header.Get("Authorization") != "" {
			http.Redirect(w, r, other.URL+"/?d="+r.URL.Path[i+len("/blobs/"):], http.StatusTemporaryRedirect)
			return
		}
		h.ServeHTTP(w, r)
	})
	if got := told(g.software(f.host() + "/acme/app@" + img)); got != "moved 1" || leaked {
		t.Errorf("got %s, credential sent on: %v", got, leaked)
	}
	wrong = true
	img, _ = f.built(statementOf(spdxOf("swapped", "1")))
	if got := told(g.software(f.host() + "/acme/app@" + img)); got != "unavailable" {
		t.Errorf("a blob that isn't the digest's: %s", got)
	}
}

func TestResolve(t *testing.T) {
	g, f, index := tagRig(t)
	ask := func(who string, images ...string) *httptest.ResponseRecorder {
		b, _ := json.Marshal(map[string]any{"images": images})
		return g.do("POST", "/_kigumi/cap/registry.v1/images/resolve", who, nil, string(b))
	}
	app := f.host() + "/acme/app"
	rec := ask("alice", app+":latest", app, app+":none", "elsewhere.example.com/a:1", app+"@"+index)
	var a struct {
		Items    []resolved
		Failures []unresolved
	}
	json.Unmarshal(rec.Body.Bytes(), &a)
	if rec.Code != 200 || len(a.Items) != 3 || len(a.Failures) != 1 || a.Failures[0].Reason != "not_found" || a.Failures[0].Image != app+":none" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	for _, i := range a.Items {
		if i.Digest != index {
			t.Errorf("%s: %s, want %s", i.Image, i.Digest, index)
		}
	}
	if f.asked.Load() != 0 {
		t.Error("read manifests to learn digests")
	}
	for want, images := range map[int][]string{400: {"a b"}, 403: {app}} {
		who := map[int]string{400: "alice", 403: "bob"}[want]
		if rec := ask(who, images...); rec.Code != want {
			t.Errorf("%v: %d %s, want %d", images, rec.Code, rec.Body, want)
		}
	}
	if rec := ask("alice"); rec.Code != 400 {
		t.Errorf("no images: %d", rec.Code)
	}
}

// TestRelate finds the digests that belong to one image, whichever of them a
// cluster or a scanner tells.
func TestRelate(t *testing.T) {
	g, f, index := tagRig(t)
	ask := func(who string, images ...string) (code int, items []related, fails []unresolved) {
		t.Helper()
		b, _ := json.Marshal(map[string]any{"images": images})
		rec := g.do("POST", "/_kigumi/cap/registry.v1/images/relate", who, nil, string(b))
		var a struct {
			Items    []related
			Failures []unresolved
		}
		json.Unmarshal(rec.Body.Bytes(), &a)
		return rec.Code, a.Items, a.Failures
	}
	app, none := f.host()+"/acme/app", "sha256:"+strings.Repeat("0", 64)
	_, items, _ := ask("alice", app+"@"+index)
	if len(items) != 1 || items[0].Index != index || len(items[0].Platforms) != 2 || items[0].Platforms[0].Platform != "linux/amd64" {
		t.Fatalf("the index: %+v", items)
	}
	arm := items[0].Platforms[1].Digest
	code, items, fails := ask("alice", app+":latest@"+arm, app+"@"+arm, app+":none@"+arm, app+":v1.10.0@"+arm, app+"@"+none, "elsewhere.example.com/a:1@"+arm)
	if code != 200 || len(items) != 4 || len(fails) != 1 || fails[0].Reason != "not_found" || fails[0].Image != app+"@"+none {
		t.Fatalf("%d %+v %+v", code, items, fails)
	}
	if items[0].Index != index || len(items[0].Platforms) != 2 {
		t.Errorf("a platform, by its tag: %+v", items[0])
	}
	for i, why := range []string{"no tag", "the tag is gone", "the tag is of another image"} {
		if it := items[i+1]; it.Index != "" || it.Platforms == nil || len(it.Platforms) != 0 {
			t.Errorf("%s: %+v", why, it)
		}
	}
	for who, image := range map[string]string{"alice": app + ":latest", "bob": app + "@" + arm} {
		if code, _, _ := ask(who, image); code != map[string]int{"alice": 400, "bob": 403}[who] {
			t.Errorf("%s, %s: %d", who, image, code)
		}
	}
}

// waitSubject waits until the software of an image was published.
func (g *rig) waitSubject(img string) {
	g.t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		found := false
		g.set(func() {
			for _, e := range g.events {
				found = found || e["type"] == software.Changed && e["subject"] == img
			}
		})
		if found {
			return
		}
	}
	g.t.Fatalf("no event about %s", img)
}

// What is kept works on each engine, a large list included.
func TestKeptImages(t *testing.T) {
	storetest.Run(t, migrations, func(t *testing.T, e *storetest.Env) {
		s := newServer(testToken, "http://127.0.0.1:1", e.Open(t))
		ctx, now := context.Background(), time.Unix(1790000000, 0)
		s.now = func() time.Time { return now }
		c := &software.Contents{Method: software.SBOM, ObservedAt: now}
		for i := range software.MaxParts {
			c.Software = append(c.Software, software.Part{Name: fmt.Sprintf("part-%05d", i), Version: "1.2.3"})
		}
		c.Tidy()
		for img, k := range map[string]*keptImage{"a": {contents: c, first: now, read: now, asked: now}, "b": {reason: software.NoSoftware, first: now, read: now, asked: now}} {
			if err := s.keepImage(ctx, img, k); err != nil {
				t.Fatal(err)
			}
		}
		now = now.Add(48 * time.Hour)
		got, err := s.keptImages(ctx, []string{"a", "b", "c"})
		if err != nil || len(got) != 2 || len(got["a"].contents.Software) != software.MaxParts || got["b"].reason != software.NoSoftware {
			t.Fatalf("%v, %v", got, err)
		}
		if got, _ = s.keptImages(ctx, []string{"a"}); !got["a"].asked.Equal(now) {
			t.Errorf("asked %v, want %v", got["a"].asked, now)
		}
		now = now.Add(forgetAfter - 24*time.Hour)
		s.keptImages(ctx, []string{"a"})
		now = now.Add(48 * time.Hour)
		over, stop := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { s.forgetSoftware(over); close(done) }()
		for end := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			if got, _ = s.keptImages(ctx, []string{"a", "b"}); len(got) == 1 || time.Now().After(end) {
				break
			}
		}
		stop()
		<-done
		if got["a"] == nil || got["b"] != nil {
			t.Errorf("kept %v, want only a", got)
		}
	})
}

// The real SBOMs the SDK is tested with are found in a registry too.
func TestRealSBOM(t *testing.T) {
	g, f, _ := tagRig(t)
	file, err := os.Open("../sdk/go/sbom/testdata/postgres-17.json.gz")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	z, _ := gzip.NewReader(file)
	var doc map[string]any
	if err := json.NewDecoder(z).Decode(&doc); err != nil {
		t.Fatal(err)
	}
	doc["subject"] = nil
	img, _ := f.built(doc)
	a := g.software(f.host() + "/acme/app@" + img)
	if len(a.Items) != 1 || len(a.Items[0].Software) < 200 || a.Items[0].OS.Name != "debian" {
		t.Errorf("%s", told(a))
	}
}
