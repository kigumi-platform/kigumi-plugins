package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestParseImage(t *testing.T) {
	for in, want := range map[string]image{
		"nginx":                       {repo: "nginx"},
		"nginx:1.27":                  {"nginx", "1.27", ""},
		"localhost:5000/a/b":          {repo: "localhost:5000/a/b"},
		"localhost:5000/a/b:1":        {"localhost:5000/a/b", "1", ""},
		"ghcr.io/a/b:1@sha256:" + sum: {"ghcr.io/a/b", "1", "sha256:" + sum},
		"ghcr.io/a/b@sha256:" + sum:   {"ghcr.io/a/b", "", "sha256:" + sum},
	} {
		if got := parseImage(in); got != want {
			t.Errorf("%s: %+v", in, got)
		}
	}
}

const sum = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestVersions(t *testing.T) {
	n := naming{from: versionImage, names: []string{"receipts-prod", "receipts"}}
	for _, c := range []struct {
		what      string
		n         naming
		images    []string
		synced    string // the newest sync, and one before it
		live, old string
	}{
		{"one image", n, []string{"acme/anything:1.4.2"}, `{"revision": "` + sha1 + `"}`, "1.4.2", "1111111"},
		{"a sidecar", n, []string{"envoy:9", "acme/receipts:1.4.2"}, `{"revision": "` + sha1 + `"}`, "1.4.2", "1111111"},
		{"none is told apart", n, []string{"envoy:9", "acme/other:1.4.2"}, `{"revision": "` + sha1 + `"}`, "1111111", "1111111"},
		{"a rollout", n, []string{"acme/receipts:1.4.2", "acme/receipts:1.5.0"}, `{"revision": "` + sha1 + `"}`, "1.4.2, 1.5.0", "1111111"},
		{"a digest", n, []string{"acme/receipts@sha256:" + sum}, `{"revision": "` + sha1 + `"}`, "sha256:0123456789ab", "1111111"},
		{"the rule's image", naming{from: versionImage, image: "*/receipts-server"}, []string{"acme/receipts:1", "acme/receipts-server:2"}, `{"revision": "` + sha1 + `"}`, "2", "1111111"},
		{"kustomize", n, []string{"acme/receipts:1.4.2"}, `{"revision": "` + sha1 + `", "source": {"path": "x", "kustomize": {"images": ["old=acme/receipts:1.4.1", "envoy=envoy"]}}}`, "1.4.2", "1.4.1"},
		{"helm parameter", n, []string{"acme/receipts:1.4.2"}, `{"revision": "` + sha1 + `", "source": {"path": "x", "helm": {"parameters": [{"name": "image.tag", "value": "1.4.1"}, {"name": "x", "value": "y"}]}}}`, "1.4.2", "1.4.1"},
		{"a chart, and its image", n, []string{"redis:8.2"}, `{"revision": "20.1.3", "source": {"chart": "redis"}}`, "8.2", "chart 20.1.3"},
		{"a chart of several images", n, []string{"a:1", "b:2"}, `{"revision": "20.1.3", "source": {"chart": "redis"}}`, "20.1.3", "20.1.3"},
		{"version chart", naming{from: versionChart}, []string{"redis:8.2"}, `{"revision": "20.1.3", "source": {"chart": "redis"}}`, "20.1.3", "20.1.3"},
		{"version revision", naming{from: versionRevision}, []string{"redis:8.2"}, `{"revision": "` + sha1 + `"}`, "1111111", "1111111"},
		{"several sources", naming{from: versionChart}, nil, `{"revisions": ["` + sha1 + `", "20.1.3"], "sources": [{"ref": "values"}, {"chart": "redis"}]}`, "20.1.3", "20.1.3"},
		{"nothing known", n, nil, `{}`, "unknown", "unknown"},
	} {
		var s synced
		if err := json.Unmarshal([]byte(c.synced), &s); err != nil {
			t.Fatal(err)
		}
		a := &application{}
		a.Status.Summary.Images = c.images
		live, byImage := c.n.live(a, &s)
		if old := c.n.recorded(&s, byImage); live != c.live || old != c.old {
			t.Errorf("%s: %q before %q, want %q before %q", c.what, live, old, c.live, c.old)
		}
	}
}

func app(t *testing.T, status string) *application {
	t.Helper()
	a := &application{}
	if err := json.Unmarshal([]byte(`{"status": `+status+`}`), a); err != nil {
		t.Fatal(err)
	}
	return a
}

// The last operation is a deployment while it goes or when it failed; one
// that succeeded is in the history, and one of some resources is none.
func TestOperation(t *testing.T) {
	const hist = `"history": [{"id": 1, "revision": "` + sha1 + `", "deployedAt": "2026-12-01T10:00:00Z"}]`
	op := func(phase, sync string) string {
		return `"operationState": {"phase": "` + phase + `", "startedAt": "2026-12-03T10:00:00Z", "finishedAt": "2026-12-03T10:01:00Z", "operation": ` + sync + `}`
	}
	const sync = `{"sync": {"revision": "` + sha2 + `"}}`
	n := naming{from: versionRevision}
	for _, c := range []struct{ what, status, items, current string }{
		{"running", `{` + hist + `,` + op("Running", sync) + `}`, "o1796292000 2222222 in_progress -; h1 1111111 succeeded -", "h1"},
		{"stopping", `{` + hist + `,` + op("Terminating", sync) + `}`, "o1796292000 2222222 in_progress -; h1 1111111 succeeded -", "h1"},
		{"error", `{` + hist + `,` + op("Error", sync) + `}`, "o1796292000 2222222 failed -; h1 1111111 succeeded -", "h1"},
		{"succeeded", `{` + hist + `,` + op("Succeeded", sync) + `}`, "h1 1111111 succeeded -", "h1"},
		{"no history kept", `{` + op("Succeeded", sync) + `}`, "o1796292000 2222222 succeeded -", "o1796292000"},
		{"trying again", `{` + strings.Replace(op("Running", sync), `"phase"`, `"message": "it failed. Retrying\nmore", "phase"`, 1) + `}`, "o1796292000 2222222 in_progress -", ""},
		{"dry run", `{` + hist + `,` + op("Running", `{"sync": {"dryRun": true}}`) + `}`, "h1 1111111 succeeded -", "h1"},
		{"some resources", `{` + hist + `,` + op("Failed", `{"sync": {"resources": [{}]}}`) + `}`, "h1 1111111 succeeded -", "h1"},
		{"no sync", `{` + op("Running", `{}`) + `}`, "", ""},
		{"never synced", `{}`, "", ""},
	} {
		items, current := history(app(t, c.status), n)
		cur := ""
		if current != nil {
			cur = current.ID
		}
		if line(items) != c.items || cur != c.current {
			t.Errorf("%s: %s, live %s", c.what, line(items), cur)
		}
		if c.what == "trying again" && items[0].Message != "it failed. Retrying" {
			t.Errorf("why it tries again: %q", items[0].Message)
		}
	}
}

func TestHealth(t *testing.T) {
	for in, want := range map[string]status{
		"Healthy": {"healthy", ""}, "Progressing": {"progressing", ""}, "Suspended": {"progressing", "Paused"}, "Degraded": {"degraded", ""},
		"Missing": {"degraded", "Some resources are missing from the cluster"}, "Unknown": {"unknown", ""}, "": {"unknown", ""}, "New": {"unknown", ""},
	} {
		if got := healthOf(app(t, `{"health": {"status": "`+in+`"}}`)); *got != want {
			t.Errorf("%s: %+v", in, *got)
		}
	}
}

// Out of sync tells apart a revision nobody deployed yet and a cluster
// changed by hand.
func TestSync(t *testing.T) {
	const hist = `"history": [{"id": 9, "revision": "` + sha1 + `", "deployedAt": "2026-12-02T10:00:00Z", "source": {"path": "x"}}, {"id": 8, "revision": "` + sha2 + `", "deployedAt": "2026-12-01T10:00:00Z"}]`
	const byHand = ""
	n := naming{from: versionImage}
	for _, c := range []struct {
		what, status string
		want         status
	}{
		{"synced", `{` + hist + `, "sync": {"status": "Synced", "revision": "` + sha3 + `"}}`, status{Status: "synced"}},
		{"git is ahead", `{` + hist + `, "sync": {"status": "OutOfSync", "revision": "` + sha3 + `", "comparedTo": {"source": {"path": "x"}}}}`, status{"out_of_sync", "Not deployed yet: 3333333"}},
		{"by hand", `{` + hist + `, "sync": {"status": "OutOfSync", "revision": "` + sha1 + `", "comparedTo": {"source": {"path": "x"}}}}`, status{"out_of_sync", byHand}},
		{"a new tag at the same commit", `{` + hist + `, "sync": {"status": "OutOfSync", "revision": "` + sha1 + `", "comparedTo": {"source": {"path": "x", "kustomize": {"images": ["acme/x:1.5.0"]}}}}}`, status{"out_of_sync", "Not deployed yet: 1.5.0"}},
		{"a newer chart", `{"history": [{"id": 1, "revision": "6.7.0", "deployedAt": "2026-12-02T10:00:00Z", "source": {"chart": "x"}}], "sync": {"status": "OutOfSync", "revision": "6.7.1", "comparedTo": {"source": {"chart": "x"}}}}`, status{"out_of_sync", "Not deployed yet: chart 6.7.1"}},
		{"several sources", `{"history": [{"id": 1, "revisions": ["` + sha1 + `", "6.7.0"], "deployedAt": "2026-12-02T10:00:00Z", "sources": [{"ref": "v"}, {"chart": "x"}]}], "sync": {"status": "OutOfSync", "revisions": ["` + sha2 + `", "6.7.0"], "comparedTo": {"sources": [{"ref": "v"}, {"chart": "x"}]}}}`, status{"out_of_sync", "Not deployed yet: 2222222"}},
		{"never deployed", `{"sync": {"status": "OutOfSync", "revision": "` + sha1 + `"}}`, status{"out_of_sync", byHand}},
		{"unknown", `{}`, status{Status: "unknown"}},
	} {
		if got := syncOf(app(t, c.status), n); *got != c.want {
			t.Errorf("%s: %+v", c.what, *got)
		}
	}
}

// What is live has its images, in full names and once; what went before has
// none, as Argo CD doesn't keep them.
func TestImages(t *testing.T) {
	d := "sha256:" + strings.Repeat("ab", 32)
	a := app(t, `{"summary": {"images": ["nginx:1.28", "docker.io/library/nginx:1.28", "ghcr.io/acme/receipts:1.5.0@`+d+`", "$(IMAGE)"]},
		"history": [{"id": 1, "revision": "a", "deployedAt": "2026-12-01T10:00:00Z"}, {"id": 2, "revision": "b", "deployedAt": "2026-12-02T10:00:00Z"}]}`)
	items, current := history(a, naming{from: versionImage})
	want := []ranImage{{Image: "docker.io/library/nginx:1.28"}, {Image: "ghcr.io/acme/receipts:1.5.0", Digest: d}}
	if !slices.Equal(current.Images, want) || !slices.Equal(items[0].Images, want) || items[1].Images != nil {
		t.Errorf("live %v, items %v and %v, want %v and none", current.Images, items[0].Images, items[1].Images, want)
	}
}
