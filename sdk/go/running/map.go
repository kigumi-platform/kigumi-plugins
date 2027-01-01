package running

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/imageref"
	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

const purposeHelm = "charts"

// Kinds are the kinds that run software.
var Kinds = []string{"component", "instance", "resource"}

// WatchKinds are the kinds a Map has.
var WatchKinds = append([]string{"repository"}, Kinds...)

// Target is a component, instance or resource, and what matters here of it.
// Refs are lowercase.
type Target struct {
	Ref, Kind    string
	Parent       string // what an instance is of
	Environment  string
	Repositories []string // of any type
	Folders      []Folder
	Owners       []string // by its own ownedBy
	Archived     bool
}

// Folder is a part of a Repository that is a Target's own.
type Folder struct {
	Repository string
	Path       string // "" for all of it
}

// Repository is one with images or code, of type oci or git.
type Repository struct {
	Ref      string
	Image    string // the name of its images, host/path, "" for one with code
	Owners   []string
	Archived bool
}

// Read reads an entity as the catalog has it. Both are nil for one that
// doesn't matter here.
func Read(b json.RawMessage) (*Target, *Repository, error) {
	var e struct {
		APIVersion string `json:"apiVersion"`
		Kind       string `json:"kind"`
		Metadata   struct {
			Name      string `json:"name"`
			Namespace string `json:"namespace"`
		} `json:"metadata"`
		Spec      json.RawMessage `json:"spec"`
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
	var kept struct {
		Repositories []struct {
			Repository string `json:"repository"`
			Path       string `json:"path"`
		} `json:"repositories"`
	}
	json.Unmarshal(e.Spec, &spec) // what isn't as the kind has it is left empty
	kind, archived := catalogspec.KindRefOf(e.APIVersion, e.Kind), spec.Lifecycle == "archived"
	ref := kind + ":" + strings.ToLower(e.Metadata.Namespace+"/"+e.Metadata.Name)
	var owners []string
	for _, r := range e.Relations {
		if r.Type == "ownedBy" {
			owners = append(owners, strings.ToLower(r.TargetRef))
		}
	}
	if kind == "repository" {
		if spec.Type == "git" {
			return nil, &Repository{Ref: ref, Owners: owners, Archived: archived}, nil
		}
		r, err := imageref.Parse(spec.URL)
		if spec.Type != "oci" || spec.Purpose == purposeHelm || err != nil {
			return nil, nil, nil
		}
		return nil, &Repository{Ref: ref, Image: r.Name(), Owners: owners, Archived: archived}, nil
	}
	if !slices.Contains(Kinds, kind) {
		return nil, nil, nil
	}
	t := &Target{Ref: ref, Kind: kind, Owners: owners, Archived: archived}
	for _, r := range e.Relations {
		to := strings.ToLower(r.TargetRef)
		switch r.Type {
		case "instanceOf":
			t.Parent = to
		case "inEnvironment":
			t.Environment = to
		case "usesRepository":
			t.Repositories = append(t.Repositories, to)
		}
	}
	json.Unmarshal(e.Spec, &kept)
	for _, r := range kept.Repositories {
		if to, err := catalogspec.ParseRef(r.Repository, "repository"); err == nil {
			t.Folders = append(t.Folders, Folder{strings.ToLower(to), strings.Trim(r.Path, "/")})
		}
	}
	return t, nil, nil
}

// Map is what the catalog says of what can run software. One goroutine uses
// it.
type Map struct {
	Targets      map[string]*Target
	Repositories map[string]*Repository
	// Complete says that the catalog had listed everything. Until then,
	// what isn't here may still come.
	Complete bool
	Listed   time.Time
}

// List lists all of it again. m stays as it was when that fails.
func (m *Map) List(ctx context.Context, c *catalog.Client, now time.Time) error {
	n := Map{map[string]*Target{}, map[string]*Repository{}, true, now}
	for _, kind := range WatchKinds {
		done, err := c.List(ctx, catalog.Query{Kind: kind}, "", func(b json.RawMessage) {
			t, r, err := Read(b)
			switch {
			case err != nil:
			case t != nil:
				n.Targets[t.Ref] = t
			case r != nil:
				n.Repositories[r.Ref] = r
			}
		})
		if err != nil {
			return fmt.Errorf("the catalog can't be listed: %w", err)
		}
		n.Complete = n.Complete && done
	}
	*m = n
	return nil
}

// Reread reads the entities that changed, and adds the refs of those to look
// at again to look.
func (m *Map) Reread(ctx context.Context, c *catalog.Client, changed, look map[string]bool) error {
	for ref := range changed {
		b, err := c.ReadAsPlugin(ctx, ref)
		var t *Target
		var r *Repository
		switch {
		case errors.Is(err, catalog.ErrNotFound):
		case err != nil:
			return fmt.Errorf("the catalog can't be read: %w", err)
		default:
			if t, r, err = Read(b); err != nil {
				continue
			}
		}
		delete(m.Targets, ref)
		delete(m.Repositories, ref)
		if t != nil {
			m.Targets[ref] = t
			look[ref] = true
		}
		if r != nil {
			m.Repositories[ref] = r
		}
		if strings.HasPrefix(ref, "repository:") {
			for _, t := range m.Targets {
				if slices.Contains(m.named(t), ref) {
					look[t.Ref] = true
				}
			}
		}
	}
	return nil
}

// named are the refs of t's Repositories: its own and, for an instance,
// those of what it is one of.
func (m *Map) named(t *Target) []string {
	if p := m.Targets[t.Parent]; p != nil {
		return append(slices.Clone(t.Repositories), p.Repositories...)
	}
	return t.Repositories
}

// Images are the Repositories with t's images.
func (m *Map) Images(t *Target) []*Repository {
	var out []*Repository
	for _, ref := range m.named(t) {
		if r := m.Repositories[ref]; r != nil && r.Image != "" && !r.Archived && !slices.Contains(out, r) {
			out = append(out, r)
		}
	}
	return out
}

// Owners are the Targets a file in the Repository ref belongs to: those with
// the deepest folder that holds it. Several can share one, and none may have
// it.
func (m *Map) Owners(ref string) func(file string) []string {
	type part struct{ path, target string }
	var parts []part
	for _, t := range m.Targets {
		for _, f := range t.Folders {
			if f.Repository == ref && !m.LeftOut(t) {
				parts = append(parts, part{f.Path, t.Ref})
			}
		}
	}
	slices.SortFunc(parts, func(a, b part) int {
		return cmp.Or(cmp.Compare(len(b.path), len(a.path)), strings.Compare(a.path, b.path), strings.Compare(a.target, b.target))
	})
	return func(file string) (out []string) {
		at := ""
		for _, p := range parts { // of the folders that hold a file, the longest is the deepest
			if len(out) > 0 && p.path != at {
				break
			}
			if catalogspec.RepositoryPathContains(p.path, file) && !slices.Contains(out, p.target) {
				out, at = append(out, p.target), p.path
			}
		}
		return out
	}
}

// LeftOut says that t is archived, or an instance of what is.
func (m *Map) LeftOut(t *Target) bool {
	p := m.Targets[t.Parent]
	return t.Archived || p != nil && p.Archived
}

// Hints are what events told of and nobody has looked at yet.
type Hints struct {
	mu   sync.Mutex
	what Hinted
}

// Hinted is what Hints has. A nil map is an empty one.
type Hinted struct {
	Entities map[string]bool // to read from the catalog again, and look at
	Runs     map[string]bool // to look at
	Images   map[string]bool // whose contents changed, by their digest
	Missed   bool            // anything may have changed
}

func add(to *map[string]bool, missed *bool, refs map[string]bool) {
	if len(refs) == 0 {
		return
	}
	if *to == nil {
		*to = map[string]bool{}
	}
	maps.Copy(*to, refs)
	if len(*to) > 5000 {
		*to, *missed = nil, true
	}
}

// Add adds w, such as what Take answered and couldn't be done.
func (h *Hints) Add(w Hinted) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.what.Missed = h.what.Missed || w.Missed
	add(&h.what.Entities, &h.what.Missed, w.Entities)
	add(&h.what.Runs, &h.what.Missed, w.Runs)
	add(&h.what.Images, &h.what.Missed, w.Images)
}

// Entity says that the catalog has another version of ref, any when "".
func (h *Hints) Entity(ref string) {
	if ref == "" {
		h.Miss()
		return
	}
	h.Add(Hinted{Entities: set(ref)})
}

// Run says that something else may run of ref, a full ref.
func (h *Hints) Run(ref string) { h.Add(Hinted{Runs: set(ref)}) }

// Image says that more is known of image.
func (h *Hints) Image(image string) { h.Add(Hinted{Images: map[string]bool{image: true}}) }

// Miss says that anything may have changed.
func (h *Hints) Miss() { h.Add(Hinted{Missed: true}) }

func set(ref string) map[string]bool { return map[string]bool{strings.ToLower(ref): true} }

// Take takes all of it.
func (h *Hints) Take() Hinted {
	h.mu.Lock()
	defer h.mu.Unlock()
	w := h.what
	h.what = Hinted{}
	return w
}

// Heard takes an event of Deployments or Registry, or changed, the event of
// the capability that tells what is in an image or entity.
func (h *Hints) Heard(ev events.Received, changed string) {
	switch {
	case ev.Type == ImagePushed:
		// It can be the newest, or the one a version stands for.
		var push struct {
			Repositories []string `json:"repositories"`
		}
		if json.Unmarshal(ev.Data, &push) == nil {
			for _, r := range push.Repositories {
				h.Entity(r)
			}
		}
	case ev.Subject == "":
		h.Miss()
	case ev.Type == changed && strings.Contains(ev.Subject, "@"):
		h.Image(ev.Subject)
	default: // an entity's deployments, or its own contents
		h.Run(ev.Subject)
	}
}
