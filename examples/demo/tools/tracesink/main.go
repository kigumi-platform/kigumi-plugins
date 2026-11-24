// Command tracesink is the demo's stand-in OpenTelemetry collector: it takes
// the spans, log lines and metrics core sends over OTLP/HTTP
// (telemetry.tracing, telemetry.log.otlp, telemetry.metrics.otlp) and keeps
// the latest in memory, so smoke can check that a request makes one trace
// through core and the plugins, and that its lines and metrics arrive.
// GET /spans?trace=<id> lists a trace's spans, and ?attr=<key>=<value> the
// spans with that attribute; GET /logs?service=<name>&trace=<id> the lines;
// GET /metrics the names of the metrics in the latest send, as JSON.
// Demo only: plain HTTP, loopback only, nothing kept on disk.
package main

import (
	"compress/gzip"
	"encoding/hex"
	"encoding/json"
	"flag"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"

	collogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	colmetrics "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	coltrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	"google.golang.org/protobuf/proto"
)

// maxSpans and maxLines are how many spans and log lines it keeps; older
// ones are dropped.
const (
	maxSpans = 50000
	maxLines = 50000
)

// line is a log line as GET /logs answers it.
type line struct {
	Service  string            `json:"service"`
	Severity string            `json:"severity"`
	Body     string            `json:"body"`
	TraceID  string            `json:"traceId,omitempty"`
	SpanID   string            `json:"spanId,omitempty"`
	Attrs    map[string]string `json:"attributes"`
}

// sends are the metrics sends, as GET /metrics answers them.
type sends struct {
	Sends int      `json:"sends"`
	Names []string `json:"names"` // of the latest send
}

// span is a span as GET /spans answers it.
type span struct {
	TraceID string            `json:"traceId"`
	SpanID  string            `json:"spanId"`
	Parent  string            `json:"parentSpanId,omitempty"`
	Name    string            `json:"name"`
	Kind    string            `json:"kind"`
	Service string            `json:"service"`
	Attrs   map[string]string `json:"attributes"`
	Links   []string          `json:"links,omitempty"` // trace ids
}

func main() {
	addr := flag.String("listen", "127.0.0.1:4318", "address to take OTLP/HTTP on")
	flag.Parse()
	var mu sync.Mutex
	var spans []span
	var lines []line
	var metrics sends
	http.HandleFunc("POST /v1/traces", func(w http.ResponseWriter, r *http.Request) {
		var req coltrace.ExportTraceServiceRequest
		if !read(w, r, &req) {
			return
		}
		var got []span
		for _, rs := range req.ResourceSpans {
			service := attrs(rs.GetResource().GetAttributes())["service.name"]
			for _, ss := range rs.ScopeSpans {
				for _, s := range ss.Spans {
					sp := span{TraceID: hex.EncodeToString(s.TraceId), SpanID: hex.EncodeToString(s.SpanId), Name: s.Name,
						Kind: strings.TrimPrefix(s.Kind.String(), "SPAN_KIND_"), Service: service, Attrs: attrs(s.Attributes)}
					if len(s.ParentSpanId) > 0 {
						sp.Parent = hex.EncodeToString(s.ParentSpanId)
					}
					for _, l := range s.Links {
						sp.Links = append(sp.Links, hex.EncodeToString(l.TraceId))
					}
					got = append(got, sp)
				}
			}
		}
		mu.Lock()
		spans = append(spans, got...)
		if over := len(spans) - maxSpans; over > 0 {
			spans = append(spans[:0:0], spans[over:]...)
		}
		mu.Unlock()
		answer(w, &coltrace.ExportTraceServiceResponse{})
	})
	http.HandleFunc("POST /v1/logs", func(w http.ResponseWriter, r *http.Request) {
		var req collogs.ExportLogsServiceRequest
		if !read(w, r, &req) {
			return
		}
		var got []line
		for _, rl := range req.ResourceLogs {
			service := attrs(rl.GetResource().GetAttributes())["service.name"]
			for _, sl := range rl.ScopeLogs {
				for _, l := range sl.LogRecords {
					ln := line{Service: service, Severity: l.SeverityText, Body: l.GetBody().GetStringValue(), Attrs: attrs(l.Attributes)}
					if len(l.TraceId) > 0 {
						ln.TraceID, ln.SpanID = hex.EncodeToString(l.TraceId), hex.EncodeToString(l.SpanId)
					}
					got = append(got, ln)
				}
			}
		}
		mu.Lock()
		lines = append(lines, got...)
		if over := len(lines) - maxLines; over > 0 {
			lines = append(lines[:0:0], lines[over:]...)
		}
		mu.Unlock()
		answer(w, &collogs.ExportLogsServiceResponse{})
	})
	http.HandleFunc("POST /v1/metrics", func(w http.ResponseWriter, r *http.Request) {
		var req colmetrics.ExportMetricsServiceRequest
		if !read(w, r, &req) {
			return
		}
		var names []string
		for _, rm := range req.ResourceMetrics {
			for _, sm := range rm.ScopeMetrics {
				for _, m := range sm.Metrics {
					names = append(names, m.Name)
				}
			}
		}
		mu.Lock()
		metrics = sends{Sends: metrics.Sends + 1, Names: names}
		mu.Unlock()
		answer(w, &colmetrics.ExportMetricsServiceResponse{})
	})
	http.HandleFunc("GET /logs", func(w http.ResponseWriter, r *http.Request) {
		service, trace := r.URL.Query().Get("service"), r.URL.Query().Get("trace")
		out := []line{}
		mu.Lock()
		for _, l := range lines {
			if (service == "" || l.Service == service) && (trace == "" || l.TraceID == trace) {
				out = append(out, l)
			}
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(out)
	})
	http.HandleFunc("GET /metrics", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		out := metrics
		mu.Unlock()
		if out.Names == nil {
			out.Names = []string{}
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(out)
	})
	http.HandleFunc("GET /spans", func(w http.ResponseWriter, r *http.Request) {
		trace := r.URL.Query().Get("trace")
		key, value, byAttr := strings.Cut(r.URL.Query().Get("attr"), "=")
		out := []span{}
		mu.Lock()
		for _, s := range spans {
			if (trace == "" || s.TraceID == trace) && (!byAttr || s.Attrs[key] == value) {
				out = append(out, s)
			}
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(out)
	})
	log.Printf("taking OTLP/HTTP spans, logs and metrics on http://%s/v1/{traces,logs,metrics}", *addr)
	log.Fatal(http.ListenAndServe(*addr, nil))
}

// read reads an OTLP/HTTP protobuf export into m, or answers 400.
func read(w http.ResponseWriter, r *http.Request, m proto.Message) bool {
	var body io.Reader = io.LimitReader(r.Body, 32<<20)
	if r.Header.Get("Content-Encoding") == "gzip" {
		z, err := gzip.NewReader(body)
		if err != nil {
			http.Error(w, "bad gzip", http.StatusBadRequest)
			return false
		}
		body = z
	}
	b, err := io.ReadAll(body)
	if err != nil {
		http.Error(w, "cannot read the body", http.StatusBadRequest)
		return false
	}
	if err := proto.Unmarshal(b, m); err != nil {
		http.Error(w, "not an OTLP export", http.StatusBadRequest)
		return false
	}
	return true
}

// answer answers an export with resp.
func answer(w http.ResponseWriter, resp proto.Message) {
	w.Header().Set("Content-Type", "application/x-protobuf")
	b, _ := proto.Marshal(resp)
	w.Write(b)
}

// attrs is kvs as strings.
func attrs(kvs []*commonpb.KeyValue) map[string]string {
	m := map[string]string{}
	for _, kv := range kvs {
		switch v := kv.GetValue().GetValue().(type) {
		case *commonpb.AnyValue_StringValue:
			m[kv.Key] = v.StringValue
		case *commonpb.AnyValue_IntValue:
			m[kv.Key] = strconv.FormatInt(v.IntValue, 10)
		case *commonpb.AnyValue_BoolValue:
			m[kv.Key] = strconv.FormatBool(v.BoolValue)
		case *commonpb.AnyValue_DoubleValue:
			m[kv.Key] = strconv.FormatFloat(v.DoubleValue, 'g', -1, 64)
		}
	}
	return m
}
