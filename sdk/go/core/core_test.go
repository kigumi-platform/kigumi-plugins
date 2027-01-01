package core

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
)

func serve(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return &Client{URL: srv.URL, Token: "tok"}
}

func TestFailures(t *testing.T) {
	all := []error{ErrNotInstalled, ErrUnavailable, ErrNotFound, ErrForbidden}
	for _, tt := range []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"none installed", 404, `{"error":{"code":"capability_not_found"}}`, ErrNotInstalled},
		{"no such thing", 404, `{"error":{"code":"not_found"}}`, ErrNotFound},
		{"404 without a code", 404, ``, ErrNotFound},
		{"not allowed", 403, `{"error":{"code":"forbidden"}}`, ErrForbidden},
		{"down", 503, `{"error":{"code":"provider_unavailable"}}`, ErrUnavailable},
		{"slow", 504, `{"error":{"code":"plugin_timeout"}}`, ErrUnavailable},
		{"failing", 500, `oops`, ErrUnavailable},
		{"too many", 429, ``, ErrUnavailable},
		{"garbage", 200, `<html>`, ErrUnavailable},
		{"another shape", 200, `{"items":"x"}`, ErrUnavailable},
		{"too large", 200, `{"items":["` + strings.Repeat("x", 200) + `"]}`, ErrUnavailable},
	} {
		c := serve(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(tt.status); io.WriteString(w, tt.body) })
		var out struct{ Items []string }
		err := c.JSON(context.Background(), Request{Path: "/x", MaxAnswer: 100}, &out)
		for _, e := range all {
			if errors.Is(err, e) != (e == tt.want) {
				t.Errorf("%s: %v is %v: %v", tt.name, err, e, errors.Is(err, e))
			}
		}
	}
	gone := serve(t, nil)
	gone.URL = "http://127.0.0.1:1"
	if err := gone.JSON(context.Background(), Request{Path: "/secret?q=x"}, nil); !errors.Is(err, ErrUnavailable) || strings.Contains(err.Error(), "secret") {
		t.Errorf("no core: %v", err)
	}
	if _, err := (&Client{}).Do(context.Background(), Request{}); !errors.Is(err, ErrUnavailable) {
		t.Errorf("no address: %v", err)
	}
}

func TestRequest(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if r.Method != "POST" || r.Header.Get("Authorization") != "Bearer tok" || r.Header.Get(IdentityHeader) != "alice" ||
			r.Header.Get("If-None-Match") != "e" || r.Header.Get("Content-Type") != "application/json" || string(b) != `{"a":1}` || r.URL.Path != "/_kigumi/cap/x.v1@p/do" {
			t.Errorf("%s %s %v %s", r.Method, r.URL, r.Header, b)
		}
		w.WriteHeader(202)
	})
	r := Request{Method: "POST", Path: Path("x.v1", "p", "/do"), Identity: "alice", Header: http.Header{"If-None-Match": {"e"}, "Authorization": {"Bearer other"}}}
	for _, body := range []any{map[string]int{"a": 1}, []byte(`{"a":1}`)} {
		r.Body = body
		if err := c.JSON(context.Background(), r, nil); err != nil {
			t.Error(err)
		}
	}
}

// Only a broken connection is tried again, once, and only a call that
// changes nothing.
func TestRetry(t *testing.T) {
	for _, tt := range []struct {
		name       string
		method     string
		repeatable bool
		first      int // 0 breaks the connection
		calls, end int
	}{
		{"GET, broken", "GET", false, 0, 2, 200},
		{"GET, 502", "GET", false, 502, 2, 200},
		{"GET, down", "GET", false, 503, 1, 503},
		{"GET, slow", "GET", false, 504, 1, 504},
		{"POST, 502", "POST", false, 502, 1, 502},
		{"POST that changes nothing", "POST", true, 502, 2, 200},
	} {
		calls := 0
		c := serve(t, func(w http.ResponseWriter, r *http.Request) {
			if calls++; calls > 1 {
				return
			}
			if tt.first == 0 {
				panic(http.ErrAbortHandler)
			}
			w.WriteHeader(tt.first)
		})
		a, err := c.Do(context.Background(), Request{Method: tt.method, Path: "/", Body: []byte("{}"), Repeatable: tt.repeatable})
		if err != nil || a.Status != tt.end || calls != tt.calls {
			t.Errorf("%s: %+v %v after %d calls", tt.name, a, err, calls)
		}
	}
}

func TestProviders(t *testing.T) {
	status, body := 200, `{"items":[{"name":"a","title":"A","status":"ready"},{"name":"b","status":"degraded"},{"name":"c","status":"unhealthy"},{"name":"a"},{}]}`
	c := serve(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status); io.WriteString(w, body) })
	ps, err := c.Providers(context.Background(), "x.v1", "")
	if err != nil || len(ps) != 3 || !ps[0].Ready() || !ps[1].Ready() || ps[2].Ready() || ps[0].Label() != "A" || ps[1].Label() != "b" {
		t.Fatalf("%+v %v", ps, err)
	}
	status, body = 404, `{"error":{"code":"capability_not_found"}}`
	if ps, err := c.Providers(context.Background(), "x.v1", ""); len(ps) != 0 || err != nil {
		t.Errorf("none installed: %v %v", ps, err)
	}
	status, body = 503, ``
	if _, err := c.Providers(context.Background(), "x.v1", ""); !errors.Is(err, ErrUnavailable) {
		t.Errorf("core down: %v", err)
	}
}

func TestMount(t *testing.T) {
	status, body := 200, `[{"name":"catalog","mount":"/catalog"},{"name":"me","mount":"/mine/"},{"name":"none"}]`
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/_kigumi/plugins" {
			t.Errorf("asked %s", r.URL.Path)
		}
		w.WriteHeader(status)
		io.WriteString(w, body)
	})
	if m, err := c.Mount(context.Background(), "me"); m != "/mine" || err != nil {
		t.Errorf("%q %v", m, err)
	}
	for _, name := range []string{"none", "other"} {
		if m, err := c.Mount(context.Background(), name); m != "" || err == nil {
			t.Errorf("%s: %q %v", name, m, err)
		}
	}
	status, body = 503, ``
	if _, err := c.Mount(context.Background(), "me"); !errors.Is(err, ErrUnavailable) {
		t.Errorf("core down: %v", err)
	}
}

// A call made while answering a request ends before the plugin's own time
// does, one without an identity too; once the answer started, it is free.
func TestTimeLimit(t *testing.T) {
	release := make(chan struct{})
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	})
	logs.Propagate(c.URL)
	run := func(limit string, start bool) (err error, took time.Duration) {
		h := logs.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if start {
				w.WriteHeader(200)
			}
			began := time.Now()
			_, err = c.Do(r.Context(), Request{Path: "/"})
			took = time.Since(began)
		}))
		req := httptest.NewRequest("GET", "/", nil)
		req.Header.Set("X-Kigumi-Timeout-Ms", limit)
		h.ServeHTTP(httptest.NewRecorder(), req)
		return err, took
	}
	if err, took := run("300", false); !errors.Is(err, ErrUnavailable) || !errors.Is(err, context.DeadlineExceeded) || took >= 300*time.Millisecond || took < 200*time.Millisecond {
		t.Errorf("limited: %v after %s", err, took)
	}
	time.AfterFunc(400*time.Millisecond, func() { close(release) })
	if err, took := run("100", true); err != nil || took < 300*time.Millisecond {
		t.Errorf("answer started: %v after %s", err, took)
	}
}
