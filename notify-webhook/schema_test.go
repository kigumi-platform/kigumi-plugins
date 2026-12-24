package main

import (
	"os"
	"regexp"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestURLSchema ties the Webhook schema's url rules, which the catalog
// checks, to checkPlainURL, which this plugin enforces.
func TestURLSchema(t *testing.T) {
	raw, err := os.ReadFile("schemas/outgoingwebhook.yml")
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Properties struct {
			URL struct {
				Pattern string `yaml:"pattern"`
				Not     struct {
					Pattern string `yaml:"pattern"`
				} `yaml:"not"`
			} `yaml:"url"`
		} `yaml:"properties"`
	}
	if err := yaml.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	if s.Properties.URL.Not.Pattern != secretURLRE.String() {
		t.Errorf("schema url not.pattern %q, want secretURLRE %q", s.Properties.URL.Not.Pattern, secretURLRE)
	}
	shape := regexp.MustCompile(s.Properties.URL.Pattern)
	for _, c := range []struct {
		url string
		ok  bool
	}{
		{"https://hooks.example.com/notify", true},
		{"https://example.com/slack/hooks.slack.com", true},
		{"https://hooks.example.com/x?token=abc", false},
		{"https://hooks.example.com/x?", false},
		{"https://hooks.example.com/x#frag", false},
		{"https://hooks.slack.com/services/T0/B0/xyz", false},
		{"https://discord.com/api/webhooks/1/abc", false},
		{"https://ptb.discordapp.com/api/webhooks/1/abc", false},
		{"https://acme.webhook.office.com/webhookb2/x", false},
		{"https://outlook.office.com/webhook/x", false},
		{"https://chat.googleapis.com/v1/spaces/x/messages", false},
	} {
		schemaOK := shape.MatchString(c.url) && !secretURLRE.MatchString(c.url)
		goOK := checkPlainURL(c.url) == nil
		if schemaOK != c.ok || goOK != c.ok {
			t.Errorf("%s: schema %v, checkPlainURL %v (%v), want %v", c.url, schemaOK, goOK, checkPlainURL(c.url), c.ok)
		}
	}
}
