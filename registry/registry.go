package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/credential"
)

// Registry types: the artifact registries the plugin takes webhooks from.
const (
	typeHarbor       = "harbor"
	typeGHCR         = "ghcr"
	typeDockerHub    = "dockerhub"
	typeQuay         = "quay"
	typeACR          = "acr"
	typeECR          = "ecr"
	typeArtifactory  = "artifactory"
	typeDistribution = "distribution"
)

var registryTypes = []string{typeHarbor, typeGHCR, typeDockerHub, typeQuay, typeACR, typeECR, typeArtifactory, typeDistribution}

// registryTitles name each type for people, as a registry without a title
// of its own is shown.
var registryTitles = map[string]string{
	typeHarbor:       "Harbor",
	typeGHCR:         "GitHub Container Registry",
	typeDockerHub:    "Docker Hub",
	typeQuay:         "Quay",
	typeACR:          "Azure Container Registry",
	typeECR:          "Amazon ECR",
	typeArtifactory:  "Artifactory",
	typeDistribution: "Registry",
}

// defaultHost is a hosted registry's address; the others need host.
var defaultHost = map[string]string{
	typeGHCR:      "ghcr.io",
	typeDockerHub: "docker.io",
	typeQuay:      "quay.io",
}

// How a registry's webhooks carry the shared secret.
const (
	secretAuthorization = "authorization" // its Authorization header, which core passes on as X-Kigumi-Webhook-Authorization
	secretSignature     = "signature"     // HMAC-SHA256 of the body, X-Hub-Signature-256
	secretHeader        = "header"        // a header of the operator's own, X-Registry-Token
	secretQuery         = "query"         // the query parameter token, for registries that can send no header
)

// secretMode is how each type sends the secret.
var secretMode = map[string]string{
	typeHarbor:       secretAuthorization,
	typeDistribution: secretAuthorization,
	typeGHCR:         secretSignature,
	typeACR:          secretHeader,
	typeECR:          secretHeader,
	typeArtifactory:  secretHeader,
	typeDockerHub:    secretQuery,
	typeQuay:         secretQuery,
}

// tokenHeader is the header registries that send headers of the
// operator's own put the secret in.
const tokenHeader = "X-Registry-Token"

var (
	registryIDRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	// hostRE is a registry's host, with a port where it has one.
	hostRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]{0,251}[a-z0-9])?(:[0-9]{1,5})?$`)
	// pathRE is an OCI repository's path, the distribution spec's name.
	pathRE   = regexp.MustCompile(`^[a-z0-9]+((\.|_|__|-+)[a-z0-9]+)*(/[a-z0-9]+((\.|_|__|-+)[a-z0-9]+)*)*$`)
	tagRE    = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,127}$`)
	digestRE = regexp.MustCompile(`^[a-z0-9]+:[a-f0-9]{32,128}$`)
	sha256RE = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)
)

// registryConfig is one of the config's registries.
type registryConfig struct {
	ID               string            `json:"id"`
	Type             string            `json:"type"`
	Host             string            `json:"host"`
	WebhookSecret    string            `json:"webhookSecret"`
	AllowedAddresses []string          `json:"allowedAddresses"`
	Title            string            `json:"title"`
	CAFile           string            `json:"caFile"`
	Read             credential.Config `json:"read"`
}

// readUse is what a registry's read credential takes; ECR takes aws only,
// and only it.
var readUse = credential.Use{Sources: []string{credential.Token, credential.AWS}, Username: true}

// registry is a configured registry.
type registry struct {
	registryConfig
	nets []*net.IPNet
	ecr  *ecrAuth // an ECR registry's credential, when its tags are read
}

func newRegistry(c registryConfig) (*registry, error) {
	switch {
	case !registryIDRE.MatchString(c.ID):
		return nil, fmt.Errorf("registries: id %q: lowercase letters, digits and -, up to 63", c.ID)
	case !contains(registryTypes, c.Type):
		return nil, fmt.Errorf("registries.%s: type %q, one of %s", c.ID, c.Type, strings.Join(registryTypes, ", "))
	}
	if c.Host == "" {
		c.Host = defaultHost[c.Type]
	}
	c.Host = strings.ToLower(c.Host)
	if !hostRE.MatchString(c.Host) {
		return nil, fmt.Errorf("registries.%s: host is required for %s: the registry's host, such as registry.example.com, no scheme or path", c.ID, c.Type)
	}
	if c.Type == typeECR {
		if _, _, ok := ecrHost(c.Host); !ok {
			return nil, fmt.Errorf("registries.%s: host %q is not an ECR registry's, <account>.dkr.ecr.<region>.amazonaws.com", c.ID, c.Host)
		}
	}
	if err := checkRead(&c); err != nil {
		return nil, err
	}
	for _, f := range []string{c.WebhookSecret, c.Read.TokenFile()} {
		if f != "" && (filepath.Base(f) != f || strings.HasPrefix(f, ".")) {
			return nil, fmt.Errorf("registries.%s: %q: a file name in secretsDir, not a path", c.ID, f)
		}
	}
	if c.Title = strings.TrimSpace(c.Title); c.Title == "" {
		c.Title = registryTitles[c.Type]
	} else if len(c.Title) > 100 {
		return nil, fmt.Errorf("registries.%s: title is at most 100 characters", c.ID)
	}
	r := &registry{registryConfig: c}
	if c.Read.Source == credential.AWS {
		_, region, _ := ecrHost(c.Host)
		r.ecr = &ecrAuth{region: region, session: ecrSession(c.ID), roleARN: c.Read.AWS.RoleARN, externalID: c.Read.AWS.ExternalID}
	}
	for _, a := range c.AllowedAddresses {
		if !strings.Contains(a, "/") {
			if strings.Contains(a, ":") {
				a += "/128"
			} else {
				a += "/32"
			}
		}
		_, n, err := net.ParseCIDR(a)
		if err != nil {
			return nil, fmt.Errorf("registries.%s: allowedAddresses: %q is not an address or CIDR range", c.ID, a)
		}
		r.nets = append(r.nets, n)
	}
	return r, nil
}

// checkRead checks c.Read: as a credential, then against c's type.
func checkRead(c *registryConfig) error {
	field := "registries." + c.ID + ".read"
	if err := c.Read.Check(field, readUse); err != nil {
		return err
	}
	switch {
	case c.Type == typeECR && c.Read.Source == credential.Token:
		return fmt.Errorf("%s.source: ECR's tags are read with AWS credentials, source aws", field)
	case c.Read.Source == credential.AWS && c.Type != typeECR:
		return fmt.Errorf("%s.source aws is for ecr registries", field)
	}
	return nil
}

// ecrHost is an ECR registry host's account and region.
func ecrHost(h string) (account, region string, ok bool) {
	parts := strings.Split(h, ".")
	if len(parts) < 6 || parts[1] != "dkr" || parts[2] != "ecr" || !strings.HasPrefix(strings.Join(parts[4:], "."), "amazonaws.com") {
		return "", "", false
	}
	return parts[0], parts[3], true
}

// secrets reads the file name in dir: up to two values, one a line, the
// current one first and the one before it while it is being rotated.
func secrets(dir, name string) ([]string, error) {
	if name == "" {
		return nil, nil
	}
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return nil, fmt.Errorf("secret %s cannot be read", name)
	}
	var out []string
	for _, l := range strings.Split(string(b), "\n") {
		if l = strings.TrimSpace(l); l != "" && len(out) < 2 {
			out = append(out, l)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("secret %s is empty", name)
	}
	return out, nil
}

// Why a webhook sent straight is refused; also its audit reason.
var (
	errNoSecret  = errors.New("no_secret")
	errBadSecret = errors.New("bad_secret")
	errBadAddr   = errors.New("bad_address")
)

// verify checks a webhook sent straight against the registry's secret,
// the way the registry sends it, before anything of the body is read but
// its bytes.
func (r *registry) verify(header http.Header, query url.Values, body []byte, addr, dir string) error {
	if len(r.nets) > 0 {
		ip := net.ParseIP(addr)
		ok := false
		for _, n := range r.nets {
			ok = ok || ip != nil && n.Contains(ip)
		}
		if !ok {
			return errBadAddr
		}
	}
	keys, err := secrets(dir, r.WebhookSecret)
	if err != nil || len(keys) == 0 {
		// A registry with no secret takes nothing straight: only forwarded.
		return errNoSecret
	}
	switch secretMode[r.Type] {
	case secretAuthorization:
		got := header.Get("X-Kigumi-Webhook-Authorization")
		if bare, ok := strings.CutPrefix(got, "Bearer "); ok && matchToken(bare, keys) == nil {
			return nil
		}
		return matchToken(got, keys)
	case secretHeader:
		return matchToken(header.Get(tokenHeader), keys)
	case secretQuery:
		return matchToken(query.Get("token"), keys)
	}
	hexSig, ok := strings.CutPrefix(header.Get("X-Hub-Signature-256"), "sha256=")
	got, err := hex.DecodeString(hexSig)
	if !ok || err != nil || len(got) != sha256.Size {
		return errBadSecret
	}
	for _, k := range keys {
		m := hmac.New(sha256.New, []byte(k))
		m.Write(body)
		if hmac.Equal(m.Sum(nil), got) {
			return nil
		}
	}
	return errBadSecret
}

func matchToken(got string, keys []string) error {
	if got == "" {
		return errBadSecret
	}
	ok := 0
	for _, k := range keys {
		ok |= subtle.ConstantTimeCompare([]byte(got), []byte(k))
	}
	if ok != 1 {
		return errBadSecret
	}
	return nil
}

// deliveryID is the registry's id of the delivery where it sends one in a
// header, else one made from the body: the same body sent again is the
// same delivery.
func deliveryID(header http.Header, body []byte) string {
	if v := header.Get("X-GitHub-Delivery"); v != "" && len(v) <= 128 {
		return v
	}
	sum := sha256.Sum256(body)
	return "sha256-" + hex.EncodeToString(sum[:12])
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
