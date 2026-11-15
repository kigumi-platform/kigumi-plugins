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
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// defaultPluginName is the plugin's name unless core configures another
// (KIGUMI_PLUGIN_NAME), which lets one binary run as several plugins.
const defaultPluginName = "notify-webhook"

const (
	pluginVersion         = "0.1.0"
	maxBodyBytes          = 1 << 20
	maxDestinations       = 50
	defaultTimeout        = 10 * time.Second
	defaultSendsPerMinute = 60
)

var (
	// deliveryIDRE is what the plugin takes as a delivery id: it is the
	// webhook-id receivers deduplicate on, and goes into sent.json.
	deliveryIDRE = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	// destinationRE is notify-channel.v1's rule for destination names.
	destinationRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
)

type config struct {
	Destinations map[string]*destination
	order        []string // names, as configured
	Timeout      time.Duration
	PerMinute    int
}

// destination is a named endpoint groups pick. The URL, signing secrets
// and token stay here, never in the catalog or the hub.
type destination struct {
	Name       string
	Title      string
	URL        string // or, from a file, URLFile
	URLFile    string
	SecretFile string
	TokenFile  string

	tokens float64 // the send budget, refilled PerMinute a minute
	filled time.Time
}

type server struct {
	name   string            // the configured plugin name
	token  [sha256.Size]byte // sha256 of the bearer token, compared in constant time
	api    *http.ServeMux
	sent   *sentLog
	now    func() time.Time
	client *http.Client

	mu  sync.Mutex
	cfg *config // nil until configured
}

func newServer(token, dataDir string) (*server, error) {
	sent, err := openSent(dataDir)
	if err != nil {
		return nil, err
	}
	s := &server{name: defaultPluginName, token: sha256.Sum256([]byte(token)), sent: sent, now: time.Now, client: newClient()}
	s.api = http.NewServeMux()
	s.api.HandleFunc("GET /_kigumi/manifest", s.handleManifest)
	s.api.HandleFunc("GET /_kigumi/health", s.handleHealth)
	s.api.HandleFunc("PUT /_kigumi/config", s.handleConfig)
	s.api.HandleFunc("GET /_kigumi/cap/notify-channel.v1/channel", s.handleChannel)
	s.api.HandleFunc("POST /_kigumi/cap/notify-channel.v1/deliveries", s.handleDeliver)
	s.api.HandleFunc("POST /_kigumi/cap/notify-channel.v1/preview", s.handlePreview)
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
	s.api.ServeHTTP(w, r)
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
		Destinations []struct {
			Name       string `json:"name"`
			Title      string `json:"title"`
			URL        string `json:"url"`
			URLFile    string `json:"urlFile"`
			SecretFile string `json:"secretFile"`
			TokenFile  string `json:"tokenFile"`
		} `json:"destinations"`
		Timeout        string `json:"timeout"`
		SendsPerMinute int    `json:"sendsPerMinute"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}
	if dec.More() {
		return nil, errors.New("invalid config: trailing data")
	}
	c := &config{Destinations: map[string]*destination{}, Timeout: defaultTimeout, PerMinute: cmpOr(in.SendsPerMinute, defaultSendsPerMinute)}
	if len(in.Destinations) > maxDestinations {
		return nil, fmt.Errorf("invalid config: at most %d destinations", maxDestinations)
	}
	for i, d := range in.Destinations {
		field := fmt.Sprintf("destinations[%d]", i)
		switch {
		case !destinationRE.MatchString(d.Name):
			return nil, fmt.Errorf("invalid config: %s.name %q: lower-case letters, digits and '-', up to 63", field, d.Name)
		case c.Destinations[d.Name] != nil:
			return nil, fmt.Errorf("invalid config: destination %s named twice", d.Name)
		case (d.URL == "") == (d.URLFile == ""):
			return nil, fmt.Errorf("invalid config: %s: url or urlFile, one of them", field)
		}
		if d.URL != "" {
			if err := checkURL(d.URL); err != nil {
				return nil, fmt.Errorf("invalid config: %s.url: %v", field, err)
			}
		}
		// The files are read on every send, so they can be rotated in
		// place; here only that they can be read at all.
		for _, f := range []struct{ key, path string }{{"urlFile", d.URLFile}, {"secretFile", d.SecretFile}, {"tokenFile", d.TokenFile}} {
			if f.path == "" {
				continue
			}
			if _, err := readFile(f.path); err != nil {
				return nil, fmt.Errorf("invalid config: %s.%s: %v", field, f.key, err)
			}
		}
		c.Destinations[d.Name] = &destination{Name: d.Name, Title: clean(d.Title), URL: d.URL, URLFile: d.URLFile, SecretFile: d.SecretFile, TokenFile: d.TokenFile}
		c.order = append(c.order, d.Name)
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
// earlier one, keeping each destination's send budget; an invalid one
// changes nothing.
func (s *server) applyConfig(raw []byte) error {
	c, err := parseConfig(raw)
	if err != nil {
		return err
	}
	s.mu.Lock()
	for name, d := range c.Destinations {
		if old := s.cfg; old != nil && old.Destinations[name] != nil && old.PerMinute == c.PerMinute {
			d.tokens, d.filled = old.Destinations[name].tokens, old.Destinations[name].filled
		} else {
			d.tokens, d.filled = float64(c.PerMinute), s.now()
		}
	}
	s.cfg = c
	s.mu.Unlock()
	slog.Info("configured", "destinations", c.order)
	return nil
}

func (s *server) config() *config {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg
}

// take spends one send of d's budget: PerMinute a minute, in bursts of as
// many. When there is none left it answers how long until there is.
func (s *server) take(c *config, d *destination) (bool, time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	rate := float64(c.PerMinute) / 60
	d.tokens = min(float64(c.PerMinute), d.tokens+now.Sub(d.filled).Seconds()*rate)
	d.filled = now
	if d.tokens < 1 {
		return false, time.Duration((1 - d.tokens) / rate * float64(time.Second))
	}
	d.tokens--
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
	w.WriteHeader(http.StatusNoContent)
}

// ---- notify-channel.v1 ----

func (s *server) handleChannel(w http.ResponseWriter, r *http.Request) {
	dests := []map[string]string{}
	if c := s.config(); c != nil {
		for _, name := range c.order {
			d := map[string]string{"name": name}
			if t := c.Destinations[name].Title; t != "" {
				d["title"] = t
			}
			dests = append(dests, d)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": "webhook", "title": "Webhook", "address": "destination", "destinations": dests})
}

// delivery is a notify-channel.v1 delivery. Fields the hub adds later are
// let through to nobody: the payload is built from the known ones.
type delivery struct {
	ID      string `json:"id"`
	Attempt int    `json:"attempt"`
	To      struct {
		Ref         string `json:"ref"`
		Name        string `json:"name"`
		Destination string `json:"destination"`
	} `json:"to"`
	Notification struct {
		ID         string            `json:"id"`
		Plugin     string            `json:"plugin"`
		Topic      string            `json:"topic"`
		TopicTitle string            `json:"topicTitle"`
		Title      string            `json:"title"`
		Body       string            `json:"body"`
		URL        string            `json:"url"`
		Severity   string            `json:"severity"`
		At         time.Time         `json:"at"`
		Reason     reason            `json:"reason"`
		Labels     map[string]string `json:"labels"`
		Required   bool              `json:"required"`
	} `json:"notification"`
}

type reason struct {
	Type string `json:"type"`
	Ref  string `json:"ref,omitempty"`
}

// readDelivery reads and checks a delivery, its destination and the
// configuration; it writes why not when ok is false.
func (s *server) readDelivery(w http.ResponseWriter, r *http.Request) (d *delivery, dest *destination, c *config, ok bool) {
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
	if dest = c.Destinations[d.To.Destination]; dest == nil {
		writeError(w, http.StatusUnprocessableEntity, "unknown_destination", fmt.Sprintf("no destination %q is configured", d.To.Destination))
		return nil, nil, nil, false
	}
	return d, dest, c, true
}

// handlePreview answers the request a delivery makes, without making it.
// Secrets show as what they are, never their value.
func (s *server) handlePreview(w http.ResponseWriter, r *http.Request) {
	d, dest, _, ok := s.readDelivery(w, r)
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
	where := "(from urlFile)"
	if dest.URL != "" {
		where = redactURL(dest.URL)
	}
	headers := []map[string]string{
		{"name": "POST", "value": where},
		{"name": "Content-Type", "value": "application/json"},
		{"name": "webhook-id", "value": d.ID},
		{"name": "webhook-timestamp", "value": "when it is sent"},
	}
	if dest.SecretFile != "" {
		headers = append(headers, map[string]string{"name": "webhook-signature", "value": "v1,… signed with secretFile"})
	}
	if dest.TokenFile != "" {
		headers = append(headers, map[string]string{"name": "Authorization", "value": "Bearer … from tokenFile"})
	}
	writeJSON(w, http.StatusOK, map[string]any{"kind": "http", "headers": headers, "body": pretty.String()})
}

func (s *server) handleDeliver(w http.ResponseWriter, r *http.Request) {
	d, dest, c, ok := s.readDelivery(w, r)
	if !ok {
		return
	}
	// A delivery sent before, on an earlier try whose answer was lost, is
	// not sent again.
	if at, ok := s.sent.get(d.ID); ok {
		writeJSON(w, http.StatusAccepted, map[string]string{"message": "sent before, at " + at.UTC().Format(time.RFC3339)})
		return
	}
	if !s.sent.begin(d.ID) {
		w.Header().Set("Retry-After", "5")
		writeError(w, http.StatusServiceUnavailable, "unavailable", "this delivery is being sent now")
		return
	}
	defer s.sent.done(d.ID)
	if ok, wait := s.take(c, dest); !ok {
		w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
		writeError(w, http.StatusTooManyRequests, "rate_limited", fmt.Sprintf("at most %d requests a minute to %s", c.PerMinute, dest.Name))
		return
	}

	res := s.post(r.Context(), c, dest, d)
	log := []any{"delivery", d.ID, "destination", dest.Name, "attempt", d.Attempt}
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

func (s *server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *server) handleManifest(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.manifest())
}

// manifest is the plugin manifest core fetches from /_kigumi/manifest.
func (s *server) manifest() map[string]any {
	file := func(desc string) map[string]any {
		return map[string]any{"type": "string", "minLength": 1, "description": desc}
	}
	return map[string]any{
		"apiVersion":  "kigumi/v1",
		"name":        s.name,
		"version":     pluginVersion,
		"description": "Sends groups' kigumi notifications to named HTTP endpoints, signed as Standard Webhooks",
		"title":       "Webhook notifications",
		"provides":    []string{"notify-channel.v1"},
		"configSchema": map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"required":             []string{"destinations"},
			"properties": map[string]any{
				"destinations": map[string]any{
					"type":        "array",
					"maxItems":    maxDestinations,
					"description": "The endpoints groups may pick, by name, under Notifications → Settings",
					"items": map[string]any{
						"type":                 "object",
						"additionalProperties": false,
						"required":             []string{"name"},
						"properties": map[string]any{
							"name":       map[string]any{"type": "string", "pattern": destinationRE.String(), "description": "What groups pick it by; webhook/<name> in their settings"},
							"title":      map[string]any{"type": "string", "description": "What groups see, such as \"Ops on-call\""},
							"url":        map[string]any{"type": "string", "pattern": "^https?://", "description": "Where it posts: https, or http only to this host"},
							"urlFile":    file("A file holding the URL, instead of url, for one with a token in it; read on every send"),
							"secretFile": file("A file holding the signing secret, whsec_<base64> or raw, one a line to sign with each while rotating; read on every send"),
							"tokenFile":  file("A file holding a token sent as Authorization: Bearer; read on every send"),
						},
					},
				},
				"timeout": map[string]any{"type": "string", "default": defaultTimeout.String(),
					"description": "The longest one request may take, as a Go duration from 1s to 1m"},
				"sendsPerMinute": map[string]any{"type": "integer", "minimum": 1, "maximum": 6000, "default": defaultSendsPerMinute,
					"description": "How many requests each destination gets a minute, in bursts of as many; the hub tries the rest again later"},
			},
		},
	}
}
