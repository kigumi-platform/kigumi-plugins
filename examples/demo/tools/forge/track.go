package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Under /dependencytrack, forge answers as Dependency-Track's API would, for
// the software in acme's services. Asked on /-/sbom, a version gets a new
// SBOM, with another license for the component that breaks the policy, and the
// webhook of a real one goes to the dependencytrack plugin:
//
//	curl --cacert data/forge/cert.pem -X POST https://127.0.0.1:8097/-/sbom -d '{"project":"dev-receipts","version":"1.4.2","license":"MIT"}'

type trackVersion struct {
	id, project, version string
	latest               bool
	uploaded             time.Time
	components, outdated int
	license              string   // of chart-export, "" when it isn't in there
	unlicensed           string   // a component whose license nobody knows
	problems             []string // the vulnerabilities, as trackProblems has them
}

// trackProblems are some of those that the scanner finds too (tools/scanner):
// the security plugin shows each once.
var trackProblems = map[string]string{
	"CVE-2026-90001": `{"component": {"name": "node", "version": "20.19.2", "purl": "pkg:generic/node@20.19.2"}, "vulnerability": {"source": "NVD", "vulnId": "CVE-2026-90001", "title": "Requests with a broken header can run code", "severity": "HIGH", "cvssV3BaseScore": 8.1, "aliases": []}, "analysis": {"isSuppressed": false}, "matrix": "a"}`,
	"CVE-2026-90005": `{"component": {"group": "@acme", "name": "ledger-client", "version": "3.0.0", "purl": "pkg:npm/%40acme/ledger-client@3.0.0"}, "vulnerability": {"source": "NVD", "vulnId": "CVE-2026-90005", "title": "A long account name stops the service", "severity": "HIGH", "cvssV3BaseScore": 7.4, "aliases": []}, "analysis": {"isSuppressed": false}, "matrix": "b"}`,
}

func trackVersions() []*trackVersion {
	now := time.Now().UTC().Truncate(time.Second)
	return []*trackVersion{
		{id: "3f0c9a52-0000-4000-8000-000000000142", project: "dev-receipts", version: "1.4.2", uploaded: now.AddDate(0, 0, -12), components: 214, outdated: 37, license: "AGPL-3.0-only", unlicensed: "ledger-format", problems: []string{"CVE-2026-90001"}},
		{id: "3f0c9a52-0000-4000-8000-000000000150", project: "dev-receipts", version: "1.5.0-rc.1", latest: true, uploaded: now.AddDate(0, 0, -6), components: 209, outdated: 11, unlicensed: "ledger-format", problems: []string{"CVE-2026-90005"}},
		{id: "3f0c9a52-0000-4000-8000-000000000070", project: "dev-notifications", version: "0.7.0", latest: true, uploaded: now.AddDate(0, 0, -9), components: 96, outdated: 4},
	}
}

func (v *trackVersion) json() map[string]any {
	at := v.uploaded.UnixMilli()
	return map[string]any{"uuid": v.id, "name": v.project, "version": v.version, "classifier": "CONTAINER", "active": true, "isLatest": v.latest,
		"lastBomImport": at, "lastVulnerabilityAnalysis": at, "metrics": map[string]int{"components": v.components, "high": len(v.problems)}}
}

func (v *trackVersion) violations() []any {
	out := []any{}
	add := func(component, license, policy, state string) {
		c := map[string]any{"name": component, "version": "2.3.0"}
		if license != "" {
			c["resolvedLicense"] = map[string]any{"licenseId": license, "name": license}
		}
		out = append(out, map[string]any{"uuid": policy + component, "type": "LICENSE", "component": c, "policyCondition": map[string]any{"policy": map[string]any{"name": policy, "violationState": state}}})
	}
	if strings.HasPrefix(v.license, "AGPL") {
		add("chart-export", v.license, "No copyleft in services", "FAIL")
	}
	if v.unlicensed != "" {
		add(v.unlicensed, "", "Every license is known", "WARN")
	}
	return out
}

func (f *forge) track(w http.ResponseWriter, r *http.Request) {
	if f.trackRead == "" || r.Header.Get("X-Api-Key") != f.trackRead {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	path := strings.TrimPrefix(r.URL.Path, "/dependencytrack/api/v1/")
	id := path[strings.LastIndex(path, "/")+1:]
	find := func(ok func(*trackVersion) bool) *trackVersion {
		for _, v := range f.tracks {
			if ok(v) {
				return v
			}
		}
		return nil
	}
	project := func(v *trackVersion) {
		if v == nil {
			http.Error(w, "The project could not be found.", http.StatusNotFound)
			return
		}
		writeJSON(w, http.StatusOK, v.json())
	}
	list := func(items []any, total int) {
		w.Header().Set("X-Total-Count", strconv.Itoa(total))
		if p := r.FormValue("pageNumber"); p != "" && p != "1" {
			items = []any{}
		}
		writeJSON(w, http.StatusOK, items)
	}
	v := find(func(v *trackVersion) bool { return v.id == id })
	switch {
	case path == "project":
		items := []any{}
		for _, v := range f.tracks {
			if v.project == r.FormValue("name") {
				items = append(items, v.json())
			}
		}
		list(items, len(items))
	case path == "project/lookup":
		project(find(func(v *trackVersion) bool {
			return v.project == r.FormValue("name") && v.version == r.FormValue("version")
		}))
	case strings.HasPrefix(path, "project/latest/"):
		project(find(func(v *trackVersion) bool { return v.project == id && v.latest }))
	case v == nil:
		project(nil)
	case strings.HasPrefix(path, "finding/project/"):
		items := []any{}
		for _, p := range v.problems {
			items = append(items, json.RawMessage(trackProblems[p]))
		}
		list(items, len(items))
	case strings.HasPrefix(path, "violation/project/"):
		items := v.violations()
		list(items, len(items))
	case strings.HasPrefix(path, "component/project/"):
		list([]any{}, v.outdated)
	default:
		http.NotFound(w, r)
	}
}

// upload gives a version a new SBOM and tells the dependencytrack plugin.
func (f *forge) upload(w http.ResponseWriter, r *http.Request) {
	var in struct{ Project, Version, License string }
	if json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&in) != nil || in.Project == "" || in.Version == "" {
		http.Error(w, `want {"project": "dev-receipts", "version": "1.4.2", "license": "MIT"}`, http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	var body []byte
	for _, v := range f.tracks {
		if v.project == in.Project && v.version == in.Version {
			v.uploaded, v.license = time.Now().UTC().Truncate(time.Second), in.License
			body, _ = json.Marshal(map[string]any{"notification": map[string]any{"level": "LEVEL_INFORMATIONAL", "scope": "SCOPE_PORTFOLIO", "group": "GROUP_BOM_PROCESSED",
				"timestamp": v.uploaded, "title": "Bill of Materials Processed", "subject": map[string]any{"project": map[string]any{"uuid": v.id, "name": v.project, "version": v.version}}}})
		}
	}
	f.mu.Unlock()
	if body == nil {
		http.Error(w, "no such version", http.StatusNotFound)
		return
	}
	m := hmac.New(sha256.New, []byte(f.trackKey))
	m.Write(body)
	f.send(w, f.trackHook, http.Header{"Content-Type": {"application/json"}, "X-Webhook-Signature": {"sha256=" + hex.EncodeToString(m.Sum(nil))}}, body, map[string]any{"version": in.Version})
}
