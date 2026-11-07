package main

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

func renderedFiles(t *testing.T) (js, css string) {
	t.Helper()
	set, err := render(defaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	return string((*set)["shell.js"].body), string((*set)["kit.css"].body)
}

// block returns the body of the first "{...}" block that follows the first
// occurrence of head in src, or "" when head is absent.
func block(src, head string) string {
	i := strings.Index(src, head)
	if i < 0 {
		return ""
	}
	open := strings.Index(src[i:], "{")
	if open < 0 {
		return ""
	}
	start := i + open + 1
	depth := 1
	for j := start; j < len(src); j++ {
		switch src[j] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return src[start:j]
			}
		}
	}
	return ""
}

func TestShellChromeCache(t *testing.T) {
	js, _ := renderedFiles(t)
	for _, want := range []string{
		`"kigumi.shell.v1"`, "sessionStorage.getItem(CACHE_KEY)", "sessionStorage.setItem(CACHE_KEY",
		"sessionStorage.removeItem(CACHE_KEY)",
		`onsubmit: clearCache`, // Sign out clears the cache
	} {
		if !strings.Contains(js, want) {
			t.Errorf("shell.js lacks %q", want)
		}
	}
	// Every sessionStorage access sits inside a try block.
	for _, fn := range []string{"function readCache", "function writeCache", "function clearCache"} {
		body := block(js, fn)
		if body == "" {
			t.Errorf("shell.js has no %s", fn)
			continue
		}
		if !strings.Contains(body, "try {") || !strings.Contains(body, "catch") {
			t.Errorf("%s does not guard storage with try/catch", fn)
		}
	}
	for _, bad := range []string{"innerHTML", "outerHTML", "insertAdjacentHTML", "document.write"} {
		if strings.Contains(js, bad) {
			t.Errorf("shell.js uses %s", bad)
		}
	}
}

func TestShellSpeculationRules(t *testing.T) {
	js, _ := renderedFiles(t)
	body := block(js, "#speculate(")
	if body == "" {
		t.Fatal("shell.js has no #speculate method")
	}
	guard := `if (!HTMLScriptElement.supports?.("speculationrules")) return;`
	gi := strings.Index(body, guard)
	ins := strings.Index(body, `type: "speculationrules"`)
	if gi < 0 || ins < 0 || gi > ins {
		t.Errorf("speculation rules not inserted behind a supports() guard:\n%s", body)
	}
	for _, want := range []string{`eagerness: "moderate"`, `href_matches: "/*"`, `"/_kigumi/*"`, `"/api/*"`, ".textContent = JSON.stringify("} {
		if !strings.Contains(body, want) {
			t.Errorf("#speculate lacks %q", want)
		}
	}
	if !strings.Contains(js, `this.hasAttribute("bare")`) {
		t.Error("shell.js does not check bare")
	}
}

func TestKitNavigationRules(t *testing.T) {
	js, css := renderedFiles(t)
	motion := block(css, "@media (prefers-reduced-motion: no-preference)")
	if motion == "" {
		t.Fatal("kit.css has no prefers-reduced-motion: no-preference block")
	}
	if strings.Count(css, "@view-transition") != 1 || !regexp.MustCompile(`@view-transition\s*\{\s*navigation: auto;\s*\}`).MatchString(motion) {
		t.Error("@view-transition { navigation: auto; } must appear once, inside the reduced-motion guard")
	}
	for _, want := range []string{"kigumi-shell::part(header)", "kigumi-shell::part(nav)", "view-transition-name: kigumi-header",
		"view-transition-name: kigumi-nav", "::view-transition-old(root)", "150ms"} {
		if !strings.Contains(motion, want) {
			t.Errorf("reduced-motion block lacks %q", want)
		}
	}
	for _, want := range []string{`part: "header"`, `part: "nav"`} {
		if !strings.Contains(js, want) {
			t.Errorf("shell.js lacks %q", want)
		}
	}
	for _, sel := range []string{"kigumi-shell:not(:defined)", "kigumi-shell[bare]:not(:defined)"} {
		if !strings.Contains(css, sel+" {") {
			t.Errorf("kit.css lacks a %s rule", sel)
		}
	}
	// The placeholder geometry and the chrome share the same numbers.
	for _, want := range []string{"--k-shell-bar: 3.5rem;", "--k-shell-side: 15rem;", "--k-shell-max: 1200px;"} {
		if !strings.Contains(css, want) {
			t.Errorf("kit.css lacks %q", want)
		}
	}
	for _, want := range []string{"var(--k-shell-bar, 3.5rem)", "var(--k-shell-side, 15rem)", "var(--k-shell-max, 1200px)"} {
		if !strings.Contains(js, want) {
			t.Errorf("shell.js lacks %q", want)
		}
	}
	if !strings.Contains(css, "body:has(> kigumi-shell)") {
		t.Error("kit.css does not relax the body padding around the shell")
	}
}

func TestShellAutosubmitHelper(t *testing.T) {
	js, _ := renderedFiles(t)
	for _, want := range []string{`document.addEventListener("change", this.#onChange)`,
		`document.removeEventListener("change", this.#onChange)`} {
		if !strings.Contains(js, want) {
			t.Errorf("shell.js lacks %q", want)
		}
	}
	body := block(js, "#pageChange(e) {")
	if body == "" {
		t.Fatal("shell.js has no #pageChange method")
	}
	for _, want := range []string{"HTMLSelectElement", `hasAttribute("data-k-autosubmit")`, "form.requestSubmit()"} {
		if !strings.Contains(body, want) {
			t.Errorf("#pageChange lacks %q", want)
		}
	}
}

func TestThemeToggle(t *testing.T) {
	js, _ := renderedFiles(t)
	for _, want := range []string{
		`matchMedia("(prefers-color-scheme: dark)")`, `"Switch to dark theme"`, `"Switch to light theme"`,
		"Match system theme", `"kigumi.theme"`, `["system", "light", "dark"]`,
	} {
		if !strings.Contains(js, want) {
			t.Errorf("shell.js lacks %q", want)
		}
	}
	// The toggle is two-state: no monitor glyph and no cycling through system.
	for _, bad := range []string{"system: \"M4 4h16", "#cycleTheme", "Theme: ${theme}"} {
		if strings.Contains(js, bad) {
			t.Errorf("shell.js still has %q", bad)
		}
	}
}

const shellTag = `<script type="module" blocking="render" src="/_kigumi/ui/shell.js"></script>`

func TestShellTagRenderBlockingInDocs(t *testing.T) {
	for _, f := range []string{"docs/plugin-pages.md", "../docs/plans/ui-shell-design.md", "web/home.html"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), shellTag) {
			t.Errorf("%s does not load shell.js render-blocking", f)
		}
		if strings.Contains(string(b), `<script type="module" src="/_kigumi/ui/shell.js">`) {
			t.Errorf("%s still has the non-blocking shell tag", f)
		}
	}
}

func TestViewTransitionKeepsOldChrome(t *testing.T) {
	_, css := renderedFiles(t)
	motion := block(css, "@media (prefers-reduced-motion: no-preference)")
	// Hiding the old snapshot blanks the chrome when the new page is revealed
	// before the shell upgrades (a page without blocking="render").
	if strings.Contains(motion, "opacity: 0") {
		t.Error("old header/nav snapshot is hidden during the view transition")
	}
}

func TestShellReviewFixes(t *testing.T) {
	js, _ := renderedFiles(t)
	bare := block(js, `if (this.hasAttribute("bare")) {`)
	if !strings.Contains(bare, "clearCache()") {
		t.Error("bare mode does not clear the chrome cache")
	}
	if !strings.Contains(js, `me.reason?.status === 401`) {
		t.Error("a 401 from /_kigumi/me does not invalidate the cache")
	}
	if !strings.Contains(js, "writeCache(info, cleanNav(nav.value))") {
		t.Error("writeCache does not store the cleaned nav")
	}
	spec := block(js, "#speculate(")
	gi := strings.Index(spec, "if (!me) return;")
	fi := strings.Index(spec, "speculated = true;")
	if gi < 0 || fi < 0 || gi > fi {
		t.Error("#speculate must return before setting the flag when me is unknown")
	}
	if !strings.Contains(spec, `"/api", "/api/*"`) {
		t.Error("#speculate does not exclude bare /api")
	}
	if strings.Contains(js, "Before shell.js loads the page keeps kit.css's padding") {
		t.Error("stale body padding comment")
	}
}
