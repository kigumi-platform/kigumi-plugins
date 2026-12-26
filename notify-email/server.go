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
	"net"
	"net/http"
	"net/mail"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/notifychannel"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/notifychannel/sent"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/route"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

// defaultPluginName is the plugin's name unless core configures another
// (KIGUMI_PLUGIN_NAME), which lets one binary run as several plugins.
const defaultPluginName = "notify-email"

const (
	pluginVersion         = "0.1.0"
	maxBodyBytes          = 1 << 20
	maxSecretBytes        = 4 << 10
	defaultPort           = 587
	defaultTimeout        = 30 * time.Second
	defaultSendsPerMinute = 60
	defaultSubjectPrefix  = "[kigumi]"
)

const (
	tlsStartTLS = "starttls"
	tlsImplicit = "tls"
	tlsNone     = "none"
)

// deliveryIDRE is what the plugin takes as a delivery id: it goes into the
// Message-ID and what is kept as sent.
var deliveryIDRE = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

type config struct {
	From          *mail.Address
	SubjectPrefix string
	Host          string
	Port          int
	TLS           string
	Username      string
	password      string // read from passwordFile; never logged
	Timeout       time.Duration
	PerMinute     int
}

type server struct {
	configured atomic.Bool       // it took a config from core
	health     health.Conditions // its answer to GET /_kigumi/health
	name       string            // the configured plugin name
	token      [sha256.Size]byte // sha256 of the bearer token, compared in constant time
	api        *http.ServeMux
	db         *store.DB
	sent       *sent.Log
	now        func() time.Time

	mu     sync.Mutex
	cfg    *config // nil until configured
	tokens float64 // the send budget, refilled PerMinute a minute
	filled time.Time
}

// migrations are the schema of what the plugin keeps: what it sent.
var migrations = store.Join(sent.Migrations)

func newServer(token string, db *store.DB) *server {
	s := &server{name: defaultPluginName, token: sha256.Sum256([]byte(token)), db: db, sent: sent.New(db), now: time.Now}
	// A mail server away is for admins: core keeps the email and tries again.
	s.health.ReadyWhen(health.Configured)
	s.health.SetConfigured(false) // first in the list, as in every plugin
	s.health.SetStatus("MailServerReachable", health.Unknown, "NothingSentYet", "No email has been sent yet")
	s.api = http.NewServeMux()
	s.api.HandleFunc("GET /_kigumi/manifest", s.handleManifest)
	s.api.HandleFunc("GET /_kigumi/health", s.handleHealth)
	s.api.Handle("GET /_kigumi/metrics", metrics.Handler())
	s.api.HandleFunc("PUT /_kigumi/config", s.handleConfig)
	s.api.HandleFunc("GET /_kigumi/cap/notify-channel.v1/channel", s.handleChannel)
	s.api.HandleFunc("POST /_kigumi/cap/notify-channel.v1/deliveries", s.handleDeliver)
	s.api.HandleFunc("POST /_kigumi/cap/notify-channel.v1/preview", s.handlePreview)
	s.api.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "no such endpoint")
	})
	return s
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
		From          string  `json:"from"`
		SubjectPrefix *string `json:"subjectPrefix"`
		SMTP          struct {
			Host         string `json:"host"`
			Port         int    `json:"port"`
			TLS          string `json:"tls"`
			Username     string `json:"username"`
			PasswordFile string `json:"passwordFile"`
		} `json:"smtp"`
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
	c := &config{SubjectPrefix: defaultSubjectPrefix, Host: in.SMTP.Host, Port: cmpOr(in.SMTP.Port, defaultPort),
		TLS: cmpOr(in.SMTP.TLS, tlsStartTLS), Username: in.SMTP.Username, Timeout: defaultTimeout, PerMinute: cmpOr(in.SendsPerMinute, defaultSendsPerMinute)}
	from, err := mail.ParseAddress(in.From)
	if err != nil {
		return nil, fmt.Errorf("invalid from %q: want an address such as \"kigumi <kigumi@example.com>\"", in.From)
	}
	c.From = from
	if in.SubjectPrefix != nil {
		c.SubjectPrefix = clean(*in.SubjectPrefix)
	}
	switch {
	case c.Host == "":
		return nil, errors.New("invalid config: smtp.host is required")
	case c.Port < 1 || c.Port > 65535:
		return nil, fmt.Errorf("invalid smtp.port %d", c.Port)
	case c.TLS != tlsStartTLS && c.TLS != tlsImplicit && c.TLS != tlsNone:
		return nil, fmt.Errorf("invalid smtp.tls %q: want starttls, tls or none", c.TLS)
	case c.TLS == tlsNone && !loopback(c.Host):
		return nil, fmt.Errorf("invalid smtp.tls none: mail goes unencrypted only to this host (localhost), not to %s", c.Host)
	case c.TLS == tlsNone && c.Username != "":
		return nil, errors.New("invalid config: smtp.username with smtp.tls none would send the password unencrypted")
	case (c.Username == "") != (in.SMTP.PasswordFile == ""):
		return nil, errors.New("invalid config: smtp.username and smtp.passwordFile go together")
	case c.PerMinute < 1 || c.PerMinute > 6000:
		return nil, fmt.Errorf("invalid sendsPerMinute %d: want 1 to 6000", c.PerMinute)
	}
	if in.Timeout != "" {
		d, err := time.ParseDuration(in.Timeout)
		if err != nil || d < time.Second || d > 5*time.Minute {
			return nil, fmt.Errorf("invalid timeout %q: want a duration from 1s to 5m, such as 30s", in.Timeout)
		}
		c.Timeout = d
	}
	if in.SMTP.PasswordFile != "" {
		if c.password, err = readSecret(in.SMTP.PasswordFile); err != nil {
			return nil, err
		}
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

// loopback reports whether host is this machine.
func loopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// readSecret reads the SMTP password file, dropping one trailing newline.
// Errors name the file, never its content.
func readSecret(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("invalid smtp.passwordFile: %w", err)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxSecretBytes+1))
	if err != nil {
		return "", fmt.Errorf("invalid smtp.passwordFile: %w", err)
	}
	if len(b) > maxSecretBytes {
		return "", fmt.Errorf("invalid smtp.passwordFile %s: larger than %d bytes", path, maxSecretBytes)
	}
	p := strings.TrimSuffix(strings.TrimSuffix(string(b), "\n"), "\r")
	if p == "" {
		return "", fmt.Errorf("invalid smtp.passwordFile %s: empty", path)
	}
	return p, nil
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
		s.tokens, s.filled = float64(c.PerMinute), s.now()
	}
	s.cfg = c
	s.mu.Unlock()
	slog.Info("configured", "host", c.Host, "port", c.Port, "tls", c.TLS, "from", c.From.Address)
	return nil
}

func (s *server) config() *config {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg
}

// take spends one send of the budget: PerMinute a minute, in bursts of as
// many. When there is none left it answers how long until there is.
func (s *server) take(c *config) (bool, time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	rate := float64(c.PerMinute) / 60
	s.tokens = min(float64(c.PerMinute), s.tokens+now.Sub(s.filled).Seconds()*rate)
	s.filled = now
	if s.tokens < 1 {
		return false, time.Duration((1 - s.tokens) / rate * float64(time.Second))
	}
	s.tokens--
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
	writeJSON(w, http.StatusOK, map[string]any{"id": "email", "title": "Email", "address": "email", "complete": true})
}

// delivery is a notify-channel.v1 delivery. Fields the hub adds later are
// let through.
type delivery struct {
	ID      string `json:"id"`
	Attempt int    `json:"attempt"`
	To      struct {
		Ref   string `json:"ref"`
		Name  string `json:"name"`
		Email string `json:"email"`
	} `json:"to"`
	Notification struct {
		ID         string    `json:"id"`
		Plugin     string    `json:"plugin"`
		Topic      string    `json:"topic"`
		TopicTitle string    `json:"topicTitle"`
		Title      string    `json:"title"`
		Body       string    `json:"body"`
		URL        string    `json:"url"`
		Severity   string    `json:"severity"`
		At         time.Time `json:"at"`
		Reason     struct {
			Type string `json:"type"`
			Ref  string `json:"ref"`
		} `json:"reason"`
		Required bool `json:"required"`
	} `json:"notification"`
}

// readDelivery reads and checks a delivery, and its configuration; it
// writes why not when ok is false.
func (s *server) readDelivery(w http.ResponseWriter, r *http.Request) (d *delivery, to *mail.Address, c *config, ok bool) {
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
	to, err := mail.ParseAddress(d.To.Email)
	if err != nil || to.Name != "" || to.Address != d.To.Email {
		writeError(w, http.StatusUnprocessableEntity, "bad_address", "to.email is not an email address")
		return nil, nil, nil, false
	}
	to.Name = clean(d.To.Name)
	if c = s.config(); c == nil {
		w.Header().Set("Retry-After", "60")
		writeError(w, http.StatusServiceUnavailable, "unavailable", "the email channel is not configured yet")
		return nil, nil, nil, false
	}
	return d, to, c, true
}

// handlePreview answers the email for a delivery, as sent, without
// sending it.
func (s *server) handlePreview(w http.ResponseWriter, r *http.Request) {
	d, to, c, ok := s.readDelivery(w, r)
	if !ok {
		return
	}
	m := write(c, to, d)
	writeJSON(w, http.StatusOK, map[string]any{"kind": "email", "body": m.Text, "headers": []map[string]string{
		{"name": "From", "value": display(m.From)}, {"name": "To", "value": display(m.To)}, {"name": "Subject", "value": m.Subject}}})
}

func (s *server) handleDeliver(w http.ResponseWriter, r *http.Request) {
	d, to, c, ok := s.readDelivery(w, r)
	if !ok {
		return
	}
	// A delivery sent before, on an earlier try whose answer was lost, is
	// not sent again.
	at, busy, err := s.sent.Begin(r.Context(), d.ID, s.now())
	if err != nil {
		// Sent now, it could be sent twice; the hub tries again.
		slog.ErrorContext(r.Context(), "cannot tell whether an email was sent before; it will be tried again", "delivery", d.ID, "err", err)
		notifychannel.Delivered(notifychannel.Retry)
		w.Header().Set("Retry-After", "10")
		writeError(w, http.StatusServiceUnavailable, "unavailable", "the plugin's database can't be reached right now; try again")
		return
	}
	if !at.IsZero() {
		notifychannel.Delivered(notifychannel.Duplicate)
		writeJSON(w, http.StatusAccepted, map[string]string{"message": "sent before, at " + at.UTC().Format(time.RFC3339)})
		return
	}
	if busy {
		notifychannel.Delivered(notifychannel.Retry)
		w.Header().Set("Retry-After", "5")
		writeError(w, http.StatusServiceUnavailable, "unavailable", "this delivery is being sent now")
		return
	}
	done := false
	defer func() {
		if done {
			return
		}
		if err := s.sent.Failed(r.Context(), d.ID); err != nil {
			slog.ErrorContext(r.Context(), "cannot let an email be tried again at once", "delivery", d.ID, "after", sent.Sending.String(), "err", err)
		}
	}()
	if ok, wait := s.take(c); !ok {
		notifychannel.Delivered(notifychannel.RateLimited)
		w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
		writeError(w, http.StatusTooManyRequests, "rate_limited", fmt.Sprintf("at most %d emails a minute", c.PerMinute))
		return
	}

	msg := compose(c, to, d, s.now())
	start := time.Now()
	reply, err := send(r.Context(), c, to.Address, msg)
	var rej *rejected
	switch {
	case errors.As(err, &rej):
		s.health.Set("MailServerReachable", true, "Answered", "") // it answered, refusing this one
		notifychannel.SendingContext(r.Context(), start, notifychannel.Rejected)
		slog.WarnContext(r.Context(), "email refused", "delivery", d.ID, "to", d.To.Ref, "reply", rej.reply)
		writeError(w, http.StatusUnprocessableEntity, "rejected", "the mail server refused it: "+rej.reply)
		return
	case err != nil:
		if r.Context().Err() == nil {
			s.health.Set("MailServerReachable", false, "SendFailed", "Couldn't send the latest email; it will be retried: "+err.Error())
		}
		notifychannel.SendingContext(r.Context(), start, notifychannel.Retry)
		slog.WarnContext(r.Context(), "email not sent; it will be tried again", "delivery", d.ID, "to", d.To.Ref, "attempt", d.Attempt, "err", err)
		w.Header().Set("Retry-After", "30")
		writeError(w, http.StatusServiceUnavailable, "unavailable", "the mail server could not take it now: "+err.Error())
		return
	}
	s.health.Set("MailServerReachable", true, "Sent", "")
	notifychannel.SendingContext(r.Context(), start, notifychannel.Sent)
	done = true
	if err := s.sent.Add(r.Context(), d.ID, s.now()); err != nil {
		slog.ErrorContext(r.Context(), "cannot remember a sent email; a retry may send it twice", "delivery", d.ID, "err", err)
	}
	slog.InfoContext(r.Context(), "email sent", "delivery", d.ID, "to", d.To.Ref, "topic", d.Notification.Plugin+"/"+d.Notification.Topic, "reply", reply)
	writeJSON(w, http.StatusAccepted, map[string]string{"message": reply})
}

func (s *server) handleHealth(w http.ResponseWriter, r *http.Request) {
	s.health.SetConfigured(s.configured.Load())
	s.db.SetCondition(&s.health)
	s.health.Write(w)
}

func (s *server) handleManifest(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.manifest())
}

// manifest is the plugin manifest core fetches from /_kigumi/manifest.
func (s *server) manifest() map[string]any {
	return map[string]any{
		"apiVersion":  "kigumi/v1",
		"database":    true,
		"telemetry":   map[string]any{"metrics": map[string]any{}}, // the SDK's shared metrics only
		"name":        s.name,
		"version":     pluginVersion,
		"description": "Sends people and groups their kigumi notifications by email, over SMTP",
		"title":       "Email notifications",
		"provides":    []string{"notify-channel.v1"},
		"configSchema": map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"required":             []string{"from", "smtp"},
			"properties": map[string]any{
				"from": map[string]any{"type": "string", "description": "Who the emails are from, such as \"kigumi <kigumi@example.com>\""},
				"subjectPrefix": map[string]any{"type": "string", "default": defaultSubjectPrefix,
					"description": "Put before each subject, so people can filter the emails; empty for none"},
				"smtp": map[string]any{
					"type":                 "object",
					"additionalProperties": false,
					"required":             []string{"host"},
					"description":          "The mail server the emails go through",
					"properties": map[string]any{
						"host": map[string]any{"type": "string", "description": "Its host name"},
						"port": map[string]any{"type": "integer", "minimum": 1, "maximum": 65535, "default": defaultPort, "description": "Its port"},
						"tls": map[string]any{"type": "string", "enum": []string{tlsStartTLS, tlsImplicit, tlsNone}, "default": tlsStartTLS,
							"description": "starttls: upgrade to TLS, refusing a server that cannot; tls: TLS from the start (usually port 465); none: no encryption, only to a server on this host and without a password"},
						"username":     map[string]any{"type": "string", "description": "Who to sign in as, if the server wants it; with passwordFile"},
						"passwordFile": map[string]any{"type": "string", "description": "A file holding the password, never the password itself"},
					},
				},
				"timeout": map[string]any{"type": "string", "default": defaultTimeout.String(),
					"description": "The longest one email may take to hand to the mail server, as a Go duration from 1s to 5m"},
				"sendsPerMinute": map[string]any{"type": "integer", "minimum": 1, "maximum": 6000, "default": defaultSendsPerMinute,
					"description": "How many emails it sends a minute, in bursts of as many; the hub tries the rest again later"},
			},
		},
	}
}
