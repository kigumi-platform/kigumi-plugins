package main

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/editurl"
)

var (
	defaultInclude = []string{"**/*.md", "**/*.png", "**/*.jpg", "**/*.jpeg", "**/*.gif", "**/*.svg", "**/*.webp", "**/mkdocs.yml", "**/mkdocs.yaml"}
	defaultExclude = []string{"**/.env*", "**/*.pem", "**/*.key"}

	hostRE = regexp.MustCompile(`^(\*|(\*\.)?[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*)(:[0-9]{1,5})?$`)
	refRE  = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._/-]{0,199}$`)
)

// rule is an entry of allowed: the repositories Documentation entities may
// point at on a host, and how to fetch them.
type rule struct {
	Host        string       `json:"host"`
	Repos       []string     `json:"repos"`
	Exclude     []string     `json:"exclude"`
	AllowHTTP   bool         `json:"allowHttp"`
	Credentials *credentials `json:"credentials"`
	EditURL     string       `json:"editUrl,omitempty"`

	edit *editurl.Pattern // EditURL checked; nil when it is unset
}

// credentials are sent only for repositories the rule matches.
type credentials struct {
	Username  string `json:"username"`
	TokenFile string `json:"tokenFile"`
}

// wildcard reports whether the rule names hosts by pattern rather than one
// host: such a rule never reaches private addresses.
func (r *rule) wildcard() bool { return strings.HasPrefix(r.Host, "*") }

// matchHost reports whether host ("name" or "name:port", lowercase) is the
// rule's.
func (r *rule) matchHost(host string) bool {
	if r.Host == "*" {
		return true
	}
	ruleName, rulePort, _ := strings.Cut(r.Host, ":")
	name, port, _ := strings.Cut(host, ":")
	if rulePort != port {
		return false
	}
	if suffix, ok := strings.CutPrefix(ruleName, "*."); ok {
		return strings.HasSuffix(name, "."+suffix)
	}
	return name == ruleName
}

// repo is a parsed spec.source: git:<url>[?ref=<branch>][#<folder>].
type repo struct {
	scheme string // https, or http where a rule allows it
	host   string // lowercase, with the port when one is given
	name   string // the repository's path, "my-org/payments", without .git
	url    string // what git clones
	ref    string // "" for the remote's default branch
	sub    string // the folder in the repository, "" for all of it
	rule   *rule
}

// parse reads a spec.source, refusing what the rules do not allow.
func (c *config) parse(source string) (*repo, error) {
	rest, ok := strings.CutPrefix(source, "git:")
	if !ok {
		return nil, badSource("not a git source: want git:<repository URL>#<folder>")
	}
	rest, sub, _ := strings.Cut(rest, "#")
	if sub != "" && !cleanRel(sub) {
		return nil, badSource("the folder after # must be a plain relative path, without .., empty or hidden parts")
	}
	u, err := url.Parse(rest)
	if err != nil || u.Host == "" || u.Opaque != "" {
		return nil, badSource("want git:https://<host>/<repository>#<folder>")
	}
	if u.User != nil {
		return nil, badSource("the URL must not carry credentials: the admin configures them")
	}
	r := &repo{scheme: u.Scheme, host: strings.ToLower(u.Host), sub: sub}
	if strings.ContainsAny(r.host, "[]") {
		return nil, badSource("name the host, not an IPv6 address")
	}
	if r.scheme != "https" && r.scheme != "http" {
		return nil, badSource("only https repositories can be read")
	}
	q := u.Query()
	for k := range q {
		if k != "ref" {
			return nil, badSource("unknown parameter " + k + ": only ref is known")
		}
	}
	if r.ref = q.Get("ref"); r.ref != "" && (!refRE.MatchString(r.ref) || strings.Contains(r.ref, "..") || strings.HasSuffix(r.ref, "/")) {
		return nil, badSource("ref must be a branch or tag name")
	}
	p := strings.TrimSuffix(strings.Trim(u.Path, "/"), ".git")
	if p == "" || !cleanRel(p) {
		return nil, badSource("the repository path must be plain, such as my-org/payments")
	}
	r.name = p
	r.url = r.scheme + "://" + r.host + "/" + strings.Trim(u.Path, "/")
	for i := range c.Allowed {
		ru := &c.Allowed[i]
		if !ru.matchHost(r.host) {
			continue
		}
		if len(ru.Repos) > 0 && !slices.ContainsFunc(ru.Repos, func(pat string) bool { return matchGlob(pat, r.name) }) {
			continue
		}
		if r.scheme == "http" && !ru.AllowHTTP {
			continue
		}
		r.rule = ru
		return r, nil
	}
	return nil, &srcError{http.StatusForbidden, "source_not_allowed", r.host + "/" + r.name + " is not an allowed repository"}
}

// key names the clone of the repository at the ref: Documentation entities
// that point at folders of the same repository share it.
func (r *repo) key() string { return r.url + "\x00" + r.ref }

// addresses resolves the repository's host. For a wildcard rule every
// address must be public: a catalog author must not reach the network kigumi
// runs in. The addresses are pinned for git, so the check holds for the
// connection git makes.
func (r *repo) addresses(ctx context.Context) ([]netip.Addr, error) {
	name, _, _ := strings.Cut(r.host, ":")
	if a, err := netip.ParseAddr(strings.Trim(name, "[]")); err == nil {
		if r.rule.wildcard() && !public(a) {
			return nil, &srcError{http.StatusForbidden, "source_not_allowed", r.host + " is a private address"}
		}
		return nil, nil // nothing to pin
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", name)
	if err != nil || len(ips) == 0 {
		return nil, &srcError{http.StatusServiceUnavailable, "source_unreachable", "cannot resolve " + name}
	}
	if r.rule.wildcard() {
		for _, a := range ips {
			if !public(a) {
				return nil, &srcError{http.StatusForbidden, "source_not_allowed", name + " resolves to a private address"}
			}
		}
	}
	return ips, nil
}

var cgnat = netip.MustParsePrefix("100.64.0.0/10")

// public reports whether a is an address on the internet.
func public(a netip.Addr) bool {
	a = a.Unmap()
	return a.IsGlobalUnicast() && !a.IsPrivate() && !cgnat.Contains(a)
}

// port is the host's port, or the scheme's.
func (r *repo) port() string {
	if _, p, ok := strings.Cut(r.host, ":"); ok {
		return p
	}
	if r.scheme == "http" {
		return "80"
	}
	return "443"
}

// cleanRel reports whether p is a plain relative path: clean, no "..", no
// empty or hidden segments.
func cleanRel(p string) bool {
	if p == "" || strings.HasPrefix(p, "/") || strings.Contains(p, "\\") || path.Clean(p) != p {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." || strings.HasPrefix(seg, ".") {
			return false
		}
	}
	return true
}

// srcError is an answer other than 200, as the contract names it.
type srcError struct {
	status    int
	code, msg string
}

func (e *srcError) Error() string { return e.msg }

func badSource(msg string) error { return &srcError{http.StatusBadRequest, "bad_source", msg} }

// admits reports whether the patterns let a file through. p is the file's
// path in the repository, as the admin sees it.
func (c *config) admits(ru *rule, p string) bool {
	for _, pat := range slices.Concat(c.Exclude, ru.Exclude) {
		if matchGlob(pat, p) {
			return false
		}
	}
	for _, pat := range c.Include {
		if matchGlob(pat, p) {
			return true
		}
	}
	return false
}
