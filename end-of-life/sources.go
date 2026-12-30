package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/core"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/imageref"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/software"
)

// What other plugins tell: which images run, their digests and what they
// contain. The plugin asks as itself.

const (
	deploymentCapability = "deployment-source.v1"
	deploymentChanged    = "deployment-source.deployment.changed.v1"
	registryCapability   = "registry.v1"
	imagePushed          = "registry.push.v1"

	maxAnswer   = 4 << 20
	maxResolve  = 50 // of one call
	maxMessage  = 300
	purposeHelm = "charts"
)

// askFor bounds the questions about one entity, or a few images. Tests change
// it.
var askFor = 20 * time.Second

// The kinds that run software.
var runKinds = []string{"component", "instance", "resource"}

// target is a component, instance or resource, and what the plugin reads
// of it.
type target struct {
	ref, kind    string
	parent       string // what an instance is of
	environment  string
	repositories []string
	archived     bool
}

// repository is an oci Repository.
type repository struct {
	ref, image string // image is its name, host/path
	archived   bool
}

// readTarget reads an entity as the catalog has it. Both are nil for one
// that doesn't matter here.
func readTarget(b json.RawMessage) (*target, *repository, error) {
	var e struct {
		entity
		Relations []struct {
			Type      string `json:"type"`
			TargetRef string `json:"targetRef"`
		} `json:"relations"`
	}
	if err := json.Unmarshal(b, &e); err != nil {
		return nil, nil, err
	}
	if e.Metadata.Name == "" || e.Metadata.Namespace == "" {
		return nil, nil, errors.New("an entity without a name or namespace")
	}
	var spec struct {
		Type      string `json:"type"`
		URL       string `json:"url"`
		Purpose   string `json:"purpose"`
		Lifecycle string `json:"lifecycle"`
	}
	json.Unmarshal(e.Spec, &spec) // what isn't as the kind has it is left empty
	kind, archived := e.kindRef(), spec.Lifecycle == "archived"
	if kind == "repository" {
		r, err := imageref.Parse(spec.URL)
		if spec.Type != "oci" || spec.Purpose == purposeHelm || err != nil {
			return nil, nil, nil
		}
		return nil, &repository{ref: strings.ToLower(e.ref()), image: r.Name(), archived: archived}, nil
	}
	if !slices.Contains(runKinds, kind) {
		return nil, nil, nil
	}
	t := &target{ref: strings.ToLower(e.ref()), kind: kind, archived: archived}
	for _, r := range e.Relations {
		to := strings.ToLower(r.TargetRef)
		switch r.Type {
		case "instanceOf":
			t.parent = to
		case "inEnvironment":
			t.environment = to
		case "usesRepository":
			t.repositories = append(t.repositories, to)
		}
	}
	return t, nil, nil
}

// calls makes calls to core as the plugin.
func (s *server) calls() *core.Client {
	return &core.Client{URL: s.catalog.Core, Token: s.catalog.Token}
}

// providers are the plugins that provide capability.
func (s *server) providers(ctx context.Context, capability string) ([]core.Provider, error) {
	ps, err := s.calls().Providers(ctx, capability, "")
	if errors.Is(err, core.ErrNotInstalled) {
		return nil, nil
	}
	return ps, err
}

// away is a source that doesn't answer now. People read it.
type away struct{ msg string }

func (a *away) Error() string { return a.msg }

func awayf(format string, args ...any) error {
	return &away{clip(fmt.Sprintf(format, args...), maxMessage)}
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
func (s *server) deployed(ctx context.Context, tools []core.Provider, ref string) ([]*live, error) {
	var out []*live
	for _, p := range tools {
		var a struct {
			Current  *live    `json:"current"`
			Warnings []string `json:"warnings"`
		}
		q := url.Values{"entity": {ref}, "limit": {"1"}}
		err := s.calls().JSON(ctx, core.Request{Path: core.Path(deploymentCapability, p.Name, "/deployments?"+q.Encode()), MaxAnswer: maxAnswer}, &a)
		switch {
		case errors.Is(err, core.ErrNotFound):
			continue
		case errors.Is(err, core.ErrForbidden):
			return nil, awayf("The end-of-life plugin isn't allowed to read its deployments.")
		case err != nil:
			return nil, awayf("%s can't tell what is deployed right now.", p.Label())
		case len(a.Warnings) > 0:
			return nil, awayf("%s can't tell all of what is deployed right now.", p.Label())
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
func (s *server) resolve(ctx context.Context, images []string) (map[string]string, error) {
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
		err := s.calls().JSON(ctx, core.Request{Method: http.MethodPost, Path: core.Path(registryCapability, "", "/images/resolve"), Body: map[string]any{"images": part}, Repeatable: true}, &a)
		switch {
		case errors.Is(err, core.ErrNotInstalled):
			return out, nil
		case errors.Is(err, core.ErrForbidden):
			return nil, awayf("The end-of-life plugin isn't allowed to look up images.")
		case err != nil:
			return nil, awayf("The registry plugin can't look up images right now.")
		}
		for _, i := range a.Items {
			out[i.Image] = i.Digest
		}
		for _, f := range a.Failures {
			if f.Reason == "unavailable" {
				return nil, awayf("The registry of %s doesn't answer right now.", f.Image)
			}
		}
	}
	return out, nil
}

// newestImage is the newest image in r's repository, nil for none.
func (s *server) newestImage(ctx context.Context, r *repository) (*use, error) {
	_, name, _ := strings.Cut(r.ref, ":")
	ns, name, _ := strings.Cut(name, "/")
	var a struct {
		Items []struct {
			Name   string `json:"name"`
			Kind   string `json:"kind"`
			Digest string `json:"digest"`
		} `json:"items"`
	}
	err := s.calls().JSON(ctx, core.Request{Path: core.Path(registryCapability, "", "/repositories/"+url.PathEscape(ns)+"/"+url.PathEscape(name)+"/tags?limit=100"), MaxAnswer: maxAnswer}, &a)
	switch {
	case errors.Is(err, core.ErrNotInstalled), errors.Is(err, core.ErrNotFound):
		return nil, nil
	case errors.Is(err, core.ErrForbidden):
		return nil, awayf("The end-of-life plugin isn't allowed to list its images.")
	case err != nil:
		return nil, awayf("Its registry doesn't answer right now.")
	}
	for _, t := range a.Items { // versions first, newest first
		if (t.Kind == "image" || t.Kind == "index") && t.Digest != "" {
			return &use{Image: r.image + ":" + t.Name, Digest: t.Digest}, nil
		}
	}
	return nil, nil
}

// look finds which images t runs. was is what is kept of it, or nil.
func (s *server) look(ctx context.Context, tools []core.Provider, t *target, repos []*repository, was *kept) (*kept, error) {
	ctx, cancel := context.WithTimeout(ctx, askFor)
	defer cancel()
	k := &kept{entity: t.ref, parent: t.parent, environment: t.environment, uses: []use{}}
	runs, err := s.deployed(ctx, tools, t.ref)
	if err != nil {
		return nil, err
	}
	// A tag can be moved, so the digest it had first is kept for as long as
	// the same deployment is live.
	before := map[[2]string]string{}
	if was != nil {
		for _, u := range was.uses {
			if u.ByTag && u.Digest != "" {
				before[[2]string{u.Deployment, u.Image}] = u.Digest
			}
		}
	}
	var guessed []bool // from the version, so not there unless found
	add := func(u use, guess bool) {
		if u.Digest == "" {
			u.ByTag, u.Digest = true, before[[2]string{u.Deployment, u.Image}]
		}
		if !slices.ContainsFunc(k.uses, func(o use) bool { return o.Image == u.Image && o.Digest == u.Digest }) {
			k.uses, guessed = append(k.uses, u), append(guessed, guess)
		}
	}
	for _, l := range runs {
		id := l.plugin + "/" + l.ID
		for _, i := range l.Images {
			if r, err := imageref.Parse(i.Image); err == nil {
				add(use{Image: r.Tagged(), Digest: i.Digest, Deployment: id}, false)
			}
		}
		if len(l.Images) == 0 {
			for _, r := range repos {
				if ref, err := imageref.Parse(r.image + ":" + l.Version); err == nil {
					add(use{Image: ref.Tagged(), Deployment: id}, true)
				}
			}
		}
	}
	var tags []string
	for _, u := range k.uses {
		if u.Digest == "" && !slices.Contains(tags, u.Image) {
			tags = append(tags, u.Image)
		}
	}
	if len(tags) > 0 {
		digests, err := s.resolve(ctx, tags)
		if err != nil {
			return nil, err
		}
		var uses []use
		for i, u := range k.uses {
			if u.Digest == "" {
				u.Digest = digests[u.Image]
			}
			if u.Digest != "" || !guessed[i] {
				uses = append(uses, u)
			}
		}
		k.uses = uses
	}
	switch {
	case len(k.uses) > 0:
		k.how = howDeployed
	case len(runs) > 0:
		k.message = "Its deployments don't tell which images run, and no image in its registry is tagged with the version."
	case t.kind == "instance":
		k.message = "No deployment of it is known."
	default:
		for _, r := range repos {
			u, err := s.newestImage(ctx, r)
			if err != nil {
				return nil, err
			}
			if u != nil {
				k.uses, k.how = append(k.uses, *u), howNewest
			}
		}
		if k.how == "" {
			k.message = "No deployment or image of it is known."
		}
	}
	return k, nil
}

// What contentsOf asks about, as the contract calls it.
const (
	aboutImages   = "images"
	aboutEntities = "entities"
)

// failure is why a subject's software isn't known. unasked says that the
// source didn't answer at all, so it may well have nothing on the subject.
type failure struct {
	software.Failure
	unasked bool
}

// contentsOf asks every source for the software of subjects, at most
// software.MaxSubjects images or entities. Each image is in one of the
// answers. An entity is in neither when no source has it.
func (s *server) contentsOf(ctx context.Context, sources []core.Provider, about string, subjects []string) (map[string]*software.Contents, map[string]failure) {
	ctx, cancel := context.WithTimeout(ctx, askFor)
	defer cancel()
	of := func(image, entity string) string {
		if about == aboutImages {
			return image
		}
		return entity
	}
	got, failed := map[string]*software.Contents{}, map[string]failure{}
	// What tells most of why nothing is known, the most hopeful first.
	order := []software.Reason{software.Pending, software.Unavailable, software.Refused, software.Unreadable, software.NotFound, software.NoSoftware}
	fail := func(subject string, f failure) {
		if was, ok := failed[subject]; !ok || was.unasked && !f.unasked || was.unasked == f.unasked && slices.Index(order, f.Reason) < slices.Index(order, was.Reason) {
			f.Message = clip(cmp.Or(f.Message, software.Reasons[f.Reason]), maxMessage)
			failed[subject] = f
		}
	}
	for _, p := range sources {
		ask := func(subjects []string) (alone []string) {
			var a software.Answer
			err := s.calls().JSON(ctx, core.Request{Method: http.MethodPost, Path: core.Path(software.Capability, p.Name, "/software/query"), Body: map[string]any{about: subjects}, MaxAnswer: 4 * software.MaxAnswer, Repeatable: true}, &a)
			if err != nil {
				f := failure{software.Failure{Reason: software.Unavailable, Message: p.Label() + " doesn't answer right now."}, true}
				if errors.Is(err, core.ErrForbidden) {
					f.Reason, f.Message = software.Refused, "The end-of-life plugin isn't allowed to read what "+about+" contain."
				}
				for _, i := range subjects {
					fail(i, f)
				}
				return nil
			}
			for i := range a.Items {
				c := &a.Items[i]
				subject := of(c.Image, c.Entity)
				if !slices.Contains(subjects, subject) {
					continue
				}
				switch was := got[subject]; {
				case was == nil:
					got[subject] = c
				case about == aboutEntities: // each can have something else that runs
					was.Software = append(was.Software, c.Software...)
					was.OS = cmp.Or(was.OS, c.OS)
					if !strings.Contains(was.Tool, c.Tool) {
						was.Tool += ", " + c.Tool
					}
					if c.ObservedAt.Before(was.ObservedAt) {
						was.ObservedAt = c.ObservedAt
					}
					was.SentBy = cmp.Or(was.SentBy, c.SentBy)
				case (was.SentBy == "") != (c.SentBy == ""):
					// What a plugin read in the registry counts more than what
					// somebody sent, however much is in that.
					if c.SentBy == "" {
						got[subject] = c
					}
				case len(c.Software) > len(was.Software):
					got[subject] = c
				}
			}
			for _, f := range a.Failures {
				subject := of(f.Image, f.Entity)
				if f.Reason == software.AskAlone && len(subjects) > 1 {
					alone = append(alone, subject)
				} else if slices.Contains(subjects, subject) {
					fail(subject, failure{f, false})
				}
			}
			return alone
		}
		for _, i := range ask(subjects) {
			ask([]string{i})
		}
	}
	if about == aboutEntities {
		return got, failed
	}
	for _, i := range subjects {
		if _, ok := failed[i]; !ok && got[i] == nil {
			f := failure{Failure: software.Failure{Image: i, Reason: software.NoSoftware, Message: "No registry that kigumi reads has this image."}}
			if len(sources) == 0 {
				f.Message = "No plugin that tells what images contain is set up."
			}
			failed[i] = f
		}
	}
	return got, failed
}

// readAll lists what runs software, and the images' repositories.
func (s *server) readAll(ctx context.Context) (map[string]*target, map[string]*repository, bool, error) {
	targets, repos, complete := map[string]*target{}, map[string]*repository{}, true
	for _, kind := range append([]string{"repository"}, runKinds...) {
		done, err := s.catalog.List(ctx, catalog.Query{Kind: kind}, "", func(b json.RawMessage) {
			t, r, err := readTarget(b)
			switch {
			case err != nil:
			case t != nil:
				targets[t.ref] = t
			case r != nil:
				repos[r.ref] = r
			}
		})
		if err != nil {
			return nil, nil, false, err
		}
		complete = complete && done
	}
	return targets, repos, complete, nil
}
