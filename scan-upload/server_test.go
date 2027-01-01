package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/coretest"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/findings"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/identity"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/software"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store/storetest"
	"kigumi.sadman.xyz/kigumi/spec/plugintest"
)

const testToken = "test-token"

const (
	receipts = "component:default/receipts"
	billing  = "component:default/billing"
	name     = "ghcr.io/acme/receipts"
)

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	os.Exit(contracts.Main(m))
}

func digest(c string) string { return "sha256:" + strings.Repeat(c, 64) }

func spdx(packages ...string) string {
	ps := []any{}
	for _, p := range packages {
		n, v, _ := strings.Cut(p, " ")
		ps = append(ps, map[string]any{"name": n, "versionInfo": v, "externalRefs": []any{map[string]any{"referenceType": "purl", "referenceLocator": "pkg:generic/" + url.PathEscape(n) + "@" + v}}})
	}
	b, _ := json.Marshal(map[string]any{"spdxVersion": "SPDX-2.3", "creationInfo": map[string]any{"created": "2026-12-01T10:00:00Z", "creators": []string{"Tool: syft-1.58.0"}}, "packages": ps})
	return string(b)
}

func attested(digest, doc string) string {
	st, _ := json.Marshal(map[string]any{"_type": "https://in-toto.io/Statement/v1", "predicateType": "https://spdx.dev/Document",
		"subject": []any{map[string]any{"digest": map[string]string{"sha256": strings.TrimPrefix(digest, "sha256:")}}}, "predicate": json.RawMessage(doc)})
	b, _ := json.Marshal(map[string]any{"payloadType": "application/vnd.in-toto+json", "payload": base64.StdEncoding.EncodeToString(st)})
	return string(b)
}

func zipped(s string) string {
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	io.WriteString(z, s)
	z.Close()
	return b.String()
}

type rig struct {
	t    *testing.T
	s    *server
	core *httptest.Server
	now  time.Time

	mu         sync.Mutex
	repos      []string // Repositories that have the image
	incomplete bool
	changed    []string // subjects of the events
}

// ci may send for receipts and its Repository, scanner for any image, and
// eol reads.
func (g *rig) allow(who, perm, ref string) bool {
	switch who {
	case "ci":
		return (perm == "scan-upload.sbom.create" || perm == "scan-upload.scan.create") && (ref == receipts || strings.HasPrefix(ref, "repository:default/receipts"))
	case "scanner":
		return perm == "scan-upload.image.create"
	case "eol":
		return strings.HasPrefix(perm, "software-source.") || strings.HasPrefix(perm, "security-source.")
	case "lister":
		return perm == "scan-upload.sbom.create"
	}
	return false
}

func newRig(t *testing.T, db *store.DB) *rig {
	g := &rig{t: t, now: time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC), repos: []string{"receipts"}}
	if db == nil {
		var err error
		if db, err = store.Open(t.Context(), store.Options{DataDir: t.TempDir(), Migrations: migrations}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
	}
	g.core = httptest.NewServer(contracts.Core(http.HandlerFunc(g.fakeCore)))
	t.Cleanup(g.core.Close)
	g.s = newServer("", testToken, g.core.URL, db)
	g.s.now = func() time.Time { return g.now }
	g.s.limits.SetNow(g.s.now)
	g.s.verify = func(_ context.Context, tok string) (identity.Identity, error) {
		switch tok {
		case "bad":
			return identity.Identity{}, errors.New("bad token")
		case "unsure":
			return identity.Identity{}, identity.ErrUnavailable
		}
		return identity.Identity{Sub: "serviceaccount:default/" + tok}, nil
	}
	g.configure(`{}`)
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan struct{})
	go func() { g.s.events.Run(ctx); close(ended) }()
	t.Cleanup(func() { cancel(); <-ended })
	return g
}

func (g *rig) configure(cfg string) {
	g.t.Helper()
	if rec := g.do("PUT", "/_kigumi/config", "", cfg); rec.Code != http.StatusNoContent {
		g.t.Fatalf("config: %d %s", rec.Code, rec.Body)
	}
}

func (g *rig) fakeCore(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	who := r.Header.Get(identity.Header)
	switch path := strings.TrimPrefix(r.URL.Path, "/_kigumi/"); {
	case path == "cap/permission.v1/authorize":
		var in struct {
			Checks []struct {
				Permission string
				Resource   struct{ Ref string }
			}
		}
		json.NewDecoder(r.Body).Decode(&in)
		out := []any{}
		for _, c := range in.Checks {
			out = append(out, map[string]any{"allow": g.allow(who, c.Permission, c.Resource.Ref)})
		}
		writeJSON(w, 200, map[string]any{"results": out})
	case path == "cap/catalog.v1/repositories/lookup":
		if who != "" {
			g.t.Error("Repositories were looked up as the sender, who may not see all of them")
		}
		// As the catalog answers when there is none.
		if len(g.repos) == 0 && g.incomplete {
			writeError(w, 503, "not_complete", "no Repository yet")
			return
		} else if len(g.repos) == 0 {
			writeError(w, 404, "repository_not_found", "no Repository")
			return
		}
		items := []any{}
		for _, n := range g.repos {
			items = append(items, map[string]any{"apiVersion": "kigumi/v1", "kind": "Repository", "metadata": map[string]any{"name": n, "namespace": "default"},
				"spec": map[string]any{"type": "oci", "url": "oci://" + name, "owner": "group:default/dev"}})
		}
		writeJSON(w, 200, map[string]any{"identity": name, "repositories": items, "entities": []any{}, "complete": !g.incomplete})
	case path == "cap/catalog.v1/entities/component/default/receipts", path == "cap/catalog.v1/entities/component/default/billing":
		writeJSON(w, 200, map[string]any{"apiVersion": "kigumi/v1", "kind": "Component", "metadata": map[string]any{"name": path[strings.LastIndex(path, "/")+1:], "namespace": "default"},
			"spec": map[string]any{"type": "service", "owner": "group:default/dev"}})
	case strings.HasPrefix(path, "cap/catalog.v1/entities/repository/default/receipts"):
		spec := map[string]any{"type": "git", "url": "https://github.com/acme/receipts", "owner": "group:default/dev", "defaultBranch": "main"}
		if strings.HasSuffix(path, "-image") {
			spec = map[string]any{"type": "oci", "url": "oci://" + name, "owner": "group:default/dev"}
		}
		writeJSON(w, 200, map[string]any{"apiVersion": "kigumi/v1", "kind": "Repository", "metadata": map[string]any{"name": path[strings.LastIndex(path, "/")+1:], "namespace": "default"}, "spec": spec})
	case path == "events":
		var in struct{ Events []struct{ Subject string } }
		json.NewDecoder(r.Body).Decode(&in)
		for _, e := range in.Events {
			g.changed = append(g.changed, e.Subject)
		}
		w.WriteHeader(http.StatusAccepted)
	default:
		writeError(w, 404, "not_found", "no such thing")
	}
}

func (g *rig) do(method, path, who, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+testToken)
	if strings.HasPrefix(path, "/api") {
		r.Header.Set("Content-Type", "application/json")
	}
	if who != "" {
		r.Header.Set(identity.Header, who)
	}
	rec := httptest.NewRecorder()
	contracts.Handler(g.s).ServeHTTP(rec, r)
	return rec
}

func about(k, v string) string {
	return "/api/scan-upload/sboms?" + url.Values{k: {v}}.Encode()
}

func (g *rig) send(who, k, v, body string, code int, says string) {
	g.t.Helper()
	rec := g.do("POST", about(k, v), who, body)
	if rec.Code != code || !strings.Contains(rec.Body.String(), says) {
		g.t.Errorf("%s sends for %s: %d %s, want %d with %q", who, v, rec.Code, rec.Body, code, says)
	}
	if (code == 429 || code == 503) && rec.Header().Get("Retry-After") == "" {
		g.t.Errorf("%d without Retry-After", code)
	}
}

// told is what the plugin tells of subjects, in a line.
func (g *rig) told(kind string, subjects ...string) string {
	g.t.Helper()
	b, _ := json.Marshal(map[string]any{kind: subjects})
	rec := g.do("POST", "/_kigumi/cap/software-source.v1/software/query", "eol", string(b))
	if rec.Code != 200 {
		g.t.Fatalf("query: %d %s", rec.Code, rec.Body)
	}
	var a software.Answer
	json.Unmarshal(rec.Body.Bytes(), &a)
	var out []string
	for _, c := range a.Items {
		s := ""
		for _, p := range c.Software {
			s += p.Name + " " + p.Version + ", "
		}
		out = append(out, s+"by "+c.SentBy)
	}
	for _, f := range a.Failures {
		out = append(out, string(f.Reason)+": "+f.Message)
	}
	return strings.Join(out, "; ")
}

func TestSend(t *testing.T) {
	storetest.Run(t, migrations, func(t *testing.T, env *storetest.Env) {
		g := newRig(t, env.Open(t))
		is := func(got, want string) {
			t.Helper()
			if got != want {
				t.Errorf("%q, want %q", got, want)
			}
		}
		image := name + "@" + digest("a")
		is(g.told("entities", receipts), "")
		is(g.told("images", image), "")
		g.send("ci", "entity", receipts, spdx("php 7.4.33"), 201, `"software":1`)
		is(g.told("entities", receipts), "php 7.4.33, by serviceaccount:default/ci")
		g.send("ci", "entity", "receipts", zipped(spdx("php 8.4.1", "curl 8")), 201, `"countsUntil":"2027-03-30T12:00:00Z"`)
		is(g.told("entities", receipts), "curl 8, php 8.4.1, by serviceaccount:default/ci")
		g.send("ci", "image", image, attested(digest("a"), spdx("node 20")), 201, image)
		is(g.told("images", image, name+"@"+digest("b")), "node 20, by serviceaccount:default/ci")

		// An entity's has to be renewed; an image doesn't change.
		g.now = g.now.AddDate(0, 0, 89)
		is(g.told("entities", receipts), "curl 8, php 8.4.1, by serviceaccount:default/ci")
		g.now = g.now.AddDate(0, 0, 1)
		is(g.told("entities", receipts), "no_software: Its SBOM was last sent more than 90 days ago. Send a new one.")
		is(g.told("images", image), "node 20, by serviceaccount:default/ci")
		g.now = g.now.AddDate(0, 0, 89)
		if err := g.s.tidy(t.Context()); err != nil {
			t.Fatal(err)
		}
		is(g.told("images", image), "node 20, by serviceaccount:default/ci")
		g.now = g.now.AddDate(0, 0, 91)
		if err := g.s.tidy(t.Context()); err != nil {
			t.Fatal(err)
		}
		is(g.told("images", image)+g.told("entities", receipts), "")

		g.send("ci", "entity", receipts, spdx("php 8.4.1"), 201, "")
		if rec := g.do("DELETE", about("entity", receipts), "nobody", ""); rec.Code != 403 {
			t.Errorf("anyone can remove one: %d", rec.Code)
		}
		for _, code := range []int{204, 404} {
			if rec := g.do("DELETE", about("entity", receipts), "ci", ""); rec.Code != code {
				t.Errorf("remove: %d %s, want %d", rec.Code, rec.Body, code)
			}
		}
		is(g.told("entities", receipts), "")
	})
}

func TestWhoMaySend(t *testing.T) {
	g := newRig(t, nil)
	before := len(contracts.AuditEvents())
	doc, image := spdx("php 7.4.33"), name+"@"+digest("a")
	g.send("", "entity", receipts, doc, 401, "sign in")
	g.send("bad", "entity", receipts, doc, 401, "not valid")
	g.send("unsure", "entity", receipts, doc, 503, "try again")
	g.send("ci", "entity", billing, doc, 403, "needs scan-upload.sbom.create on "+billing)
	g.send("scanner", "entity", receipts, doc, 403, "")
	g.send("ci", "entity", "component:default/gone", doc, 404, "isn't in the catalog")
	g.send("ci", "image", image, doc, 201, "")
	g.send("scanner", "image", "nginx@"+digest("a"), doc, 201, "docker.io/library/nginx")
	g.send("nobody", "image", image, doc, 403, "on every Repository")

	// Another team lists the image as its own: neither has it alone.
	g.repos = []string{"mine", "receipts"}
	g.send("ci", "image", image, doc, 403, "on every Repository")
	g.repos = nil
	g.send("ci", "image", image, doc, 403, "on every Repository")
	g.incomplete = true
	g.send("ci", "image", image, doc, 503, "still being read")

	// Both what was kept and what was refused is audited.
	if err := g.s.audit.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, e := range contracts.AuditEvents()[before:] {
		got[fmt.Sprint(e.Type, " ", e.Outcome, " ", e.Reason, " ", e.Data["subject"])] = true
	}
	for _, want := range []string{"success  " + image, "denied forbidden " + image, "denied forbidden " + billing, "denied unauthenticated <nil>", "failure not_found component:default/gone"} {
		if !got["scan-upload.sbom.create "+want] {
			t.Errorf("not audited: %s in %v", want, slices.Collect(maps.Keys(got)))
		}
	}
}

func TestRefused(t *testing.T) {
	g := newRig(t, nil)
	image := name + "@" + digest("a")
	for _, q := range []string{"", "?entity=receipts&image=" + url.QueryEscape(image), "?image=" + name + ":1.0", "?entity=a&entity=b", "?entity=no%20such", "?image=" + strings.Repeat("a", 700)} {
		if rec := g.do("POST", "/api/scan-upload/sboms"+q, "ci", spdx("a 1")); rec.Code != 400 {
			t.Errorf("%.80q: %d %s", q, rec.Code, rec.Body)
		}
	}
	for _, c := range []struct {
		body string
		code int
		says string
	}{
		{"", 422, "unreadable"}, {"{}", 422, "unreadable"}, {"<xml/>", 422, "unreadable"}, {"\x1f\x8bnot gzip", 422, "unreadable"},
		{strings.Repeat("[", 100000), 422, "unreadable"},
		{spdx(), 422, "empty"},
		{attested(digest("b"), spdx("a 1")), 422, "wrong_image"},
		{strings.Repeat(" ", 32<<20+1), 413, "over 32 MiB"},
		{zipped(strings.Repeat(" ", 40<<20)), 413, "over 32 MiB"}, // small on the wire
	} {
		g.send("ci", "image", image, c.body, c.code, c.says)
	}
	if got := g.told("images", image); got != "" {
		t.Errorf("something refused was kept: %s", got)
	}
	g.configure(`{"uploadsPerMinute": 2}`)
	g.now = g.now.Add(time.Hour)
	g.send("ci", "entity", receipts, spdx("a 1"), 201, "")
	g.send("ci", "entity", receipts, spdx("a 1"), 201, "")
	g.send("ci", "entity", receipts, spdx("a 1"), 429, "rate_limited")
	g.now = g.now.Add(time.Minute)
	g.send("ci", "entity", receipts, spdx("a 1"), 201, "")
}

// One name's images can't fill the database: the ones nobody asks about go
// first, and what doesn't fit is refused.
func TestRoom(t *testing.T) {
	storetest.Run(t, migrations, func(t *testing.T, env *storetest.Env) {
		g := newRig(t, env.Open(t))
		g.configure(`{"uploadsPerMinute": 1000}`)
		at := func(i int) string { return name + "@sha256:" + fmt.Sprintf("%064x", i) }
		for i := range maxImages + 5 {
			g.now = g.now.Add(time.Minute)
			g.send("ci", "image", at(i), spdx("a 1"), 201, "")
		}
		var n int
		if err := g.s.db.Row(t.Context(), `SELECT COUNT(*) FROM sboms`, nil, &n); err != nil || n != maxImages {
			t.Errorf("%d kept, %v", n, err)
		}
		if g.told("images", at(4)) != "" || g.told("images", at(5)) == "" {
			t.Error("the wrong ones were dropped")
		}

		c := g.s.cfg.Load()
		full := *c
		if err := g.s.db.Row(t.Context(), `SELECT SUM(size) FROM sboms`, nil, &full.MaxKeptBytes); err != nil {
			t.Fatal(err)
		}
		g.s.cfg.Store(&full)
		g.send("ci", "image", at(200), spdx("a 1"), 429, "take all the room")
		full.MaxKeptBytes += 10
		g.send("scanner", "image", "quay.io/acme/other@"+digest("a"), spdx("a 1"), 503, "no room for more")
		if n := g.told("images", at(104)); n == "" {
			t.Error("a refused one took the place of another")
		}
	})
}

// A sender has two places of the four, so that one can't keep the others
// waiting.
func TestSlots(t *testing.T) {
	l := &slots{all: make(chan struct{}, uploadsAtOnce), of: map[string]int{}}
	var back []func()
	for _, who := range []string{"a", "a", "b", "b"} {
		r, no := l.take(t.Context(), who)
		if no != nil {
			t.Fatal(no)
		}
		back = append(back, r)
	}
	if _, no := l.take(t.Context(), "a"); no == nil || no.status != 429 {
		t.Errorf("a third: %v", no)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, no := l.take(ctx, "c"); no == nil || no.status != 503 {
		t.Errorf("a fifth: %v", no)
	}
	for _, r := range back {
		r()
	}
	if len(l.all) != 0 || len(l.of) != 0 {
		t.Errorf("left: %d %v", len(l.all), l.of)
	}
}

// Text that people see comes through as text, without what no name has.
func TestNothingIsTrusted(t *testing.T) {
	g := newRig(t, nil)
	g.send("ci", "entity", receipts, `{"bomFormat": "CycloneDX", "specVersion": "1.6", "metadata": {"timestamp": "2099-01-01T00:00:00Z"},
		"components": [{"type": "library", "name": "<script>alert(1)</script>", "version": "1", "purl": "javascript:alert(1)"}]}`, 201, `"observedAt":"2026-12-30T12:00:00Z"`)
	b, _ := json.Marshal(map[string]any{"entities": []string{receipts}})
	rec := g.do("POST", "/_kigumi/cap/software-source.v1/software/query", "eol", string(b))
	if strings.Contains(rec.Body.String(), "javascript:") || strings.Contains(rec.Body.String(), "<script>") {
		t.Errorf("answered as it came: %s", rec.Body)
	}
}

func TestConfig(t *testing.T) {
	for _, bad := range []string{`{"uploadsPerMinute": 0}`, `{"uploadsPerMinute": 10001}`, `{"maxKeptBytes": 1}`, `{"renewDays": 0}`, `{"renewDays": 731}`, `{"scanDays": 0}`, `{"scanDays": 731}`, `{"other": 1}`, `[]`} {
		if _, err := parseConfig([]byte(bad)); err == nil {
			t.Errorf("%s was taken", bad)
		}
	}
	g := newRig(t, nil)
	for path, code := range map[string]int{"/_kigumi/health": 200, "/_kigumi/metrics": 200, "/_kigumi/manifest": 200, "/api/scan-upload/openapi.yml": 200, "/api/scan-upload/other": 404, "/api/scan-upload/sboms": 401, "/api/scan-upload/scans": 401} {
		if rec := g.do("GET", path, "", ""); rec.Code != code {
			t.Errorf("%s: %d", path, rec.Code)
		}
	}
	rec := httptest.NewRecorder()
	g.s.ServeHTTP(rec, httptest.NewRequest("POST", about("entity", receipts), nil))
	if rec.Code != 401 {
		t.Errorf("without core's token: %d", rec.Code)
	}
}

func TestOutages(t *testing.T) {
	g := newRig(t, nil)
	g.configure(`{"uploadsPerMinute": 1000}`)
	faults, core := coretest.Break(t, contracts, g.core.URL)
	g.s.catalog.Core, g.s.authz.Core = core, core
	send := func() *http.Request {
		r := httptest.NewRequest("POST", about("entity", receipts), strings.NewReader(spdx("a 1")))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set(identity.Header, "ci")
		return r
	}
	coretest.Outages(t, contracts, g.s, faults, map[string]plugintest.Outage{
		"catalog.v1":    {Request: send},
		"permission.v1": {Request: send, Before: g.s.authz.Reset},
	})
}

func FuzzSend(f *testing.F) {
	for _, s := range []string{spdx("a 1"), zipped(spdx("a 1")), attested(digest("a"), spdx("a 1")), `{"bomFormat":"CycloneDX","specVersion":"1.6","components":[{"name":"a","components":[{"name":"b"}]}]}`,
		cdx("trivy", today, "CVE-2026-0001"), sarif("gosec", "G101")} {
		f.Add([]byte(s))
	}
	db, err := store.Open(context.Background(), store.Options{DataDir: f.TempDir(), Migrations: migrations})
	if err != nil {
		f.Fatal(err)
	}
	f.Cleanup(func() { db.Close() })
	s := newServer("", testToken, "http://127.0.0.1:1", db)
	s.applyConfig([]byte(`{}`))
	f.Fuzz(func(t *testing.T, body []byte) {
		r := httptest.NewRequest("POST", "/", bytes.NewReader(body))
		k, no := s.receive(httptest.NewRecorder(), r, sender{sub: "serviceaccount:default/ci"}, &subject{name: receipts, place: receipts, entity: receipts}, map[string]any{})
		if (k == nil) == (no == nil) {
			t.Fatal("neither kept nor refused")
		}
		if no != nil && no.status >= 500 {
			t.Fatalf("%v", no)
		}
		// The same file as a scan, with its list of software.
		r = httptest.NewRequest("POST", "/", bytes.NewReader(body))
		got, no := s.receiveScan(httptest.NewRecorder(), r, sender{sub: "serviceaccount:default/ci"}, &subject{name: receipts, place: receipts, entity: receipts}, aboutScan{sbom: true, kinds: findings.Kinds}, map[string]any{})
		if (got == nil) == (no == nil) || no != nil && no.status >= 500 {
			t.Fatalf("as a scan: %v", no)
		}
	})
}
