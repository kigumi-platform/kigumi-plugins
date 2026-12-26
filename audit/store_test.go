package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	records "kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store/storetest"
)

// replica is another copy of wd's plugin, on the same database.
func (wd *world) replica(opts records.Options) *world {
	wd.t.Helper()
	other := &world{t: wd.t, core: wd.core, s: newServer(testToken)}
	other.s.store = openAt(wd.t, opts)
	other.s.connect(wd.core.srv.URL)
	go other.s.audit.Run(wd.t.Context())
	if rec := other.call("PUT", "/_kigumi/config", "", `{}`); rec.Code != http.StatusNoContent {
		wd.t.Fatalf("config: %d %s", rec.Code, rec.Body)
	}
	return other
}

// Replicas share the store: a batch core sends to both is kept once, what
// one hides the other hides at once, and a broken chain shows on both.
func TestReplicas(t *testing.T) {
	opts := records.Options{Migrations: migrations, URL: storetest.Schema(t)}
	one := &world{t: t, core: newFakeCore(t)}
	one = one.replica(opts)
	two := one.replica(opts)
	c := newChain("kigumi-0")
	var raws []json.RawMessage
	for range 250 {
		raws = append(raws, c.write(ev{typ: "a.b.c", actor: bob, ip: "192.0.2.7"}))
	}
	b := c.batch(raws...)
	var wg sync.WaitGroup
	for _, wd := range []*world{one, two, one, two} {
		wg.Go(func() {
			if rec := wd.send(b); rec.Code != http.StatusNoContent {
				t.Errorf("batch: %d %s", rec.Code, rec.Body)
			}
		})
	}
	wg.Wait()
	if n, _, err := one.s.store.size(t.Context()); n != 250 || err != nil {
		t.Fatalf("%d events, %v", n, err)
	}
	if n, err := two.s.store.problems(t.Context()); n != 0 || err != nil {
		t.Errorf("%d problems, %v", n, err)
	}

	hides := func(wd *world, v string) bool {
		rec := wd.call("GET", "/api/audit/events?since=10000h", alice, "")
		return rec.Code == http.StatusOK && !strings.Contains(rec.Body.String(), v)
	}
	if hides(two, bob) {
		t.Fatal("bob is hidden before a restriction")
	}
	restrict(t, one, `{"subject":"`+bob+`","reason":"DSR-42","confirm":"`+bob+`"}`)
	if !hides(two, bob) || !hides(two, "192.0.2.7") {
		t.Error("the other replica shows bob")
	}
	// A value of theirs one replica takes later, the other hides too.
	one.send(c.batch(c.write(ev{typ: "a.b.c", actor: bob, ip: "198.51.100.9", at: time.Now().Add(-time.Hour)})))
	if !hides(two, "198.51.100.9") {
		t.Error("the other replica shows bob's new address")
	}

	two.s.checkChains(t.Context())
	one.send(newChain("kigumi-0").batch(newChain("kigumi-0").write(ev{typ: "x.y.z"})))
	two.s.checkChains(t.Context())
	if cond, _ := two.s.health.Get(condChain); cond.Status != "False" {
		t.Errorf("the other replica's chain: %+v", cond)
	}
}

// A page read while others write never shows an event whose number is past
// one still to come: live reading goes on from the newest it saw.
func TestTailMissesNothing(t *testing.T) {
	onBoth(t, func(t *testing.T) {
		st := openStore(t)
		const each, chains = 40, 3
		var wg sync.WaitGroup
		for i := range chains {
			c := newChain("kigumi-" + string(rune('a'+i)))
			wg.Go(func() {
				for range each {
					if _, err := st.ingest(t.Context(), c.batch(c.write(ev{typ: "a.b.c"}))); err != nil {
						t.Error(err)
					}
				}
			})
		}
		done := make(chan struct{})
		go func() { wg.Wait(); close(done) }()
		seen, last := 0, int64(0)
		for ended := false; ; {
			rows, _, next, err := st.query(t.Context(), filter{Tail: true, After: last, Limit: 100})
			if err != nil {
				t.Fatal(err)
			}
			seen, last = seen+len(rows), next
			if ended && len(rows) == 0 {
				break
			}
			select {
			case <-done:
				ended = true
			default:
			}
		}
		if seen != each*chains {
			t.Errorf("saw %d events of %d", seen, each*chains)
		}
	})
}

// Exports and pruning read and delete a part at a time, and miss nothing.
func TestParts(t *testing.T) {
	page, batch := exportPage, pruneBatch
	exportPage, pruneBatch = 7, 7
	defer func() { exportPage, pruneBatch = page, batch }()
	onBoth(t, func(t *testing.T) {
		wd := newWorld(t)
		old := time.Now().AddDate(0, 0, -100)
		for _, instance := range []string{"kigumi-1", "kigumi-0"} {
			c := newChain(instance)
			var raws []json.RawMessage
			for i := range 230 {
				e := ev{typ: "a.b.c", actor: bob}
				if i < 100 {
					e.at = old
				}
				raws = append(raws, c.write(e))
			}
			wd.send(c.batch(raws...))
		}
		var got []uint64
		instances := ""
		if err := wd.s.store.pages(t.Context(), filter{Actor: bob}, func(rows []row) error {
			for _, r := range rows {
				got = append(got, r.Seq)
				if !strings.HasSuffix(instances, r.Instance) {
					instances += r.Instance
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if len(got) != 460 || !slices.IsSorted(got[:230]) || !slices.IsSorted(got[230:]) || instances != "kigumi-0kigumi-1" {
			t.Errorf("%d events, instances %s", len(got), instances)
		}
		if n, err := wd.s.store.prune(t.Context(), time.Now(), retention{days: 90}); n != 200 || err != nil {
			t.Errorf("pruned %d, %v", n, err)
		}
		if n, bytes, err := wd.s.store.size(t.Context()); n != 260 || bytes == 0 || err != nil {
			t.Errorf("%d events, %d bytes, %v", n, bytes, err)
		}
	})
}

// A group set goes with the last event of someone in it.
func TestGroupSetsPruned(t *testing.T) {
	onBoth(t, func(t *testing.T) {
		st := openStore(t)
		c := newChain("kigumi-0")
		if _, err := st.ingest(t.Context(), c.batch(c.write(ev{typ: "a.b.c", group: "group:default/old", at: time.Now().AddDate(0, 0, -100), actor: bob}),
			c.write(ev{typ: "a.b.c", group: "group:default/web", actor: bob}))); err != nil {
			t.Fatal(err)
		}
		if _, err := st.prune(t.Context(), time.Now(), retention{days: 90}); err != nil {
			t.Fatal(err)
		}
		var names string
		if err := st.db.Row(t.Context(), `SELECT MAX(name) || MIN(name) FROM group_sets`, nil, &names); err != nil || names != "group:default/webgroup:default/web" {
			t.Errorf("kept %q, %v", names, err)
		}
	})
}

// Groups are matched exactly, and text no database takes is kept as near
// as can be, with the line as core wrote it.
func TestOddText(t *testing.T) {
	onBoth(t, func(t *testing.T) {
		wd := newWorld(t)
		c := newChain("kigumi-0")
		raw := c.write(ev{typ: "a.b.c", actor: bob, group: "group:default/Pay_ments", ua: "curl\x00/1"})
		if rec := wd.send(c.batch(raw)); rec.Code != http.StatusNoContent {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		for g, want := range map[string]int{"group:default/Pay_ments": 1, "group:default/pay_ments": 0, "group:default/PayXments": 0, "group:default/Pay": 0} {
			rows, _, _, err := wd.s.store.query(t.Context(), filter{Group: g, Limit: 5})
			if err != nil || len(rows) != want {
				t.Errorf("%s: %d events, %v", g, len(rows), err)
			}
			if len(rows) == 1 && rows[0].Raw != string(raw) {
				t.Errorf("kept as %s", rows[0].Raw)
			}
		}
	})
}

// An export the store fails halfway is cut off, not ended as if whole; one
// it can't begin is an error.
func TestExportCutOff(t *testing.T) {
	page := exportPage
	exportPage = 2
	defer func() { exportPage = page }()
	wd := newWorld(t)
	c := newChain("kigumi-0")
	wd.send(c.batch(c.write(ev{typ: "a.b.c"}), c.write(ev{typ: "a.b.c"}), c.write(ev{typ: "a.b.c"})))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		wd.s.ServeHTTP(&closing{ResponseWriter: w, st: wd.s.store}, r)
	}))
	defer srv.Close()
	req, _ := http.NewRequest("GET", srv.URL+"/api/audit/export?since=10000h", nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("X-Forwarded-Prefix", defaultPrefix)
	req.Header.Set("X-Kigumi-Identity", wd.core.identity(alice, false))
	resp, err := http.DefaultClient.Do(req)
	if err == nil {
		defer resp.Body.Close()
		buf := make([]byte, 1<<20)
		for err == nil {
			_, err = resp.Body.Read(buf)
		}
	}
	if err == nil || err.Error() == "EOF" {
		t.Errorf("the export ended as if whole: %v", err)
	}
	if rec := wd.call("GET", "/api/audit/export?since=10000h", alice, ""); rec.Code < 500 {
		t.Errorf("an export without a store: %d", rec.Code)
	}
}

// closing closes the store once something of the answer is written.
type closing struct {
	http.ResponseWriter
	st *store
}

func (c *closing) Write(b []byte) (int, error) {
	c.st.Close()
	return c.ResponseWriter.Write(b)
}

// While the database is away, reads and batches answer 503, and nothing is
// taken for empty.
func TestStoreAway(t *testing.T) {
	wd := &world{t: t, core: newFakeCore(t)}
	wd = wd.replica(records.Options{Migrations: migrations, URL: "postgres://nobody:x@127.0.0.1:1/none?connect_timeout=1"})
	c := newChain("kigumi-0")
	if rec := wd.send(c.batch(c.write(ev{typ: "a.b.c"}))); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("batch: %d %s", rec.Code, rec.Body)
	}
	for _, p := range []string{"/events", "/types", "/status", "/export", "/restrictions", "/events/kigumi-0/1"} {
		rec := wd.call("GET", "/api/audit"+p, alice, "")
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "store_unavailable") {
			t.Errorf("%s: %d %s", p, rec.Code, rec.Body)
		}
	}
	if rec := wd.call("GET", "/_kigumi/health", "", ""); rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), records.StoreReady) {
		t.Errorf("health: %d %s", rec.Code, rec.Body)
	}
}

// What the trail took is not recorded again when the transaction runs
// again.
func TestRecordedOnce(t *testing.T) {
	n := 0
	rec := once(func() error {
		if n++; n == 1 {
			return errors.New("away")
		}
		return nil
	})
	if err := rec(); !errors.Is(err, errNotRecorded) {
		t.Errorf("%v", err)
	}
	for range 3 {
		if err := rec(); err != nil {
			t.Error(err)
		}
	}
	if n != 2 {
		t.Errorf("recorded %d times", n)
	}
}
