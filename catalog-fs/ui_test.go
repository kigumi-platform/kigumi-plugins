package main

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func jwt(payload string) string {
	enc := base64.RawURLEncoding.EncodeToString
	return enc([]byte(`{"alg":"none"}`)) + "." + enc([]byte(payload)) + ".sig"
}

func uiServer(t *testing.T) *server {
	t.Helper()
	s, _ := newTestServer(t)
	root := t.TempDir()
	writeFile(t, root, "all.yaml", relFixture)
	writeFile(t, root, "evil.yaml", `apiVersion: kigumi/v1
kind: Component
metadata:
  name: evil
  title: "<script>alert('t')</script>"
  description: "<img src=x onerror=alert(1)>"
  labels: {"a<b": "c&d"}
spec: {type: "<b>x</b>"}
`)
	configure(t, s, root, "")
	return s
}

func get(s *server, path string, hdr ...string) *httptest.ResponseRecorder {
	return call(s, "GET", path, "", testToken, hdr...)
}

func TestUIList(t *testing.T) {
	s := uiServer(t)
	rec := get(s, "/catalog/")
	if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("%d %s", rec.Code, rec.Header().Get("Content-Type"))
	}
	body := rec.Body.String()
	for _, want := range []string{
		`href="/catalog/component/default/payments"`, `href="/catalog/api/ext/bank-api"`,
		`href="/catalog/?kind=Group"`, `href="/catalog/problems"`, `name="q"`, `action="/catalog/"`,
		"Payments Service",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(body, "<script") {
		t.Error("<script in output")
	}

	body = get(s, "/catalog/?kind=group").Body.String()
	if !strings.Contains(body, "team-a") || strings.Contains(body, `href="/catalog/component/default/payments"`) {
		t.Errorf("kind filter wrong")
	}
	body = get(s, "/catalog/?q=ledg").Body.String()
	if !strings.Contains(body, "ledger") || strings.Contains(body, `href="/catalog/component/default/payments"`) {
		t.Errorf("search wrong")
	}
	if body := get(s, "/catalog/?q=zzzz").Body.String(); !strings.Contains(body, "No entities") {
		t.Error("empty state missing")
	}
}

func TestUIDetail(t *testing.T) {
	s := uiServer(t)
	rec := get(s, "/catalog/component/default/payments")
	if rec.Code != 200 {
		t.Fatalf("%d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"Payments Service", "Handles Cards", "tier", "gold",
		"type: service", "owner: group:default/team-a", // spec as YAML
		"ownedBy", `href="/catalog/group/default/team-a"`,
		"dependsOn", `href="/catalog/component/default/ledger"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in detail page", want)
		}
	}
	// consumesApi points at a missing entity: shown, but not as a link.
	if !strings.Contains(body, "api:default/bank-api") || strings.Contains(body, `href="/catalog/api/default/bank-api"`) {
		t.Error("dangling relation should be text, not a link")
	}
	if rec := get(s, "/catalog/Component/default/PAYMENTS"); rec.Code != 200 {
		t.Errorf("case-insensitive lookup: %d", rec.Code)
	}
}

func TestUIProblems(t *testing.T) {
	s := uiServer(t)
	rec := get(s, "/catalog/problems")
	body := rec.Body.String()
	if rec.Code != 200 || !strings.Contains(body, "all.yaml") || !strings.Contains(body, "api:default/bank-api") {
		t.Fatalf("%d %s", rec.Code, body)
	}
	s2, _ := newTestServer(t)
	configure(t, s2, t.TempDir(), "")
	if body := get(s2, "/catalog/problems").Body.String(); !strings.Contains(body, "No problems") {
		t.Error("empty state missing")
	}
}

func TestUINotFound(t *testing.T) {
	s := uiServer(t)
	for _, p := range []string{"/catalog/component/default/nope", "/catalog/nothing", "/catalog/a/b/c/d", "/other/", "/"} {
		rec := get(s, p)
		if rec.Code != 404 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
			t.Errorf("%s: %d", p, rec.Code)
		}
	}
	if body := get(s, "/catalog/component/default/nope").Body.String(); !strings.Contains(body, `href="/catalog/"`) {
		t.Error("404 page should link back to the list")
	}
	rec := get(s, "/catalog")
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/catalog/" {
		t.Errorf("no-slash mount: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if rec := call(s, "POST", "/catalog/", "", testToken); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST: %d", rec.Code)
	}
}

func TestUIUnconfigured(t *testing.T) {
	s, _ := newTestServer(t)
	if rec := get(s, "/catalog/"); rec.Code != 503 {
		t.Fatal(rec.Code)
	}
}

func TestUIForwardedPrefix(t *testing.T) {
	s := uiServer(t)
	body := get(s, "/portal/cat/", "X-Forwarded-Prefix", "/portal/cat").Body.String()
	if !strings.Contains(body, `href="/portal/cat/component/default/payments"`) || strings.Contains(body, `"/catalog/`) {
		t.Errorf("links not built from X-Forwarded-Prefix")
	}
	if rec := get(s, "/portal/cat/problems", "X-Forwarded-Prefix", "/portal/cat/"); rec.Code != 200 {
		t.Errorf("trailing slash in prefix: %d", rec.Code)
	}
	for _, bad := range []string{"//evil.example", "javascript:alert(1)", "/a b", `/"onmouseover=`, "evil-prefix"} {
		rec := get(s, "/catalog/", "X-Forwarded-Prefix", bad)
		body := rec.Body.String()
		if rec.Code != 200 || strings.Contains(body, "evil.example") || strings.Contains(body, "onmouseover") || strings.Contains(body, "javascript") || !strings.Contains(body, `href="/catalog/problems"`) {
			t.Errorf("prefix %q: %d, not rejected", bad, rec.Code)
		}
	}
}

func TestUIIdentity(t *testing.T) {
	s := uiServer(t)
	cases := []struct {
		hdr  string
		want []string
		not  string
	}{
		{jwt(`{"sub":"alice","name":"Alice A"}`), []string{"Alice A", "alice"}, "guest"},
		{jwt(`{"sub":"bob"}`), []string{"bob"}, "guest"},
		{jwt(`{"sub":"anon","guest":true}`), []string{"guest"}, "anon"},
		{jwt(`{"sub":"<b>x</b>","name":"<i>n</i>"}`), []string{"&lt;i&gt;n&lt;/i&gt;"}, "<i>n</i>"},
		{"garbage", nil, "garbage"},
		{"a.!!!.c", nil, "a.!!!"},
	}
	for _, c := range cases {
		rec := get(s, "/catalog/", "X-Kigumi-Identity", c.hdr)
		if rec.Code != 200 {
			t.Fatalf("%s: %d", c.hdr, rec.Code)
		}
		body := rec.Body.String()
		for _, w := range c.want {
			if !strings.Contains(body, w) {
				t.Errorf("identity %s: missing %q", c.hdr, w)
			}
		}
		if strings.Contains(body, c.not) {
			t.Errorf("identity %s: should not contain %q", c.hdr, c.not)
		}
	}
}

func TestUIEscapesEntityContent(t *testing.T) {
	s := uiServer(t)
	for _, p := range []string{"/catalog/", "/catalog/component/default/evil", "/catalog/?q=evil"} {
		body := get(s, p).Body.String()
		for _, raw := range []string{"<script>alert", "<img src=x", "<b>x</b>", "a<b", "c&d"} {
			if strings.Contains(body, raw) {
				t.Errorf("%s: unescaped %q", p, raw)
			}
		}
	}
	if body := get(s, "/catalog/component/default/evil").Body.String(); !strings.Contains(body, "&lt;script&gt;") {
		t.Error("expected escaped title")
	}
	// The search term is reflected into the page; it must be escaped too.
	if body := get(s, `/catalog/?q=%22%3E%3Cscript%3Ex`).Body.String(); strings.Contains(body, "<script>x") {
		t.Error("search term reflected unescaped")
	}
}
