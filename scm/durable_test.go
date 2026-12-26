package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/eventlog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/spool"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

// A change heard while core is away is published after a restart, once.
func TestCoreAwayAndRestart(t *testing.T) {
	g := newRig(t)
	g.set(func() { g.coreDown = true })
	g.hook("github-push.json", "push", "d-1", nil)
	g.settle()
	g.set(func() { g.coreDown = false })
	g.start()
	g.waitEvents(1)
	if rec := g.hook("github-push.json", "push", "d-1", nil); !strings.Contains(rec.Body.String(), `"duplicate":true`) {
		t.Errorf("sent again: %s", rec.Body)
	}
	g.hook("github-push.json", "push", "d-2", nil) // the same change by another way
	g.settle()
	g.waitEvents(1)
}

// A delivery whose event was kept, but which was still in the spool when
// the plugin stopped, makes no second one; one not kept makes its first.
func TestStoppedBetween(t *testing.T) {
	g := newRig(t)
	g.set(func() { g.partial = true })
	other := func(b string) string { return strings.ReplaceAll(b, "john-example/Hello-World", "someone/else") }
	g.hook("github-push.json", "push", "waits", other)
	g.hook("github-push.json", "push", "d-1", nil) // goes on, of another repository
	g.waitEvents(1)
	if g.s.spool.Depth() != 1 {
		t.Fatalf("%d wait", g.s.spool.Depth())
	}
	// As if d-1 were still there.
	g.stop()
	db, err := store.Open(t.Context(), store.Options{DataDir: g.data, Migrations: migrations})
	if err != nil {
		t.Fatal(err)
	}
	_, body := payload(t, "github-push.json")
	if err := spool.New(db, 10).Put(t.Context(), &spool.Item{ID: "d-1", Lane: "gh", Source: "direct", Received: time.Now(), Header: map[string][]string{"X-Github-Event": {"push"}, "X-Github-Delivery": {"d-1"}}, Body: []byte(body)}); err != nil {
		t.Fatal(err)
	}
	db.Close()
	g.set(func() { g.partial = false })
	g.start()
	g.settle()
	g.waitEvents(1)
}

// A delivery dropped, such as before its Repository was in the catalog,
// can be sent again from the host.
func TestDroppedSentAgain(t *testing.T) {
	g := newRig(t)
	g.set(func() { g.archived = true })
	g.hook("github-push.json", "push", "d-1", nil)
	g.settle()
	g.waitEvents(0)
	g.set(func() { g.archived = false })
	if rec := g.hook("github-push.json", "push", "d-1", nil); strings.Contains(rec.Body.String(), "duplicate") {
		t.Errorf("%s", rec.Body)
	}
	g.waitEvents(1)
}

// A branch moved back to a commit it had today is a change of its own.
func TestMovedBack(t *testing.T) {
	g := newRig(t)
	g.hook("github-push.json", "push", "d-1", nil)
	g.waitEvents(1)
	var before string
	g.hook("github-push.json", "push", "d-2", func(b string) string {
		var p struct {
			Before string `json:"before"`
		}
		if err := json.Unmarshal([]byte(b), &p); err != nil {
			t.Fatal(err)
		}
		before = p.Before
		return strings.Replace(b, `"`+before+`"`, `"`+strings.Repeat("a", 40)+`"`, 1)
	})
	if d := data(g.waitEvents(2)[1]); d["before"] == before {
		t.Errorf("%v", d)
	}
}

// A change of many files is published without them, which says so, and
// read whole with listEvents; one far larger is kept without them too.
func TestManyFiles(t *testing.T) {
	for paths, kept := range map[int]bool{400: true, 2900: false} {
		g := newRig(t)
		g.hook("github-push.json", "push", "d-1", func(b string) string {
			var p map[string]any
			if err := json.Unmarshal([]byte(b), &p); err != nil {
				t.Fatal(err)
			}
			var files []any
			for i := range paths {
				files = append(files, fmt.Sprintf("%s/%d.go", strings.Repeat("d", 400), i))
			}
			c := map[string]any{"id": "c", "added": files, "modified": []any{}, "removed": []any{}}
			p["commits"], p["head_commit"] = []any{c}, c
			out, _ := json.Marshal(p)
			return string(out)
		})
		ev := g.waitEvents(1)[0]
		b, _ := json.Marshal(ev["data"])
		if d := data(ev); len(b) > eventlog.MaxData || d["filesComplete"] != false || d["filesTotal"] != float64(paths) {
			t.Errorf("%d files: published %d bytes, %v of %v", paths, len(b), d["filesComplete"], d["filesTotal"])
		}
		rec := g.do("GET", "/_kigumi/cap/scm.v1/events", "alice", nil, "")
		var page struct {
			Items []struct {
				Data change `json:"data"`
			} `json:"items"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || rec.Code != http.StatusOK || len(page.Items) != 1 {
			t.Fatalf("%d %v", rec.Code, err)
		}
		if d := page.Items[0].Data; d.FilesComplete != kept || kept && len(d.Files) != paths {
			t.Errorf("%d files: kept %d, complete %v", paths, len(d.Files), d.FilesComplete)
		}
	}
}

// While its database is away a webhook is refused for the host to send
// again, and reads say so rather than being empty. Taking none is not
// being full: the plugin stays ready, or none would come after.
func TestStoreDown(t *testing.T) {
	g := newRig(t)
	g.stop()
	db, err := store.Open(t.Context(), store.Options{URL: "postgres://127.0.0.1:1/none", Migrations: migrations})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	g.s.db, g.s.spool, g.s.log = db, spool.New(db, 10), eventlog.New(db, keepFor, time.Now)
	if rec := g.hook("github-push.json", "push", "d-1", nil); rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" {
		t.Errorf("webhook: %d %s", rec.Code, rec.Body)
	}
	if rec := g.do("GET", "/_kigumi/cap/scm.v1/events", "alice", nil, ""); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("listEvents: %d %s", rec.Code, rec.Body)
	}
	rec := g.do("GET", "/_kigumi/health", "", nil, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "StoreReady") {
		t.Errorf("health: %d %s", rec.Code, rec.Body)
	}
}
