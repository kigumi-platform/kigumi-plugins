package main

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/facts"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/findings"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/toolprojects"
)

// fact-source.v1: whether an entity's licenses are allowed, for scorecards.
// The names say nothing of Dependency-Track, so that another tool can give
// the same.

var factKinds = []string{"component", "resource"}

func offeredFacts() []facts.Fact {
	fact := func(name, title, description string, typ facts.Type) facts.Fact {
		return facts.Fact{Name: "licenses." + name, Title: title, Description: description, Type: typ, Kinds: factKinds, MaxAge: staleAfter}
	}
	return []facts.Fact{
		fact("violations", "License violations", "How many components it runs have a license that a policy forbids. None when its SBOM wasn't checked.", facts.Number),
		fact("warnings", "License warnings", "How many components it runs have a license that a policy warns of. None when its SBOM wasn't checked.", facts.Number),
		fact("checkedAt", "Licenses checked", "When the SBOM that was checked was uploaded, the oldest when several versions run.", facts.Time),
	}
}

func (s *server) readFacts(ctx context.Context, q facts.Query) (*facts.Answer, error) {
	st := s.settings.Load()
	if st == nil {
		return nil, errors.New("not configured yet")
	}
	out := &facts.Answer{}
	if !st.policies {
		return out, nil
	}
	for _, ref := range q.Entities {
		t, err := s.projects.Known(ctx, ref)
		if err != nil {
			return nil, err
		}
		if t == nil {
			continue
		}
		h := s.projects.Look(t)
		p := h.Data
		if p == nil || p.Entities[ref] == nil {
			if h.Tried && !h.Missing {
				out.Failures = append(out.Failures, facts.Failure{Entity: ref, Message: "Couldn't reach " + t.Title + "."})
			} else if !h.Tried {
				s.projects.Tell(ref, t)
			}
			continue
		}
		if p.away(ref) {
			out.Failures = append(out.Failures, facts.Failure{Entity: ref, Message: "Couldn't load deployments."})
			continue
		}
		var bad, warn, at any
		link := ""
		if vs := p.releases(ref); len(vs) > 0 && !p.absent(ref) && !slices.ContainsFunc(vs, func(v *release) bool { return v.UploadedAt.IsZero() }) {
			n := map[string]map[string]bool{"violation": {}, "warning": {}}
			oldest := vs[0].UploadedAt
			for _, v := range vs {
				if v.UploadedAt.Before(oldest) {
					oldest = v.UploadedAt
				}
				for _, x := range v.Violations {
					if x.Type == "license" && n[x.Level] != nil {
						n[x.Level][x.Component] = true
					}
				}
			}
			bad, warn, at, link = float64(len(n["violation"])), float64(len(n["warning"])), oldest, s.link(t, vs[0], "policyViolations")
		}
		e := facts.EntityFacts{Entity: ref}
		for _, f := range []struct {
			name  string
			value any
		}{{"violations", bad}, {"warnings", warn}, {"checkedAt", at}} {
			e.Facts = append(e.Facts, facts.Value{Name: "licenses." + f.name, Value: f.value, ObservedAt: h.At, URL: link})
		}
		out.Items = append(out.Items, e)
	}
	return out, nil
}

// of are the runs of ref, and of its instances when only those run.
func (p *snapshot) of(ref string) (out []*runs) {
	r := p.Entities[ref]
	if r == nil {
		return nil
	}
	out = append(out, r)
	if r.Instances {
		for _, i := range p.Entities {
			if i.Of == ref {
				out = append(out, i)
			}
		}
	}
	return out
}

func (p *snapshot) away(ref string) bool {
	return slices.ContainsFunc(p.of(ref), func(r *runs) bool { return r.Away != "" })
}

// absent says that a version runs that Dependency-Track doesn't have.
func (p *snapshot) absent(ref string) bool {
	return slices.ContainsFunc(p.of(ref), func(r *runs) bool { return len(r.Absent) > 0 })
}

// readFindings answers security-source.v1 for entities. One that no rule
// selects is in neither list.
func (s *server) readFindings(ctx context.Context, refs []string) (*findings.Answer, error) {
	st := s.settings.Load()
	if st == nil {
		return nil, errors.New("not configured yet")
	}
	out := &findings.Answer{}
	if !st.findings {
		return out, nil
	}
	for _, ref := range refs {
		found, err := s.projects.Resolve(ctx, ref)
		if err != nil {
			return nil, err
		}
		if !found.Selected {
			continue
		}
		t := found.Target
		fail := func(r findings.Reason, message string) {
			if r == findings.Pending || r == findings.Unavailable || r == findings.Refused {
				s.projects.Tell(ref, t)
			}
			out.Failures = append(out.Failures, findings.Failure{Entity: ref, Reason: r, Message: message})
		}
		if t == nil {
			fail(findings.NotScanned, found.Why)
			continue
		}
		h := s.projects.Look(t)
		status := toolprojects.Status(h.Err)
		switch {
		case h.Missing:
			fail(findings.NotScanned, t.NotFound())
			continue
		case h.Data == nil && !h.Tried:
			fail(findings.Pending, "Its project in "+t.Title+" is being read.")
			continue
		case h.Data == nil && (status == http.StatusUnauthorized || status == http.StatusForbidden):
			fail(findings.Refused, "kigumi doesn't have access to "+t.Title+".")
			continue
		case h.Data == nil:
			fail(findings.Unavailable, "Couldn't reach "+t.Title+".")
			continue
		}
		p := h.Data
		r := p.Entities[ref]
		if r == nil || r.Instances || r.Of != "" && !r.Deployed && r.Away == "" && len(r.Versions)+len(r.Absent) == 0 {
			continue // it runs nothing itself, as far as anybody tells
		}
		it := findings.Item{Entity: ref, Findings: []findings.Finding{}}
		var why string
		pending := false
		for _, name := range r.Versions {
			v := p.Versions[name]
			if reason, text := s.unscanned(t, v); text != "" {
				why, pending = text, pending || reason == findings.Pending
				continue
			}
			s.add(&it, t, v)
		}
		switch {
		case len(it.Scans) > 0:
			// Another version that runs wasn't scanned: this isn't all.
			it.Truncated = it.Truncated || why != "" || len(r.Absent) > 0
			out.Items = append(out.Items, it)
		case pending:
			fail(findings.Pending, why)
		case why != "":
			fail(findings.NotScanned, why)
		case r.Away != "":
			fail(findings.Unavailable, r.Away)
		case len(r.Absent) > 0:
			fail(findings.NotScanned, notThere(t, r.Absent))
		default:
			fail(findings.NotScanned, "Its project in "+t.Title+" has no SBOM yet.")
		}
	}
	return out, nil
}

// notThere tells people that what runs isn't in Dependency-Track.
func notThere(t *toolprojects.Target, versions []string) string {
	return t.Title + " has no version " + strings.Join(versions, " or ") + " of " + toolprojects.Clip(t.Project, 150) + ". Upload the SBOM in the build."
}

// unscanned is why v has no result, "" when it has one.
func (s *server) unscanned(t *toolprojects.Target, v *release) (findings.Reason, string) {
	switch {
	case v.UploadedAt.IsZero():
		return findings.NotScanned, "Version " + v.Version + " has no SBOM in " + t.Title + "."
	case v.AnalyzedAt.IsZero() && s.pending(v):
		return findings.Pending, t.Title + " is analyzing version " + v.Version + "."
	case v.AnalyzedAt.IsZero():
		return findings.NotScanned, t.Title + " hasn't analyzed version " + v.Version + " for vulnerabilities."
	}
	return "", ""
}

// add adds what was found in v, a scan of its own.
func (s *server) add(it *findings.Item, t *toolprojects.Target, v *release) {
	it.Scans = append(it.Scans, findings.Scan{ID: v.UUID, Tool: tool.Name, Kinds: []findings.Kind{findings.Vulnerability},
		ObservedAt: v.AnalyzedAt, Version: v.Version, URL: s.link(t, v, "findings")})
	it.Findings = append(it.Findings, v.Findings...)
	it.Truncated = it.Truncated || v.More
}

// readImages answers security-source.v1 for images: those whose SBOM a
// version has, by what the deploy tools say runs.
func (s *server) readImages(_ context.Context, images []string) (*findings.Answer, error) {
	st := s.settings.Load()
	if st == nil {
		return nil, errors.New("not configured yet")
	}
	out := &findings.Answer{}
	if !st.findings {
		return out, nil
	}
	type of struct {
		server string
		v      *release
	}
	known := map[string]of{}
	s.projects.Each(func(server, _ string, p *snapshot) {
		for _, r := range p.Entities {
			for image, name := range r.Images {
				if was, ok := known[image]; slices.Contains(images, image) && (!ok || was.v.AnalyzedAt.Before(p.Versions[name].AnalyzedAt)) {
					known[image] = of{server, p.Versions[name]}
				}
			}
		}
	})
	ready := s.projects.Ready()
	for _, image := range images {
		k, ok := known[image]
		if !ok {
			if !ready {
				out.Failures = append(out.Failures, findings.Failure{Image: image, Reason: findings.Pending, Message: tool.Name + " is being read."})
			}
			continue
		}
		t := &toolprojects.Target{Server: k.server, Title: st.title(k.server)}
		if reason, why := s.unscanned(t, k.v); why != "" {
			out.Failures = append(out.Failures, findings.Failure{Image: image, Reason: reason, Message: why})
			continue
		}
		it := findings.Item{Image: image}
		s.add(&it, t, k.v)
		out.Items = append(out.Items, it)
	}
	return out, nil
}

func (st *settings) title(server string) string {
	for _, c := range st.config.Servers {
		if c.ID == server {
			return c.Title
		}
	}
	return tool.Name
}

// link is v's page, "" when its server is no longer in the config.
func (s *server) link(t *toolprojects.Target, v *release, tab string) string {
	if st := s.settings.Load(); st.servers[t.Server] != nil {
		return st.servers[t.Server].public + "/projects/" + v.UUID + "/" + tab
	}
	return ""
}

func orNil(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	t = t.UTC()
	return &t
}
