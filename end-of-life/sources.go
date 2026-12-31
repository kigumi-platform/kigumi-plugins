package main

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/core"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/running"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/software"
)

// What other plugins tell: which images run, their digests and what they
// contain. The plugin asks as itself.

const (
	deploymentCapability = running.Deployments
	deploymentChanged    = running.DeploymentChanged
	registryCapability   = running.Registry
	imagePushed          = running.ImagePushed

	howDeployed = running.Deployed
	howNewest   = running.Newest

	maxMessage = 300
)

// The kinds that run software.
var runKinds = running.Kinds

// use is an image an entity runs.
type use = running.Use

// finder finds which images run.
func (s *server) finder() *running.Finder {
	return &running.Finder{Core: s.calls, Plugin: "The end-of-life plugin"}
}

// calls makes calls to core as the plugin.
func (s *server) calls() *core.Client {
	return &core.Client{URL: s.catalog.Core, Token: s.catalog.Token}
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
	ctx, cancel := context.WithTimeout(ctx, running.AskFor)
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
