package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitytemplate"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/toolprojects"
)

// A project's name can have spaces and slashes, such as an image's has.
var tool = toolprojects.Tool{Name: "Dependency-Track", Key: "name",
	Project: regexp.MustCompile(`^[^\s*\x00-\x1f\x7f]([^*\x00-\x1f\x7f]{0,253}[^\s*\x00-\x1f\x7f])?$`),
	Limit:   regexp.MustCompile(`^[^\x00-\x1f\x7f]{1,255}$`),
	Invalid: "This is no project name. Copy it from the project's page in Dependency-Track."}

type ruleConfig struct {
	toolprojects.RuleConfig
	Version string `json:"version"`
}

// part is a half of the plugin that can be turned off.
type part struct {
	Enabled *bool `json:"enabled"`
}

func (p part) on() bool { return p.Enabled == nil || *p.Enabled }

// settings is what the current config makes.
type settings struct {
	servers map[string]*trackServer
	// versions are the rules' own, nil for the one that runs.
	versions []*entitytemplate.Template
	config   toolprojects.Config[snapshot]
	policies bool
	findings bool
}

func parseConfig(raw []byte) (*settings, error) {
	var in struct {
		SecretsDir string                      `json:"secretsDir"`
		Servers    []toolprojects.ServerConfig `json:"servers"`
		Projects   []ruleConfig                `json:"projects"`
		Policies   part                        `json:"policies"`
		Findings   part                        `json:"findings"`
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
	case !in.Policies.on() && !in.Findings.on():
		return nil, errors.New("policies and findings are both off, so there is nothing to do; turn one on")
	}
	st := &settings{servers: map[string]*trackServer{}, policies: in.Policies.on(), findings: in.Findings.on()}
	st.config.SecretsDir = in.SecretsDir
	var ids []string
	for _, c := range in.Servers {
		if err := c.Check(tool, len(in.Servers) > 1); err != nil {
			return nil, err
		}
		if st.servers[c.ID] != nil {
			return nil, fmt.Errorf("servers: %s twice", c.ID)
		}
		api, err := c.Client(in.SecretsDir)
		if err != nil {
			return nil, fmt.Errorf("servers.%s.%w", c.ID, err)
		}
		st.servers[c.ID] = &trackServer{api: api, public: c.PublicURL, policies: st.policies, findings: st.findings}
		ids = append(ids, c.ID)
		st.config.Servers = append(st.config.Servers, toolprojects.Server{ID: c.ID, Title: c.Title, Secret: c.WebhookSecret})
	}
	var rules []toolprojects.RuleConfig
	for i, r := range in.Projects {
		rules = append(rules, r.RuleConfig)
		var t *entitytemplate.Template
		if r.Version != "" {
			var err error
			if t, err = toolprojects.ParseTemplate("version", r.Version); err != nil {
				return nil, fmt.Errorf("projects[%d].%w", i, err)
			}
		}
		st.versions = append(st.versions, t)
	}
	var err error
	st.config.Rules, err = toolprojects.ParseRules(rules, ids, tool)
	return st, err
}

// configSchema is the config's schema in the manifest.
func configSchema() map[string]any {
	toggle := func(d string) map[string]any {
		return map[string]any{"type": "object", "additionalProperties": false, "description": d,
			"properties": map[string]any{"enabled": map[string]any{"type": "boolean", "default": true, "description": d}}}
	}
	props := toolprojects.Schema(tool, "the API key of a team that can only view the portfolio, vulnerabilities and policy violations", nil, map[string]any{
		"version": map[string]any{"type": "string", "minLength": 1, "description": "The project's version to show whatever runs, or a template, such as main when CI always uploads to that one. Unset, the version that is deployed"},
	})
	maps.Copy(props, map[string]any{
		"policies": toggle("The Dependency-Track tab and card with policy violations, and the facts for scorecards"),
		"findings": toggle("Vulnerabilities, for the security plugin"),
	})
	return map[string]any{"type": "object", "additionalProperties": false, "required": []string{"secretsDir", "servers", "projects"}, "properties": props}
}
