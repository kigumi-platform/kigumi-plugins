package main

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/glob"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/software"
)

// How often a server is read, and again after a failure. Tests change them.
var (
	readEvery = 5 * time.Minute
	retryMin  = 5 * time.Second
	// staleAfter is for how long what was read answers when the server is
	// away since.
	staleAfter = 15 * time.Minute
)

// series is one instance of some software.
type series struct {
	labels            map[string]string
	software, version string
}

// result is what a query last gave. Its series are never changed.
type result struct {
	series  []series
	at      time.Time // when they were read, zero for never
	err     error     // of the last try, nil when it worked
	partial string
	// unread is how many series have no version.
	unread int

	mu sync.Mutex
	by map[string]map[string][]int // label -> value -> series, made when asked
}

// with are the series whose label has the value.
func (r *result) with(label, value string) []int {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.by == nil {
		r.by = map[string]map[string][]int{}
	}
	if r.by[label] == nil {
		r.by[label] = map[string][]int{}
		for i := range r.series {
			v := r.series[i].labels[label]
			r.by[label][v] = append(r.by[label][v], i)
		}
	}
	return r.by[label][value]
}

// promServer is one Prometheus and what it last answered.
type promServer struct {
	id, title string
	client    *client
	queries   []*query
	now       func() time.Time
	changed   func(*promServer) // after every read

	mu      sync.RWMutex
	results map[*query]*result
	tried   bool
}

// run reads the server again and again until ctx ends.
func (p *promServer) run(ctx context.Context) {
	wait := retryMin
	for {
		next := readEvery
		if ok := p.readAll(ctx); ctx.Err() != nil {
			return
		} else if ok {
			wait = retryMin
		} else {
			next, wait = min(wait, readEvery), min(2*wait, readEvery)
		}
		p.changed(p)
		select {
		case <-ctx.Done():
			return
		case <-time.After(next):
		}
	}
}

// readAll runs every query once. It is false when one could not be, and
// trying again soon can help.
func (p *promServer) readAll(ctx context.Context) bool {
	ok := true
	// Two names can share a query, such as redis and valkey.
	type answer struct {
		series  []map[string]string
		partial string
		err     error
	}
	asked := map[string]answer{}
	for _, q := range p.queries {
		a, done := asked[q.expr]
		if !done {
			a.series, a.partial, a.err = p.client.query(ctx, q.expr)
			asked[q.expr] = a
		}
		if ctx.Err() != nil {
			return false
		}
		r := &result{err: a.err, partial: a.partial}
		if a.err != nil {
			ok = false
			p.mu.RLock()
			if was := p.results[q]; was != nil {
				r.series, r.at, r.unread = was.series, was.at, was.unread
			}
			p.mu.RUnlock()
		} else {
			r.at = p.now()
			for _, l := range a.series {
				if name, v := q.read(l); name != "" && v != "" {
					r.series = append(r.series, series{l, name, v})
				} else {
					r.unread++
				}
			}
		}
		p.mu.Lock()
		p.results[q] = r
		p.mu.Unlock()
	}
	p.mu.Lock()
	p.tried = true
	p.mu.Unlock()
	return ok
}

func (p *promServer) result(q *query) *result {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.results[q]
}

// limit is that a label has one of the values, patterns when pattern is.
type limit struct {
	label  string
	values []limitValue
}

type limitValue struct {
	v       string
	pattern bool
}

func (l *limit) allows(v string) bool {
	return slices.ContainsFunc(l.values, func(a limitValue) bool { return a.v == v || a.pattern && glob.Match(a.v, v) })
}

// parts is the software t's series tell, each once and sorted, and when
// that was read. f is why it can't be told, nil when it can.
func (t *target) parts(now time.Time) (out []software.Part, at time.Time, f *software.Failure) {
	for _, q := range t.queries {
		r := t.server.result(q)
		if r == nil {
			return nil, at, &software.Failure{Reason: software.Pending, Message: "Its metrics are being read."}
		}
		if r.at.IsZero() || now.Sub(r.at) > staleAfter {
			f := &software.Failure{Reason: software.Unavailable, Message: t.server.title + " can't be read right now."}
			if e := (*promError)(nil); errors.As(r.err, &e) && (e.status == http.StatusUnauthorized || e.status == http.StatusForbidden) {
				f = &software.Failure{Reason: software.Refused, Message: "kigumi doesn't have access to " + t.server.title + "."}
			}
			return nil, at, f
		}
		if at.IsZero() || r.at.Before(at) {
			at = r.at
		}
		each := func(s *series) {
			if !t.owns(s.labels) {
				return
			}
			out = append(out, software.Part{Name: s.software, Version: s.version, Purl: "pkg:generic/" + s.software})
		}
		if len(t.labels) > 0 {
			for _, i := range r.with(t.labels[0].name, t.labels[0].value) {
				each(&r.series[i])
			}
		} else {
			for i := range r.series {
				each(&r.series[i])
			}
		}
	}
	slices.SortFunc(out, func(a, b software.Part) int {
		return cmp.Or(strings.Compare(a.Name, b.Name), strings.Compare(a.Version, b.Version))
	})
	return slices.CompactFunc(out, func(a, b software.Part) bool { return a.Name == b.Name && a.Version == b.Version }), at, nil
}

// owns says whether a series with these labels is t's.
func (t *target) owns(labels map[string]string) bool {
	for _, l := range t.labels {
		if labels[l.name] != l.value {
			return false
		}
	}
	for i := range t.limits {
		if !t.limits[i].allows(labels[t.limits[i].label]) {
			return false
		}
	}
	return true
}
