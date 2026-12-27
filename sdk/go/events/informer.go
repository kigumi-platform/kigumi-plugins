package events

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
)

const (
	// DefaultResync is how often an Informer lists again by itself.
	DefaultResync = 10 * time.Minute
	// headTimeout bounds asking core for the head.
	headTimeout = 10 * time.Second
	// startQuiet is how long after it starts an Informer takes core not
	// answering, or answering 503, as core starting, logged at debug.
	startQuiet = time.Minute
	// maxLine is the longest line of a stream an Informer reads.
	maxLine = 1 << 20
)

// Received is an event as a watcher hears it: CloudEvents 1.0 with the
// hub's resource version. It is a hint that Subject changed at Source,
// not the state: ask the owner for that.
type Received struct {
	ID              string          `json:"id"`
	Source          string          `json:"source"`
	Type            string          `json:"type"`
	Subject         string          `json:"subject,omitempty"`
	Time            time.Time       `json:"time"`
	Data            json.RawMessage `json:"data,omitempty"`
	ResourceVersion string          `json:"resourceversion"`
	// TraceParent is the trace of the work that caused the event, when
	// its publisher said; see Context.
	TraceParent string `json:"traceparent,omitempty"`
}

// Context is ctx with the event's trace, so the calls to core made for it
// join the trace of what caused it (see logs.Propagate), and its log
// lines carry trace_id.
func (r Received) Context(ctx context.Context) context.Context {
	return logs.WithTraceParent(ctx, r.TraceParent)
}

// InformerOptions say what an Informer watches and what it calls.
type InformerOptions struct {
	// Name names the informer in its metrics (informer_*), such as
	// catalog; default events.
	Name string
	// Types are event types or prefixes ending in .*, within the
	// manifest's events.subscribes; empty is every type it subscribes to.
	Types []string
	// Subject, when set, hears only events about it.
	Subject string
	// Exportable hears every event of a type that may leave kigumi (an
	// event type's export), with data, whatever the manifest subscribes
	// to: for the plugin kigumi.yml lets export events
	// (plugins[].exportEvents); core answers any other 403.
	Exportable bool
	// ResourceVersion, when set, is where the first watch starts, such as
	// the version a consumer kept before it stopped, without listing first.
	// When it is gone (410), List is called as after any gap.
	ResourceVersion string
	// List reads the owner's current state into the consumer's cache, or
	// enqueues every key. It is called first, again after the watch's
	// version is gone (410, a core restart), and every Resync. An error
	// is retried with backoff.
	List func(ctx context.Context) error
	// OnEvent is called with each event heard after the list, in order.
	// It must not block long: enqueue a key and return.
	OnEvent func(Received)
	// OnVersion, when set, is called with the version the watch has
	// reached once OnEvent has returned for every event up to it, after
	// each event and bookmark: the version to keep, to start from again
	// (ResourceVersion) without missing an event OnEvent took.
	OnVersion func(resourceVersion string)
	// Resync is how often List is called again, ±10%, while the watch
	// stays open; 0 is DefaultResync and a negative one never.
	Resync time.Duration
	// HTTP watches and asks for the head; it must have no Timeout, as a
	// stream lasts minutes. Nil is a client without one.
	HTTP *http.Client
	// Log is slog's default when nil.
	Log *slog.Logger
}

// Informer lists then watches, as Kubernetes' informers do: it takes the
// hub's head, calls List, then watches from that version, moving on with
// each event and bookmark. After a disconnect it watches from the last
// version it had; when that is gone it lists again. Events are hints and
// List is the truth, so a consumer reconciles by key, and the resync
// heals whatever an event missed. Make one with NewInformer and run Run.
type Informer struct {
	core, token string
	opts        InformerOptions
	http        *http.Client
	log         *slog.Logger

	retryMin, retryMax, stableFor time.Duration
	quiet                         time.Duration // startQuiet

	listMu sync.Mutex // one List at a time
	rv     atomic.Pointer[string]
	synced atomic.Bool
	live   atomic.Bool
	// forbidden is set once a 403 has been logged, until a call succeeds.
	forbidden bool
	// started is when Run began: core still starting then is no news.
	started time.Time
}

// NewInformer makes an Informer for core (KIGUMI_CORE) and token
// (KIGUMI_TOKEN).
func NewInformer(core, token string, opts InformerOptions) *Informer {
	i := &Informer{core: strings.TrimSuffix(core, "/"), token: token, opts: opts, http: opts.HTTP, log: opts.Log,
		retryMin: retryMin, retryMax: 10 * time.Second, stableFor: 5 * time.Second, quiet: startQuiet}
	if i.http == nil {
		i.http = &http.Client{Transport: logs.Transport(nil)}
	}
	if i.log == nil {
		i.log = slog.Default()
	}
	if i.opts.Resync == 0 {
		i.opts.Resync = DefaultResync
	}
	if i.opts.Name == "" {
		i.opts.Name = "events"
	}
	informerWatching.WithLabelValues(i.opts.Name).Set(0)
	return i
}

// HasSynced reports whether List has succeeded once; it stays true.
func (i *Informer) HasSynced() bool { return i.synced.Load() }

// Live reports whether a watch stream is open now.
func (i *Informer) Live() bool { return i.live.Load() }

// ResourceVersion is the latest version the Informer has, empty before
// the first head.
func (i *Informer) ResourceVersion() string {
	if p := i.rv.Load(); p != nil {
		return *p
	}
	return ""
}

func (i *Informer) setRV(v string) {
	if v != "" {
		i.rv.Store(&v)
	}
}

// errGone is the watch's version left the window: list again.
var errGone = errors.New("the resource version is gone")

// statusError is an answer from core other than the one asked for.
type statusError struct {
	code int
	body string
}

func (e *statusError) Error() string { return fmt.Sprintf("core answered %d: %s", e.code, e.body) }

// Run lists and watches until ctx ends.
func (i *Informer) Run(ctx context.Context) {
	i.started = time.Now()
	resyncNow := make(chan struct{}, 1)
	if i.opts.Resync > 0 {
		go i.resync(ctx, resyncNow)
	}
	backoff := i.retryMin
	wait := func() {
		select {
		case <-time.After(backoff):
		case <-ctx.Done():
		}
		backoff = min(backoff*2, i.retryMax)
	}
	needList, gones, reason := true, 0, "start"
	if i.opts.ResourceVersion != "" {
		i.setRV(i.opts.ResourceVersion)
		needList = false
	}
	for ctx.Err() == nil {
		if needList {
			rv, err := i.head(ctx)
			if err == nil {
				err = i.list(ctx, reason)
			}
			if err != nil {
				if ctx.Err() == nil {
					i.failed("cannot list; trying again", err, backoff)
					wait()
				}
				continue
			}
			i.setRV(rv)
			i.reached(rv)
			i.synced.Store(true)
			needList = false
			select {
			case resyncNow <- struct{}{}: // the resync's clock starts again
			default:
			}
		}
		start := time.Now()
		err := i.watch(ctx, i.ResourceVersion())
		switch {
		case ctx.Err() != nil:
			return
		case errors.Is(err, errGone):
			i.log.Info("the watch's resource version is gone; listing again")
			needList, reason = true, "gone"
			if gones++; gones > 1 {
				wait()
			}
			continue
		}
		gones = 0
		if time.Since(start) >= i.stableFor {
			backoff = i.retryMin
			continue
		}
		if err != nil {
			i.failed("cannot watch events; trying again", err, backoff)
		}
		wait()
	}
}

// failed logs err, a 403 at error level once until a call succeeds.
func (i *Informer) failed(msg string, err error, in time.Duration) {
	var se *statusError
	if errors.As(err, &se) && se.code == http.StatusForbidden {
		if !i.forbidden {
			i.forbidden = true
			i.log.Error(msg+" (does the manifest subscribe to these types in events.subscribes?)", "err", err, "in", in)
			return
		}
		i.log.Debug(msg, "err", err, "in", in)
		return
	}
	if !i.synced.Load() && time.Since(i.started) < i.quiet && (se == nil || se.code == http.StatusServiceUnavailable) {
		// Core may still be starting.
		i.log.Debug(msg, "err", err, "in", in)
		return
	}
	i.log.Warn(msg, "err", err, "in", in)
}

// resync calls List every Resync, ±10%, once synced; a value on reset
// starts the clock again.
func (i *Informer) resync(ctx context.Context, reset <-chan struct{}) {
	next := func() time.Duration {
		r := i.opts.Resync
		return r + time.Duration((rand.Float64()*0.2-0.1)*float64(r))
	}
	t := time.NewTimer(next())
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-reset:
		case <-t.C:
			if i.HasSynced() {
				if err := i.list(ctx, "resync"); err != nil && ctx.Err() == nil {
					i.log.Warn("cannot resync; the watch goes on", "err", err)
				}
			}
		}
		t.Reset(next())
	}
}

// list calls List, one at a time, answering a panic as an error, and
// counts it under reason.
func (i *Informer) list(ctx context.Context, reason string) (err error) {
	defer func() {
		result := "success"
		if err != nil {
			result = "error"
		} else {
			informerSynced.WithLabelValues(i.opts.Name).SetToCurrentTime()
		}
		if ctx.Err() == nil {
			informerLists.WithLabelValues(i.opts.Name, reason, result).Inc()
		}
	}()
	if i.opts.List == nil {
		return nil
	}
	i.listMu.Lock()
	defer i.listMu.Unlock()
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("list panicked: %v", r)
		}
	}()
	return i.opts.List(ctx)
}

// query is the filters, with extra.
func (i *Informer) query(extra url.Values) string {
	if len(i.opts.Types) > 0 {
		extra.Set("types", strings.Join(i.opts.Types, ","))
	}
	if i.opts.Subject != "" {
		extra.Set("subject", i.opts.Subject)
	}
	if i.opts.Exportable {
		extra.Set("exportable", "true")
	}
	return i.core + publishPath + "?" + extra.Encode()
}

func (i *Informer) get(ctx context.Context, u string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+i.token)
	return i.http.Do(req)
}

// head asks core for the head's version.
func (i *Informer) head(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, headTimeout)
	defer cancel()
	resp, err := i.get(ctx, i.query(url.Values{"limit": {"0"}}))
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != http.StatusOK {
		return "", &statusError{resp.StatusCode, string(bytes.TrimSpace(raw))}
	}
	var out struct {
		ResourceVersion string `json:"resourceVersion"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.ResourceVersion == "" {
		return "", fmt.Errorf("core's head has no resourceVersion: %s", bytes.TrimSpace(raw))
	}
	i.forbidden = false
	return out.ResourceVersion, nil
}

// watch streams events from rv until the stream ends, answering errGone
// when rv left the window.
func (i *Informer) watch(ctx context.Context, rv string) error {
	resp, err := i.get(ctx, i.query(url.Values{"watch": {"true"}, "resourceVersion": {rv}}))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusGone:
		return errGone
	default:
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		return &statusError{resp.StatusCode, string(bytes.TrimSpace(raw))}
	}
	i.forbidden = false
	i.live.Store(true)
	informerWatching.WithLabelValues(i.opts.Name).Set(1)
	defer func() {
		i.live.Store(false)
		informerWatching.WithLabelValues(i.opts.Name).Set(0)
	}()
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), maxLine)
	var id, event string
	var data []string
	for sc.Scan() {
		line := sc.Text()
		if line != "" {
			field, value, _ := strings.Cut(line, ":")
			value = strings.TrimPrefix(value, " ")
			switch field {
			case "id":
				id = value
			case "event":
				event = value
			case "data":
				data = append(data, value)
			}
			continue
		}
		if err := i.dispatch(id, event, strings.Join(data, "\n")); err != nil {
			return err
		}
		id, event, data = "", "", nil
	}
	if err := sc.Err(); err != nil && ctx.Err() == nil {
		return err
	}
	return nil
}

// dispatch handles one message of the stream.
func (i *Informer) dispatch(id, event, data string) error {
	switch event {
	case "ready":
		var r struct {
			ResourceVersion string `json:"resourceVersion"`
			Relist          bool   `json:"relist"`
		}
		if err := json.Unmarshal([]byte(data), &r); err != nil {
			i.log.Warn("core's ready event is not JSON", "err", err)
			return nil
		}
		if r.Relist {
			return errGone
		}
		i.setRV(r.ResourceVersion)
	case "bookmark":
		var b struct {
			ResourceVersion string `json:"resourceVersion"`
		}
		_ = json.Unmarshal([]byte(data), &b)
		i.setRV(cmp.Or(b.ResourceVersion, id))
		i.reached(cmp.Or(b.ResourceVersion, id))
	case "", "message":
		if data == "" {
			return nil
		}
		var ev Received
		if err := json.Unmarshal([]byte(data), &ev); err != nil {
			i.log.Warn("skipping an event that is not a CloudEvent in JSON", "id", id, "err", err)
			i.setRV(id)
			i.reached(id)
			return nil
		}
		i.setRV(cmp.Or(id, ev.ResourceVersion))
		if ev.ResourceVersion == "" {
			ev.ResourceVersion = id
		}
		i.deliver(ev)
		i.reached(ev.ResourceVersion)
	}
	return nil
}

// reached tells OnVersion that everything up to rv was handled.
func (i *Informer) reached(rv string) {
	if i.opts.OnVersion != nil && rv != "" {
		i.opts.OnVersion(rv)
	}
}

// deliver calls OnEvent, logging a panic.
func (i *Informer) deliver(ev Received) {
	if i.opts.OnEvent == nil {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			i.log.Error("OnEvent panicked", "type", ev.Type, "subject", ev.Subject, "panic", r)
		}
	}()
	informerEvents.WithLabelValues(i.opts.Name).Inc()
	i.opts.OnEvent(ev)
}
