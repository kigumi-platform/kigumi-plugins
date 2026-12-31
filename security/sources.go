package main

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/core"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/findings"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/running"
)

// What other plugins tell. The plugin asks as itself.

const maxMessage = 300

func (s *server) calls() *core.Client {
	return &core.Client{URL: s.catalog.Core, Token: s.catalog.Token}
}

func (s *server) finder() *running.Finder {
	return &running.Finder{Core: s.calls, Plugin: "The security plugin"}
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

// toldOf is what each source answered about a subject. A source that has
// nothing to do with it isn't there.
type toldOf map[string]*sourceAnswer

type sourceAnswer struct {
	item    *findings.Item // nil when it failed
	reason  findings.Reason
	message string
	// unasked says that the source didn't answer at all, so it may well have
	// nothing to do with the subject.
	unasked bool
	of      string // the related image it is about, "" for the one asked
}

// ask asks every source about subjects, at most findings.MaxSubjects images
// or entities.
func (s *server) ask(ctx context.Context, sources []core.Provider, images bool, subjects []string) map[string]toldOf {
	ctx, cancel := context.WithTimeout(ctx, running.AskFor)
	defer cancel()
	about := "entities"
	if images {
		about = "images"
	}
	out := make(map[string]toldOf, len(subjects))
	for _, i := range subjects {
		out[i] = toldOf{}
	}
	for _, p := range sources {
		ask := func(subjects []string) (alone []string) {
			var a findings.Answer
			err := s.calls().JSON(ctx, core.Request{Method: http.MethodPost, Path: core.Path(findings.Capability, p.Name, "/findings/query"), Body: map[string]any{about: subjects}, MaxAnswer: 2 * findings.MaxAnswer, Repeatable: true}, &a)
			if err != nil {
				f := sourceAnswer{reason: findings.Unavailable, message: p.Label() + " doesn't answer right now.", unasked: true}
				if errors.Is(err, core.ErrForbidden) {
					f.reason, f.message = findings.Refused, "The security plugin isn't allowed to read what "+p.Label()+" found."
				}
				for _, i := range subjects {
					out[i][p.Name] = &f
				}
				s.metrics.sourceReads.WithLabelValues(p.Name, string(f.reason)).Add(float64(len(subjects)))
				return nil
			}
			for i := range a.Items {
				it := &a.Items[i]
				if of := out[cmp.Or(it.Image, it.Entity)]; of != nil {
					it.Tidy() // it is another plugin's
					of[p.Name] = &sourceAnswer{item: it}
					s.metrics.sourceReads.WithLabelValues(p.Name, "ok").Inc()
				}
			}
			for _, f := range a.Failures {
				of := cmp.Or(f.Image, f.Entity)
				if f.Reason == findings.AskAlone && len(subjects) > 1 {
					alone = append(alone, of)
				} else if out[of] != nil && out[of][p.Name] == nil {
					if findings.Reasons[f.Reason] == "" {
						f.Reason = findings.Unavailable
					}
					out[of][p.Name] = &sourceAnswer{reason: f.Reason, message: clip(cmp.Or(f.Message, findings.Reasons[f.Reason]), maxMessage)}
					s.metrics.sourceReads.WithLabelValues(p.Name, string(f.Reason)).Inc()
				}
			}
			return alone
		}
		for _, i := range ask(subjects) {
			if out[i] != nil {
				ask([]string{i})
			}
		}
	}
	return out
}

// relation is which digests belong to one image: the whole of it, and each
// platform's own. It never changes for a digest.
type relation struct {
	Index     string            `json:"index"`
	Platforms map[string]string `json:"platforms"` // the platform of each digest
}

// relate asks the registry which digests belong together with those of
// images, which are given with their tag and digest.
func (s *server) relate(ctx context.Context, images []string) (map[string]*relation, error) {
	ctx, cancel := context.WithTimeout(ctx, running.AskFor)
	defer cancel()
	var a struct {
		Items []struct {
			Image     string `json:"image"`
			Index     string `json:"index"`
			Platforms []struct {
				Platform string `json:"platform"`
				Digest   string `json:"digest"`
			} `json:"platforms"`
		} `json:"items"`
	}
	err := s.calls().JSON(ctx, core.Request{Method: http.MethodPost, Path: core.Path(running.Registry, "", "/images/relate"), Body: map[string]any{"images": images}, Repeatable: true}, &a)
	if err != nil {
		if errors.Is(err, core.ErrNotInstalled) || errors.Is(err, core.ErrForbidden) {
			return nil, nil
		}
		return nil, err
	}
	out := map[string]*relation{}
	for _, i := range a.Items {
		if i.Index == "" || !slices.Contains(images, i.Image) {
			continue
		}
		r := &relation{i.Index, map[string]string{}}
		for _, p := range i.Platforms {
			r.Platforms[p.Digest] = p.Platform
		}
		out[i.Image] = r
	}
	return out, nil
}

// others are the images to ask about when nothing is known of image itself:
// for a platform's the whole, and for the whole its platforms'.
func (r *relation) others(image string) []string {
	name, digest, _ := strings.Cut(image, "@")
	if digest != r.Index {
		return []string{name + "@" + r.Index}
	}
	var out []string
	for d := range r.Platforms {
		if d != digest {
			out = append(out, name+"@"+d)
		}
	}
	// The platform most servers have first, so that it is the same each time.
	slices.SortFunc(out, func(a, b string) int {
		first := func(s string) int64 { _, d, _ := strings.Cut(s, "@"); return bit(r.Platforms[d] == "linux/amd64") }
		return cmp.Or(cmp.Compare(first(b), first(a)), strings.Compare(a, b))
	})
	return out[:min(len(out), findings.MaxSubjects)]
}

// fits makes what a source knows of other, one of others, count for image.
// It answers false when none of it does.
func (r *relation) fits(image, other string, it *findings.Item) bool {
	_, digest, _ := strings.Cut(image, "@")
	_, of, _ := strings.Cut(other, "@")
	var scans []findings.Scan
	left := map[string]bool{}
	for _, sc := range it.Scans {
		if digest == r.Index {
			sc.Platform = cmp.Or(r.Platforms[of], sc.Platform) // it isn't of all of it
		} else if sc.Platform != "" && sc.Platform != r.Platforms[digest] {
			left[sc.ID] = true
			continue
		}
		scans = append(scans, sc)
	}
	it.Scans = scans
	it.Findings = slices.DeleteFunc(it.Findings, func(f findings.Finding) bool { return left[f.Scan] })
	return len(scans) > 0
}
