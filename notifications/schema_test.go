package main

import (
	"os"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestPolicySchema ties the NotificationPolicy schema the catalog checks to
// what readPolicy checks, so the two cannot drift.
func TestPolicySchema(t *testing.T) {
	raw, err := os.ReadFile("schemas/notificationpolicy.yml")
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Kind       string `yaml:"x-kigumi-kind"`
		Properties struct {
			Routes struct {
				MaxItems int `yaml:"maxItems"`
			} `yaml:"routes"`
			Mute struct {
				MaxItems int `yaml:"maxItems"`
				Items    struct {
					Properties struct {
						Comment struct {
							MaxLength int `yaml:"maxLength"`
						} `yaml:"comment"`
					} `yaml:"properties"`
				} `yaml:"items"`
			} `yaml:"mute"`
		} `yaml:"properties"`
		Defs struct {
			Severity struct {
				Enum []string `yaml:"enum"`
			} `yaml:"severity"`
			Topics struct {
				MaxItems int `yaml:"maxItems"`
				Items    struct {
					Pattern string `yaml:"pattern"`
				} `yaml:"items"`
			} `yaml:"topics"`
			Match struct {
				MaxItems int `yaml:"maxItems"`
				Items    struct {
					Properties struct {
						Name struct {
							Pattern string `yaml:"pattern"`
						} `yaml:"name"`
						Value struct {
							MaxLength int `yaml:"maxLength"`
						} `yaml:"value"`
					} `yaml:"properties"`
				} `yaml:"items"`
			} `yaml:"match"`
			MuteMatch struct {
				MaxItems int `yaml:"maxItems"`
				Items    struct {
					Properties struct {
						Name struct {
							Pattern string `yaml:"pattern"`
						} `yaml:"name"`
					} `yaml:"properties"`
				} `yaml:"items"`
			} `yaml:"muteMatch"`
		} `yaml:"$defs"`
	}
	if err := yaml.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	if s.Kind != "NotificationPolicy" || policyKind != "notificationpolicy.notify.kigumi" {
		t.Errorf("kind %q, policyKind %q", s.Kind, policyKind)
	}
	if s.Properties.Routes.MaxItems != maxRoutes {
		t.Errorf("routes maxItems %d, maxRoutes %d", s.Properties.Routes.MaxItems, maxRoutes)
	}
	if !slices.Equal(s.Defs.Severity.Enum, severities) {
		t.Errorf("severities %v, want %v", s.Defs.Severity.Enum, severities)
	}
	if s.Defs.Topics.MaxItems != maxGroupTopics || s.Defs.Topics.Items.Pattern != topicKeyRE.String() {
		t.Errorf("topics %d %q, want %d %q", s.Defs.Topics.MaxItems, s.Defs.Topics.Items.Pattern, maxGroupTopics, topicKeyRE.String())
	}
	m := s.Defs.Match
	if m.MaxItems != maxPolicyMatch || m.Items.Properties.Value.MaxLength != maxMatcherValue {
		t.Errorf("match %d/%d, want %d/%d", m.MaxItems, m.Items.Properties.Value.MaxLength, maxPolicyMatch, maxMatcherValue)
	}
	label := strings.TrimSuffix(strings.TrimPrefix(labelMatcher.String(), "^"), "$")
	want := "^(" + strings.Join(policyMatcherNames, "|") + "|" + label + ")$"
	if m.Items.Properties.Name.Pattern != want {
		t.Errorf("matcher name pattern %q, want %q", m.Items.Properties.Name.Pattern, want)
	}
	mu := s.Properties.Mute
	if mu.MaxItems != maxMutes || mu.Items.Properties.Comment.MaxLength != maxMuteComment {
		t.Errorf("mute %d/%d, want %d/%d", mu.MaxItems, mu.Items.Properties.Comment.MaxLength, maxMutes, maxMuteComment)
	}
	mm := s.Defs.MuteMatch
	if want := "^(" + strings.Join(muteMatcherNames, "|") + "|" + label + ")$"; mm.MaxItems != maxPolicyMatch || mm.Items.Properties.Name.Pattern != want {
		t.Errorf("mute matcher %d %q, want %d %q", mm.MaxItems, mm.Items.Properties.Name.Pattern, maxPolicyMatch, want)
	}
	// Every schedule field: 1 to maxSchedules refs to schedules, each a
	// relation the Schedule's page shows.
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	props := func(path ...string) map[string]any {
		m := doc
		for _, p := range path {
			m, _ = m[p].(map[string]any)
		}
		return m
	}
	for name, f := range map[string]map[string]any{
		"mute[].during":         props("properties", "mute", "items", "properties", "during"),
		"routes[].activeDuring": props("properties", "routes", "items", "properties", "activeDuring"),
		"routes[].mutedDuring":  props("properties", "routes", "items", "properties", "mutedDuring"),
	} {
		if f["minItems"] != 1 || f["maxItems"] != maxSchedules || f["x-kigumi-default-kind"] != scheduleKind ||
			f["x-kigumi-relation"] != "usesSchedule" || f["x-kigumi-inverse-relation"] != "scheduleOf" || !strings.HasSuffix(f["$ref"].(string), "entity.yml#/$defs/refs") {
			t.Errorf("%s: %v", name, f)
		}
	}
}
