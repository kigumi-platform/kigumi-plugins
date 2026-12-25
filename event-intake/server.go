package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/audit"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/identity"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/permissions"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/route"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/serviceaccount"
)

// defaultPluginName is the plugin's name unless core configures another.
const defaultPluginName = "event-intake"

const (
	pluginVersion          = "0.1.0"
	capability             = "cdevents.v1"
	defaultMaxBodyBytes    = 1 << 20
	maxMaxBodyBytes        = 10 << 20
	defaultEventsPerMinute = 600
	maxConfigBytes         = 1 << 20
	defaultMaxKeptBytes    = 256 << 20
	// publishBatch and publishBytes are how many events, of about how many
	// bytes, go to core at once: core takes 500, of 1 MiB.
	publishBatch = 500
	publishBytes = 512 << 10
)

// auditSend is cdevents.v1's audit type for events sent.
const auditSend = "cdevents.event.create"

// config is the operator's.
type config struct {
	MaxBodyBytes    int64
	EventsPerMinute int
	MaxKeptBytes    int64
	Rules           []*matchRule
	SecretsDir      string
}

func parseConfig(raw []byte) (*config, error) {
	var in struct {
		MaxBodyBytes int64 `json:"maxBodyBytes"`
		MaxKeptBytes int64 `json:"maxKeptBytes"`
		RateLimit    struct {
			EventsPerMinute int `json:"eventsPerMinute"`
		} `json:"rateLimit"`
		Rules []struct {
			When   string `json:"when"`
			Entity string `json:"entity"`
		} `json:"rules"`
		SecretsDir string `json:"secretsDir"`
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return nil, err
	}
	c := &config{MaxBodyBytes: in.MaxBodyBytes, EventsPerMinute: in.RateLimit.EventsPerMinute, MaxKeptBytes: in.MaxKeptBytes, SecretsDir: in.SecretsDir}
	if c.MaxBodyBytes == 0 {
		c.MaxBodyBytes = defaultMaxBodyBytes
	}
	if c.MaxBodyBytes < 1<<16 || c.MaxBodyBytes > maxMaxBodyBytes {
		return nil, fmt.Errorf("maxBodyBytes is %d to %d", 1<<16, maxMaxBodyBytes)
	}
	if c.MaxKeptBytes == 0 {
		c.MaxKeptBytes = defaultMaxKeptBytes
	}
	if c.MaxKeptBytes < 16<<20 || c.MaxKeptBytes > 16<<30 {
		return nil, fmt.Errorf("maxKeptBytes is %d to %d", 16<<20, int64(16<<30))
	}
	if c.EventsPerMinute == 0 {
		c.EventsPerMinute = defaultEventsPerMinute
	}
	if c.EventsPerMinute < 1 || c.EventsPerMinute > 100_000 {
		return nil, errors.New("rateLimit.eventsPerMinute is 1 to 100000")
	}
	if len(in.Rules) > maxRules {
		return nil, fmt.Errorf("rules: at most %d", maxRules)
	}
	for i, r := range in.Rules {
		mr := &matchRule{When: r.When, Entity: r.Entity}
		if err := mr.compile(); err != nil {
			return nil, fmt.Errorf("rules[%d].%v", i, err)
		}
		c.Rules = append(c.Rules, mr)
	}
	return c, nil
}

type server struct {
	name       string
	configured atomic.Bool
	health     health.Conditions
	token      [sha256.Size]byte
	api        *http.ServeMux
	now        func() time.Time

	catalog *catalog.Client
	authz   *authz.Client
	events  *events.Publisher
	audit   *audit.Recorder
	// verify answers who a request's X-Kigumi-Identity is; replaceable for
	// tests.
	verify func(ctx context.Context, token string) (identity.Identity, error)

	log    *eventLog
	wake   chan struct{}
	limits *limiter

	// Incoming webhooks: the catalog's, the refusals counted for audit,
	// and assume, which acts as a hook's account; replaceable for tests.
	hooks    *catalog.Cache[map[string]*hook]
	refused  *refusals
	received *received
	// status reports incoming webhooks' conditions; nil without core.
	status *catalog.StatusReporter
	known  map[string]bool // the incoming webhooks last read, under mu
	assume func(ctx context.Context, sub, forRef string) (string, serviceaccount.Account, error)

	m struct {
		reg       *metrics.Registry
		received  *prometheus.CounterVec
		published *prometheus.CounterVec
		skipped   *prometheus.CounterVec
		hooks     *prometheus.CounterVec
	}

	mu  sync.Mutex
	cfg *config // nil until configured
}

func newServer(token, core, dataDir string) (*server, error) {
	s := &server{name: defaultPluginName, token: sha256.Sum256([]byte(token)), now: time.Now, wake: make(chan struct{}, 1)}
	hc := &http.Client{Timeout: 10 * time.Second, Transport: logs.Transport(nil)}
	s.catalog = &catalog.Client{Core: core, Token: token, HTTP: hc}
	s.authz = &authz.Client{Core: core, Token: token}
	s.events = events.NewPublisher(core, token)
	s.audit = audit.New(core, token)
	v := identity.NewVerifier(core, defaultPluginName, hc)
	s.verify = v.Verify
	s.limits = &limiter{now: func() time.Time { return s.now() }, buckets: map[string]*bucket{}}
	s.hooks = newHookCache(s)
	s.refused = &refusals{counts: map[refusalKey]*refusal{}}
	s.received = newReceived(filepath.Join(dataDir, "received"))
	s.assume = serviceaccount.NewAssumer(core, token, nil).Assume
	var err error
	if s.log, err = openEventLog(filepath.Join(dataDir, "events.jsonl"), func() time.Time { return s.now() }); err != nil {
		return nil, err
	}
	s.api = http.NewServeMux()
	s.initMetrics()
	s.api.HandleFunc("GET /_kigumi/manifest", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, http.StatusOK, s.manifest()) })
	s.api.HandleFunc("GET /_kigumi/health", s.handleHealth)
	s.api.HandleFunc("PUT /_kigumi/config", s.handleConfig)
	s.api.HandleFunc("POST /_kigumi/cap/"+capability+"/events", s.handleSend)
	s.api.HandleFunc("GET /_kigumi/cap/"+capability+"/events", s.handleList)
	s.api.HandleFunc("POST /_kigumi/cap/"+capability+"/hooks/{namespace}/{name}", s.handleHook)
	s.api.HandleFunc("GET /_kigumi/cap/"+validatorCapability+"/kinds", s.handleValidatedKinds)
	s.api.HandleFunc("POST /_kigumi/cap/"+validatorCapability+"/validate", s.handleValidate)
	s.api.HandleFunc("GET /_kigumi/cap/"+entityUICapability+"/extensions", s.handleExtensions)
	s.api.HandleFunc("GET /_kigumi/cap/"+entityUICapability+"/presence", s.handlePresence)
	s.api.HandleFunc("/", s.serveUI)
	s.health.ReadyWhen(health.Configured)
	s.health.Set("Publishing", true, "UpToDate", "")
	return s, nil
}

func (s *server) initMetrics() {
	r := metrics.New(defaultPluginName)
	s.m.reg = r
	s.m.received = r.Counter("events_received_total", "Events sent to the plugin, by status: accepted, duplicate, unmatched, forbidden, invalid, unsupported_type or too_old.", "status")
	s.m.published = r.Counter("events_published_total", "Events core took from the plugin, by type.", "type")
	s.m.skipped = r.Counter("events_skipped_total", "Events core refused, which are kept for listEvents but not published, by type.", "type")
	s.m.hooks = r.Counter("webhook_requests_total", "Requests to incoming webhooks, by result: taken, filtered, refused, map_failed, forbidden or unavailable.", "result")
	r.GaugeFunc("publish_backlog", "Events taken and not yet published to core.", func() float64 { return float64(s.log.backlog()) })
	r.GaugeFunc("kept_bytes", "About how many bytes the events kept take, of maxKeptBytes.", func() float64 { return float64(s.log.kept()) })
	s.api.Handle("GET /_kigumi/metrics", r.Handler())
}

// ServeHTTP checks the bearer token on every request before routing: core
// sends its own, also for the tools' calls, which reach the plugin only
// through core.
func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !s.tokenOK(r) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeError(w, http.StatusUnauthorized, "unauthorized", "missing or invalid plugin token")
		return
	}
	route.Hand(s.api, apiRoutes, mountPrefix).ServeHTTP(w, r)
}

func (s *server) tokenOK(r *http.Request) bool {
	h := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if len(h) <= len(prefix) || !strings.EqualFold(h[:len(prefix)], prefix) {
		return false
	}
	got := sha256.Sum256([]byte(h[len(prefix):]))
	return subtle.ConstantTimeCompare(got[:], s.token[:]) == 1
}

func (s *server) config() *config {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg
}

func (s *server) applyConfig(raw []byte) error {
	c, err := parseConfig(raw)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.cfg = c
	s.mu.Unlock()
	s.configured.Store(true)
	return nil
}

func (s *server) handleConfig(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxConfigBytes))
	if err == nil {
		err = s.applyConfig(raw)
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_config", err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) handleHealth(w http.ResponseWriter, r *http.Request) {
	s.health.SetConfigured(s.configured.Load())
	s.health.Write(w)
}

// ---- intake ----

// result is how one event went, cdevents.v1's Results item.
type result struct {
	Index   int    `json:"index"`
	ID      string `json:"id,omitempty"`
	Status  string `json:"status"`
	Entity  string `json:"entity,omitempty"`
	Message string `json:"message,omitempty"`
}

// sender is who sends events: their identity token and who it is.
type sender struct {
	token, sub string
	via        string // the incoming webhook, for events that came through one
}

// handleSend takes CDEvents from a tool or plugin, as the caller.
func (s *server) handleSend(w http.ResponseWriter, r *http.Request) {
	tok := r.Header.Get(identity.Header)
	if tok == "" {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "X-Kigumi-Identity is required")
		return
	}
	id, err := s.verify(r.Context(), tok)
	switch {
	case errors.Is(err, identity.ErrUnavailable):
		writeError(w, http.StatusServiceUnavailable, "unavailable", "the caller can't be checked now; try again")
		return
	case err != nil:
		writeError(w, http.StatusUnauthorized, "unauthenticated", "X-Kigumi-Identity is not valid")
		return
	}
	c := s.config()
	if c == nil {
		writeError(w, http.StatusServiceUnavailable, "unavailable", "event-intake is starting; try again")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, c.MaxBodyBytes))
	var tooBig *http.MaxBytesError
	switch {
	case errors.As(err, &tooBig):
		writeError(w, http.StatusRequestEntityTooLarge, "too_large", fmt.Sprintf("the body is over %d bytes", c.MaxBodyBytes))
		return
	case err != nil:
		writeError(w, http.StatusBadRequest, "bad_request", "the body can't be read")
		return
	}
	items, batch, err := readEvents(r.Header, body)
	switch {
	case errors.Is(err, errTooMany):
		writeError(w, http.StatusRequestEntityTooLarge, "too_large", err.Error())
		return
	case err != nil:
		writeError(w, http.StatusBadRequest, "bad_request", "the body is no CDEvent, CloudEvent with a CDEvent as data, or {\"events\": [...]} of them")
		return
	}
	s.answer(w, r, c, sender{token: tok, sub: id.Sub}, items, batch)
}

// answer takes items as from, and answers how each went.
// A batch is answered 200 with each event's status; one event, with its
// status as the answer's too.
func (s *server) answer(w http.ResponseWriter, r *http.Request, c *config, from sender, items []item, batch bool) {
	if ok, wait := s.limits.take(from.sub, len(items), c.EventsPerMinute); !ok {
		w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
		writeError(w, http.StatusTooManyRequests, "rate_limited", fmt.Sprintf("more than %d events a minute from %s; try again later", c.EventsPerMinute, from.sub))
		return
	}
	results, accepted, err := s.take(r.Context(), c, from, items)
	if err != nil {
		var retry *errRetry
		switch {
		case errors.Is(err, errSenderFull):
			slog.WarnContext(r.Context(), "a sender's events take a quarter of maxKeptBytes; refusing more", "sender", from.sub)
			w.Header().Set("Retry-After", "600")
			writeError(w, http.StatusTooManyRequests, "rate_limited", "the events kept from "+from.sub+" in the last day take all the room they may; send fewer or smaller ones")
			return
		case errors.Is(err, errFull):
			slog.ErrorContext(r.Context(), "the events kept take all of maxKeptBytes; refusing more")
			w.Header().Set("Retry-After", "600")
			writeError(w, http.StatusServiceUnavailable, "unavailable", "there is no room for more events now; try again later")
			return
		case errors.As(err, &retry):
			slog.WarnContext(r.Context(), "can't take events now", "err", err)
			w.Header().Set("Retry-After", "30")
			writeError(w, http.StatusServiceUnavailable, "unavailable", "events can't be matched or checked now; try again")
			return
		}
		slog.ErrorContext(r.Context(), "can't keep events", "err", err)
		w.Header().Set("Retry-After", "60")
		writeError(w, http.StatusServiceUnavailable, "unavailable", "events can't be kept now; try again")
		return
	}
	s.recordSend(r, results, accepted)
	if !batch {
		switch res := results[0]; res.Status {
		case statusAccepted:
			writeJSON(w, http.StatusAccepted, map[string]any{"results": results})
		case statusDuplicate:
			writeJSON(w, http.StatusOK, map[string]any{"results": results})
		case statusForbidden:
			writeError(w, http.StatusForbidden, "forbidden", res.Message)
		case statusUnmatched, statusUnsupported:
			writeError(w, http.StatusUnprocessableEntity, res.Status, res.Message)
		default:
			writeError(w, http.StatusBadRequest, res.Status, res.Message)
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": results})
}

// take checks, matches and keeps items, as from: kept before it answers,
// so an accepted event is on disk. An error keeps none of them.
func (s *server) take(ctx context.Context, c *config, from sender, items []item) ([]result, []event, error) {
	now := s.now().UTC()
	results := make([]result, len(items))
	types := make([]string, len(items))
	var checks []authz.Check
	var asked []int
	for i, it := range items {
		res := &results[i]
		res.Index = i
		if it.ev == nil {
			res.Status, res.Message = statusInvalid, it.err
			continue
		}
		e := it.ev
		res.ID = e.Context.ID
		typ, status, msg := e.check(now)
		if status != "" {
			res.Status, res.Message = status, msg
			continue
		}
		// Duplicates are told after the permission check, so the answer
		// never tells a sender which events others sent.
		ref, msg, err := s.match(ctx, c, e, typ, from.token)
		if err != nil {
			return nil, nil, err
		}
		if ref == "" {
			res.Status, res.Message = statusUnmatched, msg
			continue
		}
		res.Entity, types[i] = ref, typ
		checks = append(checks, authz.Check{Permission: permissions.CDEventsEventCreate, Resource: &authz.Resource{Type: "catalog-entity", Ref: ref}})
		asked = append(asked, i)
	}
	if len(checks) > 0 {
		allowed, err := s.authz.AllowedBatch(ctx, from.token, checks)
		if err != nil {
			return nil, nil, &errRetry{err}
		}
		for j, i := range asked {
			if !allowed[j] {
				results[i].Status = statusForbidden
				results[i].Message = "the sender needs " + permissions.CDEventsEventCreate + " on " + results[i].Entity
			}
		}
	}
	var evs []event
	var at []int // evs' places in items
	for _, i := range asked {
		res := &results[i]
		if res.Status != "" {
			continue
		}
		e := items[i].ev
		data, err := json.Marshal(e.data(from.sub, from.via))
		if err != nil || len(data) > maxDataBytes {
			res.Status, res.Message = statusInvalid, fmt.Sprintf("the event is over %d KiB; send a smaller subject.content", maxDataBytes>>10)
			continue
		}
		// The id is made from when it came too: one sent again after its
		// first is forgotten is a new event, which subscribers take.
		key := e.key(from.sub, from.via, res.Entity)
		evs = append(evs, event{ID: "cde-" + digest(key, now.Format(time.RFC3339Nano)), Type: types[i], Source: s.name, Subject: res.Entity, Time: now, Data: data, key: key, by: from.sub})
		at = append(at, i)
	}
	if len(evs) > 0 {
		taken, err := s.log.append(evs, c.MaxKeptBytes)
		if err != nil {
			return nil, nil, err
		}
		var accepted []event
		for j, ok := range taken {
			if ok {
				accepted = append(accepted, evs[j])
			} else {
				results[at[j]].Status = statusDuplicate
			}
		}
		evs = accepted
		select {
		case s.wake <- struct{}{}:
		default:
		}
	}
	for i := range results {
		if results[i].Status == "" {
			results[i].Status = statusAccepted
		}
		s.m.received.WithLabelValues(results[i].Status).Inc()
	}
	return results, evs, nil
}

// recordSend records a call's events in the audit trail, one event for
// the call.
func (s *server) recordSend(r *http.Request, results []result, accepted []event) {
	refused := map[string]int{}
	dups := 0
	for _, res := range results {
		switch res.Status {
		case statusAccepted:
		case statusDuplicate:
			dups++
		case statusUnsupported:
			refused["unsupportedType"]++
		case statusTooOld:
			refused["tooOld"]++
		default:
			refused[res.Status]++
		}
	}
	var list []string
	for _, e := range accepted {
		list = append(list, e.Subject+" "+e.Type+" "+e.ID)
	}
	data := map[string]any{}
	if len(list) > 0 {
		data["accepted"] = list
	}
	if len(refused) > 0 {
		data["refused"] = refused
	}
	if dups > 0 {
		data["duplicates"] = dups
	}
	outcome, reason := audit.Success, ""
	switch {
	case len(accepted) > 0 || dups > 0:
	case refused[statusForbidden] > 0:
		outcome, reason = audit.Denied, statusForbidden
	default:
		outcome, reason = audit.Failure, "refused"
	}
	s.audit.Report(r.Context(), r, audit.Event{Type: auditSend, Outcome: outcome, Reason: reason, Data: data})
}

// ---- listEvents ----

func (s *server) handleList(w http.ResponseWriter, r *http.Request) {
	tok := r.Header.Get(identity.Header)
	if tok == "" {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "X-Kigumi-Identity is required")
		return
	}
	limit := 100
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 500 {
			writeError(w, http.StatusBadRequest, "bad_limit", "limit is 1 to 500")
			return
		}
		limit = n
	}
	evs, next, err := s.log.scan(r.URL.Query().Get("cursor"), limit, func(chunk []event) ([]bool, error) {
		checks := make([]authz.Check, len(chunk))
		for i, e := range chunk {
			checks[i] = authz.Check{Permission: permissions.CDEventsEventRead, Resource: &authz.Resource{Type: "catalog-entity", Ref: e.Subject}}
		}
		return s.authz.AllowedBatch(r.Context(), tok, checks)
	})
	switch {
	case errors.Is(err, errGone):
		writeError(w, http.StatusGone, "gone", "the cursor is older than the day of events kept")
		return
	case errors.Is(err, errBadCursor):
		writeError(w, http.StatusBadRequest, "bad_cursor", "cursor is not one listEvents gave")
		return
	case err != nil:
		writeError(w, http.StatusServiceUnavailable, "unavailable", "permissions can't be checked now; try again")
		return
	}
	if evs == nil {
		evs = []event{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": evs, "nextCursor": next})
}

// ---- publishing ----

// run starts the plugin's work: publishing what it took and sending audit.
func (s *server) run(ctx context.Context) {
	go s.audit.Run(ctx)
	go s.publish(ctx)
	go s.refused.run(ctx, s)
	go s.received.run(ctx)
}

// publish sends taken events to core in order, and lets go of them only
// once core took them: a plugin stopped between taking and publishing
// publishes them when it starts again. Subscribers take each event once,
// by its id, so one sent twice is one event.
func (s *server) publish(ctx context.Context) {
	backoff := time.Second
	most := publishBatch
	for {
		evs := s.log.unpublished(most, publishBytes)
		if len(evs) == 0 {
			s.health.Set("Publishing", true, "UpToDate", "")
			select {
			case <-ctx.Done():
				return
			case <-s.wake:
			case <-time.After(time.Minute):
			}
			continue
		}
		out := make([]events.Event, len(evs))
		for i, e := range evs {
			t := e.Time
			out[i] = events.Event{ID: e.ID, Type: e.Type, Subject: e.Subject, Time: &t, Data: e.Data}
		}
		err := s.events.Send(ctx, out...)
		var refused *events.RefusedError
		switch {
		case errors.As(err, &refused):
			// One of them is wrong, by core: it takes all or none, so they
			// go in halves until the one is alone. Holding that one back
			// would hold back every event after.
			if len(evs) > 1 {
				most = len(evs) / 2
				continue
			}
			slog.Error("core refused an event; it isn't published", "err", err, "event", evs[0].ID, "type", evs[0].Type)
			s.m.skipped.WithLabelValues(evs[0].Type).Inc()
			most = publishBatch
		case err != nil:
			s.health.Set("Publishing", false, "CoreUnavailable", "events wait to be published: "+err.Error())
			wait := max(backoff, events.RetryAfter(err))
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
			backoff = min(backoff*2, time.Minute)
			continue
		default:
			for _, e := range evs {
				s.m.published.WithLabelValues(e.Type).Inc()
			}
			most = min(most*2, publishBatch)
		}
		backoff = time.Second
		if err := s.log.markPublished(evs[len(evs)-1].seq); err != nil {
			slog.Error("can't save how far events are published; some may be published again", "err", err)
		}
	}
}

// ---- rate limits ----

// limiter allows each sender eventsPerMinute, as a token bucket that
// fills in a minute.
type limiter struct {
	now func() time.Time

	mu      sync.Mutex
	buckets map[string]*bucket
}

type bucket struct {
	tokens float64
	at     time.Time
}

const maxBuckets = 10000

// take takes n events' worth for who, or answers how long until there is.
// More than a minute's worth goes when the bucket is full, and is paid back
// before the next: waiting would never make room for it.
func (l *limiter) take(who string, n, perMinute int) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	b := l.buckets[who]
	if b == nil {
		if len(l.buckets) >= maxBuckets {
			for k, v := range l.buckets {
				if now.Sub(v.at) > time.Minute {
					delete(l.buckets, k)
				}
			}
		}
		b = &bucket{tokens: float64(perMinute), at: now}
		l.buckets[who] = b
	}
	rate := float64(perMinute) / 60
	b.tokens = min(float64(perMinute), b.tokens+now.Sub(b.at).Seconds()*rate)
	b.at = now
	if want := float64(min(n, perMinute)); b.tokens < want {
		return false, time.Duration((want - b.tokens) / rate * float64(time.Second))
	}
	b.tokens -= float64(n)
	return true, 0
}

// ---- manifest ----

func (s *server) manifest() map[string]any {
	types := make([]string, len(eventTypes))
	for i, t := range eventTypes {
		types[i] = kigumiType(t)
	}
	return map[string]any{
		"apiVersion":  "kigumi/v1",
		"name":        s.name,
		"version":     pluginVersion,
		"title":       "Delivery events",
		"description": "Takes CDEvents from CI, deploy, test and incident tools, ties each to its catalog entity, and publishes them for Workflows' triggers and event subscriptions",
		"telemetry":   map[string]any{"metrics": map[string]any{"prefix": metrics.Prefix(defaultPluginName)}},
		"provides":    []string{capability, validatorCapability, entityUICapability},
		"requires":    []string{"catalog.v1", "permission.v1"},
		"optional":    []string{"entity-status.v1"},
		"audit":       map[string]any{"types": s.auditTypes()},
		"mount":       defaultPrefix,
		"public":      []string{"/assets/"}, // the tab's module, which the catalog loads without a session
		"api":         map[string]any{"openapi": "/openapi.yml"},
		"permissions": []map[string]any{
			{"name": s.permRead(), "resource": "catalog-entity", "description": "See what came to an incoming webhook lately and what became of each request: results, events made and who sent them"},
			{"name": s.permPayload(), "resource": "catalog-entity", "implies": []string{s.permRead()}, "description": "See the requests a tool sent to an incoming webhook: headers, secrets masked, and bodies"},
		},
		"events": map[string]any{"provides": types, "subscribes": []string{catalog.EntityChanged}},
		// What it may make the catalog do for a person: matching reads as
		// the sender, and the Received tab as the viewer.
		"delegation": map[string][]string{"catalog.v1": {permissions.CatalogEntityRead}},
		"configSchema": map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"properties": map[string]any{
				"maxBodyBytes": map[string]any{"type": "integer", "minimum": 1 << 16, "maximum": maxMaxBodyBytes, "default": defaultMaxBodyBytes,
					"description": "The largest request taken, in bytes; a larger one is answered 413"},
				"maxKeptBytes": map[string]any{"type": "integer", "minimum": 16 << 20, "maximum": int64(16 << 30), "default": defaultMaxKeptBytes,
					"description": "About how many bytes the last day's events may take, in memory and twice that on disk; each sender's may take a quarter. Past it, 429 for the sender or 503"},
				"rateLimit": map[string]any{"type": "object", "additionalProperties": false, "description": "How many events each sender may send",
					"properties": map[string]any{"eventsPerMinute": map[string]any{"type": "integer", "minimum": 1, "maximum": 100000, "default": defaultEventsPerMinute,
						"description": "Events a minute for each sender, a service account or plugin; past it, 429 with Retry-After"}}},
				"secretsDir": map[string]any{"type": "string", "minLength": 1,
					"description": "Where incoming webhooks' secrets are: <secretsDir>/<namespace>/<group>/<name>, each team's in its own folder, one value a line"},
				"rules": map[string]any{"type": "array", "maxItems": maxRules,
					"description": "How events that name no entity, Repository URL or image are tied to one: the first rule whose when is true and whose entity gives a ref",
					"items": map[string]any{"type": "object", "additionalProperties": false, "required": []string{"entity"},
						"properties": map[string]any{
							"when":   map[string]any{"type": "string", "minLength": 1, "maxLength": 2000, "description": "A CEL expression of event (the CDEvent as sent) and type (its cdevents.v1 type), giving a bool; unset, always"},
							"entity": map[string]any{"type": "string", "minLength": 1, "maxLength": 2000, "description": "A CEL expression giving the entity's ref, such as 'component:default/' + event.subject.content.pipelineName"},
						}}},
			},
		},
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func writeJSONTo(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func writeError(w http.ResponseWriter, code int, errCode, msg string) {
	writeJSON(w, code, map[string]any{"error": map[string]string{"code": errCode, "message": msg}})
}
