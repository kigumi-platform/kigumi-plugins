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

const testTrace = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"

// TestTrace: the traceparent core sends reaches the logs and, through
// Propagate, calls to core only, never one elsewhere or a header the
// caller set.
func TestTrace(t *testing.T) {
	defer slog.SetDefault(slog.Default())
	var buf bytes.Buffer
	Setup(&buf, func(string) string { return "" })
	got := map[string]http.Header{}
	core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got["core"+r.URL.Path] = r.Header.Clone() }))
	defer core.Close()
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got["other"] = r.Header.Clone() }))
	defer other.Close()
	defer coreHost.Store(nil)
	Propagate(core.URL)
	client := &http.Client{Transport: Transport(nil)}
	if _, ok := http.DefaultTransport.(*http.Transport); !ok {
		t.Error("http.DefaultTransport changed: code that clones it breaks")
	}

	h := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		slog.InfoContext(r.Context(), "handled")
		for _, u := range []string{core.URL + "/a", other.URL} {
			req, _ := http.NewRequestWithContext(r.Context(), "GET", u, nil)
			client.Do(req)
		}
		req, _ := http.NewRequestWithContext(r.Context(), "GET", core.URL+"/own", nil)
		req.Header.Set("traceparent", "00-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa-bbbbbbbbbbbbbbbb-01")
		client.Do(req)
	}))
	req := httptest.NewRequest("GET", "/x", nil)
	req.Header.Set("traceparent", testTrace)
	req.Header.Set("X-Request-Id", "rid-1")
	h.ServeHTTP(httptest.NewRecorder(), req)

	if a := got["core/a"]; a.Get("traceparent") != testTrace || a.Get("X-Request-Id") != "rid-1" {
		t.Errorf("core told %v", a)
	}
	if o := got["other"]; o.Get("traceparent") != "" || o.Get("X-Request-Id") != "" {
		t.Errorf("a call elsewhere carried the trace: %v", o)
	}
	if got["core/own"].Get("traceparent") == testTrace {
		t.Error("the caller's own traceparent was replaced")
	}
	if line := buf.String(); !strings.Contains(line, `"trace_id":"4bf92f3577b34da6a3ce929d0e0e4736"`) || !strings.Contains(line, `"span_id":"00f067aa0ba902b7"`) {
		t.Errorf("log: %s", line)
	}
	for _, bad := range []string{"", "01-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01", "00-XYZ"} {
		if TraceParent(WithTraceParent(context.Background(), bad)) != "" {
			t.Errorf("%q kept", bad)
		}
	}
}
