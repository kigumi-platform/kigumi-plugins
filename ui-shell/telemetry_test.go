package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// TestTelemetryBundle keeps web/telemetry.js what telemetry/ builds: built
// from today's src/telemetry.js and package-lock.json (make telemetry
// rebuilds it), every bundled package at the version the lock file pins,
// and every direct dependency pinned to an exact version, so a build is
// the same wherever it runs.
func TestTelemetryBundle(t *testing.T) {
	bundle, err := os.ReadFile("web/telemetry.js")
	if err != nil {
		t.Fatal(err)
	}
	src, err := os.ReadFile("telemetry/src/telemetry.js")
	if err != nil {
		t.Fatal(err)
	}
	lockData, err := os.ReadFile("telemetry/package-lock.json")
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.New()
	h.Write(src)
	h.Write(lockData)
	want := hex.EncodeToString(h.Sum(nil))
	m := regexp.MustCompile(`(?m)^// Source sha256: ([0-9a-f]{64}) `).FindSubmatch(bundle)
	if m == nil || string(m[1]) != want {
		t.Fatalf("web/telemetry.js was not built from today's telemetry/src and package-lock.json: run make telemetry")
	}

	var lock struct {
		Packages map[string]struct {
			Version string `json:"version"`
			License string `json:"license"`
		} `json:"packages"`
	}
	if err := json.Unmarshal(lockData, &lock); err != nil {
		t.Fatal(err)
	}
	listed := regexp.MustCompile(`(?m)^//   ((?:@[^/@\s]+/)?[^@\s]+)@(\S+)$`).FindAllSubmatch(bundle, -1)
	if len(listed) == 0 {
		t.Fatal("web/telemetry.js lists no bundled packages")
	}
	var names []string
	for _, l := range listed {
		name, version := string(l[1]), string(l[2])
		names = append(names, name)
		p, ok := lock.Packages["node_modules/"+name]
		if !ok || p.Version != version {
			t.Errorf("bundled %s@%s, package-lock.json pins %q", name, version, p.Version)
		}
		if p.License != "Apache-2.0" {
			t.Errorf("%s is %s; web/LICENSE-telemetry covers Apache-2.0 only", name, p.License)
		}
	}
	for _, want := range []string{"@opentelemetry/sdk-trace", "@opentelemetry/instrumentation-fetch", "web-vitals"} {
		if !slices.Contains(names, want) {
			t.Errorf("web/telemetry.js does not bundle %s", want)
		}
	}

	pkgData, err := os.ReadFile("telemetry/package.json")
	if err != nil {
		t.Fatal(err)
	}
	var pkg struct {
		Dependencies    map[string]string `json:"dependencies"`
		DevDependencies map[string]string `json:"devDependencies"`
	}
	if err := json.Unmarshal(pkgData, &pkg); err != nil {
		t.Fatal(err)
	}
	exact := regexp.MustCompile(`^\d+\.\d+\.\d+$`)
	for _, deps := range []map[string]string{pkg.Dependencies, pkg.DevDependencies} {
		for name, v := range deps {
			if !exact.MatchString(v) {
				t.Errorf("telemetry/package.json: %s is %q, want an exact version", name, v)
			}
		}
	}
}

// TestTelemetryServed: the shell serves the bundle beside shell.js, which
// loads it from there.
func TestTelemetryServed(t *testing.T) {
	set, err := render(config{})
	if err != nil {
		t.Fatal(err)
	}
	a := (*set)["telemetry.js"]
	if a == nil || !strings.HasPrefix(a.contentType, "text/javascript") {
		t.Fatalf("telemetry.js not served as a script: %+v", a)
	}
	if !strings.Contains(string((*set)["shell.js"].body), `import("/_kigumi/ui/telemetry.js")`) {
		t.Error("shell.js does not load /_kigumi/ui/telemetry.js")
	}
}
