package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/audit"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/buildinfo"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/findings"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/identity"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/permissions"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/route"
	openapiroute "kigumi.sadman.xyz/kigumi-plugins/sdk/go/route/openapi"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/shortlived"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/software"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

// defaultPluginName is the plugin's name unless core configures another
// (KIGUMI_PLUGIN_NAME).
const (
	defaultPluginName = "scan-upload"
	defaultPrefix     = "/scan-upload"
)

const (
	maxConfigBytes   = 64 << 10
	defPerMinute     = 60
	defMaxKeptBytes  = 256 << 20
	leastKeptBytes   = 16 << 20
	mostKeptBytes    = 16 << 30
	defRenewDays     = 90
	defScanDays      = 30
	maxRenewDays     = 730
	maxSenders       = 10000 // with a rate limit kept at once
	forgetEvery      = time.Hour
	catalogTimeout   = 10 * time.Second
	uploadsAtOnce    = 4 // read and parsed at a time, as a large SBOM takes memory
	uploadsPerSender = 2 // of those
)

//go:embed openapi.yml
var openapiDoc []byte

// apiRoutes names the API's requests for core's metrics.
var apiRoutes = openapiroute.MustPaths(openapiDoc)

var prefixRE = regexp.MustCompile(`^(/[A-Za-z0-9._-]+)+$`)

type config struct {
	UploadsPerMinute int   `json:"uploadsPerMinute"`
	MaxKeptBytes     int64 `json:"maxKeptBytes"`
	RenewDays        int   `json:"renewDays"`
	ScanDays         int   `json:"scanDays"`
}

func parseConfig(raw []byte) (*config, error) {
	c := &config{UploadsPerMinute: defPerMinute, MaxKeptBytes: defMaxKeptBytes, RenewDays: defRenewDays, ScanDays: defScanDays}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(c); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}
	switch {
	case c.UploadsPerMinute < 1 || c.UploadsPerMinute > 10000:
		return nil, errors.New("invalid config: uploadsPerMinute is 1 to 10000")
	case c.MaxKeptBytes < leastKeptBytes || c.MaxKeptBytes > mostKeptBytes:
		return nil, fmt.Errorf("invalid config: maxKeptBytes is %d to %d", leastKeptBytes, int64(mostKeptBytes))
	case c.RenewDays < 1 || c.RenewDays > maxRenewDays:
		return nil, fmt.Errorf("invalid config: renewDays is 1 to %d", maxRenewDays)
	case c.ScanDays < 1 || c.ScanDays > maxRenewDays:
		return nil, fmt.Errorf("invalid config: scanDays is 1 to %d", maxRenewDays)
	}
	return c, nil
}

type server struct {
	name    string
	token   [sha256.Size]byte // sha256 of the bearer token, compared in constant time
	health  health.Conditions
	cfg     atomic.Pointer[config] // nil until configured
	mux     *http.ServeMux
	db      *store.DB
	now     func() time.Time
	catalog *catalog.Client
	authz   *authz.Client
	events  *events.Publisher
	audit   *audit.Recorder
	limits  *shortlived.Rates // uploads a minute for each sender, over all replicas
	// verify answers who a request's X-Kigumi-Identity is; replaceable for
	// tests.
	verify func(ctx context.Context, token string) (identity.Identity, error)
	slots  slots

	m struct {
		uploads *prometheus.CounterVec
		kept    *prometheus.GaugeVec
		bytes   prometheus.Gauge
	}
}

func newServer(name, token, core string, db *store.DB) *server {
	s := &server{name: defaultPluginName, token: sha256.Sum256([]byte(token)), db: db, now: time.Now}
	if name != "" {
		s.name = name
	}
	hc := &http.Client{Timeout: catalogTimeout, Transport: logs.Transport(nil)}
	s.catalog = &catalog.Client{Core: core, Token: token, HTTP: hc}
	// Without a permission plugin nobody may send: a wrong file hides what is
	// out of support or unsafe.
	s.authz = &authz.Client{Core: core, Token: token, Required: true}
	s.events = events.NewPublisher(core, token)
	s.audit = audit.New(core, token)
	s.verify = identity.NewVerifier(core, s.name, hc).Verify
	s.limits = shortlived.NewRates(db, "uploads", maxSenders)
	s.slots.all, s.slots.of = make(chan struct{}, uploadsAtOnce), map[string]int{}
	s.health.ReadyWhen(health.Configured)

	r := metrics.New(defaultPluginName)
	s.m.uploads = r.Counter("uploads_total", "Files sent, by type (sbom or scan) and result: kept, forbidden, not_found, invalid, too_large, wrong_image, rate_limited, full or unavailable.", "type", "result")
	for _, x := range results {
		s.m.uploads.WithLabelValues(typeSBOM, x)
		s.m.uploads.WithLabelValues(typeScan, x)
	}
	s.m.kept = r.Gauge("kept", "Software lists and scans kept, by type (sbom or scan) and what they are of: image or entity.", "type", "of")
	s.m.bytes = r.Gauge("kept_bytes", "How many bytes the software lists and scans take, of maxKeptBytes.").WithLabelValues()

	s.mux = http.NewServeMux()
	s.mux.HandleFunc("GET /_kigumi/manifest", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, http.StatusOK, s.manifest()) })
	s.mux.HandleFunc("GET /_kigumi/health", s.handleHealth)
	s.mux.Handle("GET /_kigumi/metrics", r.Handler())
	s.mux.HandleFunc("PUT /_kigumi/config", health.TakeConfig(s.handleConfig))
	(&software.Source{Authz: &authz.Client{Core: core, Token: token}, Catalog: s.catalog, Images: s.images, Entities: s.entities}).Routes(s.mux)
	(&findings.Source{Authz: &authz.Client{Core: core, Token: token}, Catalog: s.catalog, Images: s.scansOfImages, Entities: s.scansOfEntities}).Routes(s.mux)
	s.mux.HandleFunc("GET /_kigumi/cap/"+uiCapability+"/extensions", s.handleExtensions)
	s.mux.HandleFunc("GET /_kigumi/cap/"+uiCapability+"/presence", s.handlePresence)
	s.mux.HandleFunc("/", s.serveAPI)
	return s
}

// run does the plugin's work besides answering until ctx ends.
func (s *server) run(ctx context.Context) {
	var wg sync.WaitGroup
	wg.Go(func() { s.events.Run(ctx) })
	wg.Go(func() { s.audit.Run(ctx) })
	wg.Go(func() { s.forget(ctx) })
	wg.Wait()
}

// ServeHTTP checks the bearer token on every request before routing.
func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !s.tokenOK(r) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeError(w, http.StatusUnauthorized, "unauthorized", "missing or invalid plugin token")
		return
	}
	route.Hand(s.mux, apiRoutes, mountPrefix).ServeHTTP(w, r)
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

// mountPrefix reads X-Forwarded-Prefix: plain absolute paths only.
func mountPrefix(r *http.Request) string {
	p := strings.TrimRight(r.Header.Get("X-Forwarded-Prefix"), "/")
	if prefixRE.MatchString(p) {
		return p
	}
	return defaultPrefix
}

func (s *server) serveAPI(w http.ResponseWriter, r *http.Request) {
	path, _ := strings.CutPrefix(r.URL.Path, "/api"+mountPrefix(r))
	switch {
	case path == "/openapi.yml" && (r.Method == http.MethodGet || r.Method == http.MethodHead):
		w.Header().Set("Content-Type", "application/yaml")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Write(openapiDoc)
	case path == mountPrefix(r)+uploadAsset && (r.Method == http.MethodGet || r.Method == http.MethodHead):
		tagged(w, r, "text/javascript; charset=utf-8", uploadETag, uploadJS)
	case path == "/sboms" && (r.Method == http.MethodGet || r.Method == http.MethodHead):
		s.handleSent(w, r)
	case path == "/sboms" && r.Method == http.MethodPost:
		s.handleSend(w, r)
	case path == "/sboms" && r.Method == http.MethodDelete:
		s.handleRemove(w, r)
	case path == "/scans" && (r.Method == http.MethodGet || r.Method == http.MethodHead):
		s.handleScans(w, r)
	case path == "/scans" && r.Method == http.MethodPost:
		s.handleSendScan(w, r)
	case path == "/scans" && r.Method == http.MethodDelete:
		s.handleRemoveScan(w, r)
	case path == "/sboms", path == "/scans":
		w.Header().Set("Allow", "GET, HEAD, POST, DELETE")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use GET, POST or DELETE")
	default:
		writeError(w, http.StatusNotFound, "not_found", "no such endpoint")
	}
}

func (s *server) applyConfig(raw []byte) error {
	c, err := parseConfig(raw)
	if err != nil {
		return err
	}
	s.cfg.Store(c)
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
	s.health.SetConfigured(s.cfg.Load() != nil)
	s.db.SetCondition(&s.health)
	s.health.Write(w)
}

func encode(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, code int, errCode, msg string) {
	writeJSON(w, code, map[string]any{"error": map[string]string{"code": errCode, "message": msg}})
}

func (s *server) permSBOM() string  { return s.name + ".sbom.create" }
func (s *server) permScan() string  { return s.name + ".scan.create" }
func (s *server) permImage() string { return s.name + ".image.create" }

// typeSend and typeRemove are the audit events for what is sent, an SBOM or
// a scan.
func (s *server) typeSend(what string) string   { return s.name + "." + what + ".create" }
func (s *server) typeRemove(what string) string { return s.name + "." + what + ".delete" }

// manifest is the plugin manifest core fetches from /_kigumi/manifest.
func (s *server) manifest() map[string]any {
	text := func(d string) map[string]any { return map[string]any{"type": "string", "description": d} }
	number := func(d string) map[string]any { return map[string]any{"type": "integer", "description": d} }
	subject := text("The entity's ref, or the image with its digest.")
	about := map[string]any{
		"subject": subject,
		"sha256":  text("The digest of the file as it was sent."),
		"bytes":   number("The file's size."),
		"parts":   number("How many pieces of software it has."),
	}
	aboutScan := map[string]any{
		"subject":  subject,
		"sha256":   about["sha256"],
		"bytes":    about["bytes"],
		"tools":    text("The tools that made it."),
		"findings": number("How many problems it has."),
		"before":   number("How many the scans it took the place of had. Left out when there were none."),
	}
	event := func(typ, activity, severity string, data map[string]any, description string) map[string]any {
		return map[string]any{"type": typ, "class": "api_activity", "severity": severity, "activity": activity, "resource": "catalog-entity",
			"schema": map[string]any{"type": "object", "additionalProperties": false, "properties": data}, "description": description}
	}
	return map[string]any{
		"apiVersion":  "kigumi/v1",
		"name":        s.name,
		"version":     buildinfo.Version(),
		"title":       "Sent SBOMs and scans",
		"description": "Takes SBOMs and the results of security scanners from CI and people, and tells other plugins what is in them",
		"telemetry":   map[string]any{"metrics": map[string]any{"prefix": metrics.Prefix(defaultPluginName)}},
		"database":    true,
		"provides":    []string{software.Capability, findings.Capability, uiCapability},
		"public":      []string{"/assets/"}, // the dialog's module, which the catalog loads without a session
		"requires":    []string{"catalog.v1", "permission.v1"},
		"whenDown":    map[string]string{"catalog.v1": "refuse", "permission.v1": "refuse"},
		"mount":       "/" + s.name,
		"api":         map[string]any{"openapi": "/openapi.yml"},
		"permissions": []map[string]any{
			{"name": s.permSBOM(), "resource": "catalog-entity", "description": "Send SBOMs of an entity, or of the images in a Repository, and remove them"},
			{"name": s.permScan(), "resource": "catalog-entity", "description": "Send scan results of an entity, or of the images in a Repository, and remove them"},
			{"name": s.permImage(), "description": "Send SBOMs and scan results of any image, also one that no Repository has: for one job that scans every image, never for a team"},
		},
		"audit": map[string]any{"types": []map[string]any{
			event(s.typeSend(typeSBOM), "create", "low", about, "Someone sent the SBOM of an entity or image, or was refused."),
			event(s.typeRemove(typeSBOM), "delete", "low", map[string]any{"subject": subject}, "Someone removed an SBOM that was sent, or was refused."),
			event(s.typeSend(typeScan), "create", "low", aboutScan, "Someone sent scan results of an entity or image, or was refused."),
			event(s.typeRemove(typeScan), "delete", "medium", map[string]any{"subject": subject, "tools": text("The tool whose results were removed. Left out for all.")}, "Someone removed scan results that were sent, or was refused."),
		}},
		"events": map[string]any{"provides": []string{software.Changed, findings.Changed}}, // the contracts' own
		// What it may make the catalog do for whoever sends or asks.
		"delegation": map[string][]string{"catalog.v1": {permissions.CatalogEntityRead}},
		"configSchema": map[string]any{
			"type": "object", "additionalProperties": false,
			"properties": map[string]any{
				"uploadsPerMinute": map[string]any{"type": "integer", "minimum": 1, "maximum": 10000, "default": defPerMinute,
					"description": "Files a minute from each sender; past it, 429 with Retry-After"},
				"maxKeptBytes": map[string]any{"type": "integer", "minimum": leastKeptBytes, "maximum": int64(mostKeptBytes), "default": defMaxKeptBytes,
					"description": "How many bytes the software lists and scans may take in the database, compressed. One entity, or the images of one name, may take a quarter. Past it, new ones are refused"},
				"renewDays": map[string]any{"type": "integer", "minimum": 1, "maximum": maxRenewDays, "default": defRenewDays,
					"description": "For how many days an entity's SBOM counts. Send it again with each release or on a schedule. An image's counts for as long as something asks about the image"},
				"scanDays": map[string]any{"type": "integer", "minimum": 1, "maximum": maxRenewDays, "default": defScanDays,
					"description": "For how many days a scan counts, of images too: new problems are found in software that didn't change. After that, what it was of counts as not scanned"},
			},
		},
	}
}
