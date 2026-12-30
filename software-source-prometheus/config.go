package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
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
	maxServers  = 20
	maxRules    = 50
	maxSoftware = 50 // the company's own queries
	maxLabels   = 20 // of one rule, and as many limits
	maxPatterns = 100
	maxQuery    = 2000
)

var (
	serverIDRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	softwareRE = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,62}$`)
	labelRE    = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]{0,127}$`)
	// tenantRE is what Mimir takes as a tenant's id; | asks several.
	tenantRE = regexp.MustCompile(`^[a-zA-Z0-9!._*'()|-]{1,500}$`)
)

// readUse is what a Prometheus' credential takes.
var readUse = credential.Use{Sources: []string{credential.Token}, Username: true}

type serverConfig struct {
	ID     string            `json:"id"`
	Title  string            `json:"title"`
	URL    string            `json:"url"`
	CAFile string            `json:"caFile"`
	Tenant string            `json:"tenant"`
	Read   credential.Config `json:"read"`
}

type softwareConfig struct {
	Name         string `json:"name"`
	Query        string `json:"query"`
	VersionLabel string `json:"versionLabel"`
}

type ruleConfig struct {
	Match    *entitymatch.Match  `json:"match"`
	Software []string            `json:"software"`
	Server   string              `json:"server"`
	Labels   map[string]string   `json:"labels"`
	Limits   map[string][]string `json:"limits"`
}

// rule ties the entities match selects to series.
type rule struct {
	match    entitymatch.Match
	software []string
	queries  []*query
	server   *entitytemplate.Template // nil for the only one
	labels   map[string]*entitytemplate.Template
	limits   map[string][]*entitytemplate.Template
}

// settings is what the current config makes.
type settings struct {
	servers map[string]*promServer
	order   []string // their ids, as configured
	rules   []rule

	stop    context.CancelFunc // ends the servers' loops
	stopped sync.WaitGroup
}

func parseConfig(raw []byte) (*settings, error) {
	var in struct {
		SecretsDir string           `json:"secretsDir"`
		Servers    []serverConfig   `json:"servers"`
		Software   []softwareConfig `json:"software"`
		Entities   []ruleConfig     `json:"entities"`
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
	case len(in.Servers) == 0 || len(in.Servers) > maxServers:
		return nil, fmt.Errorf("servers: 1 to %d are required", maxServers)
	case len(in.Entities) == 0 || len(in.Entities) > maxRules:
		return nil, fmt.Errorf("entities: 1 to %d are required", maxRules)
	case len(in.Software) > maxSoftware:
		return nil, fmt.Errorf("software: up to %d", maxSoftware)
	}
	st := &settings{servers: map[string]*promServer{}}
	for _, c := range in.Servers {
		srv, err := newPromServer(c, in.SecretsDir, len(in.Servers) > 1)
		if err != nil {
			return nil, err
		}
		if st.servers[srv.id] != nil {
			return nil, fmt.Errorf("servers: %s twice", srv.id)
		}
		st.servers[srv.id] = srv
		st.order = append(st.order, srv.id)
	}
	queries := map[string][]*query{}
	for _, q := range readyMade {
		queries[q.software] = append(queries[q.software], q)
	}
	for i, c := range in.Software {
		c.Query = strings.TrimSpace(c.Query)
		switch {
		case !softwareRE.MatchString(c.Name):
			return nil, fmt.Errorf("software[%d].name %q: the software's short name, such as rabbitmq", i, c.Name)
		case c.Query == "" || len(c.Query) > maxQuery:
			return nil, fmt.Errorf("software[%d].query: 1 to %d characters are required, such as rabbitmq_build_info", i, maxQuery)
		case !labelRE.MatchString(c.VersionLabel):
			return nil, fmt.Errorf("software[%d].versionLabel %q: the label with the version, such as rabbitmq_version", i, c.VersionLabel)
		}
		queries[c.Name] = append(queries[c.Name], &query{software: c.Name, expr: c.Query, label: c.VersionLabel})
	}
	for i, c := range in.Entities {
		r, err := newRule(c, st, queries)
		if err != nil {
			return nil, fmt.Errorf("entities[%d].%w", i, err)
		}
		st.rules = append(st.rules, r)
		// A server is asked only what some entity can show.
		for id, srv := range st.servers {
			if r.server != nil && len(r.server.Fields()) == 0 && c.Server != id {
				continue
			}
			for _, q := range r.queries {
				if !slices.Contains(srv.queries, q) {
					srv.queries = append(srv.queries, q)
				}
			}
		}
	}
	return st, nil
}

func newPromServer(c serverConfig, secretsDir string, several bool) (*promServer, error) {
	if !serverIDRE.MatchString(c.ID) {
		return nil, fmt.Errorf("servers: id %q: lowercase letters, digits and -, up to 63", c.ID)
	}
	bad := func(format string, a ...any) error {
		return fmt.Errorf("servers.%s.%s", c.ID, fmt.Sprintf(format, a...))
	}
	u, err := url.Parse(c.URL)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, bad("url: an http or https address is required, such as https://prometheus.example.com")
	}
	if c.Title = strings.TrimSpace(c.Title); c.Title == "" {
		if c.Title = "Prometheus"; several {
			c.Title += " (" + c.ID + ")"
		}
	}
	if len(c.Title) > 64 {
		return nil, bad("title is at most 64 characters")
	}
	if c.Tenant != "" && !tenantRE.MatchString(c.Tenant) {
		return nil, bad("tenant %q is not a tenant's id", c.Tenant)
	}
	if err := c.Read.Check("servers."+c.ID+".read", readUse); err != nil {
		return nil, err
	}
	cl := &client{base: strings.TrimRight(c.URL, "/"), tenant: c.Tenant}
	if f := c.Read.TokenFile(); f != "" {
		if secretsDir == "" {
			return nil, errors.New("secretsDir is required, for the servers' tokens")
		}
		cl.token, cl.username = filepath.Join(secretsDir, f), c.Read.Token.Username
	}
	if err := cl.trust(c.CAFile); err != nil {
		return nil, fmt.Errorf("servers.%s.%w", c.ID, err)
	}
	return &promServer{id: c.ID, title: c.Title, client: cl, results: map[*query]*result{}}, nil
}

func newRule(c ruleConfig, st *settings, queries map[string][]*query) (rule, error) {
	r := rule{software: c.Software, labels: map[string]*entitytemplate.Template{}, limits: map[string][]*entitytemplate.Template{}}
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
	if len(c.Software) == 0 {
		return r, errors.New("software: at least one is required, such as postgresql")
	}
	for _, name := range c.Software {
		if len(queries[name]) == 0 {
			return r, fmt.Errorf("software: %q has no query; there are %s. Add yours to software", name, strings.Join(slices.Sorted(maps.Keys(queries)), ", "))
		}
		for _, q := range queries[name] {
			if !slices.Contains(r.queries, q) {
				r.queries = append(r.queries, q)
			}
		}
	}
	tmpl := func(field, s string) (*entitytemplate.Template, error) {
		if s == "" || len(s) > 500 {
			return nil, fmt.Errorf("%s: 1 to 500 characters are required", field)
		}
		t, err := entitytemplate.Parse(s)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", field, err)
		}
		return t, nil
	}
	var err error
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
	if len(c.Labels) > maxLabels {
		return r, fmt.Errorf("labels: up to %d", maxLabels)
	}
	if len(c.Limits) == 0 || len(c.Limits) > maxLabels {
		return r, fmt.Errorf(`limits: 1 to %d labels are required, with the values these entities may show, such as namespace: ["{spec.owner|name}"], or ["*"] for all`, maxLabels)
	}
	for name, v := range c.Labels {
		if !labelRE.MatchString(name) {
			return r, fmt.Errorf("labels: %q is not a label's name", name)
		}
		if c.Limits[name] != nil {
			return r, fmt.Errorf("labels.%s: it is in limits too; keep it there", name)
		}
		if r.labels[name], err = tmpl("labels."+name, v); err != nil {
			return r, err
		}
	}
	for name, vs := range c.Limits {
		if !labelRE.MatchString(name) {
			return r, fmt.Errorf("limits: %q is not a label's name", name)
		}
		if len(vs) == 0 || len(vs) > maxPatterns {
			return r, fmt.Errorf("limits.%s: 1 to %d values are required", name, maxPatterns)
		}
		for _, v := range vs {
			t, err := tmpl("limits."+name, v)
			if err != nil {
				return r, err
			}
			r.limits[name] = append(r.limits[name], t)
		}
	}
	return r, nil
}

// configSchema is the config's schema in the manifest.
func configSchema() map[string]any {
	str := func(d string) map[string]any {
		return map[string]any{"type": "string", "minLength": 1, "description": d}
	}
	object := func(d string, required []string, props map[string]any) map[string]any {
		return map[string]any{"type": "object", "additionalProperties": false, "description": d, "required": required, "properties": props}
	}
	names := map[string]any{"pattern": labelRE.String()}
	return map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"required":             []string{"servers", "entities"},
		"properties": map[string]any{
			"secretsDir": str("The directory with the servers' tokens, one file each, such as a mounted Kubernetes Secret; read on every use, so a token rotated in place takes at once"),
			"servers": map[string]any{"type": "array", "minItems": 1, "maxItems": maxServers, "description": "The Prometheus servers to read, or what answers as one, such as Thanos or Mimir",
				"items": object("One Prometheus", []string{"id", "url"}, map[string]any{
					"id":     map[string]any{"type": "string", "pattern": serverIDRE.String(), "description": "Its id, which entities[].server names"},
					"title":  map[string]any{"type": "string", "minLength": 1, "maxLength": 64, "description": "What people call it; unset, Prometheus, with its id when there are several"},
					"url":    str("Its address, with the path before /api/v1 if it has one"),
					"caFile": str("A PEM file of the certificate authorities to trust besides the system's"),
					"tenant": map[string]any{"type": "string", "pattern": tenantRE.String(), "description": "The tenant to read, sent as X-Scope-OrgID, for Mimir or Cortex"},
					"read": credential.Schema("How it is read", readUse, map[string]string{
						credential.None:  "without a credential",
						credential.Token: "a bearer token, or with a username a password",
					}),
				})},
			"software": map[string]any{"type": "array", "maxItems": maxSoftware, "description": "Your own queries, for software without a ready-made one or whose exporter has other metrics",
				"items": object("One query", []string{"name", "query", "versionLabel"}, map[string]any{
					"name":         map[string]any{"type": "string", "pattern": softwareRE.String(), "description": "The software's short name, as on endoflife.date, such as rabbitmq. A name with a query already has this one too"},
					"query":        map[string]any{"type": "string", "minLength": 1, "maxLength": maxQuery, "description": "A PromQL query for every instance there is, such as rabbitmq_build_info. Its series keep the labels that entities[] uses"},
					"versionLabel": map[string]any{"type": "string", "pattern": labelRE.String(), "description": "The label with the version"},
				})},
			"entities": map[string]any{"type": "array", "minItems": 1, "maxItems": maxRules, "description": "Which series are whose: the first rule whose match selects an entity is its rule",
				"items": object("One rule", []string{"match", "software", "limits"}, map[string]any{
					"match":    entitymatch.Schema("The entities it is for, such as {kinds: [instance]}"),
					"software": map[string]any{"type": "array", "minItems": 1, "items": map[string]any{"type": "string", "pattern": softwareRE.String()}, "description": "What they can run: ready-made names, or yours from software"},
					"server":   str("The id of the server with their metrics, or a template such as {spec.environment|name}; required with several servers"),
					"labels": map[string]any{"type": "object", "maxProperties": maxLabels, "propertyNames": names, "additionalProperties": map[string]any{"type": "string", "minLength": 1, "maxLength": 500},
						"description": "The labels their series have, templates of the entity's fields such as {name}; an entity's annotation can replace them"},
					"limits": map[string]any{"type": "object", "minProperties": 1, "maxProperties": maxLabels, "propertyNames": names,
						"additionalProperties": map[string]any{"type": "array", "minItems": 1, "maxItems": maxPatterns, "items": map[string]any{"type": "string", "minLength": 1, "maxLength": 500}},
						"description":          "Labels whose values the entity can't choose, templates and patterns: {spec.owner|name}, team-*, or * for all. They hold for the annotation too, so a team shows no other team's"},
				})},
		},
	}
}
