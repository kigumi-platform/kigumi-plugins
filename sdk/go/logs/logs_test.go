package logs

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSetup(t *testing.T) {
	defer slog.SetDefault(slog.Default())
	for level, want := range map[string][]string{
		"":      {"info", "warn"},
		"debug": {"debug", "info", "warn"},
		"WARN":  {"warn"},
		"loud":  {"info", "warn"},
	} {
		var buf bytes.Buffer
		l := Setup(&buf, func(k string) string {
			if k == "KIGUMI_LOG_LEVEL" {
				return level
			}
			return ""
		})
		if slog.Default() != l {
			t.Errorf("%q: not the default logger", level)
		}
		slog.Debug("debug")
		slog.Info("info")
		slog.Warn("warn")
		var got []string
		for line := range strings.Lines(buf.String()) {
			if !strings.HasPrefix(line, "{") {
				t.Errorf("%q: not JSON: %s", level, line)
			}
			_, msg, _ := strings.Cut(line, `"msg":"`)
			msg, _, _ = strings.Cut(msg, `"`)
			got = append(got, msg)
		}
		if strings.Join(got, " ") != strings.Join(want, " ") {
			t.Errorf("%q: logged %q, want %q", level, got, want)
		}
	}
}

func TestRequestID(t *testing.T) {
	defer slog.SetDefault(slog.Default())
	var buf bytes.Buffer
	Setup(&buf, func(string) string { return "" })
	h := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		slog.InfoContext(r.Context(), "handled", "n", 1)
		slog.With("k", "v").InfoContext(r.Context(), "with")
	}))
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("X-Request-Id", "abc")
	h.ServeHTTP(httptest.NewRecorder(), req)
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
	out := buf.String()
	if strings.Count(out, `"request_id":"abc"`) != 2 || strings.Count(out, "request_id") != 2 {
		t.Errorf("request ids: %s", out)
	}
	if id := RequestID(WithRequestID(context.Background(), strings.Repeat("x", 200))); len(id) != maxRequestID {
		t.Errorf("an id of %d bytes is kept", len(id))
	}
}
