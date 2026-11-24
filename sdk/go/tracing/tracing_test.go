package tracing

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/controller"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/route"
)

const (
	coreTrace = "0af7651916cd43dd8448eb211c80319c"
	coreSpan  = "b7ad6b7169203331"
)

// TestSpans: a request core sent makes the plugin's server span, a child
// of core's, named for its route; its calls are client spans within it,
// and core is told the call's span as the parent; what is logged names the
// plugin's span; a reconcile is a span of its own.
func TestSpans(t *testing.T) {
	exp := tracetest.NewInMemoryExporter()
	shutdown, err := Setup(context.Background(), Options{Version: "1.2.3", Exporter: keeping{exp}})
	if err != nil {
		t.Fatal(err)
	}
	var sentToCore string
	core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sentToCore = r.Header.Get("traceparent")
		io.WriteString(w, "ok")
	}))
	defer core.Close()
	var sentElsewhere bool
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sentElsewhere = r.Header.Get("traceparent") != ""
		w.WriteHeader(http.StatusNotFound)
	}))
	defer other.Close()
	logs.Propagate(core.URL)
	client := &http.Client{Transport: logs.Transport(nil)}
	var logged bytes.Buffer
	log := slog.New(logs.Setup(&logged, func(string) string { return "" }).Handler())

	mux := http.NewServeMux()
	mux.HandleFunc("GET /items/{id}", func(w http.ResponseWriter, r *http.Request) {
		route.Set(w, "GET /items/{id}")
		log.InfoContext(r.Context(), "serving")
		for _, u := range []string{core.URL + "/_kigumi/cap/x?token=secret", other.URL} {
			req, _ := http.NewRequestWithContext(r.Context(), "GET", u, nil)
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
	})
	req := httptest.NewRequest("GET", "/items/7", nil)
	req.Header.Set("traceparent", "00-"+coreTrace+"-"+coreSpan+"-01")
	logs.Middleware(mux).ServeHTTP(httptest.NewRecorder(), req)

	c := controller.New("things", func(ctx context.Context, key string) (controller.Result, error) { return controller.Result{}, nil }, controller.Options{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { c.Run(ctx); close(done) }()
	c.EnqueueTraced("00-"+coreTrace+"-"+coreSpan+"-01", "a")
	for c.Stats().Reconciles == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done

	if err := shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := map[string]tracetest.SpanStub{}
	for _, s := range exp.GetSpans() {
		got[s.Name+" "+s.SpanKind.String()] = s
	}
	server, ok := got["GET /items/{id} server"]
	if !ok {
		t.Fatalf("no server span named for the route: %v", names(exp.GetSpans()))
	}
	if server.SpanContext.TraceID().String() != coreTrace || server.Parent.SpanID().String() != coreSpan {
		t.Errorf("server span not core's child: %s parent %s", server.SpanContext.TraceID(), server.Parent.SpanID())
	}
	if attr(server, "http.route") != "/items/{id}" || attr(server, "http.response.status_code") != "200" {
		t.Errorf("server attributes: %v", server.Attributes)
	}
	var clients []tracetest.SpanStub
	for _, s := range exp.GetSpans() {
		if s.SpanKind == trace.SpanKindClient {
			clients = append(clients, s)
		}
	}
	if len(clients) != 2 {
		t.Fatalf("client spans: %v", names(exp.GetSpans()))
	}
	for _, s := range clients {
		if s.Parent.SpanID() != server.SpanContext.SpanID() {
			t.Errorf("client span %s not within the server span", s.Name)
		}
		if strings.Contains(attr(s, "url.full"), "secret") {
			t.Errorf("url.full kept the query: %s", attr(s, "url.full"))
		}
	}
	if want := "00-" + coreTrace + "-" + clients[0].SpanContext.SpanID().String() + "-01"; sentToCore != want {
		t.Errorf("core was sent %q, want the call's span %q", sentToCore, want)
	}
	if sentElsewhere {
		t.Error("traceparent sent to a host that is not core")
	}
	if clients[1].Status.Code.String() != "Error" || attr(clients[1], "error.type") != "404" {
		t.Errorf("a 404 call: %v %v", clients[1].Status, clients[1].Attributes)
	}
	if !strings.Contains(logged.String(), `"span_id":"`+server.SpanContext.SpanID().String()+`"`) {
		t.Errorf("the log line does not name the plugin's span: %s", logged.String())
	}
	rec, ok := got["reconcile things internal"]
	if !ok || rec.SpanContext.TraceID().String() != coreTrace || attr(rec, "kigumi.key") != "a" {
		t.Errorf("reconcile span: %v %+v", ok, rec.Attributes)
	}
	if v := server.Resource.Set(); !hasAttr(v.ToSlice(), "service.version", "1.2.3") {
		t.Errorf("resource: %v", v.ToSlice())
	}
	if _, after := logs.Internal(context.Background(), "x", nil); after == nil {
		t.Error("Internal after shutdown")
	}
}

// TestDisabled: without an endpoint, or turned off, Setup does nothing.
func TestDisabled(t *testing.T) {
	for name, env := range map[string]map[string]string{
		"no endpoint": {},
		"sdk off":     {"OTEL_EXPORTER_OTLP_ENDPOINT": "http://c:4318", "OTEL_SDK_DISABLED": "true"},
		"none":        {"OTEL_EXPORTER_OTLP_ENDPOINT": "http://c:4318", "OTEL_TRACES_EXPORTER": "none"},
	} {
		shutdown, err := Setup(context.Background(), Options{Getenv: func(k string) string { return env[k] }})
		if err != nil || shutdown(context.Background()) != nil {
			t.Errorf("%s: %v", name, err)
		}
		var sent string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		logs.Propagate(srv.URL)
		h := logs.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			sent = logs.TraceParent(r.Context())
		}))
		req := httptest.NewRequest("GET", "/", nil)
		req.Header.Set("traceparent", "00-"+coreTrace+"-"+coreSpan+"-01")
		h.ServeHTTP(httptest.NewRecorder(), req)
		srv.Close()
		if sent != "00-"+coreTrace+"-"+coreSpan+"-01" {
			t.Errorf("%s: traceparent changed to %q", name, sent)
		}
	}
	if !Enabled(func(k string) string { return map[string]string{"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT": "x"}[k] }) {
		t.Error("the traces endpoint alone is not enabled")
	}
}

// TestExportCounted: spans sent and dropped are counted.
func TestExportCounted(t *testing.T) {
	before := testutil.ToFloat64(spansFailed)
	e := &countingExporter{SpanExporter: failing{}, exported: spansExported, failed: spansFailed}
	e.ExportSpans(context.Background(), make([]sdktrace.ReadOnlySpan, 3))
	if n := testutil.ToFloat64(spansFailed) - before; n != 3 {
		t.Errorf("failed %v", n)
	}
	rec := httptest.NewRecorder()
	metrics.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if !strings.Contains(rec.Body.String(), "tracing_spans_failed_total ") {
		t.Errorf("the SDK's metrics do not serve the counters:\n%s", rec.Body)
	}
}

// keeping keeps its spans when shut down, for the test to read.
type keeping struct{ *tracetest.InMemoryExporter }

func (keeping) Shutdown(context.Context) error { return nil }

type failing struct{ sdktrace.SpanExporter }

func (failing) ExportSpans(context.Context, []sdktrace.ReadOnlySpan) error {
	return io.ErrUnexpectedEOF
}

func attr(s tracetest.SpanStub, key string) string {
	for _, a := range s.Attributes {
		if string(a.Key) == key {
			return a.Value.Emit()
		}
	}
	return ""
}

func hasAttr(kvs []attribute.KeyValue, key, value string) bool {
	for _, a := range kvs {
		if string(a.Key) == key && a.Value.Emit() == value {
			return true
		}
	}
	return false
}

func names(ss tracetest.SpanStubs) []string {
	var out []string
	for _, s := range ss {
		out = append(out, s.Name+"/"+s.SpanKind.String())
	}
	return out
}
