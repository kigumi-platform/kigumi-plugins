package toolprojects

import (
	"errors"
	"fmt"
	"maps"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/credential"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitytemplate"
)

// The most a config has.
const (
	MaxServers = 20
	MaxRules   = 50
	maxLimits  = 100
)

var serverIDRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// readUse is what a server's credential takes.
var readUse = credential.Use{Sources: []string{credential.Token}}

// Tool is what the texts and checks need of a tool.
type Tool struct {
	Name string // as people know it, such as SonarQube
	Key  string // what names a project, such as "key"
	// Project is what such a name looks like, and Limit one with * for any
	// characters. Invalid tells people of one that doesn't.
	Project, Limit *regexp.Regexp
	Invalid        string
}

// ServerConfig is one server of the tool in a plugin's config. A plugin
// that needs more embeds it.
type ServerConfig struct {
	ID            string            `json:"id"`
	Title         string            `json:"title"`
	URL           string            `json:"url"`
	PublicURL     string            `json:"publicUrl"`
	CAFile        string            `json:"caFile"`
	WebhookSecret string            `json:"webhookSecret"`
	Read          credential.Config `json:"read"`
}

// Check checks c and fills in its title and publicUrl. several says that
// there are others, so that their titles have to differ.
func (c *ServerConfig) Check(tool Tool, several bool) error {
	if !serverIDRE.MatchString(c.ID) {
		return fmt.Errorf("servers: id %q: lowercase letters, digits and -, up to 63", c.ID)
	}
	for _, u := range []struct{ field, v string }{{"url", c.URL}, {"publicUrl", c.PublicURL}} {
		if u.field == "publicUrl" && u.v == "" {
			continue
		}
		p, err := url.Parse(u.v)
		if err != nil || p.Scheme != "http" && p.Scheme != "https" || p.Host == "" || p.User != nil || p.RawQuery != "" || p.Fragment != "" {
			return c.Errorf("%s: an http or https address is required, such as https://%s.example.com", u.field, strings.ToLower(tool.Name))
		}
	}
	if c.Title = strings.TrimSpace(c.Title); c.Title == "" {
		if c.Title = tool.Name; several {
			c.Title += " (" + c.ID + ")"
		}
	}
	if len(c.Title) > 64 {
		return c.Errorf("title is at most 64 characters")
	}
	if err := c.Read.Check("servers."+c.ID+".read", readUse); err != nil {
		return err
	}
	if c.Read.TokenFile() == "" {
		return c.Errorf("read: source token is required")
	}
	for _, f := range []struct{ field, v string }{{"read.token.file", c.Read.TokenFile()}, {"webhookSecret", c.WebhookSecret}} {
		if f.v != "" && (filepath.Base(f.v) != f.v || strings.HasPrefix(f.v, ".")) {
			return c.Errorf("%s: %q: a file name in secretsDir, not a path", f.field, f.v)
		}
	}
	if c.PublicURL == "" {
		c.PublicURL = c.URL
	}
	c.PublicURL = strings.TrimRight(c.PublicURL, "/")
	return nil
}

// Errorf is an error about c, which names it.
func (c *ServerConfig) Errorf(format string, a ...any) error {
	return fmt.Errorf("servers.%s.%s", c.ID, fmt.Sprintf(format, a...))
}

// RuleConfig ties entities to projects, in a plugin's config.
type RuleConfig struct {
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

// Rules are a config's rules, checked.
type Rules struct{ list []rule }

// Kinds are the kinds its rules are for. all stands for a rule for any.
func (r *Rules) Kinds(all []string) []string {
	var out []string
	for i := range r.list {
		ks := r.list[i].match.Kinds
		if len(ks) == 0 {
			ks = all
		}
		for _, k := range ks {
			if !slices.Contains(out, k) {
				out = append(out, k)
			}
		}
	}
	slices.Sort(out)
	return out
}

// ParseRules checks the rules of a config, its key projects. servers are
// the ids of its servers.
func ParseRules(in []RuleConfig, servers []string, tool Tool) (*Rules, error) {
	if len(in) == 0 || len(in) > MaxRules {
		return nil, fmt.Errorf("projects: 1 to %d are required", MaxRules)
	}
	out := &Rules{}
	for i, c := range in {
		r, err := newRule(c, servers, tool)
		if err != nil {
			return nil, fmt.Errorf("projects[%d].%w", i, err)
		}
		out.list = append(out.list, r)
	}
	return out, nil
}

// ParseTemplate reads a template of an entity's fields, of the config's
// field.
func ParseTemplate(field, s string) (*entitytemplate.Template, error) {
	if len(s) > 500 {
		return nil, fmt.Errorf("%s is at most 500 characters", field)
	}
	t, err := entitytemplate.Parse(s)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", field, err)
	}
	return t, nil
}

func newRule(c RuleConfig, servers []string, tool Tool) (rule, error) {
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
	var err error
	if c.Project == "" {
		return r, errors.New("project is required, such as {spec.owner|name}-{name}")
	}
	if r.project, err = ParseTemplate("project", c.Project); err != nil {
		return r, err
	}
	switch {
	case c.Server != "":
		if r.server, err = ParseTemplate("server", c.Server); err != nil {
			return r, err
		}
		if len(r.server.Fields()) == 0 && !slices.Contains(servers, c.Server) {
			return r, fmt.Errorf("server: no server has the id %q", c.Server)
		}
	case len(servers) > 1:
		return r, errors.New("server is required with several servers: an id, or a template such as {spec.owner|name}")
	}
	if len(c.Limits) == 0 || len(c.Limits) > maxLimits {
		return r, fmt.Errorf(`limits: 1 to %d are required: the %ss of the projects these entities may show, such as {spec.owner|name}-*, or "*" for all`, maxLimits, tool.Key)
	}
	for _, p := range c.Limits {
		t, err := ParseTemplate("limits", p)
		if err != nil {
			return r, err
		}
		if len(t.Fields()) == 0 && !tool.Limit.MatchString(p) {
			return r, fmt.Errorf("limits: %q is not a project's %s or pattern", p, tool.Key)
		}
		r.limits = append(r.limits, t)
	}
	return r, nil
}

func text(d string) map[string]any {
	return map[string]any{"type": "string", "minLength": 1, "description": d}
}

func object(d string, required []string, props map[string]any) map[string]any {
	return map[string]any{"type": "object", "additionalProperties": false, "description": d, "required": required, "properties": props}
}

// Schema is the schema of the config's secretsDir, servers and projects.
// server and rule are what the plugin adds to one of each, and token says
// which token is needed.
func Schema(tool Tool, token string, server, rule map[string]any) map[string]any {
	servers := map[string]any{
		"id":            map[string]any{"type": "string", "pattern": serverIDRE.String(), "description": "Its id, which projects[].server names, and the address of its webhook"},
		"title":         map[string]any{"type": "string", "minLength": 1, "maxLength": 64, "description": "What people call it; unset, " + tool.Name + ", with its id when there are several"},
		"url":           text("Its address, as the plugin reaches it"),
		"publicUrl":     text("The address people open it at, for links, when it is not url"),
		"caFile":        text("A PEM file of the certificate authorities to trust besides the system's"),
		"webhookSecret": text("The file in secretsDir with the secret of its webhook; a second line holds the one before while it is rotated. Without it, no webhook is taken"),
		"read": credential.Schema("How its projects are read", readUse, map[string]string{
			credential.None:  "not enough: a token is required",
			credential.Token: token,
		}),
	}
	maps.Copy(servers, server)
	rules := map[string]any{
		"match":   entitymatch.Schema("The entities it is for, such as {kinds: [component]}"),
		"project": text("The project's " + tool.Key + ", a template of the entity's fields such as {spec.owner|name}-{name}"),
		"server":  text("The id of the server it is on, or a template; required with several servers"),
		"limits": map[string]any{"type": "array", "minItems": 1, "maxItems": maxLimits, "items": map[string]any{"type": "string", "minLength": 1},
			"description": "The " + tool.Key + "s the project may have, templates and patterns: {spec.owner|name}-*, or * for all. They hold for the annotation too, so a team shows no other team's"},
	}
	maps.Copy(rules, rule)
	return map[string]any{
		"secretsDir": text("The directory with the servers' tokens and webhook secrets, one file each, such as a mounted Kubernetes Secret; read on every use, so one rotated in place takes at once"),
		"servers": map[string]any{"type": "array", "minItems": 1, "maxItems": MaxServers, "description": "The servers of " + tool.Name + " to read",
			"items": object("One server", []string{"id", "url", "read"}, servers)},
		"projects": map[string]any{"type": "array", "minItems": 1, "maxItems": MaxRules, "description": "Which project belongs to which entity: the first rule whose match selects an entity is its rule",
			"items": object("One rule", []string{"match", "project", "limits"}, rules)},
	}
}
