package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sync"
	"time"
)

const (
	prefsFileName  = "preferences.json"
	groupsFileName = "groups.json"
	maxTopicPrefs  = 500
	maxGroupTopics = 100
	maxDestination = 10
)

var (
	topicKeyRE    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}/[a-z][a-z0-9-]{0,62}$`)
	destinationRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}/[a-z0-9][a-z0-9-]{0,62}$`)
)

// isGroupRef reports whether ref is a group's.
func isGroupRef(ref string) bool {
	m := refRE.FindStringSubmatch(ref)
	return m != nil && m[1] == "group"
}

// prefs are one person's choices. A topic is "<plugin>/<topic>". Unset
// is the default: inbox on, personal email as the config's personalEmail.
type prefs struct {
	Topics map[string]topicPref `json:"topics,omitempty"`
	Groups map[string]groupPref `json:"groups,omitempty"`
}

// topicPref is a person's choice for a topic, wherever it comes from:
// their inbox, and their own email for what is sent to them by name.
type topicPref struct {
	Inbox *bool `json:"inbox,omitempty"`
	Email *bool `json:"email,omitempty"`
}

// groupPref is a person's choice for their inbox copy of what reaches
// them through a group: for all of it, and per topic.
type groupPref struct {
	Inbox  *bool           `json:"inbox,omitempty"`
	Topics map[string]bool `json:"topics,omitempty"`
}

func (p prefs) inbox(topic string) bool {
	if t, ok := p.Topics[topic]; ok && t.Inbox != nil {
		return *t.Inbox
	}
	return true
}

// email is whether the person wants their own email for topic, dflt
// when they have not chosen.
func (p prefs) email(topic string, dflt bool) bool {
	if t, ok := p.Topics[topic]; ok && t.Email != nil {
		return *t.Email
	}
	return dflt
}

// groupInbox is whether the person wants their inbox copy of topic when
// it comes through group.
func (p prefs) groupInbox(group, topic string) bool {
	g, ok := p.Groups[group]
	if !ok {
		return true
	}
	if v, ok := g.Topics[topic]; ok {
		return v
	}
	return g.Inbox == nil || *g.Inbox
}

func (p *prefs) check() error {
	if len(p.Topics) > maxTopicPrefs || len(p.Groups) > maxTopicPrefs {
		return fmt.Errorf("at most %d topics and %d groups", maxTopicPrefs, maxTopicPrefs)
	}
	for k := range p.Topics {
		if !topicKeyRE.MatchString(k) {
			return fmt.Errorf("topic %q is not plugin/topic", k)
		}
	}
	for g, gp := range p.Groups {
		if !isGroupRef(g) {
			return fmt.Errorf("%q is not a group ref", g)
		}
		if len(gp.Topics) > maxGroupTopics {
			return fmt.Errorf("group %s: at most %d topics", g, maxGroupTopics)
		}
		for k := range gp.Topics {
			if !topicKeyRE.MatchString(k) {
				return fmt.Errorf("group %s: topic %q is not plugin/topic", g, k)
			}
		}
	}
	return nil
}

// groupSettings are a group's choices for what is sent to it. The zero
// value is not the default: see defaultGroup, and the config's
// groupDefaults.
type groupSettings struct {
	// Inbox is whether members get it in their inboxes.
	Inbox bool `json:"inbox"`
	// MinSeverity leaves out what is less severe, on every channel.
	MinSeverity string `json:"minSeverity"`
	// Topics, when set, are the only topics ("<plugin>/<topic>") the group
	// takes, on every channel.
	Topics []string `json:"topics"`
	// Email sends it once to the group's own address (profile.email).
	Email bool `json:"email"`
	// Destinations are named destinations of destination channels, as
	// "<channel>/<name>", such as webhook/ops-alerts.
	Destinations []string  `json:"destinations"`
	UpdatedBy    string    `json:"updatedBy,omitempty"`
	Updated      time.Time `json:"updatedAt,omitzero"`
}

// defaultGroup is a group's settings when neither it nor the config's
// groupDefaults chose.
func defaultGroup() groupSettings {
	return groupSettings{Inbox: true, MinSeverity: "info", Topics: []string{}, Destinations: []string{}}
}

// takes reports whether the group takes a notification on topic at
// severity; required topics it always takes.
func (g groupSettings) takes(topic, severity string, required bool) bool {
	if required {
		return true
	}
	if slices.Index(severities, severity) < slices.Index(severities, g.MinSeverity) {
		return false
	}
	return len(g.Topics) == 0 || slices.Contains(g.Topics, topic)
}

func (g *groupSettings) check() error {
	if !slices.Contains(severities, g.MinSeverity) {
		return errors.New("minSeverity is info, warning or danger")
	}
	if len(g.Topics) > maxGroupTopics {
		return fmt.Errorf("at most %d topics", maxGroupTopics)
	}
	for _, t := range g.Topics {
		if !topicKeyRE.MatchString(t) {
			return fmt.Errorf("topic %q is not plugin/topic", t)
		}
	}
	if len(g.Destinations) > maxDestination {
		return fmt.Errorf("at most %d destinations", maxDestination)
	}
	for _, d := range g.Destinations {
		if !destinationRE.MatchString(d) {
			return fmt.Errorf("destination %q is not channel/name", d)
		}
	}
	if g.Topics == nil {
		g.Topics = []string{}
	}
	if g.Destinations == nil {
		g.Destinations = []string{}
	}
	slices.Sort(g.Topics)
	g.Topics = slices.Compact(g.Topics)
	slices.Sort(g.Destinations)
	g.Destinations = slices.Compact(g.Destinations)
	return nil
}

// jsonMap keeps a map of T by key in a file of the data directory.
type jsonMap[T any] struct {
	path string

	mu sync.RWMutex
	m  map[string]T
}

func openJSONMap[T any](dir, name string) (*jsonMap[T], error) {
	j := &jsonMap[T]{path: filepath.Join(dir, name), m: map[string]T{}}
	b, err := os.ReadFile(j.path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return j, nil
	case err != nil:
		return nil, err
	}
	if err := json.Unmarshal(b, &j.m); err != nil {
		return nil, fmt.Errorf("%s: %v", j.path, err)
	}
	return j, nil
}

func (j *jsonMap[T]) get(k string) (T, bool) {
	j.mu.RLock()
	defer j.mu.RUnlock()
	v, ok := j.m[k]
	return v, ok
}

// set stores v under k, or forgets k when drop.
func (j *jsonMap[T]) set(k string, v T, drop bool) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	old := maps.Clone(j.m)
	if drop {
		delete(j.m, k)
	} else {
		j.m[k] = v
	}
	b, err := json.MarshalIndent(j.m, "", "  ")
	if err == nil {
		err = writePrivate(j.path, b)
	}
	if err != nil {
		j.m = old
	}
	return err
}
