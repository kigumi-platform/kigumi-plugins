package main

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
)

// Brand colours from config. Each one sets a pair of kit.css tokens, the
// colour and the text drawn on it, for both themes:
//
//   - primary: the light theme uses it as given; the dark theme mixes it 70 %
//     with white in oklab, as kit.css's own dark rules do.
//   - secondary: the same derivation as primary.
//   - header: the same colour in both themes, since a brand bar keeps its
//     colour whatever the page's theme; styles.dark.header-bg can differ.
//
// The text colour on each is white or near-black, whichever has the higher
// WCAG contrast ratio against that theme's colour.

const (
	defaultPrimary = "#2457c5"
	onDark         = "#ffffff" // text on a dark colour
	onLight        = "#0c0c0e" // text on a light colour: kit.css's dark --k-bg
	darkMix        = 0.7       // share of the colour in the dark variant; the rest is white
)

// colors is the colors config key; empty fields are unset.
type colors struct {
	Primary   string `json:"primary"`
	Secondary string `json:"secondary"`
	Header    string `json:"header"`
}

// hexPattern matches a colour value, also in the manifest's JSON Schema.
const hexPattern = `^#([0-9a-fA-F]{3}|[0-9a-fA-F]{6})$`

var hexRe = regexp.MustCompile(hexPattern)

// normalize checks each set colour and rewrites it as lowercase #rrggbb.
func (c *colors) normalize() error {
	for _, f := range []struct {
		key string
		v   *string
	}{{"primary", &c.Primary}, {"secondary", &c.Secondary}, {"header", &c.Header}} {
		if *f.v == "" {
			continue
		}
		if !hexRe.MatchString(*f.v) {
			return fmt.Errorf("invalid config: colors.%s must be a hex colour like #2457c5 or #25c", f.key)
		}
		h := strings.ToLower((*f.v)[1:])
		if len(h) == 3 {
			h = string([]byte{h[0], h[0], h[1], h[1], h[2], h[2]})
		}
		*f.v = "#" + h
	}
	return nil
}

// rgb is an sRGB colour with channels in [0, 1].
type rgb [3]float64

// parseHex reads a normalized #rrggbb colour.
func parseHex(s string) rgb {
	var c rgb
	for i := range c {
		v, _ := strconv.ParseUint(s[1+2*i:3+2*i], 16, 8)
		c[i] = float64(v) / 255
	}
	return c
}

func toLinear(v float64) float64 {
	if v <= 0.04045 {
		return v / 12.92
	}
	return math.Pow((v+0.055)/1.055, 2.4)
}

func fromLinear(v float64) float64 {
	if v <= 0.0031308 {
		return v * 12.92
	}
	return 1.055*math.Pow(v, 1/2.4) - 0.055
}

// luminance is the WCAG relative luminance.
func luminance(c rgb) float64 {
	return 0.2126*toLinear(c[0]) + 0.7152*toLinear(c[1]) + 0.0722*toLinear(c[2])
}

// contrast is the WCAG contrast ratio of two colours, 1 to 21.
func contrast(a, b rgb) float64 {
	la, lb := luminance(a), luminance(b)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}

// textOn picks the text colour for a background: white or near-black,
// whichever contrasts more.
func textOn(bg rgb) string {
	if contrast(bg, parseHex(onDark)) >= contrast(bg, parseHex(onLight)) {
		return onDark
	}
	return onLight
}

// oklab conversions (Björn Ottosson's matrices, as CSS Color 4 uses).
func toOklab(c rgb) [3]float64 {
	r, g, b := toLinear(c[0]), toLinear(c[1]), toLinear(c[2])
	l := math.Cbrt(0.4122214708*r + 0.5363325363*g + 0.0514459929*b)
	m := math.Cbrt(0.2119034982*r + 0.6806995451*g + 0.1073969566*b)
	s := math.Cbrt(0.0883024619*r + 0.2817188376*g + 0.6299787005*b)
	return [3]float64{
		0.2104542553*l + 0.7936177850*m - 0.0040720468*s,
		1.9779984951*l - 2.4285922050*m + 0.4505937099*s,
		0.0259040371*l + 0.7827717662*m - 0.8086757660*s,
	}
}

func fromOklab(o [3]float64) rgb {
	l := math.Pow(o[0]+0.3963377774*o[1]+0.2158037573*o[2], 3)
	m := math.Pow(o[0]-0.1055613458*o[1]-0.0638541728*o[2], 3)
	s := math.Pow(o[0]-0.0894841775*o[1]-1.2914855480*o[2], 3)
	c := rgb{
		fromLinear(4.0767416621*l - 3.3077115913*m + 0.2309699292*s),
		fromLinear(-1.2684380046*l + 2.6097574011*m - 0.3413193965*s),
		fromLinear(-0.0041960863*l - 0.7034186147*m + 1.7076147010*s),
	}
	for i := range c {
		c[i] = math.Min(1, math.Max(0, c[i]))
	}
	return c
}

// darkVariant is what color-mix(in oklab, c 70%, white) gives in a browser:
// the colour the dark theme shows, needed here to pick the text on it.
func darkVariant(c rgb) rgb {
	o, w := toOklab(c), toOklab(rgb{1, 1, 1})
	var m [3]float64
	for i := range m {
		m[i] = darkMix*o[i] + (1-darkMix)*w[i]
	}
	return fromOklab(m)
}

// darkCSS is the dark variant as a CSS value, computed by the browser.
func darkCSS(hex string) string {
	return fmt.Sprintf("color-mix(in oklab, %s %d%%, white)", hex, int(darkMix*100))
}

// colorTokens derives token values from the colours: base for both themes,
// light and dark for one, in the shape of styles so they render alike. The
// primary colour itself is set in kit.css's :root line (see render), which
// also feeds kit.css's own dark mix, so only the text on it is set here.
func colorTokens(c colors) styles {
	s := styles{Base: map[string]string{}, Light: map[string]string{}, Dark: map[string]string{}}
	if c.Primary != "" {
		p := parseHex(c.Primary)
		s.Light["primary-fg"] = textOn(p)
		s.Dark["primary-fg"] = textOn(darkVariant(p))
	}
	if c.Secondary != "" {
		v := parseHex(c.Secondary)
		s.Light["secondary"] = c.Secondary
		s.Light["secondary-fg"] = textOn(v)
		s.Dark["secondary"] = darkCSS(c.Secondary)
		s.Dark["secondary-fg"] = textOn(darkVariant(v))
	}
	if c.Header != "" {
		s.Base["header-bg"] = c.Header
		s.Base["header-fg"] = textOn(parseHex(c.Header))
	}
	return s
}

// colorsSchema is the manifest's JSON Schema for colors.
func colorsSchema() map[string]any {
	prop := func(desc string) map[string]any {
		return map[string]any{"type": "string", "pattern": hexPattern, "description": desc}
	}
	return map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"description":          "Brand colours as #rrggbb or #rgb; the dark theme and the text on each are derived",
		"properties": map[string]any{
			"primary":   prop("Links, buttons, focus rings and the current nav item; default #2457c5"),
			"secondary": prop("Secondary buttons, badges and chips, and the current tab's underline"),
			"header":    prop("Top bar background, kept in the dark theme"),
		},
	}
}
