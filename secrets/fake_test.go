package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/secretstore"
	records "kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

const (
	testToken = "test-token"
	// marker is a secret's value, which the fake backends answer where no
	// contract has one: it must come out nowhere.
	marker = "S3CR3T-VALUE"
)

var written lockedBuffer // all the tests' logs

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}
func (l *lockedBuffer) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.NewTextHandler(&written, &slog.HandlerOptions{Level: slog.LevelDebug})))
	code := contracts.Main(m)
	if strings.Contains(written.String(), marker) {
		fmt.Println("a value is in the logs")
		code = 1
	}
	os.Exit(code)
}

type obj = map[string]any

const (
	payments = "group:default/payments"
	checkout = "group:default/checkout"
	platform = "group:default/platform"
	prod     = "secretstore:default/payments-prod"
	root     = "secretstore:default/platform"
)

// world is the plugin with a fake core: a catalog, permissions, two plugins
// that connect backends, and what the plugin sends.
type world struct {
	dir  string // the plugin's data
	t    *testing.T
	s    *server
	core *httptest.Server
	now  time.Time

	mu         sync.Mutex
	entities   map[string]obj             // by ref
	reads      map[string]map[string]bool // person -> the refs they can't read
	discover   map[string][]string        // person -> the stores they can see into
	incomplete bool
	secrets    map[string]obj // store and key -> what the backend answers
	notReady   map[string]string
	ungranted  string          // a store its provider may not read in full
	down       map[string]bool // providers
	limited    bool
	checking   bool // the catalog is what calls the plugin
	noAuthz    bool
	broken     map[string]bool // refs whose read fails
	calls      map[string]int
	notes      []obj
	noteStatus int
	published  []obj
	statuses   map[string]obj
	seen       strings.Builder // every answer
}

func entityOf(kind, name string, spec obj) obj {
	return obj{"apiVersion": "kigumi/v1", "kind": kind, "metadata": obj{"name": name, "namespace": "default"}, "spec": spec}
}

func sref(store, key, prop string) obj {
	o := obj{"store": store, "key": key}
	if prop != "" {
		o["property"] = prop
	}
	return o
}

func (wd *world) put(e obj) {
	wd.mu.Lock()
	defer wd.mu.Unlock()
	d := e["metadata"].(obj)
	wd.entities[strings.ToLower(e["kind"].(string))+":default/"+d["name"].(string)] = e
}

func (wd *world) set(fn func()) { wd.mu.Lock(); defer wd.mu.Unlock(); fn() }

func newWorld(t *testing.T) *world {
	wd := &world{t: t, now: time.Now().UTC().Truncate(time.Second), entities: map[string]obj{}, reads: map[string]map[string]bool{}, secrets: map[string]obj{},
		notReady: map[string]string{}, down: map[string]bool{}, calls: map[string]int{}, statuses: map[string]obj{}, noteStatus: http.StatusAccepted}
	st := func(name, owner, conn string, shared ...any) obj {
		return entityOf("SecretStore", name, obj{"owner": owner, "connection": conn, "path": "teams/" + name, "sharedWith": shared})
	}
	for _, e := range []obj{
		st("payments-prod", payments, "vault", checkout), st("platform", platform, "vault"), st("cloud", payments, "aws"),
		st("nowhere", payments, "nope"), st("twice", payments, "both"),
		entityOf("Component", "api", obj{"owner": payments, "secretPaths": []any{obj{"store": prod, "path": "apps/api"}, obj{"store": root, "path": "x"}}}),
		entityOf("Workflow", "deploy", obj{"owner": payments, "secrets": obj{"git": sref(prod, "github", "token"), "gone": sref(prod, "gone", "")}}),
		entityOf("Workflow", "ship", obj{"owner": checkout, "secrets": obj{"git": sref(prod, "github", "")}}),
		entityOf("Workflow", "steal", obj{"owner": checkout, "secrets": obj{"root": sref(root, "root", ""), "mine": sref(prod, "github", "")}}),
		entityOf("Repository", "repo", obj{"owner": payments, "credentials": obj{"read": sref(prod, "repos/a", "token")}}),
		entityOf("Workflow", "plain", obj{"owner": payments}),
	} {
		wd.put(e)
	}
	wd.discover = map[string][]string{"alice": {prod, root, "secretstore:default/cloud", "secretstore:default/nowhere", "secretstore:default/twice"}, "bob": {prod}, "carol": {}}
	// Bob is in checkout, and doesn't see what the others keep to themselves.
	wd.reads["bob"] = map[string]bool{root: true, "workflow:default/deploy": true}
	at := func(d time.Duration) string { return wd.now.Add(d).Format(time.RFC3339) }
	wd.secrets[prod+" github"] = obj{"state": "found", "properties": []string{"token"}, "changedAt": at(-time.Hour), "version": "3", "value": marker}
	wd.secrets[prod+" repos/a"] = obj{"state": "found", "expiresAt": at(100 * time.Hour), "data": obj{"token": marker}}
	wd.secrets[prod+" apps/api/db"] = obj{"state": "found", "rotateBy": at(-time.Hour)}
	wd.secrets[root+" root"] = obj{"state": "found"}
	wd.core = httptest.NewServer(contracts.Core(http.HandlerFunc(wd.serve)))
	t.Cleanup(wd.core.Close)
	wd.start(wd.core.URL, t.TempDir())
	t.Cleanup(func() {
		wd.mu.Lock()
		defer wd.mu.Unlock()
		out, _ := json.Marshal([]any{wd.notes, wd.published, wd.statuses})
		if strings.Contains(wd.seen.String()+string(out), marker) {
			t.Error("a value came out")
		}
	})
	return wd
}

func (wd *world) start(core, dir string) {
	if wd.s != nil {
		wd.s.db.Close()
	}
	db, err := records.Open(context.Background(), records.Options{DataDir: dir, Migrations: migrations})
	if err != nil {
		wd.t.Fatal(err)
	}
	wd.t.Cleanup(func() { db.Close() })
	wd.dir = dir
	wd.s = newServer(testToken, core, db)
	wd.s.now = func() time.Time { wd.mu.Lock(); defer wd.mu.Unlock(); return wd.now }
	wd.config(`{}`)
}

func (wd *world) config(cfg string) {
	if rec := wd.do("PUT", "/_kigumi/config", "", cfg); rec.Code != http.StatusNoContent {
		wd.t.Fatalf("config: %d %s", rec.Code, rec.Body)
	}
}

// later moves the clock, past what the plugin remembers for d.
func (wd *world) later(d time.Duration) { wd.set(func() { wd.now = wd.now.Add(d) }) }

func (wd *world) do(method, path, id, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+testToken)
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	if id != "" {
		r.Header.Set("X-Kigumi-Identity", id)
	}
	rec := httptest.NewRecorder()
	contracts.Handler(wd.s).ServeHTTP(rec, r)
	wd.set(func() { wd.seen.WriteString(rec.Body.String()) })
	return rec
}

// get asks secrets.v1 as id, wanting the status.
func (wd *world) get(want int, id, path string, v any) *httptest.ResponseRecorder {
	wd.t.Helper()
	rec := wd.do("GET", "/_kigumi/cap/secrets.v1"+path, id, "")
	if rec.Code != want {
		wd.t.Fatalf("%s as %q: %d, want %d: %s", path, id, rec.Code, want, rec.Body)
	}
	if v != nil {
		if err := json.Unmarshal(rec.Body.Bytes(), v); err != nil {
			wd.t.Fatal(err)
		}
	}
	return rec
}

// ---- the fake core ----

func (wd *world) serve(w http.ResponseWriter, r *http.Request) {
	id := r.Header.Get("X-Kigumi-Identity")
	body, _ := io.ReadAll(r.Body)
	var in obj
	json.Unmarshal(body, &in)
	wd.mu.Lock()
	defer wd.mu.Unlock()
	path := r.URL.Path
	switch {
	case wd.checking && id != "" && strings.HasPrefix(path, "/_kigumi/cap/catalog.v1/"):
		writeError(w, 508, "capability_loop", "catalog.v1 is already in this chain of calls")
	case wd.noAuthz && path == "/_kigumi/cap/permission.v1/authorize":
		writeError(w, 503, "provider_unavailable", "")
	case path == "/_kigumi/cap/catalog.v1/kinds":
		v := func(name string, refs []string, folders bool) obj {
			fields := []obj{{"name": "owner"}}
			if folders {
				fields = append(fields, obj{"name": "secretPaths[].store"})
			}
			return obj{"ref": strings.ToLower(name), "name": name, "versions": []obj{{"apiVersion": "kigumi/v1", "refFields": fields, "secretRefs": refs}}}
		}
		writeJSON(w, 200, obj{"items": []obj{v("Component", nil, true), v("Instance", []string{"secrets{}"}, true), v("Workflow", []string{"secrets{}"}, false),
			v("Repository", []string{"credentials.read", "credentials.write"}, false), v("Group", nil, false), v("SecretStore", nil, false)}})
	case path == "/_kigumi/cap/catalog.v1/entities":
		items := []obj{}
		for _, ref := range slices.Sorted(maps.Keys(wd.entities)) {
			if strings.HasPrefix(ref, r.URL.Query().Get("kind")+":") && !wd.reads[id][ref] {
				items = append(items, wd.entities[ref])
			}
		}
		writeJSON(w, 200, obj{"items": items, "total": len(items), "complete": !wd.incomplete})
	case strings.HasPrefix(path, "/_kigumi/cap/catalog.v1/entities/"):
		ref := strings.Replace(strings.TrimPrefix(path, "/_kigumi/cap/catalog.v1/entities/"), "/", ":", 1)
		if wd.broken[ref] {
			writeError(w, 503, "catalog_unavailable", "")
			return
		}
		e, ok := wd.entities[ref]
		if !ok || wd.reads[id][ref] {
			writeError(w, 404, "entity_not_found", "no entity")
			return
		}
		writeJSON(w, 200, wd.asSeen(e, id))
	case path == "/_kigumi/cap/permission.v1/authorize":
		res := []obj{}
		for _, c := range in["checks"].([]any) {
			c := c.(obj)
			if ref, _ := c["resource"].(obj)["ref"].(string); !refRE.MatchString(ref) {
				writeError(w, 400, "bad_request", "resource.ref must be a full ref")
				return
			}
			ref := c["resource"].(obj)["ref"].(string)
			res = append(res, obj{"allow": c["permission"] == "secrets.secret.discover" && slices.Contains(wd.discover[id], ref) ||
				c["permission"] == "catalog.entity.read" && !wd.reads[id][ref]})
		}
		writeJSON(w, 200, obj{"results": res})
	case path == "/_kigumi/providers/secret-store.v1":
		items := []obj{}
		for _, p := range []string{"secret-store-vault", "secret-store-aws"} {
			status := "ready"
			if wd.down[p] {
				status = "unhealthy"
			}
			items = append(items, obj{"name": p, "title": p, "status": status})
		}
		writeJSON(w, 200, obj{"items": items})
	case path == "/_kigumi/providers/catalog.v1":
		writeJSON(w, 200, obj{"items": []obj{{"name": "catalog", "title": "Catalog", "status": "ready", "mount": "/catalog"}}})
	case strings.HasPrefix(path, "/_kigumi/cap/secret-store.v1@"):
		if id != "" {
			wd.t.Errorf("%s was called for a person", path)
		}
		plugin, op, _ := strings.Cut(strings.TrimPrefix(path, "/_kigumi/cap/secret-store.v1@"), "/")
		wd.backend(w, r, plugin, op, in)
	case path == "/_kigumi/cap/notify.v1/notifications":
		if wd.noteStatus == http.StatusAccepted {
			wd.notes = append(wd.notes, in)
			writeJSON(w, wd.noteStatus, obj{"recipients": 1})
			return
		}
		writeError(w, wd.noteStatus, "unavailable", "")
	case path == "/_kigumi/events" && r.Method == "POST":
		for _, e := range in["events"].([]any) {
			wd.published = append(wd.published, e.(obj))
		}
		w.WriteHeader(http.StatusAccepted)
	case strings.HasPrefix(path, "/_kigumi/cap/entity-status.v1/entities/"):
		wd.statuses[strings.Replace(strings.TrimPrefix(path, "/_kigumi/cap/entity-status.v1/entities/"), "/", ":", 1)] = in
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// asSeen is e as the catalog shows it to id: without refs to what they
// can't read.
func (wd *world) asSeen(e obj, id string) obj {
	if id == "" {
		return e
	}
	b, _ := json.Marshal(e)
	var out obj
	json.Unmarshal(b, &out)
	var clean func(v any)
	clean = func(v any) {
		switch v := v.(type) {
		case obj:
			if st, _ := v["store"].(string); wd.reads[id][st] {
				delete(v, "store")
			}
			for _, x := range v {
				clean(x)
			}
		case []any:
			for _, x := range v {
				clean(x)
			}
		}
	}
	clean(out["spec"])
	return out
}

func (wd *world) backend(w http.ResponseWriter, r *http.Request, plugin, op string, in obj) {
	wd.calls[op]++
	if wd.down[plugin] {
		writeError(w, 503, "provider_unavailable", "")
		return
	}
	mine := map[string][]string{"secret-store-vault": {"vault", "both"}, "secret-store-aws": {"aws", "both"}}[plugin]
	if op == "connections" {
		items := []obj{}
		for _, n := range mine {
			items = append(items, obj{"name": n, "type": "vault", "title": "Vault", "signInCommand": "vault login"})
		}
		writeJSON(w, 200, obj{"items": items})
		return
	}
	if op == "check" {
		items := []obj{}
		for _, s := range in["stores"].([]any) {
			s := s.(obj)
			if p, _ := s["spec"].(obj)["path"].(string); strings.HasPrefix(p, "stolen") {
				items = append(items, obj{"ref": s["ref"], "problems": []obj{{"field": "spec.path", "message": "Outside your limits."}}})
			}
		}
		writeJSON(w, 200, obj{"items": items})
		return
	}
	ref, _ := in["store"].(string)
	if ref == "" {
		ref = r.URL.Query().Get("store")
	}
	e := wd.entities[ref]
	if e == nil || !slices.Contains(mine, e["spec"].(obj)["connection"].(string)) {
		writeError(w, 404, "no_connection", "")
		return
	}
	if ref == wd.ungranted {
		writeError(w, 503, secretstore.NotGranted, "It doesn't have access.")
		return
	}
	if op == "store" {
		h := obj{"store": ref, "state": "ready", "location": []string{"secret", "teams"}, "url": "https://vault.example.com/ui"}
		if msg := wd.notReady[ref]; msg != "" {
			h = obj{"store": ref, "state": "notReady", "reason": "canReadValues", "message": msg}
		}
		writeJSON(w, 200, h)
		return
	}
	switch {
	case wd.notReady[ref] != "":
		writeError(w, 409, "not_ready", wd.notReady[ref])
		return
	case wd.limited && op != "locations":
		w.Header().Set("Retry-After", "7")
		writeError(w, 429, "rate_limited", "")
		return
	}
	of := func(key, prop string) obj {
		out := obj{"key": key, "state": "missing"}
		maps.Copy(out, wd.secrets[ref+" "+key])
		if prop != "" {
			out["property"] = prop
		}
		return out
	}
	switch op {
	case "secrets":
		q, items, folders := r.URL.Query(), []obj{}, map[string]bool{}
		if q.Get("cursor") == "bad" {
			writeError(w, 400, "bad_request", "cursor isn't one this list gave")
			return
		}
		prefix := ""
		if p := q.Get("path"); p != "" {
			prefix = p + "/"
		}
		for _, k := range slices.Sorted(maps.Keys(wd.secrets)) {
			key, ok := strings.CutPrefix(k, ref+" "+prefix)
			if !ok {
				continue
			}
			if dir, _, deep := strings.Cut(key, "/"); deep {
				if !folders[dir] {
					items = append([]obj{{"type": "folder", "name": dir}}, items...)
				}
				folders[dir] = true
				continue
			}
			items = append(items, obj{"type": "secret", "name": key, "secret": of(prefix+key, "")})
		}
		writeJSON(w, 200, obj{"path": q.Get("path"), "items": items})
	case "lookup", "locations":
		items := []obj{}
		for _, n := range in["secrets"].([]any) {
			n := n.(obj)
			prop, _ := n["property"].(string)
			if op == "lookup" {
				items = append(items, of(n["key"].(string), prop))
				continue
			}
			l := obj{"type": "vault", "address": "https://vault.example.com", "mount": "secret", "path": "teams/" + n["key"].(string)}
			if prop != "" {
				l["property"] = prop
			}
			items = append(items, l)
		}
		writeJSON(w, 200, obj{"items": items})
	}
}
