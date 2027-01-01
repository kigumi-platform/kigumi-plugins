// Command forge is the demo's git host and container registry: it answers
// the part of GitHub Enterprise's API the scm plugin reads (a repository,
// its branches, pull requests and the files they change, commit statuses)
// for the repositories in its state, and, asked on /-/, pushes a commit,
// opens a pull request or pushes an image, sending the webhook a real host
// would: GitHub's push and pull_request events, signed, to scm, and a
// distribution registry's notification to registry; and the OCI
// Distribution API's reads of its images (oci.go). On /prometheus it answers
// a query as Prometheus would, about acme's databases, on /sonarqube as
// SonarQube would, about its code (sonar.go), and on /dependencytrack as
// Dependency-Track would, about what is in it (track.go). It serves https with a
// certificate of its own, made once in --tls-dir (cert.pem, which scm trusts
// by its caFile, and key.pem), as a host on a private CA would. Demo only:
// loopback only, state in memory.
//
//	curl --cacert data/forge/cert.pem -X POST https://127.0.0.1:8097/-/push -d '{"repo":"acme/platform","branch":"main","files":["services/receipts/main.go"]}'
//	curl --cacert data/forge/cert.pem -X POST https://127.0.0.1:8097/-/pull -d '{"repo":"acme/platform","source":"fix-retry","title":"Retry failed uploads","files":["services/receipts/retry.go"]}'
//	curl --cacert data/forge/cert.pem -X POST https://127.0.0.1:8097/-/image -d '{"repository":"acme/receipts","tag":"v1.6.0"}'
package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"flag"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

type pull struct {
	Number    int       `json:"number"`
	Title     string    `json:"title"`
	State     string    `json:"state"` // open, closed or merged
	Draft     bool      `json:"draft"`
	Source    string    `json:"source"`
	Target    string    `json:"target"`
	Author    string    `json:"author"`
	Files     []string  `json:"files"`
	SHA       string    `json:"-"`
	UpdatedAt time.Time `json:"-"`
}

type repo struct {
	branches map[string]string // name -> head commit
	order    []string          // branches, the default first
	pulls    []*pull
	files    map[string][]string  // commit -> the files it changed
	when     map[string]time.Time // commit -> when it was made
}

type forge struct {
	mu       sync.Mutex
	listen   string
	repos    map[string]*repo
	scmHook  string
	scmKey   string
	regHook  string
	regKey   string
	regRead  string
	statuses []string
	// sonarqube's: where its webhook goes, its secret and the read token.
	sonarHook, sonarKey, sonarRead string
	sonars                         map[string]*sonarProject
	// The same of Dependency-Track.
	trackHook, trackKey, trackRead string
	tracks                         []*trackVersion
	// byCommit are the statuses of each commit, owner/name@sha, newest
	// first, as GitHub lists them.
	byCommit map[string][]map[string]any
	// oci are the registry's repositories, blobs its manifests and
	// configs, by digest.
	oci   map[string]*ociRepo
	blobs map[string]ociBlob
}

func main() {
	f := &forge{repos: map[string]*repo{}, byCommit: map[string][]map[string]any{}, oci: map[string]*ociRepo{}, blobs: map[string]ociBlob{}}
	flag.StringVar(&f.listen, "listen", "127.0.0.1:8097", "address to serve on")
	flag.StringVar(&f.scmHook, "scm-hook", "", "where to send git webhooks, scm's hooks URL")
	scmSecret := flag.String("scm-secret-file", "", "file with the git webhooks' signing secret")
	flag.StringVar(&f.regHook, "registry-hook", "", "where to send registry notifications, registry's hooks URL")
	regSecret := flag.String("registry-secret-file", "", "file with the registry notifications' token")
	regRead := flag.String("registry-read-file", "", "file with the password /token takes for reading the registry; unset, anyone reads")
	flag.StringVar(&f.sonarHook, "sonarqube-hook", "", "where to send SonarQube's webhook, the sonarqube plugin's hooks URL")
	sonarSecret := flag.String("sonarqube-secret-file", "", "file with the secret that signs SonarQube's webhook")
	sonarRead := flag.String("sonarqube-read-file", "", "file with the token that reads SonarQube")
	flag.StringVar(&f.trackHook, "dependencytrack-hook", "", "where to send Dependency-Track's webhook, the dependencytrack plugin's hooks URL")
	trackSecret := flag.String("dependencytrack-secret-file", "", "file with the secret that signs Dependency-Track's webhook")
	trackRead := flag.String("dependencytrack-read-file", "", "file with the API key that reads Dependency-Track")
	tlsDir := flag.String("tls-dir", "data/forge", "directory of its certificate and key, made when missing")
	flag.Parse()
	cert, key, err := certificate(*tlsDir)
	if err != nil {
		log.Fatal(err)
	}
	f.scmKey, f.regKey, f.regRead = readSecret(*scmSecret), readSecret(*regSecret), readSecret(*regRead)
	f.sonarKey, f.sonarRead, f.sonars = readSecret(*sonarSecret), readSecret(*sonarRead), sonarProjects()
	f.trackKey, f.trackRead, f.tracks = readSecret(*trackSecret), readSecret(*trackRead), trackVersions()
	f.seed()
	// Dated by the certificate, which is kept: the same images each time the
	// demo starts, since plugins remember which ones run.
	st, err := os.Stat(cert)
	if err != nil {
		log.Fatal(err)
	}
	f.seedImages(st.ModTime())

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v3/repos/{owner}/{name}", f.repo(f.getRepo))
	mux.HandleFunc("GET /api/v3/repos/{owner}/{name}/branches", f.repo(f.listBranches))
	mux.HandleFunc("GET /api/v3/repos/{owner}/{name}/branches/{branch...}", f.repo(f.getBranch))
	mux.HandleFunc("GET /api/v3/repos/{owner}/{name}/pulls", f.repo(f.listPulls))
	mux.HandleFunc("GET /api/v3/repos/{owner}/{name}/pulls/{n}", f.repo(f.getPull))
	mux.HandleFunc("GET /api/v3/repos/{owner}/{name}/pulls/{n}/files", f.repo(f.pullFiles))
	mux.HandleFunc("GET /api/v3/repos/{owner}/{name}/compare/{spec...}", f.repo(f.compare))
	mux.HandleFunc("GET /api/v3/repos/{owner}/{name}/commits/{sha}", f.repo(f.commit))
	mux.HandleFunc("POST /api/v3/repos/{owner}/{name}/statuses/{sha}", f.repo(f.status))
	mux.HandleFunc("GET /api/v3/repos/{owner}/{name}/statuses/{sha}", f.repo(f.listStatuses))
	mux.HandleFunc("POST /-/push", f.push)
	mux.HandleFunc("POST /-/pull", f.openPull)
	mux.HandleFunc("POST /-/image", f.pushImage)
	mux.HandleFunc("GET /token", f.token)
	mux.HandleFunc("GET /v2/", f.v2)
	mux.HandleFunc("POST /prometheus/api/v1/query", databases)
	mux.HandleFunc("GET /sonarqube/api/", f.sonar)
	mux.HandleFunc("POST /-/analysis", f.analyze)
	mux.HandleFunc("GET /dependencytrack/api/v1/", f.track)
	mux.HandleFunc("POST /-/sbom", f.upload)
	mux.HandleFunc("GET /-/statuses", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		writeJSON(w, http.StatusOK, f.statuses)
	})
	log.Printf("git host and registry on https://%s", f.listen)
	log.Fatal(http.ListenAndServeTLS(f.listen, cert, key, mux))
}

// databases answers what Prometheus has of acme's databases: production is
// on a PostgreSQL whose support ends soon (eoldates).
func databases(w http.ResponseWriter, r *http.Request) {
	result := []any{}
	if r.FormValue("query") == "pg_static" {
		for service, version := range map[string]string{"receipts-db-prod": "14.9.0", "receipts-db-dev": "17.2.0"} {
			result = append(result, map[string]any{"value": []any{time.Now().Unix(), "1"},
				"metric": map[string]string{"__name__": "pg_static", "namespace": "dev", "service": service, "short_version": version}})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "success", "data": map[string]any{"resultType": "vector", "result": result}})
}

// certificate answers the files of forge's certificate for 127.0.0.1 and
// its key, made in dir the first time.
func certificate(dir string) (cert, key string, err error) {
	cert, key = filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	if _, err := os.Stat(key); err == nil {
		return cert, key, nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", "", err
	}
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", "", err
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: "forge, the kigumi demo's git host"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().AddDate(5, 0, 0),
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, DNSNames: []string{"localhost"},
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true, IsCA: true}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		return "", "", err
	}
	kb, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		return "", "", err
	}
	if err := os.WriteFile(key, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb}), 0o600); err != nil {
		return "", "", err
	}
	return cert, key, os.WriteFile(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644)
}

func readSecret(file string) string {
	if file == "" {
		return ""
	}
	b, err := os.ReadFile(file)
	if err != nil {
		log.Fatal(err)
	}
	return strings.TrimSpace(strings.SplitN(string(b), "\n", 2)[0])
}

// seed is the monorepo the billing services are kept in, with a few pull
// requests: one for each service's folder, a draft and one merged.
func (f *forge) seed() {
	r := &repo{branches: map[string]string{}, files: map[string][]string{}, when: map[string]time.Time{}}
	now := time.Now().UTC()
	for i, b := range []string{"main", "fix-receipt-retry", "invoices-pdf", "lint-rules"} {
		r.branches[b] = sha()
		r.when[r.branches[b]] = now.Add(-time.Duration(i*20+1) * time.Hour)
		r.order = append(r.order, b)
	}
	add := func(title, state, source, author string, draft bool, age time.Duration, files ...string) {
		p := &pull{Number: len(r.pulls) + 1, Title: title, State: state, Draft: draft, Source: source, Target: "main",
			Author: author, Files: files, SHA: r.branches[source], UpdatedAt: now.Add(-age)}
		if p.SHA == "" {
			p.SHA = sha()
		}
		r.pulls = append(r.pulls, p)
	}
	add("Retry receipt uploads that time out", "open", "fix-receipt-retry", "bob", false, 2*time.Hour, "services/receipts/upload.go", "services/receipts/upload_test.go")
	add("Render invoices as PDF", "open", "invoices-pdf", "carol", true, 26*time.Hour, "services/invoices/pdf.go")
	add("Stricter lint rules", "open", "lint-rules", "alice", false, 50*time.Hour, "tools/lint.sh")
	add("Keep receipts for seven years", "merged", "receipts-retention", "bob", false, 5*24*time.Hour, "services/receipts/retention.go")
	f.repos["acme/platform"] = r
	// A check each, as CI would have left them.
	status := func(branch, state, context, desc string) {
		f.byCommit["acme/platform@"+r.branches[branch]] = []map[string]any{{"id": len(f.byCommit) + 1, "state": state, "context": context, "description": desc,
			"created_at": now.Format(time.RFC3339), "updated_at": now.Format(time.RFC3339)}}
	}
	status("fix-receipt-retry", "success", "ci/test", "All tests passed")
	status("lint-rules", "failure", "ci/lint", "3 files don't pass")
}

func sha() string {
	b := make([]byte, 20)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func (f *forge) base() string { return "https://" + f.listen }

// repo answers 404 for a repository forge doesn't have, else calls h with
// it, locked.
func (f *forge) repo(h func(http.ResponseWriter, *http.Request, string, *repo)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		full := r.PathValue("owner") + "/" + r.PathValue("name")
		f.mu.Lock()
		defer f.mu.Unlock()
		rp := f.repos[full]
		if rp == nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
			return
		}
		h(w, r, full, rp)
	}
}

func (f *forge) repoJSON(full string, r *repo) map[string]any {
	owner, name, _ := strings.Cut(full, "/")
	return map[string]any{"id": 1, "name": name, "full_name": full, "private": false, "default_branch": r.order[0],
		"owner":    map[string]any{"login": owner, "id": 1},
		"html_url": f.base() + "/" + full, "clone_url": f.base() + "/" + full + ".git", "ssh_url": "git@127.0.0.1:" + full + ".git"}
}

func (f *forge) getRepo(w http.ResponseWriter, _ *http.Request, full string, r *repo) {
	writeJSON(w, http.StatusOK, f.repoJSON(full, r))
}

func (f *forge) listBranches(w http.ResponseWriter, _ *http.Request, _ string, r *repo) {
	out := []any{}
	for _, b := range r.order {
		out = append(out, map[string]any{"name": b, "commit": map[string]any{"sha": r.branches[b]}})
	}
	writeJSON(w, http.StatusOK, out)
}

func (f *forge) getBranch(w http.ResponseWriter, req *http.Request, _ string, r *repo) {
	b := req.PathValue("branch")
	head, ok := r.branches[b]
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"message": "Branch not found"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"name": b, "commit": map[string]any{"sha": head}})
}

func (f *forge) pullJSON(full string, p *pull) map[string]any {
	state := p.State
	if state == "merged" {
		state = "closed"
	}
	out := map[string]any{"number": p.Number, "title": p.Title, "state": state, "draft": p.Draft, "merged": p.State == "merged",
		"html_url": f.base() + "/" + full + "/pull/" + strconv.Itoa(p.Number),
		"user":     map[string]any{"login": p.Author},
		"head":     map[string]any{"ref": p.Source, "sha": p.SHA, "repo": map[string]any{"full_name": full}},
		"base":     map[string]any{"ref": p.Target, "sha": sha(), "repo": map[string]any{"full_name": full}},
		"labels":   []any{}, "created_at": p.UpdatedAt.Format(time.RFC3339), "updated_at": p.UpdatedAt.Format(time.RFC3339)}
	if p.State == "merged" {
		out["merged_at"] = p.UpdatedAt.Format(time.RFC3339)
	}
	return out
}

// listPulls answers the pull requests in state (open, closed or all),
// newest first, a page at a time as GitHub does.
func (f *forge) listPulls(w http.ResponseWriter, req *http.Request, full string, r *repo) {
	state := cmpOr(req.URL.Query().Get("state"), "open")
	var ps []*pull
	for _, p := range r.pulls {
		if state == "all" || state == "open" && p.State == "open" || state == "closed" && p.State != "open" {
			ps = append(ps, p)
		}
	}
	slices.SortFunc(ps, func(a, b *pull) int { return b.UpdatedAt.Compare(a.UpdatedAt) })
	page, _ := strconv.Atoi(req.URL.Query().Get("page"))
	per, _ := strconv.Atoi(req.URL.Query().Get("per_page"))
	page, per = max(page, 1), cmpOrInt(per, 30)
	out := []any{}
	for i := (page - 1) * per; i < len(ps) && i < page*per; i++ {
		out = append(out, f.pullJSON(full, ps[i]))
	}
	if page*per < len(ps) {
		w.Header().Set("Link", fmt.Sprintf(`<%s/api/v3/repos/%s/pulls?state=%s&page=%d&per_page=%d>; rel="next"`, f.base(), full, state, page+1, per))
	}
	writeJSON(w, http.StatusOK, out)
}

func (f *forge) pullOf(w http.ResponseWriter, req *http.Request, r *repo) *pull {
	n, _ := strconv.Atoi(req.PathValue("n"))
	for _, p := range r.pulls {
		if p.Number == n {
			return p
		}
	}
	writeJSON(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
	return nil
}

func (f *forge) getPull(w http.ResponseWriter, req *http.Request, full string, r *repo) {
	if p := f.pullOf(w, req, r); p != nil {
		writeJSON(w, http.StatusOK, f.pullJSON(full, p))
	}
}

func filesJSON(files []string) []any {
	out := []any{}
	for _, file := range files {
		out = append(out, map[string]any{"filename": file, "status": "modified"})
	}
	return out
}

func (f *forge) pullFiles(w http.ResponseWriter, req *http.Request, _ string, r *repo) {
	if p := f.pullOf(w, req, r); p != nil {
		if req.URL.Query().Get("page") > "1" {
			writeJSON(w, http.StatusOK, []any{})
			return
		}
		writeJSON(w, http.StatusOK, filesJSON(p.Files))
	}
}

// compare answers the files the head commit of base...head changed: forge
// keeps no history beyond each commit's own files.
func (f *forge) compare(w http.ResponseWriter, req *http.Request, _ string, r *repo) {
	_, head, _ := strings.Cut(req.PathValue("spec"), "...")
	writeJSON(w, http.StatusOK, map[string]any{"status": "ahead", "files": filesJSON(r.files[head])})
}

func (f *forge) commit(w http.ResponseWriter, req *http.Request, _ string, r *repo) {
	s := req.PathValue("sha")
	at := r.when[s].Format(time.RFC3339)
	who := map[string]any{"name": "forge", "email": "forge@example.com", "date": at}
	writeJSON(w, http.StatusOK, map[string]any{"sha": s, "files": filesJSON(r.files[s]),
		"commit": map[string]any{"message": "", "author": who, "committer": who}})
}

// listStatuses answers a commit's statuses, newest first.
func (f *forge) listStatuses(w http.ResponseWriter, req *http.Request, full string, _ *repo) {
	writeJSON(w, http.StatusOK, append([]map[string]any{}, f.byCommit[full+"@"+req.PathValue("sha")]...))
}

func (f *forge) status(w http.ResponseWriter, req *http.Request, full string, _ *repo) {
	var b struct{ State, Context, Description string }
	json.NewDecoder(io.LimitReader(req.Body, 1<<16)).Decode(&b)
	f.statuses = append(f.statuses, fmt.Sprintf("%s@%s %s: %s %s", full, req.PathValue("sha"), b.Context, b.State, b.Description))
	k := full + "@" + req.PathValue("sha")
	st := map[string]any{"id": len(f.statuses), "state": b.State, "context": b.Context, "description": b.Description,
		"created_at": time.Now().UTC().Format(time.RFC3339), "updated_at": time.Now().UTC().Format(time.RFC3339)}
	f.byCommit[k] = append([]map[string]any{st}, f.byCommit[k]...)
	log.Printf("status on %s@%s: %s %s", full, req.PathValue("sha"), b.Context, b.State)
	writeJSON(w, http.StatusCreated, map[string]any{"id": len(f.statuses), "state": b.State, "context": b.Context})
}

// push makes a commit on a branch, changing files, and tells scm.
func (f *forge) push(w http.ResponseWriter, req *http.Request) {
	var in struct {
		Repo, Branch, Message, Author string
		Files                         []string
	}
	if json.NewDecoder(io.LimitReader(req.Body, 1<<16)).Decode(&in) != nil || in.Branch == "" || len(in.Files) == 0 {
		http.Error(w, `want {"repo": "acme/platform", "branch": "main", "files": [...]}`, http.StatusBadRequest)
		return
	}
	in.Repo, in.Message, in.Author = cmpOr(in.Repo, "acme/platform"), cmpOr(in.Message, "Update "+in.Files[0]), cmpOr(in.Author, "bob")
	f.mu.Lock()
	r := f.repos[in.Repo]
	if r == nil {
		f.mu.Unlock()
		http.Error(w, "no such repository", http.StatusNotFound)
		return
	}
	before, created := r.branches[in.Branch], false
	if before == "" {
		before, created = strings.Repeat("0", 40), true
		r.order = append(r.order, in.Branch)
	}
	after := sha()
	r.branches[in.Branch], r.files[after], r.when[after] = after, in.Files, time.Now().UTC()
	repoJSON := f.repoJSON(in.Repo, r)
	f.mu.Unlock()
	commit := map[string]any{"id": after, "distinct": true, "message": in.Message, "timestamp": time.Now().UTC().Format(time.RFC3339),
		"url":    f.base() + "/" + in.Repo + "/commit/" + after,
		"author": map[string]any{"name": in.Author, "email": in.Author + "@example.com", "username": in.Author},
		"added":  []string{}, "removed": []string{}, "modified": in.Files}
	body := map[string]any{"ref": "refs/heads/" + in.Branch, "before": before, "after": after, "created": created, "deleted": false, "forced": false,
		"compare": f.base() + "/" + in.Repo + "/compare/" + before[:12] + "..." + after[:12],
		"commits": []any{commit}, "head_commit": commit, "repository": repoJSON,
		"pusher": map[string]any{"name": in.Author, "email": in.Author + "@example.com"},
		"sender": map[string]any{"login": in.Author, "id": 2}}
	f.sendGit(w, "push", body, map[string]any{"after": after})
}

// openPull opens a pull request from a new branch and tells scm.
func (f *forge) openPull(w http.ResponseWriter, req *http.Request) {
	var in struct {
		Repo, Source, Target, Title, Author string
		Draft                               bool
		Files                               []string
	}
	if json.NewDecoder(io.LimitReader(req.Body, 1<<16)).Decode(&in) != nil || in.Source == "" || in.Title == "" || len(in.Files) == 0 {
		http.Error(w, `want {"repo": "acme/platform", "source": "<branch>", "title": "...", "files": [...]}`, http.StatusBadRequest)
		return
	}
	in.Repo, in.Target, in.Author = cmpOr(in.Repo, "acme/platform"), cmpOr(in.Target, "main"), cmpOr(in.Author, "bob")
	f.mu.Lock()
	r := f.repos[in.Repo]
	if r == nil {
		f.mu.Unlock()
		http.Error(w, "no such repository", http.StatusNotFound)
		return
	}
	head := sha()
	if _, ok := r.branches[in.Source]; !ok {
		r.order = append(r.order, in.Source)
	}
	r.branches[in.Source], r.files[head], r.when[head] = head, in.Files, time.Now().UTC()
	// As GitHub does: a push to the branch of an open pull request updates it.
	action := "opened"
	var p *pull
	for _, open := range r.pulls {
		if open.State == "open" && open.Source == in.Source && open.Target == in.Target {
			p, action = open, "synchronize"
			p.Files, p.SHA, p.UpdatedAt = in.Files, head, time.Now().UTC()
		}
	}
	if p == nil {
		p = &pull{Number: len(r.pulls) + 1, Title: in.Title, State: "open", Draft: in.Draft, Source: in.Source, Target: in.Target,
			Author: in.Author, Files: in.Files, SHA: head, UpdatedAt: time.Now().UTC()}
		r.pulls = append(r.pulls, p)
	}
	body := map[string]any{"action": action, "number": p.Number, "pull_request": f.pullJSON(in.Repo, p),
		"repository": f.repoJSON(in.Repo, r), "sender": map[string]any{"login": in.Author, "id": 2}}
	f.mu.Unlock()
	f.sendGit(w, "pull_request", body, map[string]any{"number": p.Number, "sha": head})
}

// sendGit sends a GitHub webhook of event to scm, signed, and answers the
// caller what scm answered.
func (f *forge) sendGit(w http.ResponseWriter, event string, body, answer map[string]any) {
	b, _ := json.Marshal(body)
	h := http.Header{"Content-Type": {"application/json"}, "X-GitHub-Event": {event}, "X-GitHub-Delivery": {sha()[:32]}}
	if f.scmKey != "" {
		m := hmac.New(sha256.New, []byte(f.scmKey))
		m.Write(b)
		h.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(m.Sum(nil)))
	}
	f.send(w, f.scmHook, h, b, answer)
}

// pushImage pushes a tag of an image, with a new digest, which /v2/
// serves, and tells
// registry as a distribution registry does.
func (f *forge) pushImage(w http.ResponseWriter, req *http.Request) {
	var in struct{ Repository, Tag, Actor string }
	if json.NewDecoder(io.LimitReader(req.Body, 1<<16)).Decode(&in) != nil || in.Repository == "" || in.Tag == "" {
		http.Error(w, `want {"repository": "acme/receipts", "tag": "v1.6.0"}`, http.StatusBadRequest)
		return
	}
	digest := f.pushTag(in.Repository, in.Tag)
	ev := map[string]any{"id": sha()[:32], "timestamp": time.Now().UTC().Format(time.RFC3339Nano), "action": "push",
		"target": map[string]any{"mediaType": "application/vnd.oci.image.manifest.v1+json", "size": 1234, "digest": digest,
			"repository": in.Repository, "tag": in.Tag, "url": f.base() + "/v2/" + in.Repository + "/manifests/" + digest},
		"request": map[string]any{"host": f.listen, "method": "PUT"},
		"actor":   map[string]any{"name": cmpOr(in.Actor, "ci")},
		"source":  map[string]any{"addr": f.listen}}
	b, _ := json.Marshal(map[string]any{"events": []any{ev}})
	h := http.Header{"Content-Type": {"application/vnd.docker.distribution.events.v1+json"}}
	if f.regKey != "" {
		h.Set("Authorization", "Bearer "+f.regKey)
	}
	f.send(w, f.regHook, h, b, map[string]any{"digest": digest})
}

func (f *forge) send(w http.ResponseWriter, url string, h http.Header, body []byte, answer map[string]any) {
	if url == "" {
		answer["sent"] = false
		writeJSON(w, http.StatusOK, answer)
		return
	}
	req, _ := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	req.Header = h
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		http.Error(w, "the webhook couldn't be sent: "+err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	got, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	log.Printf("webhook to %s: %d %s", url, resp.StatusCode, bytes.TrimSpace(got))
	answer["sent"], answer["status"], answer["answer"] = true, resp.StatusCode, json.RawMessage(validJSON(got))
	writeJSON(w, http.StatusOK, answer)
}

func validJSON(b []byte) []byte {
	if json.Valid(b) {
		return b
	}
	q, _ := json.Marshal(string(b))
	return q
}

func cmpOr(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

func cmpOrInt(n, def int) int {
	if n <= 0 {
		return def
	}
	return n
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}
