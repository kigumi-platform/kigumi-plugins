package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/eventlog"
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
	files, _ := filepath.Glob(filepath.Join(g.data, "spool", "*~waits.json"))
	if len(files) != 1 {
		t.Fatal(files)
	}
	// As if d-1 were still there.
	g.stop()
	b, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	var d map[string]any
	if err := json.Unmarshal(b, &d); err != nil {
		t.Fatal(err)
	}
	_, body := payload(t, "github-push.json")
	d["id"], d["body"] = "d-1", body
	b, _ = json.Marshal(d)
	if err := os.WriteFile(strings.Replace(files[0], "~waits", "~d-1", 1), b, 0o600); err != nil {
		t.Fatal(err)
	}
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
