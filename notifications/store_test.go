package main

import (
	"errors"
	"fmt"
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

func TestInboxStore(t *testing.T) {
	storetest.Run(t, migrations, func(t *testing.T, e *storetest.Env) {
		ctx, db := t.Context(), e.Open(t)
		var told []string
		st := &store{db: db, onChange: func(users ...string) { told = append(told, users...) }}
		at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		var all []inboxCopy // more than one statement holds
		for i := range atOnce + 5 {
			all = append(all, inboxCopy{User: fmt.Sprint("user:default/u", i), Reason: reason{Type: reasonDirect}})
		}
		send := func(to []inboxCopy, title, severity, key string, max int) {
			t.Helper()
			at = at.Add(time.Minute)
			err := db.Tx(ctx, func(tx *records.Tx) error {
				return deliver(tx, to, note{Plugin: "p", Topic: "t", Title: title, Severity: severity, Key: key, At: at}, max)
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		titles := func(user string) string {
			t.Helper()
			box, _, err := st.list(ctx, user)
			if err != nil {
				t.Fatal(err)
			}
			var out []string
			for _, n := range box {
				out = append(out, n.Title)
			}
			return strings.Join(out, " ")
		}
		u0, last := all[:1], all[len(all)-1].User
		send(all, "a", "info", "k", 3)
		send(u0, "b", "danger", "", 3)
		send(all, "a2", "info", "k", 3) // in place of a
		if got := titles(all[0].User); got != "b a2" || titles(last) != "a2" {
			t.Errorf("%q, %q", got, titles(last))
		}
		send(u0, "c", "warning", "", 3)
		send(u0, "d", "info", "", 3) // b, the oldest, goes
		if got := titles(all[0].User); got != "c d a2" {
			t.Errorf("trimmed: %q", got)
		}
		box, _, _ := st.list(ctx, all[0].User)
		if n, err := st.markRead(ctx, all[0].User, []string{box[0].ID, "nope"}, false); err != nil || n != 2 || titles(all[0].User) != "d a2 c" {
			t.Errorf("read: %d %v %q", n, err, titles(all[0].User))
		}
		if n, err := st.dismiss(ctx, last, []string{box[1].ID}); err != nil || n != 1 {
			t.Errorf("dismissed someone else's: %d %v", n, err)
		}
		if n, err := st.markRead(ctx, all[0].User, nil, true); err != nil || n != 0 {
			t.Errorf("read all: %d %v", n, err)
		}
		if !slices.Equal(told, []string{all[0].User, all[0].User}) {
			t.Errorf("told %v", told)
		}
		told = nil
		if err := st.expire(ctx, at); err != nil || len(told) != len(all) || titles(all[0].User) != "d" || titles(last) != "" {
			t.Errorf("expired: %v, told %d, %q", err, len(told), titles(all[0].User))
		}
	})
}

// Deliveries come in pages by number (offset, with how many match in all)
// or after one given, which need not match the filters still.
func TestDeliveryPages(t *testing.T) {
	storetest.Run(t, migrations, func(t *testing.T, e *storetest.Env) {
		ctx, db := t.Context(), e.Open(t)
		l := &deliveryLog{db}
		add := func(ds []*delivery, max int) {
			t.Helper()
			if err := db.Tx(ctx, func(tx *records.Tx) error { return addDeliveries(tx, ds, max) }); err != nil {
				t.Fatal(err)
			}
		}
		var ds []*delivery
		for i := range 7 {
			st := statusSent
			if i%2 == 1 {
				st = statusFailed
			}
			ds = append(ds, &delivery{ID: fmt.Sprintf("d%d", i), Channel: "email", Status: st, To: address{Ref: fmt.Sprint("user:default/", i%2)}})
		}
		add(ds, 100)
		ids := func(ds []delivery) (out []string) {
			for _, d := range ds {
				out = append(out, d.ID)
			}
			return out
		}
		any, sent := deliveryFilter{}, deliveryFilter{Status: statusSent}
		for _, c := range []struct {
			f           deliveryFilter
			after       string
			skip, limit int
			want        []string
			next        string
			total       int
		}{
			{any, "", 0, 3, []string{"d0", "d1", "d2"}, "d2", 7},
			{any, "", 3, 3, []string{"d3", "d4", "d5"}, "d5", 7},
			{any, "", 6, 3, []string{"d6"}, "", 7},
			{any, "", 9, 3, nil, "", 7},
			{any, "d2", 0, 3, []string{"d3", "d4", "d5"}, "d5", 7},
			{sent, "", 0, 2, []string{"d0", "d2"}, "d2", 4},
			{sent, "", 2, 2, []string{"d4", "d6"}, "", 4},
			{sent, "d1", 0, 2, []string{"d2", "d4"}, "d4", 4}, // d1 failed: after it all the same
			{deliveryFilter{Recipients: []string{"user:default/1", "group:default/x"}, Channel: "email"}, "", 0, 5, []string{"d1", "d3", "d5"}, "", 3},
			{deliveryFilter{Recipients: []string{}}, "", 0, 5, nil, "", 0},
		} {
			got, next, total, err := l.page(ctx, c.f, c.after, c.skip, c.limit)
			if err != nil || !slices.Equal(ids(got), c.want) || next != c.next || total != c.total {
				t.Errorf("%+v after %q skip %d limit %d: %v next %q of %d, %v; want %v next %q of %d", c.f, c.after, c.skip, c.limit, ids(got), next, total, err, c.want, c.next, c.total)
			}
		}
		// The oldest done go beyond max, those that wait never.
		add([]*delivery{{ID: "w", Channel: "x", Status: statusPending}}, 3)
		add([]*delivery{{ID: "new", Channel: "x", Status: statusSent}}, 2)
		if got, _, _, err := l.page(ctx, any, "", 0, 9); err != nil || !slices.Equal(ids(got), []string{"new", "w"}) {
			t.Errorf("kept %v %v", ids(got), err)
		}
	})
}

// Replicas that look at once take each waiting delivery once between them.
func TestDeliveriesDueOnce(t *testing.T) {
	storetest.Run(t, migrations, func(t *testing.T, e *storetest.Env) {
		ctx, db := t.Context(), e.Open(t)
		l := &deliveryLog{db}
		now := time.Now()
		var ds []*delivery
		for i := range 40 {
			ds = append(ds, &delivery{ID: fmt.Sprint("d", i), Channel: "email", Status: statusPending, Created: now})
		}
		ds[0].Next = now.Add(time.Hour)
		if err := db.Tx(ctx, func(tx *records.Tx) error { return addDeliveries(tx, ds, 100) }); err != nil {
			t.Fatal(err)
		}
		var (
			wg   sync.WaitGroup
			mu   sync.Mutex
			took = map[string]int{}
		)
		for range 6 {
			wg.Go(func() {
				got, err := l.due(ctx, now, 50)
				if err != nil {
					t.Error(err)
				}
				mu.Lock()
				defer mu.Unlock()
				for _, d := range got {
					took[d.ID]++
				}
			})
		}
		wg.Wait()
		if len(took) != 39 || took["d0"] != 0 {
			t.Errorf("%d taken", len(took))
		}
		for id, n := range took {
			if n != 1 {
				t.Errorf("%s taken %d times", id, n)
			}
		}
		if n, oldest, err := l.pending(ctx); err != nil || n["email"] != 40 || !oldest["email"].Equal(now) {
			t.Errorf("%v %v %v", n, oldest, err)
		}
		// One whose replica stopped is due again.
		if got, err := l.due(ctx, now.Add(leaseFor), 50); err != nil || len(got) != 39 {
			t.Errorf("again: %d %v", len(got), err)
		}
		if _, err := l.update(ctx, "d1", func(*delivery) error { return errRefused }); !errors.Is(err, errRefused) {
			t.Errorf("refused: %v", err)
		}
		if _, err := l.update(ctx, "nope", func(*delivery) error { return nil }); !errors.Is(err, errNotFound) {
			t.Errorf("none: %v", err)
		}
	})
}

func TestChoicesAndSilences(t *testing.T) {
	storetest.Run(t, migrations, func(t *testing.T, e *storetest.Env) {
		ctx, db := t.Context(), e.Open(t)
		p := &prefStore{db}
		for _, c := range []prefs{{Popups: "all"}, {Popups: "off"}} {
			if err := p.set(ctx, "a", c); err != nil {
				t.Fatal(err)
			}
		}
		if all, err := p.of(ctx, []string{"a", "b"}); err != nil || len(all) != 1 || all["a"].Popups != "off" {
			t.Errorf("%v %v", all, err)
		}
		if err := p.set(ctx, "a", prefs{}); err != nil {
			t.Fatal(err)
		}
		if all, err := p.of(ctx, []string{"a"}); err != nil || len(all) != 0 {
			t.Errorf("forgotten: %v %v", all, err)
		}

		ss := &silences{db}
		now := time.Now().UTC().Truncate(time.Second)
		x := &silence{ID: "s1", Scope: scopeGlobal, Matchers: []matcher{{Name: "plugin", Op: "=~", Value: "a.*"}}, Starts: now, Ends: now.Add(time.Hour), Created: now, Comment: "c"}
		if err := ss.add(ctx, x); err != nil {
			t.Fatal(err)
		}
		all, err := ss.all(ctx)
		if err != nil || silencedBy(all, &subject{Plugin: "abc"}, now) != "s1" || silencedBy(all, &subject{Plugin: "b"}, now) != "" {
			t.Errorf("%v %v", all, err)
		}
		yes := func(*silence) bool { return true }
		if _, err := ss.end(ctx, "s1", "u", now, func(*silence) bool { return false }); !errors.Is(err, errNotFound) {
			t.Errorf("not theirs: %v", err)
		}
		if got, err := ss.end(ctx, "s1", "u", now.Add(time.Minute), yes); err != nil || got.EndedBy != "u" {
			t.Errorf("ended: %+v %v", got, err)
		}
		if got, err := ss.end(ctx, "s1", "v", now.Add(2*time.Minute), yes); !errors.Is(err, errEnded) || got.EndedBy != "u" {
			t.Errorf("ended twice: %+v %v", got, err)
		}
		// A change in force: the end in place, what it matches in a new one.
		x = &silence{ID: "s2", Scope: scopeGlobal, Matchers: []matcher{{Name: "plugin", Op: "=", Value: "a"}}, Starts: now, Ends: now.Add(time.Hour), Created: now, Comment: "c", By: "u"}
		if err := ss.add(ctx, x); err != nil {
			t.Fatal(err)
		}
		c := silenceChange{Matchers: x.Matchers, Ends: now.Add(30 * time.Minute), Comment: "d"}
		if was, got, err := ss.change(ctx, "s2", "s3", "v", c, now, yes); err != nil || got.ID != "s2" || got.Revision != 1 || got.ChangedBy != "v" || got.By != "u" || was.Comment != "c" {
			t.Errorf("changed: %+v %+v %v", was, got, err)
		}
		if _, _, err := ss.change(ctx, "s2", "s3", "w", c, now, yes); !errors.Is(err, errChanged) {
			t.Errorf("from an old revision: %v", err)
		}
		c.Revision, c.Matchers = 1, []matcher{{Name: "plugin", Op: "=~", Value: "b.*"}}
		if _, got, err := ss.change(ctx, "s2", "s3", "v", c, now.Add(time.Minute), yes); err != nil || got.ID != "s3" || got.By != "v" || !got.Starts.Equal(now.Add(time.Minute)) {
			t.Errorf("replaced: %+v %v", got, err)
		}
		at := now.Add(2 * time.Minute)
		if all, err = ss.all(ctx); err != nil || silencedBy(all, &subject{Plugin: "a"}, at) != "" || silencedBy(all, &subject{Plugin: "bc"}, at) != "s3" {
			t.Errorf("after: %v %v", all, err)
		}
		if past, err := ss.visible(ctx, "expired", at, yes); err != nil || len(past) != 2 || past[0].ID != "s1" && past[0].ID != "s2" || past[0].Ends.Before(past[1].Ends) {
			t.Errorf("past: %+v %v", past, err)
		}
		if err := ss.prune(ctx, now.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		if all, _ := ss.all(ctx); len(all) != 0 {
			t.Errorf("pruned: %v", all)
		}
	})
}

// With the database away, nothing is answered as if it were empty, and a
// sender is told to try again.
func TestStoreDown(t *testing.T) {
	g := newRig(t)
	g.do("PUT", "/_kigumi/config", `{}`, nil, nil)
	db, err := records.Open(t.Context(), records.Options{URL: "postgres://127.0.0.1:1/none", Migrations: migrations})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := newServer(defaultPluginName, testToken, db, g.core.srv.URL, "")
	s.now, s.started = g.s.now, g.now
	s.configured.Store(true)
	g.s = s
	down := func(what string, rec *httptest.ResponseRecorder) {
		t.Helper()
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "store_unavailable") {
			t.Errorf("%s: %d %s", what, rec.Code, rec.Body)
		}
	}
	down("send", g.send("auth-token", expiring))
	for _, path := range []string{inboxPath, "/_kigumi/cap/badge.v1/badges", "/api/notifications/notifications", "/api/notifications/preferences", "/api/notifications/silences", "/api/notifications/deliveries"} {
		down(path, g.do("GET", path, "", &alice, nil))
	}
	down("read", g.do("POST", "/api/notifications/notifications/read", `{"all":true}`, &alice, nil))
	down("choose", g.do("PUT", "/api/notifications/preferences", `{"popups":"all"}`, &alice, nil))
	down("retry", g.do("POST", "/api/notifications/deliveries/0123456789abcdef01234567/retry", "", &alice, nil))
}
