package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/coretest"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/secretstore"
	records "kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store/storetest"
	"kigumi.sadman.xyz/kigumi/spec/plugintest"
)

type stores struct {
	Items      []storeHealth
	NextCursor string
}

func (l stores) names() string {
	var out []string
	for _, i := range l.Items {
		out = append(out, strings.TrimPrefix(i.Store, "secretstore:default/")+"="+i.State)
	}
	return strings.Join(out, " ")
}

func TestStores(t *testing.T) {
	wd := newWorld(t)
	var l stores
	wd.get(200, "alice", "/stores", &l)
	if l.names() != "cloud=ready nowhere=notReady payments-prod=ready platform=ready twice=notReady" {
		t.Errorf("alice: %s", l.names())
	}
	if p := l.Items[2]; p.Backend != "Vault" || p.Owner != payments || p.CheckedAt == nil || p.SignInCommand == "" || len(p.Location) != 2 {
		t.Errorf("%+v", p)
	}
	for i, want := range map[int]string{1: "no connection named", 4: "Two plugins"} {
		if !strings.Contains(l.Items[i].Message, want) {
			t.Errorf("%q, want %q", l.Items[i].Message, want)
		}
	}
	wd.get(200, "bob", "/stores", &l)
	if l.names() != "payments-prod=ready" {
		t.Errorf("bob: %s", l.names())
	}
	wd.get(200, "carol", "/stores", &l)
	if len(l.Items) != 0 {
		t.Errorf("carol: %s", l.names())
	}
	// A permission on a store the person can't read shows them nothing.
	wd.set(func() { wd.discover["bob"] = append(wd.discover["bob"], root) })
	wd.get(200, "bob", "/stores", &l)
	if l.names() != "payments-prod=ready" {
		t.Errorf("bob, who can't read platform: %s", l.names())
	}
	wd.get(200, "alice", "/stores?owner="+platform, &l)
	if l.names() != "platform=ready" {
		t.Errorf("by owner: %s", l.names())
	}
	var pages []string
	for cursor := ""; ; cursor = l.NextCursor {
		l = stores{}
		wd.get(200, "alice", "/stores?limit=2&cursor="+cursor, &l)
		pages = append(pages, l.names())
		if l.NextCursor == "" {
			break
		}
	}
	if len(pages) != 3 {
		t.Errorf("pages: %q", pages)
	}
	wd.get(400, "alice", "/stores?cursor=x", nil)
	wd.get(400, "alice", "/stores?limit=0", nil)
	wd.get(400, "alice", "/stores?owner=payments", nil)
	wd.get(401, "", "/stores", nil)
}

type listed struct {
	Store      storeHealth
	Path, Root string
	Items      []struct {
		Type, Name string
		Secret     *secretView
	}
}

func (l listed) names() string {
	var out []string
	for _, i := range l.Items {
		out = append(out, i.Type+" "+i.Name)
	}
	return strings.Join(out, ", ")
}

func TestListSecrets(t *testing.T) {
	wd := newWorld(t)
	before := len(contracts.AuditEvents())
	var l listed
	wd.get(200, "alice", "/secrets?store="+prod, &l)
	if l.names() != "folder repos, folder apps, secret github" || l.Store.State != "ready" {
		t.Errorf("%s %+v", l.names(), l.Store)
	}
	if u := l.Items[2].Secret; !slices.Equal(u.UsedBy, []string{"workflow:default/deploy", "workflow:default/ship", "workflow:default/steal"}) || u.UsedByMore {
		t.Errorf("used by %q", u.UsedBy)
	}
	// Bob can't read one of them, and hears only that there are more.
	wd.get(200, "bob", "/secrets?store="+prod, &l)
	if u := l.Items[2].Secret; !slices.Equal(u.UsedBy, []string{"workflow:default/ship", "workflow:default/steal"}) || !u.UsedByMore {
		t.Errorf("for bob, used by %q %v", u.UsedBy, u.UsedByMore)
	}
	wd.get(200, "alice", "/secrets?store="+prod+"&path=apps/api", &l)
	if s := l.Items[0].Secret; s.Warning != rotationOverdue || !slices.Equal(s.UsedBy, []string{"component:default/api"}) {
		t.Errorf("%+v", s)
	}

	// An app's tab stays in the app's folder.
	wd.get(200, "alice", "/secrets?store="+prod+"&entity=component:default/api&path=apps/api", &l)
	if l.Root != "apps/api" || l.names() != "secret db" {
		t.Errorf("%q %s", l.Root, l.names())
	}
	for _, p := range []string{"", "&path=apps", "&path=apps/api2", "&path=repos"} {
		wd.get(400, "alice", "/secrets?store="+prod+"&entity=component:default/api"+p, nil)
	}
	// Its other folder is in a store its owner can't use.
	wd.get(409, "alice", "/secrets?store="+root+"&entity=component:default/api&path=x", nil)
	wd.get(400, "alice", "/secrets?store="+prod+"&path=../platform", nil)
	wd.get(400, "alice", "/secrets?store="+prod+"&cursor=bad", nil)
	wd.get(400, "alice", "/secrets?store=payments-prod", nil)
	wd.get(404, "alice", "/secrets?store=secretstore:default/none", nil)
	wd.get(404, "bob", "/secrets?store="+root, nil)
	wd.get(403, "carol", "/secrets?store="+prod+"&path=apps", nil)
	wd.get(401, "", "/secrets?store="+prod, nil)
	wd.get(409, "alice", "/secrets?store=secretstore:default/nowhere", nil)
	wd.set(func() { wd.limited = true })
	if rec := wd.get(429, "alice", "/secrets?store="+prod, nil); rec.Header().Get("Retry-After") != "7" {
		t.Error("no Retry-After")
	}
	wd.set(func() { wd.limited, wd.down["secret-store-vault"] = false, true })
	wd.get(503, "alice", "/secrets?store="+prod, nil)

	wd.flush()
	denied := 0
	for _, e := range contracts.AuditEvents()[before:] {
		if e.Type == "secrets.secret.discover" && e.Outcome == "denied" && e.Reason == "forbidden" {
			denied++
		}
	}
	if denied != 1 {
		t.Errorf("%d refusals audited, want carol's", denied)
	}
}

// flush sends what the plugin has queued.
func (wd *world) flush() {
	wd.t.Helper()
	if err := wd.s.audit.Flush(context.Background()); err != nil {
		wd.t.Fatal(err)
	}
}

type namedAnswer struct {
	Items []struct {
		Field, Store string
		Secret       secretView
	}
	Paths []struct {
		Store storeHealth
		Path  string
	}
	Withheld bool
}

func (n namedAnswer) states() string {
	var out []string
	for _, i := range n.Items {
		out = append(out, i.Field+"="+i.Secret.State)
	}
	return strings.Join(out, " ")
}

func TestEntitySecrets(t *testing.T) {
	wd := newWorld(t)
	of := func(id, ref string) (n namedAnswer) {
		t.Helper()
		wd.get(200, id, "/entity-secrets?entity="+ref, &n)
		return n
	}
	if n := of("alice", "workflow:default/deploy"); n.states() != "spec.secrets.git=found spec.secrets.gone=missing" || n.Withheld || n.Items[1].Secret.Message == "" {
		t.Errorf("%+v", n)
	}
	if n := of("alice", "repository:default/repo"); n.states() != "spec.credentials.read=found" || n.Items[0].Secret.Warning != expiring {
		t.Errorf("%+v", n)
	}
	if n := of("alice", "component:default/api"); len(n.Paths) != 2 || n.Paths[0].Store.State != "ready" || n.Paths[1].Store.State != "notReady" {
		t.Errorf("%+v", n)
	}
	if n := of("alice", "workflow:default/plain"); len(n.Items)+len(n.Paths) != 0 {
		t.Errorf("%+v", n)
	}
	// Alice sees into both stores, but the workflow can't use one of them.
	if n := of("alice", "workflow:default/steal"); n.states() != "spec.secrets.mine=found spec.secrets.root=notUsable" {
		t.Errorf("%+v", n)
	}
	// Bob can't read that store, and carol sees into none.
	if n := of("bob", "workflow:default/steal"); n.states() != "spec.secrets.mine=found" || !n.Withheld {
		t.Errorf("bob: %+v", n)
	}
	if n := of("carol", "workflow:default/deploy"); len(n.Items) != 0 || !n.Withheld {
		t.Errorf("carol: %+v", n)
	}
	wd.get(404, "bob", "/entity-secrets?entity=workflow:default/deploy", nil)
	wd.get(400, "bob", "/entity-secrets?entity=deploy", nil)
	wd.get(401, "", "/entity-secrets?entity=workflow:default/deploy", nil)

	// Down: the last state seen, else unavailable; never missing.
	wd.later(time.Minute)
	wd.set(func() { wd.down["secret-store-vault"] = true })
	n := of("alice", "workflow:default/deploy")
	if s := n.Items[0].Secret; s.State != "found" || !s.Stale || s.CheckedAt == nil {
		t.Errorf("%+v", s)
	}
	wd.put(entityOf("Workflow", "deploy", obj{"owner": payments, "secrets": obj{"new": sref(prod, "never-seen", "")}}))
	wd.s.index.Invalidate()
	if n := of("alice", "workflow:default/deploy"); n.states() != "spec.secrets.new=unavailable" {
		t.Errorf("%+v", n)
	}
	// A store that moves takes nothing it had along.
	wd.set(func() {
		wd.down["secret-store-vault"] = false
		wd.entities[prod]["spec"].(obj)["path"] = "teams/other"
		wd.secrets = map[string]obj{}
	})
	wd.s.index.Invalidate()
	wd.later(5 * time.Second)
	if n := of("alice", "workflow:default/ship"); n.states() != "spec.secrets.git=missing" {
		t.Errorf("after a move: %+v", n)
	}
	wd.later(time.Minute)
	wd.set(func() { wd.notReady[prod] = "The role can read values." })
	if n := of("alice", "workflow:default/ship"); n.states() != "spec.secrets.git=notUsable" || n.Items[0].Secret.Message != "The role can read values." {
		t.Errorf("not ready: %+v", n)
	}
	wd.set(func() { wd.incomplete = true })
	wd.s.index.Forget()
	wd.get(503, "alice", "/entity-secrets?entity=workflow:default/ship", nil)
}

// TestNotGranted checks that a store its provider may not read is told as
// one to fix, not as an outage.
func TestNotGranted(t *testing.T) {
	wd := newWorld(t)
	wd.set(func() { wd.ungranted = prod })
	st := &store{Ref: prod, Connection: "vault", place: prod}
	h := wd.s.backends.storeOf(t.Context(), st)
	if h.State != isNotReady || h.reason != "notGranted" || h.Message != "It doesn't have access." {
		t.Errorf("%+v", h)
	}
	got, err := wd.s.backends.lookup(t.Context(), st, []secretstore.Name{{Key: "github"}}, 0)
	var nr *notReady
	if !errors.As(err, &nr) {
		t.Errorf("%+v, %v", got, err)
	}
}

func TestLocations(t *testing.T) {
	wd := newWorld(t)
	type ans struct {
		Items []struct {
			Field, Name, Reason string
			Location            map[string]string
		}
	}
	var a ans
	wd.get(200, "", "/locations?entity=workflow:default/deploy", &a)
	if len(a.Items) != 2 || a.Items[0].Name != "git" || a.Items[0].Location["path"] != "teams/github" || a.Items[0].Location["property"] != "token" || a.Items[1].Location == nil {
		t.Errorf("%+v", a)
	}
	a = ans{}
	wd.get(200, "", "/locations?entity=workflow:default/steal", &a)
	if a.Items[0].Location == nil || a.Items[1].Location != nil || a.Items[1].Reason == "" {
		t.Errorf("another team's store: %+v", a)
	}
	a = ans{}
	wd.get(200, "bob", "/locations?entity=workflow:default/steal", &a)
	if a.Items[0].Location == nil || a.Items[1].Location != nil {
		t.Errorf("bob: %+v", a)
	}
	wd.get(404, "bob", "/locations?entity=workflow:default/deploy", nil)
	wd.get(404, "", "/locations?entity=workflow:default/none", nil)
	wd.set(func() { wd.notReady[prod] = "No." })
	a = ans{}
	wd.get(200, "", "/locations?entity=workflow:default/ship", &a)
	if a.Items[0].Location != nil || a.Items[0].Reason != "No." {
		t.Errorf("not ready: %+v", a)
	}
	wd.set(func() { wd.down["secret-store-vault"] = true })
	wd.get(503, "", "/locations?entity=workflow:default/ship", nil)
	wd.get(200, "", "/locations?entity=workflow:default/plain", nil)
}

func (wd *world) validate(id, mode string, es ...obj) map[string][]string {
	wd.t.Helper()
	body, _ := json.Marshal(obj{"mode": mode, "entities": es})
	wd.set(func() { wd.checking = true })
	defer wd.set(func() { wd.checking = false })
	rec := wd.do("POST", "/_kigumi/cap/entity-validator.v1/validate", id, string(body))
	var ans struct {
		Items []struct {
			Ref      string
			Problems []problem
		}
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &ans); rec.Code != 200 || err != nil {
		wd.t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	out := map[string][]string{}
	for _, i := range ans.Items {
		for _, p := range i.Problems {
			out[i.Ref] = append(out[i.Ref], p.Severity+" "+p.Field+": "+p.Message)
		}
	}
	return out
}

func TestValidate(t *testing.T) {
	wd := newWorld(t)
	if rec := wd.do("GET", "/_kigumi/cap/entity-validator.v1/kinds", "", ""); !strings.Contains(rec.Body.String(), `["component","instance","repository","secretstore","workflow"]`) || !strings.Contains(rec.Body.String(), `"needsCaller":true`) {
		t.Error(rec.Body)
	}
	wf := func(owner string, refs obj) obj {
		return entityOf("Workflow", "new", obj{"owner": owner, "secrets": refs})
	}
	st := func(name, owner, conn, path string) obj {
		return entityOf("SecretStore", name, obj{"owner": owner, "connection": conn, "path": path})
	}
	const ref = "workflow:default/new"
	for name, c := range map[string]struct {
		id, mode string
		es       []obj
		want     string // in the first problem; "" for none
	}{
		"found":                      {"alice", "check", []obj{wf(payments, obj{"a": sref(prod, "github", "")})}, ""},
		"missing":                    {"alice", "check", []obj{wf(payments, obj{"a": sref(prod, "nope", "")})}, "warning spec.secrets.a: This secret isn't"},
		"missing, no permission":     {"carol", "check", []obj{wf(payments, obj{"a": sref(prod, "nope", "")})}, ""},
		"missing, no person":         {"", "check", []obj{wf(payments, obj{"a": sref(prod, "nope", "")})}, ""},
		"missing, in the catalog":    {"", "load", []obj{wf(payments, obj{"a": sref(prod, "nope", "")})}, ""},
		"another team's":             {"alice", "check", []obj{wf(checkout, obj{"a": sref(root, "root", "")})}, "error spec.secrets.a.store: The entity's owner can't"},
		"another team's, loaded":     {"", "load", []obj{wf(checkout, obj{"a": sref(root, "root", "")})}, "error spec.secrets.a.store: The entity's owner can't"},
		"no owner":                   {"alice", "check", []obj{wf("", obj{"a": sref(prod, "github", "")})}, "error spec.secrets.a.store: The entity has no owner"},
		"no such store":              {"alice", "check", []obj{wf(payments, obj{"a": sref("secretstore:default/none", "x", "")})}, ""},
		"a store in the same change": {"alice", "check", []obj{wf(payments, obj{"a": sref("secretstore:default/fresh", "x", "")}), st("fresh", payments, "vault", "teams/fresh")}, ""},
		"a store taken over":         {"alice", "check", []obj{wf(checkout, obj{"a": sref(prod, "nope", "")}), st("payments-prod", checkout, "vault", "teams/payments-prod")}, ""},
	} {
		got := wd.validate(c.id, c.mode, c.es...)[ref]
		if c.want == "" && len(got) != 0 || c.want != "" && (len(got) != 1 || !strings.HasPrefix(got[0], c.want)) {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
	bad := wd.validate("alice", "check", st("a", payments, "vault", "stolen/x"), st("b", payments, "nope", "x"), st("c", payments, "vault", "teams/c"))
	if len(bad) != 2 || !strings.HasPrefix(bad["secretstore:default/a"][0], "error spec.path") || !strings.HasPrefix(bad["secretstore:default/b"][0], "error spec.connection") {
		t.Errorf("%q", bad)
	}
	// Who has the permission but can't read the store is told nothing.
	wd.set(func() { wd.discover["bob"] = append(wd.discover["bob"], root) })
	if got := wd.validate("bob", "check", wf(platform, obj{"a": sref(root, "nope", "")})); len(got) != 0 {
		t.Errorf("bob: %q", got)
	}
	wd.s.authz.Reset()
	wd.set(func() { wd.noAuthz = true })
	if got := wd.validate("alice", "check", wf(payments, obj{"a": sref(prod, "nope", "")})); len(got[ref]) != 1 || !strings.Contains(got[ref][0], "permissions can't be checked") {
		t.Errorf("without permissions: %q", got)
	}
	wd.set(func() { wd.noAuthz = false })
	wd.s.authz.Reset()
	wd.config(`{"missingSecrets": "error"}`)
	if got := wd.validate("alice", "check", wf(payments, obj{"a": sref(prod, "nope", "")})); !strings.HasPrefix(got[ref][0], "error") {
		t.Errorf("%q", got)
	}
	wd.later(time.Minute)
	wd.set(func() { wd.down["secret-store-vault"] = true })
	down := wd.validate("alice", "check", wf(payments, obj{"a": sref(prod, "nope", "")}), st("c", payments, "vault", "x"))
	if len(down) != 2 || !strings.HasPrefix(down[ref][0], "warning") || !strings.HasPrefix(down["secretstore:default/c"][0], "warning") {
		t.Errorf("down: %q", down)
	}
	if got := wd.validate("", "load", st("c", payments, "vault", "x")); len(got) != 0 {
		t.Errorf("down, loaded: %q", got)
	}
	if rec := wd.do("POST", "/_kigumi/cap/entity-validator.v1/validate", "", `{"mode": "x"}`); rec.Code != 400 {
		t.Error(rec.Code)
	}
}

// TestTold follows one store: its owner hears of each problem once.
func TestTold(t *testing.T) {
	wd := newWorld(t)
	dir := wd.dir
	look := func() (notes []obj) {
		t.Helper()
		wd.set(func() { wd.notes = nil })
		_, err := wd.s.reconcile(t.Context(), prod)
		wd.mu.Lock()
		defer wd.mu.Unlock()
		if (err != nil) != (wd.noteStatus == 503) {
			t.Fatal(err)
		}
		return wd.notes
	}
	notes := look()
	if len(notes) != 2 {
		t.Fatalf("%v", notes)
	}
	n := notes[0]
	if n["topic"] != topicMissing || n["to"].([]any)[0] != payments || n["link"] != "/catalog/secretstore/default/payments-prod" ||
		!strings.Contains(n["body"].(string), "gone: This secret isn't in the store. Add it there, or correct the key. Used by 1 entity.") {
		t.Errorf("%v", n)
	}
	if n := notes[1]; n["topic"] != topicExpiring || n["timestamps"] == nil || !strings.Contains(n["body"].(string), "{expires0|date}") {
		t.Errorf("%v", n)
	}
	if notes := look(); len(notes) != 0 {
		t.Errorf("told twice: %v", notes)
	}
	// Nor after a restart, nor while the backend is down.
	wd.start(wd.core.URL, dir)
	wd.set(func() { wd.down["secret-store-vault"] = true })
	if notes := look(); len(notes) != 0 {
		t.Errorf("told while down: %v", notes)
	}
	wd.later(time.Minute)
	wd.set(func() { wd.down["secret-store-vault"] = false })
	if notes := look(); len(notes) != 0 {
		t.Errorf("told again after an outage: %v", notes)
	}
	// Fixed, then lost: a new problem. One that can't be sent is told later.
	wd.set(func() { wd.secrets[prod+" gone"] = obj{"state": "found"} })
	look()
	wd.set(func() { delete(wd.secrets, prod+" gone"); wd.noteStatus = 503 })
	look()
	wd.set(func() { wd.noteStatus = 202 })
	if notes := look(); len(notes) != 1 {
		t.Errorf("%v", notes)
	}
	kept, err := wd.s.seen.get(t.Context(), prod)
	if out := fmt.Sprint(kept); err != nil || strings.Contains(out, marker) || !strings.Contains(out, "missing") {
		t.Errorf("%v %s", err, out)
	}
	// While what they were told can't be read, nobody is told.
	down, err := records.Open(t.Context(), records.Options{URL: "postgres://127.0.0.1:1/none", Migrations: migrations})
	if err != nil {
		t.Fatal(err)
	}
	defer down.Close()
	wd.s.seen = &seen{down}
	wd.set(func() { wd.notes = nil })
	if _, err := wd.s.reconcile(t.Context(), prod); err == nil || len(wd.notes) != 0 {
		t.Errorf("told without the store: %v %v", err, wd.notes)
	}
}

func TestSeen(t *testing.T) {
	storetest.Run(t, migrations, func(t *testing.T, e *storetest.Env) {
		sn := &seen{e.Open(t)}
		for _, want := range []map[secretstore.Name]string{{{Key: "a"}: "missing", {Key: "a", Property: "p"}: "found"}, {{Key: "b"}: "found"}, nil} {
			if err := sn.set(t.Context(), prod, want); err != nil {
				t.Fatal(err)
			}
			if got, err := sn.get(t.Context(), prod); err != nil || !maps.Equal(got, want) {
				t.Errorf("%v %v, want %v", got, err, want)
			}
			if refs, err := sn.stores(t.Context()); err != nil || (len(refs) == 1) != (len(want) > 0) {
				t.Errorf("%v %v", refs, err)
			}
		}
	})
}

// TestWatch runs the background work whole: status, events and metrics.
func TestWatch(t *testing.T) {
	wd := newWorld(t)
	wd.put(entityOf("Instance", "api-live", obj{"owner": payments, "instanceOf": "component:default/api", "secrets": obj{"gone": sref(prod, "gone", "")}}))
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); wd.s.watch(ctx) }()
	wait := func(what string, ok func() bool) {
		t.Helper()
		for end := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			wd.mu.Lock()
			yes := ok()
			wd.mu.Unlock()
			if yes {
				return
			}
			if time.Now().After(end) {
				t.Fatalf("no %s", what)
			}
		}
	}
	cond := func(ref string) string {
		cs, _ := wd.statuses[ref]["conditions"].([]any)
		if len(cs) == 0 {
			return ""
		}
		c := cs[0].(obj)
		return c["type"].(string) + " " + c["status"].(string) + " " + c["reason"].(string)
	}
	wait("status", func() bool {
		return cond(prod) == "Ready True Ready" && cond("secretstore:default/nowhere") == "Ready False NoConnection"
	})
	wait("event", func() bool {
		return slices.ContainsFunc(wd.published, func(e obj) bool {
			return e["type"] == secretChanged && e["subject"] == "workflow:default/deploy" && e["to"].([]any)[0] == payments
		})
	})
	wait("event for the component of an instance", func() bool {
		return slices.ContainsFunc(wd.published, func(e obj) bool {
			return e["type"] == secretChanged && e["subject"] == "component:default/api"
		})
	})
	metric := func(want string) func() bool {
		return func() bool {
			rec := httptest.NewRecorder()
			r := httptest.NewRequest("GET", "/_kigumi/metrics", nil)
			r.Header.Set("Authorization", "Bearer "+testToken)
			contracts.Handler(wd.s).ServeHTTP(rec, r)
			return strings.Contains(rec.Body.String(), want)
		}
	}
	wait("metric", metric(`secrets_named{connection="vault",state="missing"} 1`))
	if c, ok := wd.s.health.Get("Connections"); !ok || c.Status != "False" || !strings.Contains(c.Message, "both") {
		t.Errorf("%+v", c)
	}
	wd.set(func() { delete(wd.entities, prod) })
	wd.s.index.Invalidate()
	wait("forgetting", func() bool { m, err := wd.s.seen.get(t.Context(), prod); return err == nil && len(m) == 0 })
	stop()
	<-done
}

func TestConfig(t *testing.T) {
	for _, bad := range []string{`{"x": 1}`, `{"missingSecrets": "no"}`, `{"expiryWarningDays": 0}`, `{"checkInterval": "1s"}`, `{"checkInterval": "soon"}`, `{} {}`} {
		if _, err := parseConfig([]byte(bad)); err == nil {
			t.Errorf("%s was taken", bad)
		}
	}
}

func TestProtocol(t *testing.T) {
	wd := newWorld(t)
	for _, p := range []string{"/_kigumi/manifest", "/_kigumi/health"} {
		if rec := wd.do("GET", p, "", ""); rec.Code != 200 {
			t.Errorf("%s: %d", p, rec.Code)
		}
	}
	if rec := wd.do("GET", "/_kigumi/nothing", "", ""); rec.Code != 404 {
		t.Error(rec.Code)
	}
	rec := httptest.NewRecorder()
	wd.s.ServeHTTP(rec, httptest.NewRequest("GET", "/_kigumi/manifest", nil))
	if rec.Code != 401 {
		t.Error(rec.Code)
	}
}

func TestOutages(t *testing.T) {
	wd := newWorld(t)
	faults, url := coretest.Break(t, contracts, wd.core.URL)
	wd.start(url, t.TempDir())
	ask := func() *http.Request {
		r := httptest.NewRequest("GET", "/_kigumi/cap/secrets.v1/entity-secrets?entity=workflow:default/deploy", nil)
		r.Header.Set("X-Kigumi-Identity", "alice")
		return r
	}
	fresh := func() {
		wd.s.backends.reset()
		wd.s.authz.Reset()
		wd.s.backends.mu.Lock()
		clear(wd.s.backends.known)
		wd.s.backends.mu.Unlock()
	}
	// What is known of a secret differs by when it was asked.
	same := func(a, b []byte) bool {
		strip := func(b []byte) string {
			var v namedAnswer
			json.Unmarshal(b, &v)
			return v.states()
		}
		return strip(a) == strip(b)
	}
	go wd.s.status.Run(t.Context())
	n := 0
	o := plugintest.Outage{Request: ask, Before: fresh, Same: same}
	coretest.Outages(t, contracts, wd.s, faults, map[string]plugintest.Outage{
		"catalog.v1": o, "permission.v1": o, "secret-store.v1": o,
		"notify.v1": {Request: ask, Same: same, Before: func() {
			fresh()
			wd.s.seen.set(t.Context(), prod, nil) // a problem to tell of
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			wd.s.reconcile(ctx, prod)
		}},
		"entity-status.v1": {Request: ask, Same: same, Before: func() {
			fresh()
			n++ // something new to report
			wd.s.status.Report(prod, catalog.Condition{Type: catalog.ConditionReady, Status: "True", Reason: fmt.Sprintf("Test%d", n)})
		}},
	})
}
