// Package traceparent keeps a W3C traceparent in a context, for the SDK's
// packages that read it: logs, which writes its trace_id on each line, and
// metrics, which adds it to observations as an exemplar.
package traceparent

import (
	"context"
	"regexp"
	"strconv"
)

// re is W3C Trace Context's traceparent, version 00.
var re = regexp.MustCompile(`^00-([0-9a-f]{32})-([0-9a-f]{16})-([0-9a-f]{2})$`)

type key struct{}

// With is ctx with tp; ctx itself when tp is not a traceparent.
func With(ctx context.Context, tp string) context.Context {
	if !re.MatchString(tp) {
		return ctx
	}
	return context.WithValue(ctx, key{}, tp)
}

// Of is the traceparent in ctx, or "".
func Of(ctx context.Context) string {
	tp, _ := ctx.Value(key{}).(string)
	return tp
}

// IDs are the trace and span ids of the traceparent in ctx, and whether
// its trace is sampled: kept by the collector, so a link to it leads
// somewhere. Empty when ctx has none.
func IDs(ctx context.Context) (trace, span string, sampled bool) {
	m := re.FindStringSubmatch(Of(ctx))
	if m == nil {
		return "", "", false
	}
	flags, _ := strconv.ParseUint(m[3], 16, 8)
	return m[1], m[2], flags&1 == 1
}
