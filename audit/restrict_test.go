package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
)

// recorded are the events of types the plugin has recorded so far, as
// JSON.
func recorded(types ...string) []string {
	var out []string
	for _, e := range contracts.AuditEvents() {
		if slices.Contains(types, e.Type) {
			b, _ := json.Marshal(e)
			out = append(out, string(b))
		}
	}
	return out
}

// bob's values the store holds, which his restriction hides.
var bobValues = []string{bob, `"name":"bob"`, "sess-bob-1", "tok-bob-1", "203.0.113.9", "BobBrowser/1.0"}

// restrictWorld is a store holding bob's events, events about him, and
// alice's, read by dana, who may read and export but not restrict; alice
// manages restrictions.
func restrictWorld(t *testing.T) (*world, *chain) {
	t.Helper()
	wd := newWorld(t)
	wd.core.setAllow(func(perm, _, sub string) bool {
		switch sub {
		case alice:
			return true
		case dana:
			return perm != wd.s.permRestrict()
		}
		return false
	})
	c := newChain("kigumi-0")
	at := time.Now().Add(-48 * time.Hour)
	wd.send(c.batch(
		c.write(ev{typ: "core.session.signin", actor: bob, session: "sess-bob-1", ip: "203.0.113.9", ua: "BobBrowser/1.0", at: at}),
		c.write(ev{typ: "auth.token.create", actor: bob, cred: "tok-bob-1", resource: entity("Component", "payments"), at: at.Add(time.Minute)}),
		c.write(ev{typ: "core.session.revoke", actor: alice, resource: &userBob, data: map[string]any{"session": "sess-bob-1", "note": "by " + bob}, at: at.Add(2 * time.Minute)}),
		c.write(ev{typ: "a.b.c", actor: alice, resource: entity("Component", "web"), at: at.Add(3 * time.Minute)}),
	))
	return wd, c
}

const dana = "user:default/dana"

var userBob = *entity("User", "bob")

// restrict places a restriction on bob as alice and fails the test if it
// is refused.
func restrict(t *testing.T, wd *world, body string) restriction {
	t.Helper()
	rec := wd.call("POST", "/api/audit/restrictions", alice, body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("restrict: %d %s", rec.Code, rec.Body)
	}
	var x restriction
	json.Unmarshal(rec.Body.Bytes(), &x)
	return x
}

func leaks(body string) []string {
	var out []string
	for _, v := range bobValues {
		if strings.Contains(body, v) {
			out = append(out, v)
		}
	}
	return out
}

// Once bob is restricted, nothing the store answers to others holds his
// values, on any path of the API: a path added later is covered too. The
// bundle alone keeps them, as evidence.
func TestRestrictionHidesEverywhere(t *testing.T) {
	wd, _ := restrictWorld(t)
	before := wd.call("GET", "/api/audit/events?since=10000h", dana, "")
	if len(leaks(before.Body.String())) == 0 {
		t.Fatal("bob's values are not in the store to begin with")
	}
	x := restrict(t, wd, `{"subject":"`+bob+`","reason":"DSR-42","confirm":"`+bob+`"}`)
	if !regexp.MustCompile(`^pseudo:[0-9a-f]{16}$`).MatchString(x.Pseudonym) || x.CreatedBy != alice {
		t.Fatalf("restriction %+v", x)
	}

	// Every GET path the API documents, as dana.
	paths := regexp.MustCompile(`(?m)^  (/\S+):\n    get:`).FindAllStringSubmatch(string(openapiDoc), -1)
	if len(paths) < 8 {
		t.Fatalf("found %d GET paths in openapi.yml", len(paths))
	}
	for _, m := range paths {
		path := m[1]
		switch path {
		case "/bundle":
			continue // the evidence, as core signed it; tested below
		case "/openapi.yml", "/schema":
			continue
		}
		var targets []string
		switch path {
		case "/events/{instance}/{seq}":
			for seq := 1; seq <= 4; seq++ {
				targets = append(targets, fmt.Sprintf("/events/kigumi-0/%d", seq))
			}
		case "/events", "/export":
			for _, q := range []string{"since=10000h", "since=10000h&format=csv", "since=10000h&actor=" + url.QueryEscape(bob),
				"since=10000h&resource=" + url.QueryEscape(bob), "since=10000h&entity=" + url.QueryEscape(bob)} {
				targets = append(targets, path+"?"+q)
			}
		case "/restrictions/preview":
			targets = append(targets, path+"?subject="+url.QueryEscape(bob))
		default:
			targets = append(targets, path)
		}
		for _, target := range targets {
			rec := wd.call("GET", "/api/audit"+target, dana, "")
			if l := leaks(rec.Body.String()); len(l) > 0 {
				t.Errorf("GET %s (%d) shows %v", target, rec.Code, l)
			}
		}
	}

	// The pickers, which list values from the store.
	for _, picker := range []string{"actor", "resource"} {
		rec := wd.call("GET", "/_kigumi/cap/picker.v1/pickers/"+picker+"?limit=50", dana, "")
		if rec.Code != http.StatusOK || len(leaks(rec.Body.String())) > 0 {
			t.Errorf("%s picker: %d %s", picker, rec.Code, rec.Body)
		}
		rec = wd.call("GET", "/_kigumi/cap/picker.v1/pickers/"+picker+"/values?value="+url.QueryEscape(bob), dana, "")
		if strings.Contains(rec.Body.String(), `"found":true`) || strings.Contains(rec.Body.String(), `"count"`) {
			t.Errorf("%s lookup finds bob: %s", picker, rec.Body)
		}
	}

	// His pseudonym finds his events, hidden, and says so.
	var p eventsPage
	wd.get("/events?since=10000h&actor="+url.QueryEscape(x.Pseudonym), dana, &p)
	if len(p.Items) != 2 || !p.Items[0].Restricted || !strings.Contains(string(p.Items[0].Event), x.Pseudonym) {
		t.Errorf("by pseudonym: %v", p.seqs())
	}
	// Events about him, done by others, hide him too.
	var it item
	wd.get("/events/kigumi-0/3", dana, &it)
	if !it.Restricted || !strings.Contains(string(it.Event), x.Pseudonym) || !strings.Contains(string(it.Event), `"restricted"`) {
		t.Errorf("alice's event about bob: %s", it.Event)
	}
	// Others' events that do not name him are as core wrote them.
	var plain item
	wd.get("/events/kigumi-0/4", dana, &plain)
	if plain.Restricted {
		t.Errorf("alice's own event marked restricted: %s", plain.Event)
	}

	// The bundle is the evidence: as core signed it.
	if rec := wd.call("GET", "/api/audit/bundle?since=1000h", dana, ""); rec.Code != http.StatusOK {
		t.Errorf("bundle: %d", rec.Code)
	}

	// Bob reads his own events as they are.
	wd.core.setAllow(func(perm, _, sub string) bool {
		return sub == alice || sub == dana && perm != wd.s.permRestrict()
	})
	var own eventsPage
	wd.get("/events?since=10000h", bob, &own)
	if len(own.Items) != 2 || own.Items[0].Restricted || !strings.Contains(string(own.Items[0].Event), bob) {
		t.Errorf("bob's own: %d items", len(own.Items))
	}
	exp := wd.call("GET", "/api/audit/export?since=10000h", bob, "")
	if !strings.Contains(exp.Body.String(), "sess-bob-1") {
		t.Errorf("bob's own export hides him from himself: %s", exp.Body)
	}

	// Lifted, he shows again.
	rec := wd.call("POST", "/api/audit/restrictions/"+x.ID+"/lift", alice, `{"reason":"Request withdrawn"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("lift: %d %s", rec.Code, rec.Body)
	}
	after := wd.call("GET", "/api/audit/events?since=10000h", dana, "")
	if len(leaks(after.Body.String())) == 0 {
		t.Error("lifted, bob is still hidden")
	}
}

// A restriction covers events up to its cutoff: what bob does after it
// shows, and searching for him finds only that.
func TestRestrictionCutoff(t *testing.T) {
	wd, c := restrictWorld(t)
	cutoff := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	restrict(t, wd, `{"subject":"`+bob+`","reason":"DSR-42","confirm":"`+bob+`","cutoff":"`+cutoff+`"}`)
	wd.send(c.batch(c.write(ev{typ: "core.session.signin", actor: bob, session: "sess-bob-2", at: time.Now()})))
	var p eventsPage
	wd.get("/events?since=10000h&actor="+url.QueryEscape(bob), dana, &p)
	if !slices.Equal(p.seqs(), []uint64{5}) || p.Items[0].Restricted {
		t.Errorf("bob after the cutoff: %v", p.seqs())
	}
}

// Events of a restricted person that arrive later, such as when the store
// is filled again, are hidden like the rest, values of theirs included.
func TestRestrictionCoversRefill(t *testing.T) {
	wd, c := restrictWorld(t)
	restrict(t, wd, `{"subject":"`+bob+`","reason":"DSR-42","confirm":"`+bob+`"}`)
	old := time.Now().Add(-30 * time.Hour)
	wd.send(c.batch(c.write(ev{typ: "core.session.signin", actor: bob, session: "sess-bob-9", ip: "198.51.100.4", at: old})))
	rec := wd.call("GET", "/api/audit/events?since=10000h", dana, "")
	for _, v := range []string{bob, "sess-bob-9", "198.51.100.4"} {
		if strings.Contains(rec.Body.String(), v) {
			t.Errorf("a later event shows %s", v)
		}
	}
}

// Only those who manage restrictions place, list and lift them; nobody
// restricts their own events; the wrong person is not restricted by a
// slip; placing and lifting are recorded naming the pseudonym only.
func TestRestrictionRules(t *testing.T) {
	wd, _ := restrictWorld(t)
	recordedBefore := len(recorded(wd.s.typeRestrict(), wd.s.typeLift()))
	post := func(as, body string) int {
		return wd.call("POST", "/api/audit/restrictions", as, body).Code
	}
	ok := `{"subject":"` + bob + `","reason":"DSR-42","confirm":"` + bob + `"}`
	for _, c := range []struct {
		as, body string
		code     int
	}{
		{dana, ok, http.StatusForbidden},
		{bob, ok, http.StatusForbidden},
		{alice, `{"subject":"` + bob + `","reason":"DSR-42","confirm":"user:default/bobby"}`, http.StatusBadRequest},
		{alice, `{"subject":"` + alice + `","reason":"mine","confirm":"` + alice + `"}`, http.StatusForbidden},
		{alice, `{"subject":"serviceaccount:default/ci","reason":"x","confirm":"serviceaccount:default/ci"}`, http.StatusBadRequest},
		{alice, `{"subject":"` + bob + `","reason":"","confirm":"` + bob + `"}`, http.StatusBadRequest},
		{alice, `{"subject":"` + bob + `","reason":"x","confirm":"` + bob + `","cutoff":"2999-01-01"}`, http.StatusBadRequest},
		{alice, ok, http.StatusCreated},
		{alice, ok, http.StatusConflict},
	} {
		if got := post(c.as, c.body); got != c.code {
			t.Errorf("%s %s: %d, want %d", c.as, c.body, got, c.code)
		}
	}
	for _, as := range []string{dana, bob} {
		if code := wd.get("/restrictions", as, nil); code != http.StatusForbidden {
			t.Errorf("%s lists: %d", as, code)
		}
	}
	var list struct{ Items []restriction }
	wd.get("/restrictions", alice, &list)
	if len(list.Items) != 1 || list.Items[0].Subject != bob {
		t.Fatalf("list %+v", list)
	}
	var preview map[string]any
	if code := wd.get("/restrictions/preview?subject="+url.QueryEscape(bob), alice, &preview); code != http.StatusOK || preview["did"] != float64(2) || preview["about"] != float64(1) {
		t.Errorf("preview %d %v", code, preview)
	}
	id := list.Items[0].ID
	if rec := wd.call("POST", "/api/audit/restrictions/"+id+"/lift", dana, `{"reason":"x"}`); rec.Code != http.StatusForbidden {
		t.Errorf("dana lifts: %d", rec.Code)
	}
	if rec := wd.call("POST", "/api/audit/restrictions/restriction-nope/lift", alice, `{"reason":"x"}`); rec.Code != http.StatusNotFound {
		t.Errorf("unknown: %d", rec.Code)
	}
	if rec := wd.call("POST", "/api/audit/restrictions/"+id+"/lift", alice, `{"reason":"Withdrawn"}`); rec.Code != http.StatusOK {
		t.Errorf("lift: %d %s", rec.Code, rec.Body)
	}
	wd.get("/restrictions", alice, &list)
	if list.Items[0].Lifted == nil || list.Items[0].LiftedBy != alice {
		t.Errorf("lifted %+v", list.Items[0])
	}
	// The trail names bob only by the pseudonym.
	got := recorded(wd.s.typeRestrict(), wd.s.typeLift())
	for _, e := range got {
		if strings.Contains(e, bob) {
			t.Errorf("recorded %s", e)
		}
	}
	if n := len(got) - recordedBefore; n != 2 {
		t.Errorf("recorded %d, want 2", n)
	}
}

// A restriction the trail records but the store does not keep, as after
// audit.db was lost and filled again, is a problem the plugin reports: it
// can no longer mask its person. One just placed is not, as it is recorded
// before it is kept.
func TestRestrictionsLost(t *testing.T) {
	wd, c := restrictWorld(t)
	x := restrict(t, wd, `{"subject":"`+bob+`","reason":"DSR-42","confirm":"`+bob+`"}`)
	old := time.Now().Add(-time.Hour)
	wd.send(c.batch(c.write(ev{typ: wd.s.typeRestrict(), actor: alice, data: map[string]any{"id": x.ID}, at: old})))
	wd.s.checkRestrictions(context.Background())
	if cond, _ := wd.s.health.Get(condRestrictions); cond.Status != health.True || cond.Reason != "AllKept" {
		t.Fatalf("kept: %+v", cond)
	}
	wd.send(c.batch(c.write(ev{typ: wd.s.typeRestrict(), actor: alice, data: map[string]any{"id": "restriction-new"}, at: time.Now()})))
	wd.s.checkRestrictions(context.Background())
	if cond, _ := wd.s.health.Get(condRestrictions); cond.Status != health.True {
		t.Errorf("one just recorded: %+v", cond)
	}
	wd.send(c.batch(c.write(ev{typ: wd.s.typeRestrict(), actor: alice, data: map[string]any{"id": "restriction-gone"}, at: old})))
	wd.s.checkRestrictions(context.Background())
	if cond, _ := wd.s.health.Get(condRestrictions); cond.Status != health.False || cond.Reason != "Lost" ||
		!strings.Contains(cond.Message, "restriction-gone") {
		t.Errorf("lost: %+v", cond)
	}
}

// A lost restriction is listed with what the trail tells of it, and is no
// longer lost once another is placed for it, or when it had been lifted:
// at once, and after the store was filled from the trail again.
func TestRestrictionPlacedAgain(t *testing.T) {
	wd, c := restrictWorld(t)
	old := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	cutoff := old.Add(-time.Hour)
	place := func(data map[string]any) {
		wd.send(c.batch(c.write(ev{typ: wd.s.typeRestrict(), actor: alice, data: data, at: old})))
	}
	place(map[string]any{"id": "restriction-gone", "pseudonym": "pseudo:0123456789abcdef", "cutoff": cutoff.Format(time.RFC3339), "reason": "DSR-42"})
	place(map[string]any{"id": "restriction-lifted"})
	wd.send(c.batch(c.write(ev{typ: wd.s.typeLift(), actor: alice, data: map[string]any{"id": "restriction-lifted"}, at: old.Add(time.Minute)})))
	lost := func() []lostRestriction {
		t.Helper()
		var page struct {
			Lost []lostRestriction `json:"lost"`
		}
		rec := wd.call("GET", "/api/audit/restrictions", alice, "")
		if json.Unmarshal(rec.Body.Bytes(), &page); rec.Code != 200 || page.Lost == nil {
			t.Fatalf("list: %d %s", rec.Code, rec.Body)
		}
		return page.Lost
	}
	want := lostRestriction{ID: "restriction-gone", Pseudonym: "pseudo:0123456789abcdef", Cutoff: cutoff, Reason: "DSR-42", Created: old, CreatedBy: alice}
	if got := lost(); len(got) != 1 || got[0] != want {
		t.Fatalf("lost %+v, want %+v", got, want)
	}
	again := func(id string) string {
		return `{"subject":"` + bob + `","reason":"DSR-42","confirm":"` + bob + `","replaces":"` + id + `"}`
	}
	if rec := wd.call("POST", "/api/audit/restrictions", alice, again("restriction-lifted")); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "not_lost") {
		t.Errorf("one not lost: %d %s", rec.Code, rec.Body)
	}
	x := restrict(t, wd, again("restriction-gone"))
	if x.Replaces != "restriction-gone" || !x.Cutoff.Equal(cutoff) {
		t.Errorf("placed %+v, want the lost one's cutoff", x)
	}
	if got := recorded(wd.s.typeRestrict()); !strings.Contains(got[len(got)-1], `"replaces":"restriction-gone"`) {
		t.Errorf("recorded %s", got[len(got)-1])
	}
	if got := lost(); len(got) != 0 {
		t.Errorf("still lost: %+v", got)
	}
	wd.s.checkRestrictions(context.Background())
	if cond, _ := wd.s.health.Get(condRestrictions); cond.Status != health.True {
		t.Errorf("condition: %+v", cond)
	}
	// Lost once more, the trail alone says which was replaced.
	if _, err := wd.s.store.db.Exec(`DELETE FROM restrictions`); err != nil {
		t.Fatal(err)
	}
	place(map[string]any{"id": x.ID, "replaces": "restriction-gone"})
	if got := lost(); len(got) != 1 || got[0].ID != x.ID {
		t.Errorf("lost again: %+v", got)
	}
}

// A store made before restrictions could replace lost ones keeps them.
func TestRestrictionsMigrate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.db")
	st, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`ALTER TABLE restrictions DROP COLUMN replaces;
		INSERT INTO restrictions (id, subject, pseudonym, cutoff, reason, created, created_by) VALUES ('restriction-1', 'user:default/bob', 'pseudo:1', 1, 'DSR-1', 1, 'user:default/alice')`); err != nil {
		t.Fatal(err)
	}
	st.Close()
	for range 2 { // and opening it again changes nothing
		if st, err = openStore(path); err != nil {
			t.Fatal(err)
		}
		items, err := st.restrictions(t.Context())
		if err != nil || len(items) != 1 || items[0].ID != "restriction-1" || items[0].Replaces != "" {
			t.Errorf("kept %+v %v", items, err)
		}
		st.Close()
	}
}
