// Command scanner is the demo's stand-in for a security scanner in a
// scheduled job. With -lists it writes the two public lists security reads,
// made up. Without, it does what scan-upload/examples/scan-images.yaml does
// each night: it asks kigumi which images run, looks into their SBOMs at
// forge for software with a problem, and sends what it finds. It also sends
// what a secret scanner found in acme/platform. All problems are made up.
package main

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// problem is a made-up vulnerability of a package, in every version up to
// the one with the fix.
type problem struct {
	id, pkg, version, fixed string // version is the one that has it
	severity                string
	score, likely           float64
	attacked                int // days since it is attacked, 0 when it isn't
	title                   string
}

var problems = []problem{
	{"CVE-2026-90001", "node", "20.19.2", "", "high", 8.1, 0.71, 12, "Requests with a broken header can run code"},
	{"CVE-2026-90002", "libssl3", "3.0.15-1", "3.0.15-1+deb12u1", "critical", 9.8, 0.04, 0, "A long certificate name writes past the end of a buffer"},
	{"CVE-2026-90003", "libssl3", "3.0.15-1", "3.0.15-1+deb12u1", "medium", 5.3, 0.002, 0, "Slow answers tell the length of a key"},
	{"CVE-2026-90004", "ledger-client", "2.8.1", "2.8.2", "high", 7.5, 0.18, 0, "Amounts in a crafted file are read as code"},
	{"CVE-2026-90005", "ledger-client", "3.0.0", "3.0.1", "high", 7.4, 0.003, 0, "A long account name stops the service"},
	{"CVE-2026-90006", "node", "22.14.0", "22.15.0", "medium", 6.1, 0.006, 0, "Some addresses pass a check that should refuse them"},
	{"CVE-2026-90007", "ledger-client", "3.0.0", "", "low", 3.1, 0.001, 0, "Logs can hold the name of an account"},
}

var (
	core  = flag.String("kigumi", "http://127.0.0.1:8080", "kigumi's address")
	forge = flag.String("forge", "https://127.0.0.1:8097", "the registry's address")
	ca    = flag.String("ca", "data/forge/cert.pem", "forge's certificate")
	read  = flag.String("read-file", "data/registry-secrets/forge-read", "file with the registry's read credential")
	ci    = flag.String("issuer", "http://127.0.0.1:8093", "the CI platform that signs the job's token")
	ask   = flag.String("request-token-file", "data/ci-request-token", "file with what the CI platform wants for one")
	lists = flag.String("lists", "", "write the public lists to this folder, and end")
	every = flag.Duration("every", 5*time.Second, "how often to look for images without a scan")
)

func main() {
	flag.Parse()
	if *lists != "" {
		if err := writeLists(*lists); err != nil {
			log.Fatal(err)
		}
		return
	}
	pem, err := os.ReadFile(*ca)
	for tries := 0; err != nil && tries < 50; tries++ { // forge makes it as it starts
		time.Sleep(200 * time.Millisecond)
		pem, err = os.ReadFile(*ca)
	}
	if err != nil {
		log.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(pem)
	j := &job{client: &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}}}
	last := ""
	for ; ; time.Sleep(*every) {
		if err := j.run(); err != nil {
			if err.Error() != last { // while kigumi starts
				log.Print(err)
			}
			last = err.Error()
		} else {
			last = ""
		}
	}
}

func writeLists(dir string) error {
	now := time.Now().UTC()
	known := []any{}
	scores := "#model_version:demo,score_date:" + now.Format(time.RFC3339) + "\ncve,epss,percentile\n"
	for _, p := range problems {
		scores += fmt.Sprintf("%s,%g,0.5\n", p.id, p.likely)
		if p.attacked > 0 {
			known = append(known, map[string]any{"cveID": p.id, "dateAdded": now.AddDate(0, 0, -p.attacked).Format(time.DateOnly), "dueDate": now.AddDate(0, 0, 21-p.attacked).Format(time.DateOnly)})
		}
	}
	b, _ := json.Marshal(map[string]any{"title": "Made up for the demo", "count": len(known), "vulnerabilities": known})
	for name, body := range map[string][]byte{"kev.json": b, "epss.csv": []byte(scores)} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path+".new", body, 0o644); err != nil {
			return err
		}
		if err := os.Rename(path+".new", path); err != nil {
			return err
		}
	}
	return nil
}

type job struct {
	client *http.Client
	token  string // kigumi's
	until  time.Time
	code   bool // the code was scanned
}

func (j *job) call(method, address string, hdr map[string]string, body, out any) error {
	b, _ := json.Marshal(body)
	if body == nil {
		b = nil
	}
	req, err := http.NewRequest(method, address, bytes.NewReader(b))
	if err != nil {
		return err
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	if b != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	r, err := j.client.Do(req)
	if err != nil {
		return err
	}
	defer r.Body.Close()
	got, _ := io.ReadAll(io.LimitReader(r.Body, 8<<20))
	if r.StatusCode >= 300 {
		return fmt.Errorf("%s %s: %s %.200s", method, req.URL.Path, r.Status, got)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(got, out)
}

func bearer(t string) map[string]string { return map[string]string{"Authorization": "Bearer " + t} }

func secret(file string) string {
	b, _ := os.ReadFile(file)
	return strings.TrimSpace(string(b))
}

// signIn swaps the token of the CI platform for a short one of the service
// account image-scanner, as kigumi auth exchange does.
func (j *job) signIn() error {
	if time.Now().Before(j.until) {
		return nil
	}
	var id struct{ Value string }
	if err := j.call("GET", *ci+"/token?repository_id=987655&repository=acme/scans&audience="+url.QueryEscape(*core), bearer(secret(*ask)), nil, &id); err != nil {
		return err
	}
	var got struct{ Token string }
	if err := j.call("POST", *core+"/api/_cap/token-exchange.v1/exchange", nil, map[string]string{"subjectToken": id.Value, "serviceAccount": "serviceaccount:default/image-scanner"}, &got); err != nil {
		return err
	}
	j.token, j.until = got.Token, time.Now().Add(5*time.Minute)
	return nil
}

func (j *job) run() error {
	if err := j.signIn(); err != nil {
		return err
	}
	var run struct {
		Items []struct {
			Image     string
			ScannedAt time.Time
		}
	}
	if err := j.call("GET", *core+"/api/security/images", bearer(j.token), nil, &run); err != nil {
		return err
	}
	host := strings.TrimPrefix(*forge, "https://") + "/"
	for _, i := range run.Items {
		at, digest, _ := strings.Cut(i.Image, "@")
		name, ours := strings.CutPrefix(at, host)
		if !ours || time.Since(i.ScannedAt) < 24*time.Hour {
			continue
		}
		found, err := j.scan(name, digest)
		if err != nil {
			log.Printf("can't scan %s: %v", i.Image, err)
			continue
		}
		if err := j.call("POST", *core+"/api/scan-upload/scans?image="+url.QueryEscape(i.Image), bearer(j.token), found, nil); err != nil {
			return err
		}
		log.Printf("sent a scan of %s", i.Image)
	}
	if j.code {
		return nil
	}
	err := j.call("POST", *core+"/api/scan-upload/scans?kinds=secret&repository="+url.QueryEscape("repository:default/acme-platform"), bearer(j.token), leaked, nil)
	j.code = err == nil
	return err
}

// scan is what is wrong with the software in an image, by its SBOM.
func (j *job) scan(name, digest string) (any, error) {
	req, _ := http.NewRequest("GET", *forge+"/token", nil)
	req.SetBasicAuth("scanner", secret(*read))
	var t struct{ Token string }
	if err := j.call("GET", *forge+"/token", map[string]string{"Authorization": req.Header.Get("Authorization")}, nil, &t); err != nil {
		return nil, err
	}
	var m struct{ Layers []struct{ Digest string } }
	if err := j.call("GET", *forge+"/v2/"+name+"/manifests/"+strings.Replace(digest, ":", "-", 1)+".sbom", bearer(t.Token), nil, &m); err != nil || len(m.Layers) == 0 {
		return nil, fmt.Errorf("no SBOM: %v", err)
	}
	var sbom struct {
		Components []struct{ Name, Version, Purl string }
	}
	if err := j.call("GET", *forge+"/v2/"+name+"/blobs/"+m.Layers[0].Digest, bearer(t.Token), nil, &sbom); err != nil {
		return nil, err
	}
	found, parts := []any{}, []any{}
	for _, c := range sbom.Components {
		if c.Purl == "" {
			continue
		}
		parts = append(parts, map[string]any{"type": "library", "bom-ref": c.Purl, "name": c.Name, "version": c.Version, "purl": c.Purl})
		for _, p := range problems {
			if p.pkg != c.Name || p.version != c.Version {
				continue
			}
			v := map[string]any{"id": p.id, "description": p.title + ". This problem is made up for the demo.", "affects": []any{map[string]any{"ref": c.Purl}},
				"ratings": []any{map[string]any{"severity": p.severity, "score": p.score, "method": "CVSSv31", "source": map[string]any{"name": "demo"}}}}
			if p.fixed != "" {
				v["recommendation"] = "Upgrade " + p.pkg + " to version " + p.fixed
			}
			found = append(found, v)
		}
	}
	return map[string]any{"bomFormat": "CycloneDX", "specVersion": "1.6", "components": parts, "vulnerabilities": found,
		"metadata": map[string]any{"timestamp": time.Now().UTC().Format(time.RFC3339), "tools": map[string]any{"components": []any{map[string]any{"type": "application", "name": "demo-scanner"}}}}}, nil
}

// leaked is a key in the code, as Gitleaks writes it. It opens nothing.
var leaked = map[string]any{"version": "2.1.0", "runs": []any{map[string]any{
	"tool": map[string]any{"driver": map[string]any{"name": "gitleaks", "rules": []any{map[string]any{"id": "generic-api-key", "shortDescription": map[string]any{"text": "A key for an API"}}}}},
	"results": []any{map[string]any{"ruleId": "generic-api-key", "message": map[string]any{"text": "A key for an API"},
		"locations": []any{map[string]any{"physicalLocation": map[string]any{"artifactLocation": map[string]any{"uri": "tools/old-import/config.js"}, "region": map[string]any{"startLine": 12}}}}}}}}}
