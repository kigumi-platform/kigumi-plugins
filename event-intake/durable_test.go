package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog/observed"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store/storetest"
)

func (g *rig) eventOf(who, id, entity string, content map[string]any) (int, []result) {
	if content == nil {
		content = map[string]any{}
	}
	rec := g.send(who, "application/json", `{"events":[`+g.cdevent("taskrun.finished.0.2.0", id, content, map[string]any{"kigumiEntity": entity})+`]}`)
	return rec.Code, results(g.t, rec)
}

// Core refuses a call for one wrong event in it: only that one is left out.
func TestRefusedAlone(t *testing.T) {
	g := newRig(t)
	g.mu.Lock()
	g.coreDown, g.refuse = true, "bad"
	g.mu.Unlock()
	for _, id := range []string{"1", "2", "bad", "3", "4"} {
		if code, _ := g.eventOf("ci-dev", id, receipts, map[string]any{"taskName": id}); code != http.StatusOK {
			t.Fatal(code)
		}
	}
	g.start(`{}`)
	g.mu.Lock()
	g.coreDown = false
	g.mu.Unlock()
	var names []string
	for _, e := range g.published(4) {
		names = append(names, e["data"].(map[string]any)["name"].(string))
	}
	if strings.Join(names, "") != "1234" {
		t.Errorf("published %v", names)
	}
}

// Large events go to core in calls it takes; one over what core takes is
// told to its sender.
func TestLargeEvents(t *testing.T) {
	g := newRig(t)
	g.mu.Lock()
	g.coreDown = true
	g.mu.Unlock()
	var evs []string
	for i := range 60 {
		evs = append(evs, g.cdevent("taskrun.finished.0.2.0", fmt.Sprint(i), map[string]any{"log": strings.Repeat("x", 14<<10)}, map[string]any{"kigumiEntity": receipts}))
	}
	for i := 0; i < 3; i++ {
		for j := range evs {
			evs[j] = strings.Replace(evs[j], `"id":"`, fmt.Sprintf(`"id":"%d-`, i), 1)
		}
		if rec := g.send("ci-dev", "application/json", `{"events":[`+strings.Join(evs, ",")+`]}`); rec.Code != http.StatusOK {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	}
	g.start(`{}`)
	g.mu.Lock()
	g.coreDown = false
	g.mu.Unlock()
	g.published(180)
	// Counted as core counts it: < takes six bytes.
	if _, res := g.eventOf("ci-dev", "large", receipts, map[string]any{"log": strings.Repeat("<", 4<<10)}); res[0].Status != statusInvalid || !strings.Contains(res[0].Message, "16 KiB") {
		t.Errorf("over core's limit: %+v", res[0])
	}
}

// The source and id are the sender's to choose: another team's event with
// the same ones is no duplicate. Sent again after a day, it is a new event.
func TestDuplicateOfWhose(t *testing.T) {
	g := newRig(t)
	if _, res := g.eventOf("ci-ops", "same", billing, nil); res[0].Status != statusAccepted {
		t.Fatalf("%+v", res)
	}
	for _, want := range []string{statusAccepted, statusDuplicate} {
		if _, res := g.eventOf("ci-dev", "same", receipts, nil); res[0].Status != want {
			t.Errorf("%+v, want %s", res, want)
		}
	}
	g.published(2)
	g.start(`{}`)
	if _, res := g.eventOf("ci-dev", "same", receipts, nil); res[0].Status != statusDuplicate {
		t.Errorf("after a restart: %+v", res)
	}
	g.now = g.now.Add(25 * time.Hour)
	if _, res := g.eventOf("ci-dev", "same", receipts, nil); res[0].Status != statusAccepted {
		t.Errorf("a day later: %+v", res)
	}
	evs := g.published(3)
	if evs[0]["id"] == evs[1]["id"] || evs[1]["id"] == evs[2]["id"] {
		t.Errorf("ids %v %v %v", evs[0]["id"], evs[1]["id"], evs[2]["id"])
	}
}

// An event sent at the same moment by several calls is taken once.
func TestDuplicateAtOnce(t *testing.T) {
	g := newRig(t)
	got := make(chan string)
	for range 8 {
		go func() {
			_, res := g.eventOf("ci-dev", "race", receipts, nil)
			got <- res[0].Status
		}()
	}
	n := 0
	for range 8 {
		if <-got == statusAccepted {
			n++
		}
	}
	if n != 1 {
		t.Errorf("taken %d times", n)
	}
}

// Replicas count a sender's events together. A batch larger than a minute's
// events still goes, and is paid back at each of them.
func TestReplicasRateLimit(t *testing.T) {
	gs := replicas(t)
	for _, g := range gs {
		g.configure(`{"rateLimit":{"eventsPerMinute":2}}`)
	}
	n := 0
	send := func(g *rig, who string, events int) *httptest.ResponseRecorder {
		var evs []string
		for range events {
			n++
			evs = append(evs, g.cdevent("taskrun.finished.0.2.0", fmt.Sprint("r", n), map[string]any{}, map[string]any{"kigumiEntity": receipts}))
		}
		return g.send(who, "application/json", `{"events":[`+strings.Join(evs, ",")+`]}`)
	}
	for i, want := range []int{200, 200, 429, 429} {
		if rec := send(gs[i%2], "ci-dev", 1); rec.Code != want || want == 429 && rec.Header().Get("Retry-After") != "31" {
			t.Errorf("%d: %d %q", i, rec.Code, rec.Header().Get("Retry-After"))
		}
	}
	if rec := send(gs[0], "ci-ops", 6); rec.Code != http.StatusOK {
		t.Errorf("a batch over eventsPerMinute never goes: %d", rec.Code)
	}
	if rec := send(gs[1], "ci-ops", 1); rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "151" {
		t.Errorf("not paid back: %d %q", rec.Code, rec.Header().Get("Retry-After"))
	}
	for _, g := range gs {
		g.now = g.now.Add(150 * time.Second)
	}
	if rec := send(gs[1], "ci-ops", 1); rec.Code != http.StatusOK {
		t.Errorf("paid back: %d", rec.Code)
	}
}

// replicas are two rigs on one PostgreSQL schema.
func replicas(t *testing.T) []*rig {
	t.Helper()
	url := storetest.Schema(t)
	gs := []*rig{newRig(t), newRig(t)}
	gs[1].now = gs[0].now // each took its own, which can be a second apart
	for _, g := range gs {
		g.url = url
		g.start(`{}`)
	}
	return gs
}

// A replica that took no request, or one before another did, reports how
// the last one went all the same.
func TestReplicasStatus(t *testing.T) {
	gs := replicas(t)
	kept := func(g *rig) string {
		t.Helper()
		var mu sync.Mutex
		got := ""
		core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			mu.Lock()
			got = string(b)
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		}))
		defer core.Close()
		g.s.status = catalog.NewStatusReporter(core.URL, testToken)
		go g.s.status.Run(t.Context())
		if err := observed.Read(t.Context(), g.s.db, g.s.status); err != nil {
			t.Fatal(err)
		}
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
			mu.Lock()
			v := got
			mu.Unlock()
			if v != "" {
				return v
			}
		}
		return ""
	}
	for _, g := range gs {
		g.s.status = catalog.NewStatusReporter("http://127.0.0.1:1", testToken)
	}
	gs[0].s.reportReceiving(t.Context(), ghRef, request{Result: statusAccepted})
	gs[1].s.reportReceiving(t.Context(), ghRef, request{Result: statusUnmatched})
	for i, g := range gs {
		if v := kept(g); !strings.Contains(v, `"Unmatched"`) {
			t.Errorf("replica %d reports %s", i, v)
		}
	}
	gs[0].s.reportHooks(t.Context(), nil)
	var n int
	if err := gs[1].s.db.Row(t.Context(), `SELECT count(*) FROM observed`, nil, &n); err != nil || n != 0 {
		t.Errorf("%d kept of a removed one: %v", n, err)
	}
}

func TestEnvironment(t *testing.T) {
	e := cdevent{}
	e.Subject.Content = json.RawMessage(`{"environment":{"id":"production","source":"/argocd/eu"},"repository":{"id":"acme/receipts","source":"https://git.example.com/acme/receipts"}}`)
	if d := e.data("a", ""); d.Environment != "production" || d.Repository != "https://git.example.com/acme/receipts" {
		t.Errorf("environment %q, repository %q", d.Environment, d.Repository)
	}
}

// A stranger can't tell which incoming webhooks exist, nor push the tool's
// requests out of the Received tab.
func TestHookStrangers(t *testing.T) {
	g := hookRig(t, githubHook("github", `{"type": "hmac", "hmac": {"secret": "gh"}}`, `[]`), githubHook("nosecret", `{"type": "hmac", "hmac": {"secret": "missing"}}`, `[]`))
	base := "/_kigumi/cap/cdevents.v1/hooks/default/"
	large := strings.Repeat("x", defaultMaxBodyBytes+1)
	for body, want := range map[string]int{"{}": http.StatusUnauthorized, large: http.StatusRequestEntityTooLarge} {
		for _, name := range []string{"github", "nosecret", "nothing"} {
			if code := g.deliver(base+name, http.Header{"X-Hub-Signature-256": {"sha256=00"}}, body); code != want {
				t.Errorf("%s, %d bytes: %d, want %d", name, len(body), code, want)
			}
		}
	}
	const dev = "group:default/dev"
	list := func(r *received, owner string) []request {
		t.Helper()
		recs, err := r.list(t.Context(), ghRef, owner)
		if err != nil {
			t.Fatal(err)
		}
		return recs
	}
	for _, rec := range list(g.s.received, dev) {
		if rec.Result != resultRefused || rec.Exchange.Body != "" {
			t.Errorf("kept %+v", rec)
		}
	}

	// Another team's incoming webhook of the same name starts with none of
	// what was sent to the one before.
	if len(list(g.s.received, dev)) != 2 || len(list(g.s.received, "group:default/ops")) != 0 {
		t.Error("records don't follow the owner")
	}
	if err := g.s.received.only(t.Context(), map[string]string{ghRef: "group:default/ops"}); err != nil {
		t.Fatal(err)
	}
	if n := len(list(g.s.received, dev)); n != 0 {
		t.Errorf("%d left once another team has it", n)
	}
}
