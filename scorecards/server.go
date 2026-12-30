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
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/audit"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/buildinfo"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/celx"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/facts"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/permissions"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/route"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/timezone"
)

// defaultPluginName is the plugin's name unless core configures another
// (KIGUMI_PLUGIN_NAME).
const defaultPluginName = "scorecards"

const (
	capability          = "scorecard.v1"
	validatorCapability = "entity-validator.v1"
	maxBodyBytes        = 1 << 20
	maxValidateBody     = 32 << 20
	maxGlobal           = 50
	catalogTTL          = 10 * time.Second
)

var namespaceRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9._-]{0,62}[a-z0-9])?$`)

// config is the platform's: whose scorecards are for every namespace, and
// the levels of a scorecard that names none.
type config struct {
	GlobalNamespaces []string
	DefaultScale     *scaleRef // nil: defaultPreset
	// Days before a goal's date and an exemption's last day on which owners
	// are told.
	goalDays, exemptionDays []int
}

type server struct {
	configured atomic.Bool       // it took a config from core
	health     health.Conditions // its answer to GET /_kigumi/health
	metrics    *scMetrics        // see metrics.go
	name       string            // the configured plugin name
	token      [sha256.Size]byte // sha256 of the bearer token, compared in constant time
	catalog    *catalog.Client
	rec        *records
	pending    pending                         // see engine.go
	boards     boards                          // see overview.go
	outline    atomic.Pointer[catalog.Outline] // the last big one, to ask whether it changed
	authz      *authz.Client
	audit      *audit.Recorder
	events     *events.Publisher
	api        *http.ServeMux
	now        func() time.Time // in kigumi's time zone, whose days dates mean
	sets       *catalog.Cache[*set]
	registry   *catalog.Cache[*registry]
	envs       *catalog.Cache[map[string]tier]
	hierarchy  *catalog.Cache[*catalog.Hierarchy]

	// What the caches' fetches keep for the next, one at a time each.
	lastFacts    map[string][]facts.Fact
	keptFacts    map[string][]facts.Fact // as the records have them
	lastRegistry *registry
	last         *catalog.Hierarchy

	mu  sync.Mutex
	cfg *config
}

func newServer(token string, db *store.DB) *server {
	zone := timezone.Org()
	s := &server{name: defaultPluginName, token: sha256.Sum256([]byte(token)), cfg: &config{goalDays: defaultDays, exemptionDays: defaultDays}, rec: &records{db},
		now:     func() time.Time { return time.Now().In(zone) },
		catalog: &catalog.Client{Token: token, HTTP: &http.Client{Timeout: 10 * time.Second, Transport: logs.Transport(nil)}}}
	s.authz = &authz.Client{Token: token, HTTP: s.catalog.HTTP}
	s.audit = audit.New("", token, audit.WithHTTP(s.catalog.HTTP))
	now := func() time.Time { return s.now() }
	s.sets = &catalog.Cache[*set]{What: "scorecards", TTL: catalogTTL, Now: now, Fetch: s.fetchSet}
	s.registry = &catalog.Cache[*registry]{What: "the facts plugins offer", TTL: factsTTL, Now: now, Fetch: s.fetchRegistry}
	s.envs = &catalog.Cache[map[string]tier]{What: "Environments", TTL: catalogTTL, Now: now, Fetch: s.fetchEnvironments}
	s.hierarchy = &catalog.Cache[*catalog.Hierarchy]{What: "the hierarchy", TTL: catalogTTL, Now: now, Fetch: s.fetchHierarchy}
	s.watchHealth()
	s.api = http.NewServeMux()
	s.api.HandleFunc("GET /_kigumi/manifest", s.handleManifest)
	s.api.HandleFunc("GET /_kigumi/health", s.handleHealth)
	s.initMetrics()
	s.api.HandleFunc("PUT /_kigumi/config", health.TakeConfig(s.handleConfig))
	s.api.HandleFunc("GET /_kigumi/cap/scorecard.v1/scorecards", s.handleScorecards)
	s.api.HandleFunc("GET /_kigumi/cap/scorecard.v1/entities/{kind}/{namespace}/{name}/results", s.handleResults)
	s.api.HandleFunc("GET /_kigumi/cap/scorecard.v1/entities/{kind}/{namespace}/{name}/changes", s.handleChanges)
	s.api.HandleFunc("GET /_kigumi/cap/entity-validator.v1/kinds", s.handleValidatedKinds)
	s.api.HandleFunc("POST /_kigumi/cap/entity-validator.v1/validate", s.handleValidate)
	s.api.HandleFunc("GET /_kigumi/cap/"+uiCapability+"/extensions", s.handleExtensions)
	s.api.HandleFunc("GET /_kigumi/cap/"+uiCapability+"/presence", s.handlePresence)
	s.api.HandleFunc("GET /_kigumi/cap/"+badgeCapability+"/badges", s.handleBadges)
	s.api.HandleFunc("/", s.serveUI)
	s.api.HandleFunc("/_kigumi/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "no such endpoint")
	})
	return s
}

// setCore points the plugin at core.
func (s *server) setCore(url string) {
	s.catalog.Core = url
	s.authz.Core = url
	s.audit = audit.New(url, s.catalog.Token, audit.WithHTTP(s.catalog.HTTP))
	s.events = events.NewPublisher(url, s.catalog.Token)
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

// ---- config ----

func parseConfig(raw []byte) (*config, error) {
	var in struct {
		GlobalNamespaces []string  `json:"globalNamespaces"`
		DefaultScale     *scaleRef `json:"defaultScale"`
		Notify           struct {
			GoalDays      *[]int `json:"goalDays"`
			ExemptionDays *[]int `json:"exemptionDays"`
		} `json:"notify"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}
	if dec.More() {
		return nil, errors.New("invalid config: trailing data")
	}
	if len(in.GlobalNamespaces) > maxGlobal {
		return nil, fmt.Errorf("invalid config: globalNamespaces: at most %d", maxGlobal)
	}
	for i, ns := range in.GlobalNamespaces {
		if !namespaceRE.MatchString(ns) {
			return nil, fmt.Errorf("invalid config: globalNamespaces[%d]: %q is not a namespace", i, ns)
		}
		// Everyone writes entities to default, so a scorecard there would
		// rate the whole catalog.
		if ns == "default" {
			return nil, fmt.Errorf("invalid config: globalNamespaces[%d]: default cannot be global: anyone who may add an entity there could rate every namespace; use a namespace only those who run kigumi may write to, such as kigumi-system", i)
		}
	}
	c := &config{GlobalNamespaces: in.GlobalNamespaces, DefaultScale: in.DefaultScale, goalDays: defaultDays, exemptionDays: defaultDays}
	for _, d := range []struct {
		name string
		in   *[]int
		out  *[]int
	}{{"goalDays", in.Notify.GoalDays, &c.goalDays}, {"exemptionDays", in.Notify.ExemptionDays, &c.exemptionDays}} {
		if d.in == nil {
			continue
		}
		if len(*d.in) > maxDays {
			return nil, fmt.Errorf("invalid config: notify.%s: at most %d", d.name, maxDays)
		}
		for i, n := range *d.in {
			if n < 0 || n > 365 {
				return nil, fmt.Errorf("invalid config: notify.%s[%d]: 0 to 365 days", d.name, i)
			}
		}
		*d.out = *d.in
	}
	if d := c.DefaultScale; d != nil {
		kind, rest, _ := strings.Cut(celx.NormalizeRef(d.Ref, scaleKind), ":")
		ns, _, _ := strings.Cut(rest, "/")
		switch {
		case (d.Preset == "") == (d.Ref == "") || d.Levels != nil || d.Unrated != "":
			return nil, errors.New("invalid config: defaultScale: name one of preset and ref")
		case d.Preset != "" && presets[d.Preset] == nil:
			return nil, fmt.Errorf("invalid config: defaultScale.preset: %q is not one of %s", d.Preset, presetNames())
		case d.Ref != "" && kind != scaleKind:
			return nil, fmt.Errorf("invalid config: defaultScale.ref: %q is not a RatingScale", d.Ref)
		case d.Ref != "" && !c.global(ns):
			return nil, fmt.Errorf("invalid config: defaultScale.ref: %q is in namespace %s, which is not one of globalNamespaces, so other namespaces could not use it", d.Ref, ns)
		}
	}
	return c, nil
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
	slog.Info("configured", "globalNamespaces", c.GlobalNamespaces)
	s.sets.Invalidate()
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
	s.configured.Store(true)
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) handleHealth(w http.ResponseWriter, r *http.Request) {
	s.health.SetConfigured(s.configured.Load())
	s.rec.db.SetCondition(&s.health)
	s.health.Write(w)
}

func (s *server) handleManifest(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.manifest())
}

// manifest is the plugin manifest core fetches from /_kigumi/manifest.
func (s *server) manifest() map[string]any {
	return map[string]any{
		"apiVersion":    "kigumi/v1",
		"telemetry":     map[string]any{"metrics": map[string]any{"prefix": metrics.Prefix(defaultPluginName)}},
		"name":          s.name,
		"version":       buildinfo.Version(),
		"description":   "Measures services against the company's standards, written as Scorecard entities",
		"title":         "Scorecards",
		"provides":      []string{capability, validatorCapability, uiCapability, badgeCapability},
		"badges":        []map[string]string{{"id": levelBadgeID, "scope": "entity", "title": "Level on the platform's scorecard"}},
		"mount":         defaultPrefix,
		"ui":            map[string]any{"entry": "/", "nav": map[string]any{"label": "Scorecards", "icon": "chart", "order": 40}},
		"public":        []string{"/assets/"}, // the card's module, which the catalog loads without a session
		"api":           map[string]any{"openapi": "/openapi.yml"},
		"requires":      []string{"catalog.v1"},
		"database":      true,
		"optional":      []string{facts.Capability, "permission.v1", notifyCapability},
		"whenDown":      map[string]string{"catalog.v1": "refuse", facts.Capability: "stale", "permission.v1": "refuse", notifyCapability: "hide"},
		"notifications": topics,
		"permissions": []map[string]string{{"name": s.permCheck(), "resource": "catalog-entity",
			"description": "Have a Scorecard applied to every entity again right away, with Check again on the Scorecards page"}},
		"audit": map[string]any{"types": []map[string]any{{"type": s.typeCheck(), "class": "api_activity", "severity": "low", "activity": "execute", "resource": "entity",
			"schema":      map[string]any{"type": "object", "additionalProperties": false},
			"description": "Someone had a Scorecard applied to every entity again."}}},
		// What it may make the provider do when it calls for a person; core
		// withholds the contracts' other permissions.
		"delegation": map[string][]string{"catalog.v1": {permissions.CatalogEntityRead}},
		"events":     map[string]any{"subscribes": []string{catalog.EntityChanged, facts.Changed}, "provides": []string{resultChanged}},
		"configSchema": map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"properties": map[string]any{
				"globalNamespaces": map[string]any{"type": "array", "maxItems": maxGlobal, "items": map[string]any{"type": "string", "pattern": namespaceRE.String()},
					"description": "Namespaces whose scorecards are for every namespace, and whose RatingScales every scorecard can use, such as kigumi-system; let only the platform's owners write there. A scorecard anywhere else is for its own namespace only"},
				"notify": map[string]any{"type": "object", "additionalProperties": false,
					"description": "When owners are told of dates that come near",
					"properties": map[string]any{
						"goalDays":      daysSchema("How many days before a goal's date the owners of what isn't there yet are told. An empty list tells nobody"),
						"exemptionDays": daysSchema("How many days before an exemption's last day its owner, and the owners of what it excuses, are told. An empty list tells nobody"),
					}},
				"defaultScale": map[string]any{"type": "object", "additionalProperties": false, "minProperties": 1, "maxProperties": 1,
					"description": "The levels of a scorecard that names no scale. The built-in medals (Bronze, Silver, Gold) when not set",
					"properties": map[string]any{
						"preset": map[string]any{"type": "string", "enum": strings.Split(presetNames(), ", "), "description": "A built-in scale"},
						"ref":    map[string]any{"type": "string", "minLength": 1, "description": "A RatingScale in one of globalNamespaces, such as kigumi-system/acme"},
					}},
			},
		},
	}
}

func daysSchema(description string) map[string]any {
	return map[string]any{"type": "array", "maxItems": maxDays, "uniqueItems": true, "default": defaultDays, "description": description,
		"items": map[string]any{"type": "integer", "minimum": 0, "maximum": 365}}
}

// ---- what the catalog has ----

// fetchSet reads every Scorecard, RatingScale and ScorecardExemption, in
// every namespace, as the plugin.
func (s *server) fetchSet(ctx context.Context) (*set, bool, error) {
	reg, _ := s.registry.Load(ctx)
	if reg == nil {
		reg = &registry{unread: true, down: []string{"kigumi"}}
	}
	ents, complete := map[string]*entity{}, true
	for _, kind := range ownKinds {
		done, err := s.catalog.List(ctx, catalog.Query{Kind: kind}, "", func(b json.RawMessage) {
			e, err := readEntity(b)
			if err != nil {
				slog.Warn("ignoring an entity that can't be read", "kind", kind, "err", err)
				return
			}
			ents[e.ref()] = e
		})
		if err != nil {
			return nil, false, err
		}
		complete = complete && done
	}
	st := newSet(ents, reg, s.config(), s.now())
	s.metrics.read(st)
	return st, complete, nil
}

// tier is an Environment's, or why it has none that can be used.
type tier struct {
	name string
	err  error
}

func (s *server) fetchEnvironments(ctx context.Context) (map[string]tier, bool, error) {
	out := map[string]tier{}
	complete, err := s.catalog.List(ctx, catalog.Query{Kind: "environment"}, "", func(b json.RawMessage) {
		e, err := readEntity(b)
		if err != nil {
			return
		}
		var sp struct{ Tier string }
		json.Unmarshal(e.Spec, &sp)
		out[e.ref()] = tier{sp.Tier, celx.CheckTier(sp.Tier)}
	})
	return out, complete, err
}

// fetchHierarchy reads the catalog's hierarchy, which within reads. The
// cache calls it one at a time.
func (s *server) fetchHierarchy(ctx context.Context) (*catalog.Hierarchy, bool, error) {
	h, err := s.catalog.Hierarchy(ctx, s.last)
	if err != nil {
		return nil, false, err
	}
	s.last = h
	return h, h.Complete, nil
}

// worldFor reads what the expressions of cs use beside entities and facts.
func (s *server) worldFor(ctx context.Context, cs ...*card) *world {
	var useTier, useWithin bool
	for _, c := range cs {
		if c != nil {
			t, in := c.uses()
			useTier, useWithin = useTier || t, useWithin || in
		}
	}
	var envs map[string]tier
	var complete bool
	if useTier {
		envs, complete = s.envs.Load(ctx)
	}
	var h *catalog.Hierarchy
	if useWithin {
		h, _ = s.hierarchy.Load(ctx)
	}
	return &world{now: s.now(), ancestors: h.Of, envTier: func(ref string) (string, error) {
		e, ok := envs[ref]
		switch {
		case !ok && !complete:
			return "", errors.New("the catalog has not listed every Environment yet")
		case !ok:
			return "", fmt.Errorf("the catalog has no %s", ref)
		}
		return e.name, e.err
	}}
}

// loadSet answers what the catalog has, or writes why it can't be told yet:
// until it has once listed everything, a scorecard's scale may be missing.
func (s *server) loadSet(w http.ResponseWriter, r *http.Request) (*set, bool) {
	st, complete := s.sets.Load(r.Context())
	if !complete || st == nil {
		w.Header().Set("Retry-After", strconv.Itoa(int(catalog.DefaultRetry.Seconds())))
		writeError(w, http.StatusServiceUnavailable, "unavailable", "the catalog has not listed every scorecard yet")
		return nil, false
	}
	return st, true
}

// ---- scorecard.v1 ----

type scorecardJSON struct {
	Ref         string      `json:"ref"`
	Title       string      `json:"title"`
	Description string      `json:"description,omitempty"`
	Owner       string      `json:"owner"`
	Method      string      `json:"method"`
	Levels      []level     `json:"levels"`
	Unrated     string      `json:"unrated"`
	Checks      []checkJSON `json:"checks"`
}

type checkJSON struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Level    string `json:"level,omitempty"`
	Weight   int    `json:"weight"`
	Message  string `json:"message"`
	URL      string `json:"url,omitempty"`
	StartsOn string `json:"startsOn,omitempty"`
}

func (c *card) json(now time.Time) scorecardJSON {
	out := scorecardJSON{Ref: c.ref, Title: c.title, Description: c.description, Owner: c.owner, Method: c.method,
		Levels: c.scale.levels, Unrated: c.scale.unrated}
	for _, k := range c.checks {
		j := checkJSON{ID: k.id, Title: k.title, Weight: k.weight, Message: k.message, URL: k.url}
		if k.level >= 0 {
			j.Level = c.scale.levels[k.level].ID
		}
		if k.startsOn.After(day(now)) {
			j.StartsOn = k.startsOn.Format(time.DateOnly)
		}
		out.Checks = append(out.Checks, j)
	}
	return out
}

// readable are the refs of the entities of kind the person can read.
func (s *server) readable(ctx context.Context, identity, kind string) (map[string]bool, error) {
	out, cursor := map[string]bool{}, ""
	for {
		page, err := s.catalog.QueryEntities(ctx, identity, catalog.Select{Selector: entitymatch.Match{Kinds: []string{kind}}, Limit: 100, Cursor: cursor})
		if err != nil {
			return nil, err
		}
		for _, b := range page.Items {
			if e, err := readEntity(b); err == nil {
				out[e.ref()] = true
			}
		}
		if cursor = page.NextCursor; cursor == "" {
			return out, nil
		}
	}
}

func (s *server) handleScorecards(w http.ResponseWriter, r *http.Request) {
	identity := r.Header.Get("X-Kigumi-Identity")
	if identity == "" {
		writeError(w, http.StatusUnauthorized, "unauthorized", "sign in to see scorecards")
		return
	}
	can, err := s.readable(r.Context(), identity, cardKind)
	if err != nil {
		s.catalogError(w, r, err)
		return
	}
	st, complete := s.sets.Load(r.Context())
	items := []scorecardJSON{}
	if st != nil {
		for _, c := range st.cards {
			if can[c.ref] {
				items = append(items, c.json(s.now()))
			}
		}
	}
	slices.SortFunc(items, func(a, b scorecardJSON) int {
		if n := strings.Compare(strings.ToLower(a.Title), strings.ToLower(b.Title)); n != 0 {
			return n
		}
		return strings.Compare(a.Ref, b.Ref)
	})
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "complete": complete})
}
