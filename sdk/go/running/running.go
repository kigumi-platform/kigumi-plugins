// Package running tells which images each component, instance and resource
// runs: by the deploy tools (deployment-source.v1), or else the newest in its
// registry (registry.v1). Plugins that judge what runs share it, so that they
// agree on it.
//
// Map has what the catalog says, and Finder asks the others. Neither keeps
// anything: a plugin has records of its own.
package running

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/core"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/imageref"
)

// The capabilities that are asked, and their events.
const (
	Deployments       = "deployment-source.v1"
	DeploymentChanged = "deployment-source.deployment.changed.v1"
	Registry          = "registry.v1"
	ImagePushed       = "registry.push.v1"

	maxAnswer  = 4 << 20
	maxResolve = 50 // of one call
	maxMessage = 300
)

// AskFor bounds the questions about one entity. Tests change it.
var AskFor = 20 * time.Second

// How an entity's images are known.
const (
	Deployed = "deployed" // a deploy tool says that they run
	Newest   = "newest"   // only the newest in its registry
)

// Use is an image an entity runs.
type Use struct {
	Image  string `json:"image"` // with its tag
	Digest string `json:"digest,omitempty"`
	// ByTag says that the digest is the one the tag had when the
	// deployment was first seen.
	ByTag      bool   `json:"byTag,omitempty"`
	Deployment string `json:"deployment,omitempty"` // plugin and id
}

// Pinned is the image by its digest, as sources take it; "" without one.
func (u Use) Pinned() string {
	if u.Digest == "" {
		return ""
	}
	return u.Name() + "@" + u.Digest
}

// Name is the image without its tag: the repository it is in.
func (u Use) Name() string {
	if c := strings.LastIndexByte(u.Image, ':'); c > strings.LastIndexByte(u.Image, '/') {
		return u.Image[:c]
	}
	return u.Image
}

// Finder asks other plugins which images run. It asks as the plugin itself.
type Finder struct {
	Core func() *core.Client
	// Plugin is the plugin's name in messages people read, such as "The
	// end-of-life plugin".
	Plugin string
}

// Providers are the plugins that provide capability.
func (f *Finder) Providers(ctx context.Context, capability string) ([]core.Provider, error) {
	ps, err := f.Core().Providers(ctx, capability, "")
	if errors.Is(err, core.ErrNotInstalled) {
		return nil, nil
	}
	return ps, err
}

// Away is another plugin that doesn't answer now. People read it.
type Away struct{ msg string }

func (a *Away) Error() string { return a.msg }

func awayf(format string, args ...any) error {
	return &Away{clip(fmt.Sprintf(format, args...), maxMessage)}
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

// live is what a deploy tool says runs now.
type live struct {
	ID      string `json:"id"`
	Version string `json:"version"`
	Images  []struct {
		Image  string `json:"image"`
		Digest string `json:"digest"`
	} `json:"images"`
	plugin string
}

// deployed is what runs of ref, by each deploy tool that knows it. One that
// can't answer is an error: what it would have said could be what matters.
func (f *Finder) deployed(ctx context.Context, tools []core.Provider, ref string) ([]*live, error) {
	var out []*live
	for _, p := range tools {
		var a struct {
			Current  *live    `json:"current"`
			Warnings []string `json:"warnings"`
		}
		q := url.Values{"entity": {ref}, "limit": {"1"}}
		err := f.Core().JSON(ctx, core.Request{Path: core.Path(Deployments, p.Name, "/deployments?"+q.Encode()), MaxAnswer: maxAnswer}, &a)
		switch {
		case errors.Is(err, core.ErrNotFound):
			continue
		case errors.Is(err, core.ErrForbidden):
			return nil, awayf("%s isn't allowed to read its deployments.", f.Plugin)
		case err != nil:
			return nil, awayf("Couldn't load deployments from %s.", p.Label())
		case len(a.Warnings) > 0:
			return nil, awayf("Couldn't load all deployments from %s.", p.Label())
		}
		if a.Current != nil {
			a.Current.plugin = p.Name
			out = append(out, a.Current)
		}
	}
	return out, nil
}

// resolve is the digest of each of images, by its tag. One that isn't in
// the answer has none that kigumi can read.
func (f *Finder) resolve(ctx context.Context, images []string) (map[string]string, error) {
	out := map[string]string{}
	for part := range slices.Chunk(images, maxResolve) {
		var a struct {
			Items []struct {
				Image  string `json:"image"`
				Digest string `json:"digest"`
			} `json:"items"`
			Failures []struct {
				Image  string `json:"image"`
				Reason string `json:"reason"`
			} `json:"failures"`
		}
		err := f.Core().JSON(ctx, core.Request{Method: http.MethodPost, Path: core.Path(Registry, "", "/images/resolve"), Body: map[string]any{"images": part}, Repeatable: true}, &a)
		switch {
		case errors.Is(err, core.ErrNotInstalled):
			return out, nil
		case errors.Is(err, core.ErrForbidden):
			return nil, awayf("%s isn't allowed to look up images.", f.Plugin)
		case err != nil:
			return nil, awayf("Couldn't look up images in the registry.")
		}
		for _, i := range a.Items {
			out[i.Image] = i.Digest
		}
		for _, x := range a.Failures {
			if x.Reason == "unavailable" {
				return nil, awayf("Couldn't reach the registry of %s.", x.Image)
			}
		}
	}
	return out, nil
}

// newest is the newest image in r's repository, nil for none.
func (f *Finder) newest(ctx context.Context, r *Repository) (*Use, error) {
	_, name, _ := strings.Cut(r.Ref, ":")
	ns, name, _ := strings.Cut(name, "/")
	var a struct {
		Items []struct {
			Name   string `json:"name"`
			Kind   string `json:"kind"`
			Digest string `json:"digest"`
		} `json:"items"`
	}
	err := f.Core().JSON(ctx, core.Request{Path: core.Path(Registry, "", "/repositories/"+url.PathEscape(ns)+"/"+url.PathEscape(name)+"/tags?limit=100"), MaxAnswer: maxAnswer}, &a)
	switch {
	case errors.Is(err, core.ErrNotInstalled), errors.Is(err, core.ErrNotFound):
		return nil, nil
	case errors.Is(err, core.ErrForbidden):
		return nil, awayf("%s isn't allowed to list its images.", f.Plugin)
	case err != nil:
		return nil, awayf("Couldn't reach its registry.")
	}
	for _, t := range a.Items { // versions first, newest first
		if (t.Kind == "image" || t.Kind == "index") && t.Digest != "" {
			return &Use{Image: r.Image + ":" + t.Name, Digest: t.Digest}, nil
		}
	}
	return nil, nil
}

// Run is a deployment that is live.
type Run struct {
	Deployment string // plugin and id, as a Use has it
	Version    string // as the deploy tool names it
}

// Found is what an entity runs.
type Found struct {
	Runs    []Run  // by each deploy tool, nil for none
	Uses    []Use  // never nil
	How     string // Deployed or Newest, "" when no image is known
	Message string // why none is
}

// Look finds which images t runs, by tools and the repositories of m. was is
// what was found the last time, or nil. An error is an *Away: what was found
// before may still be so.
func (f *Finder) Look(ctx context.Context, tools []core.Provider, t *Target, repos []*Repository, was []Use) (*Found, error) {
	ctx, cancel := context.WithTimeout(ctx, AskFor)
	defer cancel()
	k := &Found{Uses: []Use{}}
	runs, err := f.deployed(ctx, tools, t.Ref)
	if err != nil {
		return nil, err
	}
	// A tag can be moved, so the digest it had first is kept for as long as
	// the same deployment is live.
	before := map[[2]string]string{}
	for _, u := range was {
		if u.ByTag && u.Digest != "" {
			before[[2]string{u.Deployment, u.Image}] = u.Digest
		}
	}
	var guessed []bool // from the version, so not there unless found
	add := func(u Use, guess bool) {
		if u.Digest == "" {
			u.ByTag, u.Digest = true, before[[2]string{u.Deployment, u.Image}]
		}
		if !slices.ContainsFunc(k.Uses, func(o Use) bool { return o.Image == u.Image && o.Digest == u.Digest }) {
			k.Uses, guessed = append(k.Uses, u), append(guessed, guess)
		}
	}
	for _, l := range runs {
		id := l.plugin + "/" + l.ID
		k.Runs = append(k.Runs, Run{Deployment: id, Version: l.Version})
		for _, i := range l.Images {
			if r, err := imageref.Parse(i.Image); err == nil {
				add(Use{Image: r.Tagged(), Digest: i.Digest, Deployment: id}, false)
			}
		}
		if len(l.Images) == 0 {
			for _, r := range repos {
				if ref, err := imageref.Parse(r.Image + ":" + l.Version); err == nil {
					add(Use{Image: ref.Tagged(), Deployment: id}, true)
				}
			}
		}
	}
	var tags []string
	for _, u := range k.Uses {
		if u.Digest == "" && !slices.Contains(tags, u.Image) {
			tags = append(tags, u.Image)
		}
	}
	if len(tags) > 0 {
		digests, err := f.resolve(ctx, tags)
		if err != nil {
			return nil, err
		}
		var uses []Use
		for i, u := range k.Uses {
			if u.Digest == "" {
				u.Digest = digests[u.Image]
			}
			if u.Digest != "" || !guessed[i] {
				uses = append(uses, u)
			}
		}
		k.Uses = uses
	}
	switch {
	case len(k.Uses) > 0:
		k.How = Deployed
	case len(runs) > 0:
		k.Message = "Its deployments don't tell which images run, and no image in its registry is tagged with the version."
	case t.Kind == "instance":
		k.Message = "No deployment of it is known."
	default:
		for _, r := range repos {
			u, err := f.newest(ctx, r)
			if err != nil {
				return nil, err
			}
			if u != nil {
				k.Uses, k.How = append(k.Uses, *u), Newest
			}
		}
		if k.How == "" {
			k.Message = "No deployment or image of it is known."
		}
	}
	return k, nil
}

// Backoff is how long to wait after tries failures in a row.
func Backoff(tries int) time.Duration {
	return Spread(min(30*time.Second<<min(tries, 10), time.Hour))
}

// Spread is d and up to a quarter more, so that not all comes at once.
func Spread(d time.Duration) time.Duration { return d + rand.N(d/4) }

// Each runs f for 0..n-1, at most atOnce at a time, and waits.
func Each(n, atOnce int, f func(int)) {
	var wg sync.WaitGroup
	slots := make(chan struct{}, atOnce)
	for i := range n {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			f(i)
		})
	}
	wg.Wait()
}
