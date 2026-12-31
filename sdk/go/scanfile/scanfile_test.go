package scanfile

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/findings"
)

// Parts of the made-up secrets of testdata, and of the code around them.
var planted = []string{"AKIA", "Z3MHB4XN", "hunter2", "Xk29dL", "aws_key ="}

func recorded(t testing.TB, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name+".json.gz"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func scanOf(t *testing.T, b []byte) (*File, Scan) {
	t.Helper()
	f, err := Read(b)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Scans) != 1 {
		t.Fatalf("%d scans", len(f.Scans))
	}
	return f, f.Scans[0]
}

func find(t *testing.T, s Scan, id string) findings.Finding {
	t.Helper()
	for _, f := range s.Findings {
		if f.ID == id {
			return f
		}
	}
	t.Fatalf("%s didn't find %s", s.Tool, id)
	return findings.Finding{}
}

func TestRecorded(t *testing.T) {
	const image = "sha256:2cf067cfed83d5ea958367df9f966191a942351a2df77d6f0193e162b5febfc0"
	for name, want := range map[string]struct {
		tool, version, subject string
		kinds                  []findings.Kind
		packages               bool
	}{
		"trivy.cdx":      {"trivy", "0.77.0", image, []findings.Kind{findings.Vulnerability}, true},
		"trivy.sarif":    {"Trivy", "0.77.0", image, []findings.Kind{findings.Vulnerability}, true},
		"grype.cdx":      {"grype", "0.124.0", "", []findings.Kind{findings.Vulnerability}, true},
		"grype.sarif":    {"grype", "0.124.0", "", []findings.Kind{findings.Vulnerability}, true},
		"semgrep.sarif":  {"Semgrep OSS", "1.189.0", "", []findings.Kind{findings.Code}, false},
		"gosec.sarif":    {"gosec", "dev", "", []findings.Kind{findings.Code}, false},
		"gitleaks.sarif": {"gitleaks", "8.0.0", "", []findings.Kind{findings.Secret}, false},
		"trivy-fs.sarif": {"Trivy", "0.77.0", "", []findings.Kind{findings.Configuration, findings.Secret}, false},
	} {
		t.Run(name, func(t *testing.T) {
			f, s := scanOf(t, recorded(t, name))
			if s.Tool != want.tool || s.Version != want.version || !slices.Equal(s.Kinds, want.kinds) || strings.Join(f.Subjects, " ") != want.subject || s.LeftOut != 0 {
				t.Errorf("%s %s %v of %v, %d left out", s.Tool, s.Version, s.Kinds, f.Subjects, s.LeftOut)
			}
			if len(s.Findings) == 0 {
				t.Fatal("found nothing")
			}
			for _, x := range s.Findings {
				if x.Title == "" || x.ID == "" || want.packages != (x.Package != nil) || want.packages == (x.Location != nil) {
					t.Errorf("%+v", x)
				}
				if x.Package != nil && (x.Package.Name == "" || x.Package.Version == "") {
					t.Errorf("%s: package %+v", x.ID, x.Package)
				}
			}
			b, err := json.Marshal(f)
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range planted {
				if strings.Contains(string(b), p) {
					t.Errorf("the file's secret or code got through: %s", p)
				}
			}
			// What a provider answers of it is all there.
			it := findings.Item{Entity: "component:default/a", Scans: []findings.Scan{{ID: "s", Tool: s.Tool, Kinds: s.Kinds, ObservedAt: time.Now()}}, Findings: slices.Clone(s.Findings)}
			for i := range it.Findings {
				it.Findings[i].Scan = "s"
			}
			if it.Tidy(); len(it.Findings) != len(s.Findings) {
				t.Errorf("%d of %d findings are left", len(it.Findings), len(s.Findings))
			}
		})
	}
}

// Grype names some by GitHub's id. Its CVE is what other tools and the
// public lists have.
func TestCVEFirst(t *testing.T) {
	_, s := scanOf(t, recorded(t, "grype.cdx"))
	f := find(t, s, "CVE-2025-64756")
	if !slices.Contains(f.Aliases, "GHSA-5j98-mcp5-4vw2") || f.Package.Name != "glob" || strings.Join(f.Package.FixedIn, " ") != "10.5.0" || f.Severity != findings.High {
		t.Errorf("%+v %+v", f, f.Package)
	}
	f = find(t, s, "CVE-2026-111497")
	if f.Severity != findings.Critical || strings.Join(f.Package.FixedIn, " ") != "11.0.0 22.23.4 24.22.1 26.12.1" || len(f.Scores) != 2 || f.Scores[1].Method != "CVSSv4" {
		t.Errorf("%+v %+v", f, f.Package)
	}
}

func TestTrivy(t *testing.T) {
	_, s := scanOf(t, recorded(t, "trivy.cdx"))
	if f := find(t, s, "CVE-2024-21538"); strings.Join(f.Package.FixedIn, " ") != "7.0.5 6.0.6" || !slices.Contains(f.Aliases, "GHSA-3xgq-45jj-v275") || f.Severity != findings.High {
		t.Errorf("%+v %+v", f, f.Package)
	}
	// Trivy itself says low: it takes Red Hat's when Debian and NVD have
	// none, though four others say high.
	if f := find(t, s, "CVE-2026-53615"); f.Severity != findings.Low {
		t.Errorf("%s", f.Severity)
	}
	_, s = scanOf(t, recorded(t, "trivy-fs.sarif"))
	if f := find(t, s, "aws-access-key-id"); f.Kind != findings.Secret || f.Severity != findings.Critical || f.Location.Path != "settings.py" || f.Description != "" {
		t.Errorf("%+v", f)
	}
	if f := find(t, s, "DS-0002"); f.Kind != findings.Configuration || f.Location.Path != "Dockerfile" {
		t.Errorf("%+v", f)
	}
}

func sarif(tool, rules, results string) []byte {
	return []byte(`{"version": "2.1.0", "runs": [{"tool": {"driver": {"name": "` + tool + `", "rules": [` + rules + `]}}, "results": [` + results + `]}]}`)
}

func result(rule, uri, line, more string) string {
	return `{"ruleId": "` + rule + `", "message": {"text": "x = \"hunter2\""}, "locations": [{"physicalLocation": {"artifactLocation": {"uri": "` + uri + `"}, "region": {"startLine": ` + line + `, "snippet": {"text": "hunter2"}}}}]` + more + `}`
}

func TestSARIF(t *testing.T) {
	rules := `{"id": "sec", "shortDescription": {"text": "Weak"}, "properties": {"tags": ["security"], "security-severity": "9.1"}},
		{"id": "num", "shortDescription": {"text": "Weak"}, "properties": {"security-severity": 5}},
		{"id": "style", "shortDescription": {"text": "Long line"}},
		{"id": "key", "properties": {"tags": ["external/cwe/cwe-798", "security"]}}`
	_, s := scanOf(t, sarif("lint", rules, strings.Join([]string{
		result("sec", "file:///a%20b/c.go", "3", ""),
		result("sec", "a/c.go", "3", ""), result("sec", "a/c.go", "3", ""), // twice in a line
		result("num", "../../etc/passwd", "1", ""),
		result("style", "a/c.go", "4", ""),
		result("sec", "a/d.go", "4", `, "kind": "pass"`),
		result("sec", "a/d.go", "5", `, "baselineState": "absent"`),
		result("sec", "a/e.go", "6", `, "suppressions": [{"kind": "external", "status": "accepted", "justification": "Only tests."}]`),
		result("sec", "a/f.go", "7", `, "suppressions": [{"kind": "external", "status": "rejected"}]`),
		result("key", "a/g.go", "8", `, "suppressions": [{"kind": "inSource", "justification": "hunter2 is old"}]`),
	}, ",")))
	if len(s.Findings) != 7 || s.LeftOut != 1 {
		t.Fatalf("%d findings, %d left out", len(s.Findings), s.LeftOut)
	}
	f := s.Findings
	keys := map[string]bool{}
	for _, x := range f {
		keys[x.Key] = true
	}
	if len(keys) != len(f) {
		t.Error("two findings have one key")
	}
	if f[0].Location.Path != "a b/c.go" || f[0].Severity != findings.Critical || f[3].Location != nil || f[3].Severity != findings.Medium {
		t.Errorf("%+v %+v", f[0], f[3])
	}
	if f[4].Decision == nil || f[4].Decision.State != findings.Accepted || f[4].Decision.Reason != "Only tests." || f[5].Decision != nil {
		t.Errorf("decisions %+v %+v", f[4].Decision, f[5].Decision)
	}
	if f[6].Kind != findings.Secret || f[6].Severity != findings.Unknown || f[6].Title != "key" || f[6].Decision.Reason != "" {
		t.Errorf("secret %+v %+v", f[6], f[6].Decision)
	}
	if b, _ := json.Marshal(s); strings.Contains(string(b), "hunter2") {
		t.Errorf("a secret got through: %s", b)
	}
}

// A finding keeps its key when lines are added above it, if the tool gives
// a fingerprint, and has another one in another file.
func TestKeys(t *testing.T) {
	key := func(uri, line, more string) string {
		_, s := scanOf(t, sarif("gosec", `{"id": "G1"}`, result("G1", uri, line, more)))
		return s.Findings[0].Key
	}
	const print = `, "partialFingerprints": {"primaryLocationLineHash": "abc:1"}`
	if key("a.go", "3", print) != key("a.go", "9", print) {
		t.Error("moved, it is another finding")
	}
	if key("a.go", "3", print) == key("b.go", "3", print) || key("a.go", "3", "") == key("a.go", "4", "") {
		t.Error("two findings are one")
	}
	if key("a.go", "3", `, "fingerprints": {"matchBasedId/v1": "requires login"}`) != key("a.go", "3", "") {
		t.Error("took Semgrep's text for a fingerprint")
	}
}

// Nothing found is a scan too. What was looked for is only told when it is
// certain.
func TestNothingFound(t *testing.T) {
	if _, s := scanOf(t, []byte(`{"bomFormat": "CycloneDX", "specVersion": "1.6", "metadata": {"tools": [{"name": "trivy", "version": "v1"}]}, "vulnerabilities": []}`)); len(s.Findings) != 0 || s.Version != "1" || !slices.Equal(s.Kinds, []findings.Kind{findings.Vulnerability}) {
		t.Errorf("%+v", s)
	}
	if _, s := scanOf(t, sarif("gitleaks", "", "")); !slices.Equal(s.Kinds, []findings.Kind{findings.Secret}) {
		t.Errorf("gitleaks looked for %v", s.Kinds)
	}
	for _, tool := range []string{"Trivy", "lint"} {
		if _, s := scanOf(t, sarif(tool, "", "")); len(s.Kinds) != 0 {
			t.Errorf("%s looked for %v, which the file doesn't tell", tool, s.Kinds)
		}
	}
}

func TestDecisions(t *testing.T) {
	for state, want := range map[string]string{"not_affected": findings.NotAffected, "false_positive": findings.FalsePositive, "resolved": findings.Fixed, "exploitable": "", "in_triage": ""} {
		_, s := scanOf(t, []byte(`{"bomFormat": "CycloneDX", "specVersion": "1.5", "metadata": {"tools": {"components": [{"name": "dt"}]}},
			"vulnerabilities": [{"id": "CVE-2024-0001", "analysis": {"state": "`+state+`", "detail": "Not called."}}]}`))
		got := ""
		if d := s.Findings[0].Decision; d != nil {
			got = d.State
		}
		if got != want {
			t.Errorf("%s: %q, want %q", state, got, want)
		}
	}
}

func TestRefused(t *testing.T) {
	deep := strings.Repeat(`{"name": "x", "components": [`, 30) + strings.Repeat("]}", 30)
	statement := `{"predicateType": "https://cyclonedx.org/bom", "subject": [{"digest": {"sha256": "abc"}}], "predicate": {"bomFormat": "CycloneDX", "specVersion": "1.6", "metadata": {"tools": [{"name": "t"}]}, "vulnerabilities": []}}`
	if f, err := Read([]byte(`{"payload": "` + base64.StdEncoding.EncodeToString([]byte(statement)) + `"}`)); err != nil || strings.Join(f.Subjects, " ") != "sha256:abc" {
		t.Errorf("attested: %+v, %v", f, err)
	}
	for name, c := range map[string]struct {
		in   string
		want error
	}{
		"empty":              {"", ErrFormat},
		"other JSON":         {`{"a": 1}`, ErrFormat},
		"a list":             {"[]", ErrFormat},
		"SARIF 2.0":          {`{"version": "2.0.0", "runs": []}`, ErrFormat},
		"no runs":            {`{"version": "2.1.0", "runs": []}`, ErrNoScan},
		"runs of text":       {`{"version": "2.1.0", "runs": "x"}`, ErrFormat},
		"SARIF, tool":        {`{"version": "2.1.0", "runs": [{"results": []}]}`, ErrNoTool},
		"CycloneDX 1.2":      {`{"bomFormat": "CycloneDX", "specVersion": "1.2", "vulnerabilities": []}`, ErrFormat},
		"CycloneDX, no tool": {`{"bomFormat": "CycloneDX", "specVersion": "1.6", "vulnerabilities": []}`, ErrNoTool},
		"an SBOM":            {`{"bomFormat": "CycloneDX", "specVersion": "1.6", "metadata": {"tools": [{"name": "syft"}]}, "components": []}`, ErrNoScan},
		"too deep":           {`{"bomFormat": "CycloneDX", "specVersion": "1.6", "metadata": {"tools": [{"name": "t"}]}, "vulnerabilities": [], "components": [` + deep + `]}`, ErrFormat},
		"too large":          {strings.Repeat(" ", MaxBytes+1), ErrTooLarge},
	} {
		if f, err := Read([]byte(c.in)); !errors.Is(err, c.want) {
			t.Errorf("%s: %+v, %v, want %v", name, f, err, c.want)
		}
	}
}

func FuzzRead(f *testing.F) {
	files, _ := filepath.Glob("testdata/*.gz")
	for _, p := range files {
		f.Add(recorded(f, strings.TrimSuffix(filepath.Base(p), ".json.gz")))
	}
	f.Add(sarif("gosec", `{"id": "G1"}`, result("G1", "a.go", "1", "")))
	f.Add([]byte(`{"bomFormat": "CycloneDX", "specVersion": "1.6", "metadata": {"tools": [{"name": "t"}]}, "vulnerabilities": [{"id": "CVE-2024-0001", "affects": [{"ref": "pkg:deb/debian/a@1?x"}]}]}`))
	f.Fuzz(func(t *testing.T, b []byte) {
		d, err := Read(b)
		if err != nil {
			return
		}
		for _, s := range d.Scans {
			it := findings.Item{Scans: []findings.Scan{{ID: "s", Tool: "t", Kinds: findings.Kinds, ObservedAt: time.Now()}}, Findings: s.Findings}
			for i := range it.Findings {
				it.Findings[i].Scan = "s"
			}
			it.Tidy()
		}
	})
}
