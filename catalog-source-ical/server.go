package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/buildinfo"
	"kigumi.sadman.xyz/kigumi/spec/schedule"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/route"
)

// defaultPluginName is the plugin's name unless core configures another
// (KIGUMI_PLUGIN_NAME), which lets one binary run as several plugins.
const defaultPluginName = "catalog-source-ical"

const (
	maxBodyBytes     = 1 << 20
	maxFeeds         = 100
	defaultInterval  = time.Hour
	minInterval      = 5 * time.Minute
	maxInterval      = 24 * time.Hour // the window moves daily
	defaultDaysBack  = 30
	defaultDaysAhead = 400
	maxDays          = 731 // what a Schedule's spans answer for
	// tick is how often the loop looks for feeds that are due.
	tick          = 30 * time.Second
	firstRetry    = time.Minute
	managedByKey  = "kigumi/managed-by"
	managedBy     = "ical"
	precedence    = "synced"
	documentsPath = "/_kigumi/cap/catalog-source.v1/documents"
)

// nameRE is an entity name or namespace, as the catalog takes it.
var nameRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9._-]{0,62}[a-z0-9])?$`)

type config struct {
	Feeds     []feedConfig
	Interval  time.Duration
	DaysBack  int
	DaysAhead int
}

// feedConfig is one feed: a Schedule entity and where its events come from,
// exactly one of URL, URLFile and CalDAV.
type feedConfig struct {
	Name        string `json:"name"`
	Namespace   string `json:"namespace"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Owner       string `json:"owner"`
	Type        string `json:"type"`
	Timezone    string `json:"timezone"`
	URL         string `json:"url"`
	URLFile     string `json:"urlFile"`
	CalDAV      *struct {
		URL          string `json:"url"`
		Username     string `json:"username"`
		PasswordFile string `json:"passwordFile"`
		TokenFile    string `json:"tokenFile"`
	} `json:"caldav"`

	loc *time.Location
}

// key is the feed's entity, as namespace/name; location is where the
// catalog says its document and problems come from. Neither ever holds a
// URL, which may be secret.
func (f *feedConfig) key() string { return f.Namespace + "/" + f.Name }

func (f *feedConfig) location() string {
	if f.Namespace == "" {
		return "feeds/" + f.Name
	}
	return "feeds/" + f.Namespace + "/" + f.Name
}

// answer is a documents answer as sent: the JSON body and its ETag.
type answer struct {
	body []byte
	etag string
}

type server struct {
	health  health.Conditions // its answer to GET /_kigumi/health
	name    string            // the configured plugin name
	token   [sha256.Size]byte // sha256 of the bearer token, compared in constant time
	api     *http.ServeMux
	dataDir string
	now     func() time.Time
	http    *http.Client
	// newTicker is replaceable so tests can drive syncing without sleeping.
	newTicker func(time.Duration) (<-chan time.Time, func())

	mu     sync.Mutex
	cfg    *config
	feeds  map[string]*feedState // by feedConfig.key
	last   *answer
	cancel context.CancelFunc // stops the current sync loop
	done   chan struct{}      // closed when the current sync loop has stopped

	rounds atomic.Int64 // syncDue calls finished, for tests to wait on
}

func newServer(token, dataDir string, now func() time.Time) *server {
	s := &server{name: defaultPluginName, token: sha256.Sum256([]byte(token)), dataDir: dataDir, now: now,
		http: &http.Client{Timeout: time.Minute, Transport: logs.Transport(nil)}, newTicker: realTicker}
	s.health.ReadyWhenTried("FeedsFetched") // serves what it has once each feed was fetched once
	s.api = http.NewServeMux()
	s.api.HandleFunc("GET /_kigumi/manifest", s.handleManifest)
	s.api.HandleFunc("GET /_kigumi/health", s.handleHealth)
	s.api.Handle("GET /_kigumi/metrics", metrics.Handler())
	s.api.HandleFunc("PUT /_kigumi/config", health.TakeConfig(s.handleConfig))
	s.api.HandleFunc("GET "+documentsPath, s.handleDocuments)
	s.api.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "no such endpoint")
	})
	return s
}

func realTicker(d time.Duration) (<-chan time.Time, func()) {
	t := time.NewTicker(d)
	return t.C, t.Stop
}

// Close stops the sync loop and waits for it.
func (s *server) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopLocked()
}

func (s *server) stopLocked() {
	if s.cancel != nil {
		s.cancel()
		<-s.done
		s.cancel, s.done = nil, nil
	}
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
		Feeds     []feedConfig `json:"feeds"`
		Interval  *string      `json:"interval"`
		DaysBack  *int         `json:"daysBack"`
		DaysAhead *int         `json:"daysAhead"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}
	if dec.More() {
		return nil, errors.New("invalid config: trailing data")
	}
	c := &config{Feeds: in.Feeds, Interval: defaultInterval, DaysBack: defaultDaysBack, DaysAhead: defaultDaysAhead}
	if in.Interval != nil {
		d, err := time.ParseDuration(*in.Interval)
		if err != nil || d < minInterval || d > maxInterval {
			return nil, fmt.Errorf("invalid config: interval %q must be a Go duration from 5m to 24h, such as 1h", *in.Interval)
		}
		c.Interval = d
	}
	for _, d := range []struct {
		key string
		in  *int
		out *int
	}{{"daysBack", in.DaysBack, &c.DaysBack}, {"daysAhead", in.DaysAhead, &c.DaysAhead}} {
		if d.in != nil {
			if *d.in < 0 || *d.in > maxDays {
				return nil, fmt.Errorf("invalid config: %s must be from 0 to %d", d.key, maxDays)
			}
			*d.out = *d.in
		}
	}
	if c.DaysBack+c.DaysAhead > maxDays {
		return nil, fmt.Errorf("invalid config: daysBack and daysAhead together must be at most %d", maxDays)
	}
	if len(c.Feeds) > maxFeeds {
		return nil, fmt.Errorf("invalid config: at most %d feeds; run the plugin again under another name for more", maxFeeds)
	}
	seen := map[string]bool{}
	for i := range c.Feeds {
		f := &c.Feeds[i]
		if err := checkFeed(f); err != nil {
			return nil, fmt.Errorf("invalid config: feeds[%d]: %w", i, err)
		}
		if seen[f.key()] {
			return nil, fmt.Errorf("invalid config: feeds[%d]: %s is listed twice", i, f.location())
		}
		seen[f.key()] = true
	}
	return c, nil
}

// checkFeed checks one feed and fills in its zone. Messages name a feed's
// fields, never its URL, which may hold a secret.
func checkFeed(f *feedConfig) error {
	if !nameRE.MatchString(f.Name) {
		return errors.New("name must be an entity name: lower case letters, digits, '.', '_' and '-'")
	}
	if f.Namespace != "" && !nameRE.MatchString(f.Namespace) {
		return errors.New("namespace must be a namespace name: lower case letters, digits, '.', '_' and '-'")
	}
	if f.Owner == "" {
		return errors.New("owner is required: the group or user (user:<name>) responsible for the schedule")
	}
	// The zone and type as the Schedule kind reads them.
	probe := map[string]any{"timezone": f.Timezone}
	if f.Type != "" {
		probe["type"] = f.Type
	}
	sch, err := schedule.Parse(probe)
	if err != nil {
		return err
	}
	f.loc = sch.Location()
	sources := 0
	if f.URL != "" {
		sources++
		if _, err := feedURL(f.URL); err != nil {
			return fmt.Errorf("url: %w", err)
		}
	}
	if f.URLFile != "" {
		sources++
	}
	if d := f.CalDAV; d != nil {
		sources++
		if _, err := feedURL(d.URL); err != nil {
			return fmt.Errorf("caldav.url: %w", err)
		}
		switch {
		case d.TokenFile != "" && (d.Username != "" || d.PasswordFile != ""):
			return errors.New("caldav: set tokenFile, or username and passwordFile, not both")
		case (d.Username == "") != (d.PasswordFile == ""):
			return errors.New("caldav: username and passwordFile go together")
		}
	}
	if sources != 1 {
		return errors.New("set exactly one of url, urlFile and caldav")
	}
	return nil
}

// feedURL reads a feed's address: https, webcal (https by another name, as
// calendar apps link feeds), or http to this host only, such as a test or a
// proxy beside kigumi. Errors never repeat it.
func feedURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return nil, errors.New("want an https:// or webcal:// URL")
	}
	switch u.Scheme {
	case "https":
	case "webcal":
		u.Scheme = "https"
	case "http":
		host := u.Hostname()
		if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return nil, errors.New("http is only for this host; want an https:// or webcal:// URL")
		}
	default:
		return nil, errors.New("want an https:// or webcal:// URL")
	}
	return u, nil
}

// applyConfig validates raw, stops the current sync loop and starts one for
// the new config, which reads each feed's last copy, fetches each straight
// away and then when due. An invalid config changes nothing.
func (s *server) applyConfig(raw []byte) error {
	c, err := parseConfig(raw)
	if err != nil {
		return err
	}
	feeds := map[string]*feedState{}
	for i := range c.Feeds {
		f := &c.Feeds[i]
		feeds[f.key()] = loadFeedState(s.dataDir, f)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	s.mu.Lock()
	s.stopLocked()
	s.cfg, s.feeds, s.last, s.cancel, s.done = c, feeds, nil, cancel, done
	ticks, stop := s.newTicker(tick)
	s.mu.Unlock()

	slog.Info("calendar feeds configured", "feeds", len(c.Feeds))
	go func() {
		defer close(done)
		defer stop()
		s.syncDue(ctx)
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticks:
				s.syncDue(ctx)
			}
		}
	}()
	return nil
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

// state answers the current config and its feeds' states.
func (s *server) state() (*config, map[string]*feedState) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg, s.feeds
}

// syncDue fetches every feed that is due, one at a time, and drops the
// answer built before, so the next one has what they hold.
func (s *server) syncDue(ctx context.Context) {
	cfg, feeds := s.state()
	if cfg == nil {
		return
	}
	for i := range cfg.Feeds {
		f := &cfg.Feeds[i]
		st := feeds[f.key()]
		if !st.due(s.now()) {
			continue
		}
		from, to := window(cfg, f, s.now())
		st.sync(ctx, s.http, f, from, to, s.now(), cfg.Interval)
		if ctx.Err() != nil {
			return
		}
	}
	s.mu.Lock()
	if s.cfg == cfg {
		s.last = nil
	}
	s.mu.Unlock()
	s.rounds.Add(1)
}

// window is the range of days a feed's events are read for, in its zone:
// from daysBack before today to daysAhead after it.
func window(cfg *config, f *feedConfig, now time.Time) (from, to time.Time) {
	n := now.In(f.loc)
	today := time.Date(n.Year(), n.Month(), n.Day(), 0, 0, 0, 0, f.loc)
	return today.AddDate(0, 0, -cfg.DaysBack), today.AddDate(0, 0, cfg.DaysAhead+1)
}

// ---- documents ----

// document is one catalog-source.v1 document.
type document struct {
	Location   string `json:"location"`
	Line       int    `json:"line"`
	Precedence string `json:"precedence"`
	UpdatedAt  string `json:"updatedAt,omitempty"`
	Document   any    `json:"document"`
}

type problem struct {
	Location string `json:"location"`
	Line     int    `json:"line"`
	Message  string `json:"message"`
}

// errNotRead is a source with a feed it has neither fetched nor tried to:
// catalog-source.v1 answers 503 until then, so the catalog does not take
// the schedule as missing while it loads.
var errNotRead = errors.New("not every calendar feed has been read yet")

// documents answers a Schedule for each feed with events, and what could not
// be read, building it again after each sync.
func (s *server) documents() (*answer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cfg == nil {
		return nil, errors.New("not configured yet")
	}
	if s.last != nil {
		return s.last, nil
	}
	docs, probs := []document{}, []problem{}
	for i := range s.cfg.Feeds {
		f := &s.cfg.Feeds[i]
		snap := s.feeds[f.key()].snapshot()
		if !snap.tried {
			return nil, errNotRead
		}
		if snap.err != "" {
			probs = append(probs, problem{f.location(), 0, snap.err})
		}
		if snap.cal == nil {
			continue
		}
		from, to := window(s.cfg, f, s.now())
		doc, msgs := buildDocument(f, snap, from, to)
		for _, m := range msgs {
			probs = append(probs, problem{f.location(), 0, m})
		}
		docs = append(docs, doc)
	}
	slices.SortFunc(docs, func(a, b document) int { return strings.Compare(a.Location, b.Location) })
	body, err := json.Marshal(map[string]any{"items": docs, "problems": probs})
	if err != nil {
		return nil, err
	}
	body = append(body, '\n')
	sum := sha256.Sum256(body)
	s.last = &answer{body: body, etag: `"` + hex.EncodeToString(sum[:16]) + `"`}
	return s.last, nil
}

// buildDocument makes a feed's Schedule entity from its events in [from, to),
// with the problems of reading them.
func buildDocument(f *feedConfig, snap feedSnapshot, from, to time.Time) (document, []string) {
	ps, msgs := periods(snap.cal, f.loc, from, to)
	meta := map[string]any{"name": f.Name, "annotations": map[string]string{managedByKey: managedBy}}
	if f.Namespace != "" {
		meta["namespace"] = f.Namespace
	}
	title, desc := f.Title, f.Description
	if title == "" {
		title = calText(snap.cal, "X-WR-CALNAME", 200)
	}
	if desc == "" {
		desc = calText(snap.cal, "X-WR-CALDESC", 1000)
	}
	if title != "" {
		meta["title"] = title
	}
	if desc != "" {
		meta["description"] = desc
	}
	spec := map[string]any{"owner": f.Owner, "timezone": f.Timezone, "periods": ps}
	if f.Type != "" {
		spec["type"] = f.Type
	}
	d := document{Location: f.location(), Precedence: precedence, Document: map[string]any{
		"apiVersion": "kigumi/v1", "kind": "Schedule", "metadata": meta, "spec": spec,
	}}
	if !snap.changedAt.IsZero() {
		d.UpdatedAt = snap.changedAt.UTC().Format(time.RFC3339)
	}
	return d, msgs
}

func (s *server) handleDocuments(w http.ResponseWriter, r *http.Request) {
	a, err := s.documents()
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "source_unavailable", err.Error())
		return
	}
	w.Header().Set("ETag", a.etag)
	if etagMatches(r.Header.Get("If-None-Match"), a.etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(a.body)
}

// etagMatches reports whether an If-None-Match header names etag.
func etagMatches(header, etag string) bool {
	for _, t := range strings.Split(header, ",") {
		if t = strings.TrimSpace(t); t == etag || t == "*" {
			return true
		}
	}
	return false
}

// handleHealth is 200 once every feed has been read or tried, whether or
// not it worked: a failure shows through documents, as a problem.
func (s *server) handleHealth(w http.ResponseWriter, r *http.Request) {
	configured, unread, failed, total, firstErr := s.feedsFetched()
	s.health.SetConfigured(configured)
	switch {
	case !configured:
		s.health.Remove("FeedsFetched")
	case unread > 0:
		s.health.SetStatus("FeedsFetched", health.Unknown, "Fetching", fmt.Sprintf("Fetching %d of %d calendar feeds for the first time", unread, total))
	case failed > 0:
		// It serves what it has, each failed feed a problem.
		s.health.Set("FeedsFetched", false, "FetchFailed", fmt.Sprintf("%d of %d calendar feeds failed to fetch: %s", failed, total, firstErr))
	default:
		s.health.Set("FeedsFetched", true, "Fetched", "")
	}
	s.health.Write(w)
}

// feedsFetched is how the feeds' latest fetches went.
func (s *server) feedsFetched() (configured bool, unread, failed, total int, firstErr string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cfg == nil {
		return false, 0, 0, 0, ""
	}
	for i := range s.cfg.Feeds {
		snap := s.feeds[s.cfg.Feeds[i].key()].snapshot()
		switch {
		case !snap.tried:
			unread++
		case snap.err != "":
			if failed++; firstErr == "" {
				firstErr = snap.err
			}
		}
	}
	return true, unread, failed, len(s.cfg.Feeds), firstErr
}

func (s *server) handleManifest(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.manifest())
}

// manifest is the plugin manifest core fetches from /_kigumi/manifest.
func (s *server) manifest() map[string]any {
	str := func(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }
	days := func(def int, desc string) map[string]any {
		return map[string]any{"type": "integer", "minimum": 0, "maximum": maxDays, "default": def, "description": desc}
	}
	return map[string]any{
		"apiVersion":  "kigumi/v1",
		"telemetry":   map[string]any{"metrics": map[string]any{}}, // the SDK's shared metrics only
		"name":        s.name,
		"version":     buildinfo.Version(),
		"description": "Catalog source: a Schedule entity for each iCalendar feed, from an HTTPS URL or a CalDAV calendar",
		"title":       "Calendar feeds",
		"provides":    []string{"catalog-source.v1"},
		"runtime":     map[string]any{"localFs": true},
		"configSchema": map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"properties": map[string]any{
				"interval":  map[string]any{"type": "string", "default": "1h", "description": "How often to fetch each feed, as a Go duration from 5m to 24h"},
				"daysBack":  days(defaultDaysBack, "How many days before today a feed's events are kept"),
				"daysAhead": days(defaultDaysAhead, "How many days after today a feed's events are kept; daysBack and daysAhead together are at most 731"),
				"feeds": map[string]any{
					"type":        "array",
					"maxItems":    maxFeeds,
					"default":     []any{},
					"description": "The calendars, each a Schedule entity",
					"items": map[string]any{
						"type":                 "object",
						"additionalProperties": false,
						"required":             []string{"name", "owner", "timezone"},
						"properties": map[string]any{
							"name":        str("The Schedule entity's name, such as jp-holidays"),
							"namespace":   str("Its namespace; default when unset"),
							"title":       str("The name to show; the calendar's own name (X-WR-CALNAME) when unset"),
							"description": str("What it is; the calendar's own description (X-WR-CALDESC) when unset"),
							"owner":       str("The group, or user:<name>, responsible for it"),
							"type":        str("The Schedule's type, such as holidays or maintenance"),
							"timezone":    str("The IANA time zone its all-day events, and times without a zone, are in"),
							"url":         str("The feed's address: https://, or webcal:// as calendar apps link feeds"),
							"urlFile":     str("A file holding the address, for one that is secret, such as a calendar's private address; read at each fetch"),
							"caldav": map[string]any{
								"type":                 "object",
								"additionalProperties": false,
								"required":             []string{"url"},
								"description":          "A CalDAV calendar to read instead of a feed",
								"properties": map[string]any{
									"url":          str("The calendar collection's address, such as https://dav.example.com/calendars/ops/holidays/"),
									"username":     str("The user to sign in as, with passwordFile"),
									"passwordFile": str("A file holding the password, read at each fetch"),
									"tokenFile":    str("A file holding a bearer token, read at each fetch, instead of username and passwordFile"),
								},
							},
						},
					},
				},
			},
		},
	}
}
