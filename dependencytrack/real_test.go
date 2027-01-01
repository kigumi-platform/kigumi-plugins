package main

import (
	"os"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/toolprojects"
)

// TestRealDependencyTrack reads a project of a real Dependency-Track: what
// the fake one answers is only what two versions did. Give an API key that
// can only view, and a version with vulnerabilities and policy violations.
func TestRealDependencyTrack(t *testing.T) {
	env := func(name string) string { return os.Getenv("KIGUMI_TEST_DEPENDENCYTRACK_" + name) }
	url, key, name, version := env("URL"), env("KEY_FILE"), env("PROJECT"), env("VERSION")
	if url == "" || key == "" || name == "" || version == "" {
		t.Skip("KIGUMI_TEST_DEPENDENCYTRACK_URL, _KEY_FILE, _PROJECT and _VERSION are not set")
	}
	api, err := toolprojects.NewClient(url, key, "")
	if err != nil {
		t.Fatal(err)
	}
	v := &trackServer{api: api, public: url, policies: true, findings: true}
	ctx := t.Context()
	newest, err := v.newest(ctx, name)
	if err != nil || len(newest) == 0 {
		t.Fatal(newest, err)
	}
	p := &reading{v: v, newest: newest, out: &snapshot{Name: name, Entities: map[string]*runs{}, Versions: map[string]*release{}}, asked: map[string]*release{}}
	for _, asked := range []string{version, otherName(version)} {
		r, err := p.version(ctx, asked)
		if err != nil || r == nil {
			t.Fatal(asked, r, err)
		}
		if r.UploadedAt.IsZero() || r.AnalyzedAt.IsZero() || r.Components == 0 || len(r.Violations) == 0 || len(r.Findings) == 0 {
			t.Errorf("misses parts: %+v", r)
		}
	}
	r := p.out.Versions[version]
	for _, x := range r.Violations {
		if x.Policy == "" || x.Component == "" || x.Level == "" {
			t.Errorf("misses parts: %+v", x)
		}
		t.Logf("%+v", x)
	}
	for _, f := range r.Findings {
		if f.ID == "" || f.Package.Name == "" {
			t.Errorf("misses parts: %+v", f)
		}
		t.Log(f.Severity, f.ID, f.Package, f.Decision, f.Scores, f.URL)
	}
	t.Logf("%d components, %d out of date, container %v", r.Components, r.Outdated, r.Container)
	if k, err := v.latest(ctx, name, newest); err != nil || k == nil {
		t.Errorf("no latest version: %v", err)
	}
	if k, err := v.version(ctx, name, "0.0.0-not-there"); k != nil || err != nil {
		t.Errorf("a version that isn't there: %+v, %v", k, err)
	}
	if ps, err := v.newest(ctx, name+"-not-there"); len(ps) != 0 || err != nil {
		t.Errorf("a project that isn't there: %+v, %v", ps, err)
	}
}
