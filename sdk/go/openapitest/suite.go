package openapitest

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	pathpkg "path"
	"sort"
	"strings"
	"sync"
	"testing"

	"kigumi.sadman.xyz/kigumi/spec"
)

// Suite checks every response a package's tests record against the documents
// it was given, and reports at the end of the run:
//
//   - a response to a documented operation that the document does not allow;
//   - a response under a document's prefix that no operation documents
//     (other than 404 and 405), that is an endpoint served but undocumented;
//   - a documented operation no test called.
//
// Use it from TestMain:
//
//	var apiSpec = openapitest.NewSuite().Contract("permission.v1").API("/permissions", openapiDoc)
//
//	func TestMain(m *testing.M) { os.Exit(apiSpec.Main(m)) }
//
// and call Record from the test helper that sends requests.
type Suite struct {
	mu    sync.Mutex
	docs  []suiteDoc
	errs  map[string]bool
	token string
}

type suiteDoc struct {
	name  string
	mount string // for an API document: the plugin's default mount
	under string // for a contract: requests under this path belong to it
	doc   *Doc
	skip  map[string]bool
}

// NewSuite returns an empty suite.
func NewSuite() *Suite { return &Suite{errs: map[string]bool{}} }

// Token makes Record skip requests without this plugin token: the plugin
// rejects those with 401 before any contract or API applies.
func (s *Suite) Token(token string) *Suite {
	s.token = token
	return s
}

// Contract adds the contract of a capability the plugin provides. Its paths
// are absolute (/_kigumi/cap/<capability>/...).
func (s *Suite) Contract(capability string) *Suite {
	b, err := spec.FS.ReadFile("capabilities/" + capability + "/openapi.yml")
	if err != nil {
		panic(fmt.Sprintf("contract %s: %v", capability, err))
	}
	s.docs = append(s.docs, suiteDoc{
		name:  capability,
		under: "/_kigumi/cap/" + capability + "/",
		doc:   MustParse(b),
	})
	return s
}

// API adds the plugin's own API document, whose paths are relative to
// /api<mount>. mount is the default; a request's X-Forwarded-Prefix overrides
// it, as it does for the plugin. skip lists relative paths served but
// deliberately left out, such as the document itself.
func (s *Suite) API(mount string, document []byte, skip ...string) *Suite {
	sk := map[string]bool{}
	for _, p := range skip {
		sk[p] = true
	}
	s.docs = append(s.docs, suiteDoc{
		name:  "API " + mount,
		mount: mount,
		doc:   MustParse(document),
		skip:  sk,
	})
	return s
}

// Record checks the response to req.
func (s *Suite) Record(req *http.Request, rec *httptest.ResponseRecorder) {
	if s.token != "" && req.Header.Get("Authorization") != "Bearer "+s.token {
		return
	}
	method, path := req.Method, req.URL.Path
	if pathpkg.Clean(path) != path && pathpkg.Clean(path)+"/" != path {
		return // a traversal probe: net/http redirects it before the plugin sees it
	}
	for i := range s.docs {
		d := &s.docs[i]
		prefix, under := "", d.under
		if d.mount != "" {
			mount := d.mount
			if p := req.Header.Get("X-Forwarded-Prefix"); p != "" {
				mount = p
			}
			prefix = "/api" + mount
			under = prefix + "/"
		}
		if !strings.HasPrefix(path, under) {
			continue
		}
		rel := strings.TrimPrefix(path, prefix)
		if d.skip[rel] {
			return
		}
		if op, ok := d.doc.Find(method, rel); ok {
			d.doc.mu.Lock()
			if d.doc.hit == nil {
				d.doc.hit = map[string]bool{}
			}
			d.doc.hit[op.Method+" "+op.Path] = true
			d.doc.mu.Unlock()
			if err := d.doc.CheckResponse(method, rel, rec.Code, rec.Header().Get("Content-Type"), rec.Body.Bytes()); err != nil {
				s.fail(d.name + ": " + err.Error())
			}
		} else if rec.Code != http.StatusNotFound && rec.Code != http.StatusMethodNotAllowed {
			s.fail(fmt.Sprintf("%s: %s %s answered %d but is not documented", d.name, method, rel, rec.Code))
		}
		return
	}
}

func (s *Suite) fail(msg string) {
	s.mu.Lock()
	s.errs[msg] = true
	s.mu.Unlock()
}

// Main runs the tests, then reports what the documents do not allow. The
// "no test called it" check needs the whole package, so it is skipped when
// tests are selected with -run or -skip.
func (s *Suite) Main(m *testing.M) int {
	code := m.Run()
	if code != 0 {
		return code
	}
	var bad []string
	for e := range s.errs {
		bad = append(bad, e)
	}
	if runAll() {
		for _, d := range s.docs {
			for _, op := range d.doc.Untested() {
				bad = append(bad, d.name+": "+op+": documented but no test calls it")
			}
		}
	}
	if len(bad) == 0 {
		return 0
	}
	sort.Strings(bad)
	fmt.Fprintln(os.Stderr, "responses that do not match their OpenAPI documents:")
	for _, e := range bad {
		fmt.Fprintln(os.Stderr, "  "+e)
	}
	return 1
}

func runAll() bool {
	for _, a := range os.Args[1:] {
		if strings.HasPrefix(a, "-test.run") || strings.HasPrefix(a, "-test.skip") {
			return false
		}
	}
	return true
}
