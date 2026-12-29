package facts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"kigumi.sadman.xyz/kigumi/spec"
	"kigumi.sadman.xyz/kigumi/spec/openapitest"
)

const contractFile = "capabilities/" + Capability + "/openapi.yml"

// contract checks every answer the tests get.
var contract = func() *openapitest.Doc {
	b, err := spec.FS.ReadFile(contractFile)
	if err != nil {
		panic(err)
	}
	return openapitest.MustParse(b)
}()

var at = time.Date(2026, 6, 1, 8, 0, 0, 0, time.UTC)

func fact(name string, t Type) Fact {
	return Fact{Name: name, Title: "T", Description: "D", Type: t, Kinds: []string{"component"}, MaxAge: time.Hour}
}

var offered = []Fact{fact("a.bool", Boolean), fact("a.num", Number), fact("a.text", String), fact("a.at", Time), fact("a.list", Strings)}

func call(t *testing.T, s *Source, method, path, body, identity string) (int, string) {
	t.Helper()
	mux := http.NewServeMux()
	s.Routes(mux)
	r := httptest.NewRequest(method, "/_kigumi/cap/"+Capability+path, strings.NewReader(body))
	if identity != "" {
		r.Header.Set("X-Kigumi-Identity", identity)
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	if err := contract.CheckResponse(method, r.URL.Path, w.Code, w.Header().Get("Content-Type"), w.Body.Bytes()); err != nil {
		t.Error(err)
	}
	return w.Code, w.Body.String()
}

// Values of every type are answered, and read again as what they were.
func TestQuery(t *testing.T) {
	want := map[string]any{"a.bool": true, "a.num": 2.5, "a.text": "x", "a.at": at, "a.list": []string{"p", "q"}}
	s := &Source{Facts: func() []Fact { return offered }, Read: func(_ context.Context, q Query) (*Answer, error) {
		e := EntityFacts{Entity: q.Entities[0]}
		for _, n := range q.Facts {
			e.Facts = append(e.Facts, Value{Name: n, Value: want[n], ObservedAt: at})
		}
		return &Answer{Items: []EntityFacts{e}, Failures: []Failure{{"component:default/b", strings.Repeat("x", 400)}, {"component:default/other", "x"}}}, nil
	}}
	code, body := call(t, s, "POST", "/facts/query", `{"entities":["component:default/a","component:default/b"],"facts":["a.bool","a.num","a.text","a.at","a.list","not.offered"]}`, "")
	if code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	var ans struct {
		Items []struct {
			Facts []struct {
				Name  string
				Value json.RawMessage
			}
		}
		Failures []Failure
	}
	if err := json.Unmarshal([]byte(body), &ans); err != nil {
		t.Fatal(err)
	}
	if len(ans.Items) != 1 || len(ans.Items[0].Facts) != 5 || len(ans.Failures) != 1 {
		t.Fatalf("%s", body)
	}
	for i, v := range ans.Items[0].Facts {
		got, err := Decode(offered[i].Type, v.Value)
		if l, ok := got.([]string); ok {
			if !slices.Equal(l, want[v.Name].([]string)) {
				t.Errorf("%s: %v", v.Name, got)
			}
		} else if err != nil || got != want[v.Name] {
			t.Errorf("%s: %v %v", v.Name, got, err)
		}
	}
}

// What a plugin answers wrongly is left out, so it is unknown and never a
// wrong value; null stays, as it says that there is none.
func TestWrongValuesLeftOut(t *testing.T) {
	const e = "component:default/a"
	s := &Source{Facts: func() []Fact { return offered }, Read: func(context.Context, Query) (*Answer, error) {
		return &Answer{Items: []EntityFacts{
			{e, []Value{{Name: "a.num", Value: "2", ObservedAt: at}, {Name: "a.bool", Value: true}, {Name: "a.text", ObservedAt: at},
				{Name: "a.text", Value: "again", ObservedAt: at}, {Name: "a.at", Value: at, ObservedAt: at}}},
			{e, []Value{{Name: "a.num", Value: 1, ObservedAt: at}}},
			{"component:default/unasked", nil},
		}}, nil
	}}
	code, body := call(t, s, "POST", "/facts/query", `{"entities":["`+e+`"],"facts":["a.num","a.bool","a.text"]}`, "")
	if want := `{"items":[{"entity":"component:default/a","facts":[{"name":"a.text","value":null,"observedAt":"2026-06-01T08:00:00Z"}]}]}`; code != 200 || strings.TrimSpace(body) != want {
		t.Errorf("%d %s", code, body)
	}
}

func TestRefuses(t *testing.T) {
	down := &Source{Facts: func() []Fact { return offered }, Read: func(context.Context, Query) (*Answer, error) {
		return nil, errors.New("dial 10.0.0.1: refused")
	}}
	many := `"component:default/x` + strings.Repeat(`","component:default/x`, MaxEntities) + `"`
	for name, c := range map[string]struct {
		body, identity string
		code           int
	}{
		"for a person":    {`{"entities":["component:default/a"],"facts":["a.num"]}`, "someone", 403},
		"tool away":       {`{"entities":["component:default/a"],"facts":["a.num"]}`, "", 503},
		"no entities":     {`{"entities":[],"facts":["a.num"]}`, "", 400},
		"too many":        {`{"entities":[` + many + `],"facts":["a.num"]}`, "", 400},
		"short ref":       {`{"entities":["a"],"facts":["a.num"]}`, "", 400},
		"twice":           {`{"entities":["component:default/a","component:default/a"],"facts":["a.num"]}`, "", 400},
		"bad fact":        {`{"entities":["component:default/a"],"facts":["num"]}`, "", 400},
		"unknown field":   {`{"entities":["component:default/a"],"facts":["a.num"],"x":1}`, "", 400},
		"none it offers":  {`{"entities":["component:default/a"],"facts":["z.z"]}`, "", 200},
		"facts of person": {"", "someone", 403},
	} {
		method, path := "POST", "/facts/query"
		if c.body == "" {
			method, path = "GET", "/facts"
		}
		code, body := call(t, down, method, path, c.body, c.identity)
		if code != c.code || strings.Contains(body, "10.0.0.1") {
			t.Errorf("%s: %d %s", name, code, body)
		}
	}
}

// The list has the facts the contract takes, and one that is wrong takes no
// other with it.
func TestList(t *testing.T) {
	bad := []Fact{fact("Bad", Number), fact("a.x", "int"), {Name: "a.y"}}
	s := &Source{Facts: func() []Fact { return append(slices.Clone(offered), bad...) }}
	code, body := call(t, s, "GET", "/facts", "", "")
	var ans struct{ Items []Fact }
	if err := json.Unmarshal([]byte(body), &ans); err != nil || code != 200 || len(ans.Items) != len(offered) || ans.Items[0].MaxAge != time.Hour {
		t.Errorf("%d %s %v", code, body, err)
	}
}

// The package's limits, types and names are the contract's.
func TestLimitsAreTheContracts(t *testing.T) {
	b, err := spec.FS.ReadFile(contractFile)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	at := func(path ...any) any {
		var v any = doc
		for _, p := range path {
			switch k := p.(type) {
			case string:
				v = v.(map[string]any)[k]
			case int:
				v = v.([]any)[k]
			}
		}
		return v
	}
	schema := func(name string, path ...any) any {
		return at(append([]any{"components", "schemas", name}, path...)...)
	}
	asked := func(path ...any) any {
		return at(append([]any{"paths", "/_kigumi/cap/fact-source.v1/facts/query", "post", "requestBody", "content", "application/json", "schema", "properties"}, path...)...)
	}
	types := []any{}
	for _, x := range Types {
		types = append(types, string(x))
	}
	for name, c := range map[string]struct{ got, want any }{
		"entities":  {asked("entities", "maxItems"), MaxEntities},
		"entity":    {asked("entities", "items", "maxLength"), maxEntityText},
		"facts":     {asked("facts", "maxItems"), MaxFacts},
		"name":      {schema("FactName", "pattern"), NameRE.String()},
		"least age": {schema("Fact", "properties", "maxAgeSeconds", "minimum"), int(minAge / time.Second)},
		"most age":  {schema("Fact", "properties", "maxAgeSeconds", "maximum"), int(maxAge / time.Second)},
		"text":      {schema("Value", "properties", "value", "oneOf", 2, "maxLength"), MaxText},
		"items":     {schema("Value", "properties", "value", "oneOf", 3, "maxItems"), MaxItems},
		"item":      {schema("Value", "properties", "value", "oneOf", 3, "items", "maxLength"), MaxItemText},
		"failure":   {schema("Facts", "properties", "failures", "items", "properties", "message", "maxLength"), maxFailure},
		"types":     {fmt.Sprint(schema("Fact", "properties", "type", "enum")), fmt.Sprint(types)},
		"event":     {at("x-kigumi-events", 0, "type"), Changed},
	} {
		if c.got != c.want {
			t.Errorf("%s: contract %v, package %v", name, c.got, c.want)
		}
	}
}
