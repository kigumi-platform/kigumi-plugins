package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeFile writes data to name in a fresh temporary directory and returns
// its path, JSON-quoted for use in a config document.
func writeFile(t *testing.T, name string, data []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	q, _ := json.Marshal(p)
	return string(q)
}

func TestStylesValidation(t *testing.T) {
	good := []string{
		`{"styles":{}}`,
		`{"styles":{"base":{"radius":"4px","font":"\"Acme Sans\", sans-serif"}}}`,
		`{"styles":{"light":{"accent":"#123456","bg":"rgb(250 250 250 / 1)"},"dark":{"accent":"color-mix(in oklab, #123456 70%, white)"}}}`,
		`{"styles":{"base":{"mono":"'Acme Mono', monospace","shadow":"0 1px 2px rgb(0 0 0 / 0.1)","gap":"calc(1rem + 2px)"}}}`,
		`{"styles":{"base":{"bg":"` + strings.Repeat("a", maxTokenValue) + `"}}}`,
	}
	for _, b := range good {
		if _, err := parseConfig([]byte(b)); err != nil {
			t.Errorf("%s: %v", b, err)
		}
	}
	bad := map[string]string{
		`{"styles":{"base":{"acent":"#fff"}}}`:                          `styles.base: unknown token "acent"; valid tokens: bg, fg,`,
		`{"styles":{"dark":{"shell-bar":"4rem"}}}`:                      `styles.dark: unknown token "shell-bar"`,
		`{"styles":{"other":{}}}`:                                       `unknown field`,
		`{"styles":{"base":{"bg":5}}}`:                                  `cannot unmarshal`,
		`{"styles":[]}`:                                                 `cannot unmarshal`,
		`{"styles":{"base":{"bg":""}}}`:                                 `styles.base.bg: value is empty`,
		`{"styles":{"base":{"bg":"  "}}}`:                               `value is empty`,
		`{"styles":{"base":{"bg":"red; color: blue"}}}`:                 `may not contain ';'`,
		`{"styles":{"base":{"bg":"red} body {color: red"}}}`:            `may not contain '}'`,
		`{"styles":{"light":{"bg":"red{"}}}`:                            `styles.light.bg: value may not contain '{'`,
		`{"styles":{"base":{"bg":"</style>"}}}`:                         `may not contain '<'`,
		`{"styles":{"base":{"bg":"a > b"}}}`:                            `may not contain '>'`,
		`{"styles":{"base":{"bg":"\\3b"}}}`:                             `may not contain '\\'`,
		`{"styles":{"base":{"bg":"red /* x"}}}`:                         `may not contain "/*"`,
		`{"styles":{"base":{"bg":"red */"}}}`:                           `may not contain "*/"`,
		`{"styles":{"base":{"bg":"@import x"}}}`:                        `may not contain '@'`,
		`{"styles":{"base":{"bg":"URL(https://x/y.png)"}}}`:             `may not contain "url("`,
		`{"styles":{"base":{"bg":"image-set(\"a.png\" 1x)"}}}`:          `may not contain "image-set("`,
		`{"styles":{"base":{"bg":"red\nblue"}}}`:                        `control character or line break`,
		`{"styles":{"base":{"bg":"red !important"}}}`:                   `may not contain '!'`,
		`{"styles":{"base":{"font":"\"Acme, sans-serif"}}}`:             `unclosed quote`,
		`{"styles":{"base":{"gap":"calc(1rem + 2px"}}}`:                 `unclosed '('`,
		`{"styles":{"base":{"gap":"1rem)"}}}`:                           `unmatched ')'`,
		`{"styles":{"base":{"gap":"calc(1rem]"}}}`:                      `unmatched ']'`,
		`{"styles":{"base":{"bg":"` + strings.Repeat("a", 201) + `"}}}`: `longer than 200 characters`,
	}
	for b, want := range bad {
		_, err := parseConfig([]byte(b))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: error %v, want %q", b, err, want)
		}
	}
}

func TestStylesInKitCSS(t *testing.T) {
	c, err := parseConfig([]byte(`{"accent":"#aa0000","styles":{
		"base":{"radius":"2px","accent":"#00aa00"},
		"light":{"bg":"#fffff0"},
		"dark":{"bg":"#000010","accent":"#55ff55"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	set, err := render(c)
	if err != nil {
		t.Fatal(err)
	}
	css := string((*set)["kit.css"].body)
	// The overrides come after every default rule.
	at := strings.Index(css, "/* ---- branding: token overrides")
	if at < 0 || at < strings.LastIndex(css, `:root[data-theme="dark"] {`+"\n  --k-bg: #0c0c0e;") {
		t.Fatalf("overrides missing or before the defaults:\n%s", css)
	}
	tail := css[at:]
	if got := block(tail, ":root:root {"); !strings.Contains(got, "--k-accent: #00aa00;") || !strings.Contains(got, "--k-radius: 2px;") || strings.Contains(got, "--k-bg") {
		t.Errorf("base block: %q", got)
	}
	light := block(tail, "@media (prefers-color-scheme: light) {")
	if !strings.Contains(light, `:root:not([data-theme="dark"])`) || !strings.Contains(light, "--k-bg: #fffff0;") || strings.Contains(light, "#000010") {
		t.Errorf("light media block: %q", light)
	}
	if got := block(tail, `:root[data-theme="light"] {`); strings.TrimSpace(got) != "--k-bg: #fffff0;" {
		t.Errorf("light data-theme block: %q", got)
	}
	dark := block(tail, "@media (prefers-color-scheme: dark) {")
	if !strings.Contains(dark, `:root:not([data-theme="light"])`) || !strings.Contains(dark, "--k-bg: #000010;") || !strings.Contains(dark, "--k-accent: #55ff55;") {
		t.Errorf("dark media block: %q", dark)
	}
	if got := block(tail, `:root[data-theme="dark"] {`); !strings.Contains(got, "--k-accent: #55ff55;") || strings.Contains(got, "#fffff0") {
		t.Errorf("dark data-theme block: %q", got)
	}
	// Base comes before the per-theme blocks, so they win over it.
	if strings.Index(tail, ":root:root {") > strings.Index(tail, "@media (prefers-color-scheme: light)") {
		t.Error("base block after the light block")
	}
	// The accent shortcut is still applied; the overrides win by order.
	if !strings.Contains(css, "--k-accent: #aa0000; --k-accent-src: #aa0000;") {
		t.Error("accent shortcut missing")
	}
}

func TestStylesOnlyEmitUsedBlocks(t *testing.T) {
	c, err := parseConfig([]byte(`{"styles":{"dark":{"bg":"#000"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	set, err := render(c)
	if err != nil {
		t.Fatal(err)
	}
	css := string((*set)["kit.css"].body)
	tail := css[strings.Index(css, "/* ---- branding"):]
	if strings.Contains(tail, ":root:root") || strings.Contains(tail, "prefers-color-scheme: light") {
		t.Errorf("unused blocks emitted:\n%s", tail)
	}
}

func TestNoBrandingLeavesKitCSSAsShipped(t *testing.T) {
	set, err := render(defaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	shipped, err := webFS.ReadFile("web/kit.css")
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(string(shipped), accentLine, "--k-accent: #2457c5; --k-accent-src: #2457c5;", 1)
	if got := string((*set)["kit.css"].body); got != want {
		t.Error("kit.css differs from the shipped file without branding")
	}
	// Empty sections are no branding either.
	c, err := parseConfig([]byte(`{"styles":{"base":{},"light":{},"dark":{}}}`))
	if err != nil {
		t.Fatal(err)
	}
	set2, err := render(c)
	if err != nil {
		t.Fatal(err)
	}
	if (*set2)["kit.css"].etag != (*set)["kit.css"].etag {
		t.Error("empty styles changed kit.css")
	}
}

func TestCSSFile(t *testing.T) {
	path := writeFile(t, "brand.css", []byte("@font-face { font-family: \"Acme\"; src: url(data:font/woff2;base64,AAAA); }\n.acme { color: red; }\n"))
	c, err := parseConfig([]byte(`{"css":` + path + `,"styles":{"base":{"font":"\"Acme\", sans-serif"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	set, err := render(c)
	if err != nil {
		t.Fatal(err)
	}
	css := string((*set)["kit.css"].body)
	tokens, extra := strings.Index(css, "--k-font: \"Acme\", sans-serif;"), strings.Index(css, ".acme { color: red; }")
	if tokens < 0 || extra < 0 || extra < tokens {
		t.Errorf("css file missing or before the token overrides:\n%s", css[strings.Index(css, "/* ---- branding"):])
	}
	if !strings.HasSuffix(css, ".acme { color: red; }\n") {
		t.Error("css file is not last")
	}

	big := writeFile(t, "big.css", []byte(strings.Repeat("a", maxCSSBytes+1)))
	binary := writeFile(t, "bin.css", []byte("a\x00b"))
	empty := writeFile(t, "empty.css", nil)
	dir, _ := json.Marshal(t.TempDir())
	for b, want := range map[string]string{
		`{"css":"/nonexistent/brand.css"}`: "css: open /nonexistent/brand.css",
		`{"css":` + big + `}`:              "larger than 256 KiB",
		`{"css":` + binary + `}`:           "not UTF-8 text",
		`{"css":` + empty + `}`:            "is empty",
		`{"css":` + string(dir) + `}`:      "not a regular file",
		`{"css":5}`:                        "cannot unmarshal",
	} {
		_, err := parseConfig([]byte(b))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: error %v, want %q", b, err, want)
		}
	}
	// Exactly the cap is fine.
	if _, err := parseConfig([]byte(`{"css":` + writeFile(t, "cap.css", []byte(strings.Repeat("a", maxCSSBytes))) + `}`)); err != nil {
		t.Errorf("css at the cap: %v", err)
	}
}

func TestBrandingChangesKitCSSETag(t *testing.T) {
	s := newTestServer(t)
	etag := func(cfg string) string {
		t.Helper()
		if rec := do(s, "PUT", "/_kigumi/config", cfg); rec.Code != 204 {
			t.Fatalf("%s: %d %s", cfg, rec.Code, rec.Body)
		}
		return do(s, "GET", "/_kigumi/cap/ui.v1/kit.css", "").Header().Get("ETag")
	}
	plain := etag(`{}`)
	styled := etag(`{"styles":{"base":{"radius":"0"}}}`)
	restyled := etag(`{"styles":{"base":{"radius":"1px"}}}`)
	withCSS := etag(`{"css":` + writeFile(t, "a.css", []byte("a{}")) + `}`)
	if plain == styled || styled == restyled || plain == withCSS {
		t.Errorf("etags %s %s %s %s", plain, styled, restyled, withCSS)
	}
	if etag(`{}`) != plain {
		t.Error("etag not stable for the same config")
	}
	// A config that fails on its file changes nothing.
	if rec := do(s, "PUT", "/_kigumi/config", `{"css":"/nonexistent.css"}`); rec.Code != 400 || errCode(t, rec) != "invalid_config" {
		t.Errorf("missing css: %d %s", rec.Code, rec.Body)
	}
	if do(s, "GET", "/_kigumi/cap/ui.v1/kit.css", "").Header().Get("ETag") != plain {
		t.Error("bad config changed kit.css")
	}
}

func TestManifestStylesSchema(t *testing.T) {
	s := newTestServer(t)
	var m struct {
		ConfigSchema struct {
			Properties map[string]struct {
				Type                 string
				AdditionalProperties *bool
				Properties           map[string]struct {
					Type                 string
					AdditionalProperties *bool
					Properties           map[string]any
				}
			}
		}
	}
	if err := json.Unmarshal(do(s, "GET", "/_kigumi/manifest", "").Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	st := m.ConfigSchema.Properties["styles"]
	if st.Type != "object" || st.AdditionalProperties == nil || *st.AdditionalProperties {
		t.Errorf("styles schema: %+v", st)
	}
	for _, sec := range []string{"base", "light", "dark"} {
		p := st.Properties[sec]
		if p.Type != "object" || p.AdditionalProperties == nil || *p.AdditionalProperties || len(p.Properties) != len(tokens) {
			t.Errorf("styles.%s schema: %+v", sec, p)
		}
	}
	if m.ConfigSchema.Properties["css"].Type != "string" {
		t.Error("css schema")
	}
}
