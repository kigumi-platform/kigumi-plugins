package main

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/notifychannel"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/permissions"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/route"
)

// defaultPluginName is the plugin's name unless core configures another
// (KIGUMI_PLUGIN_NAME), which lets one binary run as several plugins.
const defaultPluginName = "notify-webhook"

const (
	pluginVersion         = "0.1.0"
	maxBodyBytes          = 1 << 20
	maxAllowedURLs        = 100
	defaultTimeout        = 10 * time.Second
	defaultSendsPerMinute = 60
)

// deliveryIDRE is what the plugin takes as a delivery id: it is the
// webhook-id receivers deduplicate on, and goes into sent.json.
var deliveryIDRE = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// config is the platform's: where secrets are and which endpoints teams'
// webhooks may name. The webhooks themselves are catalog entities.
type config struct {
	SecretsDir  string
	AllowedURLs []allowedURL
	Timeout     time.Duration
	PerMinute   int
}

type server struct {
	configured atomic.Bool       // it took a config from core
	health     health.Conditions // its answer to GET /_kigumi/health
	name       string            // the configured plugin name
	token      [sha256.Size]byte // sha256 of the bearer token, compared in constant time
	catalog    *catalog.Client   // to read Webhook entities; Core is set from KIGUMI_CORE
	api        *http.ServeMux
	sent       *sentLog
	now        func() time.Time
	client     *http.Client // to the endpoints
	hooks      *catalog.Cache[[]*webhook]
	status     *catalog.StatusReporter // each Webhook's Delivering condition; nil without core

	mu      sync.Mutex
	cfg     *config            // nil until configured
	budgets map[string]*budget // each destination's send budget
}

// budget is a destination's sends: PerMinute a minute, in bursts of as many.
type budget struct {
	tokens float64
	filled time.Time
}

func newServer(token, dataDir string) (*server, error) {
	sent, err := openSent(dataDir)
	if err != nil {
		return nil, err
	}
	s := &server{name: defaultPluginName, token: sha256.Sum256([]byte(token)), sent: sent, now: time.Now, budgets: map[string]*budget{},
		catalog: &catalog.Client{Token: token, HTTP: &http.Client{Timeout: 10 * time.Second, Transport: logs.Transport(nil)}}}
	s.client = newClient(s.config)
	s.hooks = newWebhookCache(s)
	s.api = http.NewServeMux()
	s.api.HandleFunc("GET /_kigumi/manifest", s.handleManifest)
	s.api.HandleFunc("GET /_kigumi/health", s.handleHealth)
	s.api.Handle("GET /_kigumi/metrics", metrics.Handler())
	s.api.HandleFunc("PUT /_kigumi/config", s.handleConfig)
	s.api.HandleFunc("GET /_kigumi/cap/notify-channel.v1/channel", s.handleChannel)
	s.api.HandleFunc("POST /_kigumi/cap/notify-channel.v1/deliveries", s.handleDeliver)
	s.api.HandleFunc("POST /_kigumi/cap/notify-channel.v1/preview", s.handlePreview)
	s.api.HandleFunc("GET /_kigumi/cap/entity-validator.v1/kinds", s.handleValidatedKinds)
	s.api.HandleFunc("POST /_kigumi/cap/entity-validator.v1/validate", s.handleValidate)
	s.api.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "no such endpoint")
	})
	return s, nil
}

// ServeHTTP checks the bearer token on every request before routing.
func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !s.tokenOK(r) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeError(w, http.StatusUnauthorized, "unauthorized", "missing or invalid plugin token")
		return
	}
	route.Named(s.api).ServeHTTP(w, r)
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

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, code int, errCode, msg string) {
	writeJSON(w, code, map[string]any{"error": map[string]string{"code": errCode, "message": msg}})
}

// ---- config ----

func parseConfig(raw []byte) (*config, error) {
	var in struct {
		SecretsDir     string   `json:"secretsDir"`
		AllowedURLs    []string `json:"allowedUrls"`
		Timeout        string   `json:"timeout"`
		SendsPerMinute int      `json:"sendsPerMinute"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}
	if dec.More() {
		return nil, errors.New("invalid config: trailing data")
	}
	c := &config{SecretsDir: in.SecretsDir, Timeout: defaultTimeout, PerMinute: cmpOr(in.SendsPerMinute, defaultSendsPerMinute)}
	if len(in.AllowedURLs) > maxAllowedURLs {
		return nil, fmt.Errorf("invalid config: allowedUrls: at most %d", maxAllowedURLs)
	}
	for i, u := range in.AllowedURLs {
		a, err := parseAllowed(u)
		if err != nil {
			return nil, fmt.Errorf("invalid config: allowedUrls[%d]: %v", i, err)
		}
		c.AllowedURLs = append(c.AllowedURLs, a)
	}
	if c.PerMinute < 1 || c.PerMinute > 6000 {
		return nil, fmt.Errorf("invalid sendsPerMinute %d: want 1 to 6000", c.PerMinute)
	}
	if in.Timeout != "" {
		d, err := time.ParseDuration(in.Timeout)
		if err != nil || d < time.Second || d > time.Minute {
			return nil, fmt.Errorf("invalid timeout %q: want a duration from 1s to 1m, such as 10s", in.Timeout)
		}
		c.Timeout = d
	}
	return c, nil
}

func cmpOr[T comparable](v, dflt T) T {
	var zero T
	if v == zero {
		return dflt
	}
	return v
}

// applyConfig validates raw and makes it current. A config replaces any
// earlier one; an invalid one changes nothing.
func (s *server) applyConfig(raw []byte) error {
	c, err := parseConfig(raw)
	if err != nil {
		return err
	}
	s.mu.Lock()
	if s.cfg == nil || s.cfg.PerMinute != c.PerMinute {
		s.budgets = map[string]*budget{}
	}
	s.cfg = c
	s.mu.Unlock()
	s.hooks.Forget()
	slog.Info("configured", "secretsDir", c.SecretsDir, "allowedUrls", len(c.AllowedURLs))
	return nil
}

func (s *server) config() *config {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg
}

// take spends one send of the destination's budget: PerMinute a minute,
// in bursts of as many. When there is none left it answers how long until
// there is.
func (s *server) take(c *config, dest string) (bool, time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	b := s.budgets[dest]
	if b == nil {
		b = &budget{tokens: float64(c.PerMinute), filled: now}
		s.budgets[dest] = b
	}
	rate := float64(c.PerMinute) / 60
	b.tokens = min(float64(c.PerMinute), b.tokens+now.Sub(b.filled).Seconds()*rate)
	b.filled = now
	if b.tokens < 1 {
		return false, time.Duration((1 - b.tokens) / rate * float64(time.Second))
	}
	b.tokens--
	return true, 0
}

func (s *server) handleConfig(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes))
	if err == nil {
		err = s.applyConfig(raw)
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_config", err.Error())
		return
	}
	s.configured.Store(true)
	w.WriteHeader(http.StatusNoContent)
}

// ---- notify-channel.v1 ----

func (s *server) handleChannel(w http.ResponseWriter, r *http.Request) {
	dests := []map[string]any{}
	// While the catalog has not read every source, these are the ones it
	// has listed so far, and the answer says it is not complete.
	hooks, complete := s.hooks.Load(r.Context())
	for _, h := range hooks {
		d := map[string]any{"name": h.Name, "groups": h.Groups, "source": h.Ref}
		if h.Title != "" {
			d["title"] = h.Title
		}
		dests = append(dests, d)
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": "webhook", "title": "Webhook", "address": "destination", "destinations": dests, "complete": complete})
}

// delivery is a notify-channel.v1 delivery. The payload is built from the
// fields known here, so what the hub adds later goes nowhere unseen.
type delivery struct {
	ID      string `json:"id"`
	Attempt int    `json:"attempt"`
	To      struct {
		Ref         string `json:"ref"`
		Name        string `json:"name"`
		Destination string `json:"destination"`
		Timezone    string `json:"timezone"`
	} `json:"to"`
	Notification struct {
		ID         string               `json:"id"`
		Plugin     string               `json:"plugin"`
		Topic      string               `json:"topic"`
		TopicTitle string               `json:"topicTitle"`
		Title      string               `json:"title"`
		Body       string               `json:"body"`
		URL        string               `json:"url"`
		Severity   string               `json:"severity"`
		At         time.Time            `json:"at"`
		Reason     reason               `json:"reason"`
		Labels     map[string]string    `json:"labels"`
		Required   bool                 `json:"required"`
		Timestamps map[string]time.Time `json:"timestamps"`
	} `json:"notification"`
}

type reason struct {
	Type string `json:"type"`
	Ref  string `json:"ref,omitempty"`
}

// readDelivery reads and checks a delivery, its webhook and the
// configuration; it writes why not when ok is false.
func (s *server) readDelivery(w http.ResponseWriter, r *http.Request) (d *delivery, h *webhook, c *config, ok bool) {
	d = &delivery{}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxBodyBytes)).Decode(d); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid body: "+err.Error())
		return nil, nil, nil, false
	}
	switch {
	case !deliveryIDRE.MatchString(d.ID):
		writeError(w, http.StatusBadRequest, "bad_request", "id is 1 to 64 letters, digits, '.', '_' or '-'")
		return nil, nil, nil, false
	case strings.TrimSpace(d.Notification.Title) == "":
		writeError(w, http.StatusBadRequest, "bad_request", "notification.title is required")
		return nil, nil, nil, false
	}
	if c = s.config(); c == nil {
		w.Header().Set("Retry-After", "60")
		writeError(w, http.StatusServiceUnavailable, "unavailable", "the webhook channel is not configured yet")
		return nil, nil, nil, false
	}
	hooks, complete := s.hooks.Load(r.Context())
	i := slices.IndexFunc(hooks, func(h *webhook) bool { return h.Name == d.To.Destination })
	if i < 0 && !complete {
		// It may be in a source the catalog has not read yet, or the
		// catalog cannot be asked: tried again, not failed for good.
		w.Header().Set("Retry-After", strconv.Itoa(int(catalog.DefaultRetry.Seconds())))
		writeError(w, http.StatusServiceUnavailable, "unavailable", fmt.Sprintf("the catalog has not listed every webhook yet, so whether it has %q is not known", d.To.Destination))
		return nil, nil, nil, false
	}
	if i < 0 {
		writeError(w, http.StatusUnprocessableEntity, "unknown_destination", fmt.Sprintf("the catalog has no webhook %q", d.To.Destination))
		return nil, nil, nil, false
	}
	h = hooks[i]
	// The hub checks this too; the webhook's owner has the last word.
	if !slices.Contains(h.Groups, d.To.Ref) {
		writeError(w, http.StatusUnprocessableEntity, "not_allowed", fmt.Sprintf("%s may not use webhook %s: it is %s's", d.To.Ref, h.Name, h.Groups[0]))
		return nil, nil, nil, false
	}
	return d, h, c, true
}

// handlePreview answers the request a delivery makes, without making it.
// Secrets show as where they come from, never their value.
func (s *server) handlePreview(w http.ResponseWriter, r *http.Request) {
	d, h, _, ok := s.readDelivery(w, r)
	if !ok {
		return
	}
	body, err := payload(d, s.now())
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	var pretty bytes.Buffer
	json.Indent(&pretty, body, "", "  ")
	where := "the URL in secret " + h.URLSecret
	if h.URL != "" {
		where = redactURL(h.URL)
	}
	headers := []map[string]string{
		{"name": "POST", "value": where},
		{"name": "Webhook", "value": h.Ref},
		{"name": "Content-Type", "value": "application/json"},
		{"name": "webhook-id", "value": d.ID},
		{"name": "webhook-timestamp", "value": "when it is sent"},
	}
	if h.SigningSecret != "" {
		headers = append(headers, map[string]string{"name": "webhook-signature", "value": "v1,… signed with secret " + h.SigningSecret})
	}
	if h.TokenSecret != "" {
		headers = append(headers, map[string]string{"name": "Authorization", "value": "Bearer … from secret " + h.TokenSecret})
	}
	writeJSON(w, http.StatusOK, map[string]any{"kind": "http", "headers": headers, "body": pretty.String()})
}

func (s *server) handleDeliver(w http.ResponseWriter, r *http.Request) {
	d, h, c, ok := s.readDelivery(w, r)
	if !ok {
		return
	}
	// A delivery sent before, on an earlier try whose answer was lost, is
	// not sent again.
	if at, ok := s.sent.get(d.ID); ok {
		notifychannel.Delivered(notifychannel.Duplicate)
		writeJSON(w, http.StatusAccepted, map[string]string{"message": "sent before, at " + at.UTC().Format(time.RFC3339)})
		return
	}
	if !s.sent.begin(d.ID) {
		notifychannel.Delivered(notifychannel.Retry)
		w.Header().Set("Retry-After", "5")
		writeError(w, http.StatusServiceUnavailable, "unavailable", "this delivery is being sent now")
		return
	}
	defer s.sent.done(d.ID)
	if ok, wait := s.take(c, h.Name); !ok {
		notifychannel.Delivered(notifychannel.RateLimited)
		w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
		writeError(w, http.StatusTooManyRequests, "rate_limited", fmt.Sprintf("at most %d requests a minute to %s", c.PerMinute, h.Name))
		return
	}

	start := time.Now()
	res := s.post(r.Context(), c, h, d)
	switch {
	case res.retryAfter > 0 && res.status == http.StatusTooManyRequests:
		notifychannel.SendingContext(r.Context(), start, notifychannel.RateLimited)
	case res.retryAfter > 0:
		notifychannel.SendingContext(r.Context(), start, notifychannel.Retry)
	case !res.sent:
		notifychannel.SendingContext(r.Context(), start, notifychannel.Rejected)
	default:
		notifychannel.SendingContext(r.Context(), start, notifychannel.Sent)
	}
	s.reportDelivery(h, res)
	log := []any{"delivery", d.ID, "webhook", h.Ref, "attempt", d.Attempt}
	switch {
	case res.retryAfter > 0:
		slog.WarnContext(r.Context(), "webhook not sent; it will be tried again", append(log, "err", res.message)...)
		w.Header().Set("Retry-After", strconv.Itoa(int(res.retryAfter.Seconds())))
		code, errCode := http.StatusServiceUnavailable, "unavailable"
		if res.status == http.StatusTooManyRequests {
			code, errCode = http.StatusTooManyRequests, "rate_limited"
		}
		writeError(w, code, errCode, res.message)
		return
	case !res.sent:
		slog.WarnContext(r.Context(), "webhook refused", append(log, "err", res.message)...)
		writeError(w, http.StatusUnprocessableEntity, "rejected", res.message)
		return
	}
	if err := s.sent.add(d.ID, s.now()); err != nil {
		slog.ErrorContext(r.Context(), "cannot remember a sent webhook; a retry may send it twice", "delivery", d.ID, "err", err)
	}
	slog.InfoContext(r.Context(), "webhook sent", append(log, "topic", d.Notification.Plugin+"/"+d.Notification.Topic, "answer", res.message)...)
	writeJSON(w, http.StatusAccepted, map[string]string{"message": res.message})
}

// reportDelivery reports how h's last delivery went, as its Delivering
// condition on the entity's page: False until one is sent again.
func (s *server) reportDelivery(h *webhook, res result) {
	if res.reason == "" {
		return
	}
	c := catalog.Condition{Type: "Delivering", Status: "False", Reason: res.reason, Message: res.note}
	switch {
	case res.sent:
		c.Status = "True"
	case res.retryAfter > 0:
		c.Severity = catalog.SeverityWarning // tried again: it may yet go
	}
	s.status.Report(h.Ref, c)
}

func (s *server) handleHealth(w http.ResponseWriter, r *http.Request) {
	s.health.SetConfigured(s.configured.Load())
	s.health.Write(w)
}

func (s *server) handleManifest(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.manifest())
}

// manifest is the plugin manifest core fetches from /_kigumi/manifest.
func (s *server) manifest() map[string]any {
	return map[string]any{
		"apiVersion":  "kigumi/v1",
		"telemetry":   map[string]any{"metrics": map[string]any{}}, // the SDK's shared metrics only
		"name":        s.name,
		"version":     pluginVersion,
		"description": "Sends groups' kigumi notifications to their Webhook entities' endpoints, signed as Standard Webhooks",
		"title":       "Webhook notifications",
		"provides":    []string{"notify-channel.v1", validatorCapability},
		"requires":    []string{"catalog.v1"},
		// What it may make the provider do when it calls for a person; core
		// withholds the contracts' other permissions.
		"delegation": map[string][]string{"catalog.v1": {permissions.CatalogEntityRead}},
		"optional":   []string{"entity-status.v1"},
		"events":     map[string]any{"subscribes": []string{catalog.EntityChanged}},
		"configSchema": map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"properties": map[string]any{
				"secretsDir": map[string]any{"type": "string", "minLength": 1,
					"description": "The directory of the secrets Webhook entities name (urlSecret, signingSecret, tokenSecret), one file each, such as a mounted Kubernetes Secret; read on every send"},
				"allowedUrls": map[string]any{"type": "array", "maxItems": maxAllowedURLs, "items": map[string]any{"type": "string", "pattern": "^https?://"},
					"description": "When set, the only endpoints webhooks may name: URL prefixes, a host may start with *. for its subdomains. Private, loopback and link-local addresses need one"},
				"timeout": map[string]any{"type": "string", "default": defaultTimeout.String(),
					"description": "The longest one request may take, as a Go duration from 1s to 1m"},
				"sendsPerMinute": map[string]any{"type": "integer", "minimum": 1, "maximum": 6000, "default": defaultSendsPerMinute,
					"description": "How many requests each webhook gets a minute, in bursts of as many; the hub tries the rest again later"},
			},
		},
	}
}

// allowedURL is an allowedUrls entry: a scheme, a host or *.domain, an
// optional port and a path prefix.
type allowedURL struct {
	scheme, host, port, path string
	wildcard                 bool
}

func parseAllowed(s string) (allowedURL, error) {
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return allowedURL{}, fmt.Errorf("%q: an http or https URL prefix, without credentials, query or fragment", s)
	}
	a := allowedURL{scheme: u.Scheme, host: strings.ToLower(u.Hostname()), port: u.Port(), path: u.Path}
	if h, ok := strings.CutPrefix(a.host, "*."); ok {
		a.host, a.wildcard = h, true
	}
	if a.path == "" {
		a.path = "/"
	}
	return a, nil
}

// allows reports whether u is under a.
func (a allowedURL) allows(u *url.URL) bool {
	host := strings.ToLower(u.Hostname())
	hostOK := !a.wildcard && host == a.host || a.wildcard && strings.HasSuffix(host, "."+a.host)
	path, prefix := u.Path, strings.TrimSuffix(a.path, "/")
	return u.Scheme == a.scheme && hostOK && u.Port() == a.port &&
		(path == prefix || strings.HasPrefix(path, prefix+"/"))
}

// allowed reports whether the config lets a webhook name u, and whether u
// may reach a private address: only an allowedUrls entry lets it.
func (c *config) allowed(u *url.URL) (ok, private bool) {
	if len(c.AllowedURLs) == 0 {
		return true, false
	}
	for _, a := range c.AllowedURLs {
		if a.allows(u) {
			return true, true
		}
	}
	return false, false
}
