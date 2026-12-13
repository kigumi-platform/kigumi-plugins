package main

import (
	"fmt"
	"hash/crc32"
	"maps"
	"slices"
	"strings"

	"kigumi.sadman.xyz/kigumi/spec"
	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

// A kind's look: the built-in kinds each have their own colour and icon
// (layout.html, relations.html). A kind of another group shows the icon its
// schema names (x-kigumi-icon, one of kigumi's), and its group's colour,
// one of a few muted tones the catalog gives out, so a group's kinds share
// a colour, their icons tell them apart, and no group takes a built-in
// kind's colour. The operator may set either, by kind or by group
// (config kindStyles).

// groupTones are the tones a group's kinds may have, as layout.html's
// .kind-tone-<name> colours them.
var groupTones = []string{"slate", "sage", "clay", "plum", "sand", "pine"}

// kindStyle is how a kind's entities are drawn: Class colours them, and
// Icon is the href of their symbol.
type kindStyle struct {
	Class, Icon string
}

var otherStyle = kindStyle{Class: "kind-other", Icon: "#kind-other"}

// styleOverride is an operator's setting for a kind or a group.
type styleOverride struct {
	Icon string `json:"icon"`
	Tone string `json:"tone"`
}

// kindStyles is the look of every kind loaded, and what clashes: two kinds
// of a group with one icon, two groups with one tone.
type kindStyles struct {
	by      map[string]kindStyle // by kind ref
	clashes []string
}

// style answers the look of kind, a kind ref; a kind not loaded is grey.
func (ks *kindStyles) style(kind string) kindStyle {
	k := strings.ToLower(kind)
	if ks != nil {
		if s, ok := ks.by[k]; ok {
			return s
		}
	}
	if knownKinds[k] {
		return kindStyle{Class: "kind-" + k, Icon: "#kind-" + k}
	}
	return otherStyle
}

// newKindStyles works out the look of kinds' kinds, with the operator's
// settings by kind ref or group.
func newKindStyles(kinds *catalogspec.KindSet, over map[string]styleOverride) (*kindStyles, error) {
	ks := &kindStyles{by: map[string]kindStyle{}}
	byGroup := map[string][]catalogspec.Kind{}
	for _, k := range kinds.Extra() {
		byGroup[k.Group] = append(byGroup[k.Group], k)
	}
	for _, key := range slices.Sorted(maps.Keys(over)) {
		o := over[key]
		_, group := byGroup[key]
		kind := false
		for _, k := range kinds.Extra() {
			kind = kind || k.Ref() == key
		}
		switch {
		case knownKinds[key]:
			return nil, fmt.Errorf("kindStyles.%s: a built-in kind keeps its own colour and icon", key)
		case !group && !kind:
			return nil, fmt.Errorf("kindStyles.%s: not a kind loaded (such as policy.rbac.kigumi) nor a group of one (such as rbac.kigumi)", key)
		case o.Icon == "" && o.Tone == "":
			return nil, fmt.Errorf("kindStyles.%s: set icon, tone or both", key)
		case o.Icon != "" && !slices.Contains(spec.Icons, o.Icon):
			return nil, fmt.Errorf("kindStyles.%s.icon: %q is not one of kigumi's icons (%s)", key, o.Icon, strings.Join(spec.Icons, ", "))
		case o.Tone != "" && !slices.Contains(groupTones, o.Tone):
			return nil, fmt.Errorf("kindStyles.%s.tone: %q is not one of %s", key, o.Tone, strings.Join(groupTones, ", "))
		}
	}

	// Each group gets a tone: its own setting, else the one its name
	// hashes to or the next free one, the groups in name order, so up to
	// as many groups as tones differ, and the same groups get the same
	// tones on every catalog.
	groups := slices.Sorted(maps.Keys(byGroup))
	tone := map[string]string{}
	taken := map[string]bool{}
	for _, g := range groups {
		if t := over[g].Tone; t != "" {
			tone[g], taken[t] = t, true
		}
	}
	for _, g := range groups {
		if tone[g] != "" {
			continue
		}
		start := int(crc32.ChecksumIEEE([]byte(g)) % uint32(len(groupTones)))
		tone[g] = groupTones[start]
		for i := range groupTones {
			if t := groupTones[(start+i)%len(groupTones)]; !taken[t] {
				tone[g] = t
				break
			}
		}
		taken[tone[g]] = true
	}
	sharing := map[string][]string{}
	for _, g := range groups {
		sharing[tone[g]] = append(sharing[tone[g]], g)
	}
	for _, t := range groupTones {
		if gs := sharing[t]; len(gs) > 1 {
			ks.clashes = append(ks.clashes, fmt.Sprintf("groups %s share the tone %s; set one apart with kindStyles", strings.Join(gs, " and "), t))
		}
	}

	for _, g := range groups {
		icons := map[string][]string{}
		for _, k := range byGroup[g] {
			ref := k.Ref()
			t, icon := tone[g], k.Icon
			if o := over[ref]; o.Tone != "" {
				t = o.Tone
			}
			if o := over[ref]; o.Icon != "" {
				icon = o.Icon
			} else if o := over[g]; o.Icon != "" && icon == "" {
				icon = o.Icon
			}
			s := kindStyle{Class: "kind-tone-" + t, Icon: "#kind-other"}
			if icon != "" {
				s.Icon = "/_kigumi/ui/icons.svg#i-" + icon
			}
			ks.by[ref] = s
			icons[icon] = append(icons[icon], k.Name)
		}
		for _, icon := range slices.Sorted(maps.Keys(icons)) {
			if names := icons[icon]; len(names) > 1 {
				what := "the icon " + icon
				if icon == "" {
					what = "no icon"
				}
				ks.clashes = append(ks.clashes, fmt.Sprintf("%s kinds %s have %s; give each its own (x-kigumi-icon, or kindStyles)", g, strings.Join(names, " and "), what))
			}
		}
	}
	return ks, nil
}
