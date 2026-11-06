package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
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
		{Ref: "catalog/related", Title: "Relations", Width: widthFull},
		{Ref: "catalog/spec", Title: "Spec", Width: widthFull},
	}
	builtinTabs = []item{
		{Ref: "catalog/relations", Title: "Relations"},
		{Ref: "catalog/dependencies", Title: "Dependencies"},
	}
)

// cardsBefore is how many of builtinCards come before the extensions' cards
// by default: Metadata first, the catalog's long sections last.
const cardsBefore = 1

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
// matches when any of its values does. Owners and Systems hold full refs
// once checkLayouts has read them.
type layoutMatch struct {
	extensionMatch
	Namespaces []string          `json:"namespaces"`
	Lifecycles []string          `json:"lifecycles"`
	Tags       []string          `json:"tags"`
	Labels     map[string]string `json:"labels"`
	Owners     []string          `json:"owners"`
	Systems    []string          `json:"systems"`
}

// matches reports whether m selects e. e is the entity as the catalog has
// it, not as one user may see it, so a layout is the same for everyone. Every
// value may be a glob (see glob); kinds and lifecycles are compared in any
// case.
func (m *layoutMatch) matches(e *Entity) bool {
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
	return inFold(m.Kinds, e.Kind) && in(m.Types, specString(e, "type")) &&
		in(m.Namespaces, e.Metadata.Namespace) && inFold(m.Lifecycles, specString(e, "lifecycle")) && tagged &&
		keyed(m.Labels, e.Metadata.Labels) && keyed(m.Annotations, e.Metadata.Annotations) &&
		related("ownedBy", m.Owners) && related("partOf", m.Systems)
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
	return everything(m.extensionMatch) && len(m.Namespaces) == 0 && len(m.Lifecycles) == 0 && len(m.Tags) == 0 &&
		len(m.Labels) == 0 && len(m.Owners) == 0 && len(m.Systems) == 0
}

// layoutItem is one entry of a layout's tabs or cards: a ref, written alone
// or with a width and title, or a heading that starts a row of cards.
type layoutItem struct {
	Ref     string `json:"ref"`
	Width    string `json:"width"`
	Height  string `json:"height"`
	Tone    string `json:"tone"`
	Title   string `json:"title"`
	Heading string `json:"heading"`
}

func (it *layoutItem) UnmarshalJSON(b []byte) error {
	if s := bytes.TrimSpace(b); len(s) > 0 && s[0] == '"' {
		return json.Unmarshal(b, &it.Ref)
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
		if err := l.Match.readRefs(where); err != nil {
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

// readRefs turns the match's owners and systems into full refs.
func (m *layoutMatch) readRefs(where string) error {
	for _, f := range []struct {
		name, defKind string
		refs          []string
	}{{"owners", "group", m.Owners}, {"systems", "system", m.Systems}} {
		for j, s := range f.refs {
			ref, err := refPattern(s, f.defKind)
			if err != nil {
				return fmt.Errorf("%s.match.%s: %v", where, f.name, err)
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
		return "", fmt.Errorf("invalid ref %q: %s", s, errBadRefFmt)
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
		if err := r.Match.readRefs(where); err != nil {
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

func everything(m extensionMatch) bool {
	return len(m.Kinds) == 0 && len(m.Types) == 0 && len(m.Annotations) == 0
}

func checkItems(where string, items []layoutItem, builtins []item, cards bool) error {
	if len(items) > maxLayoutItems {
		return fmt.Errorf("%s: at most %d entries", where, maxLayoutItems)
	}
	seen := map[string]bool{}
	for _, it := range items {
		if it.Heading != "" {
			if !cards {
				return fmt.Errorf("%s: tabs have no headings", where)
			}
			if it.Ref != "" || it.Width != "" || it.Height != "" || it.Tone != "" || it.Title != "" {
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
// an extension's. Heading set makes it the heading of a row of cards. Fill
// is how many columns a fill card takes, on a tablet's two and on a wide
// screen's six (see fillRows).
type item struct {
	Ref, Title, Width, Height, Tone, Heading string
	Fill                                     [2]int
	Ext                                      *extension
}

// Is reports whether the item is the catalog's own ref; for templates.
func (it item) Is(ref string) bool { return it.Ref == ref }

// arrange orders the available items (in their default order) as entries
// say. Listed items come first, in the order listed, with the width (else
// cardWidth, when set) and title given; with others "hide" the rest are left out, otherwise they follow in
// their default order. Hidden ones never show. A heading is kept only when a
// card follows it before the next heading.
func arrange(available []item, entries []layoutItem, others, cardWidth string, hide []string) []item {
	hidden := func(ref string) bool {
		return slices.ContainsFunc(hide, func(p string) bool { return covers(p, ref) })
	}
	explicit := map[string]bool{}
	for _, en := range entries {
		if en.Heading == "" && !wildcard(en.Ref) {
			explicit[en.Ref] = true
		}
	}
	used := map[string]bool{}
	var out []item
	place := func(it item, en layoutItem) {
		used[it.Ref] = true
		switch {
		case en.Width != "":
			it.Width = en.Width
		case cardWidth != "":
			it.Width = cardWidth
		}
		it.Height, it.Tone = en.Height, en.Tone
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
	for _, en := range entries {
		switch {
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

// defaultItems are the page's tabs and cards in their default order: the
// catalog's own, then the extensions' in provider order, except for the
// catalog's long cards, which come last.
func defaultItems(exts []*extension) (tabs, cards []item) {
	tabs = slices.Clone(builtinTabs)
	cards = slices.Clone(builtinCards[:cardsBefore])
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
	return tabs, append(cards, builtinCards[cardsBefore:]...)
}

// pageItems are e's tabs and cards as the layout for e arranges them, and
// that layout (the zero one when none selects e). match is e as the catalog
// has it, which layouts select by.
func pageItems(ls []pageLayout, match *Entity, exts []*extension) (tabs, cards []item, l pageLayout) {
	tabs, cards = defaultItems(exts)
	if p := layoutFor(ls, match); p != nil {
		l = *p
		tabs, cards = arrange(tabs, l.Tabs, l.Others, "", l.Hide), arrange(cards, l.Cards, l.Others, l.CardWidth, l.Hide)
	}
	fillRows(cards)
	if l.CardHeight == "" {
		l.CardHeight = "row"
	}
	return tabs, cards, l
}

// fillRows sets how many columns each fill card takes: what the cards before
// it in its row leave, or the whole row when it starts one. Cards are placed
// as the grid places them: in order, a card that does not fit in what is
// left of a row starting the next, a heading taking a row of its own.
func fillRows(cards []item) {
	cols := [2]int{2, 6} // a tablet's, a wide screen's
	spans := map[string][2]int{widthSmall: {1, 2}, widthMedium: {1, 3}, widthLarge: {2, 4}, widthFull: {2, 6}}
	var used [2]int
	for i := range cards {
		c := &cards[i]
		for k, n := range cols {
			if c.Heading != "" {
				used[k] = 0
				continue
			}
			span := spans[c.Width][k]
			if c.Width == widthFill {
				span = n - used[k]
				c.Fill[k] = span
			}
			if used[k]+span > n {
				used[k] = 0
			}
			used[k] = (used[k] + span) % n
		}
	}
}

// entityPageSchema is the config's entityPage in the manifest's
// configSchema. checkLayouts checks what it cannot: catalog refs, names and
// refs used twice, unreachable layouts.
var entityPageSchema = func() map[string]any {
	str := func(pattern string) map[string]any { return map[string]any{"type": "string", "pattern": pattern} }
	ref := str(itemRefRE.String())
	text := func(n int) map[string]any { return map[string]any{"type": "string", "minLength": 1, "maxLength": n} }
	// An entry is a ref, or an object (pattern applies to strings only,
	// properties to objects only).
	entry := func(cards bool) map[string]any {
		props := map[string]any{"ref": ref, "title": text(maxTitle)}
		if cards {
			props["width"] = map[string]any{"enum": cardWidths}
			props["height"] = map[string]any{"enum": cardHeights}
			props["tone"] = map[string]any{"enum": tones}
			props["heading"] = text(maxHeading)
		}
		return map[string]any{"type": []string{"string", "object"}, "pattern": itemRefRE.String(),
			"minProperties": 1, "additionalProperties": false, "properties": props}
	}
	strs := map[string]any{"type": "array", "items": map[string]any{"type": "string"}}
	keyed := map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}}
	match := map[string]any{
		"type": "object", "additionalProperties": false,
		"properties": map[string]any{
			"kinds": strs, "types": strs, "namespaces": strs, "lifecycles": strs, "tags": strs,
			"owners": strs, "systems": strs, "annotations": keyed, "labels": keyed,
		},
	}
	list := func(items map[string]any) map[string]any {
		return map[string]any{"type": "array", "maxItems": maxLayoutItems, "items": items}
	}
	return map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"description":          "How entity pages arrange their tabs and Overview cards, and their tones",
		"properties": map[string]any{
			"layouts": map[string]any{
				"type": "array", "maxItems": maxLayouts, "default": []any{},
				"description": "The first layout whose match selects an entity arranges its page",
				"items": map[string]any{
					"type": "object", "additionalProperties": false, "required": []string{"name"},
					"properties": map[string]any{
						"name":       str(layoutNameRE.String()),
						"extends":    str(layoutNameRE.String()),
						"match":      match,
						"cardWidth":  map[string]any{"enum": cardWidths},
						"cardHeight": map[string]any{"enum": cardHeights, "default": "row"},
						"tabs":       list(entry(false)),
						"cards":      list(entry(true)),
						"others":     map[string]any{"enum": []string{"append", "hide"}, "default": "append"},
						"hide":       list(ref),
					},
				},
			},
			"tones": map[string]any{
				"type": "array", "maxItems": maxLayouts, "default": []any{},
				"description": "The first tone whose match selects an entity colours its pages",
				"items": map[string]any{
					"type": "object", "additionalProperties": false, "required": []string{"name", "tone"},
					"properties": map[string]any{
						"name":   str(layoutNameRE.String()),
						"match":  match,
						"tone":   map[string]any{"enum": tones},
						"bar":    map[string]any{"type": "boolean", "default": false},
						"badge":  text(maxBadge),
						"banner": text(maxBanner),
					},
				},
			},
		},
	}
}()
