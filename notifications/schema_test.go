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
		Kind       string `yaml:"x-kind"`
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
			Schedules struct {
				MinItems int `yaml:"minItems"`
				MaxItems int `yaml:"maxItems"`
			} `yaml:"schedules"`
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
	if sc := s.Defs.Schedules; sc.MinItems != 1 || sc.MaxItems != maxSchedules {
		t.Errorf("schedules %d-%d, want 1-%d", sc.MinItems, sc.MaxItems, maxSchedules)
	}
}
