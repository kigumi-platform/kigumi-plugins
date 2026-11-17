package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

// Entity page layouts: the operator's choice (config entityPage) of which
// tabs and Overview cards an entity page shows, in which order and at which
// width. The catalog's own sections are tabs and cards like the extensions'
// ("catalog/<id>"), so a layout places both. Layouts only arrange what the
// user may see: an extension of a plugin the user may not access, or whose
// plugin is down, is left out wherever a layout puts it.

// Card widths, the share of a row a card takes on a wide screen.
const (
	widthSmall  = "small"  // a third
	widthMedium = "medium" // a half
	widthLarge  = "large"  // two thirds
	widthFull   = "full"   // the whole row
	widthFill   = "fill"   // what the cards before it in its row leave
)

var cardWidths = []string{widthSmall, widthMedium, widthLarge, widthFull, widthFill}

// The columns of a tablet and of a wide screen, and how many of each a card
// of a width takes. A row of cards has at most maxRow.
var (
	cols  = [2]int{2, wideCols}
	spans = map[string][2]int{widthSmall: {1, 2}, widthMedium: {1, 3}, widthLarge: {2, 4}, widthFull: {2, 6}}
)

const (
	wideCols = 6
	maxRow   = 6
)

// Card heights: as tall as the tallest card in its row (the default), or
// as tall as its own content.
var cardHeights = []string{"row", "content"}

// Tones colour a page or card by what it means (kit.css k-tone-*).
var tones = []string{"info", "ok", "warning", "danger"}

const (
	maxBanner = 200
	maxBadge  = 30
)

// The catalog's own cards and tabs, in their default order and width.
var (
	builtinCards = []item{
		{Ref: "catalog/metadata", Title: "Metadata", Width: widthMedium},
		{Ref: "catalog/links", Title: "Links", Width: widthMedium},
		{Ref: "catalog/subgroups", Title: "Subgroups", Width: widthMedium, kinds: []string{"group"}},
		{Ref: "catalog/members", Title: "Members", Width: widthFull, kinds: []string{"group"}},
		{Ref: "catalog/groups", Title: "Groups", Width: widthMedium, kinds: []string{"user", "serviceaccount"}},
		{Ref: "catalog/owned", Title: "Owned", Width: widthFull, kinds: []string{"user"}},
		{Ref: "catalog/related", Title: "Relations", Width: widthFull},
		{Ref: "catalog/spec", Title: "Spec", Width: widthFull},
	}
	builtinTabs = []item{
		{Ref: "catalog/relations", Title: "Relations"},
		{Ref: "catalog/dependencies", Title: "Dependencies", kinds: []string{"component", "api", "resource"}},
		{Ref: "catalog/contains", Title: "Contains", kinds: []string{"system", "domain"}},
	}
)

// cardsBefore is how many of builtinCards come before the extensions' cards
// by default: Metadata, Links, a group's people and a user's groups and Owned
// first, the catalog's long sections last.
const cardsBefore = 6

const (
	maxLayouts     = 64
	maxLayoutItems = 64
	maxHeading     = 80
	maxTitle       = 40
)

var (
	layoutNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	itemRefRE    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}/([a-z0-9][a-z0-9-]{0,62}|\*)$`)
)

// pageLayout arranges the pages of the entities its Match selects. With
// Extends it takes the fields it leaves unset (all but Match) from that
// layout; a list it sets replaces the other's.
type pageLayout struct {
	Name       string       `json:"name"`
	Extends    string       `json:"extends"`
	Match      layoutMatch  `json:"match"`
	Tabs       []layoutItem `json:"tabs"`
	Cards      []layoutItem `json:"cards"`
	Others     string       `json:"others"`     // "append" (default) or "hide"
	Hide       []string     `json:"hide"`       // refs never to show
	CardWidth  string       `json:"cardWidth"`  // the width of cards it does not give one
	CardHeight string       `json:"cardHeight"` // "row" (default) or "content"
	Empty      string       `json:"empty"`      // the empty of its entries that set none
}

// toneRule colours the pages of the entities its Match selects, whatever
// layout arranges them: Tone colours the entity's header (a line, the
// current tab), Badge and Banner and, with Bar, the site's top bar. The
// first rule that selects an entity applies.
type toneRule struct {
	Name   string      `json:"name"`
	Match  layoutMatch `json:"match"`
	Tone   string      `json:"tone"`
	Bar    bool        `json:"bar"`
	Badge  string      `json:"badge"`  // a badge by the entity's kind
	Banner string      `json:"banner"` // a notice under the entity's title
}

// layoutMatch selects entities: every field given must match, and a field
// matches when any of its values does; an entity that an entry of Not
// selects is left out. Owners, Systems and Environments hold full refs once
// checkLayouts has read them.
type layoutMatch struct {
	Kinds       []string          `json:"kinds"`
	Types       []string          `json:"types"`
	Annotations map[string]string `json:"annotations"`
	Namespaces  []string          `json:"namespaces"`
	Lifecycles  []string          `json:"lifecycles"`
	Tags        []string          `json:"tags"`
	Labels      map[string]string `json:"labels"`
	Owners      []string          `json:"owners"`
	Systems     []string          `json:"systems"`
	// Environments are the Environments it is in; Tiers are tiers, an
	// Environment's own or that of the one it is in.
	Environments []string      `json:"environments"`
	Tiers        []string      `json:"tiers"`
	Not          []layoutMatch `json:"not"`
}

// matches reports whether m selects e. e is the entity as the catalog has
// it, not as one user may see it, so a layout is the same for everyone. Every
// value may be a glob (see glob); kinds and lifecycles are compared in any
// case.
func (m *layoutMatch) matches(e *Entity) bool {
	return m.fields(e) && !slices.ContainsFunc(m.Not, func(n layoutMatch) bool { return n.fields(e) })
}

// fields reports whether e has what m's fields, all but Not, ask for.
func (m *layoutMatch) fields(e *Entity) bool {
	// A field the entity does not have matches no pattern, not even "*".
	in := func(patterns []string, s string) bool {
		return len(patterns) == 0 || s != "" && slices.ContainsFunc(patterns, func(p string) bool { return glob(p, s) })
	}
	inFold := func(patterns []string, s string) bool {
		return len(patterns) == 0 || s != "" && slices.ContainsFunc(patterns, func(p string) bool { return glob(strings.ToLower(p), strings.ToLower(s)) })
	}
	keyed := func(want, got map[string]string) bool {
		for k, v := range want {
			if g, ok := got[k]; !ok || !glob(v, g) {
				return false
			}
		}
		return true
	}
	related := func(typ string, patterns []string) bool {
		return len(patterns) == 0 || slices.ContainsFunc(e.Relations, func(r Relation) bool {
			return r.Type == typ && in(patterns, r.TargetRef)
		})
	}
	tagged := len(m.Tags) == 0 || slices.ContainsFunc(e.Metadata.Tags, func(t string) bool { return in(m.Tags, t) })
	return inFold(m.Kinds, e.KindRef()) && in(m.Types, specString(e, "type")) &&
		in(m.Namespaces, e.Metadata.Namespace) && inFold(m.Lifecycles, specString(e, "lifecycle")) && tagged &&
		keyed(m.Labels, e.Metadata.Labels) && keyed(m.Annotations, e.Metadata.Annotations) &&
		related("ownedBy", m.Owners) && related("partOf", m.Systems) &&
		related("inEnvironment", m.Environments) && in(m.Tiers, e.tier)
}

// glob reports whether s matches pattern, where each * stands for any run
// of characters and the rest must be equal: "*-prod" matches "payments-prod"
// but not "payments-prod-eu".
func glob(pattern, s string) bool {
	parts := strings.Split(pattern, "*")
	if len(parts) == 1 {
		return pattern == s
	}
	first, last := parts[0], parts[len(parts)-1]
	if len(s) < len(first)+len(last) || !strings.HasPrefix(s, first) || !strings.HasSuffix(s, last) {
		return false
	}
	s = s[len(first) : len(s)-len(last)]
	for _, p := range parts[1 : len(parts)-1] {
		i := strings.Index(s, p)
		if i < 0 {
			return false
		}
		s = s[i+len(p):]
	}
	return true
}

func (m *layoutMatch) everything() bool {
	return m.anything() && len(m.Not) == 0
}

// anything reports whether m's fields, all but Not, select every entity.
func (m *layoutMatch) anything() bool {
	return len(m.Kinds) == 0 && len(m.Types) == 0 && len(m.Annotations) == 0 && len(m.Namespaces) == 0 &&
		len(m.Lifecycles) == 0 && len(m.Tags) == 0 && len(m.Labels) == 0 && len(m.Owners) == 0 && len(m.Systems) == 0 &&
		len(m.Environments) == 0 && len(m.Tiers) == 0
}

// layoutItem is one entry of a layout's tabs or cards: a ref, written alone
// or with a width and title, a heading that starts a row of cards, or a row
// of cards, written as a list of entries.
type layoutItem struct {
	Ref     string       `json:"ref"`
	Width   string       `json:"width"`
	Height  string       `json:"height"`
	Tone    string       `json:"tone"`
	Title   string       `json:"title"`
	Empty   string       `json:"empty"` // "hide" or "show" an extension with nothing for the entity
	Heading string       `json:"heading"`
	Row     []layoutItem `json:"-"`
}

func (it *layoutItem) UnmarshalJSON(b []byte) error {
	s := bytes.TrimSpace(b)
	if len(s) > 0 && s[0] == '"' {
		return json.Unmarshal(b, &it.Ref)
	}
	if len(s) > 0 && s[0] == '[' {
		it.Row = []layoutItem{} // an empty row is still a row, for checkRow
		return json.Unmarshal(b, &it.Row)
	}
	type plain layoutItem
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	return dec.Decode((*plain)(it))
}

// wildcard reports whether ref names every tab or card of a plugin.
func wildcard(ref string) bool { return strings.HasSuffix(ref, "/*") }

// covers reports whether pattern (a ref or "<plugin>/*") names ref.
func covers(pattern, ref string) bool {
	if p, ok := strings.CutSuffix(pattern, "*"); ok {
		return strings.HasPrefix(ref, p)
	}
	return pattern == ref
}

func builtin(list []item, ref string) bool {
	return slices.ContainsFunc(list, func(it item) bool { return it.Ref == ref })
}

// checkLayouts says what is wrong with the configured layouts, or nil. It
// resolves extends and reads the refs in matches, in place.
func checkLayouts(ls []pageLayout) error {
	if len(ls) > maxLayouts {
		return fmt.Errorf("at most %d layouts", maxLayouts)
	}
	names := map[string]int{}
	for i, l := range ls {
		where := fmt.Sprintf("entityPage.layouts[%d]", i)
		if !layoutNameRE.MatchString(l.Name) {
			return fmt.Errorf("%s.name: want a name such as apis (lower-case letters, digits and hyphens)", where)
		}
		if _, ok := names[l.Name]; ok {
			return fmt.Errorf("entityPage layout %s: the name is used twice", l.Name)
		}
		names[l.Name] = i
	}
	if err := resolveExtends(ls, names); err != nil {
		return err
	}
	for i := range ls {
		l := &ls[i]
		where := fmt.Sprintf("entityPage layout %s", l.Name)
		if i > 0 && ls[i-1].Match.everything() {
			return fmt.Errorf("%s: can never be used, layout %s before it matches every entity", where, ls[i-1].Name)
		}
		if err := l.Match.check(where); err != nil {
			return err
		}
		if l.Others != "" && l.Others != "append" && l.Others != "hide" {
			return fmt.Errorf("%s.others: must be append or hide, got %q", where, l.Others)
		}
		if l.CardWidth != "" && !slices.Contains(cardWidths, l.CardWidth) {
			return fmt.Errorf("%s.cardWidth: must be small, medium, large, full or fill, got %q", where, l.CardWidth)
		}
		if l.CardHeight != "" && !slices.Contains(cardHeights, l.CardHeight) {
			return fmt.Errorf("%s.cardHeight: must be row or content, got %q", where, l.CardHeight)
		}
		if l.Empty != "" && !slices.Contains(empties, l.Empty) {
			return fmt.Errorf("%s.empty: must be hide or show, got %q", where, l.Empty)
		}

		if err := checkItems(where+".tabs", l.Tabs, builtinTabs, false); err != nil {
			return err
		}
		if err := checkItems(where+".cards", l.Cards, builtinCards, true); err != nil {
			return err
		}
		for _, ref := range l.Hide {
			if err := checkRef(where+".hide", ref, append(slices.Clone(builtinTabs), builtinCards...)); err != nil {
				return err
			}
		}
	}
	return nil
}

// check says what is wrong with the match's not, and reads the refs in it
// and its entries.
func (m *layoutMatch) check(where string) error {
	if len(m.Not) > entitymatch.MaxNot {
		return fmt.Errorf("%s.match.not: at most %d entries", where, entitymatch.MaxNot)
	}
	for i := range m.Not {
		n := &m.Not[i]
		switch {
		case len(n.Not) > 0:
			return fmt.Errorf("%s.match.not[%d]: an entry has no not of its own", where, i)
		case n.anything():
			return fmt.Errorf("%s.match.not[%d]: give at least one field; an empty entry leaves out every entity", where, i)
		}
		if err := n.readRefs(fmt.Sprintf("%s.match.not[%d]", where, i)); err != nil {
			return err
		}
	}
	return m.readRefs(where + ".match")
}

// readRefs turns the match's owners, systems and environments into full
// refs, and checks its tiers; where names the match in errors.
func (m *layoutMatch) readRefs(where string) error {
	for _, t := range m.Tiers {
		if !strings.Contains(t, "*") && !slices.Contains(catalogspec.Tiers, t) {
			return fmt.Errorf("%s.tiers: %q is not one of %s", where, t, strings.Join(catalogspec.Tiers, ", "))
		}
	}
	for _, f := range []struct {
		name, defKind string
		refs          []string
	}{{"owners", "group", m.Owners}, {"systems", "system", m.Systems}, {"environments", "environment", m.Environments}} {
		for j, s := range f.refs {
			ref, err := refPattern(s, f.defKind)
			if err != nil {
				return fmt.Errorf("%s.%s: %v", where, f.name, err)
			}
			f.refs[j] = ref
		}
	}
	return nil
}

// refPattern reads s as parseRef does, with * allowed in the namespace and
// name: "payments-*" is "group:default/payments-*".
func refPattern(s, defKind string) (string, error) {
	if !strings.Contains(s, "*") {
		return parseRef(s, defKind)
	}
	if _, err := parseRef(strings.ReplaceAll(s, "*", "0"), defKind); err != nil {
		return "", fmt.Errorf("invalid ref %q: want [kind:][namespace/]name", s)
	}
	s = strings.ToLower(strings.TrimSpace(s))
	kind, ns := defKind, "default"
	if k, rest, ok := strings.Cut(s, ":"); ok {
		kind, s = k, rest
	}
	if n, rest, ok := strings.Cut(s, "/"); ok {
		ns, s = n, rest
	}
	return kind + ":" + ns + "/" + s, nil
}

// checkTones says what is wrong with the configured tone rules, or nil, and
// reads the refs in their matches.
func checkTones(rs []toneRule) error {
	if len(rs) > maxLayouts {
		return fmt.Errorf("at most %d tones", maxLayouts)
	}
	names := map[string]bool{}
	for i := range rs {
		r := &rs[i]
		if !layoutNameRE.MatchString(r.Name) {
			return fmt.Errorf("entityPage.tones[%d].name: want a name such as production (lower-case letters, digits and hyphens)", i)
		}
		where := "entityPage tone " + r.Name
		if names[r.Name] {
			return fmt.Errorf("%s: the name is used twice", where)
		}
		names[r.Name] = true
		if i > 0 && rs[i-1].Match.everything() {
			return fmt.Errorf("%s: can never be used, tone %s before it matches every entity", where, rs[i-1].Name)
		}
		if err := r.Match.check(where); err != nil {
			return err
		}
		if !slices.Contains(tones, r.Tone) {
			return fmt.Errorf("%s.tone: must be info, ok, warning or danger, got %q", where, r.Tone)
		}
		if n := utf8.RuneCountInString(r.Banner); n > maxBanner {
			return fmt.Errorf("%s.banner: longer than %d characters", where, maxBanner)
		}
		if n := utf8.RuneCountInString(r.Badge); n > maxBadge {
			return fmt.Errorf("%s.badge: longer than %d characters", where, maxBadge)
		}
	}
	return nil
}

// toneFor is the first tone rule that selects e, or nil.
func toneFor(rs []toneRule, e *Entity) *toneRule {
	for i := range rs {
		if rs[i].Match.matches(e) {
			return &rs[i]
		}
	}
	return nil
}

// resolveExtends fills each layout's unset fields from the layout it
// extends, following chains.
func resolveExtends(ls []pageLayout, names map[string]int) error {
	done := make([]bool, len(ls))
	var resolve func(i int, seen []string) error
	resolve = func(i int, seen []string) error {
		l := &ls[i]
		if done[i] || l.Extends == "" {
			done[i] = true
			return nil
		}
		if slices.Contains(seen, l.Name) {
			return fmt.Errorf("entityPage layout %s: extends itself (%s)", l.Name, strings.Join(append(seen, l.Name), " > "))
		}
		j, ok := names[l.Extends]
		if !ok {
			return fmt.Errorf("entityPage layout %s: extends %s, which is not a layout", l.Name, l.Extends)
		}
		if err := resolve(j, append(seen, l.Name)); err != nil {
			return err
		}
		p := ls[j]
		if l.Tabs == nil {
			l.Tabs = p.Tabs
		}
		if l.Cards == nil {
			l.Cards = p.Cards
		}
		if l.Hide == nil {
			l.Hide = p.Hide
		}
		if l.Others == "" {
			l.Others = p.Others
		}
		if l.CardWidth == "" {
			l.CardWidth = p.CardWidth
		}
		if l.CardHeight == "" {
			l.CardHeight = p.CardHeight
		}
		if l.Empty == "" {
			l.Empty = p.Empty
		}
		done[i] = true
		return nil
	}
	for i := range ls {
		if err := resolve(i, nil); err != nil {
			return err
		}
	}
	return nil
}

func checkItems(where string, items []layoutItem, builtins []item, cards bool) error {
	if len(items) > maxLayoutItems {
		return fmt.Errorf("%s: at most %d entries", where, maxLayoutItems)
	}
	return checkEntries(where, items, builtins, cards, map[string]bool{}, false)
}

// checkEntries checks the entries of a layout's tabs or cards or, inRow, of
// a row of cards. seen holds the refs met so far.
func checkEntries(where string, items []layoutItem, builtins []item, cards bool, seen map[string]bool, inRow bool) error {
	for _, it := range items {
		if it.Row != nil {
			if err := checkRow(where, it.Row, builtins, cards, seen, inRow); err != nil {
				return err
			}
			continue
		}
		if it.Heading != "" {
			if !cards {
				return fmt.Errorf("%s: tabs have no headings", where)
			}
			if inRow {
				return fmt.Errorf("%s: a row has no headings", where)
			}
			if it.Ref != "" || it.Width != "" || it.Height != "" || it.Tone != "" || it.Title != "" || it.Empty != "" {
				return fmt.Errorf("%s: a heading entry has only a heading", where)
			}
			if n := utf8.RuneCountInString(it.Heading); n > maxHeading {
				return fmt.Errorf("%s: heading %q is longer than %d characters", where, it.Heading, maxHeading)
			}
			continue
		}
		if err := checkRef(where, it.Ref, builtins); err != nil {
			return err
		}
		if seen[it.Ref] {
			return fmt.Errorf("%s: %s is listed twice", where, it.Ref)
		}
		seen[it.Ref] = true
		if it.Width != "" && (!cards || !slices.Contains(cardWidths, it.Width)) {
			if !cards {
				return fmt.Errorf("%s: %s: tabs have no width", where, it.Ref)
			}
			return fmt.Errorf("%s: %s: width must be small, medium, large, full or fill, got %q", where, it.Ref, it.Width)
		}
		if it.Height != "" && (!cards || !slices.Contains(cardHeights, it.Height)) {
			if !cards {
				return fmt.Errorf("%s: %s: tabs have no height", where, it.Ref)
			}
			return fmt.Errorf("%s: %s: height must be row or content, got %q", where, it.Ref, it.Height)
		}
		if it.Tone != "" && (!cards || !slices.Contains(tones, it.Tone)) {
			if !cards {
				return fmt.Errorf("%s: %s: tabs have no tone", where, it.Ref)
			}
			return fmt.Errorf("%s: %s: tone must be info, ok, warning or danger, got %q", where, it.Ref, it.Tone)
		}
		if it.Empty != "" && !slices.Contains(empties, it.Empty) {
			return fmt.Errorf("%s: %s: empty must be hide or show, got %q", where, it.Ref, it.Empty)
		}
		if it.Title != "" {
			if wildcard(it.Ref) {
				return fmt.Errorf("%s: %s: a title names one tab or card, not all of a plugin's", where, it.Ref)
			}
			if n := utf8.RuneCountInString(it.Title); n > maxTitle {
				return fmt.Errorf("%s: %s: title is longer than %d characters", where, it.Ref, maxTitle)
			}
		}
	}
	return nil
}

// checkRow checks a row of cards: 1 to maxRow cards that fit in a wide
// screen's columns, a card without a width or with fill taking at least one.
func checkRow(where string, row []layoutItem, builtins []item, cards bool, seen map[string]bool, inRow bool) error {
	switch {
	case !cards:
		return fmt.Errorf("%s: tabs have no rows", where)
	case inRow:
		return fmt.Errorf("%s: a row holds cards, not rows", where)
	case len(row) == 0 || len(row) > maxRow:
		return fmt.Errorf("%s: a row has 1 to %d cards", where, maxRow)
	}
	if err := checkEntries(where, row, builtins, cards, seen, true); err != nil {
		return err
	}
	cols := 0
	for _, it := range row {
		cols += max(spans[it.Width][1], 1)
	}
	if cols > wideCols {
		return fmt.Errorf("%s: a row's cards take %d columns, more than a wide screen's %d", where, cols, wideCols)
	}
	return nil
}

func checkRef(where, ref string, builtins []item) error {
	if !itemRefRE.MatchString(ref) {
		return fmt.Errorf("%s: %q: want <plugin>/<id> or <plugin>/*", where, ref)
	}
	if strings.HasPrefix(ref, "catalog/") && !wildcard(ref) && !builtin(builtins, ref) {
		names := []string{}
		for _, b := range builtins {
			names = append(names, b.Ref)
		}
		return fmt.Errorf("%s: %s is not one of the catalog's (%s)", where, ref, strings.Join(names, ", "))
	}
	return nil
}

// layoutFor is the first layout whose match selects e, or nil.
func layoutFor(ls []pageLayout, e *Entity) *pageLayout {
	for i := range ls {
		if ls[i].Match.matches(e) {
			return &ls[i]
		}
	}
	return nil
}

// item is a tab or card on the page: one of the catalog's own (Ext nil) or
// an extension's. Heading set makes it the heading of a row of cards. Span
// is how many columns a card takes on a tablet and on a wide screen when the
// layout works it out (a fill card's, a row's cards), else zero; Start makes
// a card start a new row (see layoutRows). row is the row of the layout the
// card is in, if any.
type item struct {
	Ref, Title, Width, Height, Tone, Heading string
	Empty                                    string // the entry's empty, if it sets one
	Span                                     [2]int
	Start                                    bool
	Ext                                      *extension
	row                                      int
	kinds                                    []string // the only kinds of entity it is on, as kind refs, if any
}

// Is reports whether the item is the catalog's own ref; for templates.
func (it item) Is(ref string) bool { return it.Ref == ref }

// arrange orders the available items (in their default order) as entries
// say, leaving out those empty reports, given their entry's empty. Listed items come first, in the order listed, with the width (else
// cardWidth, when set; in a row, only the width given) and title given;
// with others "hide" the rest are left out, otherwise they follow in their
// default order. Hidden ones never show. A heading is kept only when a card
// follows it before the next heading.
func arrange(available []item, entries []layoutItem, others, cardWidth string, hide []string, empty func(item) bool) []item {
	hidden := func(ref string) bool {
		return slices.ContainsFunc(hide, func(p string) bool { return covers(p, ref) })
	}
	explicit := map[string]bool{}
	for _, en := range entries {
		for _, e := range append([]layoutItem{en}, en.Row...) {
			if e.Ref != "" && !wildcard(e.Ref) {
				explicit[e.Ref] = true
			}
		}
	}
	used := map[string]bool{}
	var out []item
	row, rows := 0, 0 // the row being placed, the rows so far
	place := func(it item, en layoutItem) {
		used[it.Ref] = true
		it.row = row
		switch {
		case en.Width != "" || row > 0:
			it.Width = en.Width
		case cardWidth != "":
			it.Width = cardWidth
		}
		it.Height, it.Tone, it.Empty = en.Height, en.Tone, en.Empty
		if empty != nil && empty(it) {
			return
		}
		if en.Title != "" {
			it.Title = en.Title
			if it.Ext != nil {
				x := *it.Ext
				x.Title = en.Title
				it.Ext = &x
			}
		}
		out = append(out, it)
	}
	var add func(en layoutItem)
	add = func(en layoutItem) {
		switch {
		case en.Row != nil:
			rows++
			row = rows
			for _, e := range en.Row {
				add(e)
			}
			row = 0
		case en.Heading != "":
			out = append(out, item{Heading: en.Heading})
		case wildcard(en.Ref):
			for _, it := range available {
				if covers(en.Ref, it.Ref) && !explicit[it.Ref] && !used[it.Ref] && !hidden(it.Ref) {
					place(it, en)
				}
			}
		default:
			if i := slices.IndexFunc(available, func(it item) bool { return it.Ref == en.Ref }); i >= 0 && !used[en.Ref] && !hidden(en.Ref) {
				place(available[i], en)
			}
		}
	}
	for _, en := range entries {
		add(en)
	}
	if others != "hide" {
		for _, it := range available {
			if !used[it.Ref] && !hidden(it.Ref) {
				place(it, layoutItem{})
			}
		}
	}
	// Drop headings with no card under them.
	kept := out[:0]
	for i, it := range out {
		if it.Heading != "" && (i+1 == len(out) || out[i+1].Heading != "") {
			continue
		}
		kept = append(kept, it)
	}
	return kept
}

// defaultItems are the tabs and cards of a page of an entity of kind in their
// default order: the catalog's own, then the extensions' in provider order,
// except for the catalog's long cards, which come last.
func defaultItems(kind string, exts []*extension) (tabs, cards []item) {
	own := func(list []item) []item {
		return slices.DeleteFunc(slices.Clone(list), func(it item) bool { return it.kinds != nil && !slices.Contains(it.kinds, kind) })
	}
	tabs = own(builtinTabs)
	cards = own(builtinCards[:cardsBefore])
	for _, x := range exts {
		it := item{Ref: x.Plugin + "/" + x.ID, Title: x.Title, Ext: x}
		if x.Placement == "tab" {
			tabs = append(tabs, it)
			continue
		}
		it.Width = x.Width
		if it.Width == "" {
			it.Width = widthMedium
		}
		cards = append(cards, it)
	}
	return tabs, append(cards, own(builtinCards[cardsBefore:])...)
}

// pageItems are e's tabs and cards as the layout for e arranges them, and
// that layout (the zero one when none selects e). match is e as the catalog
// has it, which layouts select by. The extensions in empty have nothing for
// e, and are left out where entityPage's empty, the layout's or their
// entry's (the most specific one given) is hide, the default.
func pageItems(ls []pageLayout, match *Entity, exts []*extension, empty emptyRule) (tabs, cards []item, l pageLayout) {
	tabs, cards = defaultItems(match.KindRef(), exts)
	if p := layoutFor(ls, match); p != nil {
		l = *p
	}
	hides := func(it item) bool { return empty.hides(it, l.Empty) }
	tabs, cards = arrange(tabs, l.Tabs, l.Others, "", l.Hide, hides), arrange(cards, l.Cards, l.Others, l.CardWidth, l.Hide, hides)
	if len(match.Metadata.Links) == 0 {
		// An entity without links has no Links card, wherever a layout puts it.
		cards = slices.DeleteFunc(cards, func(c item) bool { return c.Ref == "catalog/links" })
	}
	layoutRows(cards)
	if l.CardHeight == "" {
		l.CardHeight = "row"
	}
	return tabs, cards, l
}

// empties are the values of entityPage's, a layout's and an entry's empty.
var empties = []string{"hide", "show"}

// emptyRule says which extensions are left out for having nothing for the
// entity: those in absent ("plugin/id") whose empty is hide. The tab the
// page shows (current) is never left out, so a link to it still works.
type emptyRule struct {
	absent  map[string]bool
	global  string // entityPage's empty
	current string
}

func (r emptyRule) hides(it item, layout string) bool {
	if it.Ext == nil || !r.absent[it.Ref] || it.Ref == r.current {
		return false
	}
	return cmp.Or(it.Empty, layout, r.global, "hide") == "hide"
}

// emptyOf is the empty that applies to the extension ref on the pages l
// arranges (nil when no layout does): its entry's, as arrange places it (an
// entry naming it, else the first wildcard covering it), else l's, else
// global, else hide. The catalog asks for presence only where it is hide.
func emptyOf(l *pageLayout, global, ref string) string {
	if l == nil {
		return cmp.Or(global, "hide")
	}
	var named, wild *layoutItem
	var walk func(entries []layoutItem)
	walk = func(entries []layoutItem) {
		for i := range entries {
			en := &entries[i]
			walk(en.Row)
			if named == nil && en.Ref == ref {
				named = en
			}
			if wild == nil && wildcard(en.Ref) && covers(en.Ref, ref) {
				wild = en
			}
		}
	}
	walk(l.Tabs)
	walk(l.Cards)
	entry := ""
	switch {
	case named != nil:
		entry = named.Empty
	case wild != nil:
		entry = wild.Empty
	}
	return cmp.Or(entry, l.Empty, global, "hide")
}

// layoutRows works out the columns the layout decides, as the grid places
// cards: in order, a card that does not fit in what is left of a row
// starting the next, a heading taking a row of its own. A fill card takes
// what the cards before it in its row leave, or the whole row when it
// starts one. A layout's row starts a row, and so does the card after it.
func layoutRows(cards []item) {
	var used [2]int // of the current row, on a tablet and on a wide screen
	for i := 0; i < len(cards); {
		c := &cards[i]
		switch {
		case c.Heading != "":
			used = [2]int{}
			i++
		case c.row != 0:
			j := i + 1
			for j < len(cards) && cards[j].row == c.row {
				j++
			}
			rowSpans(cards[i:j])
			c.Start, used = true, [2]int{}
			i = j
		default:
			if i > 0 && cards[i-1].row != 0 {
				c.Start = true
			}
			for k, n := range cols {
				span := spans[c.Width][k]
				if c.Width == widthFill {
					span = n - used[k]
					c.Span[k] = span
				}
				if used[k]+span > n {
					used[k] = 0
				}
				used[k] = (used[k] + span) % n
			}
			i++
		}
	}
}

// rowSpans shares the columns among the cards of a layout's row. On a wide
// screen a card with a width takes its columns and the others (no width, or
// fill) share the rest, the first ones taking a column more when they do not
// divide evenly. On a tablet the row wraps as cards do, but a card alone
// takes the whole row and a fill or unsized card what is left of it.
func rowSpans(row []item) {
	fixed, flex := 0, 0
	for _, c := range row {
		if s, ok := spans[c.Width]; ok {
			fixed += s[1]
		} else {
			flex++
		}
	}
	left := max(wideCols-fixed, 0)
	used := 0 // on a tablet
	for i := range row {
		c := &row[i]
		if s, ok := spans[c.Width]; ok {
			c.Span = s
		} else {
			c.Span[1] = max(left/flex, 1)
			if flex--; left%(flex+1) > 0 {
				c.Span[1]++
			}
			left -= c.Span[1]
			c.Span[0] = cols[0] - used
			if len(row) > 1 && c.Width == "" {
				c.Span[0] = 1
			}
		}
		if len(row) == 1 {
			c.Span[0] = cols[0]
		}
		if used+c.Span[0] > cols[0] {
			used = 0
		}
		used = (used + c.Span[0]) % cols[0]
	}
}

// entityPageSchema is the config's entityPage in the manifest's
// configSchema. checkLayouts checks what it cannot: catalog refs, names and
// refs used twice, unreachable layouts.
var entityPageSchema = func() map[string]any {
	str := func(pattern, desc string) map[string]any {
		return map[string]any{"type": "string", "pattern": pattern, "description": desc}
	}
	text := func(n int, desc string) map[string]any {
		return map[string]any{"type": "string", "minLength": 1, "maxLength": n, "description": desc}
	}
	ref := func(desc string) map[string]any { return str(itemRefRE.String(), desc) }
	// An entry is a ref, or an object (pattern applies to strings only,
	// properties to objects only).
	entry := func(cards bool) map[string]any {
		props := map[string]any{
			"ref":   ref("The tab or card, <plugin>/<id>, or <plugin>/* for all of a plugin's"),
			"title": text(maxTitle, "Replaces the tab's or card's own title"),
			"empty": map[string]any{"enum": empties, "description": "Whether it shows when its plugin says it has nothing for the entity; overrides the layout's empty"},
		}
		if cards {
			props["width"] = map[string]any{"enum": cardWidths, "description": "The card's width, overriding the layout's cardWidth and the card's own; in a row, its share of the row"}
			props["height"] = map[string]any{"enum": cardHeights, "description": "Overrides the layout's cardHeight for this card"}
			props["tone"] = map[string]any{"enum": tones, "description": "Gives the card a coloured edge, to point to it"}
			props["heading"] = text(maxHeading, "Starts a new row under this heading, in place of a card; left out with no card under it")
		}
		return map[string]any{"type": []string{"string", "object"}, "pattern": itemRefRE.String(),
			"minProperties": 1, "additionalProperties": false, "properties": props}
	}
	strs := func(desc string) map[string]any {
		return map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": desc}
	}
	keyed := func(desc string) map[string]any {
		return map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}, "description": desc}
	}
	fields := func() map[string]any {
		return map[string]any{
			"kinds":        strs("Entity kinds, in any case"),
			"types":        strs("Values of spec.type"),
			"namespaces":   strs("Namespaces"),
			"lifecycles":   strs("Values of spec.lifecycle, in any case"),
			"tags":         strs("Tags"),
			"owners":       strs("Owners, as entity refs (kind group and namespace default when left out), held by the ownedBy relation"),
			"systems":      strs("Systems, as entity refs (kind system and namespace default when left out), held by the partOf relation"),
			"environments": strs("Environments it is in, as entity refs (kind environment and namespace default when left out), held by the inEnvironment relation"),
			"tiers":        strs("Tiers, " + strings.Join(catalogspec.Tiers, ", ") + ": an Environment's own, or that of the Environment it is in"),
			"annotations":  keyed(`Annotations the entity must have: "*" for any value, otherwise this exact value`),
			"labels":       keyed(`Labels the entity must have: "*" for any value, otherwise this exact value`),
		}
	}
	matchProps := fields()
	matchProps["not"] = map[string]any{
		"type": "array", "minItems": 1, "maxItems": entitymatch.MaxNot,
		"description": "Entities to leave out: an entity any entry selects is not selected",
		"items":       map[string]any{"type": "object", "additionalProperties": false, "minProperties": 1, "properties": fields()},
	}
	match := func(desc string) map[string]any {
		return map[string]any{"type": "object", "additionalProperties": false, "properties": matchProps,
			"description": desc + ". Every field given must hold, a field holding when any of its values does; values may use * for any run of characters"}
	}
	list := func(items map[string]any, desc string) map[string]any {
		return map[string]any{"type": "array", "maxItems": maxLayoutItems, "items": items, "description": desc}
	}
	return map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"description":          "How entity pages arrange their tabs and Overview cards, and their tones",
		"properties": map[string]any{
			"empty": map[string]any{"enum": empties, "default": "hide",
				"description": "Whether a tab or card that has nothing for the entity (its plugin says so) shows; a layout's or an entry's empty overrides it"},
			"layouts": map[string]any{
				"type": "array", "maxItems": maxLayouts, "default": []any{},
				"description": "The first layout whose match selects an entity arranges its page",
				"items": map[string]any{
					"type": "object", "additionalProperties": false, "required": []string{"name"},
					"properties": map[string]any{
						"name":       str(layoutNameRE.String(), "The layout's name, for extends and in messages"),
						"extends":    str(layoutNameRE.String(), "A layout to take every field this one leaves out from, but match; a list given replaces that layout's"),
						"match":      match("The entities this layout arranges; unset, every entity, so it goes last"),
						"cardWidth":  map[string]any{"enum": cardWidths, "description": "The width of the cards given none, in place of their own"},
						"cardHeight": map[string]any{"enum": cardHeights, "default": "row", "description": "row makes the cards in a row as tall as the tallest, content each as tall as its own content"},
						"empty":      map[string]any{"enum": empties, "description": "Whether this layout's tabs and cards with nothing for the entity show; overrides entityPage.empty"},
						"tabs":       list(entry(false), "Tabs after Overview, in order: a ref, or {ref, title, empty}"),
						"cards": list(map[string]any{"anyOf": []any{entry(true),
							map[string]any{"type": "array", "minItems": 1, "maxItems": maxRow, "items": entry(true)}}},
							"Overview cards, in order: a ref, {ref, width, height, tone, title, empty}, {heading}, or a list of up to six cards sharing a row of their own"),
						"others": map[string]any{"enum": []string{"append", "hide"}, "default": "append",
							"description": "Tabs and cards the layout does not list: append shows them after the listed ones, so a new plugin's appear; hide leaves them out"},
						"hide": list(ref("A tab or card, <plugin>/<id> or <plugin>/*"), "Tabs and cards never to show; a hidden tab's page is not found"),
					},
				},
			},
			"tones": map[string]any{
				"type": "array", "maxItems": maxLayouts, "default": []any{},
				"description": "The first tone whose match selects an entity colours its pages",
				"items": map[string]any{
					"type": "object", "additionalProperties": false, "required": []string{"name", "tone"},
					"properties": map[string]any{
						"name":   str(layoutNameRE.String(), "The rule's name, in messages"),
						"match":  match("The entities this tone colours; unset, every entity"),
						"tone":   map[string]any{"enum": tones, "description": "Colours a line over the entity's header, the current tab, the badge and the banner"},
						"bar":    map[string]any{"type": "boolean", "default": false, "description": "Paints the site's top bar in the tone instead of the line"},
						"badge":  text(maxBadge, "Plain text badge in the tone beside the entity's kind and lifecycle, saying why the page is coloured, such as env: prod"),
						"banner": text(maxBanner, "Plain text notice under the entity's title, in the tone"),
					},
				},
			},
		},
	}
}()
