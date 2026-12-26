// Package logs sets a plugin up to log the way core reads it: JSON lines on
// stderr, at the level core gives in KIGUMI_LOG_LEVEL, each record of a
// request with the request's id and trace. With Propagate, the plugin's
// calls back to core carry them on, so they join the request's trace; with
// sdk/go/tracing, the plugin records spans of its own in it (see Spans).
package logs

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"sync/atomic"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/internal/budget"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/internal/traceparent"
)

// maxRequestID bounds the request id kept from X-Request-Id.
const maxRequestID = 128

// Setup makes the default logger one that writes JSON lines to w at the
// level in KIGUMI_LOG_LEVEL (debug, info, warn or error; info otherwise),
// adding request_id to each record whose context has one (see Middleware),
// and returns it.
func Setup(w io.Writer, getenv func(string) string) *slog.Logger {
	var level slog.Level
	if level.UnmarshalText([]byte(getenv("KIGUMI_LOG_LEVEL"))) != nil {
		level = slog.LevelInfo
	}
	l := slog.New(&handler{slog.NewJSONHandler(w, &slog.HandlerOptions{Level: level})})
	slog.SetDefault(l)
	return l
}

// Middleware puts the X-Request-Id and traceparent core sends into each
// request's context, so that what is logged with it
// (slog.InfoContext(r.Context(), …)) carries request_id and trace_id, and
// calls to core made with it carry them on (see Propagate). When the plugin
// traces (see Spans), each request gets a span, a child of core's, named
// for the route the handler names (see sdk/go/route).
//
// It also notes how long core gives the plugin to start its answer
// (X-Kigumi-Timeout-Ms), so calls to core made with the context, through
// Transport, end in time for the plugin to answer itself.
func Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w, r, done := budget.Start(w, r)
		defer done()
		ctx := r.Context()
		if id := r.Header.Get("X-Request-Id"); id != "" {
			ctx = WithRequestID(ctx, id)
		}
		if tp := r.Header.Get("traceparent"); tp != "" {
			ctx = WithTraceParent(ctx, tp)
		}
		s := currentSpans()
		if s == nil {
			next.ServeHTTP(w, r.WithContext(ctx))
			return
		}
		ctx, end := s.Server(ctx, r)
		sw := &statusWriter{ResponseWriter: w}
		defer func() { end(sw.status, w.Header().Get(routeHeader)) }()
		next.ServeHTTP(sw, r.WithContext(ctx))
	})
}

// routeHeader is sdk/go/route's Header, which logs cannot import.
const routeHeader = "X-Kigumi-Route"

// WithTraceParent is ctx with a W3C traceparent, such as the one core sent
// with a request or an event carried; ctx itself when tp is not one.
func WithTraceParent(ctx context.Context, tp string) context.Context {
	return traceparent.With(ctx, tp)
}

// TraceParent is the traceparent in ctx, or "".
func TraceParent(ctx context.Context) string { return traceparent.Of(ctx) }

// coreHost is the address of core, as Propagate was given it.
var coreHost atomic.Pointer[string]

// Propagate names core (KIGUMI_CORE), so that clients with Transport send
// the X-Request-Id and traceparent of the context a call is made with on
// to core, and so core continues the request's trace through them. Call it
// once, in main.
func Propagate(core string) {
	u, err := url.Parse(core)
	if err != nil || u.Host == "" {
		return
	}
	coreHost.Store(&u.Host)
}

// Transport is base, or http.DefaultTransport when nil, adding to each
// call to core (see Propagate) the request id and traceparent of its
// context, and nothing to calls anywhere else, such as to an engine or a
// webhook. When the plugin traces (see Spans), each call gets a span, and
// core's traceparent is that span's. Give it to every client that may call
// core, and to the plugin's other clients for their spans:
//
//	client := &http.Client{Timeout: 5 * time.Second, Transport: logs.Transport(nil)}
func Transport(base http.RoundTripper) http.RoundTripper {
	return &propagator{base: base}
}

type propagator struct{ base http.RoundTripper }

func (p *propagator) RoundTrip(r *http.Request) (*http.Response, error) {
	start := time.Now()
	s := currentSpans()
	if s == nil {
		resp, err := p.send(r)
		observe(r, start, resp, err)
		return resp, err
	}
	ctx, end := s.Client(r.Context(), r)
	resp, err := p.send(r.Clone(ctx))
	observe(r, start, resp, err)
	switch {
	case err != nil:
		end(0, err)
	case resp.Body == nil || resp.Body == http.NoBody:
		end(resp.StatusCode, nil)
	default:
		status := resp.StatusCode
		resp.Body = &endingBody{ReadCloser: resp.Body, end: func() { end(status, nil) }}
	}
	return resp, err
}

func (p *propagator) send(r *http.Request) (*http.Response, error) {
	base := p.base
	if base == nil {
		base = http.DefaultTransport
	}
	id, tp := RequestID(r.Context()), TraceParent(r.Context())
	left, limited := budget.Left(r.Context())
	if host := coreHost.Load(); host == nil || r.URL.Host != *host || (id == "" && tp == "" && !limited) {
		return base.RoundTrip(r)
	}
	if limited {
		return sendWithin(base, withHeaders(r, id, tp), left)
	}
	return base.RoundTrip(withHeaders(r, id, tp))
}

// sendWithin sends r, whose answer must start within left.
func sendWithin(base http.RoundTripper, r *http.Request, left time.Duration) (*http.Response, error) {
	ctx, cancel := context.WithCancelCause(r.Context())
	timer := time.AfterFunc(left, func() { cancel(context.DeadlineExceeded) })
	resp, err := base.RoundTrip(r.WithContext(ctx))
	timer.Stop()
	if err != nil {
		if r.Context().Err() == nil && context.Cause(ctx) == context.DeadlineExceeded {
			err = context.DeadlineExceeded
		}
		cancel(nil)
		return nil, err
	}
	if resp.Body == nil {
		cancel(nil)
		return resp, nil
	}
	resp.Body = &endingBody{ReadCloser: resp.Body, end: func() { cancel(nil) }}
	return resp, nil
}

func withHeaders(r *http.Request, id, tp string) *http.Request {
	r = r.Clone(r.Context()) // a RoundTripper must not change the request it is given
	if id != "" && r.Header.Get("X-Request-Id") == "" {
		r.Header.Set("X-Request-Id", id)
	}
	if tp != "" && r.Header.Get("traceparent") == "" {
		r.Header.Set("traceparent", tp)
	}
	return r
}

type requestIDKey struct{}

// WithRequestID is ctx with a request id, cut to 128 bytes.
func WithRequestID(ctx context.Context, id string) context.Context {
	if len(id) > maxRequestID {
		id = id[:maxRequestID]
	}
	return context.WithValue(ctx, requestIDKey{}, id)
}

// RequestID is the request id in ctx, or "".
func RequestID(ctx context.Context) string {
	id, _ := ctx.Value(requestIDKey{}).(string)
	return id
}

// handler adds the context's request id and trace to each record.
type handler struct{ slog.Handler }

func (h *handler) Handle(ctx context.Context, r slog.Record) error {
	if id := RequestID(ctx); id != "" {
		r.AddAttrs(slog.String("request_id", id))
	}
	if trace, span, _ := traceparent.IDs(ctx); trace != "" {
		r.AddAttrs(slog.String("trace_id", trace), slog.String("span_id", span))
	}
	return h.Handler.Handle(ctx, r)
}

func (h *handler) WithAttrs(as []slog.Attr) slog.Handler { return &handler{h.Handler.WithAttrs(as)} }
func (h *handler) WithGroup(name string) slog.Handler    { return &handler{h.Handler.WithGroup(name)} }
