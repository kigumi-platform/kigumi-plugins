package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/credential"
)

// Host types: the git hosts the plugin takes webhooks from and reads.
const (
	typeGitHub              = "github"
	typeGitLab              = "gitlab"
	typeGitea               = "gitea"
	typeBitbucketCloud      = "bitbucket-cloud"
	typeBitbucketDataCenter = "bitbucket-datacenter"
	typeAzureDevOps         = "azure-devops"
)

var hostTypes = []string{typeGitHub, typeGitLab, typeGitea, typeBitbucketCloud, typeBitbucketDataCenter, typeAzureDevOps}

// defaultBaseURL is a hosted service's address; a host that is only ever
// self-hosted has none and needs baseUrl.
var defaultBaseURL = map[string]string{
	typeGitHub:         "https://github.com",
	typeGitLab:         "https://gitlab.com",
	typeBitbucketCloud: "https://bitbucket.org",
	typeAzureDevOps:    "https://dev.azure.com",
}

// hostTitles name each type for people, as a host without a title of
// its own is shown: "Open on GitHub".
var hostTitles = map[string]string{
	typeGitHub:              "GitHub",
	typeGitLab:              "GitLab",
	typeGitea:               "Gitea",
	typeBitbucketCloud:      "Bitbucket",
	typeBitbucketDataCenter: "Bitbucket",
	typeAzureDevOps:         "Azure DevOps",
}

var hostIDRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// azureMaxAge is how long after Azure DevOps made a delivery it is taken:
// Azure cannot sign, so a delivery caught on the way could otherwise be
// sent again later.
const azureMaxAge = 10 * time.Minute

// hostConfig is one of the config's hosts.
type hostConfig struct {
	ID               string            `json:"id"`
	Type             string            `json:"type"`
	Title            string            `json:"title"`
	BaseURL          string            `json:"baseUrl"`
	WebhookSecret    string            `json:"webhookSecret"`
	Read             credential.Config `json:"read"`
	Status           credential.Config `json:"status"`
	AllowedAddresses []string          `json:"allowedAddresses"`
	VerifyForwarded  *bool             `json:"verifyForwarded"`
	CAFile           string            `json:"caFile"`
}

// tokenUse is what a host's credentials take: a token alone. Sources such
// as a GitHub App or workload identity come as blocks of their own.
var tokenUse = credential.Use{Sources: []string{credential.Token}}

// host is a configured git host.
type host struct {
	hostConfig
	nets []*net.IPNet
	// api is the API's address in place of the one baseUrl gives, for tests.
	api string
	// transport is how its API is reached: trusting caFile's authorities
	// as well as the system's, when it names one.
	transport http.RoundTripper
}

func newHost(c hostConfig) (*host, error) {
	switch {
	case !hostIDRE.MatchString(c.ID):
		return nil, fmt.Errorf("hosts: id %q: lowercase letters, digits and -, up to 63", c.ID)
	case !contains(hostTypes, c.Type):
		return nil, fmt.Errorf("hosts.%s: type %q, one of %s", c.ID, c.Type, strings.Join(hostTypes, ", "))
	}
	if c.BaseURL == "" {
		c.BaseURL = defaultBaseURL[c.Type]
	}
	if c.Title = strings.TrimSpace(c.Title); c.Title == "" {
		c.Title = hostTitles[c.Type]
	} else if len(c.Title) > 100 {
		return nil, fmt.Errorf("hosts.%s: title is at most 100 characters", c.ID)
	}
	c.BaseURL = strings.TrimRight(c.BaseURL, "/")
	if !strings.HasPrefix(c.BaseURL, "https://") && !strings.HasPrefix(c.BaseURL, "http://") {
		return nil, fmt.Errorf("hosts.%s: baseUrl is required for %s, an http or https URL", c.ID, c.Type)
	}
	if err := c.Read.Check("hosts."+c.ID+".read", tokenUse); err != nil {
		return nil, err
	}
	if err := c.Status.Check("hosts."+c.ID+".status", tokenUse); err != nil {
		return nil, err
	}
	for _, f := range []string{c.WebhookSecret} {
		if f != "" && (filepath.Base(f) != f || strings.HasPrefix(f, ".")) {
			return nil, fmt.Errorf("hosts.%s: %q: a file name in secretsDir, not a path", c.ID, f)
		}
	}
	h := &host{hostConfig: c, transport: http.DefaultTransport}
	if c.CAFile != "" {
		pem, err := os.ReadFile(c.CAFile)
		if err != nil {
			return nil, fmt.Errorf("hosts.%s: caFile: %v", c.ID, err)
		}
		pool, err := x509.SystemCertPool()
		if err != nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("hosts.%s: caFile holds no PEM certificate", c.ID)
		}
		tr := http.DefaultTransport.(*http.Transport).Clone()
		tr.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
		h.transport = tr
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
			return nil, fmt.Errorf("hosts.%s: allowedAddresses: %q is not an address or CIDR range", c.ID, a)
		}
		h.nets = append(h.nets, n)
	}
	if c.Type == typeAzureDevOps && c.WebhookSecret != "" && len(h.nets) == 0 {
		return nil, fmt.Errorf("hosts.%s: Azure DevOps cannot sign webhooks, so allowedAddresses is required to take them straight", c.ID)
	}
	return h, nil
}

// verifyForwarded reports whether forwarded changes are checked with the
// host: by default, when there is a read credential to check with.
func (h *host) verifyForwarded() bool {
	return h.Read.Set() && (h.VerifyForwarded == nil || *h.VerifyForwarded)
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
	errNoSecret     = errors.New("no_secret")
	errBadSignature = errors.New("bad_signature")
	errBadAddress   = errors.New("bad_address")
	errStale        = errors.New("stale")
)

// verify checks a webhook sent straight against the host's secret, the
// way the host signs, before anything of the body is read but its bytes.
func (h *host) verify(header http.Header, body []byte, addr string, dir string, now time.Time) error {
	if len(h.nets) > 0 {
		ip := net.ParseIP(addr)
		ok := false
		for _, n := range h.nets {
			ok = ok || ip != nil && n.Contains(ip)
		}
		if !ok {
			return errBadAddress
		}
	}
	keys, err := secrets(dir, h.WebhookSecret)
	if err != nil || len(keys) == 0 {
		// A host with no secret takes nothing straight: only forwarded.
		return errNoSecret
	}
	switch h.Type {
	case typeGitLab:
		return matchToken(header.Get("X-Gitlab-Token"), keys)
	case typeAzureDevOps:
		if err := matchToken(header.Get("X-Scm-Token"), keys); err != nil {
			return err
		}
		var b struct {
			CreatedDate time.Time `json:"createdDate"`
		}
		if json.Unmarshal(body, &b) != nil || b.CreatedDate.IsZero() || now.Sub(b.CreatedDate) > azureMaxAge || b.CreatedDate.Sub(now) > azureMaxAge {
			return errStale
		}
		return nil
	}
	// The others sign the body with HMAC-SHA256: GitHub and Bitbucket as
	// sha256=<hex> in X-Hub-Signature-256 or X-Hub-Signature, Gitea also
	// as bare hex in X-Gitea-Signature. SHA-1 signatures are not taken.
	sig := header.Get("X-Hub-Signature-256")
	if sig == "" {
		sig = header.Get("X-Hub-Signature")
	}
	if sig == "" && h.Type == typeGitea {
		if g := header.Get("X-Gitea-Signature"); g != "" {
			sig = "sha256=" + g
		}
	}
	hexSig, ok := strings.CutPrefix(sig, "sha256=")
	got, err := hex.DecodeString(hexSig)
	if !ok || err != nil || len(got) != sha256.Size {
		return errBadSignature
	}
	for _, k := range keys {
		m := hmac.New(sha256.New, []byte(k))
		m.Write(body)
		if hmac.Equal(m.Sum(nil), got) {
			return nil
		}
	}
	return errBadSignature
}

func matchToken(got string, keys []string) error {
	if got == "" {
		return errBadSignature
	}
	ok := 0
	for _, k := range keys {
		ok |= subtle.ConstantTimeCompare([]byte(got), []byte(k))
	}
	if ok != 1 {
		return errBadSignature
	}
	return nil
}

// Kinds of change, as scm.v1's events name them.
const (
	kindPush        = "push"
	kindTag         = "tag"
	kindPullRequest = "pullrequest"
)

// hostEvent is the host's name for a delivery's event, from its header,
// or Azure DevOps' body.
func (h *host) hostEvent(header http.Header, body []byte) string {
	switch h.Type {
	case typeGitHub:
		return header.Get("X-GitHub-Event")
	case typeGitLab:
		return header.Get("X-Gitlab-Event")
	case typeGitea:
		if e := header.Get("X-Gitea-Event"); e != "" {
			return e
		}
		return header.Get("X-GitHub-Event")
	case typeBitbucketCloud, typeBitbucketDataCenter:
		return header.Get("X-Event-Key")
	case typeAzureDevOps:
		var b struct {
			EventType string `json:"eventType"`
		}
		json.Unmarshal(body, &b)
		return b.EventType
	}
	return ""
}

// kindOf is the kind of change a host event is, "" for one no trigger
// uses, such as ping or an issue comment. A push of tags is told from one
// of branches by its ref, later.
func kindOf(event string) string {
	switch event {
	case "push", "Push Hook", "repo:push", "repo:refs_changed", "git.push":
		return kindPush
	case "Tag Push Hook":
		return kindTag
	case "pull_request", "Merge Request Hook",
		"pullrequest:created", "pullrequest:updated", "pullrequest:fulfilled", "pullrequest:rejected",
		"pr:opened", "pr:from_ref_updated", "pr:merged", "pr:declined", "pr:reopened",
		"git.pullrequest.created", "git.pullrequest.updated", "git.pullrequest.merged":
		return kindPullRequest
	}
	return ""
}

// deliveryID is the host's id of the delivery, "" when it has none.
func (h *host) deliveryID(header http.Header, body []byte) string {
	for _, k := range []string{"X-GitHub-Delivery", "X-Gitea-Delivery", "X-Gitlab-Event-UUID", "X-Request-UUID", "X-Request-Id"} {
		if v := header.Get(k); v != "" && len(v) <= 128 {
			return v
		}
	}
	if h.Type == typeAzureDevOps {
		var b struct {
			ID string `json:"id"`
		}
		json.Unmarshal(body, &b)
		if len(b.ID) <= 128 {
			return b.ID
		}
	}
	return ""
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
