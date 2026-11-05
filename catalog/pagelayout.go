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
// size. The catalog's own sections are tabs and cards like the extensions'
// ("catalog/<id>"), so a layout places both. Layouts only arrange what the
// user may see: an extension of a plugin the user may not access, or whose
// plugin is down, is left out wherever a layout puts it.

// Card sizes, the share of a row a card takes on a wide screen.
const (
	sizeSmall  = "small"  // a third
	sizeMedium = "medium" // a half
	sizeLarge  = "large"  // two thirds
	sizeFull   = "full"   // the whole row
)

var cardSizes = []string{sizeSmall, sizeMedium, sizeLarge, sizeFull}

// The catalog's own cards and tabs, in their default order and size.
var (
	builtinCards = []item{
		{Ref: "catalog/metadata", Title: "Metadata", Size: sizeMedium},
		{Ref: "catalog/related", Title: "Relations", Size: sizeFull},
		{Ref: "catalog/spec", Title: "Spec", Size: sizeFull},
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

// pageLayout arranges the pages of the entities its Match selects.
type pageLayout struct {
	Name   string         `json:"name"`
	Match  extensionMatch `json:"match"`
	Tabs   []layoutItem   `json:"tabs"`
	Cards  []layoutItem   `json:"cards"`
	Others string         `json:"others"` // "append" (default) or "hide"
	Hide   []string       `json:"hide"`
}

// layoutItem is one entry of a layout's tabs or cards: a ref, written alone
// or with a size and title, or a heading that starts a row of cards.
type layoutItem struct {
	Ref     string `json:"ref"`
	Size    string `json:"size"`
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

// checkLayouts says what is wrong with the configured layouts, or nil.
func checkLayouts(ls []pageLayout) error {
	if len(ls) > maxLayouts {
		return fmt.Errorf("at most %d layouts", maxLayouts)
	}
	names := map[string]bool{}
	for i, l := range ls {
		where := fmt.Sprintf("entityPage.layouts[%d]", i)
		if !layoutNameRE.MatchString(l.Name) {
			return fmt.Errorf("%s.name: want a name such as apis (lower-case letters, digits and hyphens)", where)
		}
		where = fmt.Sprintf("entityPage layout %s", l.Name)
		if names[l.Name] {
			return fmt.Errorf("%s: the name is used twice", where)
		}
		names[l.Name] = true
		if i > 0 && everything(ls[i-1].Match) {
			return fmt.Errorf("%s: can never be used, layout %s before it matches every entity", where, ls[i-1].Name)
		}
		if l.Others != "" && l.Others != "append" && l.Others != "hide" {
			return fmt.Errorf("%s.others: must be append or hide, got %q", where, l.Others)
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
			if it.Ref != "" || it.Size != "" || it.Title != "" {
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
		if it.Size != "" && (!cards || !slices.Contains(cardSizes, it.Size)) {
			if !cards {
				return fmt.Errorf("%s: %s: tabs have no size", where, it.Ref)
			}
			return fmt.Errorf("%s: %s: size must be small, medium, large or full, got %q", where, it.Ref, it.Size)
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
		if (&extension{Match: ls[i].Match}).matches(e) {
			return &ls[i]
		}
	}
	return nil
}

// item is a tab or card on the page: one of the catalog's own (Ext nil) or
// an extension's. Heading set makes it the heading of a row of cards.
type item struct {
	Ref, Title, Size, Heading string
	Ext                       *extension
}

// Is reports whether the item is the catalog's own ref; for templates.
func (it item) Is(ref string) bool { return it.Ref == ref }

// arrange orders the available items (in their default order) as entries
// say. Listed items come first, in the order listed, with the size and title
// given; with others "hide" the rest are left out, otherwise they follow in
// their default order. Hidden ones never show. A heading is kept only when a
// card follows it before the next heading.
func arrange(available []item, entries []layoutItem, others string, hide []string) []item {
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
		if en.Size != "" {
			it.Size = en.Size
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
		it.Size = x.Size
		if it.Size == "" {
			it.Size = sizeMedium
		}
		cards = append(cards, it)
	}
	return tabs, append(cards, builtinCards[cardsBefore:]...)
}

// pageItems are e's tabs and cards as the layout for e arranges them.
func pageItems(ls []pageLayout, e *Entity, exts []*extension) (tabs, cards []item) {
	tabs, cards = defaultItems(exts)
	l := layoutFor(ls, e)
	if l == nil {
		return tabs, cards
	}
	return arrange(tabs, l.Tabs, l.Others, l.Hide), arrange(cards, l.Cards, l.Others, l.Hide)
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
			props["size"] = map[string]any{"enum": cardSizes}
			props["heading"] = text(maxHeading)
		}
		return map[string]any{"type": []string{"string", "object"}, "pattern": itemRefRE.String(),
			"minProperties": 1, "additionalProperties": false, "properties": props}
	}
	list := func(items map[string]any) map[string]any {
		return map[string]any{"type": "array", "maxItems": maxLayoutItems, "items": items}
	}
	return map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"description":          "How entity pages arrange their tabs and Overview cards",
		"properties": map[string]any{
			"layouts": map[string]any{
				"type": "array", "maxItems": maxLayouts, "default": []any{},
				"description": "The first layout whose match selects an entity arranges its page",
				"items": map[string]any{
					"type": "object", "additionalProperties": false, "required": []string{"name"},
					"properties": map[string]any{
						"name": str(layoutNameRE.String()),
						"match": map[string]any{
							"type": "object", "additionalProperties": false,
							"properties": map[string]any{
								"kinds":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
								"types":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
								"annotations": map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}},
							},
						},
						"tabs":   list(entry(false)),
						"cards":  list(entry(true)),
						"others": map[string]any{"enum": []string{"append", "hide"}, "default": "append"},
						"hide":   list(ref),
					},
				},
			},
		},
	}
}()
