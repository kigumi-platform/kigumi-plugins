package metrics

import (
	"context"

	"github.com/prometheus/client_golang/prometheus"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/internal/traceparent"
)

// Observe observes v in o, with the trace of ctx as its exemplar when that
// trace is sampled, so a slow bucket on a dashboard opens the trace that
// put a value in it. A trace not sampled is left out: the collector did not
// keep it, so a link to it would lead nowhere. Use it for every histogram
// observed while serving a request or handling an event; plain Observe
// only where there is no such work, as a queue's own wait.
func Observe(ctx context.Context, o prometheus.Observer, v float64) {
	if trace, _, sampled := traceparent.IDs(ctx); sampled {
		if eo, ok := o.(prometheus.ExemplarObserver); ok {
			eo.ObserveWithExemplar(v, prometheus.Labels{"trace_id": trace})
			return
		}
	}
	o.Observe(v)
}
