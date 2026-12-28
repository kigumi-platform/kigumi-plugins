package main

import (
	"regexp"
	"slices"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/glob"
)

// What a deployment's version is taken from, a rule's version.
const (
	versionImage    = "image"    // the tag of the image that runs
	versionChart    = "chart"    // the Helm chart's version
	versionRevision = "revision" // the commit
)

var versionKinds = []string{versionImage, versionChart, versionRevision}

const (
	maxVersion  = 128
	maxRevision = 128
	maxMessage  = 500
)

// naming is how the versions of one Application's deployments are told.
type naming struct {
	from  string   // one of versionKinds
	image string   // a pattern of the image's repository, "" to find it
	names []string // what the image may be called: the entity, its component
}

// image is a container image's reference in its parts.
type image struct{ repo, tag, digest string }

func parseImage(s string) image {
	var i image
	s, i.digest, _ = strings.Cut(strings.TrimSpace(s), "@")
	// A : after the last / starts the tag; one before it, a port.
	if c := strings.LastIndexByte(s, ':'); c > strings.LastIndexByte(s, '/') {
		s, i.tag = s[:c], s[c+1:]
	}
	i.repo = s
	return i
}

func (i image) version() string {
	switch {
	case i.tag != "":
		return i.tag
	case i.digest != "":
		return short(i.digest)
	}
	return "latest"
}

// pick is the version of the image n is about among those that run, "" when
// it can't be told which that is. While a rollout goes on, both the old and
// the new run, and both are given.
func (n naming) pick(images []string) string {
	var all []image
	var repos []string
	for _, s := range images {
		i := parseImage(s)
		if i.repo == "" || n.image != "" && !glob.Match(n.image, i.repo) {
			continue
		}
		all = append(all, i)
		if !slices.Contains(repos, i.repo) {
			repos = append(repos, i.repo)
		}
	}
	if len(repos) > 1 && n.image == "" {
		// Several images, such as a sidecar's: the one called as the entity.
		repos = slices.DeleteFunc(repos, func(r string) bool {
			return !slices.Contains(n.names, strings.ToLower(r[strings.LastIndexByte(r, '/')+1:]))
		})
	}
	if len(repos) != 1 {
		return ""
	}
	var versions []string
	for _, i := range all {
		if v := i.version(); i.repo == repos[0] && !slices.Contains(versions, v) {
			versions = append(versions, v)
		}
	}
	return clip(strings.Join(versions, ", "), maxVersion)
}

// live is the version of what runs now, and whether its image told it.
func (n naming) live(a *application, s *synced) (version string, byImage bool) {
	if n.from == versionImage {
		if v := n.pick(a.Status.Summary.Images); v != "" {
			return v, true
		}
	}
	return n.recorded(s, false), false
}

// recorded is the version of a sync by what Argo CD keeps of it: an image
// it set, else the chart's version, else the commit. With byImage, the
// version live is an image's, so a chart's is marked as one.
func (n naming) recorded(s *synced, byImage bool) string {
	src, rev := s.main()
	if n.from == versionImage {
		if v := n.pick(src.images()); v != "" {
			return v
		}
		if v := src.imageTag(); v != "" {
			return clip(v, maxVersion)
		}
	}
	switch {
	case rev == "":
		return "unknown"
	case src.Chart != "" && n.from != versionRevision && byImage:
		return clip("chart "+rev, maxVersion)
	}
	return clip(short(rev), maxVersion)
}

// main is the source that deploys, and its revision: with several, the
// first that is a chart or a path, not one that only lends its files.
func (s *synced) main() (source, string) {
	if len(s.Sources) == 0 {
		return s.Source, s.Revision
	}
	at := max(slices.IndexFunc(s.Sources, func(x source) bool { return x.Chart != "" || x.Path != "" }), 0)
	rev := s.Revision
	if at < len(s.Revisions) {
		rev = s.Revisions[at]
	}
	return s.Sources[at], rev
}

// images are those the source sets with Kustomize, each "image:tag" or
// "image=other:tag".
func (s source) images() []string {
	if s.Kustomize == nil {
		return nil
	}
	var out []string
	for _, i := range s.Kustomize.Images {
		if _, to, ok := strings.Cut(i, "="); ok {
			i = to
		}
		if p := parseImage(i); p.tag != "" || p.digest != "" {
			out = append(out, i)
		}
	}
	return out
}

// imageTag is the tag the source sets with a Helm parameter, "" unless it
// sets exactly one.
func (s source) imageTag() string {
	if s.Helm == nil {
		return ""
	}
	tag, n := "", 0
	for _, p := range s.Helm.Parameters {
		if (p.Name == "image.tag" || strings.HasSuffix(p.Name, ".image.tag")) && p.Value != "" {
			tag, n = p.Value, n+1
		}
	}
	if n != 1 {
		return ""
	}
	return tag
}

var commitRE = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

// short is a commit or a digest as people write it; anything else is as is.
func short(rev string) string {
	if commitRE.MatchString(rev) {
		return rev[:7]
	}
	if algo, sum, ok := strings.Cut(rev, ":"); ok && commitRE.MatchString(sum) {
		return algo + ":" + sum[:12]
	}
	return rev
}

// clip cuts s to at most n bytes, between characters.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n]
}

// firstLine is what s starts with, as a message for a table.
func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	return clip(s, maxMessage)
}

// by names who started a sync, as Argo CD knows them.
func (i initiator) by() string {
	if i.Automated {
		return "automated sync"
	}
	return clip(i.Username, 256)
}
