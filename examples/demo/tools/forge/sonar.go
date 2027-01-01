package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Under /sonarqube, forge answers as SonarQube's web API would, for acme's
// services. Asked on /-/analysis, a project gets a new analysis, and the
// webhook of a real one goes to the sonarqube plugin:
//
//	curl --cacert data/forge/cert.pem -X POST https://127.0.0.1:8097/-/analysis -d '{"project":"dev-receipts","newCoverage":91.5}'

type sonarIssue struct {
	key, rule, name, message, severity, path, status, comment string
	line                                                      int
}

type sonarProject struct {
	name, version            string
	analyzed                 time.Time
	coverage, newCoverage    float64
	duplication              float64
	reliability, maintenance int // 1 is A
	bugs, smells, lines      int
	issues                   []sonarIssue
}

func sonarProjects() map[string]*sonarProject {
	at := time.Now().UTC().Add(-3 * time.Hour).Truncate(time.Second)
	return map[string]*sonarProject{
		"dev-receipts": {name: "Receipts", version: "1.5.0", analyzed: at, coverage: 78.4, newCoverage: 61.5, duplication: 2.1, reliability: 3, maintenance: 1, bugs: 2, smells: 14, lines: 8421, issues: []sonarIssue{
			{"rcpt-sql", "go:S2077", "Formatting SQL queries is security-sensitive", "Make sure that formatting this SQL query is safe here.", "HIGH", "internal/store/search.go", "OPEN", "", 48},
			{"rcpt-key", "secrets:S6290", "Amazon Web Services credentials should not be disclosed", "Make sure this AWS secret access key gets revoked, changed, and removed from the code.", "BLOCKER", "scripts/upload.sh", "OPEN", "", 7},
			{"rcpt-md5", "go:S4790", "Using weak hashing algorithms is security-sensitive", "Make sure this weak hash algorithm is not used in a sensitive context here.", "MEDIUM", "internal/cache/key.go", "ACCEPTED", "Only names files in the cache.", 21},
		}},
		"dev-notifications": {name: "Notifications", version: "2.3.1", analyzed: at.Add(-26 * time.Hour), coverage: 91.2, newCoverage: 94, duplication: 0.4, reliability: 1, maintenance: 1, smells: 3, lines: 3120},
		"dev-invoices":      {name: "Invoices"}, // never analyzed
	}
}

// sonarMetrics are the measures it has, with their names and types.
var sonarMetrics = [][3]string{
	{"quality_gate_details", "Quality Gate Details", "DATA"},
	{"coverage", "Coverage", "PERCENT"}, {"new_coverage", "Coverage on New Code", "PERCENT"},
	{"duplicated_lines_density", "Duplicated Lines (%)", "PERCENT"}, {"new_duplicated_lines_density", "Duplicated Lines (%) on New Code", "PERCENT"},
	{"ncloc", "Lines of Code", "INT"}, {"new_lines", "New Lines", "INT"},
	{"software_quality_reliability_rating", "Reliability Rating", "RATING"}, {"software_quality_reliability_issues", "Reliability Issues", "INT"},
	{"software_quality_maintainability_rating", "Maintainability Rating", "RATING"}, {"software_quality_maintainability_issues", "Maintainability Issues", "INT"},
	{"new_software_quality_reliability_rating", "Reliability Rating on New Code", "RATING"}, {"new_software_quality_reliability_issues", "New Reliability Issues", "INT"},
	{"new_software_quality_maintainability_rating", "Maintainability Rating on New Code", "RATING"}, {"new_software_quality_maintainability_issues", "New Maintainability Issues", "INT"},
	{"software_quality_security_rating", "Security Rating", "RATING"}, {"software_quality_security_issues", "Security Issues", "INT"},
}

func (p *sonarProject) passed() bool { return p.newCoverage >= 80 }

func (p *sonarProject) measures() map[string]string {
	if p.analyzed.IsZero() {
		return nil
	}
	level := map[bool]string{true: "OK", false: "ERROR"}
	gate, _ := json.Marshal(map[string]any{"level": level[p.passed()], "ignoredConditions": false, "conditions": []any{
		map[string]any{"metric": "new_coverage", "op": "LT", "period": 1, "error": "80", "actual": fmt.Sprint(p.newCoverage), "level": level[p.passed()]},
		map[string]any{"metric": "new_duplicated_lines_density", "op": "GT", "period": 1, "error": "3", "actual": "0.0", "level": "OK"},
	}})
	open, rating := 0, 1
	for _, i := range p.issues {
		if i.status == "OPEN" {
			open++
			rating = 5
		}
	}
	newRating, newBugs := 1, 0
	if p.bugs > 0 {
		newRating, newBugs = p.reliability, 1
	}
	return map[string]string{"quality_gate_details": string(gate), "coverage": fmt.Sprint(p.coverage), "new_coverage": fmt.Sprint(p.newCoverage),
		"duplicated_lines_density": fmt.Sprint(p.duplication), "new_duplicated_lines_density": "0.0", "ncloc": fmt.Sprint(p.lines), "new_lines": "214",
		"software_quality_reliability_rating": fmt.Sprint(p.reliability, ".0"), "software_quality_reliability_issues": fmt.Sprint(p.bugs),
		"software_quality_maintainability_rating": fmt.Sprint(p.maintenance, ".0"), "software_quality_maintainability_issues": fmt.Sprint(p.smells),
		"new_software_quality_reliability_rating": fmt.Sprint(newRating, ".0"), "new_software_quality_reliability_issues": fmt.Sprint(newBugs),
		"new_software_quality_maintainability_rating": "1.0", "new_software_quality_maintainability_issues": "0",
		"software_quality_security_rating": fmt.Sprint(rating, ".0"), "software_quality_security_issues": fmt.Sprint(open)}
}

const sonarTime = "2006-01-02T15:04:05-0700"

func (f *forge) sonar(w http.ResponseWriter, r *http.Request) {
	if f.sonarKey == "" || r.Header.Get("Authorization") != "Bearer "+f.sonarRead {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	key := cmpOr(r.FormValue("component"), r.FormValue("components"))
	p := f.sonars[key]
	path := strings.TrimPrefix(r.URL.Path, "/sonarqube/api/")
	w.Header().Set("SonarQube-Authentication-Token-Expiration", time.Now().AddDate(1, 0, 0).Format(sonarTime))
	switch {
	case path == "v2/clean-code-policy/mode":
		writeJSON(w, http.StatusOK, map[string]any{"mode": "MQR"})
	case path == "metrics/search":
		list := []any{}
		for _, m := range sonarMetrics {
			list = append(list, map[string]any{"key": m[0], "name": m[1], "type": m[2]})
		}
		writeJSON(w, http.StatusOK, map[string]any{"metrics": list, "total": len(list), "p": 1, "ps": 500})
	case p == nil:
		writeJSON(w, http.StatusNotFound, map[string]any{"errors": []any{map[string]any{"msg": "Component key '" + key + "' not found"}}})
	case path == "components/show":
		c := map[string]any{"key": key, "name": p.name, "qualifier": "TRK", "needIssueSync": false}
		if !p.analyzed.IsZero() {
			c["analysisDate"], c["leakPeriodDate"], c["version"] = p.analyzed.Format(sonarTime), p.analyzed.AddDate(0, 0, -12).Format(sonarTime), p.version
		}
		writeJSON(w, http.StatusOK, map[string]any{"component": c})
	case path == "measures/component":
		all, list := p.measures(), []any{}
		for _, m := range strings.Split(r.FormValue("metricKeys"), ",") {
			if v, ok := all[m]; ok && strings.HasPrefix(m, "new_") {
				list = append(list, map[string]any{"metric": m, "period": map[string]any{"index": 1, "value": v}})
			} else if ok {
				list = append(list, map[string]any{"metric": m, "value": v})
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"component": map[string]any{"key": key, "measures": list}})
	case path == "issues/search":
		issues, rules, files := []any{}, []any{}, []any{}
		for _, i := range p.issues {
			file := key + ":" + i.path
			comments := []any{}
			if i.comment != "" {
				comments = append(comments, map[string]any{"key": i.key + "-1", "markdown": i.comment, "createdAt": p.analyzed.Format(sonarTime)})
			}
			issues = append(issues, map[string]any{"key": i.key, "rule": i.rule, "message": i.message, "component": file, "project": key, "line": i.line, "issueStatus": i.status,
				"impacts": []any{map[string]any{"softwareQuality": "SECURITY", "severity": i.severity}}, "tags": []any{}, "comments": comments})
			rules = append(rules, map[string]any{"key": i.rule, "name": i.name})
			files = append(files, map[string]any{"key": file, "path": i.path, "qualifier": "FIL"})
		}
		writeJSON(w, http.StatusOK, map[string]any{"total": len(issues), "p": 1, "ps": 500, "paging": map[string]any{"pageIndex": 1, "pageSize": 500, "total": len(issues)},
			"issues": issues, "rules": rules, "components": files})
	default:
		http.NotFound(w, r)
	}
}

// analyze gives a project a new analysis and tells the sonarqube plugin.
func (f *forge) analyze(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Project     string
		NewCoverage *float64
	}
	if json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&in) != nil || in.Project == "" {
		http.Error(w, `want {"project": "dev-receipts", "newCoverage": 91.5}`, http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	p := f.sonars[in.Project]
	if p == nil || p.analyzed.IsZero() {
		f.mu.Unlock()
		http.Error(w, "no such project", http.StatusNotFound)
		return
	}
	p.analyzed = time.Now().UTC().Truncate(time.Second)
	if in.NewCoverage != nil {
		p.newCoverage = *in.NewCoverage
	}
	status := map[bool]string{true: "OK", false: "ERROR"}[p.passed()]
	body, _ := json.Marshal(map[string]any{"serverUrl": f.base() + "/sonarqube", "taskId": sha()[:20], "status": "SUCCESS", "analysedAt": p.analyzed.Format(sonarTime),
		"project":     map[string]any{"key": in.Project, "name": p.name},
		"branch":      map[string]any{"name": "main", "type": "BRANCH", "isMain": true},
		"qualityGate": map[string]any{"name": "Sonar way", "status": status}})
	f.mu.Unlock()
	m := hmac.New(sha256.New, []byte(f.sonarKey))
	m.Write(body)
	f.send(w, f.sonarHook, http.Header{"Content-Type": {"application/json"}, "X-Sonarqube-Project": {in.Project},
		"X-Sonar-Webhook-Hmac-Sha256": {hex.EncodeToString(m.Sum(nil))}}, body, map[string]any{"qualityGate": status})
}
