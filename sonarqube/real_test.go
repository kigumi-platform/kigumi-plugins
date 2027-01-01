package main

import (
	"os"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/toolprojects"
)

// TestRealSonarQube reads a project of a real SonarQube: what the fake one
// answers is only what one version did. Give a token that can only browse
// the project, which has security issues and a quality gate.
func TestRealSonarQube(t *testing.T) {
	url, token, project := os.Getenv("KIGUMI_TEST_SONARQUBE_URL"), os.Getenv("KIGUMI_TEST_SONARQUBE_TOKEN_FILE"), os.Getenv("KIGUMI_TEST_SONARQUBE_PROJECT")
	if url == "" || token == "" || project == "" {
		t.Skip("KIGUMI_TEST_SONARQUBE_URL, KIGUMI_TEST_SONARQUBE_TOKEN_FILE and KIGUMI_TEST_SONARQUBE_PROJECT are not set")
	}
	api, err := toolprojects.NewClient(url, token, "")
	if err != nil {
		t.Fatal(err)
	}
	c := &client{api: api, org: os.Getenv("KIGUMI_TEST_SONARQUBE_ORGANIZATION")}
	v := &sonarServer{public: url, client: c, withIssues: true, now: realNow}
	p, err := v.fetch(t.Context(), project)
	if err != nil || p == nil {
		t.Fatal(p, err)
	}
	if p.AnalyzedAt.IsZero() || p.Gate == nil || len(p.Gate.Conditions) == 0 || len(p.Findings) == 0 || p.Values["ncloc"] == "" {
		t.Errorf("misses parts: %+v", p)
	}
	if p.either("software_quality_reliability_rating", "reliability_rating") == nil || p.either("software_quality_maintainability_rating", "sqale_rating") == nil {
		t.Errorf("no ratings: %v", p.Values)
	}
	for _, f := range p.Findings {
		if f.Location == nil || f.Severity == "" || f.Title == "" {
			t.Errorf("misses parts: %+v", f)
		}
		t.Log(f.Kind, f.Severity, f.ID, f.Location, f.Title, f.Decision)
	}
	t.Logf("gate %+v, standard %v, token until %s", *p.Gate, p.Standard, c.expiry())
	if p, err := v.fetch(t.Context(), project+"-that-is-not-there"); p != nil || err != nil {
		t.Errorf("a project that isn't there: %+v, %v", p, err)
	}
	if f := os.Getenv("KIGUMI_TEST_SONARQUBE_FORBIDDEN"); f != "" {
		if p, err := v.fetch(t.Context(), f); p != nil || err != nil {
			t.Errorf("a project it can't read: %+v, %v", p, err)
		}
	}
}
