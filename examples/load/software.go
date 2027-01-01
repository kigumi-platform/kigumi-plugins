package main

import (
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// load-events is also what tells which software runs: every service has an
// image of its own, and every database a version.

// packages is how many pieces of software an image has, about as many as a
// small one from a public registry.
const packages = 150

// runtimes are what services run, by what their images' lists call it. Some
// are out of support in the dates the test uses.
var runtimes = []struct{ purl, version string }{
	{"pkg:generic/node", "18.20.4"}, {"pkg:generic/node", "24.2.0"}, {"pkg:generic/python", "3.9.21"}, {"pkg:generic/python", "3.13.1"},
	{"pkg:golang/stdlib", "1.24.6"}, {"pkg:golang/stdlib", "1.27.1"},
}

func hashed(s string) int {
	h := fnv.New32a()
	_, _ = io.WriteString(h, s)
	return int(h.Sum32() >> 1)
}

// imageOf is the image a service's instances run, with its digest: the one
// for all its environments.
func imageOf(instance string) (image, digest string) {
	name := instance[strings.LastIndexByte(instance, '/')+1:]
	for _, e := range envs {
		name = strings.TrimSuffix(name, "-"+e.name)
	}
	sum := sha256.Sum256([]byte(name))
	return "registry.example.com/corp/" + name, "sha256:" + hex.EncodeToString(sum[:])
}

type part struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	PURL    string `json:"purl"`
}

// softwareQuery is software-source.v1's answer.
func softwareQuery(w http.ResponseWriter, r *http.Request) {
	var in struct{ Images, Entities []string }
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	items := []any{}
	now := time.Now().UTC().Format(time.RFC3339)
	for _, i := range in.Images {
		run := runtimes[hashed(i)%len(runtimes)]
		parts := make([]part, 0, packages+1)
		parts = append(parts, part{run.purl[strings.LastIndexByte(run.purl, '/')+1:], run.version, run.purl + "@" + run.version})
		for n := range packages {
			name, version := fmt.Sprintf("package-%d", n), fmt.Sprintf("1.%d.0", hashed(i)%50)
			parts = append(parts, part{name, version, "pkg:npm/" + name + "@" + version})
		}
		items = append(items, map[string]any{"image": i, "os": map[string]any{"id": "debian", "version": "13"}, "software": parts, "method": "sbom", "tool": "load test", "observedAt": now})
	}
	for _, e := range in.Entities {
		if strings.HasPrefix(e, "resource:") {
			version := fmt.Sprintf("%d.4", 13+hashed(e)%5)
			items = append(items, map[string]any{"entity": e, "software": []part{{"postgresql", version, "pkg:generic/postgresql@" + version}}, "method": "metrics", "tool": "load test", "observedAt": now})
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
}

// problems is how many vulnerabilities a scanner finds in an image, of which
// one in 50 is critical.
const problems = 100

// problemQuery is security-source.v1's answer. The same vulnerabilities are
// in many images, as those of a common base image are.
func problemQuery(w http.ResponseWriter, r *http.Request) {
	var in struct{ Images, Entities []string }
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	items := []any{}
	now := time.Now().UTC().Format(time.RFC3339)
	for _, i := range in.Images {
		found := make([]any, 0, problems)
		for n := range problems {
			of := n*20 + hashed(i)%20 // one of 20 that are in this place
			severity := "medium"
			switch {
			case of%50 == 0:
				severity = "critical"
			case of%7 == 0:
				severity = "high"
			}
			id, name := fmt.Sprintf("CVE-2026-%d", 10000+of), fmt.Sprintf("package-%d", n)
			found = append(found, map[string]any{"key": id, "scan": "1", "kind": "vulnerability", "id": id, "title": "A made-up problem in " + name, "severity": severity,
				"package": map[string]any{"name": name, "version": "1.0.0", "purl": "pkg:npm/" + name + "@1.0.0", "fix": "1.0.1", "fixedIn": []string{"1.0.1"}}})
		}
		items = append(items, map[string]any{"image": i, "scans": []any{map[string]any{"id": "1", "tool": "load test", "kinds": []string{"vulnerability"}, "observedAt": now}}, "findings": found})
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
}

// problemsPolicy lets teams see the problems of what they own, as the
// security plugin's README has it.
const problemsPolicy = `apiVersion: rbac.kigumi/v1
kind: Policy
metadata: {name: security-problems-for-owners}
spec:
  rules:
    - effect: allow
      subjects: ["*"]
      permissions: [security.finding.read]
      resources: {types: [catalog-entity]}
      when: ownerDepth >= 0
`

// writeDates writes the support dates end-of-life is tested with to path, so
// that the load test needs no internet.
func writeDates(plugins, path string) error {
	f, err := os.Open(filepath.Join(plugins, "end-of-life", "testdata", "dates.json.gz"))
	if err != nil {
		return err
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	b, err := io.ReadAll(z)
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o600)
}
