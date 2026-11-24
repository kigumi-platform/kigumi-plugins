package logs

import (
	"context"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
)

// Spans makes a plugin's own spans; sdk/go/tracing's Setup gives it to
// SetSpans. Each method returns ctx with the new span's traceparent (see
// WithTraceParent), so what is logged with it names the span, and calls to
// core made with it (see Transport) make core's spans its children.
// Without it nothing is recorded, and the traceparent core sent passes on
// as it came.
type Spans interface {
	// Server starts the span of a request the plugin serves; end takes the
	// answer's status and route (route.Header), "" when unnamed.
	Server(ctx context.Context, r *http.Request) (_ context.Context, end func(status int, route string))
	// Client starts the span of a call the plugin makes; end takes the
	// answer's status, or the error that left none.
	Client(ctx context.Context, r *http.Request) (_ context.Context, end func(status int, err error))
	// Internal starts the span of work of the plugin's own, such as a
	// reconcile, named name; end takes how it went.
	Internal(ctx context.Context, name string, attrs map[string]string) (_ context.Context, end func(err error))
}

var spans atomic.Pointer[Spans]

// SetSpans makes Middleware, Transport and Internal record spans with s;
// nil stops them.
func SetSpans(s Spans) {
	if s == nil {
		spans.Store(nil)
		return
	}
	spans.Store(&s)
}

func currentSpans() Spans {
	if s := spans.Load(); s != nil {
		return *s
	}
	return nil
}

// Internal starts a span of the plugin's own work named name, such as
// "reconcile", within ctx's trace, or a trace of its own, when the plugin
// traces (see SetSpans); end takes how it went. Without spans it is ctx,
// and end does nothing.
func Internal(ctx context.Context, name string, attrs map[string]string) (context.Context, func(err error)) {
	if s := currentSpans(); s != nil {
		return s.Internal(ctx, name, attrs)
	}
	return ctx, func(error) {}
}

// statusWriter records the status a handler answers, for its span. It
// keeps Flush and Unwrap, so streams and http.ResponseController work.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusWriter) Flush() {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// endingBody ends a client span once its answer's body is read or closed,
// so the span covers the whole call.
type endingBody struct {
	io.ReadCloser
	once sync.Once
	end  func()
}

func (b *endingBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil {
		b.once.Do(b.end)
	}
	return n, err
}

func (b *endingBody) Close() error {
	err := b.ReadCloser.Close()
	b.once.Do(b.end)
	return err
}
