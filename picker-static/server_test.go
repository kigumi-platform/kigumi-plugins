package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/identity"
)

const testToken = "tok"

// testConfig has regions for everyone, narrowed by cloud, one of them only
// for platform, and sizes only for platform.
const testConfig = `{"pickers": {
 "regions": {"label": "Cloud region", "params": [{"name": "cloud", "description": "aws or gcp"}], "items": [
  {"value": "eu-west-1", "label": "Europe (Ireland)", "group": "AWS", "tags": {"cloud": "aws"}},
  {"value": "us-east-1", "label": "US East (N. Virginia)", "group": "AWS", "tags": {"cloud": ["aws"]}},
  {"value": "europe-west1", "label": "Belgium", "group": "GCP", "tags": {"cloud": "gcp"}},
  {"value": "cn-north-1", "label": "China (Beijing)", "tags": {"cloud": "aws"}, "groups": ["platform"]},
  {"value": "ap-south-2", "label": "Asia Pacific (Hyderabad)", "tags": {"cloud": "aws"}, "disabled": "Full until March"}]},
 "sizes": {"label": "Machine size", "groups": ["group:default/platform"], "items": [{"value": "small"}, {"value": "large"}]}}}`

// users are the identities the stub verifier knows, by token.
var users = map[string]identity.Identity{
	"alice":  {Sub: "user:default/alice", Groups: []string{"group:default/platform"}},
	"bob":    {Sub: "user:default/bob", Groups: []string{"group:default/dev"}},
	"plugin": {Sub: "plugin:default/workflows"},
}

func newTestServer(t *testing.T, config string) *server {
	t.Helper()
	s := newServer(defaultPluginName, testToken, "http://core.invalid")
	s.verify = func(r *http.Request, tok string) (identity.Identity, error) {
		if tok == "down" {
			return identity.Identity{}, identity.ErrUnavailable
		}
		if id, ok := users[tok]; ok {
			return id, nil
		}
		return identity.Identity{}, errors.New("bad token")
	}
	if config != "" {
		if rec := call(s, "PUT", "/_kigumi/config", config, ""); rec.Code != 204 {
			t.Fatalf("config: %d %s", rec.Code, rec.Body)
		}
	}
	return s
}

// call sends a request as the user whose token as is ("" for none).
func call(s *server, method, path, body, as string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testToken)
	if as != "" {
		req.Header.Set(identity.Header, as)
	}
	rec := httptest.NewRecorder()
	contracts.Handler(s).ServeHTTP(rec, req)
	return rec
}

func TestTokenRequired(t *testing.T) {
	s := newTestServer(t, testConfig)
	for _, tok := range []string{"", "Bearer wrong"} {
		req := httptest.NewRequest("GET", "/_kigumi/cap/picker.v1/pickers", nil)
		if tok != "" {
			req.Header.Set("Authorization", tok)
		}
		rec := httptest.NewRecorder()
		contracts.Handler(s).ServeHTTP(rec, req)
		if rec.Code != 401 {
			t.Errorf("token %q: %d", tok, rec.Code)
		}
	}
}

func TestConfigHealth(t *testing.T) {
	s := newTestServer(t, "")
	if rec := call(s, "GET", "/_kigumi/health", "", ""); rec.Code != 503 {
		t.Errorf("health before config: %d", rec.Code)
	}
	if rec := call(s, "GET", "/_kigumi/cap/picker.v1/pickers", "", "alice"); rec.Code != 503 {
		t.Errorf("listing before config: %d %s", rec.Code, rec.Body)
	}
	bad := map[string]string{
		`{}`: "at least one",
		`{"pickers": {"Bad": {"label": "x", "items": [{"value": "a"}]}}}`:                                            "not a picker id",
		`{"pickers": {"a": {"items": [{"value": "a"}]}}}`:                                                            "label is required",
		`{"pickers": {"a": {"label": "x", "items": []}}}`:                                                            "items: 1 to",
		`{"pickers": {"a": {"label": "x", "items": [{"value": "a,b"}]}}}`:                                            "has a comma",
		`{"pickers": {"a": {"label": "x", "items": [{"value": " a"}]}}}`:                                             "starts or ends with a space",
		`{"pickers": {"a": {"label": "x", "items": [{"value": "a"}, {"value": "a"}]}}}`:                              "twice",
		`{"pickers": {"a": {"label": "x", "items": [{"value": "a", "tags": {"cloud": "aws"}}]}}}`:                    "has no param cloud",
		`{"pickers": {"a": {"label": "x", "params": [{"name": "q"}], "items": [{"value": "a"}]}}}`:                   "picker.v1's own parameter",
		`{"pickers": {"a": {"label": "x", "params": [{"name": "Cloud"}], "items": [{"value": "a"}]}}}`:               "not a parameter name",
		`{"pickers": {"a": {"label": "x", "groups": ["no spaces"], "items": [{"value": "a"}]}}}`:                     "is not a group",
		`{"pickers": {"a": {"label": "x", "items": [{"value": "a", "tags": {}}]}, "b": {"label": "y"}}}`:             "items: 1 to",
		`{"pickers": {"a": {"label": "x", "items": [{"value": "a", "colour": "red"}]}}}`:                             "unknown field",
		`{"pickers": {"a": {"label": "x", "params": [{"name": "c"}], "items": [{"value": "a", "tags": {"c": 3}}]}}}`: "a string or a list",
		`[]`: "JSON object",
	}
	for cfg, want := range bad {
		if rec := call(s, "PUT", "/_kigumi/config", cfg, ""); rec.Code != 400 || !strings.Contains(rec.Body.String(), want) {
			t.Errorf("%s: %d %s, want %q", cfg, rec.Code, rec.Body, want)
		}
	}
	if rec := call(s, "PUT", "/_kigumi/config", testConfig, ""); rec.Code != 204 {
		t.Fatalf("config: %d %s", rec.Code, rec.Body)
	}
	if rec := call(s, "GET", "/_kigumi/health", "", ""); rec.Code != 200 {
		t.Errorf("health: %d", rec.Code)
	}
	// A bad config later leaves the pickers as they were.
	call(s, "PUT", "/_kigumi/config", `{}`, "")
	if rec := call(s, "GET", "/_kigumi/cap/picker.v1/pickers/regions/values?value=eu-west-1", "", "bob"); !strings.Contains(rec.Body.String(), "Ireland") {
		t.Errorf("after a bad config: %d %s", rec.Code, rec.Body)
	}
}

func listing(t *testing.T, s *server, as string) []string {
	t.Helper()
	rec := call(s, "GET", "/_kigumi/cap/picker.v1/pickers", "", as)
	var l struct{ Items []struct{ ID string } }
	if err := json.Unmarshal(rec.Body.Bytes(), &l); err != nil || rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	var ids []string
	for _, it := range l.Items {
		ids = append(ids, it.ID)
	}
	return ids
}

// TestListing: people see the pickers they may use; core and a plugin see
// all, to check what kigumi.yml or a Workflow names.
func TestListing(t *testing.T) {
	s := newTestServer(t, testConfig)
	for as, want := range map[string]string{"alice": "regions sizes", "bob": "regions", "plugin": "regions sizes"} {
		if got := strings.Join(listing(t, s, as), " "); got != want {
			t.Errorf("%s: %s, want %s", as, got, want)
		}
	}
	// Core checks named pickers as itself, with no identity.
	if got := strings.Join(listing(t, s, ""), " "); got != "regions sizes" {
		t.Errorf("core: %s", got)
	}
	for as, code := range map[string]int{"nobody": 401, "down": 503} {
		if rec := call(s, "GET", "/_kigumi/cap/picker.v1/pickers", "", as); rec.Code != code {
			t.Errorf("%q: %d %s", as, rec.Code, rec.Body)
		}
	}
}

func values(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var page struct {
		Items []struct {
			Value, Disabled string
			Missing         bool
		}
		NextCursor string
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	var out []string
	for _, it := range page.Items {
		v := it.Value
		if it.Missing {
			v += "?"
		}
		if it.Disabled != "" {
			v += "!"
		}
		out = append(out, v)
	}
	if page.NextCursor != "" {
		out = append(out, "+"+page.NextCursor)
	}
	return strings.Join(out, " ")
}

func TestSuggest(t *testing.T) {
	s := newTestServer(t, testConfig)
	const base = "/_kigumi/cap/picker.v1/pickers/"
	for c, want := range map[[2]string]string{
		{"bob", "regions"}:                       "eu-west-1 us-east-1 europe-west1 ap-south-2!",
		{"alice", "regions"}:                     "eu-west-1 us-east-1 europe-west1 cn-north-1 ap-south-2!",
		{"bob", "regions?cloud=gcp"}:             "europe-west1",
		{"bob", "regions?cloud=gcp,aws&limit=2"}: "eu-west-1 us-east-1 +2",
		{"bob", "regions?limit=2&cursor=2"}:      "europe-west1 ap-south-2! ",
		{"bob", "regions?q=eu"}:                  "eu-west-1 europe-west1",
		{"bob", "regions?q=belg"}:                "europe-west1",
		{"bob", "regions?q=gcp"}:                 "europe-west1",
		{"bob", "regions?values=OTHER%3Dx"}:      "eu-west-1 us-east-1 europe-west1 ap-south-2!",
		{"alice", "sizes"}:                       "small large",
	} {
		if got := values(t, call(s, "GET", base+c[1], "", c[0])); got != strings.TrimSpace(want) {
			t.Errorf("%v: %q, want %q", c, got, want)
		}
	}
	for c, code := range map[[2]string]int{
		{"bob", "sizes"}:              404,
		{"plugin", "regions"}:         404,
		{"alice", "nope"}:             404,
		{"alice", "regions?tier=x"}:   400,
		{"alice", "regions?cursor=x"}: 400,
		{"", "regions"}:               401,
	} {
		if rec := call(s, "GET", base+c[1], "", c[0]); rec.Code != code {
			t.Errorf("%v: %d %s", c, rec.Code, rec.Body)
		}
	}
}

func TestLookup(t *testing.T) {
	s := newTestServer(t, testConfig)
	const base = "/_kigumi/cap/picker.v1/pickers/regions/values?"
	for c, want := range map[[2]string]string{
		{"bob", "value=eu-west-1&value=mars-1"}:           "eu-west-1 mars-1?",
		{"bob", "value=cn-north-1"}:                       "cn-north-1?",
		{"alice", "value=cn-north-1"}:                     "cn-north-1",
		{"bob", "value=ap-south-2"}:                       "ap-south-2!",
		{"bob", "cloud=gcp&value=eu-west-1"}:              "eu-west-1!",
		{"bob", "cloud=aws&value=eu-west-1&values=A%3Db"}: "eu-west-1",
	} {
		if got := values(t, call(s, "GET", base+c[1], "", c[0])); got != want {
			t.Errorf("%v: %q, want %q", c, got, want)
		}
	}
	for c, code := range map[[2]string]int{
		{"bob", "regions/values"}:                    400,
		{"bob", "regions/values?value=a&tier=x"}:     400,
		{"bob", "sizes/values?value=small"}:          404,
		{"plugin", "regions/values?value=eu-west-1"}: 404,
	} {
		if rec := call(s, "GET", "/_kigumi/cap/picker.v1/pickers/"+c[1], "", c[0]); rec.Code != code {
			t.Errorf("%v: %d %s", c, rec.Code, rec.Body)
		}
	}
}

func TestManifest(t *testing.T) {
	s := newTestServer(t, "")
	var m struct {
		Name     string
		Provides []string
	}
	if err := json.Unmarshal(call(s, "GET", "/_kigumi/manifest", "", "").Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	if m.Name != "picker-static" || len(m.Provides) != 1 || m.Provides[0] != "picker.v1" {
		t.Errorf("manifest = %+v", m)
	}
}
