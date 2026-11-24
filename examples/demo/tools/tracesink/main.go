// Command tracesink is the demo's stand-in OpenTelemetry collector: it takes
// the spans core sends over OTLP/HTTP (telemetry.tracing) and keeps the
// latest in memory, so smoke can check that a request makes one trace
// through core and the plugins. GET /spans?trace=<id> lists a trace's
// spans, and ?attr=<key>=<value> the spans with that attribute, as JSON.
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

	coltrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	"google.golang.org/protobuf/proto"
)

// maxSpans is how many spans it keeps; older ones are dropped.
const maxSpans = 50000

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
	http.HandleFunc("POST /v1/traces", func(w http.ResponseWriter, r *http.Request) {
		var body io.Reader = io.LimitReader(r.Body, 32<<20)
		if r.Header.Get("Content-Encoding") == "gzip" {
			z, err := gzip.NewReader(body)
			if err != nil {
				http.Error(w, "bad gzip", http.StatusBadRequest)
				return
			}
			body = z
		}
		b, err := io.ReadAll(body)
		if err != nil {
			http.Error(w, "cannot read the body", http.StatusBadRequest)
			return
		}
		var req coltrace.ExportTraceServiceRequest
		if err := proto.Unmarshal(b, &req); err != nil {
			http.Error(w, "not an OTLP export", http.StatusBadRequest)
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
		w.Header().Set("Content-Type", "application/x-protobuf")
		b, _ = proto.Marshal(&coltrace.ExportTraceServiceResponse{})
		w.Write(b)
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
	log.Printf("taking OTLP/HTTP spans on http://%s/v1/traces", *addr)
	log.Fatal(http.ListenAndServe(*addr, nil))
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
