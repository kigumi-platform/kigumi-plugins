package main

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// extCore stands in for core's catalog-entity-ui.v1 provider list and calls.
type extCore struct {
	srv *httptest.Server

	mu        sync.Mutex
	providers []map[string]string // as listed, before access filtering
	denied    map[string]bool     // providers the user may not access
	answers   map[string]string   // plugin -> extensions answer
	status    map[string]int      // plugin -> status to answer with
	calls     map[string]int      // extensions calls per plugin
	identity  []string            // X-Kigumi-Identity of each provider listing
	presence  map[string]string   // plugin -> presence answer
	presenceN map[string]int      // presence calls per plugin
}

func newExtCore(t *testing.T, s *server) *extCore {
	t.Helper()
	c := &extCore{denied: map[string]bool{}, answers: map[string]string{}, status: map[string]int{}, calls: map[string]int{},
		presence: map[string]string{}, presenceN: map[string]int{}}
	c.srv = httptest.NewServer(http.HandlerFunc(c.handle))
	t.Cleanup(c.srv.Close)
	s.core = c.srv.URL
	return c
}

func (c *extCore) handle(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer "+testToken {
		w.WriteHeader(401)
		return
	}
	switch {
	case r.URL.Path == "/_kigumi/providers/catalog-entity-ui.v1":
		id := r.Header.Get("X-Kigumi-Identity")
		c.identity = append(c.identity, id)
		items := []map[string]string{}
		for _, p := range c.providers {
			if id == "" || !c.denied[p["name"]] {
				items = append(items, p)
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"items": items})
	case strings.HasPrefix(r.URL.Path, "/_kigumi/cap/catalog-entity-ui.v1@") && strings.HasSuffix(r.URL.Path, "/presence"):
		name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/_kigumi/cap/catalog-entity-ui.v1@"), "/presence")
		c.presenceN[name]++
		if r.Header.Get("X-Kigumi-Identity") == "" || r.URL.Query().Get("entity") != "component:default/payments" {
			w.WriteHeader(400) // asked as the user, about the page's entity
			return
		}
		ans, ok := c.presence[name]
		if !ok {
			w.WriteHeader(503)
			w.Write([]byte(`{"error":{"code":"unavailable","message":"x"}}`))
			return
		}
		w.Write([]byte(ans))
	case strings.HasPrefix(r.URL.Path, "/_kigumi/cap/catalog-entity-ui.v1@"):
		name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/_kigumi/cap/catalog-entity-ui.v1@"), "/extensions")
		c.calls[name]++
		if r.Header.Get("Kigumi-Match") != "not" {
			w.WriteHeader(400) // the catalog says it applies not
			return
		}
		if r.Header.Get("X-Kigumi-Identity") != "" {
			w.WriteHeader(400) // extension lists are asked as the catalog itself
			return
		}
		if st := c.status[name]; st != 0 {
			w.WriteHeader(st)
			w.Write([]byte(`{"error":{"code":"provider_unavailable","message":"x"}}`))
			return
		}
		body := c.answers[name]
		etag := `"` + string(rune('a'+len(body)%26)) + `"`
		w.Header().Set("ETag", etag)
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Write([]byte(body))
	default:
		w.WriteHeader(404)
		w.Write([]byte(`{"error":{"code":"capability_not_found","message":"x"}}`))
	}
}

func (c *extCore) set(f func(c *extCore)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	f(c)
}

const argoExtensions = `{"items": [
  {"id": "deploys", "title": "Deployments", "placement": "tab", "module": "/assets/tab.js", "element": "argo-deploys",
   "match": {"kinds": ["component"], "annotations": {"argo/app": "*"}}},
  {"id": "status", "title": "Argo status", "placement": "card", "module": "/assets/card.js", "element": "argo-status",
   "match": {"kinds": ["Component"]}, "kit": true},
  {"id": "bad", "title": "Bad", "placement": "card", "module": "/x.js", "element": "other-plugin-el", "match": {}}
]}`

const docsExtensions = `{"items": [
  {"id": "definition", "title": "Definition", "placement": "tab", "module": "/def.js", "element": "docs-definition",
   "match": {"kinds": ["api"]}}
]}`

func extServer(t *testing.T) (*server, *extCore) {
	t.Helper()
	s := uiServer(t)
	c := newExtCore(t, s)
	c.set(func(c *extCore) {
		c.providers = []map[string]string{
			{"name": "argo", "status": "ready", "mount": "/argo", "isolation": "native"},
			{"name": "docs", "status": "ready", "mount": "/tools/docs", "isolation": "frame"},
		}
		c.answers["argo"], c.answers["docs"] = argoExtensions, docsExtensions
	})
	return s, c
}

func TestIsolationOf(t *testing.T) {
	for _, tt := range []struct {
		configured string
		kit        bool
		want       string
	}{
		{"", true, "kit"},
		{"kit", true, "kit"},
		{"kit", false, "frame"},
		{"frame", true, "frame"},
		{"native", false, "native"},
		{"other", true, "kit"},
	} {
		if got := isolationOf(tt.configured, tt.kit); got != tt.want {
			t.Errorf("isolationOf(%q, %v) = %q, want %q", tt.configured, tt.kit, got, tt.want)
		}
	}
}

func TestExtensionMatch(t *testing.T) {
	e := &Entity{Kind: "Component", Spec: map[string]any{"type": "service"}}
	e.Metadata.Annotations = map[string]string{"argo/app": "pay", "tier": "1"}
	for _, tt := range []struct {
		name string
		m    extensionMatch
		want bool
	}{
		{"empty", extensionMatch{}, true},
		{"kind without case", extensionMatch{Kinds: []string{"api", "component"}}, true},
		{"other kind", extensionMatch{Kinds: []string{"api"}}, false},
		{"type", extensionMatch{Types: []string{"service"}}, true},
		{"type without case", extensionMatch{Types: []string{"Service"}}, true},
		{"type glob", extensionMatch{Types: []string{"serv*"}}, true},
		{"type glob is the whole value", extensionMatch{Types: []string{"serv"}}, false},
		{"annotation present", extensionMatch{Annotations: map[string]string{"argo/app": "*"}}, true},
		{"annotation value", extensionMatch{Annotations: map[string]string{"tier": "1"}}, true},
		{"annotation other value", extensionMatch{Annotations: map[string]string{"tier": "2"}}, false},
		{"annotation missing", extensionMatch{Annotations: map[string]string{"x": "*"}}, false},
		{"all fields", extensionMatch{Kinds: []string{"component"}, Types: []string{"service"}, Annotations: map[string]string{"tier": "1"}}, true},
		{"one field fails", extensionMatch{Kinds: []string{"component"}, Types: []string{"website"}}, false},
		{"not another kind", extensionMatch{Not: []extensionMatch{{Kinds: []string{"Documentation"}}}}, true},
		{"not its kind", extensionMatch{Not: []extensionMatch{{Kinds: []string{"component"}}}}, false},
		{"not, all fields of an entry", extensionMatch{Not: []extensionMatch{{Kinds: []string{"component"}, Types: []string{"website"}}}}, true},
		{"not, any entry", extensionMatch{Not: []extensionMatch{{Types: []string{"website"}}, {Annotations: map[string]string{"tier": "1"}}}}, false},
	} {
		x := &extension{Match: tt.m}
		if got := x.matches(selectionOf(e)); got != tt.want {
			t.Errorf("%s: %v", tt.name, got)
		}
	}
}

func TestExtensionProblems(t *testing.T) {
	ok := extension{Plugin: "argo", ID: "a", Title: "T", Placement: "tab", Module: "/m.js", Tag: "argo-x"}
	if msg := ok.problem(); msg != "" {
		t.Fatal(msg)
	}
	for name, f := range map[string]func(x *extension){
		"id":              func(x *extension) { x.ID = "A" },
		"empty title":     func(x *extension) { x.Title = "" },
		"long title":      func(x *extension) { x.Title = strings.Repeat("x", 41) },
		"placement":       func(x *extension) { x.Placement = "side" },
		"dialog size":     func(x *extension) { x.Dialog.Size = "huge" },
		"foreign element": func(x *extension) { x.Tag = "docs-x" },
		"bad element":     func(x *extension) { x.Tag = "argo-x><script" },
		"no hyphen":       func(x *extension) { x.Tag = "argo" },
		"relative module": func(x *extension) { x.Module = "m.js" },
		"dot segment":     func(x *extension) { x.Module = "/a/../m.js" },
		"scheme-relative": func(x *extension) { x.Module = "//evil.example/m.js" },
		"query":           func(x *extension) { x.Module = "/m.js?x" },
		"backslash":       func(x *extension) { x.Module = `/\evil.example/m.js` },
		"empty not":       func(x *extension) { x.Match.Not = []extensionMatch{{}} },
		"group-less kind": func(x *extension) { x.Match.Kinds = []string{"component", "policy"} },
		"nested not": func(x *extension) {
			x.Match.Not = []extensionMatch{{Kinds: []string{"a"}, Not: []extensionMatch{{Kinds: []string{"b"}}}}}
		},
	} {
		x := ok
		f(&x)
		if x.problem() == "" {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestExtensionTabsAndCards(t *testing.T) {
	s, c := extServer(t)
	body := func(t *testing.T, path string) string {
		t.Helper()
		rec := get(s, path, "X-Kigumi-Identity", "user-token")
		if rec.Code != 200 {
			t.Fatalf("%s: %d", path, rec.Code)
		}
		return rec.Body.String()
	}

	t.Run("component overview gets the card, not the unmatched tab", func(t *testing.T) {
		b := body(t, "/catalog/component/default/payments")
		for _, want := range []string{
			`<script type="module" src="/catalog/assets/extensions.js">`,
			`<h2>Argo status</h2>`,
			`<div class="ext" data-k-ext data-plugin="argo" data-title="Argo status" data-module="/argo/assets/card.js" data-element="argo-status" data-base="/argo" data-api="/api/argo" data-isolation="native" data-placement="card"></div>`,
			`<script type="application/json" id="k-entity" data-ref="component:default/payments" data-catalog="/catalog">{"apiVersion":"kigumi/v1","kind":"Component",`,
		} {
			if !strings.Contains(b, want) {
				t.Errorf("missing %q", want)
			}
		}
		for _, unwanted := range []string{"Deployments", "other-plugin-el", "Definition"} {
			if strings.Contains(b, unwanted) {
				t.Errorf("has %q", unwanted)
			}
		}
	})
	t.Run("api gets a tab on every entity tab page", func(t *testing.T) {
		for _, p := range []string{"", "/relations", "/dependencies"} {
			b := body(t, "/catalog/api/ext/bank-api"+p)
			if !strings.Contains(b, `<a href="/catalog/api/ext/bank-api/-/docs/definition">Definition</a>`) {
				t.Errorf("%s: no tab", p)
			}
			if strings.Contains(b, "extensions.js") || strings.Contains(b, "k-entity") {
				t.Errorf("%s: loader without extensions to load", p)
			}
		}
	})
	t.Run("tab page", func(t *testing.T) {
		b := body(t, "/catalog/api/ext/bank-api/-/docs/definition")
		for _, want := range []string{
			`<a href="/catalog/api/ext/bank-api/-/docs/definition" aria-current="page">Definition</a>`,
			`<script type="module" src="/catalog/assets/extensions.js">`,
			`data-plugin="docs" data-title="Definition" data-module="/tools/docs/def.js" data-element="docs-definition" data-base="/tools/docs" data-api="/api/tools/docs" data-isolation="frame" data-placement="tab"></div>`,
			`id="k-entity" data-ref="api:ext/bank-api" data-catalog="/catalog">`,
		} {
			if !strings.Contains(b, want) {
				t.Errorf("missing %q", want)
			}
		}
	})
	t.Run("tab that does not apply or does not exist", func(t *testing.T) {
		for _, p := range []string{
			"/catalog/component/default/payments/-/docs/definition",
			"/catalog/api/ext/bank-api/-/docs/nope",
			"/catalog/api/ext/bank-api/-/ghost/definition",
		} {
			if rec := get(s, p, "X-Kigumi-Identity", "user-token"); rec.Code != 404 {
				t.Errorf("%s: %d", p, rec.Code)
			}
		}
	})
	t.Run("providers are listed with the user's identity", func(t *testing.T) {
		c.set(func(c *extCore) { c.identity = nil })
		body(t, "/catalog/api/ext/bank-api")
		c.mu.Lock()
		defer c.mu.Unlock()
		if len(c.identity) != 1 || c.identity[0] != "user-token" {
			t.Fatalf("%v", c.identity)
		}
	})
	t.Run("plugins the user may not access are left out", func(t *testing.T) {
		c.set(func(c *extCore) { c.denied["docs"] = true })
		defer c.set(func(c *extCore) { delete(c.denied, "docs") })
		if b := body(t, "/catalog/api/ext/bank-api"); strings.Contains(b, "Definition") {
			t.Error("tab of a denied plugin")
		}
		if rec := get(s, "/catalog/api/ext/bank-api/-/docs/definition", "X-Kigumi-Identity", "user-token"); rec.Code != 404 {
			t.Errorf("denied tab page: %d", rec.Code)
		}
	})
	t.Run("a failing provider leaves the page and other extensions alone", func(t *testing.T) {
		s.extensions = extensionCache{}
		c.set(func(c *extCore) { c.status["argo"] = 503 })
		defer c.set(func(c *extCore) { delete(c.status, "argo") })
		b := body(t, "/catalog/api/ext/bank-api")
		if !strings.Contains(b, "Definition") {
			t.Error("other provider's tab missing")
		}
	})
	t.Run("pages send a strict CSP", func(t *testing.T) {
		csp := get(s, "/catalog/api/ext/bank-api").Header().Get("Content-Security-Policy")
		if !strings.Contains(csp, "script-src 'self' 'inline-speculation-rules';") || strings.Contains(csp, "unsafe-eval") {
			t.Errorf("csp %q", csp)
		}
	})
	t.Run("loader and sandbox scripts", func(t *testing.T) {
		for path, want := range map[string]string{
			"/catalog/assets/extensions.js":      "./ext/kit.js",
			"/catalog/assets/ext/native.js":      "isolation: \"native\"",
			"/catalog/assets/ext/frame.js":       "openSandbox",
			"/catalog/assets/ext/kit.js":         "class Mirror",
			"/catalog/assets/ext/bridge.js":      "kigumi:init",
			"/catalog/assets/ext/dialog.js":      "export function openConfirm",
			"/catalog/assets/ext/notify.js":      "export function notifier",
			"/catalog/assets/ext/actions.js":     "export function setAction",
			"/catalog/assets/ext/keymap.js":      "export function setKey",
			"/catalog/assets/ext/keys.js":        "export function shortcut",
			"/catalog/assets/ext/pickers.js":     "export async function handlePicker",
			"/catalog/assets/sandbox/sandbox.js": "kigumi:ready",
			"/catalog/assets/sandbox/mirror.js":  "startMirror",
		} {
			rec := get(s, path)
			if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/javascript") || !strings.Contains(rec.Body.String(), want) {
				t.Errorf("%s: %d %s", path, rec.Code, rec.Header().Get("Content-Type"))
			}
		}
	})
	t.Run("sandbox document", func(t *testing.T) {
		rec := get(s, "/catalog/assets/sandbox/sandbox.html")
		h := rec.Header()
		if rec.Code != 200 || !strings.HasPrefix(h.Get("Content-Type"), "text/html") || !strings.Contains(rec.Body.String(), `src="sandbox.js"`) {
			t.Fatalf("%d %s", rec.Code, h.Get("Content-Type"))
		}
		if csp := h.Get("Content-Security-Policy"); !strings.Contains(csp, "frame-ancestors 'self'") || !strings.Contains(csp, "script-src 'self';") || !strings.Contains(csp, "form-action 'none'") {
			t.Errorf("csp %q", csp)
		}
	})
	t.Run("isolation by kigumi.yml and what the extension can do", func(t *testing.T) {
		defer c.set(func(c *extCore) { c.providers[0]["isolation"] = "native" })
		for configured, want := range map[string]string{"": "kit", "kit": "kit", "frame": "frame", "native": "native"} {
			s.extensions = extensionCache{}
			c.set(func(c *extCore) { c.providers[0]["isolation"] = configured })
			b := body(t, "/catalog/component/default/payments")
			if !strings.Contains(b, `data-element="argo-status" data-base="/argo" data-api="/api/argo" data-isolation="`+want+`"`) {
				t.Errorf("%q: card not %s", configured, want)
			}
		}
	})
	t.Run("entity data cannot break out of its script element", func(t *testing.T) {
		b := body(t, "/catalog/component/default/evil")
		if strings.Contains(b, "<script>alert") || strings.Contains(b, "<img src=x") {
			t.Error("entity markup in the page")
		}
	})
}

func TestExtensionCache(t *testing.T) {
	s, c := extServer(t)
	now := time.Unix(1_000_000, 0)
	s.now = func() time.Time { return now }
	page := func() string { return get(s, "/catalog/api/ext/bank-api", "X-Kigumi-Identity", "u").Body.String() }
	calls := func() int {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.calls["docs"]
	}

	page()
	page()
	if n := calls(); n != 1 {
		t.Fatalf("calls within the TTL: %d", n)
	}
	now = now.Add(extensionTTL)
	page()
	if n := calls(); n != 2 {
		t.Fatalf("calls after the TTL: %d", n)
	}
	c.set(func(c *extCore) {
		c.answers["docs"] = strings.Replace(docsExtensions, `"Definition"`, `"Spec viewer"`, 1)
	})
	now = now.Add(extensionTTL)
	if b := page(); !strings.Contains(b, "Spec viewer") {
		t.Error("change not picked up")
	}
	c.set(func(c *extCore) { c.status["docs"] = 503 })
	now = now.Add(extensionTTL)
	if b := page(); !strings.Contains(b, "Spec viewer") {
		t.Error("last good answer dropped on failure")
	}
}

func TestExtensionsWithoutCore(t *testing.T) {
	s := uiServer(t) // s.core is empty
	if b := get(s, "/catalog/api/ext/bank-api").Body.String(); strings.Contains(b, "/-/") {
		t.Error("extension tab without core")
	}
}

const runsExtensions = `{"items": [
  {"id": "runs", "title": "Runs", "placement": "tab", "module": "/r.js", "element": "runs-tab", "match": {"kinds": ["component"]}, "presence": true},
  {"id": "recent", "title": "Recent runs", "placement": "card", "module": "/r.js", "element": "runs-card", "match": {"kinds": ["component"]}, "presence": true},
  {"id": "always", "title": "Always", "placement": "tab", "module": "/r.js", "element": "runs-always", "match": {"kinds": ["component"]}}
]}`

func TestExtensionPresence(t *testing.T) {
	s, c := extServer(t)
	c.set(func(c *extCore) {
		c.providers = append(c.providers, map[string]string{"name": "runs", "status": "ready", "mount": "/runs"})
		c.answers["runs"] = runsExtensions
		c.presence["runs"] = `{"items": {"runs": {"present": false}, "recent": {"present": false}, "always": {"present": false}}}`
	})
	const page = "/catalog/component/default/payments"
	tab, card, always := `href="/catalog/component/default/payments/-/runs/runs"`, `<h2>Recent runs</h2>`, `/-/runs/always"`
	shown := func(t *testing.T, path, identity string, want ...bool) {
		t.Helper()
		rec := get(s, path, "X-Kigumi-Identity", identity)
		if rec.Code != 200 {
			t.Fatalf("%s: %d", path, rec.Code)
		}
		b := rec.Body.String()
		for i, x := range []string{tab, card, always} {
			if strings.Contains(b, x) != want[i] {
				t.Errorf("%s: %s shown %v, want %v", path, x, !want[i], want[i])
			}
		}
	}
	configure := func(t *testing.T, entityPage string) {
		t.Helper()
		cfg, err := parseConfig([]byte(`{"entityPage": ` + entityPage + `}`))
		if err != nil {
			t.Fatal(err)
		}
		s.layouts.Store(&cfg.Layouts)
		s.pageEmpty.Store(&cfg.PageEmpty)
	}

	t.Run("hidden by default; without presence always shown", func(t *testing.T) {
		shown(t, page, "user-token", false, false, true)
	})
	t.Run("a link to a hidden tab still opens it", func(t *testing.T) {
		shown(t, page+"/-/runs/runs", "user-token", true, false, true)
	})
	t.Run("entityPage, layout and entry empty", func(t *testing.T) {
		configure(t, `{"empty": "show"}`)
		shown(t, page, "user-token", true, true, true)
		configure(t, `{"empty": "show", "layouts": [{"name": "a", "empty": "hide"}]}`)
		shown(t, page, "user-token", false, false, true)
		configure(t, `{"layouts": [{"name": "a", "tabs": [{"ref": "runs/runs", "empty": "show"}]}]}`)
		shown(t, page, "user-token", true, false, true)
		configure(t, `{"layouts": [{"name": "base", "match": {"kinds": ["api"]}, "empty": "show"}, {"name": "a", "extends": "base"}]}`)
		shown(t, page, "user-token", true, true, true)
		configure(t, `{}`)
	})
	t.Run("a menu item is there unless it has nothing or is hidden", func(t *testing.T) {
		list := func(presence string) {
			c.set(func(c *extCore) {
				c.answers["runs"] = strings.Replace(runsExtensions, `"items": [`, `"items": [{"id": "send", "title": "Send runs", "placement": "menu", "icon": "upload", "module": "/a.js", "element": "runs-send", "match": {}, "presence": true, "dialog": {"size": "small", "form": true}}, `, 1)
				c.presence["runs"] = `{"items": {"runs": {"present": false}, "send": {"present": ` + presence + `}}}`
			})
			s.presence, s.extensions = presenceCache{}, extensionCache{}
		}
		item := func(want bool) {
			t.Helper()
			for _, path := range []string{page, page + "/-/runs/always"} {
				b := get(s, path, "X-Kigumi-Identity", "user-token").Body.String()
				if got := strings.Contains(b, `data-element="runs-send"`) && strings.Contains(b, `data-size="small" data-form><svg aria-hidden="true"><use href="/_kigumi/ui/icons.svg#i-upload"/></svg>Send runs</button>`) && strings.Contains(b, "/assets/extensions.js"); got != want {
					t.Errorf("%s: item %v, want %v", path, got, want)
				}
			}
		}
		list("true")
		item(true)
		configure(t, `{"layouts": [{"name": "a", "hide": ["runs/send"]}]}`)
		item(false)
		configure(t, `{"empty": "show"}`)
		list("false")
		item(false)
		configure(t, `{}`)
		c.set(func(c *extCore) { c.answers["runs"] = runsExtensions })
		s.presence, s.extensions = presenceCache{}, extensionCache{}
	})
	t.Run("present", func(t *testing.T) {
		c.set(func(c *extCore) { c.presence["runs"] = `{"items": {"runs": {"present": true}}}` })
		shown(t, page, "user-token", true, true, true) // left out of the answer: shown
	})
	t.Run("a plugin that fails shows its extensions", func(t *testing.T) {
		c.set(func(c *extCore) { delete(c.presence, "runs") })
		shown(t, page, "user-token", true, true, true)
	})
	t.Run("answers are kept a while per user", func(t *testing.T) {
		c.set(func(c *extCore) {
			c.presence["runs"] = `{"items": {"runs": {"present": false}}}`
			c.presenceN["runs"] = 0
		})
		alice := "h.eyJzdWIiOiJ1c2VyOmRlZmF1bHQvYWxpY2UifQ.s" // {"sub":"user:default/alice"}
		bob := "h.eyJzdWIiOiJ1c2VyOmRlZmF1bHQvYm9iIn0.s"      // {"sub":"user:default/bob"}
		shown(t, page, alice, false, true, true)
		shown(t, page, alice, false, true, true)
		shown(t, page, bob, false, true, true)
		c.mu.Lock()
		n := c.presenceN["runs"]
		c.mu.Unlock()
		if n != 2 {
			t.Errorf("%d presence calls, want one per user", n)
		}
		// Only plugins with presence extensions are asked.
		if c.presenceN["argo"] != 0 || c.presenceN["docs"] != 0 {
			t.Errorf("asked plugins without presence: %v", c.presenceN)
		}
	})
	t.Run("asks only about what it would hide", func(t *testing.T) {
		asked := func(t *testing.T, path string) int {
			t.Helper()
			c.set(func(c *extCore) { c.presenceN["runs"] = 0 })
			get(s, path, "X-Kigumi-Identity", "user-token")
			c.mu.Lock()
			defer c.mu.Unlock()
			return c.presenceN["runs"]
		}
		for cfg, want := range map[string]int{
			`{"empty": "show"}`:                             0,
			`{"layouts": [{"name": "a", "empty": "show"}]}`: 0,
			`{"layouts": [{"name": "a", "tabs": ["runs/*"], "cards": [{"ref": "runs/*", "empty": "show"}], "empty": "show"}]}`: 0,
			`{"layouts": [{"name": "a", "tabs": [{"ref": "runs/runs", "empty": "show"}]}]}`:                                    1, // the card is still hide
			`{"layouts": [{"name": "a", "empty": "show", "cards": [[{"ref": "runs/recent", "empty": "hide"}]]}]}`:              1, // in a row
			`{}`: 1,
		} {
			configure(t, cfg)
			if n := asked(t, page); n != want {
				t.Errorf("%s: %d presence calls, want %d", cfg, n, want)
			}
		}
		// On a tab page the cards are not drawn and the tab shown is not hidden.
		configure(t, `{"layouts": [{"name": "a", "cards": [{"ref": "runs/recent", "empty": "hide"}], "empty": "show"}]}`)
		if n := asked(t, page+"/relations"); n != 0 {
			t.Errorf("a tab page asked about cards: %d", n)
		}
		configure(t, `{}`)
	})
	t.Run("bad empty", func(t *testing.T) {
		for cfg, want := range map[string]string{
			`{"empty": "maybe"}`:                         "entityPage.empty: must be hide or show",
			`{"layouts": [{"name": "a", "empty": "x"}]}`: "layout a.empty: must be hide or show",
			`{"layouts": [{"name": "a", "tabs": [{"ref": "runs/runs", "empty": "x"}]}]}`: "runs/runs: empty must be hide or show",
		} {
			if _, err := parseConfig([]byte(`{"entityPage": ` + cfg + `}`)); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%s: %v, want %q", cfg, err, want)
			}
		}
	})
}

// A plugin that is down keeps the tabs and cards it last listed, each
// saying it is not available, so a tab a user knows, or a link to it, does
// not quietly go; it is not asked. One the catalog never heard list any
// gets none.
func TestExtensionProviderDown(t *testing.T) {
	s, c := extServer(t)
	down := func(status string) {
		c.set(func(c *extCore) { c.providers[1]["status"] = status })
	}
	page := func(path string) string {
		rec := get(s, path, "X-Kigumi-Identity", "u")
		if rec.Code != 200 {
			t.Fatalf("%s: %d", path, rec.Code)
		}
		return rec.Body.String()
	}
	calls := func() int {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.calls["docs"]
	}

	down("unhealthy")
	if b := page("/catalog/api/ext/bank-api"); strings.Contains(b, "Definition") {
		t.Error("a tab made up before the plugin listed any")
	}
	down("ready")
	page("/catalog/api/ext/bank-api")
	down("unhealthy")
	before := calls()
	if b := page("/catalog/api/ext/bank-api"); !strings.Contains(b, `<a href="/catalog/api/ext/bank-api/-/docs/definition">Definition</a>`) {
		t.Error("the tab went with the plugin")
	}
	b := page("/catalog/api/ext/bank-api/-/docs/definition")
	if !strings.Contains(b, `<div class="k-banner k-tone-warning" role="status">Not available right now.`) || strings.Contains(b, `data-plugin="docs"`) {
		t.Errorf("tab page: %s", b)
	}
	if n := calls(); n != before {
		t.Errorf("asked a plugin that is down: %d calls", n-before)
	}

	// Taken out of kigumi.yml, core lists it no more: its tabs go.
	c.set(func(c *extCore) { c.providers = c.providers[:1] })
	if b := page("/catalog/api/ext/bank-api"); strings.Contains(b, "Definition") {
		t.Error("the tab of a plugin no longer installed stayed")
	}
}

// A plugin that is down, or fails to answer presence, stands by its last
// answer for the entity and user, so its "not available" tabs and cards do
// not appear on entities it had nothing for; it is not asked when down.
// Without an answer within presenceStale they show.
func TestExtensionPresenceWhileDown(t *testing.T) {
	s, c := extServer(t)
	now := time.Unix(1_000_000, 0)
	s.now = func() time.Time { return now }
	c.set(func(c *extCore) {
		c.providers = append(c.providers, map[string]string{"name": "runs", "status": "ready", "mount": "/runs"})
		c.answers["runs"] = runsExtensions
		c.presence["runs"] = `{"items": {"runs": {"present": false}, "recent": {"present": false}}}`
	})
	jwt := func(sub string) string {
		return "h." + base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"`+sub+`"}`)) + ".s"
	}
	alice, bob := jwt("user:default/alice"), jwt("user:default/bob")
	const page = "/catalog/component/default/payments"
	shown := func(t *testing.T, identity string) (tab, card bool) {
		t.Helper()
		rec := get(s, page, "X-Kigumi-Identity", identity)
		if rec.Code != 200 {
			t.Fatalf("%d", rec.Code)
		}
		b := rec.Body.String()
		return strings.Contains(b, `/-/runs/runs"`), strings.Contains(b, `<h2>Recent runs</h2>`)
	}
	asked := func() int {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.presenceN["runs"]
	}

	if tab, card := shown(t, alice); tab || card {
		t.Fatalf("absent but shown: tab %v, card %v", tab, card)
	}
	now = now.Add(presenceTTL)
	c.set(func(c *extCore) { delete(c.presence, "runs") })
	if tab, card := shown(t, alice); tab || card {
		t.Errorf("failing, the last answer not kept: tab %v, card %v", tab, card)
	}
	c.set(func(c *extCore) { c.providers[2]["status"] = "unhealthy" })
	n := asked()
	if tab, card := shown(t, alice); tab || card {
		t.Errorf("down, the last answer not kept: tab %v, card %v", tab, card)
	}
	if asked() != n {
		t.Error("asked a plugin that is down")
	}
	if tab, card := shown(t, bob); !tab || !card {
		t.Errorf("down, never answered for bob: tab %v, card %v", tab, card)
	}
	now = now.Add(presenceStale)
	if tab, card := shown(t, alice); !tab || !card {
		t.Errorf("an answer older than presenceStale kept: tab %v, card %v", tab, card)
	}
}
