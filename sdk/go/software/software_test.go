package software

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

const token = "software-token-0123456789"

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
			res = append(res, map[string]bool{"allow": who == "plugin" && c.Permission == "software-source.image.read" && c.Resource == nil ||
				who == "alice" && c.Permission == "software-source.software.read" && c.Resource != nil})
		}
		subjects.WriteJSON(w, http.StatusOK, map[string]any{"results": res})
	}))
	t.Cleanup(core.Close)
	s.Authz = &authz.Client{Core: core.URL, Token: token, Required: true}
	s.Catalog = &catalog.Client{Core: core.URL, Token: token, HTTP: core.Client()}
	mux := http.NewServeMux()
	s.Routes(mux)
	return func(who, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/_kigumi/cap/"+Capability+"/software/query", strings.NewReader(body))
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

func TestQuery(t *testing.T) {
	now := time.Now()
	do := rig(t, &Source{
		Images: func(_ context.Context, images []string) (*Answer, error) {
			return &Answer{Items: []Contents{
				{Image: images[0], Method: SBOM, ObservedAt: now, OS: &OS{Name: "debian", Version: "12"}, Software: []Part{
					{Name: "b", Version: "1", Locations: []string{"/z", "/a"}}, {Name: "a"}, {Name: "b", Version: "1", Locations: []string{"/a", ""}}, {},
				}},
				{Image: image(99), Method: SBOM, ObservedAt: now}, // not asked
				{Image: images[1], Method: "guess", ObservedAt: now},
			}, Failures: []Failure{{Image: images[0], Reason: Pending}, {Image: images[2], Reason: NoSoftware}, {Image: images[3], Reason: "odd", Message: strings.Repeat("é", 300)}}}, nil
		},
		Entities: func(_ context.Context, refs []string) (*Answer, error) {
			var a Answer
			for _, r := range refs {
				a.Items = append(a.Items, Contents{Entity: r, Method: Metrics, ObservedAt: now, Software: []Part{{Name: "postgresql", Version: "17.12"}}})
			}
			return &a, nil
		},
	})
	rec := do("plugin", ask(image(1), image(2), image(3), image(4)))
	var a Answer
	json.Unmarshal(rec.Body.Bytes(), &a)
	if rec.Code != 200 || len(a.Items) != 1 || len(a.Items[0].Software) != 2 || a.Items[0].Software[0].Name != "a" || strings.Join(a.Items[0].Software[1].Locations, " ") != "/a /z" {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	if len(a.Failures) != 2 || a.Failures[0].Message == "" || a.Failures[1].Reason != Unavailable || len(a.Failures[1].Message) > 300 {
		t.Errorf("failures %+v", a.Failures)
	}
	rec = do("alice", `{"entities": ["component:default/app", "component:default/secret"]}`)
	a = Answer{}
	json.Unmarshal(rec.Body.Bytes(), &a)
	if rec.Code != 200 || len(a.Items) != 1 || a.Items[0].Entity != "component:default/app" {
		t.Errorf("entities: %d %s", rec.Code, rec.Body)
	}
}

func TestRefusals(t *testing.T) {
	s := &Source{Images: func(context.Context, []string) (*Answer, error) { return nil, errors.New("away at 10.0.0.1") }}
	do := rig(t, s)
	many := make([]string, 11)
	for i := range many {
		many[i] = image(i)
	}
	for name, c := range map[string]struct {
		who, body string
		code      int
	}{
		"no identity":                          {"", ask(image(1)), 401},
		"a person asking an image":             {"alice", ask(image(1)), 403},
		"a plugin asking an entity it may not": {"plugin", `{"entities": ["component:default/app"]}`, 403},
		"both, with one permission":            {"alice", `{"images": ["` + image(1) + `"], "entities": ["component:default/app"]}`, 403},
		"nothing":                              {"plugin", `{}`, 400},
		"a tag":                                {"plugin", ask("ghcr.io/acme/app:1"), 400},
		"twice":                                {"plugin", ask(image(1), image(1)), 400},
		"too many":                             {"plugin", ask(many...), 400},
		"a short ref":                          {"plugin", `{"entities": ["app"]}`, 400},
		"more":                                 {"plugin", `{"images": [], "all": true}`, 400},
		"away":                                 {"plugin", ask(image(1)), 503},
	} {
		rec := do(c.who, c.body)
		if rec.Code != c.code || strings.Contains(rec.Body.String(), "10.0.0.1") {
			t.Errorf("%s: %d %s, want %d", name, rec.Code, rec.Body, c.code)
		}
	}
}

// What doesn't fit in one answer is asked for alone, and the first always
// answers.
func TestLargeAnswers(t *testing.T) {
	big := make([]Part, MaxParts+5)
	for i := range big {
		big[i] = Part{Name: fmt.Sprintf("part-%06d-%s", i, strings.Repeat("x", 300)), Version: "1"}
	}
	do := rig(t, &Source{Images: func(_ context.Context, images []string) (*Answer, error) {
		var a Answer
		for _, i := range images {
			a.Items = append(a.Items, Contents{Image: i, Method: SBOM, ObservedAt: time.Now(), Software: big})
		}
		return &a, nil
	}})
	var a Answer
	json.Unmarshal(do("plugin", ask(image(1), image(2), image(3))).Body.Bytes(), &a)
	if len(a.Items) != 1 || !a.Items[0].Truncated || len(a.Items[0].Software) != MaxParts || len(a.Failures) != 2 || a.Failures[0].Reason != AskAlone {
		t.Errorf("%d items, failures %+v", len(a.Items), a.Failures)
	}
}
