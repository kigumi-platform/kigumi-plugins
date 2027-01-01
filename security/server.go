package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/audit"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/buildinfo"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/facts"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/findings"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/permissions"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/route"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/running"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

// defaultPluginName is the plugin's name unless core configures another
// (KIGUMI_PLUGIN_NAME).
const (
	defaultPluginName = "security"
)

const maxBodyBytes = 1 << 20

type server struct {
	configured atomic.Bool       // it took a config from core
	health     health.Conditions // its answer to GET /_kigumi/health
	metrics    *securityMetrics  // see metrics.go
	name       string            // the configured plugin name
	token      [sha256.Size]byte // sha256 of the bearer token, compared in constant time
	catalog    *catalog.Client
	db         *store.DB
	api        *http.ServeMux
	now        func() time.Time
	tiers      *catalog.Cache[map[string]string] // of the Environments
	accepts    *catalog.Cache[*acceptances]
	audit      *audit.Recorder
	authz      *authz.Client
	outline    atomic.Pointer[catalog.Outline] // a large one, to ask whether it changed
	reading    chan struct{}                   // see heavy
	urgents    urgents

	lists      atomic.Pointer[lists] // never nil
	usedLists  map[string]int64      // their read_at in the database, -1 when off; only takeLists uses it
	listsTried atomic.Bool           // each was read, or failed to

	pending running.Hints
	events  *events.Publisher

	recMu   sync.Mutex
	records records // follow

	mu  sync.Mutex
	cfg *config
}

func newServer(token string, db *store.DB) *server {
	cfg, err := parseConfig([]byte("{}"))
	if err != nil {
		panic(err)
	}
	s := &server{name: defaultPluginName, token: sha256.Sum256([]byte(token)), cfg: cfg, db: db, now: time.Now, usedLists: map[string]int64{}, reading: make(chan struct{}, readAtOnce),
		catalog: &catalog.Client{Token: token, HTTP: &http.Client{Timeout: 10 * time.Second, Transport: logs.Transport(nil)}}}
	s.lists.Store(&lists{})
	s.tiers = &catalog.Cache[map[string]string]{What: "Environments", TTL: time.Minute, Now: func() time.Time { return s.now() }, Fetch: s.fetchTiers}
	s.accepts = &catalog.Cache[*acceptances]{What: "RiskAcceptances", TTL: acceptancesTTL, Now: func() time.Time { return s.now() }, Fetch: s.fetchAcceptances}
	s.audit = audit.New("", token)
	s.authz = &authz.Client{Token: token, HTTP: s.catalog.HTTP}
	s.health.SetSeverity(condLists, health.SeverityWarning)
	s.health.SetSeverity(condSources, health.SeverityWarning)
	s.health.ReadyWhen(health.Configured)
	s.api = http.NewServeMux()
	s.api.HandleFunc("GET /_kigumi/manifest", s.handleManifest)
	s.api.HandleFunc("GET /_kigumi/health", s.handleHealth)
	s.initMetrics()
	s.api.HandleFunc("PUT /_kigumi/config", health.TakeConfig(s.handleConfig))
	s.api.HandleFunc("GET /_kigumi/cap/entity-validator.v1/kinds", s.handleValidatedKinds)
	s.api.HandleFunc("POST /_kigumi/cap/entity-validator.v1/validate", s.handleValidate)
	(&facts.Source{Facts: offeredFacts, Read: s.readFacts}).Routes(s.api)
	s.api.HandleFunc("GET /_kigumi/cap/"+uiCapability+"/extensions", s.handleExtensions)
	s.api.HandleFunc("GET /_kigumi/cap/"+uiCapability+"/presence", s.handlePresence)
	s.api.HandleFunc("GET /_kigumi/cap/"+badgeCapability+"/badges", s.handleBadges)
	s.api.HandleFunc("GET /_kigumi/cap/"+calendarCapability+"/events", s.handleCalendarEvents)
	s.api.HandleFunc("/", s.serveUI)
	s.api.HandleFunc("/_kigumi/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "no such endpoint")
	})
	return s
}

// setCore points the plugin at core.
func (s *server) setCore(url string) {
	s.catalog.Core = url
	s.audit, s.authz.Core = audit.New(url, s.catalog.Token), url
}

// run does the plugin's work besides answering until ctx ends.
func (s *server) run(ctx context.Context) {
	var wg sync.WaitGroup
	if s.catalog.Core != "" {
		w := catalog.NewWatcher(s.catalog.Core, s.catalog.Token, catalog.WatcherOptions{})
		s.tiers.Watch(w, "environment")
		s.accepts.Watch(w, acceptanceKind)
		s.events = events.NewPublisher(s.catalog.Core, s.catalog.Token)
		s.hear(ctx, w, &wg)
		wg.Go(func() { s.events.Run(ctx) })
		wg.Go(func() { w.Run(ctx) })
		wg.Go(func() { s.db.Lead(ctx, "results", s.lead) })
		wg.Go(func() { s.db.Lead(ctx, "notices", (&teller{s: s}).run) }) // apart, so that a slow notify.v1 holds up no result
	}
	for _, name := range listNames {
		wg.Go(func() { s.db.Lead(ctx, "list-"+name, func(ctx context.Context) { s.refreshList(ctx, name) }) })
	}
	wg.Go(func() {
		for ctx.Err() == nil {
			if s.configured.Load() {
				s.takeLists(ctx)
			}
			wait := stepEvery
			if !s.listsTried.Load() {
				wait = time.Second
			}
			select {
			case <-ctx.Done():
			case <-time.After(wait):
			}
		}
	})
	wg.Wait()
}

// fetchTiers reads which tier each Environment has.
func (s *server) fetchTiers(ctx context.Context) (map[string]string, bool, error) {
	out := map[string]string{}
	complete, err := s.catalog.List(ctx, catalog.Query{Kind: "environment"}, "", func(b json.RawMessage) {
		var e struct {
			Metadata struct {
				Name      string `json:"name"`
				Namespace string `json:"namespace"`
			} `json:"metadata"`
			Spec struct {
				Tier any `json:"tier"`
			} `json:"spec"`
		}
		if json.Unmarshal(b, &e) != nil {
			return
		}
		// Another tier than kigumi's own is none, which counts as production.
		if t, ok := e.Spec.Tier.(string); ok && slices.Contains(catalogspec.Tiers, t) {
			out[strings.ToLower("environment:"+e.Metadata.Namespace+"/"+e.Metadata.Name)] = t
		}
	})
	if err != nil {
		return nil, false, err
	}
	return out, complete, nil
}

// ServeHTTP checks the bearer token on every request before routing.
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

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, code int, errCode, msg string) {
	writeJSON(w, code, map[string]any{"error": map[string]string{"code": errCode, "message": msg}})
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
	slog.Info("configured", "kev", c.KEV.Source, "epss", c.EPSS.Source)
	s.configured.Store(true)
	return nil
}

func (s *server) config() *config {
	s.mu.Lock()
	defer s.mu.Unlock()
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
	w.WriteHeader(http.StatusNoContent)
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
	object := func(d string, props map[string]any) map[string]any {
		return map[string]any{"type": "object", "additionalProperties": false, "description": d, "properties": props}
	}
	list := func(what, public string) map[string]any {
		return object("Where "+what+" comes from", map[string]any{
			"source": map[string]any{"type": "string", "enum": []string{sourceURL, sourceFile, sourceOff}, "description": "url (the default), file, or off to do without"},
			"url": object("For the source url", map[string]any{
				"address": map[string]any{"type": "string", "pattern": "^https://", "description": "Where to download it, " + public + " unless you have a mirror"},
				"caFile":  map[string]any{"type": "string", "minLength": 1, "description": "A PEM file of the certificate authorities the address is trusted by, besides the system's"},
			}),
			"file": object("For the source file", map[string]any{
				"path": map[string]any{"type": "string", "minLength": 1, "description": "A file with the same content, such as one a job downloads"},
			}),
		})
	}
	days := func(most int, d string) map[string]any {
		return map[string]any{"type": "integer", "minimum": 1, "maximum": most, "description": d}
	}
	text := func(d string) map[string]any { return map[string]any{"type": "string", "description": d} }
	event := func(what, activity, description string, more map[string]any) map[string]any {
		data := map[string]any{
			"problem":  text("The CVE, or the id of a tool's rule."),
			"decision": text("acceptRisk, notAffected or falsePositive."),
			"owner":    text("Who answers for it."),
			"entities": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "What it is for, up to 100 of them."},
			"total":    map[string]any{"type": "integer", "description": "How many it is for."},
			"until":    text("The last day it counts. Left out when it has none."),
			"link":     text("The page it links to."),
		}
		maps.Copy(data, more)
		return map[string]any{"type": s.auditType(what), "class": "api_activity", "severity": "medium", "activity": activity, "resource": "catalog-entity",
			"schema": map[string]any{"type": "object", "additionalProperties": false, "properties": data}, "description": description}
	}
	return map[string]any{
		"audit": map[string]any{"types": []map[string]any{
			event(typeAccepted, "create", "A RiskAcceptance began to count.", nil),
			event(typeChanged, "update", "A RiskAcceptance, or what it is for, changed.", nil),
			event(typeEnded, "delete", "A RiskAcceptance no longer counts.", map[string]any{"why": text("expired, removed, or invalid when it can't be applied any more.")}),
		}},
		"apiVersion":  "kigumi/v1",
		"telemetry":   map[string]any{"metrics": map[string]any{"prefix": metrics.Prefix(defaultPluginName)}},
		"name":        s.name,
		"version":     buildinfo.Version(),
		"title":       "Security",
		"description": "Tells which security problems to fix first in what each team runs, and by when, from what scanners and other tools found",
		"provides":    []string{validatorCapability, facts.Capability, uiCapability, badgeCapability, calendarCapability},
		"badges":      []map[string]string{{"id": badgeID, "scope": "entity", "title": "Security problems to fix now, or late"}},
		"mount":       defaultPrefix,
		"ui":          map[string]any{"entry": "/", "nav": map[string]any{"label": "Security", "icon": "shield", "order": 42}},
		"public":      []string{"/assets/"}, // the card's module, which the catalog loads without a session
		"api":         map[string]any{"openapi": "/openapi.yml"},
		"requires":    []string{"catalog.v1"},
		"permissions": []map[string]any{
			{"name": s.permRead(), "resource": "catalog-entity", "description": "See the security problems of an entity"},
			{"name": s.permImages(), "description": "List all images that run, such as for a job that scans them"},
		},
		"optional":      []string{"permission.v1", running.Deployments, running.Registry, findings.Capability, notifyCapability},
		"whenDown":      map[string]string{"catalog.v1": "stale", "permission.v1": "refuse", running.Deployments: "stale", running.Registry: "stale", findings.Capability: "stale", notifyCapability: "hide"},
		"notifications": topics,
		"delegation":    map[string][]string{"catalog.v1": {permissions.CatalogEntityRead}, running.Deployments: {}, running.Registry: {}, findings.Capability: {}},
		"database":      true,
		"events":        map[string]any{"subscribes": []string{catalog.EntityChanged, running.DeploymentChanged, running.ImagePushed, findings.Changed}, "provides": []string{facts.Changed}},
		"configSchema": object("", map[string]any{
			"globalNamespaces": map[string]any{"type": "array", "maxItems": maxGlobal, "items": map[string]any{"type": "string", "pattern": namespaceRE.String()},
				"description": "Namespaces whose RiskAcceptances can be for anything, and at any level. Let only the people who run kigumi write there; default is refused"},
			"acceptance": object("Which decisions about problems count", map[string]any{
				"maxDays": object("For how many days a risk can be accepted at most, by how urgent the problem is", map[string]any{
					"fixNow":  days(maxAcceptFor, "At Fix now; unset, 14"),
					"fixSoon": days(maxAcceptFor, "At Fix soon; unset, 90"),
					"plan":    days(maxAcceptFor, "At Plan; unset, 365"),
					"later":   days(maxAcceptFor, "At Later; unset, 365"),
				}),
				"platformOnly":    map[string]any{"type": "array", "uniqueItems": true, "items": map[string]any{"type": "string", "enum": levelNames[:]}, "description": "At which levels only RiskAcceptances in globalNamespaces count; unset, only fixNow. Empty for none"},
				"fromTools":       map[string]any{"type": "boolean", "description": "Whether what somebody decided in the tool that found a problem counts; unset, true"},
				"fromToolsFixNow": map[string]any{"type": "boolean", "description": "Whether it also counts for what is Fix now; unset, false, since nobody has to review it"},
			}),
			listKEV:      list("CISA's list of vulnerabilities that are known to be attacked", publicKEV),
			listEPSS:     list("FIRST's list of how likely each vulnerability is to be attacked", publicEPSS),
			"scanWithin": days(maxScanWithin, "For how many days a scan counts; after that the image counts as not scanned"),
			"maxAgeDays": days(maxMaxAgeDays, "For how many days what a service runs counts as known when its deployments can't be read any more"),
			"levels": object("What makes a problem urgent", map[string]any{
				"fixSoon": object("What has to be fixed soon in production", map[string]any{
					"likely":     map[string]any{"type": "number", "exclusiveMinimum": 0, "maximum": 1, "description": "From which EPSS score on; unset, 0.1: a chance of 10% to be attacked within 30 days"},
					"severities": map[string]any{"type": "array", "uniqueItems": true, "items": map[string]any{"type": "string", "enum": findings.Severities}, "description": "Which severities; unset, only critical. Empty for none"},
				}),
			}),
			"fixWithin": object("How many days there are to fix a problem", map[string]any{
				"fixNow":  days(maxFixWithin, "For Fix now; unset, 7"),
				"fixSoon": days(maxFixWithin, "For Fix soon; unset, 30"),
				"plan":    days(maxFixWithin, "For Plan; unset, 90"),
			}),
			"notify": object("What teams are told about their security problems", map[string]any{
				"topics": map[string]any{"type": "array", "uniqueItems": true, "items": map[string]any{"type": "string", "enum": topicIDs()}, "description": "The topics to send; unset, all. Empty for none"},
			}),
		}),
	}
}
