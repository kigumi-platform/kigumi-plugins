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

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/credential"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitytemplate"
)

const (
	maxServers = 20
	maxRules   = 50
	maxLimits  = 100
)

var (
	serverIDRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	// projectRE is a project's key, and limitRE one with * for any
	// characters.
	projectRE = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,400}$`)
	limitRE   = regexp.MustCompile(`^[A-Za-z0-9_.:*-]{1,400}$`)
	orgRE     = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9-]{0,254}$`)
)

// readUse is what a SonarQube's credential takes.
var readUse = credential.Use{Sources: []string{credential.Token}}

type serverConfig struct {
	ID            string            `json:"id"`
	Title         string            `json:"title"`
	URL           string            `json:"url"`
	PublicURL     string            `json:"publicUrl"`
	Organization  string            `json:"organization"`
	CAFile        string            `json:"caFile"`
	WebhookSecret string            `json:"webhookSecret"`
	Read          credential.Config `json:"read"`
}

type ruleConfig struct {
	Match   *entitymatch.Match `json:"match"`
	Project string             `json:"project"`
	Server  string             `json:"server"`
	Limits  []string           `json:"limits"`
}

// rule ties the entities match selects to projects.
type rule struct {
	match   entitymatch.Match
	project *entitytemplate.Template
	server  *entitytemplate.Template // nil for the only one
	limits  []*entitytemplate.Template
}

// part is a half of the plugin that can be turned off.
type part struct {
	Enabled *bool `json:"enabled"`
}

func (p part) on() bool { return p.Enabled == nil || *p.Enabled }

// settings is what the current config makes.
type settings struct {
	servers    map[string]*sonarServer
	order      []string // their ids, as configured
	rules      []rule
	secretsDir string
	quality    bool
	findings   bool

	stop    context.CancelFunc // ends the servers' loops
	stopped sync.WaitGroup
}

func parseConfig(raw []byte) (*settings, error) {
	var in struct {
		SecretsDir string         `json:"secretsDir"`
		Servers    []serverConfig `json:"servers"`
		Projects   []ruleConfig   `json:"projects"`
		Quality    part           `json:"quality"`
		Findings   part           `json:"findings"`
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
	case len(in.Projects) == 0 || len(in.Projects) > maxRules:
		return nil, fmt.Errorf("projects: 1 to %d are required", maxRules)
	case !in.Quality.on() && !in.Findings.on():
		return nil, errors.New("quality and findings are both off, so there is nothing to do; turn one on")
	}
	st := &settings{servers: map[string]*sonarServer{}, secretsDir: in.SecretsDir, quality: in.Quality.on(), findings: in.Findings.on()}
	for _, c := range in.Servers {
		srv, err := newSonarServer(c, in.SecretsDir, len(in.Servers) > 1)
		if err != nil {
			return nil, err
		}
		if st.servers[srv.id] != nil {
			return nil, fmt.Errorf("servers: %s twice", srv.id)
		}
		srv.withIssues = st.findings
		st.servers[srv.id] = srv
		st.order = append(st.order, srv.id)
	}
	for i, c := range in.Projects {
		r, err := newRule(c, st)
		if err != nil {
			return nil, fmt.Errorf("projects[%d].%w", i, err)
		}
		st.rules = append(st.rules, r)
	}
	return st, nil
}

func newSonarServer(c serverConfig, secretsDir string, several bool) (*sonarServer, error) {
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
			return nil, bad("%s: an http or https address is required, such as https://sonarqube.example.com", u.field)
		}
		if h := strings.ToLower(p.Hostname()); u.field == "url" && c.Organization == "" && slices.Contains([]string{"sonarcloud.io", "sonarqube.us", "sonarqube.au"}, h) {
			return nil, bad("organization is required for SonarQube Cloud: its projects are everybody's")
		}
	}
	if c.Organization != "" && !orgRE.MatchString(c.Organization) {
		return nil, bad("organization %q is not an organization's key", c.Organization)
	}
	if c.Title = strings.TrimSpace(c.Title); c.Title == "" {
		if c.Title = "SonarQube"; several {
			c.Title += " (" + c.ID + ")"
		}
	}
	if len(c.Title) > 64 {
		return nil, bad("title is at most 64 characters")
	}
	if err := c.Read.Check("servers."+c.ID+".read", readUse); err != nil {
		return nil, err
	}
	if c.Read.TokenFile() == "" {
		return nil, bad("read: source token is required")
	}
	for _, f := range []struct{ field, v string }{{"read.token.file", c.Read.TokenFile()}, {"webhookSecret", c.WebhookSecret}} {
		if f.v != "" && (filepath.Base(f.v) != f.v || strings.HasPrefix(f.v, ".")) {
			return nil, bad("%s: %q: a file name in secretsDir, not a path", f.field, f.v)
		}
	}
	cl, err := newClient(c.URL, filepath.Join(secretsDir, c.Read.TokenFile()), c.Organization, c.CAFile)
	if err != nil {
		return nil, fmt.Errorf("servers.%s.%w", c.ID, err)
	}
	public := strings.TrimRight(c.PublicURL, "/")
	if public == "" {
		public = cl.base
	}
	return &sonarServer{id: c.ID, title: c.Title, public: public, client: cl, secret: c.WebhookSecret,
		projects: map[string]*held{}}, nil
}

func newRule(c ruleConfig, st *settings) (rule, error) {
	r := rule{}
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
	if c.Project == "" {
		return r, errors.New("project is required, such as {spec.owner|name}-{name}")
	}
	if r.project, err = tmpl("project", c.Project); err != nil {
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
		return r, errors.New("server is required with several servers: an id, or a template such as {spec.owner|name}")
	}
	if len(c.Limits) == 0 || len(c.Limits) > maxLimits {
		return r, fmt.Errorf(`limits: 1 to %d are required: the keys of the projects these entities may show, such as {spec.owner|name}-*, or "*" for all`, maxLimits)
	}
	for _, p := range c.Limits {
		t, err := tmpl("limits", p)
		if err != nil {
			return r, err
		}
		if len(t.Fields()) == 0 && !limitRE.MatchString(p) {
			return r, fmt.Errorf("limits: %q is not a project's key or pattern", p)
		}
		r.limits = append(r.limits, t)
	}
	return r, nil
}

// configSchema is the config's schema in the manifest.
func configSchema() map[string]any {
	str := func(d string) map[string]any {
		return map[string]any{"type": "string", "minLength": 1, "description": d}
	}
	object := func(d string, required []string, props map[string]any) map[string]any {
		out := map[string]any{"type": "object", "additionalProperties": false, "description": d, "properties": props}
		if required != nil {
			out["required"] = required
		}
		return out
	}
	toggle := func(d string) map[string]any {
		return object(d, nil, map[string]any{"enabled": map[string]any{"type": "boolean", "default": true, "description": d}})
	}
	return map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"required":             []string{"secretsDir", "servers", "projects"},
		"properties": map[string]any{
			"secretsDir": str("The directory with the servers' tokens and webhook secrets, one file each, such as a mounted Kubernetes Secret; read on every use, so one rotated in place takes at once"),
			"servers": map[string]any{"type": "array", "minItems": 1, "maxItems": maxServers, "description": "The SonarQubes to read",
				"items": object("One SonarQube, or an organization of SonarQube Cloud", []string{"id", "url", "read"}, map[string]any{
					"id":            map[string]any{"type": "string", "pattern": serverIDRE.String(), "description": "Its id, which projects[].server names, and the address of its webhook"},
					"title":         map[string]any{"type": "string", "minLength": 1, "maxLength": 64, "description": "What people call it; unset, SonarQube, with its id when there are several"},
					"url":           str("Its address, as the plugin reaches it"),
					"publicUrl":     str("The address people open it at, for links, when it is not url"),
					"organization":  str("The key of the organization in SonarQube Cloud, required there. Projects of others are never shown"),
					"caFile":        str("A PEM file of the certificate authorities to trust besides the system's"),
					"webhookSecret": str("The file in secretsDir with the secret of its webhook; a second line holds the one before while it is rotated. Without it, no webhook is taken"),
					"read": credential.Schema("How its projects are read", readUse, map[string]string{
						credential.None:  "not enough: a token is required",
						credential.Token: "the token of a user that can only browse the projects",
					}),
				})},
			"projects": map[string]any{"type": "array", "minItems": 1, "maxItems": maxRules, "description": "Which project has the code of which entity: the first rule whose match selects an entity is its rule",
				"items": object("One rule", []string{"match", "project", "limits"}, map[string]any{
					"match":   entitymatch.Schema("The entities it is for, such as {kinds: [component]}"),
					"project": str("The project's key, a template of the entity's fields such as {spec.owner|name}-{name}"),
					"server":  str("The id of the server it is on, or a template; required with several servers"),
					"limits": map[string]any{"type": "array", "minItems": 1, "maxItems": maxLimits, "items": map[string]any{"type": "string", "minLength": 1},
						"description": "The keys the project may have, templates and patterns: {spec.owner|name}-*, or * for all. They hold for the annotation too, so a team shows no other team's"},
				})},
			"quality":  toggle("The SonarQube tab and card, and the facts for scorecards"),
			"findings": toggle("Security problems, for the security plugin"),
		},
	}
}
