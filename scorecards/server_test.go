package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/coretest"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/facts"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
	"kigumi.sadman.xyz/kigumi/spec/plugintest"
)

const testToken = "test-token"

// contracts checks every answer the tests get, and every call the plugin
// makes, against the contracts.
var contracts = plugintest.New(testToken).Provides(capability, validatorCapability, uiCapability, badgeCapability).
	API(defaultPrefix, openapiDoc, "/openapi.yml").Config("README.md")

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	os.Exit(contracts.Main(m))
}

type obj = map[string]any

// source is a fake plugin that offers facts, served by the SDK as a real one.
type source struct {
	name   string
	facts  []facts.Fact
	values map[string]obj // by entity, then fact
	at     time.Time
	down   bool
	asked  []string // the facts of each query
	// failing has every query fail, though it says what it offers.
	failing bool
	queries int
}

// fakeCore is core with a catalog and fact sources.
type fakeCore struct {
	mu         sync.Mutex
	entities   []obj
	incomplete bool
	down       bool
	hidden     map[string]bool     // refs a person can't read
	inside     map[string][]string // the ancestors of a ref
	denied     bool                // every permission
	sources    []*source
	notes      []obj // the notifications taken
	noteStatus int   // what notify.v1 answers; 0 = it takes them
	published  []obj // events
}

func (f *fakeCore) set(es ...obj) { f.mu.Lock(); f.entities = es; f.mu.Unlock() }

func refOf(e obj) string {
	m := e["metadata"].(obj)
	return catalogspec.KindRefOf(e["apiVersion"].(string), e["kind"].(string)) + ":" + m["namespace"].(string) + "/" + m["name"].(string)
}

func (f *fakeCore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := r.URL.Path
	switch {
	case path == "/_kigumi/providers/fact-source.v1":
		if len(f.sources) == 0 {
			writeError(w, http.StatusNotFound, "capability_not_found", "none")
			return
		}
		items := []obj{}
		for _, s := range f.sources {
			items = append(items, obj{"name": s.name, "title": strings.ToUpper(s.name), "status": "ready", "mount": "/" + s.name, "isolation": "full"})
		}
		writeJSON(w, http.StatusOK, obj{"items": items})
	case path == "/_kigumi/plugins":
		writeJSON(w, http.StatusOK, []obj{{"name": "catalog", "mount": "/catalog"}, {"name": "scorecards", "mount": "/scorecards"}})
	case path == "/_kigumi/providers/catalog.v1":
		const name = "catalog"
		writeJSON(w, http.StatusOK, obj{"items": []obj{{"name": name, "title": name, "status": "ready", "mount": "/" + name, "isolation": "full"}}})
	case path == "/_kigumi/events" && r.Method == "POST":
		var in struct{ Events []obj }
		json.NewDecoder(r.Body).Decode(&in)
		f.published = append(f.published, in.Events...)
		w.WriteHeader(http.StatusAccepted)
	case path == "/_kigumi/cap/notify.v1/notifications":
		if f.noteStatus != 0 {
			writeError(w, f.noteStatus, "unavailable", "starting")
			return
		}
		var in obj
		json.NewDecoder(r.Body).Decode(&in)
		f.notes = append(f.notes, in)
		writeJSON(w, http.StatusAccepted, obj{"recipients": 1})
	case strings.HasPrefix(path, "/_kigumi/cap/fact-source.v1@"):
		name, rest, _ := strings.Cut(strings.TrimPrefix(path, "/_kigumi/cap/fact-source.v1@"), "/")
		for _, s := range f.sources {
			if s.name == name && !s.down {
				r.URL.Path = "/_kigumi/cap/fact-source.v1/" + rest
				s.serve(w, r)
				return
			}
		}
		writeError(w, http.StatusServiceUnavailable, "provider_unavailable", "down")
	case path == "/_kigumi/cap/permission.v1/authorize":
		var in struct{ Checks []any }
		json.NewDecoder(r.Body).Decode(&in)
		results := []obj{}
		for range in.Checks {
			results = append(results, obj{"allow": !f.denied})
		}
		writeJSON(w, http.StatusOK, obj{"results": results})
	case f.down:
		writeError(w, http.StatusServiceUnavailable, "provider_unavailable", "down")
	case path == "/_kigumi/cap/catalog.v1/entities/query":
		f.query(w, r)
	case path == "/_kigumi/cap/catalog.v1/outline":
		items := []obj{}
		for _, e := range f.entities {
			ref := refOf(e)
			kind, _, _ := strings.Cut(ref, ":")
			if f.hidden[ref] || !slices.Contains(r.URL.Query()["kind"], kind) {
				continue
			}
			it := obj{"ref": ref}
			if t, ok := e["metadata"].(obj)["title"]; ok {
				it["title"] = t
			}
			if o, ok := e["spec"].(obj)["owner"]; ok {
				it["owner"] = o
			}
			if a := f.inside[ref]; a != nil {
				it["ancestors"] = a
			}
			items = append(items, it)
		}
		writeJSON(w, http.StatusOK, obj{"items": items, "complete": !f.incomplete})
	case path == "/_kigumi/cap/catalog.v1/ancestors":
		writeJSON(w, http.StatusOK, obj{"items": []any{}, "complete": !f.incomplete})
	case strings.HasPrefix(path, "/_kigumi/cap/catalog.v1/entities/"):
		kind, rest, _ := strings.Cut(strings.TrimPrefix(path, "/_kigumi/cap/catalog.v1/entities/"), "/")
		for _, e := range f.entities {
			if refOf(e) == kind+":"+rest && (r.Header.Get("X-Kigumi-Identity") == "" || !f.hidden[refOf(e)]) {
				writeJSON(w, http.StatusOK, e)
				return
			}
		}
		writeError(w, http.StatusNotFound, "not_found", "no entity")
	default:
		kind, items := r.URL.Query().Get("kind"), []obj{}
		for _, e := range f.entities {
			if strings.HasPrefix(refOf(e), kind+":") {
				items = append(items, e)
			}
		}
		writeJSON(w, http.StatusOK, obj{"items": items, "total": len(items), "complete": !f.incomplete})
	}
}

func (f *fakeCore) query(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Selector entitymatch.Match
		Limit    int
		Cursor   string
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	items := []obj{}
	for _, e := range f.entities {
		b, _ := json.Marshal(e)
		m, err := entitymatch.FromJSON(b)
		if err == nil && in.Selector.Matches(m) && (r.Header.Get("X-Kigumi-Identity") == "" || !f.hidden[refOf(e)]) && refOf(e) > in.Cursor {
			items = append(items, e)
		}
	}
	slices.SortFunc(items, func(a, b obj) int { return cmp.Compare(refOf(a), refOf(b)) })
	out := obj{"complete": !f.incomplete}
	if limit := cmp.Or(in.Limit, 50); len(items) > limit {
		items = items[:limit]
		out["nextCursor"] = refOf(items[limit-1])
	}
	out["items"] = items
	writeJSON(w, http.StatusOK, out)
}

func (s *source) serve(w http.ResponseWriter, r *http.Request) {
	src := &facts.Source{Facts: func() []facts.Fact { return s.facts }, Read: func(_ context.Context, q facts.Query) (*facts.Answer, error) {
		s.queries++
		if s.failing {
			return nil, errors.New("starting")
		}
		s.asked = append(s.asked, strings.Join(q.Facts, " "))
		ans := &facts.Answer{}
		for _, e := range q.Entities {
			vs := []facts.Value{}
			for _, n := range q.Facts {
				if v, ok := s.values[e][n]; ok {
					vs = append(vs, facts.Value{Name: n, Value: v, ObservedAt: s.at})
				}
			}
			ans.Items = append(ans.Items, facts.EntityFacts{Entity: e, Facts: vs})
		}
		return ans, nil
	}}
	mux := http.NewServeMux()
	src.Routes(mux)
	mux.ServeHTTP(w, r)
}

func offer(name string, t facts.Type) facts.Fact {
	return facts.Fact{Name: name, Title: name, Description: "D", Type: t, Kinds: []string{"component"}, MaxAge: 48 * time.Hour}
}

func ent(apiVersion, kind, ns, name string, spec obj) obj {
	return obj{"apiVersion": apiVersion, "kind": kind, "metadata": obj{"name": name, "namespace": ns}, "spec": spec}
}

func comp(ns, name string, extra obj) obj {
	spec := obj{"owner": "group:default/dev", "type": "service"}
	for k, v := range extra {
		spec[k] = v
	}
	return ent("kigumi/v1", "Component", ns, name, spec)
}

const own = "scorecard.kigumi/v1"

func chk(id, level, expression string) obj {
	c := obj{"id": id, "title": "T " + id, "expression": expression, "message": "Fix " + id + "."}
	if level != "" {
		c["level"] = level
	}
	return c
}

// scorecard is a Scorecard for components; extra goes into its spec.
func scorecard(ns, name string, extra obj, checks ...obj) obj {
	list := []any{}
	for _, c := range checks {
		list = append(list, c)
	}
	spec := obj{"owner": "group:default/admins", "match": obj{"kinds": []any{"component"}}, "checks": list}
	for k, v := range extra {
		spec[k] = v
	}
	return ent(own, "Scorecard", ns, name, spec)
}

func ratingScale(ns, name string, levels ...any) obj {
	return ent(own, "RatingScale", ns, name, obj{"owner": "group:default/admins", "levels": levels})
}

func lvl(id string, min int) obj {
	return obj{"id": id, "title": strings.ToUpper(id), "color": "blue", "minScore": min}
}

func exemptionOf(ns, name, card, expires string, checks []any, names ...any) obj {
	return ent(own, "ScorecardExemption", ns, name, obj{"owner": "group:default/admins", "scorecard": card, "checks": checks,
		"match": obj{"kinds": []any{"component"}, "names": names}, "reason": "Because.", "expires": expires})
}

type harness struct {
	t    *testing.T
	s    *server
	core *fakeCore
}

func newHarness(t *testing.T, sources ...*source) *harness {
	t.Helper()
	db, err := store.Open(t.Context(), store.Options{DataDir: t.TempDir(), Migrations: migrations})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return harnessOn(t, db, sources...)
}

func harnessOn(t *testing.T, db *store.DB, sources ...*source) *harness {
	t.Helper()
	core := &fakeCore{sources: sources}
	for _, s := range sources {
		if s.at.IsZero() {
			s.at = testNow.Add(-time.Hour)
		}
	}
	srv := httptest.NewServer(contracts.Core(core))
	t.Cleanup(srv.Close)
	s := newServer(testToken, db)
	s.now = func() time.Time { return testNow }
	s.setCore(srv.URL)
	if err := s.applyConfig([]byte(`{"globalNamespaces": ["kigumi-system"]}`)); err != nil {
		t.Fatal(err)
	}
	return &harness{t, s, core}
}

func (h *harness) call(method, path, body, identity string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testToken)
	if identity != "" {
		req.Header.Set("X-Kigumi-Identity", identity)
	}
	rec := httptest.NewRecorder()
	contracts.Handler(h.s).ServeHTTP(rec, req)
	return rec
}

// validate sends the entities and answers their problems by ref, each as
// "severity field: message".
func (h *harness) validate(mode string, es ...obj) map[string][]string {
	h.t.Helper()
	b, _ := json.Marshal(obj{"mode": mode, "entities": es})
	rec := h.call("POST", "/_kigumi/cap/entity-validator.v1/validate", string(b), "")
	var ans struct {
		Items []struct {
			Ref      string
			Problems []problem
		}
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &ans); rec.Code != 200 || err != nil {
		h.t.Fatalf("validate: %d %s", rec.Code, rec.Body)
	}
	out := map[string][]string{}
	for _, it := range ans.Items {
		for _, p := range it.Problems {
			out[it.Ref] = append(out[it.Ref], p.Severity+" "+p.Field+": "+p.Message)
		}
	}
	return out
}

// has checks that the problems are one for each want, containing it.
func has(t *testing.T, name string, got []string, want ...string) {
	t.Helper()
	ok := len(got) == len(want)
	for i := range want {
		ok = ok && strings.Contains(got[i], want[i])
	}
	if !ok {
		t.Errorf("%s:\n got %q\nwant %q", name, got, want)
	}
}

func TestProtocol(t *testing.T) {
	h := newHarness(t)
	for _, c := range []struct {
		method, path, body, identity string
		code                         int
	}{
		{"GET", "/_kigumi/manifest", "", "", 200},
		{"PUT", "/_kigumi/config", `{"globalNamespaces": ["kigumi-system"], "defaultScale": {"preset": "letters"}}`, "", 204},
		{"PUT", "/_kigumi/config", `{"x": 1}`, "", 400},
		{"GET", "/_kigumi/health", "", "", 200},
		{"GET", "/_kigumi/metrics", "", "", 200},
		{"GET", "/_kigumi/cap/entity-validator.v1/kinds", "", "", 200},
		{"POST", "/_kigumi/cap/entity-validator.v1/validate", `{"mode": "x"}`, "", 400},
		{"GET", "/_kigumi/cap/scorecard.v1/scorecards", "", "", 401},
		{"GET", "/_kigumi/cap/scorecard.v1/scorecards", "", "bob", 200},
		{"GET", "/nothing", "", "", 404},
	} {
		if rec := h.call(c.method, c.path, c.body, c.identity); rec.Code != c.code {
			t.Errorf("%s %s: %d %s", c.method, c.path, rec.Code, rec.Body)
		}
	}
	rec := httptest.NewRecorder()
	h.s.ServeHTTP(rec, httptest.NewRequest("GET", "/_kigumi/manifest", nil))
	if rec.Code != 401 {
		t.Errorf("without the token: %d", rec.Code)
	}
}

func TestConfig(t *testing.T) {
	for raw, want := range map[string]string{
		`{"globalNamespaces": ["default"]}`:                  "default cannot be global",
		`{"globalNamespaces": ["A B"]}`:                      "not a namespace",
		`{"defaultScale": {"preset": "stars"}}`:              "not one of letters, medals, numbers, pass",
		`{"defaultScale": {}}`:                               "one of preset and ref",
		`{"defaultScale": {"preset": "pass", "ref": "a/b"}}`: "one of preset and ref",
		`{"defaultScale": {"ref": "team-a/x"}}`:              "not one of globalNamespaces",
		`{"defaultScale": {"ref": "component:a/b"}}`:         "not a RatingScale",
		`{"defaultScale": {"levels": []}}`:                   "one of preset and ref",
		`{"globalNamespace": []}`:                            "unknown field",
	} {
		if _, err := parseConfig([]byte(raw)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", raw, err, want)
		}
	}
	h := newHarness(t)
	h.core.set(ratingScale("kigumi-system", "acme", lvl("low", 10), lvl("high", 90)))
	card := scorecard("team-a", "c", nil, chk("a", "high", "true"))
	has(t, "medals", h.validate("load", card)["scorecard.scorecard.kigumi:team-a/c"], `"high" is not a level of its scale: bronze, silver, gold`)
	if err := h.s.applyConfig([]byte(`{"globalNamespaces": ["kigumi-system"], "defaultScale": {"ref": "kigumi-system/acme"}}`)); err != nil {
		t.Fatal(err)
	}
	if got := h.validate("load", card); len(got) != 0 {
		t.Errorf("with the platform's scale: %v", got)
	}
	h.core.set()
	h.s.sets.Invalidate()
	has(t, "its scale is gone", h.validate("load", card)["scorecard.scorecard.kigumi:team-a/c"], "defaultScale of the scorecards plugin")
}

// People see the scorecards they can read, with their levels and what to do.
func TestListScorecards(t *testing.T) {
	h := newHarness(t)
	open := scorecard("kigumi-system", "open", obj{"scale": obj{"preset": "letters"}, "method": "score"}, chk("a", "", "true"), chk("b", "c", "true"))
	open["spec"].(obj)["checks"].([]any)[0].(obj)["startsOn"] = "2026-07-01"
	secret, bad := scorecard("team-a", "secret", nil, chk("a", "gold", "true")), scorecard("team-a", "bad", nil, chk("a", "gold", "x ="))
	h.core.set(open, secret, bad)
	h.core.hidden = map[string]bool{refOf(secret): true}
	rec := h.call("GET", "/_kigumi/cap/scorecard.v1/scorecards", "", "bob")
	var ans struct {
		Items    []scorecardJSON
		Complete bool
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &ans); err != nil || rec.Code != 200 || !ans.Complete || len(ans.Items) != 1 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	c := ans.Items[0]
	if c.Ref != refOf(open) || len(c.Levels) != 5 || c.Unrated != "Not rated" || c.Checks[0].StartsOn != "2026-07-01" || c.Checks[1].Level != "c" || c.Checks[1].Weight != 1 {
		t.Errorf("%+v", c)
	}
	h.core.down = true
	for _, path := range []string{"scorecard.v1/scorecards",
		"catalog-entity-ui.v1/presence?entity=component:default/payments", "badge.v1/badges?entity=component:default/payments"} {
		if rec := h.call("GET", "/_kigumi/cap/"+path, "", "bob"); rec.Code != 503 {
			t.Errorf("%s without the catalog: %d %s", path, rec.Code, rec.Body)
		}
	}
}

// Until the catalog has listed everything, what is missing can't be told.
func TestWaitsForTheCatalog(t *testing.T) {
	h := newHarness(t)
	h.core.incomplete = true
	b, _ := json.Marshal(obj{"mode": "load", "entities": []any{scorecard("team-a", "c", nil, chk("a", "gold", "true"))}})
	if rec := h.call("POST", "/_kigumi/cap/entity-validator.v1/validate", string(b), ""); rec.Code != 503 || rec.Header().Get("Retry-After") == "" {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	// Which kinds have the card and the tab isn't known either.
	if rec := h.call("GET", "/_kigumi/cap/catalog-entity-ui.v1/extensions", "", ""); rec.Code != 503 {
		t.Errorf("extensions: %d %s", rec.Code, rec.Body)
	}
}

func TestOutages(t *testing.T) {
	h := newHarness(t, &source{name: "scan", facts: []facts.Fact{offer("v.critical", facts.Number)}})
	h.core.set(scorecard("kigumi-system", "c", nil, chk("a", "gold", "facts.v.critical == 0")))
	faults, url := coretest.Break(t, contracts, h.s.catalog.Core)
	h.s.setCore(url)
	list := func() *http.Request {
		r := httptest.NewRequest("GET", "/_kigumi/cap/scorecard.v1/scorecards", nil)
		r.Header.Set("X-Kigumi-Identity", "bob")
		return r
	}
	coretest.Outages(t, contracts, h.s, faults, map[string]plugintest.Outage{
		"catalog.v1": {Request: list, Before: h.s.sets.Invalidate},
		"permission.v1": {Request: func() *http.Request {
			r := httptest.NewRequest("POST", "/api/scorecards/check?scorecard="+cardKind+":kigumi-system/c", nil)
			r.Header.Set("X-Kigumi-Identity", "bob")
			return r
		}, Before: h.s.authz.Reset},
		notifyCapability: {Request: list, Before: func() {
			tl := &teller{s: h.s}
			tl.send(t.Context(), message{to: []string{"group:default/dev"}, topic: topicDropped, title: "x", severity: "info", dedupe: "x"})
		}},
		facts.Capability: {Request: list, Before: func() { h.s.registry.Invalidate(); h.s.sets.Invalidate() }},
	})
}
