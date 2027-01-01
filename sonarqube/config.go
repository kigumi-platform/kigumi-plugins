package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/toolprojects"
)

var tool = toolprojects.Tool{Name: "SonarQube", Key: "key",
	Project: regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,400}$`),
	Limit:   regexp.MustCompile(`^[A-Za-z0-9_.:*-]{1,400}$`),
	Invalid: "This is no project key. Copy it from the project's page in SonarQube."}

var orgRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9-]{0,254}$`)

type serverConfig struct {
	toolprojects.ServerConfig
	Organization string `json:"organization"`
}

// part is a half of the plugin that can be turned off.
type part struct {
	Enabled *bool `json:"enabled"`
}

func (p part) on() bool { return p.Enabled == nil || *p.Enabled }

// settings is what the current config makes.
type settings struct {
	servers  map[string]*sonarServer
	config   toolprojects.Config[snapshot]
	quality  bool
	findings bool
}

func parseConfig(raw []byte) (*settings, error) {
	var in struct {
		SecretsDir string                    `json:"secretsDir"`
		Servers    []serverConfig            `json:"servers"`
		Projects   []toolprojects.RuleConfig `json:"projects"`
		Quality    part                      `json:"quality"`
		Findings   part                      `json:"findings"`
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
	case len(in.Servers) == 0 || len(in.Servers) > toolprojects.MaxServers:
		return nil, fmt.Errorf("servers: 1 to %d are required", toolprojects.MaxServers)
	case !in.Quality.on() && !in.Findings.on():
		return nil, errors.New("quality and findings are both off, so there is nothing to do; turn one on")
	}
	st := &settings{servers: map[string]*sonarServer{}, quality: in.Quality.on(), findings: in.Findings.on()}
	st.config.SecretsDir = in.SecretsDir
	var ids []string
	for _, c := range in.Servers {
		srv, err := newSonarServer(c, in.SecretsDir, len(in.Servers) > 1)
		if err != nil {
			return nil, err
		}
		if st.servers[c.ID] != nil {
			return nil, fmt.Errorf("servers: %s twice", c.ID)
		}
		srv.withIssues = st.findings
		st.servers[c.ID] = srv
		ids = append(ids, c.ID)
		st.config.Servers = append(st.config.Servers, toolprojects.Server{ID: c.ID, Title: srv.title, Secret: c.WebhookSecret})
	}
	var err error
	st.config.Rules, err = toolprojects.ParseRules(in.Projects, ids, tool)
	return st, err
}

func newSonarServer(c serverConfig, secretsDir string, several bool) (*sonarServer, error) {
	if err := c.Check(tool, several); err != nil {
		return nil, err
	}
	u, _ := url.Parse(c.URL)
	if c.Organization == "" && slices.Contains([]string{"sonarcloud.io", "sonarqube.us", "sonarqube.au"}, strings.ToLower(u.Hostname())) {
		return nil, c.Errorf("organization is required for SonarQube Cloud: its projects are everybody's")
	}
	if c.Organization != "" && !orgRE.MatchString(c.Organization) {
		return nil, c.Errorf("organization %q is not an organization's key", c.Organization)
	}
	api, err := c.Client(secretsDir)
	if err != nil {
		return nil, fmt.Errorf("servers.%s.%w", c.ID, err)
	}
	return &sonarServer{title: c.Title, public: c.PublicURL, client: &client{api: api, org: c.Organization}}, nil
}

// configSchema is the config's schema in the manifest.
func configSchema() map[string]any {
	toggle := func(d string) map[string]any {
		return map[string]any{"type": "object", "additionalProperties": false, "description": d,
			"properties": map[string]any{"enabled": map[string]any{"type": "boolean", "default": true, "description": d}}}
	}
	props := toolprojects.Schema(tool, "the token of a user that can only browse the projects", map[string]any{
		"organization": map[string]any{"type": "string", "minLength": 1, "description": "The key of the organization in SonarQube Cloud, required there. Projects of others are never shown"},
	}, nil)
	maps.Copy(props, map[string]any{
		"quality":  toggle("The SonarQube tab and card, and the facts for scorecards"),
		"findings": toggle("Security problems, for the security plugin"),
	})
	return map[string]any{"type": "object", "additionalProperties": false, "required": []string{"secretsDir", "servers", "projects"}, "properties": props}
}
