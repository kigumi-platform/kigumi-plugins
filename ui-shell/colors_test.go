package main

import (
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func TestColorsValidation(t *testing.T) {
	c, err := parseConfig([]byte(`{"colors":{"primary":"#AbCdEf","secondary":"#F90","header":"#0b3d2e"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if c.Colors != (colors{Primary: "#abcdef", Secondary: "#ff9900", Header: "#0b3d2e"}) {
		t.Errorf("normalized: %+v", c.Colors)
	}
	bad := map[string]string{
		`{"accent":"#2457c5"}`:                  `unknown field "accent"`,
		`{"colors":{"accent":"#2457c5"}}`:       `unknown field "accent"`,
		`{"colors":{"primary":"red"}}`:          `colors.primary must be a hex colour`,
		`{"colors":{"primary":"2457c5"}}`:       `colors.primary must be a hex colour`,
		`{"colors":{"secondary":"#12345"}}`:     `colors.secondary must be a hex colour`,
		`{"colors":{"secondary":"#1234"}}`:      `colors.secondary must be a hex colour`,
		`{"colors":{"header":"#12345g"}}`:       `colors.header must be a hex colour`,
		`{"colors":{"header":"#123456 "}}`:      `colors.header must be a hex colour`,
		`{"colors":{"header":"#123456;x:y"}}`:   `colors.header must be a hex colour`,
		`{"colors":{"header":5}}`:               `cannot unmarshal`,
		`{"styles":{"base":{"accent":"#fff"}}}`: `styles.base: unknown token "accent"`,
	}
	for b, want := range bad {
		_, err := parseConfig([]byte(b))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: error %v, want %q", b, err, want)
		}
	}
}

func TestTextOnPicksByContrast(t *testing.T) {
	cases := map[string]string{
		"#ffffff": onLight, "#f59e0b": onLight, "#fde047": onLight, "#a7f3d0": onLight,
		"#000000": onDark, "#0b3d2e": onDark, "#0b6e4f": onDark, "#2457c5": onDark, "#c2410c": onDark,
	}
	for hex, want := range cases {
		if got := textOn(parseHex(hex)); got != want {
			t.Errorf("text on %s = %s, want %s", hex, got, want)
		}
	}
	// The defaults in kit.css follow the same rule: white on the light
	// primary, near-black on its dark mix.
	p := parseHex(defaultPrimary)
	if textOn(p) != "#ffffff" || textOn(darkVariant(p)) != "#0c0c0e" {
		t.Error("derived text differs from kit.css's defaults for the default primary")
	}
}

// The top bar's badges choose black or white text by the lightness of their
// colour. In both themes it has to be readable (WCAG AA) on every tone.
func TestBadgeTextIsReadable(t *testing.T) {
	shell, err := os.ReadFile("web/shell.js")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`color: oklch\(from var\(--fill\) clamp\(0, \(([0-9.]+) - l\) \* 1000, 1\) 0 0\)`).FindSubmatch(shell)
	if m == nil {
		t.Fatal("shell.js has no text colour from the badge's --fill")
	}
	from, _ := strconv.ParseFloat(string(m[1]), 64)
	kit, err := os.ReadFile("web/kit.css")
	if err != nil {
		t.Fatal(err)
	}
	tones := regexp.MustCompile(`--k-(danger|warning|warning-fill|ok|info|muted): (#[0-9a-f]{6});`).FindAllSubmatch(kit, -1)
	if len(tones) < 11 {
		t.Fatalf("%d tones in kit.css, want 5 in each theme and the light fill", len(tones))
	}
	for _, tone := range tones {
		bg, text := parseHex(string(tone[2])), "#000000"
		if toOklab(bg)[0] < from {
			text = "#ffffff"
		}
		if c := contrast(bg, parseHex(text)); c < 4.5 {
			t.Errorf("%s on %s %s: contrast %.1f, want 4.5", text, tone[1], tone[2], c)
		}
	}
}

func TestDarkVariant(t *testing.T) {
	near := func(a, b rgb) bool {
		for i := range a {
			if math.Abs(a[i]-b[i]) > 0.005 {
				return false
			}
		}
		return true
	}
	if got := darkVariant(rgb{1, 1, 1}); !near(got, rgb{1, 1, 1}) {
		t.Errorf("white: %v", got)
	}
	// oklab L 0.3 is sRGB 0.179 (#2e2e2e), what browsers give for
	// color-mix(in oklab, black 70%, white).
	if got := darkVariant(rgb{0, 0, 0}); !near(got, rgb{0.179, 0.179, 0.179}) {
		t.Errorf("black: %v", got)
	}
	// Lighter than the colour, and the round trip through oklab is exact.
	for _, hex := range []string{"#2457c5", "#0b6e4f", "#f59e0b"} {
		c := parseHex(hex)
		if luminance(darkVariant(c)) <= luminance(c) {
			t.Errorf("%s: dark variant not lighter", hex)
		}
		if got := fromOklab(toOklab(c)); !near(got, c) {
			t.Errorf("%s: oklab round trip %v", hex, got)
		}
	}
}

func renderCSS(t *testing.T, raw string) string {
	t.Helper()
	c, err := parseConfig([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	set, err := render(c)
	if err != nil {
		t.Fatal(err)
	}
	return string((*set)["kit.css"].body)
}

func TestColorsInKitCSS(t *testing.T) {
	css := renderCSS(t, `{"colors":{"primary":"#0b6e4f","secondary":"#f59e0b","header":"#0b3d2e"}}`)
	if !strings.Contains(css, "--k-primary: #0b6e4f; --k-primary-src: #0b6e4f;") {
		t.Error("primary line not filled")
	}
	at := strings.Index(css, "/* ---- branding: tokens derived from the ui-shell config (colors)")
	if at < 0 || at < strings.LastIndex(css, `:root[data-theme="dark"] {`+"\n  --k-bg: #0c0c0e;") {
		t.Fatalf("colors block missing or before the defaults:\n%s", css)
	}
	tail := css[at:]
	if got := block(tail, ":root:root {"); !strings.Contains(got, "--k-header-bg: #0b3d2e;") || !strings.Contains(got, "--k-header-fg: #ffffff;") {
		t.Errorf("base block: %q", got)
	}
	for _, head := range []string{"@media (prefers-color-scheme: light) {", `:root[data-theme="light"] {`} {
		got := block(tail, head)
		for _, want := range []string{"--k-primary-fg: #ffffff;", "--k-secondary: #f59e0b;", "--k-secondary-fg: #0c0c0e;"} {
			if !strings.Contains(got, want) {
				t.Errorf("%s lacks %s: %q", head, want, got)
			}
		}
	}
	for _, head := range []string{"@media (prefers-color-scheme: dark) {", `:root[data-theme="dark"] {`} {
		got := block(tail, head)
		for _, want := range []string{"--k-primary-fg: #0c0c0e;", "--k-secondary: color-mix(in oklab, #f59e0b 70%, white);", "--k-secondary-fg: #0c0c0e;"} {
			if !strings.Contains(got, want) {
				t.Errorf("%s lacks %s: %q", head, want, got)
			}
		}
		if strings.Contains(got, "header") {
			t.Errorf("%s sets the header; it is the same in both themes: %q", head, got)
		}
	}

	// A light header gets dark text; only the set colours are emitted.
	css = renderCSS(t, `{"colors":{"header":"#fde047"}}`)
	tail = css[strings.Index(css, "/* ---- branding"):]
	if !strings.Contains(tail, "--k-header-fg: #0c0c0e;") || strings.Contains(tail, "prefers-color-scheme") || strings.Contains(tail, "secondary") {
		t.Errorf("header only:\n%s", tail)
	}
}

func TestStylesWinOverColors(t *testing.T) {
	css := renderCSS(t, `{"colors":{"primary":"#0b6e4f","secondary":"#f59e0b"},
		"styles":{"base":{"secondary-fg":"#111111"},"dark":{"primary":"#34d399","secondary":"#b45309"}},
		"css":`+writeFile(t, "x.css", []byte(":root { --k-primary: red; }\n"))+`}`)
	colorsAt := strings.Index(css, "(colors) ---- */")
	stylesAt := strings.Index(css, "(styles) ---- */")
	cssAt := strings.Index(css, "(css) ---- */")
	if colorsAt < 0 || stylesAt < colorsAt || cssAt < stylesAt {
		t.Fatalf("order colors %d, styles %d, css %d", colorsAt, stylesAt, cssAt)
	}
	// Every rule in both sections has the same specificity, so the later
	// styles rules win in the theme they name.
	styles := css[stylesAt:cssAt]
	for _, head := range []string{"@media (prefers-color-scheme: dark) {", `:root[data-theme="dark"] {`} {
		if got := block(styles, head); !strings.Contains(got, "--k-primary: #34d399;") || !strings.Contains(got, "--k-secondary: #b45309;") {
			t.Errorf("styles %s: %q", head, got)
		}
	}
	if got := block(styles, ":root:root {"); !strings.Contains(got, "--k-secondary-fg: #111111;") {
		t.Errorf("styles base: %q", got)
	}
	if got := block(styles, `:root[data-theme="light"] {`); got != "" {
		t.Errorf("styles has no light section, got %q", got)
	}
}

func TestColorsChangeETag(t *testing.T) {
	etag := func(raw string) string {
		c, err := parseConfig([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		set, err := render(c)
		if err != nil {
			t.Fatal(err)
		}
		return (*set)["kit.css"].etag
	}
	base := etag(`{}`)
	if etag(`{"colors":{}}`) != base {
		t.Error("empty colors changed kit.css")
	}
	seen := map[string]string{base: "{}"}
	for _, raw := range []string{
		`{"colors":{"primary":"#0b6e4f"}}`, `{"colors":{"secondary":"#0b6e4f"}}`,
		`{"colors":{"header":"#0b6e4f"}}`, `{"colors":{"header":"#0b6e50"}}`,
	} {
		e := etag(raw)
		if prev, ok := seen[e]; ok {
			t.Errorf("%s has the etag of %s", raw, prev)
		}
		seen[e] = raw
	}
}
