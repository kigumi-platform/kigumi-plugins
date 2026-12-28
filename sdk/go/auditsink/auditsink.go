// Package auditsink is a plugin that provides audit-sink.v1: it keeps
// core's audit log somewhere else as well, such as object storage, a
// syslog server or a SIEM. A sink plugin is its configuration and a
// Keeper; Main does the rest: the command line, the manifest, config,
// health, the plugin token, and the events core sends, checked.
//
//	func main() {
//		os.Exit(auditsink.Main(auditsink.Plugin{
//			Name: "audit-sink-acme", Version: buildinfo.Version(), Description: "Keeps the audit log in Acme",
//			ConfigSchema: schema, Configure: configure,
//		}, os.Args[1:], os.Getenv, os.Stdout, os.Stderr))
//	}
//
// Core sends a sink every event of its log, in order, as the lines it
// wrote, and sends them again until Keep returns nil: Keep returns nil only
// once the events are kept, and may be given events it kept before (the
// same instance and seq is the same event).
package auditsink

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/listener"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/route"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/tracing"

	specaudit "kigumi.sadman.xyz/kigumi/spec/audit"
)

// EventsPath is where core sends events (audit-sink.v1).
const EventsPath = "/_kigumi/cap/audit-sink.v1/events"

// Reachable is the condition a sink reports beside Configured: whether the
// place it keeps events took the last ones, or answered the last check.
// It is for admins: the plugin is ready once configured, so core goes on
// sending, and learns from the answers when the place is away.
const Reachable = "SinkReachable"

// coreCaller is X-Kigumi-Caller on the calls core makes as itself.
const coreCaller = "kigumi"

// maxBody bounds a batch: core sends about 4 MiB at most.
const maxBody = 32 << 20

// checkEvery is how often Check runs while no events come.
const checkEvery = time.Minute

// Plugin is a sink plugin.
type Plugin struct {
	// Name is the plugin's name unless core configures another
	// (KIGUMI_PLUGIN_NAME); Version, Description and Title go in its
	// manifest.
	Name, Version, Description, Title string
	// ConfigSchema is the manifest's configSchema.
	ConfigSchema map[string]any
	// Configure makes a Keeper of the config core pushes (JSON); an error
	// refuses the config, keeping the one before. It must not reach the
	// place events are kept: Check does that.
	Configure func(raw []byte) (Keeper, error)
}

// Keeper keeps batches somewhere.
type Keeper interface {
	// Keep keeps b, returning nil only once it is kept as durably as the
	// place keeps anything. An error has core send b again later; its text
	// is shown to admins, so it must not hold a secret.
	Keep(ctx context.Context, b Batch) error
	// Check reports whether the place is reachable and set up as the
	// config says, such as a bucket with a retention lock.
	Check(ctx context.Context) error
	// Close lets go of what Keeper holds, as when another config replaces
	// it.
	Close() error
}

// Batch is events of one core instance, in seq order with no gap.
type Batch struct {
	Instance string `json:"instance"`
	First    uint64 `json:"first"`
	Last     uint64 `json:"last"`
	// Events are the lines of core's log as written: keep them as they
	// are, or their hashes no longer match.
	Events []json.RawMessage `json:"events"`
	// Keys are the public keys, PEM, of the checkpoints among Events, by
	// key id.
	Keys map[string]string `json:"keys,omitempty"`
	// Log says how core keeps its own log; nil while core cannot read its
	// legal holds: go on with those you have.
	Log *Log `json:"log,omitempty"`
}

// Log is how core keeps the log a batch is from.
type Log struct {
	// RetentionDays is audit.retentionDays; 0 keeps the whole log.
	RetentionDays int `json:"retentionDays"`
	// Holds are the active legal holds: keep what they cover whatever
	// your retention says. Each placing and release is an event, so the
	// batch that holds it brings the holds as they are after it.
	Holds []specaudit.Hold `json:"holds"`
	// HoldsAt is when core read the holds. Its replicas share them, and
	// their batches can arrive out of order: keep those of the latest.
	HoldsAt time.Time `json:"holdsAt,omitzero"`
}

// Event is what a sink may need of an event to file it.
type Event struct {
	ID       string    `json:"id"`
	Time     time.Time `json:"time"`
	Type     string    `json:"type"`
	Outcome  string    `json:"outcome"`
	Severity string    `json:"severity"`
	Emitter  struct {
		Instance string `json:"instance"`
		Seq      uint64 `json:"seq"`
	} `json:"emitter"`
}

// Heads are the batch's events, parsed as far as Event goes; Check has
// made sure each parses.
func (b Batch) Heads() []Event {
	out := make([]Event, len(b.Events))
	for i, raw := range b.Events {
		json.Unmarshal(raw, &out[i])
	}
	return out
}

// The schemas a sink can keep events in.
const (
	// SchemaKigumi is events as core wrote them: their hashes and
	// checkpoints verify.
	SchemaKigumi = "kigumi"
	// SchemaOCSF is events as OCSF events (specaudit.OCSFVersion), for
	// SIEMs and data lakes that take OCSF, each with the event whole, as
	// core wrote it, under unmapped.kigumi.
	SchemaOCSF = "ocsf"
)

// SchemaOption is a sink's schema config option, for its config schema:
// every sink offers it, in the same words.
var SchemaOption = map[string]any{"type": "string", "enum": []string{SchemaKigumi, SchemaOCSF}, "default": SchemaKigumi,
	"description": "kigumi: events as core wrote them, whose hashes and checkpoints kigumi audit verify checks; ocsf: OCSF " + specaudit.OCSFVersion +
		" events, for SIEMs and data lakes that take OCSF, each with the event as core wrote it under unmapped.kigumi"}

// CheckSchema is the error of a schema option that is not a schema.
func CheckSchema(schema string) error {
	if schema != SchemaKigumi && schema != SchemaOCSF {
		return fmt.Errorf("schema %q is not %s or %s", schema, SchemaKigumi, SchemaOCSF)
	}
	return nil
}

// As returns b's events in schema: as core wrote them, or as OCSF events.
func (b Batch) As(schema string) ([]json.RawMessage, error) {
	if schema != SchemaOCSF {
		return b.Events, nil
	}
	out := make([]json.RawMessage, len(b.Events))
	for i, raw := range b.Events {
		o, err := specaudit.ToOCSF(raw)
		if err != nil {
			return nil, fmt.Errorf("events[%d]: %w", i, err)
		}
		out[i] = o
	}
	return out, nil
}

var instanceRE = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

// Check reports what is wrong with b: each event an object of instance,
// numbered First to Last with no gap.
func (b Batch) Check() error {
	switch {
	case !instanceRE.MatchString(b.Instance):
		return errors.New("instance is not an instance name")
	case len(b.Events) == 0 || len(b.Events) > 1000:
		return errors.New("events: 1 to 1000")
	case b.First < 1 || b.Last != b.First+uint64(len(b.Events))-1:
		return fmt.Errorf("first %d and last %d do not number %d events", b.First, b.Last, len(b.Events))
	}
	for i, raw := range b.Events {
		var e Event
		if err := json.Unmarshal(raw, &e); err != nil {
			return fmt.Errorf("events[%d]: not an event: %v", i, err)
		}
		if e.Emitter.Instance != b.Instance || e.Emitter.Seq != b.First+uint64(i) {
			return fmt.Errorf("events[%d]: event %s/%d where %s/%d was due", i, e.Emitter.Instance, e.Emitter.Seq, b.Instance, b.First+uint64(i))
		}
	}
	return nil
}

// Server is a sink plugin's HTTP side. NewServer makes one for tests; Main
// runs one.
type Server struct {
	p      Plugin
	name   string
	token  [sha256.Size]byte
	health health.Conditions
	mux    *http.ServeMux

	configured atomic.Bool
	mu         sync.Mutex
	keeper     Keeper
	// keeping serializes Keep: core sends one batch at a time, but a
	// retry may overlap a slow first try.
	keeping sync.Mutex
}

// NewServer makes the plugin's server, named name ("" for p.Name), taking
// calls with token.
func NewServer(p Plugin, name, token string) *Server {
	s := &Server{p: p, name: p.Name, token: sha256.Sum256([]byte(token))}
	if name != "" {
		s.name = name
	}
	s.health.ReadyWhen(health.Configured)
	s.health.SetStatus(Reachable, health.Unknown, "NotTried", "")
	s.mux = http.NewServeMux()
	s.mux.HandleFunc("GET /_kigumi/manifest", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, http.StatusOK, s.Manifest()) })
	s.mux.HandleFunc("GET /_kigumi/health", s.handleHealth)
	s.mux.Handle("GET /_kigumi/metrics", metrics.Handler())
	s.mux.HandleFunc("PUT /_kigumi/config", health.TakeConfig(s.handleConfig))
	s.mux.HandleFunc("POST "+EventsPath, s.handleEvents)
	s.mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "no such endpoint")
	})
	return s
}

// Manifest is the plugin's manifest.
func (s *Server) Manifest() map[string]any {
	m := map[string]any{
		"apiVersion":   "kigumi/v1",
		"telemetry":    map[string]any{"metrics": map[string]any{}}, // the SDK's shared metrics only
		"name":         s.name,
		"version":      s.p.Version,
		"description":  s.p.Description,
		"provides":     []string{"audit-sink.v1"},
		"configSchema": s.p.ConfigSchema,
	}
	if s.p.Title != "" {
		m["title"] = s.p.Title
	}
	return m
}

// ServeHTTP checks the plugin token, then routes.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := r.Header.Get("Authorization")
	const prefix = "Bearer "
	got := sha256.Sum256([]byte(strings.TrimPrefix(h, prefix)))
	if !strings.HasPrefix(h, prefix) || subtle.ConstantTimeCompare(got[:], s.token[:]) != 1 {
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeError(w, http.StatusUnauthorized, "unauthorized", "missing or invalid plugin token")
		return
	}
	route.Named(s.mux).ServeHTTP(w, r)
}

// Configure applies raw as core's config push does.
func (s *Server) Configure(raw []byte) error {
	k, err := s.p.Configure(raw)
	if err != nil {
		return err
	}
	s.mu.Lock()
	old := s.keeper
	s.keeper = k
	s.mu.Unlock()
	s.configured.Store(true)
	if old != nil {
		s.keeping.Lock() // not while a batch is being kept with it
		old.Close()
		s.keeping.Unlock()
	}
	return nil
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	s.health.SetConfigured(s.configured.Load())
	s.health.Write(w)
}

func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err == nil {
		err = s.Configure(raw)
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_config", err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) current() Keeper {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.keeper
}

// FromCore says whether core sent r, as only it sends audit events: a
// plugin calling the capability through core is refused.
func FromCore(r *http.Request) bool { return r.Header.Get("X-Kigumi-Caller") == coreCaller }

// ReadBatch reads and checks the batch r holds, for a plugin serving
// audit-sink.v1 on a server of its own; Main does this for its Keeper. An
// error means r is not a batch: answer 400.
func ReadBatch(r *http.Request) (Batch, error) {
	var b Batch
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if err == nil && len(body) > maxBody {
		err = errors.New("larger than 32 MiB")
	}
	if err == nil {
		dec := json.NewDecoder(bytes.NewReader(body))
		dec.DisallowUnknownFields()
		err = dec.Decode(&b)
	}
	if err == nil {
		err = b.Check()
	}
	return b, err
}

// handleEvents keeps a batch core sends. Only core may send: another
// plugin could otherwise write events of its making into the trail's
// copy.
func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	if !FromCore(r) {
		writeError(w, http.StatusForbidden, "forbidden", "only core sends audit events")
		return
	}
	b, err := ReadBatch(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "not a batch of audit events: "+err.Error())
		return
	}
	k := s.current()
	if k == nil {
		writeError(w, http.StatusServiceUnavailable, "not_configured", "the plugin has not received its configuration yet")
		return
	}
	s.keeping.Lock()
	err = k.Keep(r.Context(), b)
	s.keeping.Unlock()
	s.health.SetResult(Reachable, err, "Keeping", "NotKeeping")
	if err != nil {
		slog.WarnContext(r.Context(), "audit events not kept; core sends them again", "instance", b.Instance, "first", b.First, "last", b.Last, "err", err)
		writeError(w, http.StatusServiceUnavailable, "unavailable", "the events were not kept: "+err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// check runs the keeper's Check, for the Reachable condition.
func (s *Server) check(ctx context.Context) {
	k := s.current()
	if k == nil {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	err := k.Check(cctx)
	cancel()
	s.health.SetResult(Reachable, err, "Reachable", "Unreachable")
	if err != nil {
		slog.Warn("the place audit events are kept is not reachable or not set up", "err", err)
	}
}

// Run checks the place now and every minute until ctx ends.
func (s *Server) Run(ctx context.Context) {
	t := time.NewTicker(checkEvery)
	defer t.Stop()
	s.check(ctx)
	for {
		select {
		case <-ctx.Done():
			if k := s.current(); k != nil {
				k.Close()
			}
			return
		case <-t.C:
			s.check(ctx)
		}
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, code int, errCode, msg string) {
	writeJSON(w, code, map[string]any{"error": map[string]string{"code": errCode, "message": msg}})
}

// Main is the plugin's command line: it serves, or prints the manifest
// (--manifest), or probes a running one (--probe). It returns the exit
// code.
func Main(p Plugin, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	usage := fmt.Sprintf(`usage:
  %[1]s [--listen ADDR]   run the plugin server
  %[1]s --manifest        print the manifest as JSON (for kigumi validate)
  %[1]s --probe           exit 0 if the plugin serving on its address is ready (container health checks)
  %[1]s -h                show this help

Environment: KIGUMI_TOKEN (required; or KIGUMI_TOKEN_FILE, a file holding it), KIGUMI_LISTEN
(unix:<path>, overrides --listen), KIGUMI_CONFIG (JSON config; core also pushes it over HTTP).
`, p.Name)
	flags := flag.NewFlagSet(p.Name, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	listenAddr := flags.String("listen", "", "address to serve on when run on its own")
	printManifest := flags.Bool("manifest", false, "print the plugin manifest as JSON and exit")
	probe := flags.Bool("probe", false, "exit 0 if the plugin serving on its address is ready")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stdout, usage)
			return 0
		}
		fmt.Fprintf(stderr, "%s: %v\n\n%s", p.Name, err, usage)
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "%s: unexpected argument %q\n\n%s", p.Name, flags.Arg(0), usage)
		return 2
	}
	if *printManifest {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(NewServer(p, getenv("KIGUMI_PLUGIN_NAME"), "").Manifest()); err != nil {
			fmt.Fprintf(stderr, "%s: %v\n", p.Name, err)
			return 1
		}
		return 0
	}
	logs.Setup(stderr, getenv)
	logs.Propagate(getenv("KIGUMI_CORE"))
	shutdownTracing, err := tracing.Setup(context.Background(), tracing.Options{Version: p.Version})
	if err != nil {
		slog.Warn("cannot send spans; going on without", "err", err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		shutdownTracing(ctx)
	}()
	addr, err := listener.Address(*listenAddr, getenv)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", p.Name, err)
		return 2
	}
	if *probe {
		return listener.Probe(addr, getenv("KIGUMI_TOKEN"), stderr)
	}
	if err := serve(p, addr, getenv); err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", p.Name, err)
		return 1
	}
	return 0
}

func serve(p Plugin, addr string, getenv func(string) string) error {
	token := getenv("KIGUMI_TOKEN")
	if token == "" {
		return errors.New("KIGUMI_TOKEN is required")
	}
	s := NewServer(p, getenv("KIGUMI_PLUGIN_NAME"), token)
	// Core sends "{}" until it has read the manifest, then the real config.
	if raw := strings.TrimSpace(getenv("KIGUMI_CONFIG")); raw != "" && raw != "{}" {
		if err := s.Configure([]byte(raw)); err != nil {
			slog.Error("ignoring invalid KIGUMI_CONFIG; waiting for config from core", "err", err)
		}
	} else {
		slog.Info("waiting for configuration from core")
	}
	ln, cleanup, err := listener.Open(addr)
	if err != nil {
		return err
	}
	defer cleanup()
	hs := &http.Server{Handler: logs.Middleware(s), ReadHeaderTimeout: 10 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	errc := make(chan error, 1)
	go func() { errc <- hs.Serve(ln) }()
	go s.Run(ctx)
	slog.Info("listening", "addr", ln.Addr().String())
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return hs.Shutdown(shutdown)
}
