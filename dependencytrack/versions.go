package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/core"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/findings"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/running"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/toolprojects"
)

// A project in Dependency-Track has a version for each SBOM's. What counts
// is the one that runs, so each project is read for the entities that show
// it: what they and their instances run now, by the deploy tools, and those
// versions' results.

const staleAfter = toolprojects.StaleAfter

// analyzing is for how long after an upload its analysis is waited for.
const analyzing = time.Hour

// runs is which versions of its project an entity runs.
type runs struct {
	Of          string `json:",omitempty"` // what an instance is of
	Environment string `json:",omitempty"`
	// Deployed says that a deploy tool knows what runs. Else Versions has
	// the one to show instead: the rule's, or the project's latest.
	Deployed bool
	Chosen   bool     // by the rule's version
	Versions []string // as Dependency-Track has them, the keys of snapshot.Versions
	Absent   []string // those that run and that it doesn't have
	// Instances says that only its instances run, each with a version of
	// its own.
	Instances bool
	Images    map[string]string `json:",omitempty"` // by their digest, and the version each one is
	Away      string            `json:",omitempty"` // why what runs isn't known now
}

// release is a version of a project, as it was read. It is never changed.
type release struct {
	UUID, Version string
	Latest        bool
	Container     bool      // its SBOM is that of an image
	UploadedAt    time.Time // its SBOM, zero when it has none
	AnalyzedAt    time.Time // for vulnerabilities, zero when it never was
	Components    int
	Outdated      int
	Counts        counts

	Violations []violation
	Findings   []findings.Finding
	More       bool // there are more findings than were read
}

// snapshot is a project as it was read, for the entities that show it.
type snapshot struct {
	Name     string
	Entities map[string]*runs // also their instances
	Versions map[string]*release
	// Old says that what runs is as it was before, as a deploy tool or
	// registry didn't answer.
	Old bool `json:"-"`
}

// soon says that something is still missing that comes by itself.
func (s *server) soon(p *snapshot) bool {
	if p.Old {
		return true
	}
	for _, r := range p.Entities {
		if r.Away != "" {
			return true
		}
	}
	for _, v := range p.Versions {
		if s.pending(v) {
			return true
		}
	}
	return false
}

// pending says that its SBOM was just uploaded and isn't analyzed yet.
func (s *server) pending(v *release) bool {
	return v.AnalyzedAt.Before(v.UploadedAt) && s.now().Sub(v.UploadedAt) < analyzing
}

// also are what p is about besides the entities themselves: their instances,
// and images by their digest.
func also(p *snapshot) []string {
	var out []string
	for ref, r := range p.Entities {
		if r.Of != "" {
			out = append(out, ref)
		}
		out = slices.AppendSeq(out, maps.Keys(r.Images))
	}
	return out
}

// read reads the project for refs, nil when it is missing.
func (s *server) read(ctx context.Context, st *settings, id, name string, refs []string) (*snapshot, error) {
	v := st.servers[id]
	newest, err := v.newest(ctx, name)
	if err != nil || len(newest) == 0 {
		return nil, err
	}
	p := &reading{s: s, st: st, v: v, newest: newest, out: &snapshot{Name: name, Entities: map[string]*runs{}, Versions: map[string]*release{}}, asked: map[string]*release{}}
	if p.tools, err = s.finder().Providers(ctx, running.Deployments); err != nil {
		p.away = "Couldn't load deployments."
	}
	for _, ref := range refs {
		if err := p.entity(ctx, ref); err != nil {
			return nil, err
		}
	}
	return p.out, nil
}

func (s *server) finder() *running.Finder {
	return &running.Finder{Plugin: "The Dependency-Track plugin", Core: func() *core.Client { return &core.Client{URL: s.core, Token: s.coreToken, HTTP: s.client} }}
}

// reading is one read of a project.
type reading struct {
	s      *server
	st     *settings
	v      *trackServer
	newest []project
	tools  []core.Provider
	away   string // why deployments can't be asked for
	// lost is how long was waited for answers that didn't come, and gone the
	// last reason.
	lost  time.Duration
	gone  error
	out   *snapshot
	asked map[string]*release // by the version as it was asked for, nil for one that isn't there
}

// entity adds ref and its instances.
func (p *reading) entity(ctx context.Context, ref string) error {
	found, err := p.s.projects.Resolve(ctx, ref)
	if err != nil {
		return errors.New("the catalog can't be read right now")
	}
	if !found.Selected {
		return nil
	}
	own := &runs{}
	p.out.Entities[ref] = own
	refs := []string{}
	for _, r := range found.Entity.Relations {
		if r.Type == "hasInstance" {
			refs = append(refs, strings.ToLower(r.TargetRef))
		}
	}
	slices.Sort(refs)
	if t := p.st.versions[found.Rule]; t != nil {
		if version, ok := t.Expand(found.Entity, nil); ok {
			r, err := p.version(ctx, version)
			if err != nil {
				return err
			}
			own.Chosen = true
			own.take(version, r)
		}
		for _, i := range slices.Compact(refs) {
			p.out.Entities[i] = &runs{Of: ref, Chosen: own.Chosen, Versions: own.Versions, Absent: own.Absent}
		}
		return nil
	}
	if p.away != "" {
		own.Away = p.away
		return nil
	}
	m := &running.Map{Targets: map[string]*running.Target{}, Repositories: map[string]*running.Repository{}}
	t, _, err := running.Read(found.Raw)
	if err != nil || t == nil {
		return p.latest(ctx, own, nil) // of a kind that runs nothing itself
	}
	m.Targets[ref] = t
	targets := []*running.Target{t}
	for _, i := range slices.Compact(refs) {
		raw, err := p.s.catalog().ReadAsPlugin(ctx, i)
		if errors.Is(err, catalog.ErrNotFound) {
			continue
		}
		if err != nil {
			return errors.New("the catalog can't be read right now")
		}
		if it, _, err := running.Read(raw); err == nil && it != nil && !it.Archived {
			m.Targets[i] = it
			targets = append(targets, it)
		}
	}
	for _, t := range targets {
		for _, ref := range t.Repositories {
			if m.Repositories[ref] != nil {
				continue
			}
			raw, err := p.s.catalog().ReadAsPlugin(ctx, ref)
			if err != nil {
				continue // only images are known less well
			}
			if _, r, err := running.Read(raw); err == nil && r != nil {
				m.Repositories[ref] = r
			}
		}
	}
	any := false
	var newest *running.Found
	for _, t := range targets {
		r := own
		if t.Ref != ref {
			r = &runs{Of: ref, Environment: t.Environment}
			p.out.Entities[t.Ref] = r
		}
		looked, err := p.look(ctx, t, m.Images(t))
		if away := (*running.Away)(nil); errors.As(err, &away) {
			r.Away = away.Error()
			any = true
			continue
		}
		if err != nil {
			return err
		}
		if t.Ref == ref {
			newest = looked
		}
		if r.Deployed = len(looked.Runs) > 0; !r.Deployed {
			continue
		}
		any = true
		for _, run := range looked.Runs {
			if err := p.run(ctx, r, run, looked.Uses); err != nil {
				return err
			}
		}
	}
	switch {
	case own.Deployed || own.Away != "":
		return nil
	case any:
		own.Instances = true
		return nil
	}
	return p.latest(ctx, own, newest)
}

// look finds what t runs. While a deploy tool or registry is away, what it
// said before is the best there is.
func (p *reading) look(ctx context.Context, t *running.Target, repos []*running.Repository) (*running.Found, error) {
	var was *running.Found
	if b, ok := p.s.ran.Load(t.Ref); ok {
		was = b.(*running.Found)
	}
	var uses []running.Use
	if was != nil {
		uses = was.Uses
	}
	f, err := (*running.Found)(nil), p.gone
	if p.lost < running.AskFor { // one that hangs holds up everything else
		began := time.Now()
		if f, err = p.s.finder().Look(ctx, p.tools, t, repos, uses); err != nil {
			p.lost, p.gone = p.lost+time.Since(began), err
		}
	}
	if err != nil {
		if was != nil && ctx.Err() == nil {
			slog.InfoContext(ctx, "can't tell what runs now", "entity", t.Ref, "err", err)
			p.out.Old = true
			return was, nil
		}
		return nil, err
	}
	p.s.ran.Store(t.Ref, f)
	return f, nil
}

// take adds the version asked for, as Dependency-Track has it.
func (r *runs) take(asked string, v *release) {
	if v == nil {
		r.Absent = append(r.Absent, asked)
	} else if !slices.Contains(r.Versions, v.Version) {
		r.Versions = append(r.Versions, v.Version)
	}
}

// run adds a deployment, and the image that the version's SBOM is of: the one
// tagged with the version, or the only one it runs.
func (p *reading) run(ctx context.Context, r *runs, run running.Run, uses []running.Use) error {
	v, err := p.version(ctx, run.Version)
	if err != nil {
		return err
	}
	var own []running.Use
	for _, u := range uses {
		if u.Deployment == run.Deployment {
			own = append(own, u)
		}
	}
	if v == nil && len(own) == 1 {
		// Some tools name a deployment by its commit, and the image by its
		// version.
		if tag := tagOf(own[0]); tag != "" {
			if v, err = p.version(ctx, tag); err != nil {
				return err
			}
		}
	}
	r.take(run.Version, v)
	p.images(r, v, own)
	return nil
}

// images notes which of uses v's SBOM is of.
func (p *reading) images(r *runs, v *release, uses []running.Use) {
	if v == nil || !v.Container {
		return
	}
	for _, u := range uses {
		if u.Digest != "" && (len(uses) == 1 || sameVersion(tagOf(u), v.Version)) {
			if r.Images == nil {
				r.Images = map[string]string{}
			}
			r.Images[u.Pinned()] = v.Version
		}
	}
}

func tagOf(u running.Use) string {
	return strings.TrimPrefix(strings.TrimPrefix(u.Image, u.Name()), ":")
}

// latest is for what isn't deployed anywhere that is known.
func (p *reading) latest(ctx context.Context, r *runs, found *running.Found) error {
	k, err := p.v.latest(ctx, p.out.Name, p.newest)
	if err != nil || k == nil {
		return err
	}
	v, err := p.release(ctx, k)
	if err != nil {
		return err
	}
	r.take(k.Version, v)
	if found != nil {
		for _, u := range found.Uses {
			if sameVersion(tagOf(u), v.Version) {
				p.images(r, v, []running.Use{u})
			}
		}
	}
	return nil
}

// version reads the version that was asked for, once.
func (p *reading) version(ctx context.Context, asked string) (*release, error) {
	if v, ok := p.asked[asked]; ok {
		return v, nil
	}
	k, err := p.v.version(ctx, p.out.Name, asked)
	if err != nil {
		return nil, err
	}
	var v *release
	if k != nil {
		if v, err = p.release(ctx, k); err != nil {
			return nil, err
		}
	}
	p.asked[asked] = v
	return v, nil
}

func (p *reading) release(ctx context.Context, k *project) (*release, error) {
	if v := p.out.Versions[k.Version]; v != nil {
		return v, nil
	}
	v := &release{UUID: k.UUID, Version: k.Version, Latest: k.IsLatest, Container: k.Classifier == "CONTAINER", UploadedAt: k.Uploaded.time(), AnalyzedAt: k.Analyzed.time()}
	if k.Metrics != nil {
		v.Components, v.Counts = k.Metrics.Components, k.Metrics.counts
	}
	var err error
	if !v.UploadedAt.IsZero() {
		if p.v.policies {
			if v.Violations, err = p.v.violations(ctx, k.UUID); err != nil {
				return nil, err
			}
			sortViolations(v.Violations)
			if v.Outdated, err = p.v.outdated(ctx, k.UUID); err != nil {
				return nil, err
			}
		}
		if p.v.findings {
			if v.Findings, v.More, err = p.v.vulnerabilities(ctx, k.UUID); err != nil {
				return nil, err
			}
			slices.SortFunc(v.Findings, func(a, b findings.Finding) int { return strings.Compare(a.Key, b.Key) })
		}
	}
	p.out.Versions[k.Version] = v
	return v, nil
}

// sortViolations puts the worst first.
func sortViolations(vs []violation) {
	rank := map[string]string{"violation": "0", "warning": "1", "info": "2"}
	key := func(v violation) string {
		b, _ := json.Marshal([]string{rank[v.Level], v.Policy, v.Component, v.Version, v.Type})
		return string(b)
	}
	slices.SortFunc(vs, func(a, b violation) int { return strings.Compare(key(a), key(b)) })
}

// releases are the versions of r, and of each entity's instances when only
// those run, in the order of their names.
func (p *snapshot) releases(ref string) []*release {
	r := p.Entities[ref]
	if r == nil {
		return nil
	}
	names := slices.Clone(r.Versions)
	if r.Instances {
		for _, i := range p.Entities {
			if i.Of == ref {
				names = append(names, i.Versions...)
			}
		}
	}
	slices.Sort(names)
	var out []*release
	for _, n := range slices.Compact(names) {
		if v := p.Versions[n]; v != nil {
			out = append(out, v)
		}
	}
	return out
}
