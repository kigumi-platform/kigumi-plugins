package main

import (
	"net/url"
	"strings"

	"gopkg.in/yaml.v3"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

// Entity is a catalog entity in the Backstage shape.
type Entity struct {
	APIVersion string         `json:"apiVersion" yaml:"apiVersion"`
	Kind       string         `json:"kind" yaml:"kind"`
	Metadata   Metadata       `json:"metadata" yaml:"metadata"`
	Spec       map[string]any `json:"spec" yaml:"spec"`
	Relations  []Relation     `json:"relations" yaml:"relations"`
	// History is when, and by whom, the source says the definition was
	// created and last changed; nil when it does not say.
	History *History `json:"history,omitempty" yaml:"-"`
	// Defaults are the fields entity-defaults.v1 providers filled in, which
	// its file left out (see defaults.go); authored is the entity as its
	// source has it, nil when nothing was filled in.
	Defaults []Fill `json:"defaults,omitempty" yaml:"-"`
	authored *Entity

	// Where the entity was defined, where it is edited ("" for nowhere, as
	// its source says) and the references it makes; not part of the API.
	Source  string `json:"-" yaml:"-"`
	Line    int    `json:"-" yaml:"-"`
	EditURL string `json:"-" yaml:"-"`
	// precedence is how much the document counts against another
	// definition of the entity (catalog-source.v1 precedence).
	precedence precedence
	links      []link
	// tier is an Environment's own tier, or that of the Environment it is
	// in; "" when it has none that is one of the contract's.
	tier string
	// ancestors are the refs, in lower case, of every entity e is inside,
	// through containment (see addAncestors), nearest first; depth is how
	// many steps away the farthest is.
	ancestors []string
	depth     int
	// ref, kindRef, search and sel are made when the index is built
	// (prepare): the ref and its kind, the text a search looks in, and the
	// entity as a selector looks at it.
	ref     string
	kindRef string
	search  searchText
	sel     entitymatch.Entity
}

// key is the entity's ref, as Ref answers it.
func (e *Entity) key() string {
	if e.ref != "" {
		return e.ref
	}
	return e.Ref()
}

// prepare makes what searches and selectors read, once the entity's
// relations and tier are known.
func (e *Entity) prepare() {
	e.ref, e.kindRef = e.Ref(), e.KindRef()
	e.search = newSearchText(e)
	e.sel = matchEntity(e)
}

type Metadata struct {
	Name        string            `json:"name" yaml:"name"`
	Namespace   string            `json:"namespace" yaml:"namespace"`
	Title       string            `json:"title,omitempty" yaml:"title,omitempty"`
	Description string            `json:"description,omitempty" yaml:"description,omitempty"`
	Labels      map[string]string `json:"labels" yaml:"labels"`
	Annotations map[string]string `json:"annotations" yaml:"annotations"`
	Tags        []string          `json:"tags" yaml:"tags"`
	// Access is kept verbatim: permission providers read resource-side grants from it.
	Access any    `json:"access,omitempty" yaml:"access,omitempty"`
	Links  []Link `json:"links,omitempty" yaml:"links,omitempty"`
}

// Link is a link from an entity to something outside the catalog, such as
// its repository or a dashboard (metadata.links, as Backstage's).
type Link struct {
	URL   string `json:"url" yaml:"url"`
	Title string `json:"title,omitempty" yaml:"title,omitempty"`
	Icon  string `json:"icon,omitempty" yaml:"icon,omitempty"`
	Type  string `json:"type,omitempty" yaml:"type,omitempty"`
}

// EditHost is where the entity's Edit link goes, as its menu shows it.
func (e *Entity) EditHost() string { return Link{URL: e.EditURL}.Host() }

// Host is where a link goes, as its card shows it.
func (l Link) Host() string {
	if u, err := url.Parse(l.URL); err == nil {
		return u.Host
	}
	return ""
}

// TitleDiffers reports whether the title says more than the name, so that
// pages show both; "Checkout" for checkout does not.
func (m Metadata) TitleDiffers() bool {
	return m.Title != "" && !strings.EqualFold(m.Title, m.Name)
}

type Relation struct {
	Type      string `json:"type" yaml:"type"`
	TargetRef string `json:"targetRef" yaml:"targetRef"`
}

// link is a reference from an entity to another, with the relation type in each direction.
type link struct {
	field, fwd, rev, target string
}

// Ref returns the full entity ref, kindref:namespace/name.
func (e *Entity) Ref() string {
	return e.KindRef() + ":" + e.Metadata.Namespace + "/" + e.Metadata.Name
}

// KindRef returns the entity's kind ref: component, or policy.rbac.kigumi
// for a kind that is not built in.
func (e *Entity) KindRef() string {
	if e.kindRef != "" {
		return e.kindRef
	}
	return catalogspec.KindRefOf(e.APIVersion, e.Kind)
}

// is reports whether the entity is of the built-in kind, such as User.
func (e *Entity) is(kind string) bool { return e.KindRef() == strings.ToLower(kind) }

// parseRef expands a full or short ref to a built-in kind's entity to
// kind:namespace/name, by the entity contract's rules; defKind is the kind
// of a ref that names none.
var parseRef = catalogspec.ParseRef

// decodeEntity turns one YAML document into an entity by the entity
// contract's rules (kigumi/spec/catalog), which kigumi catalog validate
// uses too, so both say the same of a file. It returns the entity (nil when
// it cannot be used) and a message for each problem found.
func decodeEntity(doc *yaml.Node, kinds *catalogspec.KindSet) (*Entity, []string) {
	d, probs := kinds.Decode(doc)
	if d == nil {
		return nil, probs
	}
	e := &Entity{
		APIVersion: d.APIVersion,
		Kind:       d.Kind,
		Metadata: Metadata{
			Name: d.Metadata.Name, Namespace: d.Metadata.Namespace, Title: d.Metadata.Title, Description: d.Metadata.Description,
			Labels: d.Metadata.Labels, Annotations: d.Metadata.Annotations, Tags: d.Metadata.Tags, Access: d.Metadata.Access,
		},
		Spec:      d.Spec,
		Relations: []Relation{},
	}
	for _, l := range d.Metadata.Links {
		e.Metadata.Links = append(e.Metadata.Links, Link(l))
	}
	for _, r := range d.Refs {
		e.links = append(e.links, link{r.Field, r.Relation, r.Inverse, r.Target})
	}
	return e, probs
}

// kindName answers the name of the kind of a kind ref, such as Component
// or Policy, "" for none the catalog loads.
func (x *index) kindName(kref string) string {
	if name, ok := catalogspec.KindOf(kref); ok {
		return name
	}
	for _, k := range x.kinds.Extra() {
		if k.Ref() == kref {
			return k.Name
		}
	}
	return ""
}

// kindRef answers the kind ref of a kind as written, such as Component,
// policy or policy.rbac.kigumi, as the entity contract resolves it.
func (x *index) kindRef(kind string) (string, error) { return x.kinds.ResolveKind(kind) }

// filterKind answers the kind ref of a kind filter as written, "" for none;
// a kind the catalog does not load, or one of several groups, matches
// nothing.
func (x *index) filterKind(kind string) string {
	if kind == "" {
		return ""
	}
	if k, err := x.kindRef(kind); err == nil {
		return k
	}
	return "-" // no kind ref
}

// kindLabel answers how a kind ref reads to people: Component, or
// Policy (rbac.kigumi) for a kind that is not built in.
func (x *index) kindLabel(kref string) string {
	name := x.kindName(kref)
	if name == "" {
		return kref
	}
	if _, group, ok := strings.Cut(kref, "."); ok {
		return name + " (" + group + ")"
	}
	return name
}

// refOf answers the ref of the entity of kind, as written, namespace and
// name, for a lookup; a kind the catalog does not load makes a ref of no
// entity.
func (x *index) refOf(kind, namespace, name string) string {
	if k, err := x.kindRef(kind); err == nil {
		kind = k
	}
	return strings.ToLower(kind + ":" + namespace + "/" + name)
}
