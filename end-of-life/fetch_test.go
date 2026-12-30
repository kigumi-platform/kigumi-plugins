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

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store/storetest"
)

// site is a source of dates.
type site struct {
	*httptest.Server
	ca     string
	status atomic.Int64
	keep   atomic.Int64 // how many products it has, 0 for all
	major  atomic.Int64
	asked  atomic.Int64
	full   atomic.Int64 // answers with a body
	agent  atomic.Value
	etag   atomic.Value
}

func newSite(t *testing.T) *site {
	t.Helper()
	all := unzipped(t, "testdata/dates.json.gz")
	w := &site{}
	w.major.Store(1)
	w.etag.Store(`"a"`)
	w.Server = httptest.NewTLSServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		w.asked.Add(1)
		w.agent.Store(r.UserAgent())
		if st := int(w.status.Load()); st != 0 {
			rw.Header().Set("Retry-After", "7200")
			rw.WriteHeader(st)
			return
		}
		rw.Header().Set("ETag", w.etag.Load().(string))
		if r.Header.Get("If-None-Match") == w.etag.Load().(string) {
			rw.WriteHeader(http.StatusNotModified)
			return
		}
		var doc map[string]any
		json.Unmarshal(all, &doc)
		if n := int(w.keep.Load()); n > 0 {
			doc["result"] = doc["result"].([]any)[:n]
		}
		doc["schema_version"] = fmt.Sprintf("%d.0.0", w.major.Load())
		w.full.Add(1)
		json.NewEncoder(rw).Encode(doc)
	}))
	t.Cleanup(w.Close)
	w.ca = filepath.Join(t.TempDir(), "ca.pem")
	b := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: w.Certificate().Raw})
	if err := os.WriteFile(w.ca, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return w
}

func (w *site) config() string {
	return fmt.Sprintf(`{"globalNamespaces": ["kigumi-system"], "dates": {"url": {"address": %q, "caFile": %q}}}`, w.URL, w.ca)
}

// replicas starts replicas of a plugin. With SQLite they share the
// database, since only one can open the file.
func replicas(t *testing.T, env *storetest.Env) func(cfg string) *server {
	t.Helper()
	db := env.Open(t)
	return func(cfg string) *server {
		t.Helper()
		if env.Engine == store.Postgres {
			return replica(t, env.Open(t), cfg)
		}
		return replica(t, db, cfg)
	}
}

func replica(t *testing.T, db *store.DB, cfg string) *server {
	t.Helper()
	s := newServer(testToken, db)
	if err := s.applyConfig([]byte(cfg)); err != nil {
		t.Fatal(err)
	}
	return s
}

func (s *server) condition(typ string) health.Condition {
	for _, c := range s.health.List() {
		if c.Type == typ {
			return c
		}
	}
	return health.Condition{}
}

// What one replica reads, all use, and keep while the source fails.
func TestReadSource(t *testing.T) {
	storetest.Run(t, migrations, func(t *testing.T, env *storetest.Env) {
		ctx := context.Background()
		w := newSite(t)
		start := replicas(t, env)
		a, b := start(w.config()), start(w.config())
		var ahead atomic.Int64
		now := func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
		a.now, b.now = now, now
		read := func() (time.Duration, error) {
			wait, err := a.readSource(ctx, &a.config().Dates)
			a.takeDates(ctx)
			b.takeDates(ctx)
			return wait, err
		}
		b.takeDates(ctx)
		if c := b.condition(condDates); c.Status != health.Unknown {
			t.Errorf("before the first read: %+v", c)
		}

		w.status.Store(503)
		if wait, err := read(); err == nil || wait != 2*time.Hour {
			t.Errorf("a source that is away: wait %v, %v", wait, err)
		}
		if c := b.condition(condDates); c.Status != health.False || c.Reason != "NoDates" || !strings.Contains(c.Message, "503") {
			t.Errorf("without dates: %+v", c)
		}

		w.status.Store(0)
		if _, err := read(); err != nil {
			t.Fatal(err)
		}
		all := len(testDates(t).Products)
		if n := len(b.dates.Load().Products); n != all || b.dates.Load().byName["php"] == nil {
			t.Fatalf("the other replica has %d kinds of software, want %d", n, all)
		}
		if c := b.condition(condDates); c.Status != health.True {
			t.Errorf("with dates: %+v", c)
		}
		if w.agent.Load() != "kigumi" {
			t.Errorf("the source is told %q", w.agent.Load())
		}

		if _, err := read(); err != nil || w.full.Load() != 1 {
			t.Errorf("the same dates were downloaded again (%d times), %v", w.full.Load(), err)
		}

		// Far fewer, or in a form that isn't known, are refused.
		w.etag.Store(`"b"`)
		w.keep.Store(int64(all / 2))
		if _, err := read(); err == nil || !strings.Contains(err.Error(), "incomplete") {
			t.Errorf("half the software was taken: %v", err)
		}
		w.keep.Store(0)
		w.major.Store(2)
		if _, err := read(); err == nil {
			t.Error("another major version was taken")
		}
		if n := len(b.dates.Load().Products); n != all {
			t.Errorf("%d kinds of software are left, want %d", n, all)
		}
		if c := b.condition(condDates); c.Status != health.True {
			t.Errorf("a failure is told at once: %+v", c)
		}
		ahead.Store(int64(8 * 24 * time.Hour))
		b.takeDates(ctx)
		if c := b.condition(condDates); c.Status != health.False || c.Reason != "Old" || c.Severity != health.SeverityWarning {
			t.Errorf("after eight days: %+v", c)
		}

		w.major.Store(1)
		w.keep.Store(int64(all)) // the file has one more, of a category that is left out
		if _, err := read(); err != nil {
			t.Fatal(err)
		}
		if n := len(b.dates.Load().Products); n != all-1 {
			t.Errorf("%d kinds of software, want the newer %d", n, all-1)
		}

		// A replica that starts has them without asking the source.
		asked := w.asked.Load()
		c := start(w.config())
		c.takeDates(ctx)
		if len(c.dates.Load().Products) != all-1 || w.asked.Load() != asked {
			t.Error("a new replica doesn't use what the database has")
		}
		if err := c.applyConfig([]byte(`{"dates": {"source": "off"}}`)); err != nil {
			t.Fatal(err)
		}
		c.takeDates(ctx)
		if len(c.dates.Load().Products) != 0 || c.condition(condDates).Type != "" {
			t.Error("source off keeps the dates")
		}
		if err := c.applyConfig([]byte(w.config())); err != nil {
			t.Fatal(err)
		}
		if c.takeDates(ctx); len(c.dates.Load().Products) != all-1 {
			t.Error("the dates aren't back")
		}
	})
}

func TestReadFile(t *testing.T) {
	storetest.Run(t, migrations, func(t *testing.T, env *storetest.Env) {
		ctx := context.Background()
		path := filepath.Join(t.TempDir(), "dates.json")
		s := replica(t, env.Open(t), fmt.Sprintf(`{"dates": {"source": "file", "file": {"path": %q}}}`, path))
		if _, err := s.readSource(ctx, &s.config().Dates); err == nil {
			t.Fatal("a file that isn't there was read")
		}
		if err := os.WriteFile(path, unzipped(t, "testdata/dates.json.gz"), 0o600); err != nil {
			t.Fatal(err)
		}
		read := func() int64 {
			if _, err := s.readSource(ctx, &s.config().Dates); err != nil {
				t.Fatal(err)
			}
			s.takeDates(ctx)
			return s.usedDates.Load()
		}
		first := read()
		if first == 0 || s.dates.Load().byName["php"] == nil {
			t.Fatal("the file isn't used")
		}
		if again := read(); again != first {
			t.Error("the same file counts as new dates")
		}
	})
}

// The plugin reads the dates by itself once it runs.
func TestRunReadsDates(t *testing.T) {
	old := stepEvery
	stepEvery = 10 * time.Millisecond
	w := newSite(t)
	h := newHarness(t)
	h.s.setDates(noDates())
	if err := h.s.applyConfig([]byte(w.config())); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { h.s.run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done; stepEvery = old })
	for end := time.Now().Add(10 * time.Second); h.s.dates.Load().byName["php"] == nil; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("no dates after 10 seconds")
		}
	}
	time.Sleep(100 * time.Millisecond)
	if n := w.asked.Load(); n != 1 {
		t.Errorf("the source was asked %d times", n)
	}
}

func TestRedirectKeepsTLS(t *testing.T) {
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("asked without TLS") }))
	defer plain.Close()
	w := newSite(t)
	w.Config.Handler = http.RedirectHandler(plain.URL, http.StatusFound)
	h := newHarness(t)
	if err := h.s.applyConfig([]byte(w.config())); err != nil {
		t.Fatal(err)
	}
	if _, err := h.s.readSource(context.Background(), &h.s.config().Dates); err == nil {
		t.Error("the redirect was followed")
	}
}

// Whatever a source answers, reading it ends in dates or an error.
func FuzzReadDates(f *testing.F) {
	f.Add(`{"schema_version": "1.2.1", "result": [{"name": "php", "label": "PHP", "category": "lang", "releases": [{"name": "8.4"}]}]}`)
	f.Add(`{"schema_version": "1", "result": null}`)
	f.Fuzz(func(t *testing.T, in string) {
		d, err := readDates(strings.NewReader(in))
		if err != nil {
			return
		}
		b, err := packDates(d)
		if err != nil {
			t.Fatal(err)
		}
		if again, err := unpackDates(b); err != nil || len(again.Products) != len(d.Products) {
			t.Fatalf("not the same after the database: %v", err)
		}
		for i := range d.Products {
			p := d.Products[i]
			for _, r := range p.Releases {
				supportOf(p, releaseOf(p, r.Name), r.Name, nil, today, 90)
			}
		}
	})
}
