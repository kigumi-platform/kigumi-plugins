package main

import (
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/findings"
)

func found(source string, fs ...findings.Finding) result {
	for i := range fs {
		fs[i].Scan, fs[i].Key = "s", source+fs[i].ID+fs[i].Title
	}
	return result{source, []findings.Scan{{ID: "s", Tool: source}}, fs}
}

func TestJoin(t *testing.T) {
	with := func(id, name, purl string, sev findings.Severity, aliases ...string) findings.Finding {
		return findings.Finding{Kind: findings.Vulnerability, ID: id, Aliases: aliases, Severity: sev, Package: &findings.Package{Name: name, Purl: purl}}
	}
	rule := func(title string) findings.Finding {
		return findings.Finding{Kind: findings.Code, ID: "sql-injection", Title: title, Severity: findings.High, Location: &findings.Location{Path: "a.go", Line: 3}}
	}
	for _, c := range []struct {
		name string
		rs   []result
		want int
		id   string
		sev  findings.Severity
	}{
		{"the same id and package, of another version and platform", []result{
			found("a", with("CVE-2026-1", "x", "pkg:deb/debian/x@1?arch=amd64", findings.Low)), found("b", with("CVE-2026-1", "x", "pkg:deb/debian/x@1.0", findings.High))}, 1, "CVE-2026-1", findings.High},
		{"a name written another way", []result{
			found("a", with("CVE-2026-1", "libstdc++6", "pkg:deb/debian/libstdc++6@12", findings.Low)), found("b", with("CVE-2026-1", "libstdc++6", "pkg:deb/debian/libstdc%2B%2B6@12", findings.Low))}, 1, "CVE-2026-1", findings.Low},
		{"another package", []result{found("a", with("CVE-2026-1", "x", "pkg:npm/x@1", findings.Low), with("CVE-2026-1", "y", "pkg:npm/y@1", findings.Low))}, 2, "", ""},
		{"no purl", []result{found("a", with("CVE-2026-1", "x", "pkg:npm/x@1", findings.Low)), found("b", with("CVE-2026-1", "X", "", findings.Medium))}, 1, "CVE-2026-1", findings.Medium},
		{"two of one name, and no purl", []result{found("a", with("CVE-2026-1", "x", "pkg:npm/x@1", findings.Low), with("CVE-2026-1", "x", "pkg:pypi/x@1", findings.Low)), found("b", with("CVE-2026-1", "x", "", findings.Low))}, 3, "", ""},
		{"a third tool knows that two are one", []result{
			found("a", with("CVE-2026-1", "x", "pkg:npm/x@1", findings.Low)), found("b", with("GHSA-1", "x", "pkg:npm/x@1", findings.Critical)), found("c", with("OSV-1", "x", "pkg:npm/x@1", findings.Low, "CVE-2026-1", "GHSA-1"))}, 1, "CVE-2026-1", findings.Critical},
		{"unknown is no rating", []result{found("a", with("CVE-2026-1", "x", "pkg:npm/x@1", findings.Low)), found("b", with("CVE-2026-1", "x", "pkg:npm/x@1", findings.Unknown))}, 1, "CVE-2026-1", findings.Low},
		{"rules of two tools", []result{found("a", rule("1")), found("b", rule("1"))}, 2, "", ""},
	} {
		ps := join(c.rs)
		if len(ps) != c.want {
			t.Errorf("%s: %d problems, want %d", c.name, len(ps), c.want)
			continue
		}
		if c.want == 1 && (ps[0].ID != c.id || ps[0].Severity != c.sev || len(ps[0].By) != len(c.rs)) {
			t.Errorf("%s: %+v", c.name, ps[0])
		}
		keys := map[string]bool{}
		for _, p := range ps {
			keys[p.Key] = true
		}
		if len(keys) != len(ps) {
			t.Errorf("%s: %d keys for %d problems", c.name, len(keys), len(ps))
		}
	}
}
