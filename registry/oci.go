package main

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/credential"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
)

// The registry's read side: a repository's tags and what each is, through
// the OCI Distribution API (GET /v2/<name>/tags/list, manifests and
// blobs), with the read credential the operator gives, else anonymously.
// Registries ask for a token first (WWW-Authenticate: Bearer realm=...),
// which is taken from the realm with the credential and kept until it
// expires; one that asks for Basic gets the credential itself.

const (
	ociTimeout = 10 * time.Second
	// maxTags is the most tags read of a repository.
	maxTags = 1000
	// maxManifest and maxConfig bound what is read of a manifest and of an
	// image's config.
	maxManifest = 4 << 20
	maxConfig   = 1 << 20
)

// Media types, the OCI image spec's and Docker's.
const (
	mtOCIManifest    = "application/vnd.oci.image.manifest.v1+json"
	mtOCIIndex       = "application/vnd.oci.image.index.v1+json"
	mtDockerManifest = "application/vnd.docker.distribution.manifest.v2+json"
	mtDockerList     = "application/vnd.docker.distribution.manifest.list.v2+json"
	mtOCIConfig      = "application/vnd.oci.image.config.v1+json"
	mtDockerConfig   = "application/vnd.docker.container.image.v1+json"
	mtHelmConfig     = "application/vnd.cncf.helm.config.v1+json"
)

var manifestAccept = strings.Join([]string{mtOCIManifest, mtOCIIndex, mtDockerManifest, mtDockerList}, ", ")

// errRegistry is the registry refusing or failing a read: status is its
// answer, 0 when it could not be reached.
type errRegistry struct {
	status int
	err    error
}

func (e *errRegistry) Error() string {
	if e.status == 0 {
		return fmt.Sprintf("registry unreachable: %v", e.err)
	}
	return fmt.Sprintf("registry answered %d", e.status)
}

// ociClient reads one registry.
type ociClient struct {
	reg  *registry
	base string // https://<api host>
	hc   *http.Client
	user string
	pass string // the read token, "" to read anonymously

	ecr *ecrAuth // ECR's credential, asked of AWS, in place of user and pass

	mu     sync.Mutex
	tokens map[string]bearer // by scope
	basic  bool              // the registry asks for the credential itself
}

type bearer struct {
	token   string
	expires time.Time
}

// apiHost is where a registry's API is: Docker Hub's is not docker.io.
func apiHost(reg *registry) string {
	if reg.Type == typeDockerHub {
		return "registry-1.docker.io"
	}
	return reg.Host
}

// repoName is the repository's name as the API takes it: Docker Hub's
// official images are library/<name>.
func repoName(reg *registry, p string) string {
	if reg.Type == typeDockerHub && !strings.Contains(p, "/") {
		return "library/" + p
	}
	return p
}

// testTransport, set by tests, changes the transport clients read through.
var testTransport func(*http.Transport)

// newOCIClient is a client for reg, its read token read from dir now, so a
// token rotated in place takes on the next read.
func newOCIClient(reg *registry, dir string) (*ociClient, error) {
	c := &ociClient{reg: reg, base: "https://" + apiHost(reg), tokens: map[string]bearer{}}
	if reg.Read.Source == credential.Token {
		b, err := os.ReadFile(filepath.Join(dir, reg.Read.Token.File))
		if err != nil {
			return nil, fmt.Errorf("registries.%s: read.token.file: %w", reg.ID, err)
		}
		c.pass = strings.TrimSpace(strings.SplitN(string(b), "\n", 2)[0])
		c.user = reg.Read.Token.Username
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if reg.CAFile != "" {
		pem, err := os.ReadFile(reg.CAFile)
		if err != nil {
			return nil, fmt.Errorf("registries.%s: caFile: %w", reg.ID, err)
		}
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("registries.%s: caFile has no certificate", reg.ID)
		}
		tr.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	}
	if reg.ecr != nil {
		c.ecr, c.basic = reg.ecr, true // ECR asks for Basic: no round trip to learn it
	}
	if testTransport != nil {
		testTransport(tr)
	}
	c.hc = &http.Client{Timeout: ociTimeout, Transport: logs.Transport(tr)}
	return c, nil
}

// get reads path (under /v2/) with accept, authenticating as the registry
// asks. The body is the caller's to close.
func (c *ociClient) get(ctx context.Context, name, path, accept string) (*http.Response, error) {
	scope := "repository:" + name + ":pull"
	for try := 0; ; try++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/v2/"+path, nil)
		if err != nil {
			return nil, err
		}
		if accept != "" {
			req.Header.Set("Accept", accept)
		}
		if c.ecr != nil {
			user, pass, err := c.ecr.credential(ctx)
			if err != nil {
				return nil, err
			}
			req.SetBasicAuth(user, pass)
		} else {
			c.mu.Lock()
			if t, ok := c.tokens[scope]; ok && time.Now().Before(t.expires) {
				req.Header.Set("Authorization", "Bearer "+t.token)
			} else if c.basic {
				req.SetBasicAuth(cmpOr(c.user, "token"), c.pass)
			}
			c.mu.Unlock()
		}
		res, err := c.hc.Do(req)
		if err != nil {
			return nil, &errRegistry{err: err}
		}
		if res.StatusCode != http.StatusUnauthorized || try > 0 {
			if res.StatusCode != http.StatusOK {
				res.Body.Close()
				return nil, &errRegistry{status: res.StatusCode}
			}
			return res, nil
		}
		challenge := res.Header.Get("WWW-Authenticate")
		res.Body.Close()
		if c.ecr != nil {
			c.ecr.drop() // expired or revoked: ask AWS again, once
			continue
		}
		if err := c.authenticate(ctx, challenge, scope); err != nil {
			return nil, err
		}
	}
}

var challengeRE = regexp.MustCompile(`(\w+)="([^"]*)"`)

// authenticate answers the registry's challenge for scope: a token from
// its realm, with the credential if there is one.
func (c *ociClient) authenticate(ctx context.Context, challenge, scope string) error {
	scheme, params, _ := strings.Cut(challenge, " ")
	switch strings.ToLower(scheme) {
	case "basic":
		if c.pass == "" {
			return &errRegistry{status: http.StatusUnauthorized}
		}
		c.mu.Lock()
		c.basic = true
		c.mu.Unlock()
		return nil
	case "bearer":
	default:
		return &errRegistry{status: http.StatusUnauthorized}
	}
	p := map[string]string{}
	for _, m := range challengeRE.FindAllStringSubmatch(params, -1) {
		p[strings.ToLower(m[1])] = m[2]
	}
	realm, err := url.Parse(p["realm"])
	if err != nil || (realm.Scheme != "https" && realm.Scheme != "http") || realm.Host == "" {
		return &errRegistry{status: http.StatusUnauthorized, err: errors.New("no token realm")}
	}
	q := realm.Query()
	if p["service"] != "" {
		q.Set("service", p["service"])
	}
	q.Set("scope", scope)
	realm.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, realm.String(), nil)
	if err != nil {
		return err
	}
	if c.pass != "" {
		req.SetBasicAuth(cmpOr(c.user, "token"), c.pass)
	}
	res, err := c.hc.Do(req)
	if err != nil {
		return &errRegistry{err: err}
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return &errRegistry{status: res.StatusCode}
	}
	var t struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&t); err != nil || cmpOr(t.Token, t.AccessToken) == "" {
		return &errRegistry{status: http.StatusServiceUnavailable, err: errors.New("no token")}
	}
	life := time.Duration(max(t.ExpiresIn, 60)) * time.Second
	c.mu.Lock()
	c.tokens[scope] = bearer{token: cmpOr(t.Token, t.AccessToken), expires: time.Now().Add(life - 10*time.Second)}
	c.mu.Unlock()
	return nil
}

// tags lists the repository's tags, up to maxTags, following the
// registry's pages; truncated when it has more.
func (c *ociClient) tags(ctx context.Context, name string) (tags []string, truncated bool, err error) {
	next := name + "/tags/list?n=" + fmt.Sprint(maxTags)
	for next != "" && len(tags) < maxTags {
		res, err := c.get(ctx, name, next, "application/json")
		if err != nil {
			return nil, false, err
		}
		var page struct {
			Tags []string `json:"tags"`
		}
		err = json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(&page)
		link := res.Header.Get("Link")
		res.Body.Close()
		if err != nil {
			return nil, false, &errRegistry{status: http.StatusServiceUnavailable, err: err}
		}
		tags = append(tags, page.Tags...)
		next = nextPage(link)
	}
	if len(tags) > maxTags || next != "" {
		return tags[:min(len(tags), maxTags)], true, nil
	}
	return tags, false, nil
}

var linkRE = regexp.MustCompile(`<([^>]+)>;\s*rel="?next"?`)

// nextPage is the path after /v2/ of a Link header's next page, "" when
// there is none or it leaves the registry.
func nextPage(link string) string {
	m := linkRE.FindStringSubmatch(link)
	if m == nil {
		return ""
	}
	u, err := url.Parse(m[1])
	if err != nil || u.Host != "" || !strings.HasPrefix(u.Path, "/v2/") {
		return ""
	}
	return strings.TrimPrefix(u.Path, "/v2/") + "?" + u.RawQuery
}

// manifest is a manifest or index, as much of it as is told.
type manifest struct {
	MediaType    string `json:"mediaType"`
	ArtifactType string `json:"artifactType"`
	Config       struct {
		MediaType string `json:"mediaType"`
		Digest    string `json:"digest"`
		Size      int64  `json:"size"`
	} `json:"config"`
	Layers []struct {
		Size int64 `json:"size"`
	} `json:"layers"`
	Manifests []struct {
		MediaType string `json:"mediaType"`
		Digest    string `json:"digest"`
		Platform  *struct {
			OS           string `json:"os"`
			Architecture string `json:"architecture"`
			Variant      string `json:"variant"`
		} `json:"platform"`
		Annotations map[string]string `json:"annotations"`
	} `json:"manifests"`
	Annotations map[string]string `json:"annotations"`

	digest string
}

// manifest reads a manifest by tag or digest.
func (c *ociClient) manifest(ctx context.Context, name, ref string) (*manifest, error) {
	res, err := c.get(ctx, name, name+"/manifests/"+url.PathEscape(ref), manifestAccept)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, maxManifest))
	if err != nil {
		return nil, &errRegistry{err: err}
	}
	var m manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, &errRegistry{status: http.StatusServiceUnavailable, err: err}
	}
	if m.MediaType == "" {
		m.MediaType = strings.TrimSpace(strings.Split(res.Header.Get("Content-Type"), ";")[0])
	}
	m.digest = res.Header.Get("Docker-Content-Digest")
	if !digestRE.MatchString(m.digest) {
		sum := sha256.Sum256(b)
		m.digest = "sha256:" + hex.EncodeToString(sum[:])
	}
	return &m, nil
}

// blob reads a small blob, an image's config or a chart's, into v.
func (c *ociClient) blob(ctx context.Context, name, digest string, v any) error {
	if !digestRE.MatchString(digest) {
		return errors.New("not a sha256 digest")
	}
	res, err := c.get(ctx, name, name+"/blobs/"+digest, "")
	if err != nil {
		return err
	}
	defer res.Body.Close()
	return json.NewDecoder(io.LimitReader(res.Body, maxConfig)).Decode(v)
}
