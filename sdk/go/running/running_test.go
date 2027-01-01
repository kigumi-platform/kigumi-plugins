package running

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/core"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
)

func read(t *testing.T, m *Map, kind, name, spec, relations string) {
	t.Helper()
	b := fmt.Sprintf(`{"apiVersion": "kigumi/v1", "kind": %q, "metadata": {"name": %q, "namespace": "default"}, "spec": %s, "relations": [%s]}`, kind, name, spec, relations)
	target, repo, err := Read(json.RawMessage(b))
	if err != nil {
		t.Fatal(err)
	}
	if target != nil {
		m.Targets[target.Ref] = target
	}
	if repo != nil {
		m.Repositories[repo.Ref] = repo
	}
}

func newMap() *Map {
	return &Map{Targets: map[string]*Target{}, Repositories: map[string]*Repository{}}
}

// TestOwners: a file belongs to who has the deepest folder that holds it.
func TestOwners(t *testing.T) {
	m := newMap()
	in := func(path string) string {
		return fmt.Sprintf(`{"repositories": [{"repository": "shop", "path": %q}, {"repository": "other"}]}`, path)
	}
	read(t, m, "Component", "cart", in("services/cart"), "")
	read(t, m, "Component", "cart-worker", in("/services/cart/"), "")
	read(t, m, "Component", "cart-api", in("services/cart/api"), "")
	read(t, m, "Component", "old", `{"lifecycle": "archived", "repositories": [{"repository": "shop"}]}`, "")
	owners := m.Owners("repository:default/shop")
	for file, want := range map[string][]string{
		"services/cart/main.go":     {"component:default/cart", "component:default/cart-worker"},
		"services/cart/api/main.go": {"component:default/cart-api"},
		"services/cartoon/main.go":  nil,
		"README.md":                 nil, // the archived one has it no more
	} {
		if got := owners(file); !slices.Equal(got, want) {
			t.Errorf("%s belongs to %q, want %q", file, got, want)
		}
	}
	if got := m.Owners("repository:default/other")("README.md"); len(got) != 3 {
		t.Errorf("a whole Repository of three belongs to %q", got)
	}
}

// TestImages: an instance's images can be in the Repositories of what it is
// one of, and only images count.
func TestImages(t *testing.T) {
	m := newMap()
	read(t, m, "Repository", "web-image", `{"type": "oci", "url": "ghcr.io/acme/web"}`, "")
	read(t, m, "Repository", "charts", `{"type": "oci", "url": "ghcr.io/acme/charts", "purpose": "charts"}`, "")
	read(t, m, "Repository", "gone", `{"type": "oci", "url": "ghcr.io/acme/gone", "lifecycle": "archived"}`, "")
	read(t, m, "Component", "web", `{}`, `{"type": "usesRepository", "targetRef": "repository:default/web-image"}, {"type": "usesRepository", "targetRef": "repository:default/charts"}, {"type": "usesRepository", "targetRef": "repository:default/gone"}`)
	read(t, m, "Instance", "web-prod", `{}`, `{"type": "instanceOf", "targetRef": "component:default/Web"}`)
	read(t, m, "System", "shop", `{}`, "")
	if len(m.Targets) != 2 {
		t.Errorf("%d things can run, want 2", len(m.Targets))
	}
	rs := m.Images(m.Targets["instance:default/web-prod"])
	if len(rs) != 1 || rs[0].Image != "ghcr.io/acme/web" {
		t.Errorf("its images are in %v", rs)
	}
	m.Targets["component:default/web"].Archived = true
	if !m.LeftOut(m.Targets["instance:default/web-prod"]) {
		t.Error("an instance of what is archived counts")
	}
}

func TestPinned(t *testing.T) {
	for u, want := range map[Use]string{
		{Image: "ghcr.io/acme/web:1.0", Digest: "sha256:aa"}:           "ghcr.io/acme/web@sha256:aa",
		{Image: "registry.acme.example:5000/web", Digest: "sha256:aa"}: "registry.acme.example:5000/web@sha256:aa",
		{Image: "ghcr.io/acme/web:1.0"}:                                "",
	} {
		if got := u.Pinned(); got != want {
			t.Errorf("%+v is pinned as %q, want %q", u, got, want)
		}
	}
}

// TestRuns: each deploy tool's live version is told, also without images.
func TestRuns(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/_kigumi/cap/deployment-source.v1@first/deployments":
			w.Write([]byte(`{"current": {"id": "7", "version": "1.4.0", "images": [{"image": "ghcr.io/acme/web:1.4.0", "digest": "sha256:aa"}]}}`))
		case "/_kigumi/cap/deployment-source.v1@second/deployments":
			w.Write([]byte(`{"current": {"id": "x", "version": "abc"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"error": {"code": "not_found", "message": "none"}}`))
		}
	}))
	t.Cleanup(srv.Close)
	f := &Finder{Plugin: "The test", Core: func() *core.Client { return &core.Client{URL: srv.URL, HTTP: srv.Client()} }}
	k, err := f.Look(t.Context(), []core.Provider{{Name: "first"}, {Name: "second"}, {Name: "third"}}, &Target{Ref: "component:default/web"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := []Run{{"first/7", "1.4.0"}, {"second/x", "abc"}}; !slices.Equal(k.Runs, want) || len(k.Uses) != 1 || k.Uses[0].Deployment != "first/7" {
		t.Errorf("%+v, want %+v", k, want)
	}
}

// TestHints: what couldn't be done comes back, and too much is everything.
func TestHints(t *testing.T) {
	var h Hints
	h.Run("Component:default/Web")
	h.Heard(events.Received{Type: ImagePushed, Data: []byte(`{"repositories": ["repository:default/web"]}`)}, "x")
	w := h.Take()
	if !w.Runs["component:default/web"] || !w.Entities["repository:default/web"] || w.Missed {
		t.Fatalf("took %+v", w)
	}
	h.Image("ghcr.io/acme/web@sha256:aa")
	h.Add(w)
	if w = h.Take(); len(w.Runs) != 1 || len(w.Entities) != 1 || len(w.Images) != 1 {
		t.Errorf("took %+v", w)
	}
	for i := range 5001 {
		h.Run(fmt.Sprint("component:default/c", i))
	}
	if w = h.Take(); !w.Missed || len(w.Runs) != 0 {
		t.Errorf("after too many: missed %v and %d left", w.Missed, len(w.Runs))
	}
}
