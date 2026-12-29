package main

import (
	"embed"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"kigumi.sadman.xyz/kigumi/spec"
)

const (
	maxLevels      = 10
	maxLevelTitle  = 40
	defaultPreset  = "medals"
	defaultUnrated = "Not rated"
)

var (
	levelIDRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,30}[a-z0-9])?$`)
	// colors are the names a level's color can have, which each theme shows
	// in a readable shade.
	colors = []string{"gray", "red", "orange", "yellow", "lime", "green", "teal", "blue", "purple", "pink", "bronze", "silver", "gold"}
)

// level is a level of a scale.
type level struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Color    string `json:"color"`
	Icon     string `json:"icon,omitempty"`
	MinScore *int   `json:"minScore,omitempty"`
}

// scale is the levels a scorecard rates with, lowest first.
type scale struct {
	levels  []level
	unrated string
}

// index is the place of the level id, or -1.
func (s *scale) index(id string) int {
	return slices.IndexFunc(s.levels, func(l level) bool { return l.ID == id })
}

func (s *scale) ids() string {
	var out []string
	for _, l := range s.levels {
		out = append(out, l.ID)
	}
	return strings.Join(out, ", ")
}

// checkScores says why the scale cannot rate by score.
func (s *scale) checkScores() error {
	for i, l := range s.levels {
		switch {
		case l.MinScore == nil:
			return fmt.Errorf("level %s has no minScore, which the method score needs on every level", l.ID)
		case i > 0 && *l.MinScore <= *s.levels[i-1].MinScore:
			return fmt.Errorf("level %s starts at %d, no higher than %s below it, at %d", l.ID, *l.MinScore, s.levels[i-1].ID, *s.levels[i-1].MinScore)
		}
	}
	return nil
}

// newScale checks levels and what comes before the first. at is where they
// are in the spec, such as spec.levels.
func newScale(at string, levels []level, unrated string) (*scale, error) {
	if len(levels) == 0 || len(levels) > maxLevels {
		return nil, fmt.Errorf("%s: 1 to %d levels", at, maxLevels)
	}
	s := &scale{unrated: strings.TrimSpace(unrated)}
	if s.unrated == "" {
		s.unrated = defaultUnrated
	}
	for i, l := range levels {
		switch {
		case !levelIDRE.MatchString(l.ID):
			return nil, fmt.Errorf("%s[%d].id: %q: lowercase letters, digits and -, up to 32", at, i, l.ID)
		case s.index(l.ID) >= 0:
			return nil, fmt.Errorf("%s[%d].id: %s is there twice", at, i, l.ID)
		case strings.TrimSpace(l.Title) == "" || len([]rune(l.Title)) > maxLevelTitle:
			return nil, fmt.Errorf("%s[%d].title: 1 to %d characters", at, i, maxLevelTitle)
		case !slices.Contains(colors, l.Color):
			return nil, fmt.Errorf("%s[%d].color: %q is not one of %s", at, i, l.Color, strings.Join(colors, ", "))
		case l.Icon != "" && !slices.Contains(spec.Icons, l.Icon):
			return nil, fmt.Errorf("%s[%d].icon: %q is not one of kigumi's icons: %s", at, i, l.Icon, strings.Join(spec.Icons, ", "))
		case l.MinScore != nil && (*l.MinScore < 0 || *l.MinScore > 100):
			return nil, fmt.Errorf("%s[%d].minScore: 0 to 100", at, i)
		}
		s.levels = append(s.levels, l)
	}
	return s, nil
}

// scaleSpec is the spec of a RatingScale.
type scaleSpec struct {
	Owner   string  `json:"owner"`
	Levels  []level `json:"levels"`
	Unrated string  `json:"unrated"`
}

// readScale reads a RatingScale entity. An error says why it can't be used.
func readScale(e *entity) (*scale, error) {
	var sp scaleSpec
	if err := e.decodeSpec(&sp); err != nil {
		return nil, fmt.Errorf("spec: %v", err)
	}
	if sp.Owner == "" {
		return nil, fmt.Errorf("spec.owner: required, so someone answers for the scale")
	}
	return newScale("spec.levels", sp.Levels, sp.Unrated)
}

// scaleFiles are the built-in scales: RatingScales like any other, so that
// a company's own can do all they can.
//
//go:embed scales/*.yaml
var scaleFiles embed.FS

// presets are the built-in scales by name.
var presets = mustPresets()

func mustPresets() map[string]*scale {
	files, err := scaleFiles.ReadDir("scales")
	if err != nil {
		panic(err)
	}
	out := map[string]*scale{}
	for _, f := range files {
		b, err := scaleFiles.ReadFile("scales/" + f.Name())
		if err != nil {
			panic(err)
		}
		var doc map[string]any
		if err := yaml.Unmarshal(b, &doc); err != nil {
			panic("scorecards: " + f.Name() + ": " + err.Error())
		}
		doc["metadata"].(map[string]any)["namespace"] = "default"
		raw, _ := json.Marshal(doc)
		e, err := readEntity(raw)
		if err != nil {
			panic("scorecards: " + f.Name() + ": " + err.Error())
		}
		s, err := readScale(e)
		if err != nil {
			panic("scorecards: " + f.Name() + ": " + err.Error())
		}
		out[e.Metadata.Name] = s
	}
	return out
}

func presetNames() string {
	names := make([]string, 0, len(presets))
	for n := range presets {
		names = append(names, n)
	}
	slices.Sort(names)
	return strings.Join(names, ", ")
}
