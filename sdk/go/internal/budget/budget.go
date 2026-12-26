// Package budget carries how long a plugin has to start its answer to a
// request, as core says in X-Kigumi-Timeout-Ms, in the request's context.
// sdk/go/logs sets it and holds calls to core to it.
package budget

import (
	"context"
	"net/http"
	"strconv"
	"sync/atomic"
	"time"
)

// Header is how core says how long the plugin has, in milliseconds.
const Header = "X-Kigumi-Timeout-Ms"

// The share of the time left, and the most of it, a plugin keeps for itself
// when it calls on, as core does.
const (
	marginShare = 10
	maxMargin   = time.Second
)

type key struct{}

type budget struct {
	deadline time.Time
	over     atomic.Bool // the answer has started, or the request is done: no limit any more
}

// Left is how long a call made with ctx may take to be answered; ok is
// false when there is no limit.
func Left(ctx context.Context) (left time.Duration, ok bool) {
	b, _ := ctx.Value(key{}).(*budget)
	if b == nil || b.over.Load() {
		return 0, false
	}
	left = time.Until(b.deadline)
	return left - min(left/marginShare, maxMargin), true
}

// Start puts r's limit in its context. The writer it answers notices when
// the answer starts; done must be called when the request is done. Without
// a limit it answers w and r themselves.
func Start(w http.ResponseWriter, r *http.Request) (_ http.ResponseWriter, _ *http.Request, done func()) {
	ms, err := strconv.ParseInt(r.Header.Get(Header), 10, 64)
	if err != nil || ms <= 0 || ms > int64(time.Hour/time.Millisecond) {
		return w, r, func() {}
	}
	b := &budget{deadline: time.Now().Add(time.Duration(ms) * time.Millisecond)}
	return &writer{w, b}, r.WithContext(context.WithValue(r.Context(), key{}, b)), func() { b.over.Store(true) }
}

type writer struct {
	http.ResponseWriter
	b *budget
}

func (w *writer) WriteHeader(code int) {
	if code >= 200 {
		w.b.over.Store(true)
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *writer) Write(p []byte) (int, error) {
	w.b.over.Store(true)
	return w.ResponseWriter.Write(p)
}

func (w *writer) Flush() {
	w.b.over.Store(true)
	http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *writer) Unwrap() http.ResponseWriter { return w.ResponseWriter }
