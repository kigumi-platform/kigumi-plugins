package picker

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"kigumi.sadman.xyz/kigumi/spec"
)

// contract reads picker.v1's document from kigumi's spec module, the source
// of the contract.
func contract(t *testing.T) map[string]any {
	t.Helper()
	b, err := spec.FS.ReadFile("capabilities/picker.v1/openapi.yml")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

// at walks a document by keys.
func at(t *testing.T, node any, keys ...string) map[string]any {
	t.Helper()
	for _, k := range keys {
		m, ok := node.(map[string]any)
		if !ok || m[k] == nil {
			t.Fatalf("the contract has no %s", strings.Join(keys, "."))
		}
		node = m[k]
	}
	m, ok := node.(map[string]any)
	if !ok {
		t.Fatalf("%s is not an object", strings.Join(keys, "."))
	}
	return m
}

func required(m map[string]any) []string {
	var out []string
	for _, r := range m["required"].([]any) {
		out = append(out, r.(string))
	}
	return out
}

// fieldsOf lists the JSON names of a struct's fields, and those of them
// that are always written.
func fieldsOf(v any) (names, always []string) {
	typ := reflect.TypeOf(v)
	for f := range typ.Fields() {
		tag := f.Tag.Get("json")
		if tag == "" || tag == "-" {
			continue
		}
		name, opts, _ := strings.Cut(tag, ",")
		names = append(names, name)
		if opts != "omitempty" {
			always = append(always, name)
		}
	}
	slices.Sort(names)
	slices.Sort(always)
	return
}

// Each type has the properties of its schema in the contract, no others, and
// writes the ones the schema requires whatever their value.
func TestTypesAreTheContractsSchemas(t *testing.T) {
	doc := contract(t)
	suggestion := at(t, doc, "components", "schemas", "Suggestion")
	for _, c := range []struct {
		name   string
		v      any
		schema map[string]any
	}{
		{"Suggestion", Suggestion{}, suggestion},
		{"Badge", Badge{}, at(t, suggestion, "properties", "badges", "items")},
		{"Detail", Detail{}, at(t, suggestion, "properties", "detail", "items")},
		{"Picker", Picker{}, at(t, doc, "components", "schemas", "Picker")},
		{"Param", Param{}, at(t, doc, "components", "schemas", "Picker", "properties", "params", "items")},
		{"SuggestPage", SuggestPage{}, at(t, doc, "paths", "/_kigumi/cap/picker.v1/pickers/{id}", "get", "responses", "200", "content", "application/json", "schema")},
		{"LookupPage", LookupPage{}, at(t, doc, "paths", "/_kigumi/cap/picker.v1/pickers/{id}/values", "get", "responses", "200", "content", "application/json", "schema")},
	} {
		var want []string
		for name := range at(t, c.schema, "properties") {
			want = append(want, name)
		}
		slices.Sort(want)
		names, always := fieldsOf(c.v)
		if !slices.Equal(names, want) {
			t.Errorf("%s has fields %v, the contract's schema has %v", c.name, names, want)
		}
		req := required(c.schema)
		slices.Sort(req)
		if !slices.Equal(always, req) {
			t.Errorf("%s always writes %v, the contract requires %v", c.name, always, req)
		}
	}

	// A missing value is the Missing schema: its value, and missing.
	missing := at(t, doc, "components", "schemas", "Missing")
	var got map[string]any
	if err := json.Unmarshal(mustJSON(t, Missing("x/y")), &got); err != nil {
		t.Fatal(err)
	}
	for name := range at(t, missing, "properties") {
		if _, ok := got[name]; !ok {
			t.Errorf("a missing item has no %s, which the contract's Missing schema has", name)
		}
	}
	if len(got) != len(at(t, missing, "properties")) || got["missing"] != true || got["value"] != "x/y" {
		t.Errorf("a missing item is %v", got)
	}

	// An error body has the schema's code and message.
	body := at(t, doc, "components", "schemas", "Error", "properties", "error")
	rec := httptest.NewRecorder()
	WriteError(rec, http.StatusBadRequest, "bad_param", "no")
	var e struct{ Error map[string]string }
	if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil || len(e.Error) != len(at(t, body, "properties")) {
		t.Fatalf("%v %s", err, rec.Body)
	}
	for name := range at(t, body, "properties") {
		if e.Error[name] == "" {
			t.Errorf("an error body has no %s", name)
		}
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The limits are the contract's.
func TestLimitsAreTheContracts(t *testing.T) {
	doc := contract(t)
	num := func(m map[string]any, k string) int {
		switch v := m[k].(type) {
		case int:
			return v
		case float64:
			return int(v)
		}
		t.Fatalf("no number %s in %v", k, m)
		return 0
	}
	suggest := at(t, doc, "paths", "/_kigumi/cap/picker.v1/pickers/{id}", "get")
	params := map[string]map[string]any{}
	for _, p := range suggest["parameters"].([]any) {
		p := p.(map[string]any)
		params[p["name"].(string)] = at(t, p, "schema")
	}
	for _, c := range []struct {
		what      string
		got, want int
	}{
		{"default limit", DefaultLimit, num(params["limit"], "default")},
		{"max limit", MaxLimit, num(params["limit"], "maximum")},
		{"max q", MaxQuery, num(params["q"], "maxLength")},
		{"max cursor", MaxCursor, num(params["cursor"], "maxLength")},
		{"max next cursor", MaxCursor, num(at(t, suggest, "responses", "200", "content", "application/json", "schema", "properties", "nextCursor"), "maxLength")},
		{"max suggestions", MaxLimit, num(at(t, suggest, "responses", "200", "content", "application/json", "schema", "properties", "items"), "maxItems")},
	} {
		if c.got != c.want {
			t.Errorf("%s is %d, the contract's is %d", c.what, c.got, c.want)
		}
	}
	lookup := at(t, doc, "paths", "/_kigumi/cap/picker.v1/pickers/{id}/values", "get")
	value := at(t, lookup["parameters"].([]any)[0], "schema")
	for _, c := range []struct {
		what      string
		got, want int
	}{
		{"max values", MaxValues, num(value, "maxItems")},
		{"min values", 1, num(value, "minItems")},
		{"max value", MaxValue, num(at(t, value, "items"), "maxLength")},
		{"min value", 1, num(at(t, value, "items"), "minLength")},
		{"max value of a suggestion", MaxValue, num(at(t, doc, "components", "schemas", "Suggestion", "properties", "value"), "maxLength")},
	} {
		if c.got != c.want {
			t.Errorf("%s is %d, the contract's is %d", c.what, c.got, c.want)
		}
	}
}

func request(target string) *http.Request { return httptest.NewRequest("GET", target, nil) }

func TestParseSuggest(t *testing.T) {
	req, err := ParseSuggest(request("/x?q=eu&cursor=c1&limit=7&cloud=aws,gcp&cloud=x"))
	if err != nil || req.Q != "eu" || req.Cursor != "c1" || req.Limit != 7 {
		t.Fatalf("%+v %v", req, err)
	}
	if !reflect.DeepEqual(req.Params, url.Values{"cloud": {"aws,gcp", "x"}}) {
		t.Errorf("params %v", req.Params)
	}
	req, err = ParseSuggest(request("/x"))
	if err != nil || req.Limit != DefaultLimit || req.Q != "" || len(req.Params) != 0 {
		t.Errorf("%+v %v", req, err)
	}
	for _, target := range []string{
		"/x?limit=0", "/x?limit=51", "/x?limit=many", "/x?limit=1.5",
		"/x?q=" + strings.Repeat("a", MaxQuery+1),
		"/x?cursor=" + strings.Repeat("a", MaxCursor+1),
	} {
		_, err := ParseSuggest(request(target))
		var e *Error
		if !asError(err, &e) || e.Status != http.StatusBadRequest || e.Code != "bad_param" || e.Message == "" {
			t.Errorf("%.40s: %v", target, err)
		}
	}
	for _, target := range []string{"/x?limit=50", "/x?limit=1", "/x?q=" + strings.Repeat("a", MaxQuery), "/x?cursor=" + strings.Repeat("a", MaxCursor)} {
		if _, err := ParseSuggest(request(target)); err != nil {
			t.Errorf("%.40s: %v", target, err)
		}
	}
}

func asError(err error, e **Error) bool {
	x, ok := err.(*Error)
	*e = x
	return ok
}

func TestParseLookup(t *testing.T) {
	req, err := ParseLookup(request("/x?value=a&value=b/c&workflow=w"))
	if err != nil || !slices.Equal(req.Values, []string{"a", "b/c"}) || !reflect.DeepEqual(req.Params, url.Values{"workflow": {"w"}}) {
		t.Fatalf("%+v %v", req, err)
	}
	many := strings.Repeat("&value=v", MaxValues)
	if _, err := ParseLookup(request("/x?" + many[1:])); err != nil {
		t.Errorf("%d values: %v", MaxValues, err)
	}
	for _, target := range []string{
		"/x", "/x?q=a", "/x?value=", "/x?value=a&value=",
		"/x?value=" + strings.Repeat("a", MaxValue+1),
		"/x?" + many[1:] + "&value=v",
	} {
		_, err := ParseLookup(request(target))
		var e *Error
		if !asError(err, &e) || e.Status != http.StatusBadRequest || e.Code != "bad_param" {
			t.Errorf("%.40s: %v", target, err)
		}
	}
	if _, err := ParseLookup(request("/x?value=" + strings.Repeat("a", MaxValue))); err != nil {
		t.Error(err)
	}
}

func TestIdentity(t *testing.T) {
	rec := httptest.NewRecorder()
	if id, ok := RequireIdentity(rec, request("/x")); ok || id != "" || rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), `"unauthenticated"`) {
		t.Errorf("without: %q %v %d %s", id, ok, rec.Code, rec.Body)
	}
	r := request("/x")
	r.Header.Set("X-Kigumi-Identity", "tok")
	rec = httptest.NewRecorder()
	if id, ok := RequireIdentity(rec, r); !ok || id != "tok" || Identity(r) != "tok" {
		t.Errorf("with: %q %v", id, ok)
	}
}

// An answer with nothing in it has empty lists, never null, which the
// contract does not allow.
func TestEmptyAnswersAreLists(t *testing.T) {
	for _, c := range []struct {
		v    any
		want string
	}{
		{SuggestPage{}, `{"items":[]}`},
		{Listing{Items: []Picker{{ID: "a", Label: "A"}}}, `{"items":[{"id":"a","label":"A","params":[]}]}`},
		{Found(Suggestion{Value: "v", Label: "V", Problems: 2}), `{"value":"v","label":"V","problems":2}`},
	} {
		if got := string(mustJSON(t, c.v)); got != c.want {
			t.Errorf("got %s, want %s", got, c.want)
		}
	}
}

// Reject answers an *Error as it says, and anything else as an internal
// error that names nothing.
func TestReject(t *testing.T) {
	rec := httptest.NewRecorder()
	Reject(rec, badParam("limit is %d", 0))
	if rec.Code != http.StatusBadRequest || rec.Body.String() != `{"error":{"code":"bad_param","message":"limit is 0"}}`+"\n" {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	rec = httptest.NewRecorder()
	Reject(rec, http.ErrAbortHandler)
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "abort") {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}

// A parameter's name is what the contract allows, so that a page can give
// it as an attribute.
func TestParamNameIsTheContracts(t *testing.T) {
	name := at(t, contract(t), "components", "schemas", "Picker", "properties", "params", "items", "properties", "name")
	if name["pattern"] != paramName.String() {
		t.Errorf("pattern %v, the contract's %v", paramName, name["pattern"])
	}
	for name, want := range map[string]bool{"kind": true, "group-depth": true, "groupDepth": false, "1kind": false, "": false} {
		if ValidParamName(name) != want {
			t.Errorf("ValidParamName(%q) = %v", name, !want)
		}
	}
}

// Reasons gives each suggestion its Disabled text, one for every suggestion
// when the check could not be answered, and the texts fit the contract's
// limit for disabled.
func TestReasons(t *testing.T) {
	if got := Reasons(3, []bool{true, false, true}, nil); !reflect.DeepEqual(got, []string{"", NotPermitted, ""}) {
		t.Errorf("answered: %q", got)
	}
	for name, c := range map[string]struct {
		allow []bool
		err   error
	}{"error": {nil, errUnavailable}, "error with answers": {[]bool{true, true}, errUnavailable}, "short answer": {[]bool{true}, nil}} {
		if got := Reasons(2, c.allow, c.err); !reflect.DeepEqual(got, []string{PermissionsUnavailable, PermissionsUnavailable}) {
			t.Errorf("%s: %q", name, got)
		}
	}
	if got := Reasons(0, nil, nil); len(got) != 0 {
		t.Errorf("none: %q", got)
	}
	max := at(t, contract(t), "components", "schemas", "Suggestion", "properties", "disabled")["maxLength"]
	for _, text := range []string{NotPermitted, PermissionsUnavailable} {
		if max != nil && len(text) > max.(int) {
			t.Errorf("%q is longer than the contract's %v", text, max)
		}
	}
}

var errUnavailable = errors.New("unavailable")
