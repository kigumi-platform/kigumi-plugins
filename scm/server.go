package main

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	speccatalog "kigumi.sadman.xyz/kigumi/spec/catalog"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/audit"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/buildinfo"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/credential"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/eventlog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/permissions"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/route"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/spool"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

// defaultPluginName is the plugin's name unless core configures another.
const defaultPluginName = "scm"

const (
	defaultMaxBodyBytes = 10 << 20
	maxMaxBodyBytes     = 25 << 20
	defaultSpoolMax     = 10000
	// maxEventBytes is the most an event takes; one with files past it
	// goes without them, so any reader can read a page of events.
	maxEventBytes       = 1 << 20
	defaultMaxKeptBytes = 256 << 20
	// keepFor is how long the plugin keeps the events it made, for telling
	// a webhook sent again and for subscribers that missed some.
	keepFor        = 24 * time.Hour
	maxConfigBytes = 1 << 20
	// confirmTimeout bounds asking the host about a forwarded change,
	// before the forwarder is answered.
	confirmTimeout = 10 * time.Second
	// enrichFor bounds asking the host for a change's files: past it the
	// event goes out without them, filesComplete false.
	enrichFor = 2 * time.Minute
	// retryFor is how long a delivery the catalog cannot place yet, such
	// as while it has not read every source, is tried again.
	retryFor = time.Hour
	// markersEvery is how often the skip markers Workflows name are read.
	markersEvery = time.Minute
)

// Event types, scm.v1's.
const (
	typePush        = "scm.push.v1"
	typePullRequest = "scm.pullrequest.v1"
	typeTag         = "scm.tag.v1"
)

var eventTypes = map[string]string{kindPush: typePush, kindPullRequest: typePullRequest, kindTag: typeTag}

// Audit types, scm.v1's.
const (
	auditForward = "scm.event.create"
	auditRefuse  = "scm.webhook.refuse"
)

// keptHeaders are the headers kept with a delivery, never the signature
// or a token.
var keptHeaders = []string{"X-Github-Event", "X-Github-Delivery", "X-Gitlab-Event", "X-Gitlab-Event-Uuid", "X-Gitea-Event", "X-Gitea-Delivery",
	"X-Event-Key", "X-Request-Uuid", "X-Request-Id", "Content-Type"}

// config is the operator's: the git hosts and where their secrets are.
type config struct {
	SecretsDir   string
	Hosts        map[string]*host
	MaxBodyBytes int64
	SpoolMax     int
	MaxKeptBytes int64
	// tab is the entities with the Pull requests and Branches tabs; tabs
	// the extensions answer for a catalog without and with not.
	tab, entity *entitymatch.Match
	tabs        [2]extensionsAnswer
}

// tabConfig is a tab's config: the entities that get it.
type tabConfig struct {
	Match *entitymatch.Match `json:"match"`
}

func parseConfig(raw []byte) (*config, error) {
	var in struct {
		SecretsDir   string       `json:"secretsDir"`
		Hosts        []hostConfig `json:"hosts"`
		MaxBodyBytes int64        `json:"maxBodyBytes"`
		MaxKeptBytes int64        `json:"maxKeptBytes"`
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
	c := &config{SecretsDir: in.SecretsDir, Hosts: map[string]*host{}, MaxBodyBytes: in.MaxBodyBytes, SpoolMax: in.Spool.MaxItems, MaxKeptBytes: in.MaxKeptBytes, tab: defaultTab(), entity: defaultEntityTab()}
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
	if c.MaxKeptBytes == 0 {
		c.MaxKeptBytes = defaultMaxKeptBytes
	}
	if c.MaxKeptBytes < 16<<20 || c.MaxKeptBytes > 16<<30 {
		return nil, errors.New("maxKeptBytes is 16777216 to 17179869184")
	}
	if c.SpoolMax == 0 {
		c.SpoolMax = defaultSpoolMax
	}
	if c.SpoolMax < 100 || c.SpoolMax > 1_000_000 {
		return nil, errors.New("spool.maxItems is 100 to 1000000")
	}
	for _, hc := range in.Hosts {
		h, err := newHost(hc)
		if err != nil {
			return nil, err
		}
		if _, dup := c.Hosts[h.ID]; dup {
			return nil, fmt.Errorf("hosts: %s twice", h.ID)
		}
		if (h.WebhookSecret != "" || h.Read.Set() || h.Status.Set()) && c.SecretsDir == "" {
			return nil, fmt.Errorf("hosts.%s names secrets, so secretsDir is required", h.ID)
		}
		c.Hosts[h.ID] = h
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

	db      *store.DB
	spool   *spool.Spool
	log     *eventlog.Log
	markers atomic.Pointer[[]string]
	refused *refusals
	answers answers

	m struct {
		reg      *metrics.Registry
		webhooks *prometheus.CounterVec
		events   *prometheus.CounterVec
		dropped  *prometheus.CounterVec
		skipped  *prometheus.CounterVec
		enrich   *prometheus.HistogramVec
	}

	bg sync.WaitGroup // what run started; it ends with run's ctx

	mu  sync.Mutex
	cfg *config // nil until configured
}

// migrations are the schema of what the plugin keeps.
var migrations = store.Join(spool.Migrations, eventlog.Migrations)

func newServer(token, core string, db *store.DB) *server {
	s := &server{name: defaultPluginName, token: sha256.Sum256([]byte(token)), now: time.Now, db: db}
	hc := &http.Client{Timeout: 10 * time.Second, Transport: logs.Transport(nil)}
	s.catalog = &catalog.Client{Core: core, Token: token, HTTP: hc}
	s.authz = &authz.Client{Core: core, Token: token, Required: true}
	s.events = events.NewPublisher(core, token)
	s.audit = audit.New(core, token)
	s.refused = &refusals{counts: map[refusalKey]int{}}
	s.spool = spool.New(db, defaultSpoolMax)
	s.log = eventlog.New(db, keepFor, func() time.Time { return s.now() })
	defaults := speccatalog.DefaultSkipMarkers
	s.markers.Store(&defaults)
	s.api = http.NewServeMux()
	s.initMetrics()
	s.api.HandleFunc("GET /_kigumi/manifest", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, http.StatusOK, s.manifest()) })
	s.api.HandleFunc("GET /_kigumi/health", s.handleHealth)
	s.api.HandleFunc("PUT /_kigumi/config", health.TakeConfig(s.handleConfig))
	s.api.HandleFunc("POST /_kigumi/cap/scm.v1/hosts/{host}/hooks", s.handleHook)
	s.api.HandleFunc("POST /_kigumi/cap/scm.v1/hosts/{host}/events", s.handleForward)
	s.api.HandleFunc("GET /_kigumi/cap/scm.v1/events", s.handleEvents)
	s.api.HandleFunc("GET /_kigumi/cap/scm.v1/repositories/{namespace}/{name}/pullrequests", s.handlePullRequests)
	s.api.HandleFunc("GET /_kigumi/cap/scm.v1/repositories/{namespace}/{name}/branches", s.handleBranches)
	s.api.HandleFunc("POST /_kigumi/cap/scm.v1/repositories/{namespace}/{name}/statuses", s.handleStatus)
	s.api.HandleFunc("GET /_kigumi/cap/"+entityUICapability+"/extensions", s.handleExtensions)
	s.api.HandleFunc("GET /_kigumi/cap/"+entityUICapability+"/presence", s.handlePresence)
	s.api.HandleFunc("/_kigumi/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "no such endpoint")
	})
	s.api.HandleFunc("/", s.serveUI)
	s.health.ReadyWhen(health.Configured, "Spool")
	s.health.Set("Spool", true, "Taking", "")
	s.health.Set("Publishing", true, "UpToDate", "")
	return s
}

func (s *server) initMetrics() {
	r := metrics.New(defaultPluginName)
	s.m.reg = r
	s.m.webhooks = r.Counter("webhooks_total", "Webhooks taken or refused, by host, source (direct or forwarded) and result: accepted, duplicate, ignored or a reason refused, such as bad_signature.", "host", "source", "result")
	s.m.events = r.Counter("events_total", "Events core took, by host and type.", "host", "type")
	s.m.dropped = r.Counter("changes_dropped_total", "Changes heard of that made no event, by host and reason: no_repository, archived, unreadable or too_old.", "host", "reason")
	s.m.skipped = r.Counter("events_skipped_total", "Events core refused, which are kept for listEvents but not published, by type.", "type")
	r.GaugeFunc("spool_depth", "Webhooks taken and not yet made into events.", func() float64 { return float64(s.spool.Depth()) })
	r.GaugeFunc("publish_backlog", "Events made and not yet published to core.", func() float64 { return float64(s.log.Backlog()) })
	r.GaugeFunc("kept_bytes", "About how many bytes the events kept take, of maxKeptBytes.", func() float64 { return float64(s.log.Bytes()) })
	s.m.enrich = r.Histogram("enrich_duration_seconds", "How long asking a host for the files a change touched took, by host and result: ok or failed.",
		[]float64{.1, .25, .5, 1, 2.5, 5, 10, 30, 60, 120}, "host", "result")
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
	s.spool.SetMax(c.SpoolMax)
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
	s.db.SetCondition(&s.health)
	if s.spool.Full() {
		s.health.Set("Spool", false, "Full", "webhooks wait to be made into events; the plugin is behind or the catalog cannot be reached")
	} else {
		s.health.Set("Spool", true, "Taking", "")
	}
	s.health.Write(w)
}

// ---- intake ----

// hostFor answers the configured host the path names, or answers the
// request and nil.
func (s *server) hostFor(w http.ResponseWriter, r *http.Request) (*config, *host) {
	c := s.config()
	if c == nil {
		writeError(w, http.StatusServiceUnavailable, "not_configured", "scm is starting; try again")
		return nil, nil
	}
	h := c.Hosts[r.PathValue("host")]
	if h == nil {
		writeError(w, http.StatusNotFound, "no_host", "no git host "+r.PathValue("host"))
		return nil, nil
	}
	return c, h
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

// handleHook takes a webhook straight from the host: signed, or for
// Azure DevOps with its token from an allowed address.
func (s *server) handleHook(w http.ResponseWriter, r *http.Request) {
	c, h := s.hostFor(w, r)
	if h == nil {
		return
	}
	body, ok := readBody(w, r, c.MaxBodyBytes)
	if !ok {
		return
	}
	addr := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-For"), ",")[0])
	if err := h.verify(r.Header, body, addr, c.SecretsDir, s.now()); err != nil {
		s.m.webhooks.WithLabelValues(h.ID, "direct", err.Error()).Inc()
		s.refused.add(h.ID, addr, err.Error())
		code, status := "bad_signature", http.StatusUnauthorized
		if errors.Is(err, errBadAddress) {
			code, status = "bad_address", http.StatusForbidden
		}
		writeError(w, status, code, "the webhook's signature or token is not the host's secret, or it came from an address the host does not allow")
		return
	}
	s.take(w, r, h, "direct", body, false)
}

// handleForward takes a webhook a forwarder passes on, for a caller
// holding scm.event.create, checked with the host first where it can be.
func (s *server) handleForward(w http.ResponseWriter, r *http.Request) {
	identity := r.Header.Get("X-Kigumi-Identity")
	if identity == "" {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "X-Kigumi-Identity is required")
		return
	}
	c, h := s.hostFor(w, r)
	if h == nil {
		return
	}
	allowed, err := s.authz.Allowed(r.Context(), identity, authz.Check{Permission: permissions.ScmEventCreate})
	switch {
	case err != nil:
		writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "permissions cannot be checked; try again")
		return
	case !allowed:
		s.recordForward(r, h, audit.Denied, "forbidden", nil)
		writeError(w, http.StatusForbidden, "forbidden", "you need scm.event.create to pass on webhooks")
		return
	}
	body, ok := readBody(w, r, c.MaxBodyBytes)
	if !ok {
		return
	}
	confirmed := false
	if h.verifyForwarded() && kindOf(h.hostEvent(r.Header, body)) != "" {
		p, err := parse(h, r.Header, body)
		if err == nil {
			ctx, cancel := context.WithTimeout(r.Context(), confirmTimeout)
			err = h.confirm(ctx, c.SecretsDir, p)
			cancel()
		}
		switch {
		case errors.Is(err, errIgnored):
		case errors.Is(err, errNotConfirmed):
			s.m.webhooks.WithLabelValues(h.ID, "forwarded", "not_confirmed").Inc()
			s.recordForward(r, h, audit.Failure, "not_confirmed", nil)
			writeError(w, http.StatusUnprocessableEntity, "not_confirmed", "the git host does not confirm this change")
			return
		case err != nil && strings.HasPrefix(err.Error(), "payload"):
			s.recordForward(r, h, audit.Failure, "bad_request", nil)
			writeError(w, http.StatusBadRequest, "bad_request", "the body is not the host's webhook: "+err.Error())
			return
		case err != nil:
			slog.WarnContext(r.Context(), "cannot check a forwarded change with the host", "host", h.ID, "err", err)
			w.Header().Set("Retry-After", "30")
			writeError(w, http.StatusServiceUnavailable, "host_unavailable", "the git host cannot be reached to check the change; try again")
			return
		default:
			confirmed = true
		}
	}
	s.take(w, r, h, "forwarded", body, confirmed)
}

func (s *server) recordForward(r *http.Request, h *host, outcome, reason string, data map[string]any) {
	if data == nil {
		data = map[string]any{}
	}
	data["host"] = h.ID
	if reason != "" {
		data["reason"] = reason
	}
	s.audit.Report(r.Context(), r, audit.Event{Type: auditForward, Outcome: outcome, Reason: reason, Data: data})
}

// take keeps a delivery and answers 202, or answers what is wrong.
func (s *server) take(w http.ResponseWriter, r *http.Request, h *host, source string, body []byte, confirmed bool) {
	event := h.hostEvent(r.Header, body)
	if kindOf(event) == "" {
		s.m.webhooks.WithLabelValues(h.ID, source, "ignored").Inc()
		if source == "forwarded" {
			s.recordForward(r, h, audit.Success, "", map[string]any{})
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"received": h.deliveryID(r.Header, body), "ignored": "no trigger uses " + strconv.Quote(event) + " events"})
		return
	}
	id := h.deliveryID(r.Header, body)
	if id != "" {
		dup, err := s.heard(r.Context(), h.ID, spool.SafeID(id))
		if err != nil {
			s.cannotTake(w, r, h, source, err)
			return
		}
		if dup {
			s.m.webhooks.WithLabelValues(h.ID, source, "duplicate").Inc()
			if source == "forwarded" {
				s.recordForward(r, h, audit.Success, "", map[string]any{"duplicate": true})
			}
			writeJSON(w, http.StatusAccepted, map[string]any{"received": id, "duplicate": true})
			return
		}
	} else {
		id = newID()
	}
	d := &spool.Item{ID: spool.SafeID(id), Lane: h.ID, Source: source, Received: s.now().UTC(), Header: map[string][]string{}, Body: body, Confirmed: confirmed}
	for _, k := range keptHeaders {
		if v := r.Header.Values(k); len(v) > 0 {
			d.Header[k] = v
		}
	}
	if err := s.spool.Put(r.Context(), d); err != nil {
		s.cannotTake(w, r, h, source, err)
		return
	}
	s.m.webhooks.WithLabelValues(h.ID, source, "accepted").Inc()
	if source == "forwarded" {
		s.recordForward(r, h, audit.Success, "", map[string]any{"event": d.ID})
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"received": id})
}

// heard reports whether the delivery id waits or made an event before.
func (s *server) heard(ctx context.Context, from, id string) (bool, error) {
	if waits, err := s.spool.Has(ctx, from, id); waits || err != nil {
		return waits, err
	}
	return s.log.HasOrigin(ctx, originOf(from, id))
}

// cannotTake answers a webhook that cannot be kept now, for its sender to
// try again.
func (s *server) cannotTake(w http.ResponseWriter, r *http.Request, h *host, source string, err error) {
	if !errors.Is(err, spool.ErrFull) {
		slog.ErrorContext(r.Context(), "cannot keep a webhook", "host", h.ID, "err", err)
	}
	s.m.webhooks.WithLabelValues(h.ID, source, "unavailable").Inc()
	w.Header().Set("Retry-After", "60")
	writeError(w, http.StatusServiceUnavailable, "unavailable", "scm cannot take more webhooks now; try again")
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
	allowed, err := s.authz.Allowed(r.Context(), identity, authz.Check{Permission: permissions.ScmEventRead})
	switch {
	case err != nil:
		writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "permissions cannot be checked; try again")
		return
	case !allowed:
		writeError(w, http.StatusForbidden, "forbidden", "you need scm.event.read to read repository changes")
		return
	}
	evs, next, err := s.log.List(r.Context(), r.URL.Query().Get("cursor"), limit, nil)
	switch {
	case errors.Is(err, eventlog.ErrGone):
		writeError(w, http.StatusGone, "gone", "the cursor is older than the day of events kept")
		return
	case errors.Is(err, eventlog.ErrBadCursor):
		writeError(w, http.StatusBadRequest, "bad_cursor", "cursor is not one listEvents gave")
		return
	case err != nil:
		slog.ErrorContext(r.Context(), "cannot read the events kept", "err", err)
		w.Header().Set("Retry-After", "10")
		writeError(w, http.StatusServiceUnavailable, "unavailable", "the events kept can't be read right now; try again")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": evs, "nextCursor": next})
}

// ---- processing ----

// run starts the plugin's work: sending events and audit, making
// deliveries into events, reading Workflows' skip markers and recording
// refused webhooks each minute.
func (s *server) run(ctx context.Context) {
	s.bg.Go(func() { s.audit.Run(ctx) })
	s.bg.Go(func() { s.work(ctx) })
	s.bg.Go(func() { s.readMarkers(ctx) })
	s.bg.Go(func() { s.refused.run(ctx, s) })
}

// work makes deliveries into events, each host's oldest first, and
// publishes those.
func (s *server) work(ctx context.Context) {
	s.bg.Go(func() {
		s.spool.Work(ctx, s.repositoryOf, s.process)
	})
	s.log.Publish(ctx, s.events, eventlog.PublishOptions{
		State: func(waits error) {
			if waits != nil {
				s.health.Set("Publishing", false, "CoreUnavailable", "events wait to be published: "+waits.Error())
				return
			}
			s.health.Set("Publishing", true, "UpToDate", "")
		},
		Published: func(e eventlog.Event) { s.m.events.WithLabelValues(e.By, e.Type).Inc() },
		Skipped:   func(e eventlog.Event) { s.m.skipped.WithLabelValues(e.Type).Inc() },
		Shorten:   withoutFiles,
	})
}

// repositoryOf is the repository d is of: its changes are made into events
// in order.
func (s *server) repositoryOf(d *spool.Item) string {
	c := s.config()
	if c == nil || c.Hosts[d.Lane] == nil {
		return ""
	}
	h := c.Hosts[d.Lane]
	parsed, err := parse(h, d.Header, d.Body)
	if err != nil {
		return ""
	}
	return parsed.change.URL
}

// process makes one delivery into an event, or drops it with a reason.
// It answers an error only for what may pass, to try again.
func (s *server) process(ctx context.Context, d *spool.Item) error {
	c := s.config()
	if c == nil {
		return errors.New("not configured yet")
	}
	h := c.Hosts[d.Lane]
	drop := func(reason string, args ...any) error {
		s.m.dropped.WithLabelValues(d.Lane, reason).Inc()
		slog.Info("change makes no event", append([]any{"host", d.Lane, "delivery", d.ID, "reason", reason}, args...)...)
		return nil
	}
	if h == nil {
		return drop("unreadable", "err", "the host is no longer configured")
	}
	if s.now().Sub(d.Received) > keepFor {
		return drop("too_old")
	}
	p, err := parse(h, d.Header, d.Body)
	if errors.Is(err, errIgnored) {
		return nil
	}
	if err != nil {
		return drop("unreadable", "err", err)
	}
	ch := &p.change
	ch.DeliveryID = d.ID
	// The same change heard twice under different delivery ids, such as
	// straight and forwarded, is one change.
	changeKey := strings.Join([]string{"change", h.ID, p.kind, p.repoPath, ch.Ref, ch.Before, ch.After, prActionOf(ch)}, ":")
	switch dup, err := s.log.HasKey(ctx, changeKey); {
	case err != nil:
		return err
	case dup:
		return drop("duplicate")
	}
	lookup, err := s.catalog.LookupRepository(ctx, ch.URL, nil, "")
	if err != nil {
		var ce *catalog.Error
		if errors.As(err, &ce) && ce.Status == http.StatusBadRequest {
			return drop("unreadable", "err", "not a repository URL")
		}
		return err
	}
	for _, raw := range lookup.Repositories {
		var e struct {
			Kind     string `json:"kind"`
			Metadata struct {
				Namespace string `json:"namespace"`
				Name      string `json:"name"`
			} `json:"metadata"`
			Spec struct {
				Lifecycle string `json:"lifecycle"`
			} `json:"spec"`
		}
		if json.Unmarshal(raw, &e) == nil && e.Spec.Lifecycle != "archived" {
			ch.Repositories = append(ch.Repositories, "repository:"+e.Metadata.Namespace+"/"+e.Metadata.Name)
		}
	}
	switch {
	case len(ch.Repositories) == 0 && !lookup.Complete && s.now().Sub(d.Received) < retryFor:
		return &spool.Later{Err: errors.New("the catalog has not read every source yet")}
	case len(ch.Repositories) == 0 && len(lookup.Repositories) > 0:
		return drop("archived")
	case len(ch.Repositories) == 0:
		return drop("no_repository", "url", ch.URL)
	}
	if !ch.FilesComplete {
		ectx, cancel := context.WithTimeout(ctx, enrichFor)
		start := s.now()
		err := h.enrich(ectx, c.SecretsDir, p)
		cancel()
		if ctx.Err() != nil {
			return ctx.Err() // stopping, not the host's failure: asked again
		}
		result := "ok"
		if err != nil {
			result = "failed"
			ch.Files, ch.FilesComplete = nil, false
			if !errors.Is(err, errNoCredential) {
				slog.Warn("cannot list the files a change touched; its triggers do as onUnknownPaths says", "host", h.ID, "delivery", d.ID, "err", err)
			}
		}
		s.m.enrich.WithLabelValues(h.ID, result).Observe(s.now().Sub(start).Seconds())
	}
	if m := skipMarkers(p.message, *s.markers.Load()); len(m) > 0 {
		ch.Skip = &skip{Markers: m}
	}
	p.message = ""
	data, err := json.Marshal(ch)
	if err != nil {
		return drop("unreadable", "err", err)
	}
	if len(data) > maxEventBytes {
		data = withoutFiles(eventlog.Event{Data: data})
	}
	// Kept, it is published, also after a restart; not kept, the delivery
	// is tried again.
	taken, err := s.log.Append(ctx, []eventlog.Event{{ID: d.ID, Type: eventTypes[p.kind], Time: s.now().UTC(), Subject: lookup.Identity, Data: data,
		Key: changeKey, Origin: originOf(h.ID, d.ID), By: h.ID}}, eventlog.Limits{Bytes: c.MaxKeptBytes, DropOldest: true})
	if err != nil {
		return err
	}
	if !taken[0] {
		return drop("duplicate")
	}
	// Pages read the Repository's pull requests and branches again.
	s.answers.drop(ch.Repositories)
	return nil
}

// originOf names a delivery in the event log.
func originOf(host, id string) string { return host + ":" + id }

// withoutFiles is an event's change without its files, for one that lists
// more than core takes: subscribers read them all with listEvents.
func withoutFiles(e eventlog.Event) json.RawMessage {
	var c change
	if json.Unmarshal(e.Data, &c) != nil {
		return e.Data
	}
	if n := len(c.Files); n > 0 && c.FilesTotal == nil {
		c.FilesTotal = &n
	}
	c.Files, c.FilesComplete = nil, false
	b, err := json.Marshal(c)
	if err != nil {
		return e.Data
	}
	return b
}

func prActionOf(c *change) string {
	if c.PullRequest == nil {
		return ""
	}
	return strconv.Itoa(c.PullRequest.Number) + ":" + c.PullRequest.Action
}

// readMarkers reads, every markersEvery, the skip markers the catalog's
// Workflows' triggers name, with the default ones: the markers a change's
// commit message is searched for.
func (s *server) readMarkers(ctx context.Context) {
	for {
		set := append([]string(nil), speccatalog.DefaultSkipMarkers...)
		_, err := s.catalog.List(ctx, catalog.Query{Kind: "workflow"}, "", func(raw json.RawMessage) {
			var e struct {
				Spec map[string]any `json:"spec"`
			}
			if json.Unmarshal(raw, &e) != nil {
				return
			}
			ts, _ := speccatalog.ParseTriggers(e.Spec)
			for _, t := range ts {
				for _, m := range t.Repository.Markers() {
					if !contains(set, m) {
						set = append(set, m)
					}
				}
			}
		})
		if err == nil {
			s.markers.Store(&set)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(markersEvery):
		}
	}
}

// refusals counts webhooks refused straight, by host, address and
// reason, and records them each minute as one audit event each, so a
// flood of them is one event a minute.
type refusals struct {
	mu     sync.Mutex
	counts map[refusalKey]int
}

type refusalKey struct{ host, address, reason string }

func (f *refusals) add(host, address, reason string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.counts) < 10000 {
		f.counts[refusalKey{host, address, reason}]++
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
			Data: map[string]any{"host": k.host, "address": k.address, "count": n, "reason": k.reason}})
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
		"version":     buildinfo.Version(),
		"title":       "Git hosts",
		"description": "Takes git hosts' webhooks, straight or from a forwarder such as Argo Events, and publishes what changed in each repository for Workflows' repository triggers",
		"database":    true,
		"telemetry":   map[string]any{"metrics": map[string]any{"prefix": metrics.Prefix(defaultPluginName)}},
		"provides":    []string{"scm.v1", entityUICapability},
		"mount":       defaultPrefix,
		"public":      []string{"/assets/"}, // the tabs' module, which the catalog loads without a session
		"api":         map[string]any{"openapi": "/openapi.yml"},
		// What it may make the catalog do when it reads for a person.
		"delegation": map[string][]string{"catalog.v1": {permissions.CatalogEntityRead}},
		"requires":   []string{"catalog.v1", "permission.v1"},
		"whenDown":   map[string]string{"catalog.v1": "refuse", "permission.v1": "refuse"},
		"events":     map[string]any{"provides": []string{typePush, typePullRequest, typeTag}},
		"configSchema": map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"properties": map[string]any{
				"repositoryTabs": map[string]any{
					"description":          "The Pull requests and Branches tabs on a Repository's page; unset, git Repositories",
					"type":                 "object",
					"additionalProperties": false,
					"required":             []string{"match"},
					"properties": map[string]any{
						"match": entitymatch.Schema("The entities that get the tabs: Repositories, of a git host scm is configured for"),
					},
				},
				"entityTab": map[string]any{
					"description":          "The Pull requests tab on the pages of entities kept in repositories (spec.repositories), with those that change their folder; unset, components, APIs, resources and systems",
					"type":                 "object",
					"additionalProperties": false,
					"required":             []string{"match"},
					"properties": map[string]any{
						"match": entitymatch.Schema("The entities that get the tab, such as components in a monorepo"),
					},
				},
				"secretsDir": str("The directory of the secrets hosts name (webhookSecret, read.token.file, status.token.file), one file each, such as a mounted Kubernetes Secret; read on every use, so a secret rotated in place takes at once"),
				"maxBodyBytes": map[string]any{"type": "integer", "minimum": 1 << 16, "maximum": maxMaxBodyBytes, "default": defaultMaxBodyBytes,
					"description": "The largest webhook taken, in bytes; a larger one is answered 413"},
				"maxKeptBytes": map[string]any{"type": "integer", "minimum": 16 << 20, "maximum": 16 << 30, "default": defaultMaxKeptBytes,
					"description": "About how many bytes of events are kept for the last day; past it the oldest published ones are dropped early"},
				"spool": map[string]any{"type": "object", "additionalProperties": false, "description": "Webhooks taken and not yet made into events, kept on disk",
					"properties": map[string]any{"maxItems": map[string]any{"type": "integer", "minimum": 100, "maximum": 1000000, "default": defaultSpoolMax,
						"description": "How many it keeps; past it, hosts are answered 503 with Retry-After"}}},
				"hosts": map[string]any{"type": "array", "maxItems": 50, "description": "The git hosts, each by an id of its own, which its webhook URL names",
					"items": map[string]any{"type": "object", "additionalProperties": false, "required": []string{"id", "type"},
						"properties": map[string]any{
							"id":            map[string]any{"type": "string", "pattern": hostIDRE.String(), "description": "Its id, in its webhook URL: /api/_cap/scm.v1/hosts/<id>/hooks"},
							"type":          map[string]any{"type": "string", "enum": hostTypes, "description": "What kind of host it is"},
							"title":         map[string]any{"type": "string", "maxLength": 100, "description": "What people call it, as the tabs' links say: Open on GitHub; its type's name by default"},
							"baseUrl":       map[string]any{"type": "string", "pattern": "^https?://", "description": "Where it is; left out for github.com, gitlab.com, bitbucket.org and dev.azure.com, required for Gitea and Bitbucket Data Center"},
							"webhookSecret": str("The file in secretsDir with the secret its webhooks are signed with (its token for GitLab and Azure DevOps); a second line holds the one before while it is rotated. Without it, the host's webhooks are taken only from a forwarder"),
							"read": credential.Schema("The host API's read-only credential, for the files a change touched, to check forwarded changes, and for pull requests and branches: GitHub contents and pull requests read, GitLab read_api, Bitbucket repository read, Azure DevOps Code read", tokenUse, map[string]string{
								credential.None:  "public repositories are read anonymously",
								credential.Token: "a read-only token",
							}),
							"status": credential.Schema("A credential that can write commit statuses, for Workflows' reportStatus; apart from read, so that one stays read-only", tokenUse, map[string]string{
								credential.None:  "reportStatus is refused",
								credential.Token: "a token that can write commit statuses",
							}),
							"caFile": map[string]any{"type": "string", "description": "A PEM file of the certificate authorities to trust for its API as well as the system's, such as a private CA of a self-hosted GitHub Enterprise or GitLab"},
							"allowedAddresses": map[string]any{"type": "array", "maxItems": 100, "items": map[string]any{"type": "string"},
								"description": "Addresses or CIDR ranges its webhooks may come from; required for Azure DevOps, which cannot sign them"},
							"verifyForwarded": map[string]any{"type": "boolean", "default": true,
								"description": "Check changes a forwarder passes on with the host before taking them: the commit must be the branch's newest. Needs read"},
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

func newID() string {
	b := make([]byte, 12)
	rand.Read(b)
	return hex.EncodeToString(b)
}
