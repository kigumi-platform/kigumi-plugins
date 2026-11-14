package main

import (
	"net/url"
	"strings"

	"gopkg.in/yaml.v3"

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

	// Where the entity was defined, where it is edited ("" for nowhere, as
	// its source says) and the references it makes; not part of the API.
	Source  string `json:"-" yaml:"-"`
	Line    int    `json:"-" yaml:"-"`
	EditURL string `json:"-" yaml:"-"`
	// precedence is how much the document counts against another
	// definition of the entity (catalog-source.v1 precedence).
	precedence precedence
	links      []link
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

// Ref returns the full entity ref, kind:namespace/name.
func (e *Entity) Ref() string {
	return strings.ToLower(e.Kind) + ":" + e.Metadata.Namespace + "/" + e.Metadata.Name
}

// parseRef expands a full or short entity ref to kind:namespace/name, by
// the entity contract's rules; defKind is the kind of a ref that names none.
var parseRef = catalogspec.ParseRef

// decodeEntity turns one YAML document into an entity by the entity
// contract's rules (kigumi/spec/catalog), which kigumi catalog validate
// uses too, so both say the same of a file. It returns the entity (nil when
// it cannot be used) and a message for each problem found.
func decodeEntity(doc *yaml.Node, extra []catalogspec.Kind) (*Entity, []string) {
	d, probs := catalogspec.Decode(doc, extra)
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

// kindName answers the built-in kind a lowercase kind is, "" for none.
func kindName(k string) string {
	name, _ := catalogspec.KindOf(k)
	return name
}
