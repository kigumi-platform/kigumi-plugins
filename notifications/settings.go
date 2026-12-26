package main

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	records "kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

const (
	maxTopicPrefs  = 500
	maxGroupTopics = 100
)

var topicKeyRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}/[a-z][a-z0-9-]{0,62}$`)

// isGroupRef reports whether ref is a group's.
func isGroupRef(ref string) bool {
	m := refRE.FindStringSubmatch(ref)
	return m != nil && m[1] == "group"
}

// prefs are one person's choices. A topic is "<plugin>/<topic>". Unset
// is the default: inbox on, personal email as the config's personalEmail,
// danger notifications popping up.
type prefs struct {
	Topics map[string]topicPref `json:"topics,omitempty"`
	Groups map[string]groupPref `json:"groups,omitempty"`
	Popups string               `json:"popups,omitempty"`
}

// popupChoices are inbox.v1's popups: which new notifications pop up while
// kigumi is open.
var popupChoices = []string{"off", "urgent", "all"}

// popups is the person's popups choice, urgent when they made none.
func (p prefs) popups() string { return cmpOr(p.Popups, "urgent") }

// empty reports whether p holds no choice, so it need not be kept.
func (p prefs) empty() bool { return len(p.Topics) == 0 && len(p.Groups) == 0 && p.Popups == "" }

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
	if p.Popups != "" && !slices.Contains(popupChoices, p.Popups) {
		return fmt.Errorf("popups is one of %s", strings.Join(popupChoices, ", "))
	}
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

func cmpOr[T comparable](v, dflt T) T {
	var zero T
	if v == zero {
		return dflt
	}
	return v
}

// prefStore keeps people's choices; who made none has no row.
type prefStore struct{ db *records.DB }

func (p *prefStore) get(ctx context.Context, person string) (prefs, error) {
	all, err := p.of(ctx, []string{person})
	return all[person], err
}

// of answers the choices of those of people who made any.
func (p *prefStore) of(ctx context.Context, people []string) (map[string]prefs, error) {
	out := map[string]prefs{}
	for part := range slices.Chunk(people, atOnce) {
		err := p.db.Each(ctx, `SELECT person, choices FROM preferences WHERE person IN (`+marks(len(part))+`)`, anys(part), func(scan func(...any) error) error {
			var (
				person, b string
				c         prefs
			)
			if err := scan(&person, &b); err != nil {
				return err
			}
			if err := json.Unmarshal([]byte(b), &c); err != nil {
				return err
			}
			out[person] = c
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// set stores person's choices, or forgets them when there are none.
func (p *prefStore) set(ctx context.Context, person string, c prefs) error {
	if c.empty() {
		_, err := p.db.Exec(ctx, `DELETE FROM preferences WHERE person = ?`, records.Text(person))
		return err
	}
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	_, err = p.db.Exec(ctx, `INSERT INTO preferences (person, choices) VALUES (?, ?) ON CONFLICT (person) DO UPDATE SET choices = excluded.choices`, records.Text(person), string(b))
	return err
}
