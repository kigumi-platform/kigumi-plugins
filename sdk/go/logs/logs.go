// Package logs sets a plugin up to log the way core reads it: JSON lines on
// stderr, at the level core gives in KIGUMI_LOG_LEVEL, each record of a
// request with the request's id.
package logs

import (
	"context"
	"io"
	"log/slog"
	"net/http"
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

// Middleware puts the X-Request-Id core sends into each request's context,
// so that what is logged with it (slog.InfoContext(r.Context(), …)) carries
// request_id.
func Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if id := r.Header.Get("X-Request-Id"); id != "" {
			r = r.WithContext(WithRequestID(r.Context(), id))
		}
		next.ServeHTTP(w, r)
	})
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

// handler adds the context's request id to each record.
type handler struct{ slog.Handler }

func (h *handler) Handle(ctx context.Context, r slog.Record) error {
	if id := RequestID(ctx); id != "" {
		r.AddAttrs(slog.String("request_id", id))
	}
	return h.Handler.Handle(ctx, r)
}

func (h *handler) WithAttrs(as []slog.Attr) slog.Handler { return &handler{h.Handler.WithAttrs(as)} }
func (h *handler) WithGroup(name string) slog.Handler    { return &handler{h.Handler.WithGroup(name)} }
