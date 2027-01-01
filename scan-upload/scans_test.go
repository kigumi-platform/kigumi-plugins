package main

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/findings"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store/storetest"
)

const repo = "repository:default/receipts"

// recorded is a file of a real scanner, from scanfile's tests.
func recorded(t *testing.T, name string) string {
	t.Helper()
	f, err := os.Open("../sdk/go/scanfile/testdata/" + name + ".json.gz")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(z)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// cdx is a CycloneDX scan by tool that found ids in openssl.
func cdx(tool, made string, ids ...string) string {
	vs := []any{}
	for _, id := range ids {
		vs = append(vs, map[string]any{"id": id, "ratings": []any{map[string]any{"severity": "high"}}, "affects": []any{map[string]any{"ref": "pkg:deb/debian/openssl@3.0.15"}}})
	}
	b, _ := json.Marshal(map[string]any{"bomFormat": "CycloneDX", "specVersion": "1.6",
		"metadata":   map[string]any{"timestamp": made, "tools": map[string]any{"components": []any{map[string]any{"name": tool, "version": "1.0"}}}},
		"components": []any{map[string]any{"type": "library", "name": "openssl", "version": "3.0.15", "bom-ref": "pkg:deb/debian/openssl@3.0.15", "purl": "pkg:deb/debian/openssl@3.0.15"}}, "vulnerabilities": vs})
	return string(b)
}

func sarif(tool string, rules ...string) string {
	rs := []any{}
	for i, r := range rules {
		rs = append(rs, map[string]any{"ruleId": r, "level": "error", "message": map[string]any{"text": "bad"},
			"locations": []any{map[string]any{"physicalLocation": map[string]any{"artifactLocation": map[string]any{"uri": "main.go"}, "region": map[string]any{"startLine": i + 1}}}}})
	}
	b, _ := json.Marshal(map[string]any{"version": "2.1.0", "runs": []any{map[string]any{"tool": map[string]any{"driver": map[string]any{"name": tool}}, "results": rs}}})
	return string(b)
}

const today = "2026-12-30T10:00:00Z"

type scanAnswer struct {
	Subject  string
	Software int
	Notes    []string
	Scans    []struct {
		Tool, Category, Path, SentBy string
		Kinds                        []string
		Findings                     int
		Counts                       bool
		Replaced                     *struct{ Findings int }
	}
}

// scan sends body as who, and says is part of the answer.
func (g *rig) scan(who, query, body string, code int, says string) (a scanAnswer) {
	g.t.Helper()
	rec := g.do("POST", "/api/scan-upload/scans?"+query, who, body)
	if rec.Code != code || !strings.Contains(rec.Body.String(), says) {
		g.t.Errorf("%s scans %.200s: %d %.600s, want %d with %q", who, query, rec.Code, rec.Body, code, says)
	}
	if (code == 429 || code == 503) && rec.Header().Get("Retry-After") == "" {
		g.t.Errorf("%d without Retry-After", code)
	}
	json.Unmarshal(rec.Body.Bytes(), &a)
	return a
}

func of(k, v string) string { return url.Values{k: {v}}.Encode() }

func (g *rig) query(kind string, subjects ...string) (a findings.Answer) {
	g.t.Helper()
	b, _ := json.Marshal(map[string]any{kind: subjects})
	rec := g.do("POST", "/_kigumi/cap/security-source.v1/findings/query", "eol", string(b))
	if rec.Code != 200 {
		g.t.Fatalf("query: %d %s", rec.Code, rec.Body)
	}
	json.Unmarshal(rec.Body.Bytes(), &a)
	return a
}

// unsafe is what the plugin tells of subjects, in a line.
func (g *rig) unsafe(kind string, subjects ...string) string {
	g.t.Helper()
	a := g.query(kind, subjects...)
	var out []string
	for _, i := range a.Items {
		var tools, ids []string
		for _, s := range i.Scans {
			tools = append(tools, s.Tool)
		}
		for _, f := range i.Findings {
			ids = append(ids, f.ID)
		}
		slices.Sort(ids)
		out = append(out, strings.Join(tools, "+")+": "+strings.Join(ids, " "))
	}
	for _, f := range a.Failures {
		out = append(out, string(f.Reason)+": "+f.Message)
	}
	return strings.Join(out, "; ")
}

func TestScan(t *testing.T) {
	storetest.Run(t, migrations, func(t *testing.T, env *storetest.Env) {
		g := newRig(t, env.Open(t))
		is := func(got, want string) {
			t.Helper()
			if got != want {
				t.Errorf("%q, want %q", got, want)
			}
		}
		image := name + "@" + digest("a")
		is(g.unsafe("images", image)+g.unsafe("entities", receipts), "")
		g.scan("ci", of("image", image), zipped(cdx("trivy", today, "CVE-2026-0001", "CVE-2026-0002")), 201, image)
		is(g.unsafe("images", image, name+"@"+digest("b")), "trivy: CVE-2026-0001 CVE-2026-0002")

		// Another tool's stays beside it, and the same tool's takes its place.
		g.scan("ci", of("image", image), cdx("grype", today, "CVE-2026-0002", "CVE-2026-0003"), 201, "")
		is(g.unsafe("images", image), "grype+trivy: CVE-2026-0001 CVE-2026-0002 CVE-2026-0002 CVE-2026-0003")
		if a := g.scan("ci", of("image", image), cdx("Trivy", today, "CVE-2026-0002"), 201, ""); a.Scans[0].Replaced == nil || a.Scans[0].Replaced.Findings != 2 {
			t.Errorf("replaced: %+v", a.Scans)
		}
		if a := g.scan("ci", of("image", image)+"&category=os", cdx("trivy", today), 201, ""); a.Scans[0].Replaced != nil || a.Scans[0].Findings != 0 {
			t.Errorf("another category: %+v", a.Scans)
		}
		is(g.unsafe("images", image), "grype+Trivy+trivy: CVE-2026-0002 CVE-2026-0002 CVE-2026-0003")

		// It gets old, also for an image, and then isn't known to be safe.
		g.scan("ci", of("entity", receipts), cdx("trivy", "2026-12-10T10:00:00Z"), 201, `"countsUntil":"2027-01-09T10:00:00Z"`)
		is(g.unsafe("entities", receipts), "trivy: ")
		g.now = g.now.AddDate(0, 0, 12)
		is(g.unsafe("entities", receipts), "not_scanned: It was last scanned more than 30 days ago. Scan it again.")
		g.now = g.now.AddDate(0, 0, 20)
		is(g.unsafe("images", image), "not_scanned: It was last scanned more than 30 days ago. Scan it again.")
		g.now = g.now.AddDate(0, 0, 120)
		if err := g.s.tidy(t.Context()); err != nil {
			t.Fatal(err)
		}
		is(g.unsafe("images", image)+g.unsafe("entities", receipts), "")
	})
}

// One file of Trivy can be both what is unsafe and the list of software,
// when the sender says that it lists all of it.
func TestScanAndSBOM(t *testing.T) {
	g := newRig(t, nil)
	image := name + "@sha256:2cf067cfed83d5ea958367df9f966191a942351a2df77d6f0193e162b5febfc0" // as the file has it
	file := recorded(t, "trivy.cdx")
	a := g.scan("ci", of("image", image), file, 201, `"vulnerability"`)
	if a.Scans[0].Findings == 0 || a.Software != 0 || g.told("images", image) != "" {
		t.Errorf("kept as an SBOM without being asked: %+v", a)
	}
	a = g.scan("ci", of("image", image)+"&sbom=true", file, 201, "")
	if a.Software == 0 || g.told("images", image) == "" || len(g.query("images", image).Items[0].Findings) != a.Scans[0].Findings {
		t.Errorf("%+v", a)
	}
	g.scan("ci", of("image", name+"@"+digest("a")), file, 422, "about another image, sha256:2cf0")
	g.scan("ci", of("entity", receipts)+"&sbom=true", sarif("gosec", "G101"), 422, "sbom=true is for CycloneDX")
	g.scan("lister", of("entity", receipts)+"&sbom=true", file, 403, "scan-upload.scan.create")

	// SARIF is a poor way to tell of packages, and the sender hears so.
	if a := g.scan("ci", of("image", image), recorded(t, "trivy.sarif"), 201, ""); len(a.Notes) != 1 || !strings.Contains(a.Notes[0], "send CycloneDX instead") {
		t.Errorf("notes %q", a.Notes)
	}
}

func TestScanOfCode(t *testing.T) {
	g := newRig(t, nil)
	g.configure(`{"uploadsPerMinute": 1000}`)
	// Two folders of one repository, each scanned alone.
	g.scan("ci", of("repository", repo)+"&branch=main", sarif("gosec", "G101"), 201, "")
	g.scan("ci", of("repository", "default/receipts")+"&branch=refs/heads/main&path=services/api/", sarif("gosec", "G102"), 201, `"path":"services/api"`)
	a := g.query("entities", repo)
	if len(a.Items) != 1 || len(a.Items[0].Scans) != 2 || a.Items[0].Scans[0].Path+a.Items[0].Scans[1].Path != "services/api" {
		t.Fatalf("%+v", a)
	}
	places := map[string]string{}
	for _, f := range a.Items[0].Findings {
		places[f.ID] = f.Location.Path
	}
	if places["G101"] != "main.go" || places["G102"] != "services/api/main.go" {
		t.Errorf("places %v", places)
	}

	for query, c := range map[string]struct {
		code int
		says string
	}{
		of("repository", repo) + "&branch=fix":                {422, "other_branch"},
		of("repository", repo) + "&path=../etc":               {400, "path is a folder"},
		of("repository", repo+"-image"):                       {422, "not_code"},
		of("repository", receipts):                            {400, "repository is a Repository's ref"},
		of("repository", repo) + "&" + of("entity", receipts): {400, "once"},
		of("entity", receipts) + "&path=a":                    {400, "for a repository"},
		of("entity", receipts) + "&category=a/b":              {400, "category"},
		of("entity", receipts) + "&kinds=virus":               {400, "kinds is a list"},
		of("entity", receipts) + "&sbom=yes":                  {400, "sbom is true or false"},
		"":                                                    {400, "either entity or image"},
	} {
		g.scan("ci", query, sarif("gosec", "G101"), c.code, c.says)
	}

	// The sender says what was looked for when the file can't.
	g.scan("ci", of("repository", repo), sarif("Trivy"), 422, "kinds_unknown")
	if a := g.scan("ci", of("repository", repo)+"&kinds=secret,configuration", sarif("Trivy"), 201, ""); strings.Join(a.Scans[0].Kinds, " ") != "configuration secret" {
		t.Errorf("kinds %v", a.Scans[0].Kinds)
	}
	for body, code := range map[string]string{spdx("a 1"): "unreadable", "{}": "unreadable", `{"bomFormat": "CycloneDX", "specVersion": "1.6", "components": []}`: "no_scan",
		`{"bomFormat": "CycloneDX", "specVersion": "1.6", "vulnerabilities": []}`: "no_tool"} {
		g.scan("ci", of("entity", receipts), body, 422, code)
	}
	g.scan("ci", of("entity", receipts), strings.Repeat(" ", 32<<20+1), 413, "over 32 MiB")
}

func TestWhoMayScan(t *testing.T) {
	g := newRig(t, nil)
	before := len(contracts.AuditEvents())
	doc, image := cdx("trivy", today, "CVE-2026-0001"), name+"@"+digest("a")
	g.scan("", of("entity", receipts), doc, 401, "sign in")
	g.scan("ci", of("entity", billing), doc, 403, "needs scan-upload.scan.create on "+billing)
	g.scan("lister", of("entity", receipts), doc, 403, "")
	g.scan("scanner", of("image", "nginx@"+digest("a")), doc, 201, "docker.io/library/nginx")
	g.scan("ci", of("image", image), doc, 201, "")
	g.repos = []string{"mine", "receipts"}
	g.scan("ci", of("image", image), doc, 403, "on every Repository")
	g.repos = []string{"receipts"}
	g.scan("ci", of("image", image), cdx("trivy", today), 201, "")
	if rec := g.do("DELETE", "/api/scan-upload/scans?"+of("image", image), "nobody", ""); rec.Code != 403 {
		t.Errorf("anyone can remove one: %d", rec.Code)
	}

	if err := g.s.audit.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	got := map[string]map[string]any{}
	for _, e := range contracts.AuditEvents()[before:] {
		got[fmt.Sprint(e.Type, " ", e.Outcome, " ", e.Data["subject"], " ", e.Data["findings"])] = e.Data
	}
	for _, want := range []string{"create success " + image + " 1", "create success " + image + " 0", "create denied " + billing + " <nil>", "delete denied " + image + " <nil>"} {
		if got["scan-upload.scan."+want] == nil {
			t.Errorf("not audited: %s in %v", want, got)
		}
	}
	// Making a problem disappear with an empty file leaves a trace.
	if d := got["scan-upload.scan.create success "+image+" 0"]; fmt.Sprint(d["before"]) != "1" || d["tools"] != "trivy" {
		t.Errorf("an empty one after one with a problem: %v", d)
	}
}

func TestScansSent(t *testing.T) {
	g := newRig(t, nil)
	get := func(who, query string, code int) (a scanAnswer) {
		t.Helper()
		rec := g.do("GET", "/api/scan-upload/scans?"+query, who, "")
		if rec.Code != code {
			t.Errorf("%s asks %s: %d %s, want %d", who, query, rec.Code, rec.Body, code)
		}
		json.Unmarshal(rec.Body.Bytes(), &a)
		return a
	}
	remove := func(query string, code int) {
		t.Helper()
		if rec := g.do("DELETE", "/api/scan-upload/scans?"+query, "ci", ""); rec.Code != code {
			t.Errorf("remove %s: %d %s, want %d", query, rec.Code, rec.Body, code)
		}
	}
	at := of("entity", receipts)
	if a := get("ci", at, 200); a.Scans == nil || len(a.Scans) != 0 {
		t.Errorf("before: %+v", a)
	}
	g.scan("ci", at, cdx("trivy", today, "CVE-2026-0001"), 201, "")
	g.scan("ci", at+"&category=web", cdx("trivy", today, "CVE-2026-0002"), 201, "")
	g.scan("ci", at, sarif("gitleaks"), 201, "")
	if a := get("ci", at, 200); len(a.Scans) != 3 || a.Scans[2].Category != "web" || !a.Scans[0].Counts || a.Scans[0].SentBy != "serviceaccount:default/ci" {
		t.Errorf("after: %+v", a)
	}
	get("lister", at, 403)
	get("ci", of("image", name+"@"+digest("a")), 400)
	remove(at+"&category=web", 400)
	remove(at+"&tool=Trivy&category=web", 204)
	remove(at+"&tool=trivy&category=web", 404)
	if a := get("ci", at, 200); len(a.Scans) != 2 {
		t.Errorf("one removed: %+v", a)
	}
	remove(at, 204)
	if a := get("ci", at, 200); len(a.Scans) != 0 {
		t.Errorf("all removed: %+v", a)
	}
}

// Scans and software lists share one room, and one image has at most as many
// scans as an answer can hold.
func TestRoomForScans(t *testing.T) {
	storetest.Run(t, migrations, func(t *testing.T, env *storetest.Env) {
		g := newRig(t, env.Open(t))
		g.configure(`{"uploadsPerMinute": 1000}`)
		image := name + "@" + digest("a")
		doc := cdx("trivy", today, "CVE-2026-0001")
		for i := range findings.MaxScans {
			g.scan("ci", of("image", image)+fmt.Sprint("&category=", i), doc, 201, "")
		}
		g.scan("ci", of("image", image)+"&category=more", doc, 422, "too_many_scans")
		g.scan("ci", of("image", image)+"&category=1", doc, 201, "") // takes the place of one

		for i := range maxImages {
			g.now = g.now.Add(1)
			g.scan("ci", of("image", name+"@sha256:"+fmt.Sprintf("%064x", i)), doc, 201, "")
		}
		var n int
		if err := g.s.db.Row(t.Context(), `SELECT COUNT(DISTINCT subject) FROM scans`, nil, &n); err != nil || n != maxImages {
			t.Errorf("%d images kept, %v", n, err)
		}
		if g.unsafe("images", image) != "" {
			t.Error("the oldest image was kept, all or in part")
		}
		full := *g.s.cfg.Load()
		if err := g.s.db.Row(t.Context(), `SELECT SUM(size) FROM scans`, nil, &full.MaxKeptBytes); err != nil {
			t.Fatal(err)
		}
		g.s.cfg.Store(&full)
		g.scan("ci", of("image", image), doc, 429, "take all the room")
		g.send("ci", "image", image, spdx("a 1"), 429, "take all the room")
		full.MaxKeptBytes += 10
		g.scan("scanner", of("image", "quay.io/acme/other@"+digest("a")), doc, 503, "no room for more")
	})
}

// No secret or line of code that a scanner quotes is kept, told or audited.
func TestNoSecretIsKept(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(t.Context(), store.Options{DataDir: dir, Migrations: migrations})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	g := newRig(t, db)
	before := len(contracts.AuditEvents())
	planted := []string{"Z3MHB4XN", "hunter2", "Xk29dL"}
	seen := func(where, s string) {
		for _, p := range planted {
			if strings.Contains(s, p) {
				t.Errorf("a secret is in %s", where)
			}
		}
	}
	for _, name := range []string{"gitleaks", "trivy-fs", "semgrep", "gosec"} {
		file := recorded(t, name+".sarif")
		rec := g.do("POST", "/api/scan-upload/scans?"+of("repository", repo), "ci", file)
		if rec.Code != http.StatusCreated {
			t.Fatalf("%s: %d %s", name, rec.Code, rec.Body)
		}
		seen("the answer", rec.Body.String())
	}
	if err := g.s.audit.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal([]any{g.query("entities", repo), contracts.AuditEvents()[before:]})
	seen("what is told", string(b))
	if err := g.s.db.Each(t.Context(), `SELECT contents FROM scans`, nil, func(scan func(...any) error) error {
		var zipped []byte
		var it json.RawMessage
		if err := scan(&zipped); err != nil {
			return err
		}
		defer func() { seen("the database", string(it)) }()
		return unzip(zipped, &it)
	}); err != nil {
		t.Fatal(err)
	}
}

// An installation that keeps the plugin's old name keeps its address,
// permissions and SBOMs.
func TestUnderAnotherName(t *testing.T) {
	s := &server{name: "software-source-upload"}
	b, _ := json.Marshal(s.manifest())
	for _, want := range []string{`"mount":"/software-source-upload"`, `"software-source-upload.sbom.create"`, `"software-source-upload.scan.create"`, `"name":"software-source-upload"`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("no %s in its manifest", want)
		}
	}
}

// Files are sent to it, never webhooks.
func TestTakesNoWebhook(t *testing.T) {
	g := newRig(t, nil)
	if rec := g.do("POST", "/_kigumi/cap/security-source.v1/tools/main/hooks", "", "{}"); rec.Code != http.StatusNotFound {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}
