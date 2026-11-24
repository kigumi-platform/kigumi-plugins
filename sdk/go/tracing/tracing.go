// Package tracing sends a plugin's own spans to the OpenTelemetry collector
// core sends its spans to. Core gives a managed plugin the OTEL_* settings
// for it while telemetry.tracing is on (plugins[].tracing changes them);
// an external plugin is given them where it runs. Setup reads them, and
// makes sdk/go/logs record spans: a server span for each request
// (logs.Middleware), a client span for each call (logs.Transport) and an
// internal span for each reconcile (sdk/go/controller), each in the trace
// core started or continued, so a trace shows core, the plugin and the
// calls it made as one. Without an endpoint Setup does nothing, and
// traceparent passes on as before.
//
//	shutdown, err := tracing.Setup(ctx, tracing.Options{Version: version, Metrics: reg})
//	defer shutdown(context.Background())
package tracing

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
)

const tracerName = "kigumi.sadman.xyz/kigumi-plugins/sdk/go/tracing"

// Options are what Setup needs besides the environment.
type Options struct {
	// Version is the plugin's, for service.version.
	Version string
	// Metrics, when set, counts the spans sent and dropped, as
	// <plugin>_tracing_spans_exported_total and _failed_total, registered
	// also when tracing is off.
	Metrics *metrics.Registry
	// Getenv reads the environment; nil is os.Getenv. The exporter reads
	// the OTEL_EXPORTER_OTLP_* variables itself.
	Getenv func(string) string
	// Exporter replaces OTLP, for tests.
	Exporter sdktrace.SpanExporter
}

// Enabled reports whether the environment sends spans: an OTLP endpoint
// set, and neither OTEL_SDK_DISABLED=true nor OTEL_TRACES_EXPORTER=none.
func Enabled(getenv func(string) string) bool {
	if strings.EqualFold(getenv("OTEL_SDK_DISABLED"), "true") || getenv("OTEL_TRACES_EXPORTER") == "none" {
		return false
	}
	return getenv("OTEL_EXPORTER_OTLP_ENDPOINT") != "" || getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT") != ""
}

// Setup makes the plugin record its spans and send them over OTLP/HTTP,
// as service OTEL_SERVICE_NAME in OTEL_RESOURCE_ATTRIBUTES, sampled as
// OTEL_TRACES_SAMPLER says: a trace core started keeps core's choice. It
// returns the function that sends the spans still held and stops; call it
// when the plugin stops. When the environment sends no spans (see
// Enabled) it does nothing and the function too.
func Setup(ctx context.Context, opts Options) (shutdown func(context.Context) error, err error) {
	if opts.Getenv == nil {
		opts.Getenv = os.Getenv
	}
	none := func(context.Context) error { return nil }
	// Counted from the start, 0 while nothing is sent, so an alert on
	// failures and the metrics' docs hold whether tracing is on or not.
	counted := &countingExporter{}
	if r := opts.Metrics; r != nil {
		counted.exported = r.Counter("tracing_spans_exported_total", "Spans the plugin sent to the collector.").WithLabelValues()
		counted.failed = r.Counter("tracing_spans_failed_total", "Spans the plugin could not send to the collector, and dropped.").WithLabelValues()
	}
	exp := opts.Exporter
	if exp == nil {
		if !Enabled(opts.Getenv) {
			return none, nil
		}
		if exp, err = otlptracehttp.New(ctx); err != nil {
			return none, fmt.Errorf("tracing: %w", err)
		}
	}
	res, err := resource.New(ctx, resource.WithFromEnv(), resource.WithTelemetrySDK(),
		resource.WithAttributes(attribute.String("service.version", opts.Version)))
	if err != nil && !errors.Is(err, resource.ErrPartialResource) {
		return none, fmt.Errorf("tracing: resource: %w", err)
	}
	counted.SpanExporter = exp
	// The SDK's own complaints, such as a full queue; failed exports are
	// counted and logged by countingExporter.
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) { slog.Debug("opentelemetry", "error", err) }))
	// The sampler is OTEL_TRACES_SAMPLER's, read by the SDK, parent based
	// by default.
	tp := sdktrace.NewTracerProvider(sdktrace.WithBatcher(counted), sdktrace.WithResource(res))
	logs.SetSpans(&spans{tracer: tp.Tracer(tracerName)})
	return func(ctx context.Context) error {
		logs.SetSpans(nil)
		return tp.Shutdown(ctx)
	}, nil
}

// countingExporter counts what it sends and drops, and logs a failure.
type countingExporter struct {
	sdktrace.SpanExporter
	exported, failed prometheus.Counter
}

func (e *countingExporter) ExportSpans(ctx context.Context, ss []sdktrace.ReadOnlySpan) error {
	err := e.SpanExporter.ExportSpans(ctx, ss)
	switch {
	case err != nil:
		slog.Warn("cannot send spans to the collector", "spans", len(ss), "error", err)
		if e.failed != nil {
			e.failed.Add(float64(len(ss)))
		}
	case e.exported != nil:
		e.exported.Add(float64(len(ss)))
	}
	return err
}

// propagator reads and writes traceparent and tracestate only: baggage is
// not passed on, as core passes none on.
var propagator = propagation.TraceContext{}

// spans is logs.Spans with OpenTelemetry.
type spans struct{ tracer trace.Tracer }

// start starts a span in ctx's trace (its logs.TraceParent) and returns
// ctx with the span's traceparent.
func (s *spans) start(ctx context.Context, name string, kind trace.SpanKind, attrs ...attribute.KeyValue) (context.Context, trace.Span) {
	parent := propagator.Extract(ctx, propagation.MapCarrier{"traceparent": logs.TraceParent(ctx)})
	sctx, span := s.tracer.Start(parent, name, trace.WithSpanKind(kind), trace.WithAttributes(attrs...))
	c := propagation.MapCarrier{}
	propagator.Inject(sctx, c)
	return logs.WithTraceParent(sctx, c["traceparent"]), span
}

func (s *spans) Server(ctx context.Context, r *http.Request) (context.Context, func(int, string)) {
	ctx, span := s.start(ctx, r.Method, trace.SpanKindServer,
		attribute.String("http.request.method", r.Method), attribute.String("url.path", r.URL.Path))
	return ctx, func(status int, route string) {
		if status == 0 {
			status = http.StatusOK
		}
		if route != "" {
			// route.Set names it "GET /x" or "/x"; the span is "GET /x".
			name := route
			if !strings.Contains(route, " ") {
				name = r.Method + " " + route
			}
			_, pattern, _ := strings.Cut(name, " ")
			span.SetName(name)
			span.SetAttributes(attribute.String("http.route", pattern))
		}
		span.SetAttributes(attribute.Int("http.response.status_code", status))
		if status >= 500 {
			span.SetStatus(codes.Error, "")
			span.SetAttributes(attribute.String("error.type", strconv.Itoa(status)))
		}
		span.End()
	}
}

func (s *spans) Client(ctx context.Context, r *http.Request) (context.Context, func(int, error)) {
	host, port := r.URL.Hostname(), r.URL.Port()
	attrs := []attribute.KeyValue{attribute.String("http.request.method", r.Method), attribute.String("server.address", host),
		attribute.String("url.full", (&urlNoQuery{r}).String())}
	if p, err := strconv.Atoi(port); err == nil {
		attrs = append(attrs, attribute.Int("server.port", p))
	}
	ctx, span := s.start(ctx, r.Method, trace.SpanKindClient, attrs...)
	return ctx, func(status int, err error) {
		switch {
		case err != nil:
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
			span.SetAttributes(attribute.String("error.type", errorType(err)))
		default:
			span.SetAttributes(attribute.Int("http.response.status_code", status))
			if status >= 400 {
				span.SetStatus(codes.Error, "")
				span.SetAttributes(attribute.String("error.type", strconv.Itoa(status)))
			}
		}
		span.End()
	}
}

func (s *spans) Internal(ctx context.Context, name string, attrs map[string]string) (context.Context, func(error)) {
	kvs := make([]attribute.KeyValue, 0, len(attrs))
	for k, v := range attrs {
		kvs = append(kvs, attribute.String(k, v))
	}
	ctx, span := s.start(ctx, name, trace.SpanKindInternal, kvs...)
	return ctx, func(err error) {
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
		}
		span.End()
	}
}

// urlNoQuery is a request's URL without its query, fragment or user,
// which may carry secrets.
type urlNoQuery struct{ r *http.Request }

func (u *urlNoQuery) String() string {
	c := *u.r.URL
	c.User, c.RawQuery, c.Fragment, c.RawFragment, c.ForceQuery = nil, "", "", "", false
	return c.String()
}

// errorType names err for error.type: a timeout, a refused connection, or
// its Go type.
func errorType(err error) string {
	var ne net.Error
	switch {
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &ne) && ne.Timeout():
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	}
	return fmt.Sprintf("%T", err)
}
