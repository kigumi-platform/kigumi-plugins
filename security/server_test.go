package main

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/coretest"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/findings"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/running"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store/storetest"
	"kigumi.sadman.xyz/kigumi/spec/plugintest"
)

func TestProtocol(t *testing.T) {
	s := newServer(testToken, storeOf(t))
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest("GET", "/_kigumi/manifest", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("without a token: %d", rec.Code)
	}
	for _, path := range []string{"/_kigumi/manifest", "/_kigumi/metrics", "/_kigumi/cap/fact-source.v1/facts", "/_kigumi/cap/entity-validator.v1/kinds"} {
		if rec := call(s, "GET", path, ""); rec.Code != 200 {
			t.Errorf("%s: %d %s", path, rec.Code, rec.Body)
		}
	}
	if rec := call(s, "PUT", "/_kigumi/config", `{"scanWithin": 3}`); rec.Code != http.StatusNoContent || *s.config().ScanWithin != 3 {
		t.Errorf("config: %d %s", rec.Code, rec.Body)
	}
	if rec := call(s, "GET", "/_kigumi/health", ""); rec.Code != 200 {
		t.Errorf("health: %d %s", rec.Code, rec.Body)
	}
	if rec := call(s, "PUT", "/_kigumi/config", `{"scanWithin": 0}`); rec.Code != http.StatusBadRequest || *s.config().ScanWithin != 3 {
		t.Errorf("a wrong config: %d %s", rec.Code, rec.Body)
	}
}

func TestConfig(t *testing.T) {
	c, err := parseConfig([]byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if c.within() != [4]int{plan: 90, fixSoon: 30, fixNow: 7} || *c.Levels.FixSoon.Likely != 0.1 || len(c.Levels.FixSoon.Severities) != 1 || c.KEV.URL.Address != publicKEV || c.EPSS.URL.Address != publicEPSS {
		t.Errorf("without any: %+v", c)
	}
	if c, err := parseConfig([]byte(`{"levels": {"fixSoon": {"severities": []}}}`)); err != nil || len(c.Levels.FixSoon.Severities) != 0 {
		t.Errorf("no severities: %v", err)
	}
	for raw, field := range map[string]string{
		`{"x": 1}`:                                   `"x"`,
		`{"globalNamespaces": ["default"]}`:          "globalNamespaces[0]",
		`{"globalNamespaces": ["A b"]}`:              "globalNamespaces[0]",
		`{"acceptance": {"maxDays": {"fixNow": 0}}}`: "acceptance.maxDays.fixNow",
		`{"acceptance": {"platformOnly": ["now"]}}`:  "acceptance.platformOnly[0]",
		`{} {}`:                              "trailing",
		`{"kev": {"source": "ftp"}}`:         "kev.source",
		`{"kev": {"source": "file"}}`:        "kev.file.path",
		`{"epss": {"file": {"path": "/x"}}}`: "epss.file",
		`{"epss": {"source": "off", "url": {"address": "https://x.example.com"}}}`: "epss.url",
		`{"kev": {"url": {"address": "http://x.example.com"}}}`:                    "kev.url.address",
		`{"notify": {"topics": ["news"]}}`:                                         "notify.topics[0]",
		`{"scanWithin": 0}`:                                                        "scanWithin",
		`{"maxAgeDays": 366}`:                                                      "maxAgeDays",
		`{"fixWithin": {"plan": 0}}`:                                               "fixWithin.plan",
		`{"fixWithin": {"fixNow": 31}}`:                                            "fixWithin",
		`{"levels": {"fixSoon": {"likely": 0}}}`:                                   "levels.fixSoon.likely",
		`{"levels": {"fixSoon": {"likely": 1.1}}}`:                                 "levels.fixSoon.likely",
		`{"levels": {"fixSoon": {"severities": ["bad"]}}}`:                         "levels.fixSoon.severities[0]",
		`{"levels": {"fixSoon": {"severities": ["high", "high"]}}}`:                "levels.fixSoon.severities[1]",
	} {
		if _, err := parseConfig([]byte(raw)); err == nil || !strings.Contains(err.Error(), field) {
			t.Errorf("%s: %v, want an error about %s", raw, err, field)
		}
	}
}

func TestMetricsDocumented(t *testing.T) {
	b, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	missing, extra := metrics.Undocumented(newServer(testToken, storeOf(t)).metrics.reg, string(b))
	if len(missing)+len(extra) > 0 {
		t.Errorf("README.md: no row for %v; a row but no metric for %v", missing, extra)
	}
	for _, f := range offeredFacts() {
		if !strings.Contains(string(b), "| `"+f.Name+"` |") {
			t.Errorf("README.md has no row for the fact %s", f.Name)
		}
	}
}

// What was known is answered whatever is down.
func TestOutages(t *testing.T) {
	defer func(d time.Duration) { running.AskFor = d }(running.AskFor)
	running.AskFor = time.Second
	w := newTestWorld(t, storeOf(t), owned()...)
	image := imageName + "@" + digest("a")
	w.deploy(prod, "1.0", digest("a"))
	w.scan("scans", image, vulnerabilities, vuln("CVE-2026-1000", findings.Critical, "a@1"))
	w.step()
	w.s.catalog.HTTP.Timeout = time.Second
	faults, url := coretest.Break(t, contracts, w.url)
	w.s.setCore(url)
	stands := plugintest.Outage{
		Request: func() *http.Request {
			return httptest.NewRequest("POST", "/_kigumi/cap/fact-source.v1/facts/query", strings.NewReader(`{"entities": ["`+web+`"], "facts": ["security.scanned", "security.fixSoon"]}`))
		},
		Before: func() {
			w.e.asked = time.Time{}
			w.deploy(prod, "1.0", digest("a"))
			// Without a scan of its own the registry is asked too.
			delete(w.found["scans"], image)
			w.s.pending.Image(image)
			w.s.pending.Entity(web)
			w.e.step(t.Context()) // it reports what it can't do in the health
			w.found["scans"][image] = findings.Item{Scans: []findings.Scan{{ID: "s", Tool: "scans", Kinds: vulnerabilities, ObservedAt: w.now}}, Findings: []findings.Finding{func() findings.Finding {
				f := vuln("CVE-2026-1000", findings.Critical, "a@1")
				f.Scan = "s"
				return f
			}()}}
			w.s.pending.Image(image)
			w.e.step(t.Context())
		},
	}
	check := plugintest.Outage{Before: w.s.authz.Reset, Request: func() *http.Request {
		b, _ := json.Marshal(map[string]any{"mode": "check", "entities": []any{accepts("a", "default", nil)}})
		r := httptest.NewRequest("POST", "/_kigumi/cap/entity-validator.v1/validate", strings.NewReader(string(b)))
		r.Header.Set("X-Kigumi-Identity", "alice")
		return r
	}}
	coretest.Outages(t, contracts, w.s, faults, map[string]plugintest.Outage{
		"permission.v1": check,
		notifyCapability: {Request: stands.Request, Before: func() {
			(&teller{s: w.s}).send(t.Context(), message{to: "group:default/shop", topic: topicNew, title: "x", severity: "info", dedupe: "x"})
		}},
		"catalog.v1": stands, running.Deployments: stands, running.Registry: stands, findings.Capability: stands,
	})
}

// site is a source of the lists.
type site struct {
	*httptest.Server
	ca     string
	status atomic.Int64
	body   atomic.Value
	asked  atomic.Int64
	seen   atomic.Value
}

func newSite(t *testing.T, body string) *site {
	t.Helper()
	w := &site{}
	w.body.Store(body)
	w.Server = httptest.NewTLSServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		w.asked.Add(1)
		w.seen.Store(r.UserAgent() + r.URL.RawQuery)
		if st := int(w.status.Load()); st != 0 {
			rw.Header().Set("Retry-After", "7200")
			rw.WriteHeader(st)
			return
		}
		body := w.body.Load().(string)
		etag := fmt.Sprintf(`"%d"`, len(body))
		rw.Header().Set("ETag", etag)
		if r.Header.Get("If-None-Match") == etag {
			rw.WriteHeader(http.StatusNotModified)
			return
		}
		fmt.Fprint(rw, body)
	}))
	t.Cleanup(w.Close)
	w.ca = filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(w.ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: w.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	return w
}

func manyScores(n int) string {
	var b strings.Builder
	b.WriteString("cve,epss,percentile\n")
	for i := range n {
		fmt.Fprintf(&b, "CVE-2026-%05d,0.5,0.9\n", i+1)
	}
	return b.String()
}

// What one replica reads all use, and keep while the source fails.
func TestReadList(t *testing.T) {
	onEach(t, func(t *testing.T, env *storetest.Env) {
		ctx := context.Background()
		w := newSite(t, manyScores(100))
		db := env.Open(t)
		now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
		start := func(cfg string) *server {
			s := newServer(testToken, db)
			s.now = func() time.Time { return now }
			if err := s.applyConfig([]byte(cfg)); err != nil {
				t.Fatal(err)
			}
			return s
		}
		cfg := fmt.Sprintf(`{"kev": {"source": "off"}, "epss": {"url": {"address": %q, "caFile": %q}}}`, w.URL, w.ca)
		a, b := start(cfg), start(cfg)
		read := func() (time.Duration, error) {
			wait, err := a.readList(ctx, listEPSS, &a.config().EPSS)
			a.takeLists(ctx)
			b.takeLists(ctx)
			return wait, err
		}
		condition := func() health.Condition { c, _ := b.health.Get(condLists); return c }
		entries := func(s *server) int {
			if l := s.lists.Load().epss; l != nil {
				return len(l.ids)
			}
			return 0
		}
		b.takeLists(ctx)
		if c := condition(); c.Status != health.Unknown || b.listsTried.Load() {
			t.Errorf("before the first read: %+v", c)
		}
		w.status.Store(503)
		if wait, err := read(); err == nil || wait != 2*time.Hour {
			t.Errorf("a source that is away: wait %v, %v", wait, err)
		}
		if c := condition(); c.Status != health.False || c.Reason != "NoList" || !strings.Contains(c.Message, "503") || !b.listsTried.Load() {
			t.Errorf("without a list: %+v", c)
		}
		w.status.Store(0)
		for range 2 {
			if _, err := read(); err != nil || entries(b) != 100 || condition().Status != health.True {
				t.Fatalf("the other replica has %d, %+v, %v", entries(b), condition(), err)
			}
		}
		if w.seen.Load() != "kigumi" {
			t.Errorf("the source is told %q", w.seen.Load())
		}
		w.body.Store(manyScores(89))
		if _, err := read(); err == nil || !strings.Contains(err.Error(), "incomplete") || entries(b) != 100 {
			t.Errorf("a list with far fewer: %d, %v", entries(b), err)
		}
		w.body.Store("<html>Sign in to the proxy</html>")
		if _, err := read(); err == nil || entries(b) != 100 || condition().Status != health.True {
			t.Errorf("a page: %d, %v, %+v", entries(b), err, condition())
		}
		now = now.Add(8 * 24 * time.Hour)
		b.takeLists(ctx)
		if c := condition(); c.Status != health.False || c.Reason != "Old" || c.Severity != health.SeverityWarning {
			t.Errorf("after eight days: %+v", c)
		}
		w.body.Store(manyScores(91))
		if _, err := read(); err != nil || entries(b) != 91 {
			t.Errorf("a newer one: %d, %v", entries(b), err)
		}
		// A replica that starts has it without asking, and off drops it.
		asked := w.asked.Load()
		c := start(cfg)
		if c.takeLists(ctx); entries(c) != 91 || w.asked.Load() != asked {
			t.Error("a new replica doesn't use what the database has")
		}
		if err := c.applyConfig([]byte(`{"kev": {"source": "off"}, "epss": {"source": "off"}}`)); err != nil {
			t.Fatal(err)
		}
		if c.takeLists(ctx); entries(c) != 0 || !c.listsTried.Load() {
			t.Error("source off keeps the list")
		}
	})
}

func TestReadFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kev.json")
	s := newServer(testToken, storeOf(t))
	if err := s.applyConfig([]byte(fmt.Sprintf(`{"kev": {"source": "file", "file": {"path": %q}}, "epss": {"source": "off"}}`, path))); err != nil {
		t.Fatal(err)
	}
	if _, err := s.readList(t.Context(), listKEV, &s.config().KEV); err == nil {
		t.Error("no file is fine")
	}
	if err := os.WriteFile(path, []byte(someKEV), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.readList(t.Context(), listKEV, &s.config().KEV); err != nil {
		t.Fatal(err)
	}
	if s.takeLists(t.Context()); len(s.lists.Load().kev) != 2 {
		t.Errorf("%d entries", len(s.lists.Load().kev))
	}
}
