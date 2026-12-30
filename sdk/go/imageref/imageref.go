// Package imageref reads container images' names as tools write them, such
// as nginx:1.28 or ghcr.io/acme/receipts@sha256:..., into their full form:
//
//	r, err := imageref.Parse("nginx:1.28")
//	r.String() // docker.io/library/nginx:1.28
package imageref

import (
	"errors"
	"regexp"
	"strings"
)

// Hub is Docker Hub's host in a full name, however it was written.
const Hub = "docker.io"

const (
	official = "library" // where Docker Hub keeps its official images
	maxText  = 600
)

var (
	hostRE   = regexp.MustCompile(`^([a-z0-9]([a-z0-9.-]{0,251}[a-z0-9])?|\[[0-9a-f:]+\])(:[0-9]{1,5})?$`)
	pathRE   = regexp.MustCompile(`^[a-z0-9]+((\.|_|__|-+)[a-z0-9]+)*(/[a-z0-9]+((\.|_|__|-+)[a-z0-9]+)*)*$`)
	tagRE    = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,127}$`)
	digestRE = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)
)

// ErrNotImage is text that names no image.
var ErrNotImage = errors.New("not an image's name, such as ghcr.io/acme/receipts:1.4.2")

// Ref is an image's name in its parts.
type Ref struct {
	Host   string // its registry, with a port if it has one
	Path   string // its repository there
	Tag    string // "" when it has none
	Digest string // sha256:<hex>, "" when it has none
}

// Parse reads s. A name without a registry is Docker Hub's, as Docker takes
// it. An oci:// or docker:// before it is left out.
func Parse(s string) (Ref, error) {
	s = strings.TrimSpace(s)
	if len(s) > maxText {
		return Ref{}, ErrNotImage
	}
	for _, scheme := range []string{"oci://", "docker://"} {
		s = strings.TrimPrefix(s, scheme)
	}
	var r Ref
	s, digest, pinned := strings.Cut(s, "@")
	if pinned {
		if !digestRE.MatchString(digest) {
			return Ref{}, ErrNotImage
		}
		r.Digest = digest
	}
	// A : after the last / starts the tag; one before it, a port.
	if c := strings.LastIndexByte(s, ':'); c > strings.LastIndexByte(s, '/') {
		if s, r.Tag = s[:c], s[c+1:]; !tagRE.MatchString(r.Tag) {
			return Ref{}, ErrNotImage
		}
	}
	r.Host, r.Path = Hub, s
	if first, rest, ok := strings.Cut(s, "/"); ok && (strings.ContainsAny(first, ".:") || first == "localhost") {
		r.Host, r.Path = strings.ToLower(first), rest
	}
	switch r.Host {
	case "index.docker.io", "registry-1.docker.io", "registry.hub.docker.com":
		r.Host = Hub
	}
	if r.Host == Hub && !strings.Contains(r.Path, "/") {
		r.Path = official + "/" + r.Path
	}
	if !hostRE.MatchString(r.Host) || !pathRE.MatchString(r.Path) {
		return Ref{}, ErrNotImage
	}
	return r, nil
}

// Name is the image's repository: its registry and path.
func (r Ref) Name() string { return r.Host + "/" + r.Path }

// String is the full name, with the tag and digest it has.
func (r Ref) String() string {
	s := r.Name()
	if r.Tag != "" {
		s += ":" + r.Tag
	}
	if r.Digest != "" {
		s += "@" + r.Digest
	}
	return s
}

// Tagged is the full name without its digest.
func (r Ref) Tagged() string { r.Digest = ""; return r.String() }

// Pinned is the full name by digest alone, "" when it has none.
func (r Ref) Pinned() string {
	if r.Digest == "" {
		return ""
	}
	return r.Name() + "@" + r.Digest
}
