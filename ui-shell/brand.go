package main

import (
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"unicode/utf8"
)

// Branding from config: token overrides and an extra stylesheet baked into
// kit.css. Files named in the config are read when the config is applied, so a
// changed file needs a new config push (or a restart) to show.

const (
	maxTokenValue = 200       // characters in one styles value
	maxCSSBytes   = 256 << 10 // the css file
)

// tokens are the kit.css custom properties that styles may set, named without
// the --k- prefix. The --k-shell-* geometry is left out: shell.js and kit.css's
// placeholder rules must change it together.
var tokens = []string{
	"bg", "fg", "muted", "line", "soft", "surface", "accent", "accent-fg", "danger", "ok",
	"shadow", "radius", "gap", "font", "mono",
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

// tokenCSS renders the overrides as rules that go after kit.css's own. Each
// selector has the specificity of kit.css's dark rules (0,2,0), so a later
// rule wins: base beats the default dark values too, and light and dark beat
// base. Light and dark each cover both ways a theme is chosen, the system
// setting (unless <html data-theme> picks the other) and data-theme itself,
// exactly like kit.css's dark rules.
func tokenCSS(s styles) string {
	if s.empty() {
		return ""
	}
	decls := func(m map[string]string, indent string) string {
		var b strings.Builder
		for _, k := range sortedKeys(m) {
			fmt.Fprintf(&b, "%s--k-%s: %s;\n", indent, k, strings.TrimSpace(m[k]))
		}
		return b.String()
	}
	var b strings.Builder
	b.WriteString("\n/* ---- branding: token overrides from the ui-shell config (styles) ---- */\n")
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
		props[t] = map[string]any{"type": "string", "minLength": 1, "maxLength": maxTokenValue}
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
