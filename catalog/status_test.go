package main

import (
	"crypto/sha256"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

const statusPath = "/_kigumi/cap/entity-status.v1/entities/group/default/g1"

func report(s *server, body string, hdr ...string) int {
	return call(s, "PUT", statusPath, body, testToken, append([]string{"X-Kigumi-Caller", "hooks"}, hdr...)...).Code
}

func statusesOf(t *testing.T, s *server, hdr ...string) []entityStatus {
	t.Helper()
	rec := call(s, "GET", statusPath, "", testToken, hdr...)
	if rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	var out struct{ Items []entityStatus }
	json.Unmarshal(rec.Body.Bytes(), &out)
	return out.Items
}

func TestEntityStatusAPI(t *testing.T) {
	s, f := authzServer(t, authzFixture, "")
	now := time.Unix(1000, 0)
	s.now = func() time.Time { return now }
	ok := `{"conditions":[{"type":"Delivering","status":"True","reason":"Delivered","message":"The last delivery was sent"}]}`
	for name, c := range map[string]struct {
		body string
		hdr  []string
		code int
	}{
		"for a person":  {ok, []string{userHdr, "tok.en.sig"}, 403},
		"core itself":   {ok, []string{"X-Kigumi-Caller", "kigumi"}, 403},
		"no conditions": {`{"conditions":[]}`, nil, 400},
		"lower type":    {`{"conditions":[{"type":"ready","status":"True"}]}`, nil, 400},
		"bad status":    {`{"conditions":[{"type":"Ready","status":"Yes"}]}`, nil, 400},
		"bad reason":    {`{"conditions":[{"type":"Ready","status":"True","reason":"all good"}]}`, nil, 400},
		"twice":         {`{"conditions":[{"type":"Ready","status":"True"},{"type":"Ready","status":"False"}]}`, nil, 400},
		"unknown field": {`{"conditions":[{"type":"Ready","status":"True","extra":1}]}`, nil, 400},
		"bad severity":  {`{"conditions":[{"type":"Ready","status":"False","severity":"Fatal"}]}`, nil, 400},
		"long message":  {`{"conditions":[{"type":"Ready","status":"True","message":"` + strings.Repeat("x", 501) + `"}]}`, nil, 400},
		"ok":            {ok, nil, 204},
	} {
		if code := report(s, c.body, c.hdr...); code != c.code {
			t.Errorf("%s: %d, want %d", name, code, c.code)
		}
	}
	if code := call(s, "PUT", "/_kigumi/cap/entity-status.v1/entities/group/default/nope", ok, testToken, "X-Kigumi-Caller", "hooks").Code; code != 404 {
		t.Errorf("unknown entity: %d", code)
	}
	got := statusesOf(t, s)
	if len(got) != 1 || got[0].Plugin != "hooks" || got[0].Stale || len(got[0].Conditions) != 1 || !got[0].Conditions[0].LastTransitionTime.Equal(now.UTC()) {
		t.Fatalf("%+v", got)
	}

	// The same status later keeps its transition time; another moves it.
	now = now.Add(time.Minute)
	report(s, `{"conditions":[{"type":"Delivering","status":"True","reason":"Delivered","message":"Sent again"}]}`)
	if c := statusesOf(t, s)[0].Conditions[0]; !c.LastTransitionTime.Equal(time.Unix(1000, 0).UTC()) || c.Message != "Sent again" {
		t.Errorf("same status: %+v", c)
	}
	now = now.Add(time.Minute)
	report(s, `{"conditions":[{"type":"Delivering","status":"False","reason":"Rejected","message":"The endpoint answered 500"}]}`)
	if c := statusesOf(t, s)[0].Conditions[0]; !c.LastTransitionTime.Equal(now.UTC()) || c.Status != "False" {
		t.Errorf("new status: %+v", c)
	}

	// As a person: only of an entity they may read.
	if got := statusesOf(t, s, userHdr, "tok.en.sig"); len(got) != 1 {
		t.Errorf("as a person: %+v", got)
	}
	f.deny = denyRefs("group:default/g1")
	if rec := call(s, "GET", statusPath, "", testToken, userHdr, "tok.en.sig"); rec.Code != 404 {
		t.Errorf("unreadable entity: %d %s", rec.Code, rec.Body)
	}
	f.deny = nil

	if code := call(s, "DELETE", statusPath, "", testToken, "X-Kigumi-Caller", "hooks").Code; code != 204 {
		t.Errorf("delete: %d", code)
	}
	if got := statusesOf(t, s); len(got) != 0 {
		t.Errorf("after delete: %+v", got)
	}
}

// A status the entity changed after is stale; one of an entity gone goes.
func TestEntityStatusStaleAndPruned(t *testing.T) {
	st, ctx := newStatusStore(nil), t.Context()
	of := func(ref string, print [sha256.Size]byte) []entityStatus { got, _ := st.of(ctx, ref, print); return got }
	a, b := sha256.Sum256([]byte("a")), sha256.Sum256([]byte("b"))
	conds := func() []statusCondition { return []statusCondition{{Type: "Ready", Status: "True"}} }
	if changed, _ := st.set(ctx, "group:default/g1", "p", conds(), a, time.Unix(1, 0)); !changed {
		t.Fatal("first report changed nothing")
	}
	if changed, _ := st.set(ctx, "group:default/g1", "p", conds(), a, time.Unix(2, 0)); changed {
		t.Error("the same report changed something")
	}
	if got := of("group:default/g1", a); len(got) != 1 || got[0].Stale || !got[0].Updated.Equal(time.Unix(1, 0).UTC()) {
		t.Errorf("%+v", got)
	}
	if got := of("group:default/g1", b); !got[0].Stale {
		t.Error("not stale after the entity changed")
	}
	// Reporting the same again after the entity changed is not stale.
	if changed, _ := st.set(ctx, "group:default/g1", "p", conds(), b, time.Unix(3, 0)); !changed || of("group:default/g1", b)[0].Stale {
		t.Error("still stale after reporting on the changed entity")
	}
	st.set(ctx, "group:default/g9", "p", conds(), a, time.Unix(1, 0))
	st.prune(ctx, buildIndex([]*Entity{{APIVersion: "kigumi/v1", Kind: "Group", Metadata: Metadata{Namespace: "default", Name: "g1"}, Spec: map[string]any{}}}, nil), time.Unix(4, 0))
	if st.n != 1 || len(of("group:default/g9", a)) != 0 || len(of("group:default/g1", a)) != 1 {
		t.Errorf("prune: n=%d", st.n)
	}
	for i := range maxReportersEach - 1 {
		st.set(ctx, "group:default/g1", "p"+string(rune('a'+i)), conds(), a, time.Unix(1, 0))
	}
	if _, err := st.set(ctx, "group:default/g1", "late", conds(), a, time.Unix(1, 0)); err == nil {
		t.Error("more reporters than the limit")
	}
}

// The entity's page shows what plugins report, open when one fails.
func TestEntityStatusOnPage(t *testing.T) {
	s, _ := authzServer(t, authzFixture, "")
	report(s, `{"conditions":[{"type":"Delivering","status":"False","reason":"Rejected","message":"The endpoint answered 500"}]}`)
	b := get(s, "/catalog/group/default/g1").Body.String()
	for _, w := range []string{`entity-status" open>`, "Status: 1 plugin reports 1 problem", "<strong>hooks</strong>", "Delivering: Rejected", "The endpoint answered 500"} {
		if !strings.Contains(b, w) {
			t.Errorf("no %q in the page", w)
		}
	}
	if b := get(s, "/catalog/group/default/g2").Body.String(); strings.Contains(b, `entity-problems entity-status"`) {
		t.Error("a status panel without statuses")
	}
}

// A False condition of severity Info is no problem; the worst sets the tone.
func TestEntityStatusSeverity(t *testing.T) {
	s, _ := authzServer(t, authzFixture, "")
	page := func() string { return get(s, "/catalog/group/default/g1").Body.String() }
	report(s, `{"conditions":[{"type":"Active","status":"False","reason":"OutOfWindow","severity":"Info"}]}`)
	if b := page(); !strings.Contains(b, `k-tone-ok entity-problems entity-status">`) || !strings.Contains(b, "1 plugin reports all is well") ||
		!strings.Contains(b, `k-badge k-tone-info" title="Active is False`) {
		t.Errorf("info: %s", b)
	}
	report(s, `{"conditions":[{"type":"Active","status":"False","severity":"Info"},{"type":"Delivering","status":"False","severity":"Warning"}]}`)
	if b := page(); !strings.Contains(b, `k-tone-warning entity-problems entity-status" open>`) || !strings.Contains(b, "reports 1 problem") {
		t.Errorf("warning: %s", b)
	}
	report(s, `{"conditions":[{"type":"Ready","status":"False"},{"type":"Delivering","status":"False","severity":"Warning"}]}`)
	if b := page(); !strings.Contains(b, `k-tone-danger entity-problems entity-status" open>`) || !strings.Contains(b, "reports 2 problems") ||
		!strings.Contains(b, `k-badge k-tone-danger" title="Ready is False`) {
		t.Errorf("error: %s", b)
	}
}

// Ready, each plugin's summary, comes first on the page.
func TestEntityStatusReadyFirst(t *testing.T) {
	s, _ := authzServer(t, authzFixture, "")
	report(s, `{"conditions":[{"type":"Delivering","status":"True"},{"type":"Ready","status":"True"}]}`)
	b := get(s, "/catalog/group/default/g1").Body.String()
	if r, d := strings.Index(b, `title="Ready is True`), strings.Index(b, `title="Delivering is True`); r < 0 || d < 0 || r > d {
		t.Errorf("Ready at %d, Delivering at %d", r, d)
	}
	// The API answers them as reported.
	if c := statusesOf(t, s)[0].Conditions; c[0].Type != "Delivering" {
		t.Errorf("%+v", c)
	}
}
