package main

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

const testToken = "test-token"

func TestMain(m *testing.M) {
	// The tests run this test binary as the --render child.
	if os.Getenv("DIAGRAM_D2_TEST_RENDER") == "1" {
		os.Exit(renderMain(os.Stdin, os.Stdout, os.Stderr))
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	os.Exit(contracts.Main(m))
}

// testServer is a server whose children are this test binary, which draws
// as --render does (see TestMain).
func testServer(t *testing.T) *server {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	wrapper := t.TempDir() + "/render"
	script := "#!/bin/sh\nDIAGRAM_D2_TEST_RENDER=1 exec " + exe + "\n"
	if err := os.WriteFile(wrapper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return newServer(testToken, wrapper)
}

func call(s http.Handler, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testToken)
	rec := httptest.NewRecorder()
	contracts.Handler(s).ServeHTTP(rec, req)
	return rec
}

func TestLanguages(t *testing.T) {
	rec := call(testServer(t), "GET", "/_kigumi/cap/diagram.v1/languages", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"name":"d2"`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestRender(t *testing.T) {
	s := testServer(t)
	light := call(s, "POST", "/_kigumi/cap/diagram.v1/render", `{"language": "d2", "source": "api -> db: writes\ndb: {shape: cylinder}"}`)
	if light.Code != http.StatusOK || light.Header().Get("Content-Type") != "image/svg+xml" {
		t.Fatalf("%d %s", light.Code, light.Body)
	}
	svg := light.Body.String()
	for _, want := range []string{"<svg", "writes", `fill="transparent"`, "rx: 8px"} {
		if !strings.Contains(svg, want) {
			t.Errorf("light SVG lacks %q", want)
		}
	}
	for _, unwanted := range []string{"<script", "<?xml"} {
		if strings.Contains(svg, unwanted) {
			t.Errorf("light SVG has %q", unwanted)
		}
	}
	dark := call(s, "POST", "/_kigumi/cap/diagram.v1/render", `{"language": "d2", "source": "api -> db", "theme": "dark"}`)
	if dark.Code != http.StatusOK || !strings.Contains(dark.Body.String(), `fill="#1f1f23"`) {
		t.Errorf("dark: %d, its shapes' colour %v", dark.Code, strings.Contains(dark.Body.String(), "#1f1f23"))
	}
}

// The page shows behind a diagram, but not when it chose its own colours.
func TestRenderBackground(t *testing.T) {
	for source, want := range map[string]string{
		"a -> b":                          `fill="transparent"`,
		"style.fill: \"#abcdef\"\na -> b": `fill="#abcdef"`,
		"vars: {d2-config: {theme-id: 200}}\na -> b": `fill="#1E1E2E" class=" fill-N7"`,
	} {
		svg, err := renderD2(t.Context(), source, "light")
		if err != nil {
			t.Fatal(err)
		}
		_, rect, _ := strings.Cut(string(svg), "<rect")
		if rect, _, _ = strings.Cut(rect, ">"); !strings.Contains(rect, want) {
			t.Errorf("%q: background %s, want %s", source, rect, want)
		}
	}
}

func TestRenderRefuses(t *testing.T) {
	s := testServer(t)
	for _, tc := range []struct {
		name, body string
		code       int
		errCode    string
	}{
		{"bad source", `{"language": "d2", "source": "a -> {"}`, 400, "bad_source"},
		{"import from the host", `{"language": "d2", "source": "...@/etc/passwd"}`, 400, "bad_source"},
		{"unknown layout", `{"language": "d2", "source": "vars: {d2-config: {layout-engine: tala}}\na -> b"}`, 400, "bad_source"},
		{"other language", `{"language": "plantuml", "source": "@startuml"}`, 404, "language_not_found"},
		{"no language", `{"source": "a"}`, 400, "bad_request"},
		{"bad theme", `{"language": "d2", "source": "a", "theme": "blue"}`, 400, "bad_request"},
		{"too big", `{"language": "d2", "source": "` + strings.Repeat("a", maxSourceBytes+1) + `"}`, 413, "too_complex"},
	} {
		rec := call(s, "POST", "/_kigumi/cap/diagram.v1/render", tc.body)
		if rec.Code != tc.code || !strings.Contains(rec.Body.String(), `"code":"`+tc.errCode+`"`) {
			t.Errorf("%s: %d %s", tc.name, rec.Code, rec.Body)
		}
	}
}

func TestRenderTimeout(t *testing.T) {
	s := newServer(testToken, writeScript(t, "#!/bin/sh\nsleep 30\n")) // a child that never answers
	s.cfg.Timeout = 200 * time.Millisecond
	start := time.Now()
	rec := call(s, "POST", "/_kigumi/cap/diagram.v1/render", `{"language": "d2", "source": "a"}`)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "took longer than 200ms") {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	if time.Since(start) > 5*time.Second {
		t.Errorf("the child was not killed in time: %s", time.Since(start))
	}
}

func writeScript(t *testing.T, script string) string {
	t.Helper()
	p := t.TempDir() + "/child"
	if err := os.WriteFile(p, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestConfig(t *testing.T) {
	s := testServer(t)
	if rec := call(s, "PUT", "/_kigumi/config", `{"timeout": "30s"}`); rec.Code != http.StatusNoContent || s.config().Timeout != 30*time.Second {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	for _, bad := range []string{`{"timeout": "1ms"}`, `{"timeout": "soon"}`, `{"other": 1}`} {
		if rec := call(s, "PUT", "/_kigumi/config", bad); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", bad, rec.Code)
		}
	}
	if rec := call(s, "GET", "/_kigumi/health", ""); rec.Code != http.StatusOK {
		t.Errorf("health: %d", rec.Code)
	}
}

func TestManifest(t *testing.T) {
	rec := call(testServer(t), "GET", "/_kigumi/manifest", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"provides":["diagram.v1"]`) {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}
