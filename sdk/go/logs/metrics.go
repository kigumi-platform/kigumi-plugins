package logs

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
)

// clientDuration is OpenTelemetry's http.client.request.duration, as
// Prometheus names it: each call Transport makes, to core or anywhere
// else, by method, server, status and error, timed to its response's
// headers, so a stream of events is not counted for as long as it lasts.
var clientDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
	Name:    "http_client_request_duration_seconds",
	Help:    "How long the plugin's HTTP calls take to answer, to core and to anything else (an engine, an IdP, a webhook), by method, server address and port, status code and error type.",
	Buckets: []float64{.005, .01, .025, .05, .075, .1, .25, .5, .75, 1, 2.5, 5, 7.5, 10},
}, []string{"http_request_method", "server_address", "server_port", "http_response_status_code", "error_type"})

func init() { metrics.MustRegisterSDK(clientDuration) }

// knownMethods keep the method label bounded; any other is _OTHER.
var knownMethods = map[string]bool{"GET": true, "HEAD": true, "POST": true, "PUT": true, "PATCH": true, "DELETE": true, "OPTIONS": true, "CONNECT": true, "TRACE": true}

// observe counts a call to r that answered resp or failed with err.
func observe(r *http.Request, start time.Time, resp *http.Response, err error) {
	method := r.Method
	if !knownMethods[method] {
		method = "_OTHER"
	}
	port := r.URL.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[r.URL.Scheme]
	}
	status, errType := "", ""
	switch {
	case err != nil:
		errType = errorType(err)
	case resp.StatusCode >= 400:
		status, errType = strconv.Itoa(resp.StatusCode), strconv.Itoa(resp.StatusCode)
	default:
		status = strconv.Itoa(resp.StatusCode)
	}
	metrics.Observe(r.Context(), clientDuration.WithLabelValues(method, r.URL.Hostname(), port, status, errType), time.Since(start).Seconds())
}

// errorType is a bounded name for why a call failed.
func errorType(err error) string {
	var ne net.Error
	var dns *net.DNSError
	var op *net.OpError
	switch {
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &ne) && ne.Timeout():
		return "timeout"
	case errors.As(err, &dns):
		return "dns"
	case errors.As(err, &op):
		return "connection"
	}
	return "_OTHER"
}
