package main

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"time"
)

// forge's registry read side: the part of the OCI Distribution API the
// registry plugin reads (tags, manifests, config blobs), behind token auth
// as registries have it: /v2/ answers 401 with a Bearer challenge, /token
// gives a token for the read credential (--registry-read-file) by Basic
// auth. Images are made up, as manifests and configs without layers'
// contents: an image, an index of two platforms, Helm charts, a cosign
// signature and SBOMs.

type ociBlob struct {
	mediaType string
	body      []byte
}

// ociRepo is a repository's tags, each a manifest's digest.
type ociRepo struct {
	tags  map[string]string
	order []string
}

func digestOf(b []byte) string {
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// put keeps a blob or manifest and answers its digest. f.mu is held.
func (f *forge) put(mediaType string, v any) (string, int) {
	b, _ := json.Marshal(v)
	d := digestOf(b)
	f.blobs[d] = ociBlob{mediaType, b}
	return d, len(b)
}

// tag points repository's tag at digest. f.mu is held.
func (f *forge) tag(repository, tag, digest string) {
	r := f.oci[repository]
	if r == nil {
		r = &ociRepo{tags: map[string]string{}}
		f.oci[repository] = r
	}
	if _, ok := r.tags[tag]; !ok {
		r.order = append(r.order, tag)
	}
	r.tags[tag] = digest
}

// image makes an image for one platform, made at when, and answers its
// manifest's digest. f.mu is held.
func (f *forge) image(os, arch string, when time.Time, size int64) (string, int) {
	cfg, cfgSize := f.put("application/vnd.oci.image.config.v1+json", map[string]any{
		"created": when.UTC().Format(time.RFC3339), "os": os, "architecture": arch,
		"config": map[string]any{"Entrypoint": []string{"/receipts"}}})
	return f.put("application/vnd.oci.image.manifest.v1+json", map[string]any{
		"schemaVersion": 2, "mediaType": "application/vnd.oci.image.manifest.v1+json",
		"config": map[string]any{"mediaType": "application/vnd.oci.image.config.v1+json", "digest": cfg, "size": cfgSize},
		"layers": []any{
			map[string]any{"mediaType": "application/vnd.oci.image.layer.v1.tar+gzip", "digest": digestOf([]byte(cfg + "base")), "size": size * 3 / 4},
			map[string]any{"mediaType": "application/vnd.oci.image.layer.v1.tar+gzip", "digest": digestOf([]byte(cfg + "app")), "size": size / 4},
		}})
}

// contains tags an SBOM for the image digest, as cosign attach does: Debian,
// Node.js and a package of acme's own. f.mu is held.
func (f *forge) contains(repository, digest, debian, node, ledger string) {
	part := func(kind, name, version, purl string) map[string]any {
		c := map[string]any{"type": kind, "name": name, "version": version, "bom-ref": name}
		if purl != "" {
			c["purl"] = purl
		}
		return c
	}
	doc, size := f.put("application/vnd.cyclonedx+json", map[string]any{
		"bomFormat": "CycloneDX", "specVersion": "1.6", "version": 1,
		"metadata": map[string]any{"tools": map[string]any{"components": []any{map[string]any{"type": "application", "name": "forge"}}}},
		"components": []any{
			part("operating-system", "debian", debian, ""),
			part("application", "node", node, "pkg:generic/node@"+node),
			part("library", "libssl3", "3.0.15-1", "pkg:deb/debian/libssl3@3.0.15-1?distro=debian-"+debian),
			part("library", "ledger-client", ledger, "pkg:npm/%40acme/ledger-client@"+ledger),
		}})
	cfg, cfgSize := f.put("application/vnd.oci.image.config.v1+json", map[string]any{"of": digest})
	m, _ := f.put("application/vnd.oci.image.manifest.v1+json", map[string]any{
		"schemaVersion": 2, "mediaType": "application/vnd.oci.image.manifest.v1+json",
		"config": map[string]any{"mediaType": "application/vnd.oci.image.config.v1+json", "digest": cfg, "size": cfgSize},
		"layers": []any{map[string]any{"mediaType": "application/vnd.cyclonedx+json", "digest": doc, "size": size}}})
	f.tag(repository, strings.Replace(digest, ":", "-", 1)+".sbom", m)
}

// pushTag makes an image for a push and tags it; answers its digest.
func (f *forge) pushTag(repository, tag string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	d, _ := f.image("linux", "amd64", time.Now(), 18_400_000)
	f.tag(repository, tag, d)
	f.contains(repository, d, "13", "24.4.0", "3.1.0")
	return d
}

// seedImages makes the images of acme's services and receipts' charts, as they
// were at now. f.mu is held.
func (f *forge) seedImages(now time.Time) {
	day := 24 * time.Hour
	for i, t := range []string{"1.3.0", "1.4.0", "1.4.1", "1.4.2", "1.5.0-rc.1"} {
		d, _ := f.image("linux", "amd64", now.Add(-time.Duration(30-i*6)*day), int64(17_000_000+i*300_000))
		f.tag("acme/receipts", t, d)
		// Production runs 1.4.2, on a Node.js that has ended (eoldates);
		// 1.5.0-rc.1, in development, has moved.
		if t == "1.5.0-rc.1" {
			f.contains("acme/receipts", d, "13", "24.4.0", "3.0.0")
		} else {
			f.contains("acme/receipts", d, "12", "20.19.2", "2.8.1")
		}
	}
	// notifications runs a Node.js that ends within three months, and invoices one
	// with more than a year left (eoldates).
	for _, s := range []struct {
		repository, tag, node string
		days                  int
	}{{"acme/notifications", "0.7.0", "22.14.0", 9}, {"acme/invoices", "1.9.4", "24.4.0", 40}} {
		d, _ := f.image("linux", "amd64", now.Add(-time.Duration(s.days)*day), 21_000_000)
		f.tag(s.repository, s.tag, d)
		f.contains(s.repository, d, "13", s.node, "3.0.0")
	}
	// CI's builds of main, tagged by commit, as many pipelines push them:
	// more than a page of tags.
	for i := 0; i < 30; i++ {
		d, _ := f.image("linux", "amd64", now.Add(-time.Duration(i*11)*time.Hour), int64(18_000_000+i*1_000))
		f.tag("acme/receipts", "main-"+digestOf([]byte{byte(i)})[7:14], d)
	}
	// 1.5.0 for two platforms, signed, and latest with it.
	amd, amdSize := f.image("linux", "amd64", now.Add(-2*day), 18_200_000)
	arm, armSize := f.image("linux", "arm64", now.Add(-2*day), 17_900_000)
	idx, _ := f.put("application/vnd.oci.image.index.v1+json", map[string]any{
		"schemaVersion": 2, "mediaType": "application/vnd.oci.image.index.v1+json",
		"manifests": []any{
			map[string]any{"mediaType": "application/vnd.oci.image.manifest.v1+json", "digest": amd, "size": amdSize, "platform": map[string]string{"os": "linux", "architecture": "amd64"}},
			map[string]any{"mediaType": "application/vnd.oci.image.manifest.v1+json", "digest": arm, "size": armSize, "platform": map[string]string{"os": "linux", "architecture": "arm64"}},
		}})
	f.contains("acme/receipts", idx, "13", "24.4.0", "3.0.0")
	f.tag("acme/receipts", "1.5.0", idx)
	f.tag("acme/receipts", "latest", idx)
	sig, _ := f.put("application/vnd.oci.image.manifest.v1+json", map[string]any{
		"schemaVersion": 2, "mediaType": "application/vnd.oci.image.manifest.v1+json",
		"config": map[string]any{"mediaType": "application/vnd.oci.image.config.v1+json", "digest": digestOf([]byte("sig")), "size": 233},
		"layers": []any{map[string]any{"mediaType": "application/vnd.dev.cosign.simplesigning.v1+json", "digest": digestOf([]byte("sig-layer")), "size": 250}}})
	f.tag("acme/receipts", "sha256-"+strings.TrimPrefix(idx, "sha256:")+".sig", sig)

	for i, v := range []string{"0.8.0", "0.9.0", "1.0.0"} {
		cfg, cfgSize := f.put("application/vnd.cncf.helm.config.v1+json", map[string]any{
			"apiVersion": "v2", "name": "receipts", "version": v, "appVersion": []string{"1.4.0", "1.4.2", "1.5.0"}[i], "type": "application"})
		m, _ := f.put("application/vnd.oci.image.manifest.v1+json", map[string]any{
			"schemaVersion": 2, "mediaType": "application/vnd.oci.image.manifest.v1+json",
			"config":      map[string]any{"mediaType": "application/vnd.cncf.helm.config.v1+json", "digest": cfg, "size": cfgSize},
			"layers":      []any{map[string]any{"mediaType": "application/vnd.cncf.helm.chart.content.v1.tar+gzip", "digest": digestOf([]byte(cfg)), "size": 4_100 + i*300}},
			"annotations": map[string]string{"org.opencontainers.image.created": now.Add(-time.Duration(20-i*8) * day).UTC().Format(time.RFC3339)}})
		f.tag("acme/charts/receipts", v, m)
	}
}

const ociToken = "forge-oci-token"

// authorized answers 401 with the challenge registries send, unless the
// request has the token /token gives.
func (f *forge) authorized(w http.ResponseWriter, r *http.Request) bool {
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+ociToken)) == 1 {
		return true
	}
	w.Header().Set("WWW-Authenticate", `Bearer realm="`+f.base()+`/token",service="forge"`)
	writeOCIError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required")
	return false
}

// token gives a token for the read credential, as a registry's token
// service does; with no credential set, to anyone.
func (f *forge) token(w http.ResponseWriter, r *http.Request) {
	_, pass, _ := r.BasicAuth()
	if f.regRead != "" && subtle.ConstantTimeCompare([]byte(pass), []byte(f.regRead)) != 1 {
		writeOCIError(w, http.StatusUnauthorized, "UNAUTHORIZED", "bad credentials")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"token": ociToken, "expires_in": 300})
}

// v2 answers /v2/<name>/tags/list, /v2/<name>/manifests/<ref> and
// /v2/<name>/blobs/<digest>, the name being any number of segments.
func (f *forge) v2(w http.ResponseWriter, r *http.Request) {
	if !f.authorized(w, r) {
		return
	}
	p := strings.TrimPrefix(r.URL.Path, "/v2/")
	if p == "" {
		writeJSON(w, http.StatusOK, map[string]any{})
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if name, ok := strings.CutSuffix(p, "/tags/list"); ok {
		repo := f.oci[name]
		if repo == nil {
			writeOCIError(w, http.StatusNotFound, "NAME_UNKNOWN", "repository name not known to registry")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"name": name, "tags": repo.order})
		return
	}
	for _, kind := range []string{"/manifests/", "/blobs/"} {
		i := strings.LastIndex(p, kind)
		if i < 0 {
			continue
		}
		name, ref := p[:i], p[i+len(kind):]
		repo := f.oci[name]
		if repo == nil {
			writeOCIError(w, http.StatusNotFound, "NAME_UNKNOWN", "repository name not known to registry")
			return
		}
		if d, ok := repo.tags[ref]; ok && kind == "/manifests/" {
			ref = d
		}
		b, ok := f.blobs[ref]
		if !ok {
			writeOCIError(w, http.StatusNotFound, "MANIFEST_UNKNOWN", "manifest unknown")
			return
		}
		w.Header().Set("Content-Type", b.mediaType)
		w.Header().Set("Docker-Content-Digest", ref)
		w.Write(b.body)
		return
	}
	writeOCIError(w, http.StatusNotFound, "NAME_UNKNOWN", "no such endpoint")
}

func writeOCIError(w http.ResponseWriter, code int, errCode, msg string) {
	writeJSON(w, code, map[string]any{"errors": []any{map[string]string{"code": errCode, "message": msg}}})
}
