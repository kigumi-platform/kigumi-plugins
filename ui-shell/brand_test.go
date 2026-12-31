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
		`{"styles":{"light":{"primary":"#123456","bg":"rgb(250 250 250 / 1)"},"dark":{"primary":"color-mix(in oklab, #123456 70%, white)"}}}`,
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
	c, err := parseConfig([]byte(`{"colors":{"primary":"#aa0000"},"styles":{
		"base":{"radius":"2px","primary":"#00aa00"},
		"light":{"bg":"#fffff0"},
		"dark":{"bg":"#000010","primary":"#55ff55"}}}`))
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
	if got := block(tail, ":root:root {"); !strings.Contains(got, "--k-primary: #00aa00;") || !strings.Contains(got, "--k-radius: 2px;") || strings.Contains(got, "--k-bg") {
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
	if !strings.Contains(dark, `:root:not([data-theme="light"])`) || !strings.Contains(dark, "--k-bg: #000010;") || !strings.Contains(dark, "--k-primary: #55ff55;") {
		t.Errorf("dark media block: %q", dark)
	}
	if got := block(tail, `:root[data-theme="dark"] {`); !strings.Contains(got, "--k-primary: #55ff55;") || strings.Contains(got, "#fffff0") {
		t.Errorf("dark data-theme block: %q", got)
	}
	// Base comes before the per-theme blocks, so they win over it.
	if strings.Index(tail, ":root:root {") > strings.Index(tail, "@media (prefers-color-scheme: light)") {
		t.Error("base block after the light block")
	}
	// colors.primary is still applied; the overrides win by order.
	if !strings.Contains(css, "--k-primary: #aa0000; --k-primary-src: #aa0000;") {
		t.Error("colors.primary missing")
	}
}

// The operator's warning colour also fills badges, bars and dots.
func TestWarningColourFills(t *testing.T) {
	css := renderCSS(t, `{"styles":{"light":{"warning":"#8a4b00"}}}`)
	tail := css[strings.Index(css, "/* ---- branding"):]
	if n := strings.Count(tail, "--k-warning: #8a4b00;"); n != 2 || strings.Count(tail, "--k-warning-fill: var(--k-warning);") != n {
		t.Errorf("the fill does not follow the warning colour:\n%s", tail)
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
	want := strings.Replace(string(shipped), primaryLine, "--k-primary: #2457c5; --k-primary-src: #2457c5;", 1)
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

var (
	pngData  = []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00")
	webpData = []byte("RIFF\x1a\x00\x00\x00WEBPVP8L\x0d\x00\x00\x00")
	icoData  = []byte("\x00\x00\x01\x00\x01\x00\x10\x10\x00\x00")
	svgData  = []byte(`<?xml version="1.0" encoding="UTF-8"?>
<!-- Acme -->
<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" viewBox="0 0 32 32">
  <defs><linearGradient id="g"><stop offset="0" stop-color="#c2410c"/></linearGradient></defs>
  <style>.a { fill: url(#g); }</style>
  <rect class="a" width="32" height="32" rx="6" style="fill: url('#g')"/>
  <use xlink:href="#g"/>
  <image href="data:image/png;base64,iVBORw0KGgo="/>
</svg>
`)
)

func TestImageValidation(t *testing.T) {
	for _, tc := range []struct {
		key  string
		data []byte
	}{{"logo", svgData}, {"logo", pngData}, {"logo", webpData}, {"favicon", icoData}, {"favicon", svgData}, {"favicon", pngData},
		{"logo", append([]byte("\xef\xbb\xbf\n"), svgData...)}} {
		b := `{"` + tc.key + `":` + writeFile(t, "img", tc.data) + `}`
		if _, err := parseConfig([]byte(b)); err != nil {
			t.Errorf("%s %.12q: %v", tc.key, tc.data, err)
		}
	}
	svg := func(body string) []byte {
		return []byte(`<svg xmlns="http://www.w3.org/2000/svg">` + body + `</svg>`)
	}
	bad := []struct {
		key  string
		data []byte
		want string
	}{
		{"logo", icoData, "logo: " /* path follows */},
		{"logo", []byte("GIF89a......"), "not an SVG, PNG or WebP image"},
		{"favicon", []byte("\xff\xd8\xff\xe0"), "not an SVG, PNG, WebP or ICO image"},
		{"logo", []byte(strings.Repeat("\x89PNG\r\n\x1a\n", maxImageBytes/8+1)), "larger than 512 KiB"},
		{"logo", nil, "is empty"},
		{"logo", []byte("<html><body/></html>"), "root element is <html>, not <svg>"},
		{"logo", []byte("<svg><g></svg>"), "not well-formed XML"},
		{"logo", []byte("<svg>&nbsp;</svg>"), "not well-formed XML"},
		{"logo", []byte("<svg>\xff</svg>"), "not UTF-8"},
		{"logo", svg(`<script>alert(1)</script>`), "contains <script>"},
		{"logo", svg(`<foreignObject><div/></foreignObject>`), "contains <foreignObject>"},
		{"logo", svg(`<rect onload="alert(1)"/>`), "event handler attribute onload"},
		{"logo", []byte(`<svg xmlns="http://www.w3.org/2000/svg" onLoad="x()"/>`), "event handler attribute onLoad"},
		{"logo", svg(`<a href="javascript:alert(1)"><rect/></a>`), `contains "javascript:"`},
		{"logo", svg(`<a href=" java&#x09;script:alert(1)"><rect/></a>`), `contains "javascript:"`},
		{"logo", svg(`<set attributeName="href" to="javascript:alert(1)"/>`), `contains "javascript:"`},
		{"logo", svg(`<image href="https://evil.example/x.png"/>`), "only #fragments and data:image"},
		{"logo", []byte(`<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink"><use xlink:href="other.svg#a"/></svg>`), "only #fragments"},
		{"logo", svg(`<style>@import "https://evil.example/x.css";</style>`), "imports or runs code"},
		{"logo", svg(`<style><![CDATA[rect { fill: url(https://evil.example/x) }]]></style>`), "url() that is not a #fragment"},
		{"logo", svg(`<rect style="background: URL( 'https://evil.example/x')"/>`), "url() that is not a #fragment"},
		{"logo", []byte(`<!DOCTYPE svg [<!ENTITY x "y">]><svg/>`), "declares entities"},
		{"logo", []byte(`<?xml-stylesheet href="https://evil.example/x.css"?><svg/>`), "<?xml-stylesheet?> instruction"},
		{"logo", []byte(`<?xml version="1.0"?><!-- only a comment -->`), "no <svg> element"},
	}
	for _, tc := range bad {
		b := `{"` + tc.key + `":` + writeFile(t, "img", tc.data) + `}`
		_, err := parseConfig([]byte(b))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s %.40q: error %v, want %q", tc.key, tc.data, err, tc.want)
		}
	}
	for b, want := range map[string]string{
		`{"logo":"/nonexistent/logo.svg"}`:                                          "logo: open /nonexistent/logo.svg",
		`{"favicon":"/nonexistent/f.ico"}`:                                          "favicon: open",
		`{"logo":` + writeFile(t, "l.svg", svgData) + `,"logoDark":"/nonexistent"}`: "logoDark: open",
		`{"logoDark":` + writeFile(t, "d.svg", svgData) + `}`:                       "logoDark needs logo",
		`{"logo":5}`: "cannot unmarshal",
	} {
		_, err := parseConfig([]byte(b))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: error %v, want %q", b, err, want)
		}
	}
	if _, err := parseConfig([]byte(`{"logo":` + writeFile(t, "cap.png", append(pngData, make([]byte, maxImageBytes-len(pngData))...)) + `}`)); err != nil {
		t.Errorf("logo at the cap: %v", err)
	}
}

func TestLogoAndFaviconServed(t *testing.T) {
	s := newTestServer(t)
	logo, dark, fav := writeFile(t, "logo.svg", svgData), writeFile(t, "dark.png", pngData), writeFile(t, "f.ico", icoData)
	if rec := do(s, "PUT", "/_kigumi/config", `{"logo":`+logo+`,"logoDark":`+dark+`,"favicon":`+fav+`}`); rec.Code != 204 {
		t.Fatalf("config: %d %s", rec.Code, rec.Body)
	}
	for name, want := range map[string]struct {
		ct, csp string
		body    []byte
	}{
		"logo":      {"image/svg+xml", svgCSP, svgData},
		"logo-dark": {"image/png", "", pngData},
		"favicon":   {"image/x-icon", "", icoData},
	} {
		p := "/_kigumi/cap/ui.v1/" + name
		rec := do(s, "GET", p, "")
		if rec.Code != 200 || rec.Header().Get("Content-Type") != want.ct || rec.Body.String() != string(want.body) {
			t.Errorf("%s: %d %q", name, rec.Code, rec.Header().Get("Content-Type"))
		}
		if got := rec.Header().Get("Content-Security-Policy"); got != want.csp {
			t.Errorf("%s csp %q", name, got)
		}
		if rec.Header().Get("Cache-Control") != "no-cache" {
			t.Errorf("%s cache-control %q", name, rec.Header().Get("Cache-Control"))
		}
		et := rec.Header().Get("ETag")
		if len(et) != 18 {
			t.Errorf("%s etag %q", name, et)
		}
		if r := do(s, "GET", p, "", "If-None-Match", et); r.Code != 304 || r.Body.Len() != 0 {
			t.Errorf("%s inm: %d", name, r.Code)
		}
		if h := do(s, "HEAD", p, ""); h.Code != 200 || h.Body.Len() != 0 || h.Header().Get("ETag") != et {
			t.Errorf("%s head: %d", name, h.Code)
		}
	}
	js := do(s, "GET", "/_kigumi/cap/ui.v1/shell.js", "").Body.String()
	if !strings.Contains(js, `const CONFIG = {"favicon":"/_kigumi/ui/favicon","guide":"https://kigumi.sadman.xyz/docs/using-kigumi/","logo":"/_kigumi/ui/logo","logoDark":"/_kigumi/ui/logo-dark","title":"kigumi"};`) {
		t.Errorf("shell.js config: %q", js[:200])
	}
	logoETag := do(s, "GET", "/_kigumi/cap/ui.v1/logo", "").Header().Get("ETag")

	// Without a favicon the logo stands in; without logoDark there is none.
	other := writeFile(t, "other.png", pngData)
	if rec := do(s, "PUT", "/_kigumi/config", `{"logo":`+other+`}`); rec.Code != 204 {
		t.Fatalf("config2: %d %s", rec.Code, rec.Body)
	}
	js = do(s, "GET", "/_kigumi/cap/ui.v1/shell.js", "").Body.String()
	if !strings.Contains(js, `const CONFIG = {"favicon":"/_kigumi/ui/logo","guide":"https://kigumi.sadman.xyz/docs/using-kigumi/","logo":"/_kigumi/ui/logo","title":"kigumi"};`) {
		t.Errorf("shell.js config: %q", js[:200])
	}
	rec := do(s, "GET", "/_kigumi/cap/ui.v1/logo", "")
	if rec.Header().Get("ETag") == logoETag || rec.Header().Get("Content-Type") != "image/png" || rec.Header().Get("Content-Security-Policy") != "" {
		t.Errorf("new logo: etag %q type %q", rec.Header().Get("ETag"), rec.Header().Get("Content-Type"))
	}
	for _, name := range []string{"logo-dark", "favicon"} {
		if rec := do(s, "GET", "/_kigumi/cap/ui.v1/"+name, ""); rec.Code != 404 {
			t.Errorf("%s after removal: %d", name, rec.Code)
		}
	}

	// No branding: kigumi's own logo, which passes the checks a configured one
	// does.
	do(s, "PUT", "/_kigumi/config", `{}`)
	own, err := webFS.ReadFile("web/logo.svg")
	if err != nil {
		t.Fatal(err)
	}
	if ct, err := sniffImage(own, false); ct != "image/svg+xml" || err != nil {
		t.Errorf("kigumi's logo: %q %v", ct, err)
	}
	if rec := do(s, "GET", "/_kigumi/cap/ui.v1/logo", ""); rec.Code != 200 || rec.Body.String() != string(own) || rec.Header().Get("Content-Security-Policy") != svgCSP {
		t.Errorf("logo without config: %d csp %q", rec.Code, rec.Header().Get("Content-Security-Policy"))
	}
	if js := do(s, "GET", "/_kigumi/cap/ui.v1/shell.js", "").Body.String(); !strings.Contains(js, `const CONFIG = {"favicon":"/_kigumi/ui/logo","guide":"https://kigumi.sadman.xyz/docs/using-kigumi/","logo":"/_kigumi/ui/logo","title":"kigumi"};`) {
		t.Errorf("shell.js config without branding: %q", js[:200])
	}
}

func TestShellBranding(t *testing.T) {
	js, css := renderedFiles(t)
	render := block(js, "#render() {")
	if render == "" {
		t.Fatal("shell.js has no #render")
	}
	// One brand element, used by both the bare and the full header: the logo
	// and the title.
	for _, want := range []string{
		`r.logo = h("img", { class: "logo", src: logoFor(effectiveTheme()), alt: "" });`,
		`h("a", { class: "brand", href: "/" }, r.logo, h("span", {}, TITLE));`,
		`h("header", { part: "header" }, brand, r.theme)`,
		`h("header", { part: "header" }, r.menu, r.rail, brand, r.theme, r.head, r.user)`,
	} {
		if !strings.Contains(render, want) {
			t.Errorf("#render lacks %q", want)
		}
	}
	if strings.Count(render, "const brand") != 1 {
		t.Error("expected exactly one brand element")
	}
	// The dark logo follows the theme in effect.
	if !strings.Contains(js, `const logoFor = (theme) => (theme === "dark" && LOGO_DARK) || LOGO;`) {
		t.Error("shell.js has no logoFor")
	}
	if sync := block(js, "#syncTheme() {"); !strings.Contains(sync, `logo.setAttribute("src", logoFor(shown))`) {
		t.Errorf("#syncTheme does not switch the logo: %q", sync)
	}
	// The favicon is added only when the page has none.
	if !strings.Contains(js, `if (!document.querySelector('link[rel~="icon" i]')) {`) ||
		!strings.Contains(js, `document.head?.append(h("link", { rel: "icon", href: FAVICON }));`) {
		t.Error("shell.js does not set the favicon")
	}
	for _, want := range []string{"const LOGO = CONFIG.logo;", "const LOGO_DARK = CONFIG.logoDark;", "const FAVICON = CONFIG.favicon;",
		".logo { display: block; flex: none; height: var(--k-logo-height, 1.6rem);"} {
		if !strings.Contains(js, want) {
			t.Errorf("shell.js lacks %q", want)
		}
	}
	if !strings.Contains(block(css, ":root {"), "--k-logo-height: 1.6rem;") {
		t.Error("kit.css lacks the logo-height default")
	}
}

// The examples named in the README must be accepted.
func TestExamplesAreValid(t *testing.T) {
	c, err := parseConfig([]byte(`{"logo":"examples/logo.svg","logoDark":"examples/logo-dark.svg","css":"examples/brand.css"}`))
	if err != nil {
		t.Fatal(err)
	}
	if c.logo.contentType != "image/svg+xml" || c.logoDark.contentType != "image/svg+xml" || len(c.css) == 0 {
		t.Errorf("examples: %q %q %d", c.logo.contentType, c.logoDark.contentType, len(c.css))
	}
}

func TestEveryTokenDescribed(t *testing.T) {
	for _, tok := range tokens {
		if tokenDescriptions[tok] == "" {
			t.Errorf("token %s has no description", tok)
		}
	}
	if len(tokenDescriptions) != len(tokens) {
		t.Errorf("%d descriptions for %d tokens", len(tokenDescriptions), len(tokens))
	}
}
