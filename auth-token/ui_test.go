package main

import (
	"net/http"
	"strings"
	"testing"
)

func TestPages(t *testing.T) {
	g := newRig(t)
	for path, want := range map[string]string{
		"/tokens/":    `data-all="false"`,
		"/tokens/all": `data-all="true"`,
	} {
		rec := g.do("GET", path, "", &alice, nil)
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), want) || !strings.Contains(rec.Body.String(), `src="/tokens/assets/tokens.js"`) {
			t.Errorf("%s: %d %s", path, rec.Code, rec.Body)
		}
		if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "frame-ancestors 'none'") || rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s: headers %v", path, rec.Header())
		}
	}
	rec := g.do("GET", "/elsewhere/", "", &alice, map[string]string{"X-Forwarded-Prefix": "/elsewhere"})
	if !strings.Contains(rec.Body.String(), `src="/elsewhere/assets/tokens.js"`) {
		t.Errorf("mounted elsewhere: %s", rec.Body)
	}
	if rec := g.do("GET", "/tokens", "", nil, nil); rec.Code != http.StatusMovedPermanently {
		t.Errorf("bare mount: %d", rec.Code)
	}
	rec = g.do("GET", "/tokens/assets/tokens.js", "", nil, nil)
	if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/javascript") {
		t.Errorf("script: %d %v", rec.Code, rec.Header())
	}
	if rec := g.do("GET", "/tokens/assets/tokens.js", "", nil, map[string]string{"If-None-Match": assets["/assets/tokens.js"].etag}); rec.Code != http.StatusNotModified {
		t.Errorf("cached script: %d", rec.Code)
	}
	if rec := g.do("GET", "/tokens/nope", "", nil, nil); rec.Code != http.StatusNotFound {
		t.Errorf("unknown page: %d", rec.Code)
	}
	if rec := g.do("POST", "/tokens/", "", nil, nil); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST page: %d", rec.Code)
	}
	if rec := g.do("GET", "/api/tokens/openapi.yml", "", nil, nil); rec.Code != 200 {
		t.Errorf("openapi: %d", rec.Code)
	}
	if rec := g.do("GET", "/api/tokens/other", "", &alice, nil); rec.Code != http.StatusNotFound {
		t.Errorf("unknown API: %d", rec.Code)
	}
}

func TestPageWithoutCreate(t *testing.T) {
	g := newRig(t)
	page := func(as who) string { return g.do("GET", "/tokens/", "", &as, nil).Body.String() }
	if p := page(alice); !strings.Contains(p, `id="new">`) || !strings.Contains(p, `id="no-create" hidden`) {
		t.Errorf("no provider: %s", p)
	}
	g.core.perms = map[string]bool{bob.sub + " auth-token.tokens.create": true}
	g.s.authz.Reset()
	if p := page(alice); !strings.Contains(p, `id="new" hidden>`) || strings.Contains(p, `id="no-create" hidden`) {
		t.Errorf("not allowed: %s", p)
	}
	if p := page(bob); !strings.Contains(p, `id="new">`) {
		t.Errorf("allowed: %s", p)
	}
}
