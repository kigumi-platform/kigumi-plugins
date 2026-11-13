package main

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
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

const (
	maxLinks     = 50
	maxLinkTitle = 200
	maxLinkType  = 64
	maxLinkURL   = 2048
)

// linkIcons are the icons a link may name: kigumi's nav icons and "link",
// the default.
var linkIcons = map[string]bool{"link": true, "home": true, "list": true, "shield": true, "users": true,
	"user": true, "settings": true, "box": true, "book": true, "code": true, "database": true,
	"git-branch": true, "rocket": true, "chart": true, "key": true, "lock": true, "search": true,
	"server": true, "cloud": true, "file": true, "layers": true}

// decodeLinks reads metadata.links. A link that cannot be used is left out,
// and a field that cannot be is left empty; each with a problem, while the
// entity loads.
func decodeLinks(v any) ([]Link, []string) {
	if v == nil {
		return nil, nil
	}
	list, ok := v.([]any)
	if !ok {
		return nil, []string{"metadata.links must be a list"}
	}
	var (
		links []Link
		probs []string
	)
	if len(list) > maxLinks {
		probs = append(probs, fmt.Sprintf("metadata.links has %d links; using the first %d", len(list), maxLinks))
		list = list[:maxLinks]
	}
	for i, item := range list {
		at := fmt.Sprintf("metadata.links[%d]", i)
		m, ok := item.(map[string]any)
		if !ok {
			probs = append(probs, at+" must be a mapping")
			continue
		}
		field := func(key string) string {
			switch s := m[key].(type) {
			case nil:
				return ""
			case string:
				return strings.TrimSpace(s)
			default:
				probs = append(probs, fmt.Sprintf("%s.%s must be a string", at, key))
				return ""
			}
		}
		l := Link{URL: field("url"), Title: field("title"), Icon: field("icon"), Type: field("type")}
		if msg := checkLinkURL(l.URL); msg != "" {
			probs = append(probs, at+".url "+msg)
			continue
		}
		if utf8.RuneCountInString(l.Title) > maxLinkTitle {
			probs = append(probs, fmt.Sprintf("%s.title is longer than %d characters", at, maxLinkTitle))
			l.Title = string([]rune(l.Title)[:maxLinkTitle])
		}
		if l.Icon != "" && !linkIcons[l.Icon] {
			probs = append(probs, fmt.Sprintf("%s.icon %q is not a kigumi icon; using link", at, l.Icon))
			l.Icon = ""
		}
		if utf8.RuneCountInString(l.Type) > maxLinkType {
			probs = append(probs, fmt.Sprintf("%s.type is longer than %d characters; left out", at, maxLinkType))
			l.Type = ""
		}
		links = append(links, l)
	}
	return links, probs
}

// checkLinkURL says what is wrong with a link's URL, "" when nothing: it
// must be an absolute http or https URL, so a link cannot run script, and
// hold no credentials, which every reader of the entity would see.
func checkLinkURL(s string) string {
	if s == "" {
		return "is missing"
	}
	if len(s) > maxLinkURL {
		return fmt.Sprintf("is longer than %d characters", maxLinkURL)
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "must be an http or https URL"
	}
	if u.User != nil {
		return "must not hold a user name or password"
	}
	return ""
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

var kinds = map[string]string{}

func init() {
	for _, k := range []string{"Component", "API", "Resource", "System", "Domain", "Group", "User", "Workflow", "Documentation"} {
		kinds[strings.ToLower(k)] = k
	}
}

var (
	nameRE       = regexp.MustCompile(`^[a-z0-9]([a-z0-9._-]{0,62}[a-z0-9])?$`)
	apiVersions  = map[string]bool{"kigumi/v1": true, "backstage.io/v1alpha1": true, "backstage.io/v1beta1": true}
	errBadRefFmt = "want [kind:][namespace/]name"
)

// parseRef expands a full or short entity ref to kind:namespace/name. defKind is
// the kind implied when the ref has none.
func parseRef(s, defKind string) (string, error) {
	orig := s
	s = strings.ToLower(strings.TrimSpace(s))
	kind, ns := defKind, "default"
	if i := strings.Index(s, ":"); i >= 0 {
		kind, s = s[:i], s[i+1:]
	}
	if i := strings.Index(s, "/"); i >= 0 {
		ns, s = s[:i], s[i+1:]
	}
	if _, ok := kinds[kind]; !ok {
		return "", fmt.Errorf("invalid ref %q: unknown kind %q", orig, kind)
	}
	if !nameRE.MatchString(ns) || !nameRE.MatchString(s) {
		return "", fmt.Errorf("invalid ref %q: %s", orig, errBadRefFmt)
	}
	return kind + ":" + ns + "/" + s, nil
}

// refField describes a spec field holding refs.
type refField struct {
	name     string
	onKinds  []string
	defKind  string // implied kind of short refs
	list     bool
	fwd, rev string // relation types: entity to target, target to entity
}

var refFields = []refField{
	{"owner", []string{"Component", "API", "Resource", "System", "Domain", "Workflow", "Documentation"}, "group", false, "ownedBy", "ownerOf"},
	{"system", []string{"Component", "API", "Resource"}, "system", false, "partOf", "hasPart"},
	{"domain", []string{"System"}, "domain", false, "partOf", "hasPart"},
	{"dependsOn", []string{"Component", "Resource"}, "component", true, "dependsOn", "dependencyOf"},
	{"providesApis", []string{"Component"}, "api", true, "providesApi", "apiProvidedBy"},
	{"consumesApis", []string{"Component"}, "api", true, "consumesApi", "apiConsumedBy"},
	{"memberOf", []string{"User"}, "group", true, "memberOf", "hasMember"},
	{"members", []string{"Group"}, "user", true, "hasMember", "memberOf"},
	{"parent", []string{"Group"}, "group", false, "childOf", "parentOf"},
	{"documents", []string{"Documentation"}, "component", true, "documents", "documentedBy"},
}

// decodeEntity turns one YAML document into an entity. It returns the entity
// (nil when it cannot be used) and a message for each problem found.
func decodeEntity(doc *yaml.Node, extra []string) (*Entity, []string) {
	if doc.Kind != yaml.MappingNode {
		return nil, []string{"document is not a mapping"}
	}
	var raw struct {
		APIVersion string `yaml:"apiVersion"`
		Kind       string `yaml:"kind"`
		Metadata   struct {
			Name        string            `yaml:"name"`
			Namespace   string            `yaml:"namespace"`
			Title       string            `yaml:"title"`
			Description string            `yaml:"description"`
			Labels      map[string]string `yaml:"labels"`
			Annotations map[string]string `yaml:"annotations"`
			Tags        []string          `yaml:"tags"`
			Access      any               `yaml:"access"`
			Links       any               `yaml:"links"`
		} `yaml:"metadata"`
		Spec any `yaml:"spec"`
	}
	if err := doc.Decode(&raw); err != nil {
		return nil, []string{"invalid entity: " + strings.TrimPrefix(err.Error(), "yaml: ")}
	}
	var probs []string
	if raw.APIVersion == "" {
		probs = append(probs, "missing apiVersion")
	} else if !apiVersions[raw.APIVersion] {
		probs = append(probs, fmt.Sprintf("unsupported apiVersion %q", raw.APIVersion))
	}
	kind, knownKind := kinds[strings.ToLower(raw.Kind)]
	if !knownKind {
		for _, k := range extra { // loaded as-is: no kind-specific rules
			if strings.EqualFold(k, raw.Kind) {
				kind, knownKind = k, true
			}
		}
	}
	if raw.Kind == "" {
		probs = append(probs, "missing kind")
	} else if !knownKind {
		probs = append(probs, fmt.Sprintf("unknown kind %q", raw.Kind))
	}
	name, ns := raw.Metadata.Name, raw.Metadata.Namespace
	if name == "" {
		probs = append(probs, "missing metadata.name")
	} else {
		if name != strings.ToLower(name) {
			probs = append(probs, fmt.Sprintf("metadata.name %q must be lowercase; using %q", name, strings.ToLower(name)))
			name = strings.ToLower(name)
		}
		if !nameRE.MatchString(name) {
			probs = append(probs, fmt.Sprintf("invalid metadata.name %q: want lowercase letters, digits, '.', '_' or '-', 1-64 characters, starting and ending with a letter or digit", name))
		}
	}
	if ns == "" {
		ns = "default"
	} else {
		if ns != strings.ToLower(ns) {
			probs = append(probs, fmt.Sprintf("metadata.namespace %q must be lowercase; using %q", ns, strings.ToLower(ns)))
			ns = strings.ToLower(ns)
		}
		if !nameRE.MatchString(ns) {
			probs = append(probs, fmt.Sprintf("invalid metadata.namespace %q", ns))
		}
	}
	spec := map[string]any{}
	switch s := sanitize(raw.Spec).(type) {
	case nil:
	case map[string]any:
		spec = s
	default:
		probs = append(probs, "spec must be a mapping")
	}
	// Anything that stops the entity from being identified or stored drops it.
	if raw.APIVersion == "" || !apiVersions[raw.APIVersion] || !knownKind || !nameRE.MatchString(name) || !nameRE.MatchString(ns) || len(probs) > 0 && !isRecoverable(probs) {
		return nil, probs
	}

	e := &Entity{
		APIVersion: raw.APIVersion,
		Kind:       kind,
		Metadata: Metadata{
			Name: name, Namespace: ns, Title: raw.Metadata.Title, Description: raw.Metadata.Description,
			Labels: raw.Metadata.Labels, Annotations: raw.Metadata.Annotations, Tags: raw.Metadata.Tags,
			Access: sanitize(raw.Metadata.Access),
		},
		Spec:      spec,
		Relations: []Relation{},
	}
	if e.Metadata.Labels == nil {
		e.Metadata.Labels = map[string]string{}
	}
	if e.Metadata.Annotations == nil {
		e.Metadata.Annotations = map[string]string{}
	}
	if e.Metadata.Tags == nil {
		e.Metadata.Tags = []string{}
	}
	links, linkProbs := decodeLinks(sanitize(raw.Metadata.Links))
	e.Metadata.Links = links
	probs = append(probs, linkProbs...)
	probs = append(probs, e.expandRefs()...)
	return e, probs
}

// isRecoverable reports whether every problem is one that still lets the entity load.
func isRecoverable(probs []string) bool {
	for _, p := range probs {
		if !strings.Contains(p, "must be lowercase") {
			return false
		}
	}
	return true
}

// expandRefs rewrites ref fields in the spec to full refs and records the links.
func (e *Entity) expandRefs() []string {
	var probs []string
	for _, f := range refFields {
		if !contains(f.onKinds, e.Kind) {
			continue
		}
		v, ok := e.Spec[f.name]
		if !ok || v == nil {
			continue
		}
		var in []any
		if f.list {
			l, ok := v.([]any)
			if !ok {
				probs = append(probs, fmt.Sprintf("spec.%s must be a list of refs", f.name))
				continue
			}
			in = l
		} else {
			if _, ok := v.(string); !ok {
				probs = append(probs, fmt.Sprintf("spec.%s must be a string ref", f.name))
				continue
			}
			in = []any{v}
		}
		out := make([]any, 0, len(in))
		bad := false
		for _, item := range in {
			s, ok := item.(string)
			if !ok {
				probs = append(probs, fmt.Sprintf("spec.%s: ref must be a string", f.name))
				bad = true
				continue
			}
			ref, err := parseRef(s, f.defKind)
			if err != nil {
				probs = append(probs, fmt.Sprintf("spec.%s: %v", f.name, err))
				bad = true
				continue
			}
			out = append(out, ref)
			e.links = append(e.links, link{f.name, f.fwd, f.rev, ref})
		}
		if bad && len(out) == 0 {
			continue // leave the field as written
		}
		if f.list {
			e.Spec[f.name] = out
		} else {
			e.Spec[f.name] = out[0]
		}
	}
	return probs
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// sanitize converts YAML-decoded values into JSON-encodable ones (maps with non-string keys).
func sanitize(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			x[k] = sanitize(val)
		}
		return x
	case map[any]any:
		m := make(map[string]any, len(x))
		for k, val := range x {
			m[fmt.Sprint(k)] = sanitize(val)
		}
		return m
	case []any:
		for i, val := range x {
			x[i] = sanitize(val)
		}
		return x
	}
	return v
}
