// Package logs sets a plugin up to log the way core reads it: JSON lines on
// stderr, at the level core gives in KIGUMI_LOG_LEVEL, each record of a
// request with the request's id and trace. With Propagate, the plugin's
// calls back to core carry them on, so they join the request's trace.
package logs

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"sync/atomic"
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
// calls to core made with it carry them on (see Propagate).
func Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		if id := r.Header.Get("X-Request-Id"); id != "" {
			ctx = WithRequestID(ctx, id)
		}
		if tp := r.Header.Get("traceparent"); tp != "" {
			ctx = WithTraceParent(ctx, tp)
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// traceParentRE is W3C Trace Context's traceparent, version 00.
var traceParentRE = regexp.MustCompile(`^00-([0-9a-f]{32})-([0-9a-f]{16})-[0-9a-f]{2}$`)

type traceParentKey struct{}

// WithTraceParent is ctx with a W3C traceparent, such as the one core sent
// with a request or an event carried; ctx itself when tp is not one.
func WithTraceParent(ctx context.Context, tp string) context.Context {
	if !traceParentRE.MatchString(tp) {
		return ctx
	}
	return context.WithValue(ctx, traceParentKey{}, tp)
}

// TraceParent is the traceparent in ctx, or "".
func TraceParent(ctx context.Context) string {
	tp, _ := ctx.Value(traceParentKey{}).(string)
	return tp
}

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
// webhook. Give it to every client that may call core:
//
//	client := &http.Client{Timeout: 5 * time.Second, Transport: logs.Transport(nil)}
func Transport(base http.RoundTripper) http.RoundTripper {
	return &propagator{base: base}
}

type propagator struct{ base http.RoundTripper }

func (p *propagator) RoundTrip(r *http.Request) (*http.Response, error) {
	base := p.base
	if base == nil {
		base = http.DefaultTransport
	}
	id, tp := RequestID(r.Context()), TraceParent(r.Context())
	if host := coreHost.Load(); host == nil || r.URL.Host != *host || (id == "" && tp == "") {
		return base.RoundTrip(r)
	}
	r = r.Clone(r.Context()) // a RoundTripper must not change the request it is given
	if id != "" && r.Header.Get("X-Request-Id") == "" {
		r.Header.Set("X-Request-Id", id)
	}
	if tp != "" && r.Header.Get("traceparent") == "" {
		r.Header.Set("traceparent", tp)
	}
	return base.RoundTrip(r)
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
	if m := traceParentRE.FindStringSubmatch(TraceParent(ctx)); m != nil {
		r.AddAttrs(slog.String("trace_id", m[1]), slog.String("span_id", m[2]))
	}
	return h.Handler.Handle(ctx, r)
}

func (h *handler) WithAttrs(as []slog.Attr) slog.Handler { return &handler{h.Handler.WithAttrs(as)} }
func (h *handler) WithGroup(name string) slog.Handler    { return &handler{h.Handler.WithGroup(name)} }
