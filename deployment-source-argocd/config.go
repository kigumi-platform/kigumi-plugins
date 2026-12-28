package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/credential"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitytemplate"
)

const (
	maxServers  = 20
	maxRules    = 50
	maxProjects = 100
)

var (
	serverIDRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	// projectRE is a project's name with * for any characters.
	projectRE = regexp.MustCompile(`^[a-z0-9*]([a-z0-9*.-]{0,251}[a-z0-9*])?$`)
)

// readUse is what an Argo CD's credential takes.
var readUse = credential.Use{Sources: []string{credential.Token}}

type serverConfig struct {
	ID        string            `json:"id"`
	Title     string            `json:"title"`
	URL       string            `json:"url"`
	PublicURL string            `json:"publicUrl"`
	CAFile    string            `json:"caFile"`
	Projects  []string          `json:"projects"`
	Read      credential.Config `json:"read"`
}

type ruleConfig struct {
	Match    *entitymatch.Match `json:"match"`
	App      string             `json:"app"`
	Server   string             `json:"server"`
	Projects []string           `json:"projects"`
	Version  string             `json:"version"`
	Image    string             `json:"image"`
}

// rule ties the entities match selects to Applications.
type rule struct {
	match    entitymatch.Match
	app      *entitytemplate.Template // [namespace/]name
	server   *entitytemplate.Template // nil for the only one
	projects []*entitytemplate.Template
	version  string
	image    *entitytemplate.Template // nil to find it
}

// settings is what the current config makes.
type settings struct {
	servers map[string]*argoServer
	order   []string // their ids, as configured
	rules   []rule

	stop    context.CancelFunc // ends the servers' loops
	stopped sync.WaitGroup
}

func parseConfig(raw []byte) (*settings, error) {
	var in struct {
		SecretsDir string         `json:"secretsDir"`
		Servers    []serverConfig `json:"servers"`
		Apps       []ruleConfig   `json:"apps"`
	}
	if t := bytes.TrimSpace(raw); len(t) == 0 || t[0] != '{' {
		return nil, errors.New("a JSON object is required")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return nil, err
	}
	if dec.More() {
		return nil, errors.New("trailing data")
	}
	switch {
	case in.SecretsDir == "":
		return nil, errors.New("secretsDir is required")
	case len(in.Servers) == 0 || len(in.Servers) > maxServers:
		return nil, fmt.Errorf("servers: 1 to %d are required", maxServers)
	case len(in.Apps) == 0 || len(in.Apps) > maxRules:
		return nil, fmt.Errorf("apps: 1 to %d are required", maxRules)
	}
	st := &settings{servers: map[string]*argoServer{}}
	for _, c := range in.Servers {
		srv, err := newArgoServer(c, in.SecretsDir, len(in.Servers) > 1)
		if err != nil {
			return nil, err
		}
		if st.servers[srv.id] != nil {
			return nil, fmt.Errorf("servers: %s twice", srv.id)
		}
		st.servers[srv.id] = srv
		st.order = append(st.order, srv.id)
	}
	for i, c := range in.Apps {
		r, err := newRule(c, st)
		if err != nil {
			return nil, fmt.Errorf("apps[%d].%w", i, err)
		}
		st.rules = append(st.rules, r)
	}
	return st, nil
}

func newArgoServer(c serverConfig, secretsDir string, several bool) (*argoServer, error) {
	if !serverIDRE.MatchString(c.ID) {
		return nil, fmt.Errorf("servers: id %q: lowercase letters, digits and -, up to 63", c.ID)
	}
	bad := func(format string, a ...any) error {
		return fmt.Errorf("servers.%s.%s", c.ID, fmt.Sprintf(format, a...))
	}
	for _, u := range []struct{ field, v string }{{"url", c.URL}, {"publicUrl", c.PublicURL}} {
		if u.field == "publicUrl" && u.v == "" {
			continue
		}
		p, err := url.Parse(u.v)
		if err != nil || p.Scheme != "http" && p.Scheme != "https" || p.Host == "" || p.User != nil || p.RawQuery != "" || p.Fragment != "" {
			return nil, bad("%s: an http or https address is required, such as https://argocd.example.com", u.field)
		}
	}
	if c.Title = strings.TrimSpace(c.Title); c.Title == "" {
		if c.Title = "Argo CD"; several {
			c.Title += " (" + c.ID + ")"
		}
	}
	if len(c.Title) > 64 {
		return nil, bad("title is at most 64 characters")
	}
	if len(c.Projects) > maxProjects {
		return nil, bad("projects: up to %d", maxProjects)
	}
	for _, p := range c.Projects {
		if !projectRE.MatchString(p) || strings.Contains(p, "*") {
			return nil, bad("projects: %q is not a project's name", p)
		}
	}
	if err := c.Read.Check("servers."+c.ID+".read", readUse); err != nil {
		return nil, err
	}
	f := c.Read.TokenFile()
	switch {
	case f == "":
		return nil, bad("read: source token is required: Argo CD answers nobody without one")
	case filepath.Base(f) != f || strings.HasPrefix(f, "."):
		return nil, bad("read.token.file: %q: a file name in secretsDir, not a path", f)
	}
	cl, err := newClient(c.URL, filepath.Join(secretsDir, f), c.CAFile, c.Projects)
	if err != nil {
		return nil, fmt.Errorf("servers.%s.%w", c.ID, err)
	}
	public := strings.TrimRight(c.PublicURL, "/")
	if public == "" {
		public = cl.base
	}
	return &argoServer{id: c.ID, title: c.Title, public: public, client: cl,
		apps: map[string]map[string]held{}, gone: map[key]time.Time{}}, nil
}

func newRule(c ruleConfig, st *settings) (rule, error) {
	r := rule{version: c.Version}
	if c.Match == nil {
		return r, errors.New("match is required")
	}
	if err := c.Match.Check(); err != nil {
		return r, fmt.Errorf("match.%w", err)
	}
	if err := c.Match.CheckKindRefs(); err != nil {
		return r, fmt.Errorf("match.%w", err)
	}
	if c.Match.UsesIdentity() {
		return r, errors.New("match: me and my-groups can't be used here, as no person is asking")
	}
	r.match = *c.Match
	tmpl := func(field, s string) (*entitytemplate.Template, error) {
		if len(s) > 500 {
			return nil, fmt.Errorf("%s is at most 500 characters", field)
		}
		t, err := entitytemplate.Parse(s)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", field, err)
		}
		return t, nil
	}
	var err error
	if c.App == "" {
		return r, errors.New("app is required, such as {name}")
	}
	if r.app, err = tmpl("app", c.App); err != nil {
		return r, err
	}
	switch {
	case c.Server != "":
		if r.server, err = tmpl("server", c.Server); err != nil {
			return r, err
		}
		if len(r.server.Fields()) == 0 && st.servers[c.Server] == nil {
			return r, fmt.Errorf("server: no server has the id %q", c.Server)
		}
	case len(st.servers) > 1:
		return r, errors.New("server is required with several servers: an id, or a template such as {spec.environment|name}")
	}
	if len(c.Projects) == 0 || len(c.Projects) > maxProjects {
		return r, fmt.Errorf(`projects: 1 to %d are required: the Argo CD projects these entities may show, such as {spec.owner|name}, or "*" for all`, maxProjects)
	}
	for _, p := range c.Projects {
		t, err := tmpl("projects", p)
		if err != nil {
			return r, err
		}
		if len(t.Fields()) == 0 && !projectRE.MatchString(p) {
			return r, fmt.Errorf("projects: %q is not a project's name or pattern", p)
		}
		r.projects = append(r.projects, t)
	}
	if r.version == "" {
		r.version = versionImage
	}
	if !slices.Contains(versionKinds, r.version) {
		return r, fmt.Errorf("version %q, one of %s", r.version, strings.Join(versionKinds, ", "))
	}
	if c.Image != "" {
		if r.version != versionImage {
			return r, errors.New("image is for version image")
		}
		if r.image, err = tmpl("image", c.Image); err != nil {
			return r, err
		}
	}
	return r, nil
}

// configSchema is the config's schema in the manifest.
func configSchema() map[string]any {
	str := func(d string) map[string]any {
		return map[string]any{"type": "string", "minLength": 1, "description": d}
	}
	list := func(d string, min int) map[string]any {
		return map[string]any{"type": "array", "minItems": min, "maxItems": maxProjects, "items": map[string]any{"type": "string", "minLength": 1}, "description": d}
	}
	object := func(d string, required []string, props map[string]any) map[string]any {
		return map[string]any{"type": "object", "additionalProperties": false, "description": d, "required": required, "properties": props}
	}
	return map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"required":             []string{"secretsDir", "servers", "apps"},
		"properties": map[string]any{
			"secretsDir": str("The directory with the servers' tokens, one file each, such as a mounted Kubernetes Secret; read on every use, so a token rotated in place takes at once"),
			"servers": map[string]any{"type": "array", "minItems": 1, "maxItems": maxServers, "description": "The Argo CDs to read",
				"items": object("One Argo CD", []string{"id", "url", "read"}, map[string]any{
					"id":        map[string]any{"type": "string", "pattern": serverIDRE.String(), "description": "Its id, which apps[].server names"},
					"title":     map[string]any{"type": "string", "minLength": 1, "maxLength": 64, "description": "What people call it, on the Deployments tab; unset, Argo CD, with its id when there are several"},
					"url":       str("The address of its API server, as the plugin reaches it"),
					"publicUrl": str("The address people open it at, for links, when it is not url"),
					"caFile":    str("A PEM file of the certificate authorities to trust besides the system's, for a certificate of a private CA or Argo CD's own"),
					"projects":  list("Only the Applications of these projects are read; unset, all the token can read", 1),
					"read": credential.Schema("How its Applications are read", readUse, map[string]string{
						credential.None:  "not enough: Argo CD answers nobody without a token",
						credential.Token: "the token of an Argo CD account or project role that may only get applications",
					}),
				})},
			"apps": map[string]any{"type": "array", "minItems": 1, "maxItems": maxRules, "description": "Which Application deploys which entity: the first rule whose match selects an entity is its rule",
				"items": object("One rule", []string{"match", "app", "projects"}, map[string]any{
					"match":    entitymatch.Schema("The entities it is for, such as {kinds: [instance]}"),
					"app":      str("The Application's name, a template of the entity's fields such as {name}; <namespace>/<name> for one outside Argo CD's own namespace that others share its name with"),
					"server":   str("The id of the server it is on, or a template such as {spec.environment|name}; required with several servers"),
					"projects": list("The Argo CD projects the Application may be in, templates and patterns: {spec.owner|name}, team-*, or * for all. It holds for the annotation too, so a team shows no other team's", 1),
					"version":  map[string]any{"type": "string", "enum": versionKinds, "default": versionImage, "description": "What a deployment's version is: the tag of the image that runs, the Helm chart's version or the commit"},
					"image":    str("The image whose tag is the version, a template and pattern without the tag, such as */{spec.instanceOf|name}; unset, the only image, or the one called as the entity or its component"),
				})},
		},
	}
}
