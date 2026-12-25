package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/identity"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/serviceaccount"
	"kigumi.sadman.xyz/kigumi/spec/plugintest"
)

const testToken = "test-token"

// contracts checks every response the tests get against the plugin
// protocol and cdevents.v1.
var contracts = plugintest.New(testToken).Provides("cdevents.v1", "entity-validator.v1", "catalog-entity-ui.v1").Config("README.md")

func TestMain(m *testing.M) {
	if os.Getenv("EVENT_INTAKE_TEST_LOG") == "" {
		slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	}
	os.Exit(contracts.Main(m))
}

// The catalog, as the fake core has it: dev owns receipts and its
// Repositories; ops owns billing.
const (
	receipts     = "component:default/receipts"
	billing      = "component:default/billing"
	receiptsRepo = "repository:default/receipts"
	receiptsImg  = "repository:default/receipts-image"
	gitURL       = "https://git.example.com/acme/receipts"
	ociURL       = "oci://ghcr.io/acme/receipts"
)

// allow: ci-dev sends and reads events about dev's entities, ci-ops about
// ops's, nobody reads nothing.
func allow(who, perm, ref string) bool {
	devs := ref == receipts || ref == receiptsRepo || ref == receiptsImg
	hook := strings.HasPrefix(ref, hookKind+":default/")
	switch who {
	case "dev-reader": // sees what came, not the payloads
		return hook && perm == "event-intake.delivery.read"
	case "dev-lead":
		return hook && (perm == "event-intake.delivery.read" || perm == "event-intake.payload.read")
	case "ci-dev":
		return devs
	case "ci-ops":
		return ref == billing
	}
	return false
}

type rig struct {
	t    *testing.T
	s    *server
	dir  string
	core *httptest.Server
	now  time.Time

	mu       sync.Mutex
	events   []map[string]any
	hooks    []string // IncomingWebhook entities, as JSON
	audited  int      // audit events reported before the rig
	coreDown bool
	refuse   string // core refuses a call with an event of this name
	stop     context.CancelFunc
}

func newRig(t *testing.T) *rig {
	g := &rig{t: t, dir: t.TempDir(), now: time.Now().UTC().Truncate(time.Second), audited: len(contracts.AuditEvents())}
	g.core = httptest.NewServer(contracts.Core(http.HandlerFunc(g.fakeCore)))
	t.Cleanup(g.core.Close)
	g.start(`{}`)
	return g
}

// start runs the plugin on the rig's data directory, as after a restart.
func (g *rig) start(cfg string) {
	g.t.Helper()
	if g.stop != nil {
		g.stop()
	}
	s, err := newServer(testToken, g.core.URL, g.dir)
	if err != nil {
		g.t.Fatal(err)
	}
	s.now = func() time.Time { return g.now }
	s.verify = func(_ context.Context, tok string) (identity.Identity, error) {
		if tok == "bad" {
			return identity.Identity{}, errors.New("bad token")
		}
		return identity.Identity{Sub: "serviceaccount:default/" + tok}, nil
	}
	s.hooks.Fetch = func(context.Context) (map[string]*hook, bool, error) {
		g.mu.Lock()
		defer g.mu.Unlock()
		out := map[string]*hook{}
		for _, raw := range g.hooks {
			var e hookEntity
			if err := json.Unmarshal([]byte(raw), &e); err != nil {
				g.t.Fatal(err)
			}
			h, err := readHook(&e)
			if err != nil {
				g.t.Fatal(err)
			}
			out[e.Metadata.Namespace+"/"+e.Metadata.Name] = h
		}
		return out, true, nil
	}
	// Accounts: ci-dev is dev's and ci-ops ops's, the token their name.
	s.assume = func(_ context.Context, sub, _ string) (string, serviceaccount.Account, error) {
		name, _ := strings.CutPrefix(sub, "serviceaccount:default/")
		owner := map[string]string{"ci-dev": "group:default/dev", "ci-ops": "group:default/ops"}[name]
		if owner == "" {
			return "", serviceaccount.Account{}, serviceaccount.ErrNoAccount
		}
		return name, serviceaccount.Account{Sub: sub, Owner: owner}, nil
	}
	g.s = s
	g.configure(cfg)
	ctx, cancel := context.WithCancel(context.Background())
	g.stop = cancel
	g.t.Cleanup(cancel)
	s.run(ctx)
}

func (g *rig) configure(cfg string) {
	g.t.Helper()
	if rec := g.do("PUT", "/_kigumi/config", "", nil, cfg); rec.Code != http.StatusNoContent {
		g.t.Fatalf("config: %d %s", rec.Code, rec.Body)
	}
}

func (g *rig) fakeCore(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+testToken {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	body, _ := io.ReadAll(r.Body)
	who := r.Header.Get(identity.Header)
	switch r.URL.Path {
	case "/_kigumi/cap/permission.v1/authorize":
		var in struct {
			Checks []struct {
				Permission string `json:"permission"`
				Resource   struct {
					Ref string `json:"ref"`
				} `json:"resource"`
			} `json:"checks"`
		}
		json.Unmarshal(body, &in)
		var res []map[string]bool
		for _, c := range in.Checks {
			res = append(res, map[string]bool{"allow": allow(who, c.Permission, c.Resource.Ref)})
		}
		writeJSON(w, http.StatusOK, map[string]any{"results": res})
	case "/_kigumi/cap/catalog.v1/repositories/lookup":
		var in struct {
			URL string `json:"url"`
		}
		json.Unmarshal(body, &in)
		ans := map[string]any{"identity": "", "repositories": []any{}, "entities": []any{}, "complete": true}
		repo := func(name, typ string) map[string]any {
			return map[string]any{"kind": "Repository", "metadata": map[string]any{"namespace": "default", "name": name}, "spec": map[string]any{"type": typ, "url": in.URL, "owner": "group:default/dev"}}
		}
		if who != "nobody" {
			switch in.URL {
			case gitURL:
				ans["repositories"] = []any{repo("receipts", "git")}
			case ociURL:
				ans["repositories"] = []any{repo("receipts-image", "oci")}
			case "https://git.example.com/acme/twice":
				ans["repositories"] = []any{repo("a", "git"), repo("b", "git")}
			}
		}
		writeJSON(w, http.StatusOK, ans)
	case "/_kigumi/events":
		g.mu.Lock()
		down := g.coreDown
		g.mu.Unlock()
		if down {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		var in struct {
			Events []map[string]any `json:"events"`
		}
		json.Unmarshal(body, &in)
		g.mu.Lock()
		refuse := g.refuse
		g.mu.Unlock()
		for _, e := range in.Events {
			data, _ := json.Marshal(e["data"])
			if refuse != "" && strings.Contains(string(data), `"name":"`+refuse+`"`) || len(data) > maxDataBytes || len(body) > 1<<20 {
				writeError(w, http.StatusBadRequest, "bad_request", "an event is wrong")
				return
			}
		}
		g.mu.Lock()
		g.events = append(g.events, in.Events...)
		g.mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
	case "/_kigumi/cap/catalog.v1/entities/serviceaccount/default/ci-dev", "/_kigumi/cap/catalog.v1/entities/serviceaccount/default/ci-ops":
		owner := map[bool]string{true: "group:default/dev", false: "group:default/ops"}[strings.HasSuffix(r.URL.Path, "ci-dev")]
		writeJSON(w, http.StatusOK, map[string]any{"kind": "ServiceAccount", "metadata": map[string]any{"namespace": "default", "name": "x"},
			"spec": map[string]any{"owner": owner, "assumableBy": []string{"event-intake"}}})
	default:
		if name, ok := strings.CutPrefix(r.URL.Path, "/_kigumi/cap/catalog.v1/entities/"+hookKind+"/default/"); ok && who != "nobody" {
			writeJSON(w, http.StatusOK, map[string]any{"kind": "IncomingWebhook", "metadata": map[string]any{"namespace": "default", "name": name}, "spec": map[string]any{}})
			return
		}
		name, ok := strings.CutPrefix(r.URL.Path, "/_kigumi/cap/catalog.v1/entities/component/default/")
		if !ok || who == "nobody" || (name != "receipts" && name != "billing") {
			writeError(w, http.StatusNotFound, "not_found", r.URL.Path)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"kind": "Component", "metadata": map[string]any{"namespace": "default", "name": name}, "spec": map[string]any{}})
	}
}

func (g *rig) do(method, path, who string, header http.Header, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	for k, v := range header {
		req.Header[k] = v
	}
	req.Header.Set("Authorization", "Bearer "+testToken)
	if who != "" {
		req.Header.Set(identity.Header, who)
	}
	rec := httptest.NewRecorder()
	contracts.Handler(g.s).ServeHTTP(rec, req)
	return rec
}

// send posts body to sendEvents as who.
func (g *rig) send(who, contentType, body string) *httptest.ResponseRecorder {
	return g.do("POST", "/_kigumi/cap/cdevents.v1/events", who, http.Header{"Content-Type": {contentType}}, body)
}

// cdevent is a CDEvent of type (such as pipelinerun.finished.0.2.0) with
// id, content and customData, made now.
func (g *rig) cdevent(typ, id string, content, custom map[string]any) string {
	ev := map[string]any{
		"context": map[string]any{"specversion": "0.4.1", "id": id, "source": "/ci/acme", "type": "dev.cdevents." + typ, "timestamp": g.now.Add(-time.Minute).Format(time.RFC3339)},
		"subject": map[string]any{"id": "run-" + id, "source": "/ci/acme", "type": "pipelineRun", "content": content},
	}
	if custom != nil {
		ev["customData"] = custom
	}
	b, _ := json.Marshal(ev)
	return string(b)
}

// published waits for n events to reach core.
func (g *rig) published(n int) []map[string]any {
	g.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		g.mu.Lock()
		got := append([]map[string]any(nil), g.events...)
		g.mu.Unlock()
		if len(got) >= n || time.Now().After(deadline) {
			if len(got) != n {
				g.t.Fatalf("published %d events, want %d: %v", len(got), n, got)
			}
			return got
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func results(t *testing.T, rec *httptest.ResponseRecorder) []result {
	t.Helper()
	var out struct {
		Results []result `json:"results"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	return out.Results
}

func TestSendOne(t *testing.T) {
	g := newRig(t)
	body := g.cdevent("pipelinerun.finished.0.2.0", "e1", map[string]any{"pipelineName": "build", "outcome": "success", "url": "https://ci.example.com/runs/1"}, map[string]any{"kigumiEntity": "receipts"})
	rec := g.send("ci-dev", "application/json", body)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if r := results(t, rec); r[0].Status != statusAccepted || r[0].Entity != receipts || r[0].ID != "e1" {
		t.Fatalf("%+v", r)
	}
	ev := g.published(1)[0]
	data := ev["data"].(map[string]any)
	if ev["type"] != "cdevents.pipelinerun.finished.v1" || ev["subject"] != receipts || data["outcome"] != "success" || data["name"] != "build" ||
		data["sentBy"] != "serviceaccount:default/ci-dev" || data["cdevent"].(map[string]any)["type"] != "dev.cdevents.pipelinerun.finished.0.2.0" {
		t.Errorf("published %v", ev)
	}

	// Sent again, by a tool that didn't hear the answer: one event.
	if rec := g.send("ci-dev", "application/json", body); rec.Code != http.StatusOK || results(t, rec)[0].Status != statusDuplicate {
		t.Fatalf("again: %d %s", rec.Code, rec.Body)
	}
	time.Sleep(50 * time.Millisecond)
	g.published(1)
	// The same id from another team is not told apart from one never sent.
	if rec := g.send("ci-ops", "application/json", body); rec.Code != http.StatusForbidden {
		t.Errorf("ops resends dev's: %d %s", rec.Code, rec.Body)
	}

	// Who may send about what.
	other := g.cdevent("pipelinerun.finished.0.2.0", "e2", map[string]any{}, map[string]any{"kigumiEntity": receipts})
	if rec := g.send("ci-ops", "application/json", other); rec.Code != http.StatusForbidden {
		t.Errorf("ops about dev's: %d %s", rec.Code, rec.Body)
	}
	if rec := g.send("nobody", "application/json", other); rec.Code != http.StatusUnprocessableEntity || strings.Contains(rec.Body.String(), "forbidden") {
		t.Errorf("one who can't read it: %d %s", rec.Code, rec.Body)
	}
	if rec := g.send("bad", "application/json", other); rec.Code != http.StatusUnauthorized {
		t.Errorf("bad identity: %d", rec.Code)
	}
	if rec := g.send("", "application/json", other); rec.Code != http.StatusUnauthorized {
		t.Errorf("no identity: %d", rec.Code)
	}
	g.waitAudits(5)
}

func (g *rig) waitAudits(n int) []plugintest.AuditEvent {
	g.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		got := contracts.AuditEvents()[g.audited:]
		if len(got) >= n || time.Now().After(deadline) {
			if len(got) != n {
				g.t.Fatalf("audited %d, want %d: %v", len(got), n, got)
			}
			return got
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestModes checks every form cdevents.v1 takes, and matching by
// Repository URL and image.
func TestModes(t *testing.T) {
	g := newRig(t)
	merged := g.cdevent("change.merged.0.2.0", "m1", map[string]any{"repository": map[string]any{"id": "acme/receipts", "source": gitURL}}, nil)
	h := http.Header{"Content-Type": {"application/json"}, "Ce-Specversion": {"1.0"}, "Ce-Type": {"dev.cdevents.change.merged.0.2.0"}, "Ce-Id": {"m1"}, "Ce-Source": {"/ci/acme"}}
	if rec := g.do("POST", "/_kigumi/cap/cdevents.v1/events", "ci-dev", h, merged); rec.Code != http.StatusAccepted || results(t, rec)[0].Entity != receiptsRepo {
		t.Fatalf("binary: %d %s", rec.Code, rec.Body)
	}
	pub := g.cdevent("artifact.published.0.2.0", "a1", map[string]any{"artifactId": "pkg:oci/receipts@sha256:abc?repository_url=ghcr.io/acme/receipts"}, nil)
	structured := fmt.Sprintf(`{"specversion":"1.0","id":"a1","source":"/ci/acme","type":"dev.cdevents.artifact.published.0.2.0","data":%s}`, pub)
	if rec := g.send("ci-dev", "application/cloudevents+json", structured); rec.Code != http.StatusAccepted || results(t, rec)[0].Entity != receiptsImg {
		t.Fatalf("structured: %d %s", rec.Code, rec.Body)
	}
	dep := g.cdevent("service.deployed.0.2.0", "d1", map[string]any{"environment": map[string]any{"id": "prod"}, "artifactId": "pkg:oci/receipts@sha256:abc?repository_url=ghcr.io/acme/receipts"}, nil)
	batch := fmt.Sprintf(`[{"specversion":"1.0","id":"d1","source":"/cd","type":"dev.cdevents.service.deployed.0.2.0","kigumientity":"component:default/receipts","data":%s}]`, dep)
	rec := g.send("ci-dev", "application/cloudevents-batch+json", batch)
	if rec.Code != http.StatusOK || results(t, rec)[0].Entity != receipts {
		t.Fatalf("batch: %d %s", rec.Code, rec.Body)
	}
	evs := g.published(3)
	if d := evs[2]["data"].(map[string]any); d["environment"] != "prod" || evs[2]["type"] != "cdevents.service.deployed.v1" {
		t.Errorf("deployed: %v", evs[2])
	}
	if rec := g.send("ci-dev", "text/plain", "x"); rec.Code != http.StatusBadRequest {
		t.Errorf("text: %d", rec.Code)
	}
}

// TestBatch checks that each event of a batch is answered on its own.
func TestBatch(t *testing.T) {
	g := newRig(t)
	old := strings.Replace(g.cdevent("taskrun.finished.0.2.0", "old", map[string]any{}, map[string]any{"kigumiEntity": receipts}), g.now.Add(-time.Minute).Format(time.RFC3339), g.now.Add(-25*time.Hour).Format(time.RFC3339), 1)
	evs := []string{
		g.cdevent("taskrun.finished.0.2.0", "ok", map[string]any{"taskName": "test"}, map[string]any{"kigumiEntity": receipts}),
		g.cdevent("taskrun.finished.0.2.0", "theirs", map[string]any{}, map[string]any{"kigumiEntity": billing}),
		g.cdevent("build.queued.0.1.0", "queued", map[string]any{}, nil),
		old,
		`{"context":{"id":"x"}}`,
		g.cdevent("taskrun.finished.0.2.0", "nothing", map[string]any{}, nil),
		g.cdevent("change.merged.0.2.0", "twice", map[string]any{"repository": "https://git.example.com/acme/twice"}, nil),
		g.cdevent("taskrun.finished.0.2.0", "ok", map[string]any{"taskName": "test"}, map[string]any{"kigumiEntity": receipts}),
	}
	rec := g.send("ci-dev", "application/json", `{"events":[`+strings.Join(evs, ",")+`]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	var got []string
	for _, r := range results(t, rec) {
		got = append(got, r.Status)
	}
	want := []string{statusAccepted, statusForbidden, statusUnsupported, statusTooOld, statusInvalid, statusUnmatched, statusUnmatched, statusDuplicate}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("statuses %v, want %v", got, want)
	}
	g.published(1)
	a := g.waitAudits(1)[0]
	if a.Type != auditSend || a.Outcome != "success" || len(a.Data["accepted"].([]any)) != 1 {
		t.Errorf("audit %v", a)
	}
	if many := `{"events":[` + strings.Repeat(evs[0]+",", 100) + evs[0] + `]}`; g.send("ci-dev", "application/json", many).Code != http.StatusRequestEntityTooLarge {
		t.Error("101 events taken")
	}
}

func TestRules(t *testing.T) {
	g := newRig(t)
	g.configure(`{"rules":[{"when":"type == 'cdevents.pipelinerun.finished.v1'","entity":"'component:default/' + event.subject.content.pipelineName"}]}`)
	rec := g.send("ci-dev", "application/json", g.cdevent("pipelinerun.finished.0.2.0", "r1", map[string]any{"pipelineName": "receipts"}, nil))
	if rec.Code != http.StatusAccepted || results(t, rec)[0].Entity != receipts {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	for _, bad := range []string{
		`{"rules":[{"entity":"1"}]}`,
		`{"rules":[{"when":"'x'","entity":"'a'"}]}`,
		`{"rules":[{"entity":"tier('x')"}]}`,
		`{"rules":[{"when":"true"}]}`,
	} {
		if rec := g.do("PUT", "/_kigumi/config", "", nil, bad); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", bad, rec.Code)
		}
	}
}

func TestRateLimit(t *testing.T) {
	g := newRig(t)
	g.configure(`{"rateLimit":{"eventsPerMinute":2}}`)
	for i := range 3 {
		rec := g.send("ci-dev", "application/json", g.cdevent("taskrun.finished.0.2.0", fmt.Sprint("t", i), map[string]any{}, map[string]any{"kigumiEntity": receipts}))
		if i < 2 && rec.Code != http.StatusAccepted || i == 2 && (rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "") {
			t.Fatalf("%d: %d %s", i, rec.Code, rec.Body)
		}
	}
	if rec := g.send("ci-ops", "application/json", g.cdevent("taskrun.finished.0.2.0", "o", map[string]any{}, map[string]any{"kigumiEntity": billing})); rec.Code != http.StatusAccepted {
		t.Errorf("another sender: %d", rec.Code)
	}
}

// Events core hasn't taken outlive the day the log keeps, as when the
// plugin was stopped for longer with some still to publish.
func TestUnpublishedKept(t *testing.T) {
	path, now := filepath.Join(t.TempDir(), "events.jsonl"), time.Now()
	clock := func() time.Time { return now }
	open := func() *eventLog {
		t.Helper()
		l, err := openEventLog(path, clock)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	l := open()
	if _, err := l.append([]event{{ID: "a", key: "a", Time: now}, {ID: "b", key: "b", Time: now}}, 1<<20); err != nil {
		t.Fatal(err)
	}
	if err := l.markPublished(1); err != nil {
		t.Fatal(err)
	}
	now = now.Add(3 * 24 * time.Hour)
	l = open()
	if evs := l.unpublished(10, 1<<20); len(l.events) != 1 || len(evs) != 1 || evs[0].ID != "b" {
		t.Fatalf("kept %+v, to publish %+v", l.events, evs)
	}
	if err := l.markPublished(2); err != nil {
		t.Fatal(err)
	}
	if l = open(); len(l.events) != 0 {
		t.Errorf("published and old, still kept: %+v", l.events)
	}
}

// TestDurable checks that events taken while core is away are published
// when it is back, also after a restart, and kept for listEvents.
func TestDurable(t *testing.T) {
	g := newRig(t)
	g.mu.Lock()
	g.coreDown = true
	g.mu.Unlock()
	for _, id := range []string{"p1", "p2"} {
		if rec := g.send("ci-dev", "application/json", g.cdevent("taskrun.finished.0.2.0", id, map[string]any{}, map[string]any{"kigumiEntity": receipts})); rec.Code != http.StatusAccepted {
			t.Fatal(rec.Code)
		}
	}
	if rec := g.send("ci-ops", "application/json", g.cdevent("taskrun.finished.0.2.0", "p3", map[string]any{}, map[string]any{"kigumiEntity": billing})); rec.Code != http.StatusAccepted {
		t.Fatal(rec.Code)
	}
	if g.s.log.backlog() != 3 {
		t.Fatalf("backlog %d", g.s.log.backlog())
	}
	g.start(`{}`)
	g.mu.Lock()
	g.coreDown = false
	g.mu.Unlock()
	g.s.wake <- struct{}{}
	g.published(3)

	// listEvents: each reads what it may, from a cursor, and a cursor
	// older than a day is gone.
	list := func(who, cursor string) ([]string, string, int) {
		rec := g.do("GET", "/_kigumi/cap/cdevents.v1/events?limit=1&cursor="+cursor, who, nil, "")
		var out struct {
			Items []struct {
				Data struct {
					CDEvent struct{ ID string } `json:"cdevent"`
				} `json:"data"`
			} `json:"items"`
			NextCursor string `json:"nextCursor"`
		}
		json.Unmarshal(rec.Body.Bytes(), &out)
		var ids []string
		for _, it := range out.Items {
			ids = append(ids, it.Data.CDEvent.ID)
		}
		return ids, out.NextCursor, rec.Code
	}
	ids, next, _ := list("ci-dev", "")
	ids2, _, _ := list("ci-dev", next)
	if strings.Join(ids, ",") != "p1" || strings.Join(ids2, ",") != "p2" {
		t.Errorf("dev reads %v then %v", ids, ids2)
	}
	if ids, _, _ := list("ci-ops", ""); strings.Join(ids, ",") != "p3" {
		t.Errorf("ops reads %v", ids)
	}
	g.now = g.now.Add(25 * time.Hour)
	if _, _, code := list("ci-dev", next); code != http.StatusGone {
		t.Errorf("old cursor: %d", code)
	}
}

func TestPurlURL(t *testing.T) {
	for in, want := range map[string]string{
		"pkg:oci/receipts@sha256:abc?repository_url=ghcr.io/acme/receipts": "oci://ghcr.io/acme/receipts",
		"pkg:docker/acme/receipts@1.2":                                     "oci://docker.io/acme/receipts",
		"pkg:docker/nginx@1.27":                                            "oci://docker.io/library/nginx",
		"pkg:oci/receipts@sha256:abc":                                      "",
		"pkg:npm/left-pad@1.0.0":                                           "",
		"receipts:1.2":                                                     "",
	} {
		if got := purlURL(in); got != want {
			t.Errorf("%s: %q, want %q", in, got, want)
		}
	}
}

func TestMetricsDocumented(t *testing.T) {
	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	g := newRig(t)
	missing, extra := metrics.Undocumented(g.s.m.reg, string(readme))
	if len(missing)+len(extra) > 0 {
		t.Errorf("README.md metrics: missing %v, no such metric %v", missing, extra)
	}
}

func TestManifestAndHealth(t *testing.T) {
	g := newRig(t)
	if rec := g.do("GET", "/_kigumi/manifest", "", nil, ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "cdevents.service.deployed.v1") {
		t.Errorf("manifest: %d", rec.Code)
	}
	if rec := g.do("GET", "/_kigumi/health", "", nil, ""); rec.Code != http.StatusOK {
		t.Errorf("health: %d %s", rec.Code, rec.Body)
	}
	if rec := g.do("POST", "/_kigumi/cap/cdevents.v1/hooks/default/nothing", "", http.Header{"Content-Type": {"application/json"}}, `{}`); rec.Code != http.StatusUnauthorized {
		t.Errorf("hook: %d", rec.Code)
	}
}
