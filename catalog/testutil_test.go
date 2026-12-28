package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

// testSource is the name tests give a source unless they say otherwise.
const testSource = "catalog-source-fs"

// testCore stands in for core's provider list and catalog-source.v1 calls.
// Each source reads the YAML files of a directory the way catalog-source-fs
// does, so tests can keep writing catalog files.
type testCore struct {
	srv *httptest.Server

	mu         sync.Mutex
	names      []string          // provider list, in order
	roots      map[string]string // source name -> directory
	fail       map[string]int    // source name -> status to answer documents with
	listStatus int               // answers the provider list with this status when set
	calls      map[string]int    // documents calls per source
	full       map[string]int    // 200 answers per source
	bad        []string          // requests that broke the rules
	hold       chan struct{}     // when set, documents calls wait for it to close

	// validators are the entity-validator.v1 providers, by name, in
	// validatorNames order.
	validatorNames []string
	validators     map[string]*testValidator

	// defaulters are the entity-defaults.v1 providers, by name, in
	// defaulterNames order; defaultsListStatus answers their list with
	// this status when set.
	defaulterNames     []string
	defaulters         map[string]*testDefaulter
	defaultsListStatus int
}

// testDefaulter stands in for an entity-defaults.v1 provider.
type testDefaulter struct {
	kinds    []string // its inputs
	starting bool     // core lists it as starting
	status   int      // answers defaults with this status when set
	// fill answers an entity's fills, given the inputs; problems are the
	// answer's problems.
	fill     func(mode string, e map[string]any, inputs []map[string]any) []map[string]any
	problems []map[string]string
	// calls are the modes it was asked in; sent the refs of each call and
	// got the refs of its inputs.
	calls  []string
	sent   [][]string
	got    [][]string
	global []string // the globalNamespaces of the last call
}

// setDefaulter adds or replaces an entity-defaults.v1 provider.
func (c *testCore) setDefaulter(name string, d *testDefaulter) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.defaulters == nil {
		c.defaulters = map[string]*testDefaulter{}
	}
	if _, ok := c.defaulters[name]; !ok {
		c.defaulterNames = append(c.defaulterNames, name)
	}
	c.defaulters[name] = d
}

// sentRefOf is the full ref of an entity as the catalog sends it.
func sentRefOf(e map[string]any) string {
	m, _ := e["metadata"].(map[string]any)
	kind := strings.ToLower(fmt.Sprint(e["kind"]))
	if av := fmt.Sprint(e["apiVersion"]); strings.Contains(av, ".") {
		group, _, _ := strings.Cut(av, "/")
		kind += "." + group
	}
	return kind + ":" + fmt.Sprint(m["namespace"]) + "/" + fmt.Sprint(m["name"])
}

func (c *testCore) handleDefaulter(w http.ResponseWriter, r *http.Request) bool {
	if r.URL.Path == "/_kigumi/providers/entity-defaults.v1" {
		if c.defaultsListStatus != 0 {
			w.WriteHeader(c.defaultsListStatus)
			w.Write([]byte(`{"error":{"code":"internal","message":"x"}}`))
			return true
		}
		items := []map[string]string{}
		for _, n := range c.defaulterNames {
			status := "ready"
			if c.defaulters[n].starting {
				status = "starting"
			}
			items = append(items, map[string]string{"name": n, "status": status})
		}
		json.NewEncoder(w).Encode(map[string]any{"items": items})
		return true
	}
	rest, ok := strings.CutPrefix(r.URL.Path, "/_kigumi/cap/entity-defaults.v1@")
	if !ok {
		return false
	}
	name, op, _ := strings.Cut(rest, "/")
	d := c.defaulters[name]
	switch {
	case d == nil:
		w.WriteHeader(404)
		w.Write([]byte(`{"error":{"code":"capability_not_found","message":"x"}}`))
	case d.starting:
		w.WriteHeader(503)
		w.Write([]byte(`{"error":{"code":"provider_unavailable","message":"x"}}`))
	case op == "inputs" && r.Method == "GET":
		items := d.kinds
		if items == nil {
			items = []string{}
		}
		json.NewEncoder(w).Encode(map[string]any{"items": items})
	case op == "defaults" && r.Method == "POST":
		var in struct {
			Mode     string           `json:"mode"`
			Entities []map[string]any `json:"entities"`
			Inputs   []map[string]any `json:"inputs"`
			Global   []string         `json:"globalNamespaces"`
		}
		if json.NewDecoder(r.Body).Decode(&in) != nil || len(in.Entities) == 0 || len(in.Entities) > 1000 || in.Inputs == nil || in.Global == nil {
			c.bad = append(c.bad, "defaults request breaks the contract")
		}
		d.calls, d.global = append(d.calls, in.Mode), in.Global
		if d.status != 0 {
			w.WriteHeader(d.status)
			w.Write([]byte(`{"error":{"code":"provider_unavailable","message":"x"}}`))
			return true
		}
		var refs, inputs []string
		for _, e := range in.Inputs {
			inputs = append(inputs, sentRefOf(e))
		}
		items := []map[string]any{}
		for _, e := range in.Entities {
			if _, ok := e["relations"]; ok {
				c.bad = append(c.bad, "entity sent with relations")
			}
			ref := sentRefOf(e)
			refs = append(refs, ref)
			if d.fill == nil {
				continue
			}
			if set := d.fill(in.Mode, e, in.Inputs); len(set) > 0 {
				items = append(items, map[string]any{"ref": ref, "set": set})
			}
		}
		d.sent, d.got = append(d.sent, refs), append(d.got, inputs)
		probs := d.problems
		if probs == nil {
			probs = []map[string]string{}
		}
		json.NewEncoder(w).Encode(map[string]any{"items": items, "problems": probs})
	default:
		w.WriteHeader(400)
	}
	return true
}

// testValidator stands in for an entity-validator.v1 provider.
type testValidator struct {
	needsCaller bool     // asks for the person who asked for a check
	callers     []string // the X-Kigumi-Identity of each call, kinds and validate
	kinds       []string
	starting    bool // core lists it as starting
	status      int  // answers validate with this status when set
	// check answers an entity's problems; calls are the modes it was asked in.
	check func(mode string, e map[string]any) []map[string]string
	calls []string
	sent  [][]string // the refs of each validate call
	// ancestors are what each validate call said its entities are inside.
	ancestors []map[string][]string
}

// setValidator adds or replaces an entity-validator.v1 provider.
func (c *testCore) setValidator(name string, v *testValidator) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.validators == nil {
		c.validators = map[string]*testValidator{}
	}
	if _, ok := c.validators[name]; !ok {
		c.validatorNames = append(c.validatorNames, name)
	}
	c.validators[name] = v
}

func (c *testCore) handleValidator(w http.ResponseWriter, r *http.Request) bool {
	if r.URL.Path == "/_kigumi/providers/entity-validator.v1" {
		items := []map[string]string{}
		for _, n := range c.validatorNames {
			status := "ready"
			if c.validators[n].starting {
				status = "starting"
			}
			items = append(items, map[string]string{"name": n, "status": status})
		}
		json.NewEncoder(w).Encode(map[string]any{"items": items})
		return true
	}
	rest, ok := strings.CutPrefix(r.URL.Path, "/_kigumi/cap/entity-validator.v1@")
	if !ok {
		return false
	}
	name, op, _ := strings.Cut(rest, "/")
	v := c.validators[name]
	switch {
	case v == nil:
		w.WriteHeader(404)
		w.Write([]byte(`{"error":{"code":"capability_not_found","message":"x"}}`))
	case v.starting: // as core answers for a provider not up yet
		w.WriteHeader(503)
		w.Write([]byte(`{"error":{"code":"provider_unavailable","message":"x"}}`))
	case op == "kinds" && r.Method == "GET":
		v.callers = append(v.callers, r.Header.Get("X-Kigumi-Identity"))
		json.NewEncoder(w).Encode(map[string]any{"items": v.kinds, "needsCaller": v.needsCaller})
	case op == "validate" && r.Method == "POST":
		var in struct {
			Mode      string              `json:"mode"`
			Entities  []map[string]any    `json:"entities"`
			Ancestors map[string][]string `json:"ancestors"`
		}
		json.NewDecoder(r.Body).Decode(&in)
		v.calls = append(v.calls, in.Mode)
		v.callers = append(v.callers, r.Header.Get("X-Kigumi-Identity"))
		v.ancestors = append(v.ancestors, in.Ancestors)
		if v.status != 0 {
			w.WriteHeader(v.status)
			w.Write([]byte(`{"error":{"code":"provider_unavailable","message":"x"}}`))
			return true
		}
		var refs []string
		items := []map[string]any{}
		for _, e := range in.Entities {
			m, _ := e["metadata"].(map[string]any)
			ref := strings.ToLower(fmt.Sprint(e["kind"])) + ":" + fmt.Sprint(m["namespace"]) + "/" + fmt.Sprint(m["name"])
			if av := fmt.Sprint(e["apiVersion"]); strings.Contains(av, ".") {
				group, _, _ := strings.Cut(av, "/")
				ref = strings.ToLower(fmt.Sprint(e["kind"])) + "." + group + ":" + fmt.Sprint(m["namespace"]) + "/" + fmt.Sprint(m["name"])
			}
			refs = append(refs, ref)
			if ps := v.check(in.Mode, e); len(ps) > 0 {
				items = append(items, map[string]any{"ref": ref, "problems": ps})
			}
		}
		v.sent = append(v.sent, refs)
		json.NewEncoder(w).Encode(map[string]any{"items": items})
	default:
		w.WriteHeader(400)
	}
	return true
}

var (
	testCoresMu sync.Mutex
	testCores   = map[*server]*testCore{}
)

func newTestCore(t *testing.T) *testCore {
	t.Helper()
	c := &testCore{roots: map[string]string{}, fail: map[string]int{}, calls: map[string]int{}, full: map[string]int{}}
	c.srv = httptest.NewServer(http.HandlerFunc(c.handle))
	t.Cleanup(c.srv.Close)
	return c
}

// coreOf returns the test core that s reads its sources from.
func coreOf(s *server) *testCore {
	testCoresMu.Lock()
	defer testCoresMu.Unlock()
	return testCores[s]
}

// setSources replaces the provider list: name, dir, name, dir, ...
func (c *testCore) setSources(pairs ...string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.names = nil
	c.roots = map[string]string{}
	for i := 0; i+1 < len(pairs); i += 2 {
		c.names = append(c.names, pairs[i])
		c.roots[pairs[i]] = pairs[i+1]
	}
}

func (c *testCore) setFail(name string, status int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.fail[name] = status
}

func (c *testCore) counts(name string) (calls, full int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls[name], c.full[name]
}

func (c *testCore) handle(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	validate := strings.HasPrefix(r.URL.Path, "/_kigumi/cap/entity-validator.v1@") && strings.HasSuffix(r.URL.Path, "/validate") ||
		strings.HasPrefix(r.URL.Path, "/_kigumi/cap/entity-defaults.v1@") && strings.HasSuffix(r.URL.Path, "/defaults")
	if r.Header.Get("Authorization") != "Bearer "+testToken || r.Header.Get("X-Kigumi-Identity") != "" || (r.Method != "GET" && !validate) {
		c.bad = append(c.bad, r.Method+" "+r.URL.Path)
	}
	if c.handleValidator(w, r) || c.handleDefaulter(w, r) {
		c.mu.Unlock()
		return
	}
	if r.URL.Path == "/_kigumi/providers/catalog-source.v1" {
		defer c.mu.Unlock()
		if c.listStatus != 0 {
			w.WriteHeader(c.listStatus)
			w.Write([]byte(`{"error":{"code":"starting","message":"x"}}`))
			return
		}
		items := []map[string]string{}
		for _, n := range c.names {
			items = append(items, map[string]string{"name": n, "status": "ready"})
		}
		json.NewEncoder(w).Encode(map[string]any{"items": items})
		return
	}
	rest, ok := strings.CutPrefix(r.URL.Path, "/_kigumi/cap/catalog-source.v1@")
	name, ok2 := strings.CutSuffix(rest, "/documents")
	root, known := c.roots[name]
	if !ok || !ok2 || !known {
		c.mu.Unlock()
		w.WriteHeader(404)
		w.Write([]byte(`{"error":{"code":"capability_not_found","message":"x"}}`))
		return
	}
	c.calls[name]++
	status, hold := c.fail[name], c.hold
	c.mu.Unlock()
	if hold != nil {
		<-hold
	}
	if status != 0 {
		w.WriteHeader(status)
		w.Write([]byte(`{"error":{"code":"provider_unavailable","message":"x"}}`))
		return
	}
	body := readSourceDir(root)
	sum := sha256.Sum256(body)
	etag := `"` + hex.EncodeToString(sum[:16]) + `"`
	w.Header().Set("ETag", etag)
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	c.mu.Lock()
	c.full[name]++
	c.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.Write(body)
}

// readSourceDir answers the documents operation for the .yaml and .yml files
// under root, sorted by path. A missing root has no documents. Files under
// edit/ have an edit URL, and files under badedit/ one the catalog refuses.
func readSourceDir(root string) []byte {
	type item struct {
		Location string `json:"location"`
		Line     int    `json:"line"`
		EditURL  string `json:"editUrl,omitempty"`
		Document any    `json:"document"`
	}
	type problem struct {
		Location string `json:"location"`
		Line     int    `json:"line"`
		Message  string `json:"message"`
	}
	out := struct {
		Items    []item    `json:"items"`
		Problems []problem `json:"problems"`
	}{Items: []item{}, Problems: []problem{}}
	var files []string
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && (strings.HasSuffix(p, ".yaml") || strings.HasSuffix(p, ".yml")) {
			rel, _ := filepath.Rel(root, p)
			files = append(files, filepath.ToSlash(rel))
		}
		return nil
	})
	sort.Strings(files)
	for _, rel := range files {
		data, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			continue // replaced while reading
		}
		dec := yaml.NewDecoder(bytes.NewReader(data))
		for {
			var n yaml.Node
			err := dec.Decode(&n)
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				out.Problems = append(out.Problems, problem{rel, 0, "invalid YAML: " + err.Error()})
				break
			}
			if len(n.Content) == 0 || n.Content[0].Tag == "!!null" {
				continue
			}
			catalogspec.KeepTimestamps(n.Content[0]) // as catalog-source.v1 says
			var v any
			n.Content[0].Decode(&v)
			it := item{Location: rel, Line: n.Content[0].Line, Document: sanitize(v)}
			switch {
			case strings.HasPrefix(rel, "edit/"):
				it.EditURL = "https://git.example.com/acme/catalog/edit/main/" + rel
			case strings.HasPrefix(rel, "badedit/"):
				it.EditURL = "javascript:alert(1)"
			}
			out.Items = append(out.Items, it)
		}
	}
	body, _ := json.Marshal(out)
	return body
}

// loadAll builds an index from the files under root, as the catalog would
// from one source reading them.
func loadAll(root string, _ []string, kinds *catalogspec.KindSet) *index {
	docs, probs, err := parseDocuments(testSource, readSourceDir(root))
	if err != nil {
		panic(err)
	}
	return buildFromSources("", []*sourceState{{name: testSource, docs: docs, problems: probs}}, kinds, nil)
}

func writeFile(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// configure makes root the only source and pushes a config (extra is more
// JSON fields, each starting with a comma), then waits for the first poll.
func configure(t *testing.T, s *server, root string, extra string) {
	t.Helper()
	coreOf(s).setSources(testSource, root)
	applyAndWait(t, s, "{"+strings.TrimPrefix(extra, ",")+"}")
}

// applyAndWait pushes cfg and waits until the poll it starts has published
// an index.
func applyAndWait(t *testing.T, s *server, cfg string) {
	t.Helper()
	before := s.index()
	if err := s.applyConfig([]byte(cfg)); err != nil {
		t.Fatalf("applyConfig: %v", err)
	}
	eventually(t, "first poll", func() bool { return s.index() != before })
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	// Only so that a test ends: on a busy machine, big catalogs load slowly.
	deadline := time.Now().Add(30 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// sanitize turns YAML-decoded values into JSON-encodable ones, as a source
// does: maps with keys other than strings get string keys.
func sanitize(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			x[k] = sanitize(val)
		}
		return x
	case map[any]any:
		m := make(map[string]any, len(x))
		for k, val := range x {
			m[fmt.Sprint(k)] = sanitize(val)
		}
		return m
	case []any:
		for i, val := range x {
			x[i] = sanitize(val)
		}
		return x
	}
	return v
}
