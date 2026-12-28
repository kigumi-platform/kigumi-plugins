// Command catalog is a kigumi plugin providing catalog.v1, merged from the
// documents of every catalog-source.v1 provider, with a small read-only UI.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/buildinfo"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/envfile"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/listener"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/tracing"
)

const usage = `usage:
  catalog [--listen ADDR]           run the plugin server
  catalog --manifest                print the manifest as JSON (for kigumi validate)
  catalog --probe                   exit 0 if the plugin serving on its address is ready (container health checks)
  catalog db status|migrate|check   look at or change its database (kigumi db runs it)
  catalog -h                        show this help

Environment: KIGUMI_TOKEN (required; or KIGUMI_TOKEN_FILE, a file holding it), KIGUMI_LISTEN (unix:<path>, overrides
--listen), KIGUMI_CONFIG (JSON config; core also pushes it over HTTP), KIGUMI_CORE
(core's local URL, used to list and read the catalog sources and to ask
permission.v1 which entities a user may read), KIGUMI_DATA_DIR (where the
users' starred entities are kept; core sets it for a managed plugin, and
without it nobody can star).
`

func main() {
	os.Exit(realMain(os.Args[1:], envfile.Getenv(os.Getenv), os.Stdout, os.Stderr))
}

func realMain(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "db" {
		return store.Command(context.Background(), args[1:], getenv, migrations, stdout, stderr)
	}
	flags := flag.NewFlagSet("catalog", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	listenAddr := flags.String("listen", "", "address to serve on when run on its own, such as 127.0.0.1:8081 or 127.0.0.1:0 for any free port; core gives a managed plugin a socket of its own")
	printManifest := flags.Bool("manifest", false, "print the plugin manifest as JSON and exit")
	probe := flags.Bool("probe", false, "ask this plugin, serving on its address, whether it is ready, and exit 0 if so; for container health checks")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stdout, usage)
			return 0
		}
		fmt.Fprintf(stderr, "catalog: %v\n\n%s", err, usage)
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "catalog: unexpected argument %q\n\n%s", flags.Arg(0), usage)
		return 2
	}
	if *printManifest {
		return writeManifest(stdout, stderr, getenv("KIGUMI_PLUGIN_NAME"))
	}
	logs.Setup(stderr, getenv)
	logs.Propagate(getenv("KIGUMI_CORE")) // calls to core carry the request's id and trace

	addr, err := listener.Address(*listenAddr, getenv)
	if err != nil {
		fmt.Fprintf(stderr, "catalog: %v\n", err)
		return 2
	}
	if *probe {
		return listener.Probe(addr, getenv("KIGUMI_TOKEN"), stderr)
	}
	records, err := store.FromEnv(getenv)
	if err != nil {
		fmt.Fprintf(stderr, "catalog: %v\n", err)
		return 2
	}
	if err := runServer(addr, getenv("KIGUMI_PLUGIN_NAME"), getenv("KIGUMI_TOKEN"), records, getenv("KIGUMI_CONFIG"), getenv("KIGUMI_CORE")); err != nil {
		fmt.Fprintf(stderr, "catalog: %v\n", err)
		return 1
	}
	return 0
}

func runServer(addr, name, token string, records store.Options, rawConfig, core string) error {
	if token == "" {
		return errors.New("KIGUMI_TOKEN is required")
	}
	s := newServer(token)
	// The plugin's own spans, sent where core says (sdk/go/tracing); without
	// a collector it does nothing, and it never stops the plugin.
	shutdownTracing, err := tracing.Setup(context.Background(), tracing.Options{Version: buildinfo.Version()})
	if err != nil {
		slog.Warn("cannot send spans; going on without", "err", err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		shutdownTracing(ctx)
	}()
	if records.DataDir == "" && records.URL == "" && records.Ask == nil {
		slog.Warn("KIGUMI_DATA_DIR is not set; nobody can star entities, and statuses are lost at a restart")
	} else {
		records.Migrations = migrations
		db, err := store.Open(context.Background(), records)
		if err != nil {
			return err
		}
		defer db.Close()
		s.stars, s.statuses = &starStore{db}, newStatusStore(db)
		if db.Engine() == store.Postgres {
			s.teller = newTeller(db, s.sendChanges, func() {
				select {
				case s.refreshNow <- struct{}{}:
				default:
				}
			})
		}
	}
	if name != "" {
		s.name = name
	}
	s.core = strings.TrimRight(core, "/")
	s.sourceCore = s.core
	if s.core == "" {
		slog.Warn("KIGUMI_CORE is not set; no sources can be read and permissions are not enforced")
	} else {
		s.events = events.NewPublisher(s.core, token)
	}
	defer s.Close()
	applyStartupConfig(s, rawConfig)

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
	if s.events != nil {
		go s.events.Run(ctx)
	}
	if s.teller != nil {
		done := make(chan struct{})
		go func() { defer close(done); s.teller.run(ctx) }()
		defer func() { stop(); <-done }() // before the database closes
	}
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

// applyStartupConfig applies KIGUMI_CONFIG. Core starts managed plugins with
// "{}" and pushes the real config over HTTP moments later, so an unset, empty
// or "{}" value just waits; only a non-empty invalid one is an error.
func applyStartupConfig(s *server, rawConfig string) {
	raw := strings.TrimSpace(rawConfig)
	if raw == "" || raw == "{}" {
		slog.Info("waiting for configuration from core")
		return
	}
	if err := s.applyConfig([]byte(raw)); err != nil {
		slog.Error("ignoring invalid KIGUMI_CONFIG; waiting for config from core", "err", err)
	}
}
