package main

import (
	"net/http"
	"os"
	"testing"
)

func payload(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func mustRegistry(t *testing.T, c registryConfig) *registry {
	t.Helper()
	r, err := newRegistry(c)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// Each registry's webhook is the pushes it tells of: by digest alone, a
// blob or another kind of event is none.
func TestParse(t *testing.T) {
	type want struct{ url, tag, digest, actor string }
	for _, c := range []struct {
		cfg    registryConfig
		file   string
		header http.Header
		want   []want
	}{
		{registryConfig{ID: "harbor", Type: typeHarbor, Host: "harbor.example.com"}, "harbor-push.json", nil,
			[]want{{"oci://harbor.example.com/payments/api", "v1.4.0", "sha256:a1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d7e8f90", "robot$ci"}}},
		{registryConfig{ID: "harbor", Type: typeHarbor, Host: "harbor.example.com"}, "harbor-scan.json", nil, nil},
		{registryConfig{ID: "ghcr", Type: typeGHCR}, "ghcr-package.json", http.Header{"X-Github-Event": {"package"}},
			[]want{{"oci://ghcr.io/acme/api", "v2.0.1", "sha256:0f1e2d3c4b5a69788796a5b4c3d2e1f00f1e2d3c4b5a69788796a5b4c3d2e1f0", "octocat"}}},
		{registryConfig{ID: "ghcr", Type: typeGHCR}, "ghcr-package.json", http.Header{"X-Github-Event": {"ping"}}, nil},
		{registryConfig{ID: "hub", Type: typeDockerHub}, "dockerhub-push.json", nil,
			[]want{{"oci://docker.io/acme/api", "latest", "", "acmebot"}}},
		{registryConfig{ID: "quay", Type: typeQuay}, "quay-push.json", nil,
			[]want{{"oci://quay.io/acme/api", "v3.1.0", "", ""}, {"oci://quay.io/acme/api", "latest", "", ""}}},
		{registryConfig{ID: "acr", Type: typeACR, Host: "acme.azurecr.io"}, "acr-push.json", nil,
			[]want{{"oci://acme.azurecr.io/payments/api", "v1", "sha256:80f0d5c8786bb9e621a45ece0db56d11cdc624ad20da9fe62e9d25490f331d7d", ""}}},
		{registryConfig{ID: "zot", Type: typeDistribution, Host: "registry.example.com:5000"}, "distribution-push.json", nil,
			[]want{{"oci://registry.example.com:5000/payments/api", "v5.0.0", "sha256:1c2d3e4f5a6b7c8d9e0f1a2b3c4d5e6f1c2d3e4f5a6b7c8d9e0f1a2b3c4d5e6f", "ci"}}},
		{registryConfig{ID: "ecr", Type: typeECR, Host: "123456789012.dkr.ecr.eu-west-1.amazonaws.com"}, "ecr-push.json", nil,
			[]want{{"oci://123456789012.dkr.ecr.eu-west-1.amazonaws.com/payments/api", "v7", "sha256:7f5b2640fe6fb4f46592dfd3410c4a79dac4f89e4782432e0378abcd12345678", ""}}},
		// Another account's event is not this registry's.
		{registryConfig{ID: "ecr", Type: typeECR, Host: "999999999999.dkr.ecr.eu-west-1.amazonaws.com"}, "ecr-push.json", nil, nil},
		{registryConfig{ID: "jf", Type: typeArtifactory, Host: "acme.jfrog.io"}, "artifactory-push.json", nil,
			[]want{{"oci://acme.jfrog.io/docker-local/api", "v9", "sha256:2e3f4a5b6c7d8e9f0a1b2c3d4e5f6a7b2e3f4a5b6c7d8e9f0a1b2c3d4e5f6a7b", "ci-bot"}}},
	} {
		r := mustRegistry(t, c.cfg)
		got, err := parse(r, c.header, payload(t, c.file))
		if c.want == nil {
			if err != errIgnored {
				t.Errorf("%s %s: %v %v, want ignored", c.cfg.Type, c.file, got, err)
			}
			continue
		}
		if err != nil || len(got) != len(c.want) {
			t.Errorf("%s: %v %v", c.file, got, err)
			continue
		}
		for i, w := range c.want {
			g := got[i]
			login := ""
			if g.Actor != nil {
				login = g.Actor.Login
			}
			if g.URL != w.url || g.Tag != w.tag || g.Digest != w.digest || login != w.actor || g.Registry != c.cfg.ID || g.DeliveryID == "" {
				t.Errorf("%s [%d]: %+v, want %+v", c.file, i, g, w)
			}
		}
		if len(got) > 1 && got[0].DeliveryID == got[1].DeliveryID {
			t.Errorf("%s: pushes of one delivery share an id", c.file)
		}
	}
	if _, err := parse(mustRegistry(t, registryConfig{ID: "h", Type: typeHarbor, Host: "h.example.com"}), nil, []byte("not json")); err == nil || err == errIgnored {
		t.Errorf("not json: %v", err)
	}
	// A name the distribution spec doesn't take is no push.
	bad := []byte(`{"type":"PUSH_ARTIFACT","event_data":{"resources":[{"tag":"v1"}],"repository":{"repo_full_name":"../etc"}}}`)
	if _, err := parse(mustRegistry(t, registryConfig{ID: "h", Type: typeHarbor, Host: "h.example.com"}), nil, bad); err != errIgnored {
		t.Errorf("bad path: %v", err)
	}
}
