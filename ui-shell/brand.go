package main

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"unicode/utf8"
)

// Branding from config: a logo and favicon served next to kit.css, and token
// overrides and an extra stylesheet baked into kit.css. Files named in the config are read when the config is applied, so a
// changed file needs a new config push (or a restart) to show.

const (
	maxTokenValue = 200       // characters in one styles value
	maxCSSBytes   = 256 << 10 // the css file
)

// tokens are the kit.css custom properties that styles may set, named without
// the --k- prefix. The --k-shell-* geometry is left out: shell.js and kit.css's
// placeholder rules must change it together.
var tokens = []string{
	"bg", "fg", "muted", "line", "soft", "surface", "primary", "primary-fg",
	"secondary", "secondary-fg", "header-bg", "header-fg", "danger", "danger-fg", "ok", "warning", "info",
	"shadow", "radius", "gap", "font", "mono", "logo-height",
}

// tokenDescriptions says what each token styles, for the configSchema; see
// docs/branding.md for the defaults.
var tokenDescriptions = map[string]string{
	"bg":           "Page background",
	"fg":           "Text",
	"muted":        "Secondary text, table headings",
	"line":         "Borders and rules",
	"soft":         "Hover and code backgrounds",
	"surface":      "Cards, inputs, menus",
	"primary":      "Links, buttons, focus rings, the current nav item",
	"primary-fg":   "Text on the primary colour",
	"secondary":    "Secondary buttons, badges, the user menu's group chips, the current tab's underline",
	"secondary-fg": "Text on the secondary colour",
	"header-bg":    "Top bar background and its bottom border",
	"header-fg":    "Text, icons and focus rings in the top bar",
	"danger":       "Errors, danger buttons",
	"danger-fg":    "Text on danger buttons",
	"ok":           "Success toasts, the ok tone",
	"warning":      "The warning tone",
	"info":         "The info tone",
	"shadow":       "Shadow of cards and secondary buttons, a CSS box-shadow",
	"radius":       "Corners of cards, inputs, buttons and menus, a CSS length",
	"gap":          "Space below blocks and between grid cards, a CSS length",
	"font":         "Text font, a CSS font-family list",
	"mono":         "Code font, a CSS font-family list",
	"logo-height":  "Height of the logo in the top bar, a CSS length",
}

// styles holds token overrides: base for both themes, light and dark for one.
type styles struct {
	Base  map[string]string `json:"base"`
	Light map[string]string `json:"light"`
	Dark  map[string]string `json:"dark"`
}

func (s styles) empty() bool { return len(s.Base)+len(s.Light)+len(s.Dark) == 0 }

func (s styles) validate() error {
	for _, sec := range []struct {
		name string
		m    map[string]string
	}{{"base", s.Base}, {"light", s.Light}, {"dark", s.Dark}} {
		for _, k := range sortedKeys(sec.m) {
			if !slices.Contains(tokens, k) {
				return fmt.Errorf("invalid config: styles.%s: unknown token %q; valid tokens: %s", sec.name, k, strings.Join(tokens, ", "))
			}
			if err := checkTokenValue(sec.m[k]); err != nil {
				return fmt.Errorf("invalid config: styles.%s.%s: %v", sec.name, k, err)
			}
		}
	}
	return nil
}

// checkTokenValue accepts a value that stays inside one declaration: it can
// neither end it (";", "}", an open bracket or quote swallowing what follows)
// nor fetch anything, import or comment out the rest of the stylesheet.
func checkTokenValue(v string) error {
	if strings.TrimSpace(v) == "" {
		return fmt.Errorf("value is empty")
	}
	if !utf8.ValidString(v) {
		return fmt.Errorf("value is not valid UTF-8")
	}
	if utf8.RuneCountInString(v) > maxTokenValue {
		return fmt.Errorf("value is longer than %d characters", maxTokenValue)
	}
	for _, r := range v {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("value contains a control character or line break")
		}
		if strings.ContainsRune(";{}<>\\!@", r) {
			return fmt.Errorf("value may not contain %q", r)
		}
	}
	lower := strings.ToLower(v)
	for _, bad := range []string{"/*", "*/", "url(", "src(", "image-set(", "expression("} {
		if strings.Contains(lower, bad) {
			return fmt.Errorf("value may not contain %q", bad)
		}
	}
	// Quotes and brackets must close within the value.
	var stack []rune
	var quote rune
	for _, r := range v {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			}
		case r == '"' || r == '\'':
			quote = r
		case r == '(' || r == '[':
			stack = append(stack, r)
		case r == ')' || r == ']':
			open := map[rune]rune{')': '(', ']': '['}[r]
			if len(stack) == 0 || stack[len(stack)-1] != open {
				return fmt.Errorf("value has an unmatched %q", r)
			}
			stack = stack[:len(stack)-1]
		}
	}
	if quote != 0 {
		return fmt.Errorf("value has an unclosed quote")
	}
	if len(stack) > 0 {
		return fmt.Errorf("value has an unclosed %q", stack[len(stack)-1])
	}
	return nil
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// tokenCSS renders the overrides as rules that go after kit.css's own, under
// a comment naming the config key they come from (what). Each
// selector has the specificity of kit.css's dark rules (0,2,0), so a later
// rule wins: base beats the default dark values too, and light and dark beat
// base. Light and dark each cover both ways a theme is chosen, the system
// setting (unless <html data-theme> picks the other) and data-theme itself,
// exactly like kit.css's dark rules.
func tokenCSS(what string, s styles) string {
	if s.empty() {
		return ""
	}
	decls := func(m map[string]string, indent string) string {
		var b strings.Builder
		for _, k := range sortedKeys(m) {
			fmt.Fprintf(&b, "%s--k-%s: %s;\n", indent, k, strings.TrimSpace(m[k]))
			if k == "warning" { // their colour, not the default fill's yellow
				fmt.Fprintf(&b, "%s--k-warning-fill: var(--k-warning);\n", indent)
			}
		}
		return b.String()
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\n/* ---- branding: %s ---- */\n", what)
	if len(s.Base) > 0 {
		fmt.Fprintf(&b, "\n:root:root {\n%s}\n", decls(s.Base, "  "))
	}
	for _, th := range []struct {
		name, other string
		m           map[string]string
	}{{"light", "dark", s.Light}, {"dark", "light", s.Dark}} {
		if len(th.m) == 0 {
			continue
		}
		fmt.Fprintf(&b, "\n@media (prefers-color-scheme: %s) {\n  :root:not([data-theme=\"%s\"]) {\n%s  }\n}\n", th.name, th.other, decls(th.m, "    "))
		fmt.Fprintf(&b, "\n:root[data-theme=\"%s\"] {\n%s}\n", th.name, decls(th.m, "  "))
	}
	return b.String()
}

// readHostFile reads a file named in the config, up to max bytes. key names
// the config key in errors.
func readHostFile(key, path string, max int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("invalid config: %s: %v", key, err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("invalid config: %s: %v", key, err)
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("invalid config: %s: %s is not a regular file", key, path)
	}
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, fmt.Errorf("invalid config: %s: %v", key, err)
	}
	if int64(len(b)) > max {
		return nil, fmt.Errorf("invalid config: %s: %s is larger than %d KiB", key, path, max>>10)
	}
	if len(b) == 0 {
		return nil, fmt.Errorf("invalid config: %s: %s is empty", key, path)
	}
	return b, nil
}

// readCSS reads the css file: UTF-8 text, appended to kit.css as is.
func readCSS(path string) ([]byte, error) {
	b, err := readHostFile("css", path, maxCSSBytes)
	if err != nil {
		return nil, err
	}
	if !utf8.Valid(b) || slices.Contains(b, 0) {
		return nil, fmt.Errorf("invalid config: css: %s is not UTF-8 text", path)
	}
	return b, nil
}

// stylesSchema is the manifest's JSON Schema for styles.
func stylesSchema() map[string]any {
	props := map[string]any{}
	for _, t := range tokens {
		props[t] = map[string]any{"type": "string", "minLength": 1, "maxLength": maxTokenValue,
			"description": tokenDescriptions[t] + " (--k-" + t + ")"}
	}
	section := func(desc string) map[string]any {
		return map[string]any{"type": "object", "additionalProperties": false, "properties": props, "description": desc}
	}
	return map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"description":          "kit.css token overrides, keyed by token name without the --k- prefix",
		"properties": map[string]any{
			"base":  section("Tokens for both themes"),
			"light": section("Tokens for the light theme; win over base"),
			"dark":  section("Tokens for the dark theme; win over base"),
		},
	}
}

const maxImageBytes = 512 << 10 // logo, logoDark and favicon files

// brandImage is a logo or favicon read from the host.
type brandImage struct {
	body        []byte
	contentType string
}

// readImage reads an image file named in the config and checks its type from
// its content: SVG, PNG or WebP, and ICO too when ico is set (favicons).
func readImage(key, path string, ico bool) (*brandImage, error) {
	b, err := readHostFile(key, path, maxImageBytes)
	if err != nil {
		return nil, err
	}
	ct, err := sniffImage(b, ico)
	if err != nil {
		return nil, fmt.Errorf("invalid config: %s: %s: %v", key, path, err)
	}
	return &brandImage{body: b, contentType: ct}, nil
}

func sniffImage(b []byte, ico bool) (string, error) {
	switch {
	case bytes.HasPrefix(b, []byte("\x89PNG\r\n\x1a\n")):
		return "image/png", nil
	case len(b) >= 12 && string(b[:4]) == "RIFF" && string(b[8:12]) == "WEBP":
		return "image/webp", nil
	case ico && bytes.HasPrefix(b, []byte("\x00\x00\x01\x00")):
		return "image/x-icon", nil
	case bytes.HasPrefix(bytes.TrimLeft(bytes.TrimPrefix(b, []byte("\xef\xbb\xbf")), " \t\r\n"), []byte("<")):
		if err := checkSVG(b); err != nil {
			return "", err
		}
		return "image/svg+xml", nil
	}
	if ico {
		return "", errors.New("not an SVG, PNG, WebP or ICO image")
	}
	return "", errors.New("not an SVG, PNG or WebP image")
}

// svgBanned are elements that run code or embed other documents.
var svgBanned = []string{"script", "foreignobject", "iframe", "embed", "object", "handler", "listener"}

// checkSVG accepts a well-formed SVG document that runs no code and loads
// nothing: no scripts, event handler attributes or javascript: values, no
// links or url() other than to fragments of itself (and data:image for
// embedded bitmaps), no stylesheet imports and no entity declarations. Pages
// show the logo with <img>, where none of this would run anyway; the check is
// for someone opening the file's URL directly, since core passes no CSP
// header for public files.
func checkSVG(b []byte) error {
	if !utf8.Valid(b) {
		return errors.New("SVG is not UTF-8 text")
	}
	d := xml.NewDecoder(bytes.NewReader(b))
	d.Strict = true
	root, style := false, 0
	for {
		tok, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("SVG is not well-formed XML: %v", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			name := strings.ToLower(t.Name.Local)
			if !root {
				if name != "svg" {
					return fmt.Errorf("root element is <%s>, not <svg>", t.Name.Local)
				}
				root = true
			}
			if slices.Contains(svgBanned, name) {
				return fmt.Errorf("SVG contains <%s>", t.Name.Local)
			}
			if name == "style" {
				style++
			}
			for _, a := range t.Attr {
				if err := checkSVGAttr(a); err != nil {
					return err
				}
			}
		case xml.EndElement:
			if strings.EqualFold(t.Name.Local, "style") && style > 0 {
				style--
			}
		case xml.CharData:
			if style > 0 {
				if err := checkSVGStyle(string(t)); err != nil {
					return err
				}
			}
		case xml.Directive:
			if bytes.Contains(bytes.ToUpper(t), []byte("ENTITY")) {
				return errors.New("SVG declares entities")
			}
		case xml.ProcInst:
			if t.Target != "xml" {
				return fmt.Errorf("SVG has a <?%s?> instruction", t.Target)
			}
		}
	}
	if !root {
		return errors.New("SVG has no <svg> element")
	}
	return nil
}

func checkSVGAttr(a xml.Attr) error {
	name := strings.ToLower(a.Name.Local)
	if strings.HasPrefix(name, "on") {
		return fmt.Errorf("SVG has an event handler attribute %s", a.Name.Local)
	}
	v := strings.ToLower(strings.Join(strings.Fields(a.Value), ""))
	for _, bad := range []string{"javascript:", "vbscript:", "data:text", "data:application"} {
		if strings.Contains(v, bad) {
			return fmt.Errorf("SVG attribute %s contains %q", a.Name.Local, bad)
		}
	}
	if name == "href" && !strings.HasPrefix(v, "#") && !strings.HasPrefix(v, "data:image/") {
		return fmt.Errorf("SVG links to %q; only #fragments and data:image are allowed", a.Value)
	}
	return checkSVGStyle(v)
}

// checkSVGStyle rejects CSS (a <style> element or an attribute value) that
// imports or loads anything but a fragment of the SVG itself.
func checkSVGStyle(css string) error {
	v := strings.ToLower(strings.Join(strings.Fields(css), ""))
	if strings.Contains(v, "@import") || strings.Contains(v, "expression(") || strings.Contains(v, "javascript:") {
		return errors.New("SVG style imports or runs code")
	}
	for rest := v; ; {
		i := strings.Index(rest, "url(")
		if i < 0 {
			return nil
		}
		rest = strings.TrimLeft(rest[i+len("url("):], `"'`)
		if !strings.HasPrefix(rest, "#") {
			return errors.New("SVG style has a url() that is not a #fragment")
		}
	}
}
