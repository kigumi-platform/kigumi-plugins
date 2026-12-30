package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

// fakeOCI is a registry with token auth, as most have it: /v2/ answers 401
// with a Bearer challenge, /token gives a token for the password.
type fakeOCI struct {
	srv   *httptest.Server
	blobs map[string][2]string // digest -> media type, body
	repos map[string]map[string]string
	order map[string][]string
	reads atomic.Int32 // tags/list reads
	// refers are what refers to a digest; without the API, noReferrers, tests
	// tag it as tools do.
	refers      map[string][]any
	noReferrers bool
	status      atomic.Int32 // answered to every read when set
	asked       atomic.Int32 // manifests and blobs read
	basic       atomic.Value // a string: the password it takes as Basic, user AWS, as ECR does
}

func newFakeOCI(t *testing.T, password string) *fakeOCI {
	f := &fakeOCI{blobs: map[string][2]string{}, repos: map[string]map[string]string{}, order: map[string][]string{}, refers: map[string][]any{}}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			if _, pass, _ := r.BasicAuth(); pass != password || r.URL.Query().Get("scope") == "" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"token": "tok-" + r.URL.Query().Get("scope"), "expires_in": 300})
			return
		}
		p := strings.TrimPrefix(r.URL.Path, "/v2/")
		var name string
		for _, sep := range []string{"/tags/list", "/manifests/", "/blobs/", "/referrers/"} {
			if i := strings.Index(p, sep); i > 0 {
				name = p[:i]
			}
		}
		if pass, _ := f.basic.Load().(string); pass != "" {
			if u, p, _ := r.BasicAuth(); u != "AWS" || p != pass {
				w.Header().Set("WWW-Authenticate", `Basic realm="ecr"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
		} else if r.Header.Get("Authorization") != "Bearer tok-repository:"+name+":pull" {
			w.Header().Set("WWW-Authenticate", `Bearer realm="`+f.srv.URL+`/token",service="fake"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if code := int(f.status.Load()); code != 0 {
			w.Header().Set("Retry-After", "120")
			w.WriteHeader(code)
			return
		}
		tags, ok := f.repos[name]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if strings.HasSuffix(p, "/tags/list") {
			f.reads.Add(1)
			writeJSON(w, http.StatusOK, map[string]any{"name": name, "tags": f.order[name]})
			return
		}
		ref := p[strings.LastIndex(p, "/")+1:]
		if strings.Contains(p, "/referrers/") {
			if f.noReferrers {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", mtOCIIndex)
			json.NewEncoder(w).Encode(map[string]any{"schemaVersion": 2, "mediaType": mtOCIIndex, "manifests": append([]any{}, f.refers[ref]...)})
			return
		}
		if r.Method == http.MethodGet {
			f.asked.Add(1)
		}
		if d, ok := tags[ref]; ok {
			ref = d
		}
		b, ok := f.blobs[ref]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", b[0])
		w.Header().Set("Docker-Content-Digest", ref)
		w.Write([]byte(b[1]))
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeOCI) host() string { return strings.TrimPrefix(f.srv.URL, "https://") }

func (f *fakeOCI) caFile(t *testing.T) string {
	p := filepath.Join(t.TempDir(), "ca.pem")
	os.WriteFile(p, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: f.srv.Certificate().Raw}), 0o600)
	return p
}

func (f *fakeOCI) put(mediaType string, v any) string {
	b, _ := json.Marshal(v)
	sum := sha256.Sum256(b)
	d := "sha256:" + hex.EncodeToString(sum[:])
	f.blobs[d] = [2]string{mediaType, string(b)}
	return d
}

func (f *fakeOCI) tag(repo, tag, digest string) {
	if f.repos[repo] == nil {
		f.repos[repo] = map[string]string{}
	}
	f.repos[repo][tag] = digest
	f.order[repo] = append(f.order[repo], tag)
}

func (f *fakeOCI) image(arch, created string) string {
	cfg := f.put(mtOCIConfig, map[string]any{"created": created, "os": "linux", "architecture": arch})
	return f.put(mtOCIManifest, map[string]any{"schemaVersion": 2, "mediaType": mtOCIManifest,
		"config": map[string]any{"mediaType": mtOCIConfig, "digest": cfg},
		"layers": []any{map[string]any{"size": 1000}, map[string]any{"size": 500}}})
}

// seed makes acme/app: images, an index, a Helm chart, an artifact and a
// cosign signature of the index.
func (f *fakeOCI) seed() (index string) {
	for _, v := range []string{"1.9.0", "1.9.0-rc.1", "1.9.0-rc.2", "v1.10.0", "1.2"} {
		f.tag("acme/app", v, f.image("amd64", "2026-12-01T10:00:00Z"))
	}
	f.tag("acme/app", "repro", f.image("amd64", "1970-01-01T00:00:00Z"))
	amd, arm := f.image("amd64", "2026-12-20T10:00:00Z"), f.image("arm64", "2026-12-20T10:00:00Z")
	index = f.put(mtOCIIndex, map[string]any{"schemaVersion": 2, "mediaType": mtOCIIndex, "manifests": []any{
		map[string]any{"mediaType": mtOCIManifest, "digest": amd, "platform": map[string]string{"os": "linux", "architecture": "amd64"}},
		map[string]any{"mediaType": mtOCIManifest, "digest": arm, "platform": map[string]string{"os": "linux", "architecture": "arm64", "variant": "v8"}},
		map[string]any{"mediaType": mtOCIManifest, "digest": amd, "platform": map[string]string{"os": "unknown", "architecture": "unknown"}},
	}})
	f.tag("acme/app", "latest", index)
	f.tag("acme/app", "sha256-"+strings.TrimPrefix(index, "sha256:")+".sig", f.image("amd64", ""))
	f.tag("acme/app", "sha256-"+strings.TrimPrefix(index, "sha256:")+".att", f.image("amd64", ""))
	chartCfg := f.put(mtHelmConfig, map[string]any{"name": "app", "version": "0.3.0", "appVersion": "1.9.0"})
	f.tag("acme/app", "chart-0.3.0", f.put(mtOCIManifest, map[string]any{"schemaVersion": 2, "mediaType": mtOCIManifest,
		"config":      map[string]any{"mediaType": mtHelmConfig, "digest": chartCfg},
		"layers":      []any{map[string]any{"size": 4000}},
		"annotations": map[string]string{"org.opencontainers.image.created": "2026-11-01T00:00:00Z"}}))
	f.tag("acme/app", "policy", f.put(mtOCIManifest, map[string]any{"schemaVersion": 2, "mediaType": mtOCIManifest,
		"artifactType": "application/vnd.cncf.openpolicyagent.policy.layer.v1+rego",
		"config":       map[string]any{"mediaType": "application/vnd.oci.empty.v1+json", "digest": f.put("application/vnd.oci.empty.v1+json", map[string]any{})}}))
	return index
}

const (
	labRef  = "repository:default/app-image"
	appRef  = "component:default/app"
	labPath = "/_kigumi/cap/registry.v1/repositories/default/app-image/tags"
)

// tagRig is the rig with a fake registry, lab, and the catalog's
// Repository of acme/app on it and a component of it.
func tagRig(t *testing.T) (*rig, *fakeOCI, string) {
	g := newRig(t)
	f := newFakeOCI(t, "read-pass")
	index := f.seed()
	dir := secretsDir(t, map[string]string{"lab-read": "read-pass\n", "lab-bad": "nope"})
	g.configure(fmt.Sprintf(`{"secretsDir": %q, "registries": [
		{"id": "lab", "type": "distribution", "host": %q, "title": "Lab", "read": {"source": "token", "token": {"file": "lab-read", "username": "reader"}}, "caFile": %q},
		{"id": "bad", "type": "distribution", "host": "bad.example.com", "read": {"source": "token", "token": {"file": "lab-bad"}}},
		{"id": "ecr", "type": "ecr", "host": "123456789012.dkr.ecr.eu-west-1.amazonaws.com"}]}`, dir, f.host(), f.caFile(t)))
	repo := func(name, url string) map[string]any {
		return map[string]any{"kind": "Repository", "metadata": map[string]any{"namespace": "default", "name": name, "title": "App image"},
			"spec": map[string]any{"type": "oci", "url": url}}
	}
	g.entities = map[string]any{
		"/_kigumi/cap/catalog.v1/entities/repository/default/app-image": repo("app-image", "oci://"+f.host()+"/acme/app"),
		"/_kigumi/cap/catalog.v1/entities/repository/default/gone":      repo("gone", "oci://"+f.host()+"/acme/gone"),
		"/_kigumi/cap/catalog.v1/entities/repository/default/elsewhere": repo("elsewhere", "oci://other.example.com/acme/app"),
		"/_kigumi/cap/catalog.v1/entities/repository/default/on-ecr":    repo("on-ecr", "oci://123456789012.dkr.ecr.eu-west-1.amazonaws.com/acme/app"),
		"/_kigumi/cap/catalog.v1/entities/component/default/app": map[string]any{"kind": "Component", "metadata": map[string]any{"namespace": "default", "name": "app"},
			"spec": map[string]any{"type": "service"},
			"relations": []any{
				map[string]any{"type": "usesRepository", "targetRef": labRef},
				map[string]any{"type": "usesRepository", "targetRef": "repository:default/on-ecr"},
			}},
	}
	return g, f, index
}

func TestTags(t *testing.T) {
	g, f, index := tagRig(t)
	rec := g.do("GET", labPath+"?limit=100", "alice", nil, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("tags: %d %s", rec.Code, rec.Body)
	}
	var ans tagsAnswer
	json.Unmarshal(rec.Body.Bytes(), &ans)
	var names []string
	byName := map[string]tag{}
	for _, it := range ans.Items {
		names = append(names, it.Name)
		byName[it.Name] = it
	}
	want := []string{"v1.10.0", "1.9.0", "1.9.0-rc.2", "1.9.0-rc.1", "1.2", "chart-0.3.0", "latest", "policy", "repro"}
	if !slices.Equal(names, want) {
		t.Fatalf("tags %v, want %v (signatures left out, versions first)", names, want)
	}
	if ans.Image != f.host()+"/acme/app" || ans.RegistryTitle != "Lab" || ans.Total != len(want) || ans.NextCursor != "" {
		t.Errorf("answer: %+v", ans)
	}
	img := byName["1.9.0"]
	if img.Kind != "image" || !slices.Equal(img.Platforms, []string{"linux/amd64"}) || img.Size != 1500 || img.Created == nil || !digestRE.MatchString(img.Digest) {
		t.Errorf("image: %+v", img)
	}
	latest := byName["latest"]
	if latest.Kind != "index" || latest.Digest != index || !slices.Equal(latest.Platforms, []string{"linux/amd64", "linux/arm64/v8"}) ||
		latest.Size != 1500 || latest.Created == nil || !latest.Signed || !latest.Attested || latest.SBOM {
		t.Errorf("index: %+v", latest)
	}
	chart := byName["chart-0.3.0"]
	if chart.Kind != "helm" || chart.Chart == nil || chart.Chart.Version != "0.3.0" || chart.Chart.AppVersion != "1.9.0" || chart.Created == nil {
		t.Errorf("chart: %+v", chart)
	}
	if p := byName["policy"]; p.Kind != "artifact" || !strings.Contains(p.ArtifactType, "openpolicyagent") {
		t.Errorf("artifact: %+v", p)
	}
	if r := byName["repro"]; r.Created != nil {
		t.Errorf("a reproducible build's 1970 time is no time: %+v", r)
	}

	// Pages, and a filter.
	rec = g.do("GET", labPath+"?limit=2", "alice", nil, "")
	json.Unmarshal(rec.Body.Bytes(), &ans)
	if len(ans.Items) != 2 || ans.NextCursor != "2" {
		t.Fatalf("page 1: %s", rec.Body)
	}
	rec = g.do("GET", labPath+"?limit=2&cursor=2", "alice", nil, "")
	json.Unmarshal(rec.Body.Bytes(), &ans)
	if ans.Items[0].Name != "1.9.0-rc.2" {
		t.Fatalf("page 2: %s", rec.Body)
	}
	rec = g.do("GET", labPath+"?q=RC", "alice", nil, "")
	json.Unmarshal(rec.Body.Bytes(), &ans)
	if len(ans.Items) != 2 || ans.Total != 2 {
		t.Fatalf("filtered: %s", rec.Body)
	}

	// Answered from what was read, until a push to it is heard.
	reads := f.reads.Load()
	g.do("GET", labPath+"?q=RC", "alice", nil, "")
	if f.reads.Load() != reads {
		t.Error("a second read within a minute went to the registry")
	}
	g.s.answers.drop([]string{labRef})
	g.do("GET", labPath+"?q=RC", "alice", nil, "")
	if f.reads.Load() != reads+1 {
		t.Error("a push didn't drop what was read")
	}

	for _, c := range []struct {
		who, path string
		code      int
		errCode   string
	}{
		{"bob", labPath, http.StatusForbidden, "forbidden"},
		{"", labPath, http.StatusUnauthorized, "unauthenticated"},
		{"nobody", labPath, http.StatusNotFound, "not_found"},
		{"alice", labPath + "?limit=0", http.StatusBadRequest, "bad_request"},
		{"alice", labPath + "?cursor=x", http.StatusBadRequest, "bad_cursor"},
		{"alice", "/_kigumi/cap/registry.v1/repositories/default/elsewhere/tags", http.StatusNotFound, "no_registry"},
		{"alice", "/_kigumi/cap/registry.v1/repositories/default/on-ecr/tags", http.StatusNotFound, "no_registry"},
		{"alice", "/_kigumi/cap/registry.v1/repositories/default/gone/tags", http.StatusNotFound, "not_found"},
	} {
		rec := g.do("GET", c.path, c.who, nil, "")
		if rec.Code != c.code || !strings.Contains(rec.Body.String(), `"`+c.errCode+`"`) {
			t.Errorf("%s %s: %d %s, want %d %s", c.who, c.path, rec.Code, rec.Body, c.code, c.errCode)
		}
	}
}

func TestTagsRefused(t *testing.T) {
	g, f, _ := tagRig(t)
	dir := secretsDir(t, map[string]string{"lab-read": "wrong"})
	g.configure(fmt.Sprintf(`{"secretsDir": %q, "registries": [{"id": "lab", "type": "distribution", "host": %q, "read": {"source": "token", "token": {"file": "lab-read"}}, "caFile": %q}]}`, dir, f.host(), f.caFile(t)))
	rec := g.do("GET", labPath, "alice", nil, "")
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "registry_error") || strings.Contains(rec.Body.String(), "wrong") {
		t.Fatalf("a refused read: %d %s", rec.Code, rec.Body)
	}
	// An untrusted certificate is a registry that can't be reached.
	g.configure(fmt.Sprintf(`{"secretsDir": %q, "registries": [{"id": "lab", "type": "distribution", "host": %q, "read": {"source": "token", "token": {"file": "lab-read"}}}]}`, dir, f.host()))
	if rec := g.do("GET", labPath, "alice", nil, ""); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("untrusted: %d %s", rec.Code, rec.Body)
	}
}

func TestTagTabs(t *testing.T) {
	g, _, _ := tagRig(t)
	rec := g.do("GET", "/_kigumi/cap/catalog-entity-ui.v1/extensions", "", nil, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"registry-tags"`) || !strings.Contains(rec.Body.String(), `"types":["oci"]`) {
		t.Fatalf("extensions: %d %s", rec.Code, rec.Body)
	}
	presence := func(ref, who string) string {
		rec := g.do("GET", "/_kigumi/cap/catalog-entity-ui.v1/presence?entity="+ref, who, nil, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("presence of %s as %s: %d %s", ref, who, rec.Code, rec.Body)
		}
		return rec.Body.String()
	}
	for _, c := range []struct{ ref, who, want string }{
		{labRef, "alice", `"tags":{"present":true}`},
		{labRef, "bob", `"tags":{"present":false}`},
		{"repository:default/on-ecr", "alice", `"tags":{"present":false}`},
		{"repository:default/elsewhere", "alice", `"tags":{"present":false}`},
		{appRef, "alice", `"entity-images":{"present":true}`},
		{appRef, "bob", `"entity-images":{"present":false}`},
	} {
		if got := presence(c.ref, c.who); !strings.Contains(got, c.want) {
			t.Errorf("presence of %s as %s: %s, want %s", c.ref, c.who, got, c.want)
		}
	}

	// The tabs' own API.
	rec = g.do("GET", "/api/registry/images?entity="+appRef, "alice", nil, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ref":"`+labRef+`"`) || strings.Contains(rec.Body.String(), "on-ecr") {
		t.Fatalf("images: %d %s", rec.Code, rec.Body)
	}
	if rec := g.do("GET", "/api/registry/images?entity="+appRef, "bob", nil, ""); !strings.Contains(rec.Body.String(), `"items":[]`) {
		t.Errorf("images as bob: %s", rec.Body)
	}
	if rec := g.do("GET", "/api/registry/images?entity=nope", "alice", nil, ""); rec.Code != http.StatusBadRequest {
		t.Errorf("bad entity: %d", rec.Code)
	}
	rec = g.do("GET", "/api/registry/tags?ref="+labRef+"&limit=1", "alice", nil, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"name":"v1.10.0"`) {
		t.Fatalf("own tags: %d %s", rec.Code, rec.Body)
	}
	if rec := g.do("GET", "/api/registry/tags?ref=bad", "alice", nil, ""); rec.Code != http.StatusBadRequest {
		t.Errorf("bad ref: %d", rec.Code)
	}
	if rec := g.do("GET", "/api/registry/openapi.yml", "", nil, ""); rec.Code != http.StatusOK {
		t.Errorf("openapi: %d", rec.Code)
	}
	if rec := g.do("GET", "/registry/assets/tab.js", "", nil, ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "registry-tags") {
		t.Errorf("tab module: %d", rec.Code)
	}
}

func TestByVersion(t *testing.T) {
	in := []string{"latest", "1.0.0", "v2.0.0", "1.0.0-rc.10", "1.0.0-rc.2", "1.0.0-alpha", "main", "10.0", "2.0.0-rc.1"}
	slices.SortFunc(in, byVersion)
	want := []string{"10.0", "v2.0.0", "2.0.0-rc.1", "1.0.0", "1.0.0-rc.10", "1.0.0-rc.2", "1.0.0-alpha", "latest", "main"}
	if !slices.Equal(in, want) {
		t.Errorf("got %v, want %v", in, want)
	}
}

func TestReadConfig(t *testing.T) {
	for _, cfg := range []string{
		`{"registries": [{"id": "a", "type": "harbor", "host": "h.example.com", "read": {"source": "token", "token": {"file": "x"}}}]}`,
		`{"secretsDir": "/s", "registries": [{"id": "a", "type": "harbor", "host": "h.example.com", "read": {"source": "token", "token": {"file": "../x"}}}]}`,
		`{"secretsDir": "/s", "registries": [{"id": "a", "type": "harbor", "host": "h.example.com", "read": {"source": "token"}}]}`,
		`{"secretsDir": "/s", "registries": [{"id": "a", "type": "harbor", "host": "h.example.com", "read": {"source": "token", "token": {}}}]}`,
		`{"secretsDir": "/s", "registries": [{"id": "a", "type": "harbor", "host": "h.example.com", "read": {"token": {"file": "x"}}}]}`,
		`{"registries": [{"id": "a", "type": "harbor", "host": "h.example.com", "read": {"source": "vault"}}]}`,
		`{"secretsDir": "/s", "registries": [{"id": "a", "type": "ecr", "host": "1.dkr.ecr.eu-west-1.amazonaws.com", "read": {"source": "token", "token": {"file": "x"}}}]}`,
		`{"registries": [{"id": "a", "type": "harbor", "host": "h.example.com", "read": {"source": "aws", "aws": {}}}]}`,
		`{"registries": [{"id": "a", "type": "ecr", "host": "1.dkr.ecr.eu-west-1.amazonaws.com", "read": {"source": "aws"}}]}`,
		`{"secretsDir": "/s", "registries": [{"id": "a", "type": "ecr", "host": "1.dkr.ecr.eu-west-1.amazonaws.com", "read": {"source": "aws", "aws": {}, "token": {"file": "x"}}}]}`,
		`{"registries": [{"id": "a", "type": "ecr", "host": "1.dkr.ecr.eu-west-1.amazonaws.com", "read": {"source": "aws", "aws": {"roleArn": "arn:aws:iam::1:user/x"}}}]}`,
		`{"registries": [{"id": "a", "type": "ecr", "host": "1.dkr.ecr.eu-west-1.amazonaws.com", "read": {"source": "aws", "aws": {"externalId": "abc"}}}]}`,
		`{"registries": [{"id": "a", "type": "ecr", "host": "1.dkr.ecr.eu-west-1.amazonaws.com", "read": {"source": "aws", "aws": {"roleArn": "arn:aws:iam::123456789012:role/r", "externalId": "x"}}}]}`,
		`{"registries": [{"id": "a", "type": "harbor", "host": "h.example.com", "title": "` + strings.Repeat("x", 101) + `"}]}`,
		`{"repositoryTabs": {}}`,
	} {
		if _, err := parseConfig([]byte(cfg)); err == nil {
			t.Errorf("took %s", cfg)
		}
	}
	c, err := parseConfig([]byte(`{"registries": [{"id": "g", "type": "ghcr"}]}`))
	if err != nil || c.Registries["g"].Title != "GitHub Container Registry" {
		t.Errorf("default title: %v %+v", err, c)
	}
}
