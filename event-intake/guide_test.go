package main

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// guideBlock is the YAML example of guides/events.md that has all of has,
// with the guide's names as the rig has them.
func guideBlock(t *testing.T, has ...string) string {
	t.Helper()
	b, err := os.ReadFile("../guides/events.md")
	if err != nil {
		t.Fatal(err)
	}
blocks:
	for _, m := range regexp.MustCompile("(?s)```yaml\n(.*?)```").FindAllStringSubmatch(string(b), -1) {
		for _, h := range has {
			if !strings.Contains(m[1], h) {
				continue blocks
			}
		}
		return strings.NewReplacer("owner: dev\n", "owner: group:default/dev\n", "serviceAccount: dev-ci\n", "serviceAccount: serviceaccount:default/ci-dev\n",
			"{name: ", "{namespace: default, name: ").Replace(m[1])
	}
	t.Fatalf("guides/events.md has no example with %q", has)
	return ""
}

func yamlJSON(t *testing.T, doc string) string {
	t.Helper()
	var v map[string]any
	if err := yaml.Unmarshal([]byte(doc), &v); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The guide's incoming webhooks take what the tools send: GitHub's own
// sample of a workflow_run webhook, cut to what matters, and a request the
// guide's Sensor made in Argo Events 1.9.
func TestGuideWebhooks(t *testing.T) {
	g := hookRig(t, yamlJSON(t, guideBlock(t, "kind: IncomingWebhook", "name: github")), yamlJSON(t, guideBlock(t, "kind: IncomingWebhook", "name: argo")))
	dir := filepath.Join(g.dir, "secrets", "default", "dev")
	for name, v := range map[string]string{"github-hook": ghSecret, "argo-hook": "argo-token"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(v), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile("testdata/github-workflow-run.json")
	if err != nil {
		t.Fatal(err)
	}
	run := strings.ReplaceAll(string(raw), "octo-repo\"", "receipts\"")
	const base = "/_kigumi/cap/cdevents.v1/hooks/default/"
	if code := g.deliver(base+"github", http.Header{"X-Github-Event": {"workflow_run"}, "X-Github-Delivery": {"d-1"},
		"X-Hub-Signature-256": {ghSign(ghSecret, run)}}, run); code != http.StatusAccepted {
		t.Errorf("GitHub: %d", code)
	}
	argo := `{"id":"a70366eb2bea4e34a593d2a7343cfa29","service":"receipts","env":"production"}`
	for _, want := range []int{http.StatusAccepted, http.StatusOK} { // sent again, it is a duplicate
		if code := g.deliver(base+"argo", http.Header{"X-Argo-Token": {"argo-token"}}, argo); code != want {
			t.Errorf("Argo Events: %d, want %d", code, want)
		}
	}
	evs := g.published(2)
	if d := evs[0]["data"].(map[string]any); evs[0]["subject"] != receipts || d["outcome"] != "success" || d["name"] != "CI" {
		t.Errorf("GitHub: %v", evs[0])
	}
	if d := evs[1]["data"].(map[string]any); evs[1]["type"] != "cdevents.service.deployed.v1" || evs[1]["subject"] != receipts || d["environment"] != "production" {
		t.Errorf("Argo Events: %v", evs[1])
	}
}

// Argo Events uses retryStrategy only with atLeastOnce: without it, an
// event is lost when kigumi can't take it at once.
func TestGuideSensorRetries(t *testing.T) {
	var s struct {
		Spec struct {
			Triggers []struct {
				AtLeastOnce   bool           `yaml:"atLeastOnce"`
				RetryStrategy map[string]any `yaml:"retryStrategy"`
			} `yaml:"triggers"`
		} `yaml:"spec"`
	}
	if err := yaml.Unmarshal([]byte(guideBlock(t, "kind: Sensor")), &s); err != nil {
		t.Fatal(err)
	}
	if len(s.Spec.Triggers) != 1 || !s.Spec.Triggers[0].AtLeastOnce || s.Spec.Triggers[0].RetryStrategy == nil {
		t.Errorf("%+v", s.Spec)
	}
}

// The guide's CI job sends an event kigumi takes, run as a shell runs it
// with stand-ins for kigumi and curl.
func TestGuideJob(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("needs jq, as the job does")
	}
	var job struct {
		Steps []struct {
			Name string `yaml:"name"`
			Run  string `yaml:"run"`
		} `yaml:"steps"`
	}
	if err := yaml.Unmarshal([]byte(guideBlock(t, "id-token: write")), &job); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for name, script := range map[string]string{"kigumi": "echo job-token", "curl": `echo "$@" > "$OUT.args"; cat > "$OUT"`} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	out := filepath.Join(dir, "sent")
	cmd := exec.Command("sh", "-ec", job.Steps[len(job.Steps)-1].Run)
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "OUT="+out, "KIGUMI=https://kigumi.example.com",
		"GITHUB_RUN_ID=1", "GITHUB_RUN_ATTEMPT=1", "GITHUB_REPOSITORY=acme/receipts")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, b)
	}
	args, _ := os.ReadFile(out + ".args")
	if !strings.Contains(string(args), "Bearer job-token") || !strings.Contains(string(args), "/api/_cap/cdevents.v1/events") {
		t.Errorf("curl %s", args)
	}
	body, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	g := newRig(t)
	if rec := g.send("ci-dev", "application/json", string(body)); rec.Code != http.StatusAccepted {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if e := g.published(1)[0]; e["subject"] != receipts || e["data"].(map[string]any)["environment"] != "production" {
		t.Errorf("%v", e)
	}
}
