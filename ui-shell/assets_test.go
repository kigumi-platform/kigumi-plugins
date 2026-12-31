package main

import (
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
)

func TestRender(t *testing.T) {
	set, err := render(config{Title: "x", Colors: colors{Primary: "#ff0000"}})
	if err != nil {
		t.Fatal(err)
	}
	css := string((*set)["kit.css"].body)
	if n := strings.Count(css, "--k-primary: #ff0000;"); n != 1 {
		t.Errorf("primary line count = %d", n)
	}
	if strings.Contains(css, "#2457c5;") {
		t.Error("default primary left in css")
	}
	if js := string((*set)["shell.js"].body); !strings.Contains(js, `const CONFIG = {"favicon":"/_kigumi/ui/logo","logo":"/_kigumi/ui/logo","title":"x"};`) {
		t.Errorf("shell.js config: %q", js)
	}
	if (*set)["icons.svg"] == nil || !strings.Contains(string((*set)["icons.svg"].body), `id="i-home"`) {
		t.Error("icons.svg missing")
	}
	for name, a := range *set {
		if len(a.etag) != 18 || a.etag[0] != '"' || a.etag[17] != '"' {
			t.Errorf("%s etag %q", name, a.etag)
		}
	}
}

func TestRenderDefaults(t *testing.T) {
	set, err := render(defaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string((*set)["kit.css"].body), "--k-primary: #2457c5;") {
		t.Error("default primary missing")
	}
}

func TestRenderEscapesTitle(t *testing.T) {
	set, err := render(config{Title: "</script><b>&"})
	if err != nil {
		t.Fatal(err)
	}
	js := string((*set)["shell.js"].body)
	if strings.Contains(js, "</script>") || strings.Contains(js, "<b>") {
		t.Errorf("title not escaped: %q", js)
	}
	if !strings.Contains(js, `\u003c/script\u003e\u003cb\u003e\u0026`) {
		t.Errorf("unexpected escaping: %q", js)
	}
}

func TestRenderFailsWithoutMarker(t *testing.T) {
	good := func() fstest.MapFS {
		return fstest.MapFS{
			"web/kit.css":              {Data: []byte(":root {\n  --k-primary: #2457c5;\n}\n")},
			"web/shell.js":             {Data: []byte("const CONFIG = {};\nexport {};\n")},
			"web/logo.svg":             {Data: []byte("<svg/>")},
			"web/picker.js":            {Data: []byte("export {};\n")},
			"web/popups.js":            {Data: []byte("export {};\n")},
			"web/pager.js":             {Data: []byte("export {};\n")},
			"web/chart.js":             {Data: []byte("export {};\n")},
			"web/bar.js":               {Data: []byte("export {};\n")},
			"web/redraw.js":            {Data: []byte("export {};\n")},
			"web/time.js":              {Data: []byte("export {};\n")},
			"web/highlight.js":         {Data: []byte("export {};\n")},
			"web/badges.js":            {Data: []byte("export {};\n")},
			"web/tabs.js":              {Data: []byte("export {};\n")},
			"web/telemetry.js":         {Data: []byte("export function start() {}\n")},
			"web/dev.js":               {Data: []byte("export function start() {}\n")},
			"web/icons.svg":            {Data: []byte("<svg/>")},
			"web/inter.woff2":          {Data: []byte("wOF2")},
			"web/jetbrains-mono.woff2": {Data: []byte("wOF2")},
		}
	}
	if _, err := renderFrom(good(), defaultConfig()); err != nil {
		t.Fatalf("good fs: %v", err)
	}
	cases := map[string]string{
		"css missing marker": "web/kit.css",
		"js missing marker":  "web/shell.js",
		"css marker twice":   "dup",
		"missing icons":      "web/icons.svg",
		"missing telemetry":  "web/telemetry.js",
		"missing font":       "web/inter.woff2",
	}
	for name, file := range cases {
		fsys := good()
		switch file {
		case "dup":
			fsys["web/kit.css"] = &fstest.MapFile{Data: []byte("  --k-primary: #2457c5;\n  --k-primary: #2457c5;\n")}
		case "web/icons.svg", "web/telemetry.js", "web/inter.woff2":
			delete(fsys, file)
		default:
			fsys[file] = &fstest.MapFile{Data: []byte("nothing here")}
		}
		if _, err := renderFrom(fsys, defaultConfig()); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
}

func TestEmbeddedKitCSSHasTokens(t *testing.T) {
	set, err := render(defaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	css := string((*set)["kit.css"].body)
	for _, want := range []string{"--k-bg", "--k-fg", "--k-muted", "--k-line", "--k-soft", "--k-primary-fg", "--k-danger", "--k-ok",
		"--k-radius: 8px", "--k-gap: 1rem", "--k-mono", "color-scheme: light dark",
		`:root[data-theme="dark"]`, `:root:not([data-theme="light"])`, "color-mix(in oklab, var(--k-primary-src, #2457c5) 70%, white)",
		"repeat(auto-fill, minmax(14rem, 1fr))", ".k-card", ".k-badge", ".k-muted", ".k-toolbar", ".k-error", ":focus-visible"} {
		if !strings.Contains(css, want) {
			t.Errorf("kit.css lacks %q", want)
		}
	}
}

var fullWidth = regexp.MustCompile(`(^|[\s;])width: 100%`)

func TestKitLayoutRules(t *testing.T) {
	set, err := render(defaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	css := string((*set)["kit.css"].body)
	// form controls must not be forced to full width by default
	for _, m := range regexp.MustCompile(`(?s)\n([^{}@]+)\{([^}]*)\}`).FindAllStringSubmatch(css, -1) {
		if fullWidth.MatchString(m[2]) &&
			(strings.Contains(m[1], "input") || strings.Contains(m[1], "button") || strings.Contains(m[1], "select")) &&
			!strings.Contains(m[1], ".k-form") && !strings.Contains(m[1], ".k-menu") {
			t.Errorf("%q forces width: 100%%", strings.TrimSpace(m[1]))
		}
	}
	if !strings.Contains(css, ".k-form") {
		t.Error("kit.css has no .k-form")
	}
	if !regexp.MustCompile(`(?s)@media \(max-width: [^)]+\)\s*\{[^@]*table\s*\{[^}]*overflow-x: auto`).MatchString(css) {
		t.Error("no narrow-width table scroll rule")
	}
	js := string((*set)["shell.js"].body)
	if !strings.Contains(js, `"aria-label": name`) {
		t.Error("user button has no aria-label")
	}
}
