package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/auditsink"
	specaudit "kigumi.sadman.xyz/kigumi/spec/audit"
)

// The store deletes what daysFor says is past, rule by rule, first match
// first: the SQL and the Go that shows "kept until" agree on every event.
func TestRetentionRules(t *testing.T) {
	onBoth(t, func(t *testing.T) {
		wd := newWorld(t)
		rec := wd.call("PUT", "/_kigumi/config", "", `{"retention":{"days":30,"rules":[
		{"types":["core.session.*"],"days":400},
		{"classes":["account_change"],"severities":["high","critical"],"days":200},
		{"severities":["info"],"days":7}]}}`)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("config: %d %s", rec.Code, rec.Body)
		}
		ret := wd.s.settings.Load().retention
		now := time.Now()
		c := newChain("kigumi-0")
		type kind struct{ typ, class, severity string }
		kinds := []kind{
			{"core.session.signin", "authentication", "low"},
			{"auth-token.token.create", "account_change", "high"},
			{"auth-token.token.create", "account_change", "medium"},
			{"core.audit.checkpoint", "api_activity", "info"},
			{"core.session.signin", "authentication", "info"}, // the first rule wins
		}
		var batch []json.RawMessage
		for _, age := range []int{5, 10, 40, 250, 500} {
			for _, k := range kinds {
				batch = append(batch, c.write(ev{typ: k.typ, class: k.class, severity: k.severity, at: now.AddDate(0, 0, -age)}))
			}
		}
		wd.send(c.batch(batch...))
		want := map[string]bool{} // kept, by kind and age
		for _, age := range []int{5, 10, 40, 250, 500} {
			for _, k := range kinds {
				want[fmt.Sprint(k, age)] = age < ret.daysFor(k.typ, k.class, k.severity)
			}
		}
		if _, err := wd.s.store.prune(t.Context(), now, ret); err != nil {
			t.Fatal(err)
		}
		got := map[string]bool{}
		if err := wd.s.store.db.Each(t.Context(), `SELECT type, class, severity, time FROM events`, nil, func(scan func(...any) error) error {
			var k kind
			var at int64
			err := scan(&k.typ, &k.class, &k.severity, &at)
			age := int(now.Sub(time.Unix(0, at)).Hours()/24 + 0.5)
			got[fmt.Sprint(k, age)] = true
			return err
		}); err != nil {
			t.Fatal(err)
		}
		for key, kept := range want {
			if got[key] != kept {
				t.Errorf("%s: kept %v, want %v", key, got[key], kept)
			}
		}
		if ret.daysFor("core.session.signin", "authentication", "info") != 400 || ret.daysFor("x.y.z", "api_activity", "medium") != 30 {
			t.Error("daysFor")
		}
	})
}

func TestRetentionConfig(t *testing.T) {
	onBoth(t, func(t *testing.T) {
		wd := newWorld(t)
		for _, tc := range []struct{ body, want string }{
			{`{"retentionDays":30,"retention":{"days":30}}`, "set one"},
			{`{"retention":{"rules":[{"days":30}]}}`, "needs types, classes or severities"},
			{`{"retention":{"rules":[{"types":["Core.*"],"days":30}]}}`, "prefix of types"},
			{`{"retention":{"rules":[{"classes":["nope"],"days":30}]}}`, "class"},
			{`{"retention":{"rules":[{"severities":["huge"],"days":30}]}}`, "severity"},
			{`{"retention":{"rules":[{"types":["a.*"],"days":0}]}}`, "days is 1"},
			{`{"retention":{"days":4000}}`, "1 to 3650"},
		} {
			rec := wd.call("PUT", "/_kigumi/config", "", tc.body)
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), tc.want) {
				t.Errorf("%s: %d %s", tc.body, rec.Code, rec.Body)
			}
		}
		if rec := wd.call("PUT", "/_kigumi/config", "", `{"retentionDays":45}`); rec.Code != http.StatusNoContent || wd.s.settings.Load().retention.days != 45 {
			t.Errorf("retentionDays: %d", rec.Code)
		}
	})
}

// withHolds is batch b as core sends it with the active holds.
func withHolds(b auditsink.Batch, holds ...specaudit.Hold) auditsink.Batch {
	b.Log = &auditsink.Log{RetentionDays: 400, Holds: append([]specaudit.Hold{}, holds...)}
	return b
}

// The store keeps what core's holds cover past its retention, as core's
// log does, and drops them once a batch says they are released; the holds
// of each batch replace those before.
func TestHolds(t *testing.T) {
	onBoth(t, func(t *testing.T) {
		wd := newWorld(t)
		wd.core.setAllow(func(perm, _, sub string) bool { return sub == alice })
		c := newChain("kigumi-0")
		old := time.Now().AddDate(0, 0, -100)
		hold := specaudit.Hold{ID: "hold-1", Reason: "Case 2026-114", Source: specaudit.HoldAPI, Created: old, CreatedBy: alice, Actor: bob, Type: "a.*"}
		wd.send(withHolds(c.batch(
			c.write(ev{typ: "a.b.c", actor: bob, at: old}),
			c.write(ev{typ: "a.b.c", actor: alice, at: old}),
			c.write(ev{typ: "x.y.z", actor: bob, at: old}),
		), hold))
		if _, err := wd.s.store.prune(t.Context(), time.Now(), retention{days: 90}); err != nil {
			t.Fatal(err)
		}
		var p eventsPage
		wd.get("/events?since=10000h", alice, &p)
		if len(p.Items) != 1 || p.Items[0].Seq != 1 {
			t.Fatalf("kept %v, want bob's a.b.c only", p.seqs())
		}
		var it item
		wd.get("/events/kigumi-0/1", alice, &it)
		if len(it.Holds) != 1 || it.Holds[0].Reason != "Case 2026-114" || it.KeptUntil == "" {
			t.Errorf("details %+v", it)
		}
		if n, _ := wd.s.store.held(t.Context(), time.Now(), retention{days: 90}); n != 1 {
			t.Errorf("held %d", n)
		}

		// A batch from a core of before, with no log, leaves the holds.
		wd.send(c.batch(c.write(ev{typ: "n.o.p", actor: alice})))
		wd.s.store.prune(t.Context(), time.Now(), retention{days: 90})
		if wd.get("/events?since=10000h&type=a.*", alice, &p); len(p.Items) != 1 {
			t.Errorf("a batch without holds released them: %v", p.seqs())
		}
		// The release comes with the next batch, which holds its event.
		wd.send(withHolds(c.batch(c.write(ev{typ: "core.audit.hold.release", actor: alice}))))
		wd.s.store.prune(t.Context(), time.Now(), retention{days: 90})
		if wd.get("/events?since=10000h&type=a.*", alice, &p); len(p.Items) != 0 {
			t.Errorf("after release kept %v", p.seqs())
		}
	})
}

// Hold reasons may name a case: someone reading only their own events sees
// how long an event is kept, not which holds keep it.
func TestHoldsHiddenFromOwnReaders(t *testing.T) {
	onBoth(t, func(t *testing.T) {
		wd := newWorld(t)
		wd.core.setAllow(func(perm, _, sub string) bool { return sub == alice })
		c := newChain("kigumi-0")
		wd.send(withHolds(c.batch(c.write(ev{typ: "a.b.c", actor: bob})), specaudit.Hold{ID: "hold-7", Reason: "Case 7", Actor: bob}))
		var it item
		if code := wd.get("/events/kigumi-0/1", bob, &it); code != http.StatusOK || len(it.Holds) != 0 || it.KeptUntil == "" {
			t.Errorf("bob sees %d %+v", code, it)
		}
		if wd.get("/events/kigumi-0/1", alice, &it); len(it.Holds) != 1 {
			t.Errorf("alice sees %+v", it)
		}
	})
}

// The store's SQL and Hold.Covers, which core prunes by, agree on which
// events a hold covers.
func TestHoldMatchAgreesWithCore(t *testing.T) {
	onBoth(t, func(t *testing.T) {
		wd := newWorld(t)
		c := newChain("kigumi-0")
		at := time.Now().Add(-48 * time.Hour)
		evs := []ev{
			{typ: "a.b.c", actor: bob, at: at},
			{typ: "a.b.d", actor: alice, at: at, correlation: "run-1"},
			{typ: "x.y.z", actor: bob, at: at.Add(time.Hour), resource: entity("Component", "payments")},
			{typ: "x.y.z", actor: alice, at: at.Add(2 * time.Hour), resource: owned(entity("Component", "web"), "group:default/web")},
		}
		var raws []json.RawMessage
		for _, e := range evs {
			raws = append(raws, c.write(e))
		}
		from, to := at.Add(30*time.Minute), at.Add(90*time.Minute)
		holds := []specaudit.Hold{
			{ID: "h1", Reason: "r", Actor: bob},
			{ID: "h2", Reason: "r", Type: "a.*"},
			{ID: "h3", Reason: "r", Resource: "component:default/payments"},
			{ID: "h4", Reason: "r", Resource: "group:default/web"},
			{ID: "h5", Reason: "r", CorrelationID: "run-1"},
			{ID: "h6", Reason: "r", From: &from, To: &to},
			{ID: "h7", Reason: "r"},
			{ID: "h8", Reason: "r", Actor: alice, Type: "x.*"},
		}
		wd.send(withHolds(c.batch(raws...), holds...))
		for seq, raw := range raws {
			var e specaudit.Event
			json.Unmarshal(raw, &e)
			got, _ := wd.s.store.holdsOn(t.Context(), "kigumi-0", uint64(seq+1))
			var sqlIDs, goIDs []string
			for _, h := range got {
				sqlIDs = append(sqlIDs, h.ID)
			}
			for _, h := range holds {
				if h.Covers(&e) {
					goIDs = append(goIDs, h.ID)
				}
			}
			slices.Sort(sqlIDs)
			if !slices.Equal(sqlIDs, goIDs) {
				t.Errorf("event %d: SQL %v, Covers %v", seq+1, sqlIDs, goIDs)
			}
		}
	})
}

// Replicas' batches can arrive out of order: the holds core read last stay,
// but a time that has not come yet does not keep new ones out.
func TestHoldsLatest(t *testing.T) {
	onBoth(t, func(t *testing.T) {
		wd := newWorld(t)
		now := time.Now()
		chains := map[string]*chain{"kigumi-0": newChain("kigumi-0"), "kigumi-1": newChain("kigumi-1")}
		for _, tc := range []struct {
			what, instance string
			at             time.Time
			hold           bool
			want           int64
		}{
			{"placed", "kigumi-0", now, true, 1},
			{"read before that", "kigumi-1", now.Add(-time.Second), false, 1},
			{"released", "kigumi-1", now.Add(time.Second), false, 0},
			{"read before that", "kigumi-0", now, true, 0},
			{"a clock far ahead", "kigumi-0", now.Add(time.Hour), false, 0},
			{"placed since", "kigumi-1", now.Add(2 * time.Second), true, 1},
		} {
			c := chains[tc.instance]
			b := c.batch(c.write(ev{typ: "a.b.c", actor: bob, at: now}))
			var holds []specaudit.Hold
			if tc.hold {
				holds = []specaudit.Hold{{ID: "hold-1", Reason: "r", Source: specaudit.HoldAPI, Created: now}}
			}
			b = withHolds(b, holds...)
			b.Log.HoldsAt = tc.at
			wd.send(b)
			if n, err := wd.s.store.activeHolds(t.Context()); err != nil || n != tc.want {
				t.Errorf("%s: %d holds, want %d (%v)", tc.what, n, tc.want, err)
			}
		}
	})
}
