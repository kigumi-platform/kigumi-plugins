package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/identity"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/permissions"
	namedroute "kigumi.sadman.xyz/kigumi-plugins/sdk/go/route"
	openapiroute "kigumi.sadman.xyz/kigumi-plugins/sdk/go/route/openapi"
)

// defaultPluginName is the plugin's name unless core configures another
// (KIGUMI_PLUGIN_NAME).
const defaultPluginName = "notifications"

const (
	pluginVersion = "0.1.0"
	defaultMount  = "/notifications"
	maxBodyBytes  = 64 << 10

	defaultRetentionDays  = 90
	defaultMaxPerUser     = 500
	defaultMaxRecipients  = 1000
	defaultSendsPerMinute = 60
	defaultAttempts       = 8
	defaultMaxDeliveries  = 10000
	defaultSilenceHistory = 7
	maxDays               = 366

	// expireEvery is how often notifications older than retentionDays are
	// forgotten.
	expireEvery = time.Hour
	day         = 24 * time.Hour
)

type config struct {
	RetentionDays  int
	MaxPerUser     int
	MaxRecipients  int
	SendsPerMinute int
	// DeliveryAttempts is how often a delivery on a channel other than the
	// inbox is tried before it fails.
	DeliveryAttempts int
	MaxDeliveries    int
	// SilenceHistoryDays is how long an ended silence stays listed, for
	// looking back; the audit log keeps every one.
	SilenceHistoryDays int
	// GroupDefaults are the routing of a group without a NotificationPolicy.
	GroupDefaults groupDefaults
	// PersonalEmail is whether a person's own email gets what names them,
	// on topics they have not chosen for.
	PersonalEmail bool
	// PlatformHealth routes plugins' and core's problems (platformhealth.go).
	PlatformHealth platformHealth
}

type server struct {
	configured atomic.Bool       // it took a config from core
	health     health.Conditions // its answer to GET /_kigumi/health
	metrics    *hubMetrics       // see metrics.go

	name  string // the configured plugin name
	token [sha256.Size]byte
	store *store
	// events tells core's event hub whose inbox changed, so their
	// browsers ask for it at once.
	events *events.Publisher
	// status reports what the hub observes about policies and schedules;
	// nil without core (see status.go).
	status   *catalog.StatusReporter
	verifier *identity.Verifier
	core     string // core's local URL
	coreTok  string // the plugin's token, for calls to core
	client   *http.Client
	now      func() time.Time
	started  time.Time // until catalogWait after it, sends wait for a complete catalog
	mux      *http.ServeMux
	topics   *topicCache
	limiter  *limiter

	silences   *silences
	healthW    *healthWatch
	prefs      *jsonMap[prefs]
	catalog    *catalog.Client
	policies   *policyCache
	schedules  *scheduleCache
	deliveries *deliveryLog
	channels   *channelCache
	people     *peopleCache
	zones      *zoneCache
	authz      *authz.Client
	baseURL    string // core's public URL, for links in other channels

	mu  sync.RWMutex
	cfg *config
}

// newServer opens the inboxes in dataDir. core is core's local URL, for
// its identity keys, the topics and the catalog.
func newServer(name, token, dataDir, core, baseURL string) (*server, error) {
	st, err := openStore(dataDir)
	if err != nil {
		return nil, err
	}
	sil, err := openSilences(dataDir)
	if err != nil {
		return nil, err
	}
	pr, err := openJSONMap[prefs](dataDir, prefsFileName)
	if err != nil {
		return nil, err
	}
	dl, err := openDeliveries(dataDir)
	if err != nil {
		return nil, err
	}
	core = strings.TrimRight(core, "/")
	client := &http.Client{Timeout: 5 * time.Second, Transport: logs.Transport(nil)}
	s := &server{
		name:     name,
		token:    sha256.Sum256([]byte(token)),
		store:    st,
		events:   events.NewPublisher(core, token),
		verifier: identity.NewVerifier(core, name, client),
		core:     core,
		coreTok:  token,
		client:   client,
		now:      time.Now,
		started:  time.Now(),
		cfg:      defaultConfig(),

		silences:   sil,
		prefs:      pr,
		deliveries: dl,
		authz:      &authz.Client{Core: core, Token: token, HTTP: client},
		baseURL:    strings.TrimRight(baseURL, "/"),
	}
	s.channels = &channelCache{s: s}
	s.catalog = &catalog.Client{Core: core, Token: token, HTTP: client}
	s.policies = newPolicyCache(s)
	s.schedules = newScheduleCache(s)
	s.people = &peopleCache{s: s}
	s.zones = &zoneCache{s: s}
	s.topics = &topicCache{s: s}
	// Telling of others' health is for admins: it gates no traffic.
	s.health.ReadyWhen(health.Configured)
	if s.healthW, err = openHealthWatch(s, dataDir); err != nil {
		return nil, err
	}
	s.limiter = &limiter{buckets: map[string]*bucket{}}
	s.mux = http.NewServeMux()
	s.mux.HandleFunc("GET /_kigumi/manifest", s.handleManifest)
	s.mux.HandleFunc("GET /_kigumi/health", s.handleHealth)
	s.initMetrics()
	s.mux.HandleFunc("PUT /_kigumi/config", s.handleConfig)
	s.mux.HandleFunc("POST "+sendPath, s.handleSend)
	s.mux.HandleFunc("GET "+inboxPath, s.handleInbox)
	s.mux.HandleFunc("GET /_kigumi/cap/"+badgeCapability+"/badges", s.handleBadges)
	s.mux.HandleFunc("POST "+inboxReadPath, s.handleInboxRead)
	s.mux.HandleFunc("POST "+inboxDismissPath, s.handleInboxDismiss)
	s.mux.HandleFunc("GET "+validatePath+"/kinds", s.handleValidatedKinds)
	s.mux.HandleFunc("POST "+validatePath+"/validate", s.handleValidate)
	s.mux.HandleFunc("GET "+calendarEventsPath, s.handleCalendarEvents)
	s.mux.HandleFunc("/", s.serveUI)
	st.onChange = s.inboxesChanged
	return s, nil
}

// inboxChanged is the event type that says a user's inbox changed.
func (s *server) inboxChanged() string { return s.name + ".inbox.changed.v1" }

// inboxesChanged publishes, for each of users, that their inbox changed,
// addressed to them alone: their browsers ask for the inbox, which says
// what. It never blocks, as the store calls it holding its lock.
func (s *server) inboxesChanged(users ...string) {
	evs := make([]events.Event, len(users))
	for i, u := range users {
		evs[i] = events.Event{Type: s.inboxChanged(), Subject: u, To: []string{u}}
	}
	s.events.Publish(evs...)
}

// ServeHTTP checks the bearer token on every request before routing.
func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !s.tokenOK(r) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeError(w, http.StatusUnauthorized, "unauthorized", "missing or invalid plugin token")
		return
	}
	namedroute.Hand(s.mux, apiRoutes, mountPrefix).ServeHTTP(w, r)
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

// writeJSON writes v; answers are not kept unless the handler set a
// Cache-Control of its own.
func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	if w.Header().Get("Cache-Control") == "" {
		w.Header().Set("Cache-Control", "no-store")
	}
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, code int, errCode, msg string) {
	writeJSON(w, code, map[string]any{"error": map[string]string{"code": errCode, "message": msg}})
}

// ---- config ----

func parseConfig(raw []byte) (*config, error) {
	var in struct {
		RetentionDays    *int `json:"retentionDays"`
		MaxPerUser       *int `json:"maxPerUser"`
		MaxRecipients    *int `json:"maxRecipients"`
		SendsPerMinute   *int `json:"sendsPerMinute"`
		DeliveryAttempts *int `json:"deliveryAttempts"`
		MaxDeliveries    *int `json:"maxDeliveries"`
		SilenceHistory   *int `json:"silenceHistoryDays"`
		GroupDefaults    *struct {
			Inbox       *bool   `json:"inbox"`
			MinSeverity *string `json:"minSeverity"`
			Email       *bool   `json:"email"`
		} `json:"groupDefaults"`
		PersonalEmail  *bool           `json:"personalEmail"`
		PlatformHealth json.RawMessage `json:"platformHealth"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}
	if dec.More() {
		return nil, errors.New("invalid config: trailing data")
	}
	c := defaultConfig()
	for _, o := range []struct {
		v        *int
		to       *int
		name     string
		min, max int
	}{
		{in.RetentionDays, &c.RetentionDays, "retentionDays", 1, maxDays},
		{in.MaxPerUser, &c.MaxPerUser, "maxPerUser", 10, 5000},
		{in.MaxRecipients, &c.MaxRecipients, "maxRecipients", 1, 10000},
		{in.SendsPerMinute, &c.SendsPerMinute, "sendsPerMinute", 1, 6000},
		{in.DeliveryAttempts, &c.DeliveryAttempts, "deliveryAttempts", 1, 20},
		{in.MaxDeliveries, &c.MaxDeliveries, "maxDeliveries", 100, 100000},
		{in.SilenceHistory, &c.SilenceHistoryDays, "silenceHistoryDays", 1, maxDays},
	} {
		if o.v == nil {
			continue
		}
		if *o.v < o.min || *o.v > o.max {
			return nil, fmt.Errorf("invalid %s %d: want %d to %d", o.name, *o.v, o.min, o.max)
		}
		*o.to = *o.v
	}
	if d := in.GroupDefaults; d != nil {
		g := &c.GroupDefaults
		if d.Inbox != nil {
			g.Inbox = *d.Inbox
		}
		if d.MinSeverity != nil {
			g.MinSeverity = *d.MinSeverity
		}
		if d.Email != nil {
			g.Email = *d.Email
		}
		if !slices.Contains(severities, g.MinSeverity) {
			return nil, errors.New("invalid groupDefaults: minSeverity is info, warning or danger")
		}
	}
	if in.PersonalEmail != nil {
		c.PersonalEmail = *in.PersonalEmail
	}
	ph, err := parsePlatformHealth(in.PlatformHealth)
	if err != nil {
		return nil, err
	}
	c.PlatformHealth = ph
	return c, nil
}

func defaultConfig() *config {
	return &config{RetentionDays: defaultRetentionDays, MaxPerUser: defaultMaxPerUser, MaxRecipients: defaultMaxRecipients,
		SendsPerMinute: defaultSendsPerMinute, DeliveryAttempts: defaultAttempts, MaxDeliveries: defaultMaxDeliveries, SilenceHistoryDays: defaultSilenceHistory,
		GroupDefaults:  groupDefaults{Inbox: true, MinSeverity: "info"},
		PlatformHealth: platformHealth{Delay: defaultHealthDelay, RemindEvery: defaultHealthRemind}}
}

// applyConfig validates raw and makes it current; an invalid one changes
// nothing.
func (s *server) applyConfig(raw []byte) error {
	c, err := parseConfig(raw)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.cfg = c
	s.mu.Unlock()
	return nil
}

func (s *server) config() *config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg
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
		"telemetry":   map[string]any{"metrics": map[string]any{"prefix": metrics.Prefix(defaultPluginName)}},
		"name":        s.name,
		"version":     pluginVersion,
		"description": "Notifications: other plugins send people notifications, and each person's inbox keeps them",
		"title":       "Notifications",
		"provides":    []string{"notify.v1", "inbox.v1", validatorCapability, calendarCapability, badgeCapability},
		"badges":      []map[string]string{{"id": unreadBadgeID, "scope": "global", "title": "Unread notifications"}},
		// The catalog says who is in a group and their addresses; channel
		// plugins deliver other than to the inbox.
		"optional": []string{"catalog.v1", "entity-status.v1", "notify-channel.v1", "permission.v1"},
		// What it may make the provider do when it calls for a person; core
		// withholds the contracts' other permissions.
		"delegation":  map[string][]string{"catalog.v1": {permissions.CatalogEntityRead}},
		"permissions": s.permissionList(),
		"mount":       defaultMount,
		// The hub's own topic, sent as any other.
		"notifications": []map[string]any{{"id": topicSilenceMade.ID, "title": topicSilenceMade.Title, "description": topicSilenceMade.Description},
			{"id": topicPlatformHealth.ID, "title": topicPlatformHealth.Title, "description": topicPlatformHealth.Description}},
		"events": map[string]any{"publishes": []map[string]any{{
			"type": s.inboxChanged(), "visibility": "browser",
			"description": "A user's inbox changed: a notification arrived, was read, dismissed or expired. Browsers ask for the inbox again",
		}}, "subscribes": []string{catalog.EntityChanged}},
		"ui": map[string]any{
			"entry": "/",
			"menu": []map[string]any{
				{"label": "Notifications", "path": "/", "icon": "bell", "order": 40},
				// Administration, for those who may see any of everyone's.
				{"label": "Notifications", "path": "/admin/deliveries", "section": "admin", "icon": "bell", "order": 40, "anyPermission": s.adminPermissions()},
			},
			// The bell: shells that know inbox.v1 draw the latest
			// notifications under it, others link to the page.
			"header": []map[string]any{{"id": "inbox", "label": "Notifications", "path": "/", "icon": "bell", "panel": "inbox.v1", "badge": unreadBadgeID}},
		},
		"api": map[string]any{"openapi": "/openapi.yml"},
		"configSchema": map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"properties": map[string]any{
				"retentionDays": map[string]any{"type": "integer", "minimum": 1, "maximum": maxDays, "default": defaultRetentionDays,
					"description": "How many days a notification stays in an inbox, read or not"},
				"silenceHistoryDays": map[string]any{"type": "integer", "minimum": 1, "maximum": maxDays, "default": defaultSilenceHistory,
					"description": "How many days an ended silence stays listed, to look back on; the audit log keeps every one"},
				"maxPerUser": map[string]any{"type": "integer", "minimum": 10, "maximum": 5000, "default": defaultMaxPerUser,
					"description": "How many notifications one inbox keeps; the oldest go first"},
				"maxRecipients": map[string]any{"type": "integer", "minimum": 1, "maximum": 10000, "default": defaultMaxRecipients,
					"description": "How many people one notification may go to, once groups are counted by their members"},
				"sendsPerMinute": map[string]any{"type": "integer", "minimum": 1, "maximum": 6000, "default": defaultSendsPerMinute,
					"description": "How many notifications each plugin may send a minute, in bursts of as many"},
				"deliveryAttempts": map[string]any{"type": "integer", "minimum": 1, "maximum": 20, "default": defaultAttempts,
					"description": "How often a delivery on email, a webhook or another channel is tried before it fails, waiting twice as long each time from 30 seconds up to an hour"},
				"groupDefaults": map[string]any{
					"type": "object", "additionalProperties": false,
					"description": "The routing of a group without a NotificationPolicy in the catalog; a policy replaces it whole",
					"properties": map[string]any{
						"inbox":       map[string]any{"type": "boolean", "default": true, "description": "Members get it in their inboxes"},
						"minSeverity": map[string]any{"type": "string", "enum": severities, "default": "info", "description": "What is less severe is left out"},
						"email":       map[string]any{"type": "boolean", "default": false, "description": "It goes once to the group's own address (profile.email)"},
					},
				},
				"personalEmail": map[string]any{"type": "boolean", "default": false,
					"description": "A person's own email gets what is sent to them by name, on topics they have not chosen for; they can turn it off per topic"},
				"maxDeliveries": map[string]any{"type": "integer", "minimum": 100, "maximum": 100000, "default": defaultMaxDeliveries,
					"description": "How many deliveries the delivery record keeps, the oldest finished ones going first; each is kept retentionDays at most"},
				"platformHealth": map[string]any{
					"type": "object", "additionalProperties": false,
					"description": "Tells groups when a plugin or core has a problem, and when it is well again; off without routes",
					"properties": map[string]any{
						"routes": map[string]any{"type": "array", "maxItems": maxHealthRoutes,
							"description": "Who is told of what: each route sends the problems it matches to its users and groups",
							"items": map[string]any{"type": "object", "additionalProperties": false, "required": []string{"to"},
								"properties": map[string]any{
									"plugins":     map[string]any{"type": "array", "maxItems": maxHealthGlobs, "items": map[string]any{"type": "string"}, "description": "Globs of plugin names, core for core's own; none is every one"},
									"conditions":  map[string]any{"type": "array", "maxItems": maxHealthGlobs, "items": map[string]any{"type": "string"}, "description": "Globs of condition types, Healthy for a plugin core does not see ready; none is every one"},
									"minSeverity": map[string]any{"type": "string", "enum": []string{"warning", "danger"}, "default": "warning", "description": "Leave out what is less severe"},
									"to":          map[string]any{"type": "array", "minItems": 1, "maxItems": maxTo, "items": map[string]any{"type": "string"}, "description": "User and group refs, such as group:default/admins"},
								}}},
						"delay":       map[string]any{"type": "string", "default": "2m", "description": "How long a problem lasts before it is told, and how long it is gone before that is told; 0s to 1h"},
						"remindEvery": map[string]any{"type": "string", "default": "4h", "description": "How often a problem that lasts is told again; 0s never; up to 168h"},
					},
				},
			},
		},
	}
}

// areas are what administrators see and change of everyone's, each with
// a <plugin>.admin.<area>.read and a <plugin>.admin.<area>.manage
// permission; manage includes read.
var areas = []struct{ id, read, manage string }{
	{"deliveries", "See every delivery, not only your own and your groups'", "Try anyone's failed delivery again"},
	{"silences", "See everyone's silences", "Make silences for everyone, any group or any person, and end anyone's"},
}

// myGroupsPermission lets members make silences for their own groups and
// see what went to them; the admin permissions are for everyone's. A
// group's routing is its NotificationPolicy's, changed in the catalog.
func (s *server) myGroupsPermission() string { return s.name + ".groups.manage" }

// adminPermission names an area's read or manage permission.
func (s *server) adminPermission(area, verb string) string {
	return s.name + ".admin." + area + "." + verb
}

// adminPermissions are every area's read and manage permissions.
func (s *server) adminPermissions() []string {
	out := []string{}
	for _, a := range areas {
		out = append(out, s.adminPermission(a.id, "read"), s.adminPermission(a.id, "manage"))
	}
	return out
}

func (s *server) permissionList() []map[string]any {
	out := []map[string]any{{"name": s.myGroupsPermission(),
		"description": "Make silences for groups you are in and see what went to them; without a permission plugin every member may"}}
	for _, a := range areas {
		out = append(out,
			map[string]any{"name": s.adminPermission(a.id, "read"), "description": a.read},
			map[string]any{"name": s.adminPermission(a.id, "manage"), "description": a.manage + "; includes read",
				"implies": []string{s.adminPermission(a.id, "read")}})
	}
	return out
}

// pruneSilences forgets silences ended more than silenceHistoryDays ago.
func (s *server) pruneSilences() error {
	return s.silences.prune(s.now().Add(-time.Duration(s.config().SilenceHistoryDays) * day))
}

// run forgets notifications and deliveries older than retentionDays, and
// silences ended more than silenceHistoryDays ago, every interval until ctx ends.
func (s *server) run(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		cut := s.now().Add(-time.Duration(s.config().RetentionDays) * day)
		if err := s.store.expire(cut); err != nil {
			slog.Error("cannot save the inboxes after forgetting old notifications", "err", err)
		}
		if err := s.deliveries.expire(cut); err != nil {
			slog.Error("cannot save the delivery record", "err", err)
		}
		if err := s.pruneSilences(); err != nil {
			slog.Error("cannot save the silences", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// coreGet fetches path from core, as the plugin, into v. It answers the
// status core gave when it is not 200.
func (s *server) coreGet(ctx context.Context, path string, v any) (int, error) {
	return s.coreGetAs(ctx, path, "", v)
}

// coreGetAs is coreGet for the person whose identity raw is, so the
// provider answers what they may see; as the plugin when raw is "".
func (s *server) coreGetAs(ctx context.Context, path, raw string, v any) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.core+path, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+s.coreTok)
	if raw != "" {
		req.Header.Set(identity.Header, raw)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error struct{ Code string } `json:"error"`
		}
		json.NewDecoder(io.LimitReader(resp.Body, maxBodyBytes)).Decode(&e)
		return resp.StatusCode, &coreError{path, resp.StatusCode, e.Error.Code}
	}
	return resp.StatusCode, json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(v)
}

// coreError is a call to core that did not answer 200.
type coreError struct {
	path   string
	status int
	code   string
}

func (e *coreError) Error() string {
	return fmt.Sprintf("GET %s: status %d %s", e.path, e.status, e.code)
}

// apiRoutes names the API's requests for core's metrics, by the API
// document's paths.
var apiRoutes = openapiroute.MustPaths(openapiDoc)
