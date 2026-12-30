package imageref

import (
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	d := "sha256:" + strings.Repeat("ab", 32)
	for in, want := range map[string]string{
		"nginx":                                "docker.io/library/nginx",
		"nginx:1.28":                           "docker.io/library/nginx:1.28",
		"acme/api":                             "docker.io/acme/api",
		"docker.io/nginx:1":                    "docker.io/library/nginx:1",
		"index.docker.io/library/nginx":        "docker.io/library/nginx",
		"ghcr.io/acme/receipts:1.4.2@" + d:     "ghcr.io/acme/receipts:1.4.2@" + d,
		"localhost/app":                        "localhost/app",
		"127.0.0.1:8097/acme/receipts:v1":      "127.0.0.1:8097/acme/receipts:v1",
		"registry.example.com:5000/a/b/c@" + d: "registry.example.com:5000/a/b/c@" + d,
		"oci://GHCR.io/acme/x":                 "ghcr.io/acme/x",
	} {
		r, err := Parse(in)
		if err != nil || r.String() != want {
			t.Errorf("Parse(%q) = %q, %v; want %q", in, r, err, want)
		}
	}
	for _, in := range []string{"", ":", "@", "UPPER/case", "a b", "x:" + strings.Repeat("t", 129), "x@sha256:12", "x@md5:" + strings.Repeat("a", 32), "https://example.com/x", "ghcr.io/", "a//b", strings.Repeat("a", 700)} {
		if r, err := Parse(in); err == nil {
			t.Errorf("Parse(%q) = %q, want an error", in, r)
		}
	}
	r, _ := Parse("nginx:1@" + d)
	if r.Tagged() != "docker.io/library/nginx:1" || r.Pinned() != "docker.io/library/nginx@"+d {
		t.Errorf("tagged %q, pinned %q", r.Tagged(), r.Pinned())
	}
}
