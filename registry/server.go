package main

import (
	"cmp"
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
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/credential"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/permissions"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/route"
)

// defaultPluginName is the plugin's name unless core configures another.
const defaultPluginName = "registry"

const (
	pluginVersion       = "0.1.0"
	defaultMaxBodyBytes = 1 << 20
	maxMaxBodyBytes     = 10 << 20
	defaultSpoolMax     = 10000
	maxConfigBytes      = 1 << 20
	// retryFor is how long a delivery the catalog cannot place yet, such
	// as while it has not read every source, is tried again.
	retryFor = time.Hour
)

// typePush is registry.v1's event.
const typePush = "registry.push.v1"

// Audit types, registry.v1's.
const (
	auditForward = "registry.event.create"
	auditRefuse  = "registry.webhook.refuse"
)

// config is the operator's: the registries and where their secrets are.
type config struct {
	SecretsDir   string
	Registries   map[string]*registry
	MaxBodyBytes int64
	SpoolMax     int
	// tab is the entities with the Tags tab, entity those with the Images
	// tab; tabs the extensions answer for a catalog without and with not.
	tab, entity *entitymatch.Match
	tabs        [2]extensionsAnswer
}

func parseConfig(raw []byte) (*config, error) {
	var in struct {
		SecretsDir   string           `json:"secretsDir"`
		Registries   []registryConfig `json:"registries"`
		MaxBodyBytes int64            `json:"maxBodyBytes"`
		Spool        struct {
			MaxItems int `json:"maxItems"`
		} `json:"spool"`
		RepositoryTabs *tabConfig `json:"repositoryTabs"`
		EntityTab      *tabConfig `json:"entityTab"`
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return nil, err
	}
	c := &config{SecretsDir: in.SecretsDir, Registries: map[string]*registry{}, MaxBodyBytes: in.MaxBodyBytes, SpoolMax: in.Spool.MaxItems, tab: defaultTab(), entity: defaultEntityTab()}
	for _, t := range []struct {
		key  string
		in   *tabConfig
		into **entitymatch.Match
	}{{"repositoryTabs", in.RepositoryTabs, &c.tab}, {"entityTab", in.EntityTab, &c.entity}} {
		if t.in == nil {
			continue
		}
		if t.in.Match == nil {
			return nil, errors.New(t.key + ": a match is required")
		}
		if err := cmp.Or(t.in.Match.Check(), t.in.Match.CheckKindRefs()); err != nil {
			return nil, fmt.Errorf("%s.match.%w", t.key, err)
		}
		*t.into = t.in.Match
	}
	for i, withNot := range []bool{false, true} {
		c.tabs[i] = extensionsFor(c.tab, c.entity, withNot)
	}
	if c.MaxBodyBytes == 0 {
		c.MaxBodyBytes = defaultMaxBodyBytes
	}
	if c.MaxBodyBytes < 1<<16 || c.MaxBodyBytes > maxMaxBodyBytes {
		return nil, fmt.Errorf("maxBodyBytes is %d to %d", 1<<16, maxMaxBodyBytes)
	}
	if c.SpoolMax == 0 {
		c.SpoolMax = defaultSpoolMax
	}
	if c.SpoolMax < 100 || c.SpoolMax > 1_000_000 {
		return nil, errors.New("spool.maxItems is 100 to 1000000")
	}
	if len(in.Registries) > 50 {
		return nil, errors.New("registries: up to 50")
	}
	for _, rc := range in.Registries {
		r, err := newRegistry(rc)
		if err != nil {
			return nil, err
		}
		if _, dup := c.Registries[r.ID]; dup {
			return nil, fmt.Errorf("registries: %s twice", r.ID)
		}
		if (r.WebhookSecret != "" || r.Read.TokenFile() != "") && c.SecretsDir == "" {
			return nil, fmt.Errorf("registries.%s names a secret, so secretsDir is required", r.ID)
		}
		c.Registries[r.ID] = r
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

	spool   *spool
	seen    *seen
	log     *eventLog
	wake    chan struct{}
	refused *refusals
	answers answers

	m struct {
		reg      *metrics.Registry
		webhooks *prometheus.CounterVec
		events   *prometheus.CounterVec
		dropped  *prometheus.CounterVec
		spool    prometheus.Gauge
		tagReads *prometheus.CounterVec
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
	s.refused = &refusals{counts: map[refusalKey]int{}}
	var err error
	if s.spool, err = openSpool(filepath.Join(dataDir, "spool"), defaultSpoolMax); err != nil {
		return nil, err
	}
	if s.seen, err = openSeen(filepath.Join(dataDir, "seen.json"), s.now); err != nil {
		return nil, err
	}
	if s.log, err = openEventLog(filepath.Join(dataDir, "events.jsonl"), s.now); err != nil {
		return nil, err
	}
	s.api = http.NewServeMux()
	s.initMetrics()
	s.api.HandleFunc("GET /_kigumi/manifest", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, http.StatusOK, s.manifest()) })
	s.api.HandleFunc("GET /_kigumi/health", s.handleHealth)
	s.api.HandleFunc("PUT /_kigumi/config", s.handleConfig)
	s.api.HandleFunc("POST /_kigumi/cap/registry.v1/registries/{registry}/hooks", s.handleHook)
	s.api.HandleFunc("POST /_kigumi/cap/registry.v1/registries/{registry}/events", s.handleForward)
	s.api.HandleFunc("GET /_kigumi/cap/registry.v1/events", s.handleEvents)
	s.api.HandleFunc("GET /_kigumi/cap/registry.v1/repositories/{namespace}/{name}/tags", s.handleTags)
	s.api.HandleFunc("GET /_kigumi/cap/"+entityUICapability+"/extensions", s.handleExtensions)
	s.api.HandleFunc("GET /_kigumi/cap/"+entityUICapability+"/presence", s.handlePresence)
	s.api.HandleFunc("/_kigumi/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "no such endpoint")
	})
	s.api.HandleFunc("/", s.serveUI)
	s.health.ReadyWhen(health.Configured, "Spool")
	s.health.Set("Spool", true, "Taking", "")
	return s, nil
}

func (s *server) initMetrics() {
	r := metrics.New(defaultPluginName)
	s.m.reg = r
	s.m.webhooks = r.Counter("webhooks_total", "Webhooks taken or refused, by registry, source (direct or forwarded) and result: accepted, duplicate, ignored, unavailable or a reason refused, such as bad_secret.", "registry", "source", "result")
	s.m.events = r.Counter("events_total", "Push events published, by registry.", "registry")
	s.m.dropped = r.Counter("pushes_dropped_total", "Pushes heard of that made no event, by registry and reason: no_repository, archived, duplicate, unreadable or too_old.", "registry", "reason")
	s.m.tagReads = r.Counter("tag_reads_total", "Reads of a repository's tags from its registry, by registry and result: ok, cached, not_found, refused, failed or unreachable.", "registry", "result")
	s.m.spool = r.Gauge("spool_depth", "Webhooks taken and not yet made into events.").WithLabelValues()
	s.api.Handle("GET /_kigumi/metrics", r.Handler())
}

// ServeHTTP checks the bearer token on every request before routing: core
// sends its own, also for webhooks, which reach the plugin only through
// core.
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
	s.spool.mu.Lock()
	s.spool.max = c.SpoolMax
	s.spool.mu.Unlock()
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

// registryFor answers the configured registry the path names, or answers
// the request and nil.
func (s *server) registryFor(w http.ResponseWriter, r *http.Request) (*config, *registry) {
	c := s.config()
	if c == nil {
		writeError(w, http.StatusServiceUnavailable, "not_configured", "registry is starting; try again")
		return nil, nil
	}
	reg := c.Registries[r.PathValue("registry")]
	if reg == nil {
		writeError(w, http.StatusNotFound, "no_registry", "no registry "+r.PathValue("registry"))
		return nil, nil
	}
	return c, reg
}

// readBody reads at most max bytes of the body, or answers 413.
func readBody(w http.ResponseWriter, r *http.Request, max int64) ([]byte, bool) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, max))
	var tooBig *http.MaxBytesError
	switch {
	case errors.As(err, &tooBig):
		writeError(w, http.StatusRequestEntityTooLarge, "too_large", "the webhook is over maxBodyBytes")
		return nil, false
	case err != nil:
		writeError(w, http.StatusBadRequest, "bad_request", "the body cannot be read")
		return nil, false
	}
	return body, true
}

// handleHook takes a webhook straight from the registry, with its secret.
func (s *server) handleHook(w http.ResponseWriter, r *http.Request) {
	c, reg := s.registryFor(w, r)
	if reg == nil {
		return
	}
	body, ok := readBody(w, r, c.MaxBodyBytes)
	if !ok {
		return
	}
	addr := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-For"), ",")[0])
	if err := reg.verify(r.Header, r.URL.Query(), body, addr, c.SecretsDir); err != nil {
		s.m.webhooks.WithLabelValues(reg.ID, "direct", err.Error()).Inc()
		s.refused.add(reg.ID, addr, err.Error())
		code, status := "bad_secret", http.StatusUnauthorized
		if errors.Is(err, errBadAddr) {
			code, status = "bad_address", http.StatusForbidden
		}
		writeError(w, status, code, "the webhook's secret or signature is not the registry's, or it came from an address the registry does not allow")
		return
	}
	s.take(w, r, reg, "direct", body)
}

// handleForward takes a registry's event a forwarder passes on, for a
// caller holding registry.event.create.
func (s *server) handleForward(w http.ResponseWriter, r *http.Request) {
	identity := r.Header.Get("X-Kigumi-Identity")
	if identity == "" {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "X-Kigumi-Identity is required")
		return
	}
	c, reg := s.registryFor(w, r)
	if reg == nil {
		return
	}
	allowed, err := s.authz.Allowed(r.Context(), identity, authz.Check{Permission: permissions.RegistryEventCreate})
	switch {
	case err != nil:
		writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "permissions cannot be checked; try again")
		return
	case !allowed:
		s.recordForward(r, reg, audit.Denied, "forbidden", nil)
		writeError(w, http.StatusForbidden, "forbidden", "you need registry.event.create to pass on registry events")
		return
	}
	body, ok := readBody(w, r, c.MaxBodyBytes)
	if !ok {
		return
	}
	s.take(w, r, reg, "forwarded", body)
}

func (s *server) recordForward(r *http.Request, reg *registry, outcome, reason string, data map[string]any) {
	if data == nil {
		data = map[string]any{}
	}
	data["registry"] = reg.ID
	if reason != "" {
		data["reason"] = reason
	}
	s.audit.Report(r.Context(), r, audit.Event{Type: auditForward, Outcome: outcome, Reason: reason, Data: data})
}

// take keeps a delivery and answers 202, or answers what is wrong. It
// reads the body first, so a delivery of nothing a trigger uses, or one
// that is not the registry's, is never kept.
func (s *server) take(w http.ResponseWriter, r *http.Request, reg *registry, source string, body []byte) {
	id := deliveryID(r.Header, body)
	_, err := parse(reg, r.Header, body)
	switch {
	case errors.Is(err, errIgnored):
		s.m.webhooks.WithLabelValues(reg.ID, source, "ignored").Inc()
		if source == "forwarded" {
			s.recordForward(r, reg, audit.Success, "", nil)
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"received": id, "ignored": "no tagged image was pushed"})
		return
	case err != nil:
		s.m.webhooks.WithLabelValues(reg.ID, source, "bad_request").Inc()
		if source == "forwarded" {
			s.recordForward(r, reg, audit.Failure, "bad_request", nil)
		}
		writeError(w, http.StatusBadRequest, "bad_request", "the body is not the registry's webhook: "+err.Error())
		return
	}
	key := "delivery:" + reg.ID + ":" + id
	if s.seen.has(key) {
		s.m.webhooks.WithLabelValues(reg.ID, source, "duplicate").Inc()
		if source == "forwarded" {
			s.recordForward(r, reg, audit.Success, "", map[string]any{"duplicate": true})
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"received": id, "duplicate": true})
		return
	}
	d := &delivery{ID: safeID(id), Registry: reg.ID, Source: source, Received: s.now().UTC(), Header: map[string][]string{}, Body: body}
	for _, k := range keptHeaders {
		if v := r.Header.Values(k); len(v) > 0 {
			d.Header[k] = v
		}
	}
	if err := s.spool.put(d); err != nil {
		if !errors.Is(err, errSpoolFull) {
			slog.ErrorContext(r.Context(), "cannot keep a webhook", "registry", reg.ID, "err", err)
		}
		s.health.Set("Spool", false, "Full", "webhooks wait to be made into events; the plugin is behind or the catalog cannot be reached")
		s.m.webhooks.WithLabelValues(reg.ID, source, "unavailable").Inc()
		w.Header().Set("Retry-After", "60")
		writeError(w, http.StatusServiceUnavailable, "unavailable", "registry cannot take more webhooks now; try again")
		return
	}
	s.seen.add(key)
	s.m.webhooks.WithLabelValues(reg.ID, source, "accepted").Inc()
	s.m.spool.Set(float64(s.spool.depth()))
	if source == "forwarded" {
		s.recordForward(r, reg, audit.Success, "", map[string]any{"event": d.ID})
	}
	select {
	case s.wake <- struct{}{}:
	default:
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"received": id})
}

// safeID makes a delivery id fit a file name.
func safeID(id string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, id)
}

// ---- events ----

func (s *server) handleEvents(w http.ResponseWriter, r *http.Request) {
	identity := r.Header.Get("X-Kigumi-Identity")
	if identity == "" {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "X-Kigumi-Identity is required")
		return
	}
	limit := 100
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 500 {
			writeError(w, http.StatusBadRequest, "bad_request", "limit is 1 to 500")
			return
		}
		limit = n
	}
	allowed, err := s.authz.Allowed(r.Context(), identity, authz.Check{Permission: permissions.RegistryEventRead})
	switch {
	case err != nil:
		writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "permissions cannot be checked; try again")
		return
	case !allowed:
		writeError(w, http.StatusForbidden, "forbidden", "you need registry.event.read to read image pushes")
		return
	}
	evs, next, err := s.log.list(r.URL.Query().Get("cursor"), limit)
	switch {
	case errors.Is(err, errGone):
		writeError(w, http.StatusGone, "gone", "the cursor is older than the day of events kept")
		return
	case err != nil:
		writeError(w, http.StatusBadRequest, "bad_cursor", "cursor is not one listEvents gave")
		return
	}
	if evs == nil {
		evs = []event{} // none yet is an empty list, not null
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": evs, "nextCursor": next})
}

// MarshalJSON writes an event as registry.v1's Event.
func (e event) MarshalJSON() ([]byte, error) {
	type plain struct {
		ID      string    `json:"id"`
		Type    string    `json:"type"`
		Time    time.Time `json:"time"`
		Subject string    `json:"subject,omitempty"`
		Data    push      `json:"data"`
	}
	return json.Marshal(plain{e.ID, e.Type, e.Time, e.Subject, e.Data})
}

// ---- processing ----

// run starts the plugin's work: sending events and audit, making
// deliveries into events and recording refused webhooks each minute.
func (s *server) run(ctx context.Context) {
	go s.events.Run(ctx)
	go s.audit.Run(ctx)
	go s.work(ctx)
	go s.refused.run(ctx, s)
}

// work makes deliveries into events, oldest first, one at a time.
func (s *server) work(ctx context.Context) {
	backoff := time.Second
	for {
		s.m.spool.Set(float64(s.spool.depth()))
		d, err := s.spool.next()
		if err != nil {
			slog.Error("spool", "err", err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
			continue
		}
		if d == nil {
			s.health.Set("Spool", true, "Taking", "")
			select {
			case <-ctx.Done():
				return
			case <-s.wake:
			case <-time.After(time.Minute):
			}
			continue
		}
		if err := s.process(ctx, d); err != nil {
			// The catalog or core cannot be reached: try again, the
			// delivery kept.
			slog.Warn("cannot make a webhook into events yet; trying again", "registry", d.Registry, "delivery", d.ID, "err", err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			backoff = min(backoff*2, time.Minute)
			continue
		}
		backoff = time.Second
		s.spool.done(d)
	}
}

// process makes one delivery into events, one for each push it tells of,
// or drops each with a reason. It answers an error only for what may
// pass, to try again; pushes published before stay published, as each is
// seen once.
func (s *server) process(ctx context.Context, d *delivery) error {
	c := s.config()
	if c == nil {
		return errors.New("not configured yet")
	}
	reg := c.Registries[d.Registry]
	drop := func(reason string, args ...any) {
		s.m.dropped.WithLabelValues(d.Registry, reason).Inc()
		slog.Info("push makes no event", append([]any{"registry", d.Registry, "delivery", d.ID, "reason", reason}, args...)...)
	}
	if reg == nil {
		drop("unreadable", "err", "the registry is no longer configured")
		return nil
	}
	if s.now().Sub(d.Received) > keepFor {
		drop("too_old")
		return nil
	}
	pushes, err := parse(reg, d.Header, d.Body)
	if errors.Is(err, errIgnored) {
		return nil
	}
	if err != nil {
		drop("unreadable", "err", err)
		return nil
	}
	for _, p := range pushes {
		if err := s.publish(ctx, d, &p, drop); err != nil {
			return err
		}
	}
	return nil
}

// publish places one push in the catalog and publishes it.
func (s *server) publish(ctx context.Context, d *delivery, p *pushed, drop func(string, ...any)) error {
	// The same push heard twice under different delivery ids, such as
	// straight and forwarded, is one push.
	stamp := p.Digest
	if stamp == "" {
		stamp = cmpOr(p.stamp, p.DeliveryID)
	}
	key := strings.Join([]string{"push", p.Registry, p.path, p.Tag, stamp}, ":")
	if s.seen.has(key) {
		drop("duplicate")
		return nil
	}
	lookup, err := s.catalog.LookupRepository(ctx, p.URL, nil, "")
	if err != nil {
		var ce *catalog.Error
		if errors.As(err, &ce) && ce.Status == http.StatusBadRequest {
			drop("unreadable", "err", "not a repository URL")
			return nil
		}
		return err
	}
	for _, raw := range lookup.Repositories {
		var e struct {
			Metadata struct {
				Namespace string `json:"namespace"`
				Name      string `json:"name"`
			} `json:"metadata"`
			Spec struct {
				Lifecycle string `json:"lifecycle"`
			} `json:"spec"`
		}
		if json.Unmarshal(raw, &e) == nil && e.Spec.Lifecycle != "archived" {
			p.Repositories = append(p.Repositories, "repository:"+e.Metadata.Namespace+"/"+e.Metadata.Name)
		}
	}
	switch {
	case len(p.Repositories) == 0 && !lookup.Complete && s.now().Sub(d.Received) < retryFor:
		return errors.New("the catalog has not read every source yet")
	case len(p.Repositories) == 0 && len(lookup.Repositories) > 0:
		drop("archived")
		return nil
	case len(p.Repositories) == 0:
		drop("no_repository", "url", p.URL)
		return nil
	}
	if _, err := s.seen.add(key); err != nil {
		return err
	}
	s.answers.drop(p.Repositories) // the tags tab reads them again
	e, err := s.log.append(event{ID: p.DeliveryID, Type: typePush, Time: s.now().UTC(), Subject: lookup.Identity, Data: p.push})
	if err != nil {
		slog.Error("cannot keep an event for listEvents", "err", err)
	}
	t := e.Time
	s.events.Publish(events.Event{Type: e.Type, Subject: e.Subject, Data: e.Data, ID: e.ID, Time: &t})
	s.m.events.WithLabelValues(p.Registry).Inc()
	return nil
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// refusals counts webhooks refused straight, by registry, address and
// reason, and records them each minute as one audit event each, so a
// flood of them is one event a minute.
type refusals struct {
	mu     sync.Mutex
	counts map[refusalKey]int
}

type refusalKey struct{ registry, address, reason string }

func (f *refusals) add(registry, address, reason string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.counts) < 10000 {
		f.counts[refusalKey{registry, address, reason}]++
	}
}

func (f *refusals) run(ctx context.Context, s *server) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		f.flush(ctx, s)
	}
}

// flush records the refusals counted since the last.
func (f *refusals) flush(ctx context.Context, s *server) {
	f.mu.Lock()
	counts := f.counts
	f.counts = map[refusalKey]int{}
	f.mu.Unlock()
	for k, n := range counts {
		s.audit.Report(ctx, nil, audit.Event{Type: auditRefuse, Outcome: audit.Denied, Reason: k.reason,
			Data: map[string]any{"registry": k.registry, "address": k.address, "count": n, "reason": k.reason}})
	}
}

// ---- manifest ----

func (s *server) manifest() map[string]any {
	str := func(d string) map[string]any {
		return map[string]any{"type": "string", "minLength": 1, "description": d}
	}
	return map[string]any{
		"apiVersion":  "kigumi/v1",
		"name":        s.name,
		"version":     pluginVersion,
		"title":       "Artifact registries",
		"description": "Takes artifact registries' webhooks, straight or from a forwarder such as Argo Events, and publishes the images pushed for Workflows' image triggers",
		"telemetry":   map[string]any{"metrics": map[string]any{"prefix": metrics.Prefix(defaultPluginName)}},
		"provides":    []string{"registry.v1", entityUICapability},
		"mount":       defaultPrefix,
		"public":      []string{"/assets/"}, // the tabs' module, which the catalog loads without a session
		"api":         map[string]any{"openapi": "/openapi.yml"},
		// What it may make the catalog do when it reads for a person.
		"delegation": map[string][]string{"catalog.v1": {permissions.CatalogEntityRead}},
		"requires":   []string{"catalog.v1", "permission.v1"},
		"events":     map[string]any{"provides": []string{typePush}},
		"configSchema": map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"properties": map[string]any{
				"repositoryTabs": map[string]any{
					"description":          "The Tags tab on a Repository's page; unset, oci Repositories",
					"type":                 "object",
					"additionalProperties": false,
					"required":             []string{"match"},
					"properties": map[string]any{
						"match": entitymatch.Schema("The entities that get the tab: Repositories, of a registry registry is configured for"),
					},
				},
				"entityTab": map[string]any{
					"description":          "The Images tab on the pages of entities with oci Repositories (spec.repositories), with each one's tags; unset, components, APIs, resources and systems",
					"type":                 "object",
					"additionalProperties": false,
					"required":             []string{"match"},
					"properties": map[string]any{
						"match": entitymatch.Schema("The entities that get the tab, such as components and the images they ship as"),
					},
				},
				"secretsDir": str("The directory of the secrets registries name (webhookSecret, read.token.file), one file each, such as a mounted Kubernetes Secret; read on every use, so a secret rotated in place takes at once"),
				"maxBodyBytes": map[string]any{"type": "integer", "minimum": 1 << 16, "maximum": maxMaxBodyBytes, "default": defaultMaxBodyBytes,
					"description": "The largest webhook taken, in bytes; a larger one is answered 413"},
				"spool": map[string]any{"type": "object", "additionalProperties": false, "description": "Webhooks taken and not yet made into events, kept on disk",
					"properties": map[string]any{"maxItems": map[string]any{"type": "integer", "minimum": 100, "maximum": 1000000, "default": defaultSpoolMax,
						"description": "How many it keeps; past it, registries are answered 503 with Retry-After"}}},
				"registries": map[string]any{"type": "array", "maxItems": 50, "description": "The registries, each by an id of its own, which its webhook URL names",
					"items": map[string]any{"type": "object", "additionalProperties": false, "required": []string{"id", "type"},
						"properties": map[string]any{
							"id":            map[string]any{"type": "string", "pattern": registryIDRE.String(), "description": "Its id, in its webhook URL: /api/_cap/registry.v1/registries/<id>/hooks"},
							"type":          map[string]any{"type": "string", "enum": registryTypes, "description": "What kind of registry it is"},
							"host":          str("Its host, as images name it, such as harbor.example.com: Repositories' oci:// URLs are matched on it. Left out for ghcr.io, docker.io and quay.io; an ECR registry's is <account>.dkr.ecr.<region>.amazonaws.com"),
							"webhookSecret": str("The file in secretsDir with the secret its webhooks carry; a second line holds the one before while it is rotated. Without it, the registry's pushes are taken only from a forwarder"),
							"title":         map[string]any{"type": "string", "maxLength": 100, "description": "What people call it, on the Tags tab; unset, its type's name, such as Harbor"},
							"read": credential.Schema("How its tags are read, for the Tags and Images tabs", readUse, map[string]string{
								credential.None:  "anonymously, as a public repository's can be",
								credential.Token: "a read-only token, not for ECR",
								credential.AWS:   "for ECR, whose tabs are hidden otherwise: ECR's authorization token is asked for with them; a role is assumed with session kigumi-registry-<id>",
							}),
							"caFile": str("A PEM file of the certificate authorities its API is trusted by, besides the system's, for a registry on a private CA"),
							"allowedAddresses": map[string]any{"type": "array", "maxItems": 100, "items": map[string]any{"type": "string"},
								"description": "Addresses or CIDR ranges its webhooks may come from; worth setting for Docker Hub and Quay, whose secret is in the URL"},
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
