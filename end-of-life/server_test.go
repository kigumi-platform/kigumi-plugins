package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/facts"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
	"kigumi.sadman.xyz/kigumi/spec/plugintest"
)

const testToken = "test-token"

var contracts = plugintest.New(testToken).Provides(validatorCapability, facts.Capability, uiCapability, badgeCapability, calendarCapability).Config("README.md")

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	os.Exit(contracts.Main(m))
}

// fakeCatalog answers catalog.v1 lists from its entities.
type fakeCatalog struct {
	mu         sync.Mutex
	entities   []map[string]any
	incomplete bool
	status     int // when not 0, every list fails with it

	// Other plugins' answers, by the path under /_kigumi/ without the query;
	// one that isn't here is no installed capability.
	others map[string]func(r *http.Request, body []byte) (int, any)
	events []map[string]any // published
}

func (f *fakeCatalog) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.status != 0 {
		writeError(w, f.status, "broken", "broken")
		return
	}
	path, _ := strings.CutPrefix(r.URL.Path, "/_kigumi/")
	if path == "events" && r.Method == http.MethodPost {
		var ev map[string]any
		json.NewDecoder(r.Body).Decode(&ev)
		f.events = append(f.events, ev)
		writeJSON(w, http.StatusAccepted, map[string]any{})
		return
	}
	one, isOne := strings.CutPrefix(path, "cap/catalog.v1/entities/")
	isOne = isOne && one != "query"
	if path != "cap/catalog.v1/entities" && !isOne {
		answer := f.others[path]
		if answer == nil && path == "plugins" {
			writeJSON(w, http.StatusOK, []any{map[string]any{"name": "end-of-life", "mount": "/end-of-life"}})
			return
		}
		if answer == nil {
			writeError(w, http.StatusNotFound, "capability_not_found", "no plugin provides it")
			return
		}
		body, _ := io.ReadAll(r.Body)
		code, v := answer(r, body)
		writeJSON(w, code, v)
		return
	}
	items := []map[string]any{}
	for _, e := range f.entities {
		b, _ := json.Marshal(e)
		read, err := readEntity(b)
		if err != nil {
			continue
		}
		if isOne && strings.Replace(read.ref(), ":", "/", 1) == one {
			writeJSON(w, http.StatusOK, e)
			return
		}
		if read.kindRef() == r.URL.Query().Get("kind") {
			items = append(items, e)
		}
	}
	if isOne {
		writeError(w, http.StatusNotFound, "not_found", "no such entity")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "total": len(items), "complete": !f.incomplete})
}

func softwareSupport(name string, spec map[string]any) map[string]any {
	if spec["owner"] == nil {
		spec["owner"] = "group:default/admins"
	}
	return map[string]any{"apiVersion": "endoflife.kigumi/v1", "kind": "SoftwareSupport",
		"metadata": map[string]any{"name": name, "namespace": "kigumi-system"}, "spec": spec}
}

func versions(vs ...string) []any {
	var out []any
	for _, v := range vs {
		out = append(out, map[string]any{"version": v, "supportedUntil": "2027-06-30", "reason": "The migration ends in June."})
	}
	return out
}

type harness struct {
	t   *testing.T
	s   *server
	cat *fakeCatalog
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	db, err := store.Open(context.Background(), store.Options{DataDir: t.TempDir(), Migrations: migrations})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	cat := &fakeCatalog{}
	srv := httptest.NewServer(cat)
	t.Cleanup(srv.Close)
	s := newServer(testToken, db)
	s.setCore(srv.URL)
	if err := s.applyConfig([]byte(`{"globalNamespaces": ["kigumi-system"]}`)); err != nil {
		t.Fatal(err)
	}
	s.setDates(testDates(t))
	s.usedDates.Store(1)
	return &harness{t, s, cat}
}

func (h *harness) call(method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testToken)
	rec := httptest.NewRecorder()
	contracts.Handler(h.s).ServeHTTP(rec, req)
	return rec
}

func (h *harness) validate(mode string, es ...map[string]any) map[string][]problem {
	h.t.Helper()
	b, _ := json.Marshal(map[string]any{"mode": mode, "entities": es})
	rec := h.call("POST", "/_kigumi/cap/entity-validator.v1/validate", string(b))
	if rec.Code != http.StatusOK {
		h.t.Fatalf("validate: %d %s", rec.Code, rec.Body)
	}
	var out struct {
		Items []struct {
			Ref      string    `json:"ref"`
			Problems []problem `json:"problems"`
		} `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		h.t.Fatal(err)
	}
	by := map[string][]problem{}
	for _, i := range out.Items {
		by[i.Ref] = i.Problems
	}
	return by
}

func TestConfig(t *testing.T) {
	for _, bad := range []string{
		`{"globalNamespaces": ["default"]}`, `{"globalNamespaces": ["No Such"]}`, `{"soonDays": -1}`, `{"soonDays": 731}`, `{"other": 1}`,
		`{"dates": {"source": "ftp"}}`, `{"dates": {"url": {"address": "http://dates.example.com"}}}`,
		`{"dates": {"url": {"address": "https://me:pw@dates.example.com"}}}`, `{"dates": {"source": "file"}}`,
		`{"dates": {"source": "off", "url": {"address": "https://dates.example.com"}}}`, `{"dates": {"file": {"path": "x.json"}}}`,
		`{"count": {"categories": ["toaster"]}}`, `{"count": {"ignore": ["Not A Name"]}}`,
	} {
		if _, err := parseConfig([]byte(bad)); err == nil {
			t.Errorf("%s was taken", bad)
		}
	}
	c, err := parseConfig([]byte(`{}`))
	if err != nil || *c.SoonDays != 90 || c.Dates.origin() != publicDates || len(c.Count.Categories) == 0 {
		t.Errorf("the defaults are %+v, %v", c, err)
	}
	c, err = parseConfig([]byte(`{"soonDays": 0, "count": {"categories": []}}`))
	if err != nil || *c.SoonDays != 0 || len(c.Count.Categories) != 0 {
		t.Errorf("zeros are not kept: %+v, %v", c, err)
	}
}

func TestTokenNeeded(t *testing.T) {
	h := newHarness(t)
	rec := httptest.NewRecorder()
	h.s.ServeHTTP(rec, httptest.NewRequest("GET", "/_kigumi/manifest", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("%d without a token", rec.Code)
	}
}

func TestValidate(t *testing.T) {
	const ref = supportKind + ":kigumi-system/x"
	for _, c := range []struct {
		name  string
		spec  map[string]any
		field string // of the one problem; empty for none
		sev   string
		says  string
	}{
		{"a version", map[string]any{"software": "php", "versions": versions("7.4")}, "", "", ""},
		{"not counted", map[string]any{"software": "openssl", "counts": false, "reason": "The images' builder keeps it."}, "", "", ""},
		{"our own", map[string]any{"software": "ledger", "match": map[string]any{"packages": []any{"pkg:maven/com.example.ledger/*"}}, "versions": versions("3")}, "", "", ""},
		{"an unknown name", map[string]any{"software": "phpp", "versions": versions("7")}, "spec.software", "warning", "no public dates"},
		{"an unknown version", map[string]any{"software": "php", "versions": versions("77")}, "spec.versions[0].version", "warning", "no public version 77"},
		{"twice a version", map[string]any{"software": "php", "versions": versions("7.4", "7.4")}, "spec.versions[1].version", "error", "already"},
		{"no reason", map[string]any{"software": "openssl", "counts": false}, "spec.reason", "error", "doesn't count"},
		{"nothing in it", map[string]any{"software": "php"}, "spec", "error", "add versions"},
		{"all packages", map[string]any{"software": "ledger", "match": map[string]any{"packages": []any{"pkg:maven/*"}}}, "spec.match.packages[0]", "error", "package URL"},
		{"an image with a tag", map[string]any{"software": "ledger", "match": map[string]any{"images": []any{"ghcr.io/example/ledger:1"}}}, "spec.match.images[0]", "error", "without a tag"},
	} {
		h := newHarness(t)
		got := h.validate("check", softwareSupport("x", c.spec))[ref]
		if c.field == "" {
			if len(got) != 0 {
				t.Errorf("%s: %+v", c.name, got)
			}
			continue
		}
		if len(got) != 1 || got[0].Field != c.field || got[0].Severity != c.sev || !strings.Contains(got[0].Message, c.says) {
			t.Errorf("%s: %+v, want one %s at %s", c.name, got, c.sev, c.field)
		}
	}
}

// Two for the same software are refused, also when one is in the catalog
// already or uses another name of it. The changed one is taken as sent.
func TestValidateAgainstCatalog(t *testing.T) {
	h := newHarness(t)
	h.cat.entities = []map[string]any{softwareSupport("a", map[string]any{"software": "nodejs", "versions": versions("22")})}
	got := h.validate("check", softwareSupport("b", map[string]any{"software": "node", "versions": versions("24")}))
	if ps := got[supportKind+":kigumi-system/b"]; len(ps) != 1 || ps[0].Severity != "error" || !strings.Contains(ps[0].Message, "already has the dates of nodejs") {
		t.Errorf("%+v", got)
	}
	if got := h.validate("check", softwareSupport("a", map[string]any{"software": "nodejs", "versions": versions("24")})); len(got) != 0 {
		t.Errorf("a change of the same one: %+v", got)
	}
	elsewhere := softwareSupport("a", map[string]any{"software": "nodejs", "versions": versions("24")})
	elsewhere["metadata"].(map[string]any)["namespace"] = "default"
	if got := h.validate("check", elsewhere)[supportKind+":default/a"]; len(got) == 0 || got[0].Field != "metadata.namespace" {
		t.Errorf("outside the global namespaces: %+v", got)
	}
}

// While the catalog hasn't listed all, a second one could be missed.
func TestValidateWaitsForCatalog(t *testing.T) {
	h := newHarness(t)
	h.cat.incomplete = true
	b, _ := json.Marshal(map[string]any{"mode": "load", "entities": []any{softwareSupport("x", map[string]any{"software": "php", "versions": versions("7.4")})}})
	if rec := h.call("POST", "/_kigumi/cap/entity-validator.v1/validate", string(b)); rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}

func TestValidateBadRequests(t *testing.T) {
	h := newHarness(t)
	for _, b := range []string{`{`, `{"mode": "other", "entities": []}`} {
		req := httptest.NewRequest("POST", "/_kigumi/cap/entity-validator.v1/validate", strings.NewReader(b))
		req.Header.Set("Authorization", "Bearer "+testToken)
		rec := httptest.NewRecorder()
		h.s.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", b, rec.Code)
		}
	}
}

func TestProtocol(t *testing.T) {
	h := newHarness(t)
	if rec := h.call("GET", "/_kigumi/manifest", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"End of life"`) {
		t.Errorf("manifest: %d %s", rec.Code, rec.Body)
	}
	if rec := h.call("PUT", "/_kigumi/config", `{"globalNamespaces": ["kigumi-system"], "soonDays": 30}`); rec.Code != http.StatusNoContent || *h.s.config().SoonDays != 30 {
		t.Errorf("config: %d %s", rec.Code, rec.Body)
	}
	if rec := h.call("PUT", "/_kigumi/config", `{"soonDays": -1}`); rec.Code != http.StatusBadRequest || *h.s.config().SoonDays != 30 {
		t.Errorf("a bad config: %d %s", rec.Code, rec.Body)
	}
	if rec := h.call("GET", "/_kigumi/health", ""); rec.Code != http.StatusOK {
		t.Errorf("health: %d %s", rec.Code, rec.Body)
	}
	if rec := h.call("GET", "/_kigumi/cap/entity-validator.v1/kinds", ""); !strings.Contains(rec.Body.String(), supportKind) {
		t.Errorf("kinds: %s", rec.Body)
	}
	if rec := h.call("GET", "/_kigumi/metrics", ""); rec.Code != http.StatusOK {
		t.Errorf("metrics: %d", rec.Code)
	}
}
