package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing/fstest"

	"oss.terrastruct.com/d2/d2graph"
	"oss.terrastruct.com/d2/d2layouts/d2dagrelayout"
	"oss.terrastruct.com/d2/d2layouts/d2elklayout"
	"oss.terrastruct.com/d2/d2lib"
	"oss.terrastruct.com/d2/d2renderers/d2fonts"
	"oss.terrastruct.com/d2/d2renderers/d2svg"
	"oss.terrastruct.com/d2/d2target"
	"oss.terrastruct.com/d2/lib/log"
	"oss.terrastruct.com/d2/lib/textmeasure"
)

// Inter, kigumi's type (SIL OFL, see fonts/LICENSE-Inter.txt). D2 embeds
// only the glyphs a diagram uses.
//
//go:embed fonts/*.ttf
var fonts embed.FS

// palette is kigumi's kit colours in D2's theme slots: N1 text, N2 muted
// text, N7 the background, B1 shape borders and edges, B4–B6 container and
// shape fills, B2/AA2 the accent. Shapes are cards on the page's surface, as
// in the catalog's relation graph.
var palette = map[string]d2target.ThemeOverrides{
	"light": overrides(map[string]string{
		"N1": "#18181b", "N2": "#6b6b76", "N3": "#a1a1aa", "N4": "#e4e4e7", "N5": "#ececee", "N6": "#f1f1f3", "N7": "#ffffff",
		"B1": "#a8a8b0", "B2": "#2457c5", "B3": "#e4e4e7", "B4": "#f1f1f3", "B5": "#f6f6f7", "B6": "#ffffff",
		"AA2": "#2457c5", "AA4": "#e8eefa", "AA5": "#f3f6fc", "AB4": "#e8eefa", "AB5": "#f3f6fc",
	}),
	"dark": overrides(map[string]string{
		"N1": "#ececf0", "N2": "#9a9aa6", "N3": "#6b6b76", "N4": "#2e2e34", "N5": "#26262b", "N6": "#19191d", "N7": "#131316",
		"B1": "#55555e", "B2": "#7c9be0", "B3": "#2e2e34", "B4": "#19191d", "B5": "#1c1c20", "B6": "#1f1f23",
		"AA2": "#7c9be0", "AA4": "#1c2233", "AA5": "#181c26", "AB4": "#1c2233", "AB5": "#181c26",
	}),
}

func overrides(c map[string]string) d2target.ThemeOverrides {
	p := func(k string) *string { v := c[k]; return &v }
	return d2target.ThemeOverrides{
		N1: p("N1"), N2: p("N2"), N3: p("N3"), N4: p("N4"), N5: p("N5"), N6: p("N6"), N7: p("N7"),
		B1: p("B1"), B2: p("B2"), B3: p("B3"), B4: p("B4"), B5: p("B5"), B6: p("B6"),
		AA2: p("AA2"), AA4: p("AA4"), AA5: p("AA5"), AB4: p("AB4"), AB5: p("AB5"),
	}
}

// cardCSS rounds plain shapes' corners and gives them the relation graph's
// soft shadow; a diagram's own border-radius and shadow still win.
const cardCSS = `<style type="text/css">.shape > rect:not([rx]) { rx: 8px; ry: 8px; }` +
	`.shape { filter: drop-shadow(0 1px 2px rgb(0 0 0 / %s)); }</style>`

// badSource is a diagram that cannot be drawn as written.
type badSource struct{ msg string }

func (e *badSource) Error() string { return e.msg }

// renderMain is --render: the request on in, the SVG on out; a diagram that
// cannot be drawn is exitBadSource with why on errOut.
func renderMain(in io.Reader, out, errOut io.Writer) int {
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil))) // D2 logs its warnings
	var req renderRequest
	if err := json.NewDecoder(io.LimitReader(in, maxBodyBytes)).Decode(&req); err != nil {
		fmt.Fprintf(errOut, "invalid request: %v", err)
		return exitFailed
	}
	svg, err := renderD2(context.Background(), req.Source, req.Theme)
	var bad *badSource
	switch {
	case errors.As(err, &bad):
		fmt.Fprint(errOut, bad.msg)
		return exitBadSource
	case err != nil:
		fmt.Fprint(errOut, err)
		return exitFailed
	}
	if _, err := out.Write(svg); err != nil {
		return exitFailed
	}
	return 0
}

// renderD2 draws source as SVG in theme's colours. Imports find nothing:
// a diagram cannot read the host's files.
func renderD2(ctx context.Context, source, theme string) ([]byte, error) {
	colours, ok := palette[theme]
	if !ok {
		colours = palette["light"]
	}
	inter, err := interFamily()
	if err != nil {
		return nil, err
	}
	ruler, err := textmeasure.NewRuler()
	if err != nil {
		return nil, err
	}
	compileOpts := &d2lib.CompileOptions{
		Ruler:          ruler,
		LayoutResolver: layoutEngine,
		FontFamily:     inter,
		FS:             fstest.MapFS{},
	}
	// 0.8 brings D2's 16px text to the kit's 13px, as the relation graph has.
	pad, scale, noXML, omitVersion := int64(16), 0.8, true, true
	// No theme here: D2 would take it over the diagram's own.
	renderOpts := &d2svg.RenderOpts{Pad: &pad, Scale: &scale, NoXMLTag: &noXML, OmitVersion: &omitVersion}
	diagram, _, err := d2lib.Compile(log.WithDefault(ctx), source, compileOpts, renderOpts)
	if err != nil {
		return nil, &badSource{firstLines(err.Error(), 3)}
	}
	// Compile takes a diagram's own d2-config, which replaces the overrides;
	// kigumi's colours apply unless it chose its own.
	if renderOpts.ThemeOverrides == nil && *renderOpts.ThemeID == 0 {
		renderOpts.ThemeOverrides = &colours
		// The page's own background shows through, unless the diagram set one.
		if diagram.Root.Fill == "N7" {
			diagram.Root.Fill = "transparent"
		}
	}
	svg, err := d2svg.Render(diagram, renderOpts)
	if err != nil {
		return nil, &badSource{firstLines(err.Error(), 3)}
	}
	shadow := ".08"
	if theme == "dark" {
		shadow = ".45"
	}
	return withCSS(svg, fmt.Sprintf(cardCSS, shadow)), nil
}

// layoutEngine answers D2's layouts that run in this program; a diagram may
// pick one with vars: {d2-config: {layout-engine: elk}}.
func layoutEngine(engine string) (d2graph.LayoutGraph, error) {
	switch engine {
	case "dagre":
		return d2dagrelayout.DefaultLayout, nil
	case "elk":
		return d2elklayout.DefaultLayout, nil
	}
	return nil, &badSource{fmt.Sprintf("layout engine %q is not available: use dagre or elk", engine)}
}

func interFamily() (*d2fonts.FontFamily, error) {
	read := func(name string) []byte {
		b, _ := fonts.ReadFile("fonts/" + name)
		return b
	}
	return d2fonts.AddFontFamily("Inter", read("Inter-Regular.ttf"), read("Inter-Italic.ttf"), read("Inter-Bold.ttf"), read("Inter-SemiBold.ttf"))
}

// withCSS adds style to the outer <svg>, after its own styles.
func withCSS(svg []byte, style string) []byte {
	s := string(svg)
	i := strings.LastIndex(s, "</svg>")
	if i < 0 {
		return svg
	}
	return []byte(s[:i] + style + s[i:])
}

// firstLines is msg's first n lines, for a page to show.
func firstLines(msg string, n int) string {
	lines := strings.Split(strings.TrimSpace(msg), "\n")
	if len(lines) > n {
		lines = append(lines[:n], "…")
	}
	return strings.Join(lines, "\n")
}
