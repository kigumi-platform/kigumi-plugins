package findings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/internal/subjects"
	"kigumi.sadman.xyz/kigumi/spec"
	"kigumi.sadman.xyz/kigumi/spec/openapitest"
)

const token = "findings-token-0123456789"

// contract checks every answer the tests get.
var contract = func() *openapitest.Doc {
	b, err := spec.FS.ReadFile("capabilities/" + Capability + "/openapi.yml")
	if err != nil {
		panic(err)
	}
	return openapitest.MustParse(b)
}()

func image(n int) string { return fmt.Sprintf("ghcr.io/acme/app@sha256:%064x", n) }

// rig is a Source behind a fake core: plugin holds the images' permission,
// alice the entities', and nobody reads component:default/secret.
func rig(t *testing.T, s *Source) func(who, body string) *httptest.ResponseRecorder {
	core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		who := r.Header.Get("X-Kigumi-Identity")
		if !strings.HasSuffix(r.URL.Path, "/authorize") {
			if strings.HasSuffix(r.URL.Path, "/secret") {
				subjects.WriteError(w, http.StatusNotFound, "not_found", "no such entity")
				return
			}
			subjects.WriteJSON(w, http.StatusOK, map[string]any{"apiVersion": "kigumi/v1", "kind": "Component", "metadata": map[string]any{"name": "app", "namespace": "default"}, "spec": map[string]any{}})
			return
		}
		var in struct{ Checks []authz.Check }
		json.NewDecoder(r.Body).Decode(&in)
		var res []map[string]bool
		for _, c := range in.Checks {
			res = append(res, map[string]bool{"allow": who == "plugin" && c.Permission == "security-source.image.read" && c.Resource == nil ||
				who == "alice" && c.Permission == "security-source.finding.read" && c.Resource != nil})
		}
		subjects.WriteJSON(w, http.StatusOK, map[string]any{"results": res})
	}))
	t.Cleanup(core.Close)
	s.Authz = &authz.Client{Core: core.URL, Token: token, Required: true}
	s.Catalog = &catalog.Client{Core: core.URL, Token: token, HTTP: core.Client()}
	mux := http.NewServeMux()
	s.Routes(mux)
	return func(who, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/_kigumi/cap/"+Capability+"/findings/query", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+token)
		if who != "" {
			r.Header.Set("X-Kigumi-Identity", who)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, r)
		if err := contract.CheckResponse(r.Method, r.URL.Path, rec.Code, rec.Header().Get("Content-Type"), rec.Body.Bytes()); err != nil {
			t.Error(err)
		}
		return rec
	}
}

func ask(images ...string) string {
	b, _ := json.Marshal(map[string]any{"images": images})
	return string(b)
}

func scan(id string) Scan {
	return Scan{ID: id, Tool: "trivy", Kinds: []Kind{Vulnerability}, ObservedAt: time.Now()}
}

func TestQuery(t *testing.T) {
	do := rig(t, &Source{
		Images: func(_ context.Context, images []string) (*Answer, error) {
			return &Answer{Items: []Item{
				{Image: images[0], Scans: []Scan{scan("a"), scan("a"), {ID: "b", Tool: "x", Kinds: []Kind{"odd"}, ObservedAt: time.Now()}}, Findings: []Finding{
					{Scan: "a", Kind: Vulnerability, ID: "CVE-2024-0002", Severity: Low},
					{Scan: "a", Kind: Vulnerability, ID: "CVE-2024-0001", Severity: Critical, Title: "a\nb", URL: "javascript:alert(1)", Aliases: []string{"CVE-2024-0001", "GHSA-1", "GHSA-1"},
						Package:  &Package{Name: "a", Purl: "a", FixedIn: []string{"2", "2", ""}},
						Scores:   []Score{{Method: "EPSS", Score: 1}, {Method: "CVSSv31", Score: math.NaN()}, {Method: "CVSSv31", Score: 9.8}},
						Decision: &Decision{State: "maybe"}, Location: &Location{Path: "../x"}},
					{Scan: "b", Kind: Vulnerability, ID: "CVE-2024-0003"},      // of a scan that doesn't count
					{Scan: "a", Kind: "odd", ID: "x"}, {Scan: "a", Kind: Code}, // no kind, no id
				}},
				{Image: images[1], Scans: []Scan{scan("a")}},                              // nothing found
				{Image: images[2], Findings: []Finding{{Scan: "a", Kind: Code, ID: "x"}}}, // no scan
				{Image: image(99), Scans: []Scan{scan("a")}},                              // not asked
			}, Failures: []Failure{{Image: images[0], Reason: Pending}, {Image: images[3], Reason: "odd", Message: strings.Repeat("é", 300)}}}, nil
		},
		Entities: func(_ context.Context, refs []string) (*Answer, error) {
			var a Answer
			for _, r := range refs {
				a.Items = append(a.Items, Item{Entity: r, Image: "x", Scans: []Scan{scan("a")}})
			}
			return &a, nil
		},
	})
	rec := do("plugin", ask(image(1), image(2), image(3), image(4)))
	var a Answer
	json.Unmarshal(rec.Body.Bytes(), &a)
	if rec.Code != 200 || len(a.Items) != 2 || len(a.Items[0].Scans) != 1 || len(a.Items[0].Findings) != 2 || len(a.Items[1].Scans) != 1 || a.Items[1].Findings == nil {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	f := a.Items[0].Findings[0]
	if f.Severity != Critical || f.Title != "a b" || f.URL != "" || strings.Join(f.Aliases, " ") != "GHSA-1" || len(f.Scores) != 1 || f.Decision != nil || f.Location != nil ||
		f.Package.Purl != "" || f.Package.Fix != FixAvailable || len(f.Package.FixedIn) != 1 || f.Key == "" {
		t.Errorf("%+v %+v", f, f.Package)
	}
	if len(a.Failures) != 2 || a.Failures[0].Reason != NotScanned || a.Failures[1].Reason != Unavailable || len(a.Failures[1].Message) > 300 {
		t.Errorf("failures %+v", a.Failures)
	}
	rec = do("alice", `{"entities": ["component:default/app", "component:default/secret"]}`)
	a = Answer{}
	json.Unmarshal(rec.Body.Bytes(), &a)
	if rec.Code != 200 || len(a.Items) != 1 || a.Items[0].Entity != "component:default/app" || a.Items[0].Image != "" {
		t.Errorf("entities: %d %s", rec.Code, rec.Body)
	}
}

func TestRefusals(t *testing.T) {
	s := &Source{Images: func(context.Context, []string) (*Answer, error) { return nil, errors.New("away at 10.0.0.1") }}
	do := rig(t, s)
	for name, c := range map[string]struct {
		who, body string
		code      int
	}{
		"no identity":                          {"", ask(image(1)), 401},
		"a person asking an image":             {"alice", ask(image(1)), 403},
		"a plugin asking an entity it may not": {"plugin", `{"entities": ["component:default/app"]}`, 403},
		"nothing":                              {"plugin", `{}`, 400},
		"a tag":                                {"plugin", ask("ghcr.io/acme/app:1"), 400},
		"away":                                 {"plugin", ask(image(1)), 503},
	} {
		rec := do(c.who, c.body)
		if rec.Code != c.code || strings.Contains(rec.Body.String(), "10.0.0.1") {
			t.Errorf("%s: %d %s, want %d", name, rec.Code, rec.Body, c.code)
		}
	}
}

// Too many findings leave the worst, and an item that doesn't fit is asked
// for alone.
func TestLimits(t *testing.T) {
	many := func(img string) Item {
		it := Item{Image: img, Scans: []Scan{scan("a")}}
		for i := range MaxFindings + 10 {
			f := Finding{Scan: "a", Kind: Code, ID: fmt.Sprint("r", i), Severity: Low, Description: strings.Repeat("x", 1200)}
			if i == MaxFindings+9 {
				f.Severity = Critical
			}
			it.Findings = append(it.Findings, f)
		}
		return it
	}
	do := rig(t, &Source{Images: func(_ context.Context, images []string) (*Answer, error) {
		return &Answer{Items: []Item{many(images[0]), many(images[1])}}, nil
	}})
	var a Answer
	json.Unmarshal(do("plugin", ask(image(1), image(2))).Body.Bytes(), &a)
	if len(a.Items) != 1 || !a.Items[0].Truncated || len(a.Items[0].Findings) != MaxFindings || a.Items[0].Findings[0].Severity != Critical {
		t.Errorf("%d items", len(a.Items))
	}
	if len(a.Failures) != 1 || a.Failures[0].Reason != AskAlone {
		t.Errorf("%+v", a.Failures)
	}
}

// An update that doesn't fix a problem keeps its key.
func TestKey(t *testing.T) {
	key := func(p Package) string {
		f := Finding{Scan: "a", Kind: Vulnerability, ID: "CVE-2024-0001", Package: &p}
		f.tidy()
		return f.Key
	}
	if key(Package{Name: "a", Version: "1", Purl: "pkg:npm/%40x/a@1?q=1"}) != key(Package{Name: "a", Version: "2", Purl: "pkg:npm/%40x/a@2"}) {
		t.Error("another version is another problem")
	}
	if key(Package{Name: "a"}) == key(Package{Name: "b"}) {
		t.Error("two packages have one problem")
	}
}

// The words here and in the contract are the same.
func TestWords(t *testing.T) {
	b, err := spec.FS.ReadFile("capabilities/" + Capability + "/openapi.yml")
	if err != nil {
		t.Fatal(err)
	}
	has := func(words ...string) {
		t.Helper()
		if !strings.Contains(string(b), "enum: ["+strings.Join(words, ", ")+"]") {
			t.Errorf("the contract has no list of %v", words)
		}
	}
	has("vulnerability", "code", "secret", "configuration")
	has("critical", "high", "medium", "low", "unknown")
	has(FixAvailable, FixNone, FixWont)
	has(Accepted, FalsePositive, NotAffected, Fixed)
	has("not_scanned", "pending", "not_found", "refused", "unreadable", "unavailable", "ask_alone")
	if len(Reasons) != 7 || len(Kinds) != 4 || len(Severities) != 5 {
		t.Error("a list here is longer or shorter")
	}
}

func TestPath(t *testing.T) {
	for in, want := range map[string]string{"/a//b/./c": "a/b/c", `a\b`: "a/b", "..": "", "a/../../b": "", ".": "", "/": "", "a/..": ""} {
		if got := Path(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}
