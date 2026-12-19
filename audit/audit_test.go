package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"database/sql"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/auditsink"
	"kigumi.sadman.xyz/kigumi/spec/audit"
)

const (
	alice = "user:default/alice"
	bob   = "user:default/bob"
	guest = "user:default/guest"
)

// fill writes a chain to the store: seqs 1-3, checkpoint 4, 5-8,
// checkpoint 9.
func fill(t *testing.T, wd *world) *chain {
	t.Helper()
	c := newChain("kigumi-0")
	batches := []auditsink.Batch{
		c.batch(
			c.write(ev{typ: "core.session.signin", actor: alice, group: "group:default/admins"}),
			c.write(ev{typ: "core.session.signin", actor: bob, group: "group:default/dev"}),
			c.write(ev{typ: "workflow.run.start", actor: bob, group: "group:default/dev", resource: entity("Workflow", "deploy"),
				activity: "execute", correlation: "deploy-7"}),
			c.checkpoint(),
		),
		c.batch(
			c.write(ev{typ: "core.permission.check", actor: bob, group: "group:default/dev", outcome: "denied", resource: entity("Component", "payments")}),
			c.write(ev{typ: "catalog.entity.edit", actor: alice, resource: owned(entity("Component", "payments"), "group:default/payments"),
				activity: "update", changes: []audit.Change{{Field: "spec.lifecycle", From: "experimental", To: "production"}}}),
			c.write(ev{typ: "core.session.signout", actor: bob}),
			c.write(ev{typ: "auth-token.token.create", actor: alice, resource: &audit.Resource{Type: "serviceaccount", ID: "serviceaccount:default/deploy-bot"}}),
			c.checkpoint(),
		),
	}
	for _, b := range batches {
		if rec := wd.send(b); rec.Code != http.StatusNoContent {
			t.Fatalf("batch: %d %s", rec.Code, rec.Body)
		}
	}
	return c
}

// Events are kept as written and read back newest first, each saying how
// it stands in the chain, a page at a time and filtered.
func TestQuery(t *testing.T) {
	wd := newWorld(t)
	fill(t, wd)
	var p eventsPage
	if code := wd.get("/events", alice, &p); code != http.StatusOK || p.Scope != "all" {
		t.Fatalf("%d %s", code, p.Scope)
	}
	if got := p.seqs(); !slices.Equal(got, []uint64{9, 8, 7, 6, 5, 4, 3, 2, 1}) {
		t.Fatalf("seqs %v", got)
	}
	for _, it := range p.Items {
		// The checkpoint at 9 signs up to 8.
		if !it.Chain.OK || it.Chain.Signed != (it.Seq <= 8) {
			t.Errorf("seq %d: %+v", it.Seq, it.Chain)
		}
	}
	// The line as core wrote it: its hash still holds.
	if h, err := audit.Hash(p.Items[0].Event); err != nil || !strings.Contains(string(p.Items[0].Event), h) {
		t.Errorf("event changed: %v", err)
	}

	var first, second eventsPage
	wd.get("/events?limit=4", alice, &first)
	wd.get("/events?limit=4&before="+first.Next, alice, &second)
	if !slices.Equal(first.seqs(), []uint64{9, 8, 7, 6}) || !slices.Equal(second.seqs(), []uint64{5, 4, 3, 2}) || second.Next == "" {
		t.Errorf("pages %v %v", first.seqs(), second.seqs())
	}
	// Every page says how many the filters pick, wherever it is.
	for _, p := range []eventsPage{first, second} {
		if p.Total == nil || *p.Total != 9 || p.TotalCapped {
			t.Errorf("total %v capped %v, want 9", p.Total, p.TotalCapped)
		}
	}
	// A page by offset is the page the cursor gives.
	var byOffset eventsPage
	wd.get("/events?limit=4&offset=4", alice, &byOffset)
	if !slices.Equal(byOffset.seqs(), second.seqs()) || byOffset.Total == nil || *byOffset.Total != 9 {
		t.Errorf("offset page %v, want %v", byOffset.seqs(), second.seqs())
	}
	for _, bad := range []string{"offset=-1", "offset=10001", "offset=x", "offset=4&before=" + first.Next, "offset=4&after=0"} {
		if code := wd.get("/events?"+bad, alice, nil); code != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", bad, code)
		}
	}
	var bobs, tailed eventsPage
	wd.get("/events?limit=2&actor="+bob, alice, &bobs)
	if bobs.Total == nil || *bobs.Total != 4 {
		t.Errorf("bob's total %v, want 4", bobs.Total)
	}
	wd.get("/events?after=0", alice, &tailed)
	if tailed.Total != nil {
		t.Errorf("a tail has a total: %v", *tailed.Total)
	}

	for q, want := range map[string][]uint64{
		"type=core.session.*":                         {7, 2, 1},
		"type=core.session.signin,workflow.run.start": {3, 2, 1},
		"actor=" + bob:                                {7, 5, 3, 2},
		"group=group:default/dev":                     {5, 3, 2},
		"outcome=denied":                              {5},
		"resource=component:default/payments":         {6, 5},
		"entity=component:default/payments":           {6, 5},
		"entity=" + bob:                               {7, 5, 3, 2},
		"entity=group:default/dev":                    {5, 3, 2},
		"entity=serviceaccount:default/deploy-bot":    {8},
		"trace=trace3":                                {3},
		"activity=execute":                            {3},
		"correlation=deploy-7":                        {3},
		"owner=group:default/payments":                {6},
		"entity=group:default/payments":               {6}, // on what it owned
		"type=core.session_signin":                    nil, // _ is no wildcard
	} {
		var got eventsPage
		if code := wd.get("/events?"+q, alice, &got); code != http.StatusOK || !slices.Equal(got.seqs(), want) {
			t.Errorf("%s: %d %v, want %v", q, code, got.seqs(), want)
		}
	}
	for _, q := range []string{"outcome=maybe", "activity=frob", "since=yesterday", "from=today", "limit=501", "entity=payments", "before=x", "after=1&before=1.1"} {
		if code := wd.get("/events?"+q, alice, nil); code != http.StatusBadRequest {
			t.Errorf("%s: %d", q, code)
		}
	}

	// Tail: what is stored after last, oldest first.
	c := newChain("kigumi-1")
	wd.send(c.batch(c.write(ev{typ: "core.config.load"}), c.write(ev{typ: "core.plugin.restart"})))
	var tail eventsPage
	wd.get("/events?after="+itoa(p.Last), alice, &tail)
	if len(tail.Items) != 2 || tail.Items[0].Instance != "kigumi-1" || tail.Items[0].Seq != 1 || tail.Last <= p.Last {
		t.Errorf("tail %v last %d", tail.seqs(), tail.Last)
	}
	var none eventsPage
	wd.get("/events?after="+itoa(tail.Last), alice, &none)
	if len(none.Items) != 0 || none.Last != tail.Last {
		t.Errorf("nothing new: %v %d", none.seqs(), none.Last)
	}

	// A search with nothing yet still says where to tail from; after=0
	// tails from the start.
	var empty, from0 eventsPage
	wd.get("/events?type=nothing.yet", alice, &empty)
	if len(empty.Items) != 0 || empty.Last != tail.Last {
		t.Errorf("empty search: last %d, want %d", empty.Last, tail.Last)
	}
	wd.get("/events?after=0&limit=2", alice, &from0)
	if !slices.Equal(from0.seqs(), []uint64{1, 2}) || from0.Items[0].Instance != "kigumi-0" || from0.Next != "" {
		t.Errorf("after=0: %v", from0.seqs())
	}

	var one struct {
		Seq   uint64          `json:"seq"`
		Event json.RawMessage `json:"event"`
	}
	if code := wd.get("/events/kigumi-0/3", alice, &one); code != http.StatusOK || one.Seq != 3 {
		t.Errorf("one: %d %d", code, one.Seq)
	}
	if code := wd.get("/events/kigumi-0/99", alice, nil); code != http.StatusNotFound {
		t.Errorf("missing: %d", code)
	}
	var types struct{ Items []string }
	wd.get("/types", alice, &types)
	if !slices.Contains(types.Items, "core.audit.checkpoint") || !slices.Contains(types.Items, "workflow.run.start") {
		t.Errorf("types %v", types.Items)
	}
	var st struct {
		Instances []instanceStatus `json:"instances"`
		Events    int64            `json:"events"`
	}
	if code := wd.get("/status", alice, &st); code != http.StatusOK || st.Events != 11 || len(st.Instances) != 2 ||
		st.Instances[0].Signed != 8 || st.Instances[0].Last != 9 || st.Instances[0].Problems != 0 {
		t.Errorf("status %d %+v", code, st)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// Without audit.event.read, people see what they did themselves; with
// audit.entity.read on an entity, its tab; guests nothing.
func TestWhoSeesWhat(t *testing.T) {
	wd := newWorld(t)
	fill(t, wd)
	wd.core.setAllow(func(perm, ref, sub string) bool {
		switch perm {
		case "audit.event.read", "audit.export.create":
			return sub == alice
		case "audit.entity.read":
			return sub == bob && ref == "component:default/payments"
		}
		return false
	})
	var p eventsPage
	if code := wd.get("/events", bob, &p); code != http.StatusOK || p.Scope != "own" || !slices.Equal(p.seqs(), []uint64{7, 5, 3, 2}) {
		t.Errorf("own: %d %s %v", code, p.Scope, p.seqs())
	}
	// Asking for someone else's is still only their own.
	wd.get("/events?actor="+alice, bob, &p)
	if len(p.Items) != 0 {
		t.Errorf("bob read alice's: %v", p.seqs())
	}
	if code := wd.get("/events?entity=component:default/payments", bob, &p); code != http.StatusOK || p.Scope != "entity" || !slices.Equal(p.seqs(), []uint64{6, 5}) {
		t.Errorf("entity: %d %s %v", code, p.Scope, p.seqs())
	}
	if code := wd.get("/events?entity=workflow:default/deploy", bob, nil); code != http.StatusForbidden {
		t.Errorf("entity without the permission: %d", code)
	}
	if code := wd.get("/events/kigumi-0/6", bob, nil); code != http.StatusNotFound {
		t.Errorf("alice's event by id: %d", code)
	}
	if code := wd.get("/events/kigumi-0/6?entity=component:default/payments", bob, nil); code != http.StatusOK {
		t.Errorf("an event of the entity, by id: %d", code)
	}
	for _, path := range []string{"/status", "/bundle?since=1h"} {
		if code := wd.get(path, bob, nil); code != http.StatusForbidden {
			t.Errorf("%s as bob: %d", path, code)
		}
	}
	// What he did himself he may export, as GDPR's right of access has it.
	exp := wd.call("GET", "/api/audit/export?since=10000h", bob, "")
	if exp.Code != http.StatusOK {
		t.Fatalf("bob exports his own: %d %s", exp.Code, exp.Body)
	}
	for _, line := range strings.Split(strings.TrimSpace(exp.Body.String()), "\n") {
		var e struct{ Actor struct{ Sub string } }
		if json.Unmarshal([]byte(line), &e); e.Actor.Sub != bob {
			t.Errorf("bob's export holds %s's event", e.Actor.Sub)
		}
	}
	var access map[string]any
	wd.get("/access", bob, &access)
	if access["readAll"] != false || access["export"] != false || access["user"] != bob {
		t.Errorf("access %v", access)
	}
	if code := wd.get("/events", guest, nil); code != http.StatusForbidden {
		t.Errorf("guest: %d", code)
	}
	if code := wd.get("/events", "", nil); code != http.StatusUnauthorized {
		t.Errorf("nobody: %d", code)
	}
	// The tab shows only to those who may read it.
	for who, want := range map[string]bool{bob: true, "user:default/carol": false, alice: true} {
		rec := wd.call("GET", "/_kigumi/cap/catalog-entity-ui.v1/presence?entity=component:default/payments", who, "")
		var ans struct {
			Items map[string]struct{ Present bool } `json:"items"`
		}
		json.Unmarshal(rec.Body.Bytes(), &ans)
		if rec.Code != http.StatusOK || ans.Items["audit"].Present != want {
			t.Errorf("presence for %s: %d %s", who, rec.Code, rec.Body)
		}
	}
	rec := wd.call("GET", "/_kigumi/cap/catalog-entity-ui.v1/extensions", "", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"element":"audit-tab"`) {
		t.Errorf("extensions: %d %s", rec.Code, rec.Body)
	}
}

// Reading others' events is recorded once in a while per query, not at
// each refresh; reading one's own is not.
func TestReadsRecorded(t *testing.T) {
	wd := newWorld(t)
	fill(t, wd)
	reads := func() int {
		n := 0
		for _, e := range contracts.AuditEvents() {
			if e.Type == "audit.events.read" {
				n++
			}
		}
		return n
	}
	before := reads()
	wd.get("/events?type=core.*", alice, nil)
	wd.get("/events?type=core.*&after=3", alice, nil)
	wd.get("/events?type=core.*&limit=2", alice, nil)
	wd.get("/events?type=workflow.*", alice, nil)
	waitFor(t, func() bool { return reads()-before == 2 })
	wd.s.now = func() time.Time { return time.Now().Add(readEvery) }
	wd.get("/events?type=core.*", alice, nil)
	waitFor(t, func() bool { return reads()-before == 3 })

	wd.core.setAllow(func(perm, ref, sub string) bool { return false })
	n := reads()
	wd.get("/events", bob, nil)
	time.Sleep(100 * time.Millisecond)
	if reads() != n {
		t.Error("reading one's own events was recorded")
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Exports are the lines as written, or CSV safe from formulas; recorded
// before they are made, and not made when the trail cannot record them.
func TestExport(t *testing.T) {
	wd := newWorld(t)
	c := newChain("kigumi-0")
	lines := []json.RawMessage{c.write(ev{typ: "core.session.signin", actor: alice}), c.write(ev{typ: "x.y.z", actor: "=cmd|' /C calc'!A0"})}
	wd.send(c.batch(lines...))
	rec := wd.call("GET", "/api/audit/export?format=jsonl", alice, "")
	if rec.Code != http.StatusOK || rec.Body.String() != string(lines[0])+"\n"+string(lines[1])+"\n" {
		t.Fatalf("jsonl: %d %q", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Header().Get("Content-Disposition"), "attachment") {
		t.Error("not an attachment")
	}
	// OCSF: each event as an OCSF event, the event whole under
	// unmapped.kigumi.
	rec = wd.call("GET", "/api/audit/export?format=ocsf", alice, "")
	out := strings.Split(strings.TrimSuffix(rec.Body.String(), "\n"), "\n")
	if rec.Code != http.StatusOK || len(out) != 2 || !strings.HasSuffix(rec.Header().Get("Content-Disposition"), `.ocsf.jsonl"`) {
		t.Fatalf("ocsf: %d %q %s", rec.Code, rec.Body, rec.Header().Get("Content-Disposition"))
	}
	for i, l := range out {
		var o struct {
			ClassUID int `json:"class_uid"`
			Unmapped struct{ Kigumi json.RawMessage }
		}
		if err := json.Unmarshal([]byte(l), &o); err != nil || o.ClassUID == 0 || string(o.Unmapped.Kigumi) != string(lines[i]) {
			t.Errorf("ocsf line %d: %s (%v)", i, l, err)
		}
	}
	rec = wd.call("GET", "/api/audit/export?format=csv&type=x.y.z", alice, "")
	rows, err := csv.NewReader(rec.Body).ReadAll()
	if err != nil || len(rows) != 2 || rows[0][0] != "time" || rows[1][slices.Index(rows[0], "actor")] != "'=cmd|' /C calc'!A0" {
		t.Fatalf("csv %v %v", rows, err)
	}
	exports := 0
	for _, e := range contracts.AuditEvents() {
		if e.Type == "audit.events.export" {
			exports++
		}
	}
	if exports < 3 {
		t.Errorf("%d exports recorded", exports)
	}
	contracts.AuditStatus(http.StatusServiceUnavailable)
	defer contracts.AuditStatus(0)
	rec = wd.call("GET", "/api/audit/export", alice, "")
	if rec.Code != http.StatusServiceUnavailable || strings.Contains(rec.Body.String(), "signin") {
		t.Errorf("with the trail down: %d %s", rec.Code, rec.Body)
	}
}

// A bundle holds every event of the range, on to the checkpoint signing
// them, with the keys and a manifest of hashes; its chain verifies.
func TestBundle(t *testing.T) {
	wd := newWorld(t)
	c := fill(t, wd)
	from := c.now.Add(-7 * time.Second).Format(time.RFC3339) // seq 2 on
	to := c.now.Add(-4 * time.Second).Format(time.RFC3339)   // before seq 5
	rec := wd.call("GET", "/api/audit/bundle?from="+from+"&to="+to, alice, "")
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/gzip" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	gz, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		files[h.Name], _ = io.ReadAll(tr)
	}
	var names []string
	for n := range files {
		names = append(names, n)
	}
	slices.Sort(names)
	want := []string{"MANIFEST.json", "README.txt", "audit/keys/" + c.kid + ".pem", "audit/kigumi-0/00000000000000000002.jsonl"}
	if !slices.Equal(names, want) {
		t.Fatalf("files %v", names)
	}
	events := files["audit/kigumi-0/00000000000000000002.jsonl"]
	var ch audit.Chain
	seqs := []uint64{}
	var lastEvent audit.Event
	for _, line := range strings.Split(strings.TrimSpace(string(events)), "\n") {
		if err := ch.Add([]byte(line)); err != nil && !strings.Contains(err.Error(), "first event") {
			t.Errorf("chain: %v", err)
		}
		json.Unmarshal([]byte(line), &lastEvent)
		seqs = append(seqs, lastEvent.Emitter.Seq)
	}
	// From seq 2 to the checkpoint at 4, which signs what is before it.
	if !slices.Equal(seqs, []uint64{2, 3, 4}) || lastEvent.Type != audit.CheckpointType {
		t.Fatalf("seqs %v, last %s", seqs, lastEvent.Type)
	}
	cp, _ := audit.ReadCheckpoint(&lastEvent)
	pub, _ := audit.ParsePublicKey(files["audit/keys/"+c.kid+".pem"])
	if !cp.Verify(&lastEvent, pub) {
		t.Error("the checkpoint does not verify with the bundle's key")
	}
	var m struct {
		ExportedBy string `json:"exportedBy"`
		Files      []struct {
			Path   string `json:"path"`
			SHA256 string `json:"sha256"`
		} `json:"files"`
	}
	json.Unmarshal(files["MANIFEST.json"], &m)
	sum := sha256.Sum256(events)
	if m.ExportedBy != alice || len(m.Files) != 1 || m.Files[0].SHA256 != hex.EncodeToString(sum[:]) {
		t.Errorf("manifest %+v", m)
	}
	for _, q := range []string{"", "from=" + to + "&to=" + from, "since=9000h"} {
		if rec := wd.call("GET", "/api/audit/bundle?"+q, alice, ""); rec.Code != http.StatusBadRequest {
			t.Errorf("%q: %d", q, rec.Code)
		}
	}
}

// A batch sent again adds nothing; a gap, an edited event and a forged
// checkpoint are each kept and marked, and turn ChainIntact False.
func TestChainProblems(t *testing.T) {
	wd := newWorld(t)
	c := newChain("kigumi-0")
	b := c.batch(c.write(ev{typ: "a.b.c"}), c.write(ev{typ: "a.b.c"}))
	wd.send(b)
	wd.send(b)
	var p eventsPage
	wd.get("/events", alice, &p)
	if len(p.Items) != 2 {
		t.Fatalf("a batch sent twice: %v", p.seqs())
	}
	if cond, _ := wd.s.health.Get(condChain); cond.Status != "True" {
		t.Errorf("chain %+v", cond)
	}

	c.write(ev{typ: "a.b.c"}) // seq 3, never sent
	gap := c.write(ev{typ: "a.b.c"})
	edited := c.write(ev{typ: "a.b.c", actor: alice})
	edited = json.RawMessage(strings.Replace(string(edited), alice, bob, 1))
	if rec := wd.send(c.batch(gap, edited)); rec.Code != http.StatusNoContent {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	other := newChain("x") // signs with another key than the batch sends
	c.key = other.key
	if rec := wd.send(c.batch(c.checkpoint())); rec.Code != http.StatusNoContent {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	wd.get("/events", alice, &p)
	problems := map[uint64]string{}
	for _, it := range p.Items {
		if !it.Chain.OK {
			problems[it.Seq] = it.Chain.Problem
		}
		if it.Chain.Signed {
			t.Errorf("seq %d signed by a forged checkpoint", it.Seq)
		}
	}
	if !strings.Contains(problems[4], "events 3 to 3 were not received") || !strings.Contains(problems[5], "was changed") ||
		!strings.Contains(problems[6], "signature does not match") || len(problems) != 3 {
		t.Errorf("problems %v", problems)
	}
	if cond, _ := wd.s.health.Get(condChain); cond.Status != "False" {
		t.Errorf("chain %+v", cond)
	}
	// Only core sends batches.
	raw, _ := json.Marshal(b)
	r := httptest.NewRequest("POST", "/_kigumi/cap/audit-sink.v1/events", strings.NewReader(string(raw)))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("X-Kigumi-Caller", "catalog")
	rec := httptest.NewRecorder()
	contracts.Handler(wd.s).ServeHTTP(rec, r)
	if rec.Code != http.StatusForbidden {
		t.Errorf("from a plugin: %d", rec.Code)
	}
}

// Old events go; what comes next still links to the last one kept.
func TestPrune(t *testing.T) {
	wd := newWorld(t)
	c := newChain("kigumi-0")
	old := time.Now().Add(-100 * 24 * time.Hour)
	wd.send(c.batch(c.write(ev{typ: "a.b.c", at: old}), c.write(ev{typ: "a.b.c", at: old}), c.write(ev{typ: "a.b.c"})))
	n, err := wd.s.store.prune(t.Context(), time.Now(), retention{days: 90})
	if err != nil || n != 2 {
		t.Fatalf("pruned %d: %v", n, err)
	}
	wd.send(c.batch(c.write(ev{typ: "a.b.c"})))
	var p eventsPage
	wd.get("/events?since=1000h", alice, &p)
	if !slices.Equal(p.seqs(), []uint64{4, 3}) || !p.Items[0].Chain.OK {
		t.Errorf("after pruning %v %+v", p.seqs(), p.Items)
	}
	var st struct{ Instances []instanceStatus }
	wd.get("/status", alice, &st)
	if st.Instances[0].First != 3 || st.Instances[0].Events != 2 {
		t.Errorf("status %+v", st.Instances)
	}
}

func TestConfig(t *testing.T) {
	s := newServer(testToken)
	for _, bad := range []string{`{"retentionDays":0}`, `{"retentionDays":4000}`, `{"entityTab":{}}`, `{"entityTab":{"match":{"filter":"true"}}}`, `{"x":1}`, `[]`} {
		if err := s.applyConfig([]byte(bad)); err == nil {
			t.Errorf("%s taken", bad)
		}
	}
	if err := s.applyConfig([]byte(`{"retentionDays":30,"entityTab":{"match":{"kinds":["component"]}}}`)); err != nil {
		t.Fatal(err)
	}
	if st := s.settings.Load(); st.retention.days != 30 || !slices.Equal(st.tab.Kinds, []string{"component"}) {
		t.Errorf("%+v", st)
	}
}

func TestPrintManifest(t *testing.T) {
	var out, errOut bytes.Buffer
	env := map[string]string{"KIGUMI_PLUGIN_NAME": "renamed"}
	if code := realMain([]string{"--manifest"}, func(k string) string { return env[k] }, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	var m struct {
		Name        string `json:"name"`
		Permissions []struct {
			Name string `json:"name"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal(out.Bytes(), &m); err != nil || m.Name != "renamed" || m.Permissions[0].Name != "renamed.event.read" {
		t.Fatalf("%v %+v", err, m)
	}
}

// The page draws what events hold as text, never as markup.
func TestWebNoMarkup(t *testing.T) {
	for _, name := range []string{"render.js", "audit.js", "tab.js"} {
		a, ok := assets[name]
		if !ok {
			t.Fatalf("%s is not served", name)
		}
		if strings.Contains(string(a.body), "innerHTML") || strings.Contains(string(a.body), "insertAdjacentHTML") {
			t.Errorf("%s sets markup", name)
		}
	}
	rec := newWorld(t).call("GET", "/audit/", alice, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Header().Get("Content-Security-Policy"), "default-src 'none'") {
		t.Errorf("page: %d %v", rec.Code, rec.Header())
	}
}

// The manifest says what core needs; health turns with the store.
func TestManifestAndHealth(t *testing.T) {
	wd := newWorld(t)
	var m struct {
		Provides    []string `json:"provides"`
		Permissions []struct {
			Name string `json:"name"`
		} `json:"permissions"`
	}
	rec := wd.call("GET", "/_kigumi/manifest", "", "")
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil || !slices.Contains(m.Provides, "audit-sink.v1") || len(m.Permissions) != 4 {
		t.Fatalf("%v %s", err, rec.Body)
	}
	if rec := wd.call("GET", "/_kigumi/health", "", ""); rec.Code != http.StatusOK {
		t.Errorf("health %d %s", rec.Code, rec.Body)
	}
	wd.s.store.Close()
	c := newChain("kigumi-0")
	if rec := wd.send(c.batch(c.write(ev{typ: "a.b.c"}))); rec.Code == http.StatusNoContent {
		t.Error("a closed store took a batch")
	}
	if cond, _ := wd.s.health.Get(condStore); cond.Status != "False" {
		t.Errorf("store %+v", cond)
	}
}

// The filters' pickers offer what the store holds of the events the user
// may read: everyone's for audit.event.read, else only their own.
func TestPickers(t *testing.T) {
	wd := newWorld(t)
	fill(t, wd)
	const cap = "/_kigumi/cap/picker.v1/pickers"
	rec := wd.call("GET", cap, "", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"id":"trace"`) {
		t.Fatalf("listing: %d %s", rec.Code, rec.Body)
	}
	values := func(path, as string) []string {
		t.Helper()
		rec := wd.call("GET", cap+path, as, "")
		var page struct {
			Items []struct {
				Value   string `json:"value"`
				Group   string `json:"group"`
				Href    string `json:"href"`
				Missing bool   `json:"missing"`
			} `json:"items"`
		}
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &page) != nil {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
		var out []string
		for _, it := range page.Items {
			if it.Missing {
				out = append(out, "missing "+it.Value)
				continue
			}
			out = append(out, it.Value)
			if it.Value == "component:default/payments" && (it.Group != "component" || it.Href != "/catalog/component/default/payments") {
				t.Errorf("payments: group %q href %q", it.Group, it.Href)
			}
		}
		return out
	}
	if got := values("/actor", alice); !slices.Contains(got, alice) || !slices.Contains(got, bob) {
		t.Errorf("actors for alice %v", got)
	}
	if got := values("/type?q=session", alice); len(got) != 2 || !slices.Contains(got, "core.session.signin") {
		t.Errorf("session types %v", got)
	}
	if got := values("/resource", alice); !slices.Contains(got, "component:default/payments") || !slices.Contains(got, "serviceaccount:default/deploy-bot") {
		t.Errorf("resources %v", got)
	}
	if got := values("/trace?limit=2", alice); len(got) != 2 || got[0] != "trace8" {
		t.Errorf("traces %v", got)
	}

	wd.core.setAllow(func(perm, ref, sub string) bool { return false })
	if got := values("/actor", bob); !slices.Equal(got, []string{bob}) {
		t.Errorf("actors for bob %v", got)
	}
	if got := values("/resource", bob); slices.Contains(got, "serviceaccount:default/deploy-bot") {
		t.Errorf("bob offered alice's resource: %v", got)
	}
	// Naming a value: one of others' events is missing, as one never seen.
	if got := values("/resource/values?value=component:default/payments&value=serviceaccount:default/deploy-bot&value=nope", bob); !slices.Equal(got,
		[]string{"component:default/payments", "missing serviceaccount:default/deploy-bot", "missing nope"}) {
		t.Errorf("lookup %v", got)
	}
	for path, code := range map[string]int{"/nope": http.StatusNotFound, "/nope/values?value=x": http.StatusNotFound, "/type?kind=x": http.StatusBadRequest, "/type/values": http.StatusBadRequest} {
		if rec := wd.call("GET", cap+path, bob, ""); rec.Code != code {
			t.Errorf("%s: %d, want %d", path, rec.Code, code)
		}
	}
	if got := values("/type", guest); len(got) != 0 {
		t.Errorf("guest offered %v", got)
	}
	if got := values("/type/values?value=core.session.signin", guest); !slices.Equal(got, []string{"missing core.session.signin"}) {
		t.Errorf("guest lookup %v", got)
	}
}

// The pages skip at most what the store does: the scripts' MAX_OFFSET is
// countCap, and so is the contract's offset maximum.
func TestMaxOffsetTied(t *testing.T) {
	want := fmt.Sprintf("const MAX_OFFSET = %d;", countCap)
	for _, f := range []string{"web/audit.js", "web/tab.js"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), want) {
			t.Errorf("%s: no %q", f, want)
		}
	}
	spec, err := os.ReadFile("openapi.yml")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(spec), fmt.Sprintf("name: offset, in: query, description: \"Newest first, skip this many: a page of a pager, such as 50 for page 3 of 25. Not with before or after.\", schema: { type: integer, minimum: 0, maximum: %d }", countCap)) {
		t.Errorf("openapi.yml: offset's maximum is not %d", countCap)
	}
}

func owned(r *audit.Resource, owner string) *audit.Resource {
	r.Owner = owner
	return r
}

// A store made before events had an activity, an owner or a correlation id
// gets their columns, empty for the events it holds, and is searched by
// them from then on.
func TestStoreMigrates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	old := strings.NewReplacer("\tactivity   TEXT NOT NULL DEFAULT '',\n", "", "\towner      TEXT NOT NULL DEFAULT '',\n", "",
		"\tcorrelation TEXT NOT NULL DEFAULT '',\n", "").Replace(schema)
	if old == schema {
		t.Fatal("the old schema is the new one")
	}
	if _, err := db.Exec(old); err != nil {
		t.Fatal(err)
	}
	db.Close()
	st, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	c := newChain("kigumi-0")
	if _, err := st.ingest(t.Context(), c.batch(c.write(ev{typ: "a.b.c", actor: alice, correlation: "run-1"}))); err != nil {
		t.Fatal(err)
	}
	rows, _, _, err := st.query(t.Context(), filter{Correlation: "run-1", Limit: 5})
	if err != nil || len(rows) != 1 {
		t.Fatalf("%d rows, %v", len(rows), err)
	}
	// Opening it again changes nothing.
	st.Close()
	if st, err = openStore(path); err != nil {
		t.Fatal(err)
	}
	st.Close()
}

// The schema the page fills absent fields from is the spec's.
func TestSchemaServed(t *testing.T) {
	wd := newWorld(t)
	rec := wd.call("GET", "/api/audit/schema", alice, "")
	if rec.Code != http.StatusOK || rec.Body.String() != string(audit.Schema) || rec.Header().Get("Content-Type") != "application/schema+json" {
		t.Fatalf("%d %s", rec.Code, rec.Header().Get("Content-Type"))
	}
}

// A different event under a seq the store has, as when core's log was
// restored from an older backup and goes on from there, is a broken chain,
// not a duplicate to skip.
func TestChainReplaced(t *testing.T) {
	wd := newWorld(t)
	c := newChain("kigumi-0")
	wd.send(c.batch(c.write(ev{typ: "a.b.c"}), c.write(ev{typ: "a.b.c"})))
	restored := newChain("kigumi-0")
	restored.now = c.now.Add(time.Hour)
	first := restored.write(ev{typ: "a.b.c"})
	if rec := wd.send(restored.batch(first, restored.write(ev{typ: "x.y.z"}))); rec.Code != http.StatusNoContent {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	cond, _ := wd.s.health.Get(condChain)
	if cond.Status != "False" || !strings.Contains(cond.Message, "a different event with this seq") {
		t.Errorf("chain %+v", cond)
	}
	var st struct{ Instances []struct{ Problems int } }
	if wd.get("/status", alice, &st); len(st.Instances) != 1 || st.Instances[0].Problems == 0 {
		t.Errorf("no problem counted: %+v", st)
	}
}
