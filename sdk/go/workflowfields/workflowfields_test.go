package workflowfields

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	sdkcatalog "kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
)

func mustParse(t *testing.T, fields string) map[string]Field {
	t.Helper()
	var spec map[string]any
	if err := json.Unmarshal([]byte(`{"fields":`+fields+`}`), &spec); err != nil {
		t.Fatal(err)
	}
	fs, err := Parse(spec)
	if err != nil {
		t.Fatal(err)
	}
	return fs
}

func TestParse(t *testing.T) {
	fs := mustParse(t, `{"ENV":{"entity":{"kinds":["environment"]}},"NOTIFY":{"entity":{"kinds":["user","group"]},"multiple":true},"FEW":{"entity":{"kinds":["user"]},"multiple":true,"maxItems":3}}`)
	if fs["ENV"].MaxItems != 1 || fs["NOTIFY"].MaxItems != DefaultMaxItems || fs["FEW"].MaxItems != 3 {
		t.Errorf("max items: %+v", fs)
	}
	if fs, err := Parse(map[string]any{}); err != nil || len(fs) != 0 {
		t.Errorf("no fields: %v %v", fs, err)
	}
	for _, bad := range []string{
		`{"A":{}}`,
		`{"A":{"entity":{}}}`,
		`{"A":{"entity":{"kinds":["Not A Kind"]}}}`,
		`{"A":{"entity":{"kinds":["user"]},"maxItems":51}}`,
		`{"A":{"entity":{"kinds":["user"],"not":[{}]}}}`,
		`{"A B":{"entity":{"kinds":["user"]}}}`,
		`{"A":{"entity":{"kinds":["user"]},"other":1}}`,
	} {
		var spec map[string]any
		json.Unmarshal([]byte(`{"fields":`+bad+`}`), &spec)
		if _, err := Parse(spec); err == nil {
			t.Errorf("%s: no error", bad)
		}
	}
}

func TestRefs(t *testing.T) {
	fs := mustParse(t, `{"ENV":{"entity":{"kinds":["Environment"]}},"TO":{"entity":{"kinds":["user","group"]},"multiple":true,"maxItems":2},"HOOK":{"entity":{"kinds":["webhook.notify.kigumi"]}}}`)
	for _, c := range []struct {
		field, in string
		want      []string
		problem   string
	}{
		{"ENV", "prod", []string{"environment:default/prod"}, ""},
		{"ENV", "Kigumi-System/Prod", []string{"environment:kigumi-system/prod"}, ""},
		{"ENV", "environment:x/y", []string{"environment:x/y"}, ""},
		{"ENV", "a,b", nil, `"a,b" is not an entity ref`},
		{"ENV", "x/y/z", nil, "is not an entity ref"},
		{"HOOK", "ops", []string{"webhook.notify.kigumi:default/ops"}, ""},
		{"TO", " alice , group:default/admins,user:default/alice ,", []string{"user:default/alice", "group:default/admins"}, ""},
		{"TO", "a,b,c", nil, "at most 2 entities"},
	} {
		got, problem := fs[c.field].Refs(c.in)
		if !reflect.DeepEqual(got, c.want) || c.problem == "" && problem != "" || c.problem != "" && !strings.Contains(problem, c.problem) {
			t.Errorf("%s %q: %v %q, want %v %q", c.field, c.in, got, problem, c.want, c.problem)
		}
	}
	if _, problem := fs["ENV"].Refs(3.0); problem == "" {
		t.Error("a number is refs")
	}
}

func TestResolve(t *testing.T) {
	fs := mustParse(t, `{"ENV":{"entity":{"kinds":["environment"]}},"TO":{"entity":{"kinds":["user","group"],"not":[{"types":["bot"]}]},"multiple":true},"SVC":{"entity":{"kinds":["component"],"types":["service"]}},"ME":{"entity":{"kinds":["user"]}}}`)
	catalog := map[string]string{
		"environment:default/prod": `{"apiVersion":"kigumi/v1","kind":"Environment","metadata":{"name":"prod"}}`,
		"user:default/alice":       `{"apiVersion":"kigumi/v1","kind":"User","metadata":{"name":"alice"}}`,
		"group:default/admins":     `{"apiVersion":"kigumi/v1","kind":"Group","metadata":{"name":"admins"}}`,
		"user:default/robot":       `{"apiVersion":"kigumi/v1","kind":"User","metadata":{"name":"robot"},"spec":{"type":"bot"}}`,
		"component:default/web":    `{"apiVersion":"kigumi/v1","kind":"Component","metadata":{"name":"web"},"spec":{"type":"website"}}`,
		"component:default/api":    `{"apiVersion":"kigumi/v1","kind":"Component","metadata":{"name":"api"},"spec":{"type":"service"}}`,
	}
	var asked []string
	get := reader(func(_ context.Context, ref, identity string) (*sdkcatalog.Entity, error) {
		if identity != "alice" {
			t.Errorf("read for %q", identity)
		}
		asked = append(asked, ref)
		raw, ok := catalog[ref]
		if !ok {
			return nil, sdkcatalog.ErrNotFound
		}
		// The person's view hides what the policy must still see.
		return &sdkcatalog.Entity{AsUser: json.RawMessage(`{}`), Full: json.RawMessage(raw)}, nil
	})
	got, problems, err := Resolve(context.Background(), fs, map[string]any{"ENV": "prod", "TO": "alice,group:default/admins", "SVC": "api", "ME": "alice"}, get, "alice")
	if err != nil || len(problems) > 0 {
		t.Fatal(problems, err)
	}
	if want := map[string]string{"ENV": "environment:default/prod", "TO": "user:default/alice,group:default/admins", "SVC": "component:default/api", "ME": "user:default/alice"}; !reflect.DeepEqual(got.Values, want) {
		t.Errorf("values %v", got.Values)
	}
	if want := []string{"environment:default/prod", "user:default/alice", "component:default/api", "group:default/admins"}; !reflect.DeepEqual(got.Refs, want) || len(got.Entities) != 4 {
		t.Errorf("refs %v", got.Refs)
	}
	if string(got.Entities[2]) != catalog["component:default/api"] {
		t.Errorf("entities out of step with refs: %s", got.Entities[2])
	}
	if _, ok := got.Context["ENV"].(json.RawMessage); !ok {
		t.Errorf("single field context %T", got.Context["ENV"])
	}
	if l, ok := got.Context["TO"].([]json.RawMessage); !ok || len(l) != 2 {
		t.Errorf("multiple field context %T", got.Context["TO"])
	}

	_, problems, _ = Resolve(context.Background(), fs, map[string]any{"ENV": "staging", "TO": "alice,robot", "SVC": "web"}, get, "alice")
	for f, want := range map[string]string{"ENV": "no entity environment:default/staging", "TO": "user:default/robot is not one", "SVC": "component:default/web is not one"} {
		if !strings.Contains(problems[f], want) {
			t.Errorf("%s: %q", f, problems[f])
		}
	}

	asked = nil
	got, problems, _ = Resolve(context.Background(), fs, map[string]any{"ENV": "", "OTHER": "x"}, get, "alice")
	if len(problems) > 0 || len(got.Values) > 0 || len(asked) > 0 {
		t.Errorf("empty: %v %v %v", problems, got.Values, asked)
	}

	down := errors.New("down")
	if _, _, err := Resolve(context.Background(), fs, map[string]any{"ENV": "prod"}, reader(func(context.Context, string, string) (*sdkcatalog.Entity, error) { return nil, down }), "alice"); !errors.Is(err, down) {
		t.Errorf("catalog down: %v", err)
	}
}

type reader func(ctx context.Context, ref, identity string) (*sdkcatalog.Entity, error)

func (r reader) Read(ctx context.Context, ref, identity string) (*sdkcatalog.Entity, error) {
	return r(ctx, ref, identity)
}
