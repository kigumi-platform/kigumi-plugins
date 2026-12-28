// Command event-intake takes delivery events into kigumi: it provides
// cdevents.v1, taking CDEvents from CI, deploy, test and incident tools,
// tying each to the catalog entity it is about as the sender, and
// publishing them for Workflows' triggers and event subscriptions.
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
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog/observed"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/envfile"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/listener"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/tracing"
)

const usage = `usage:
  event-intake [--listen ADDR] [--data-dir DIR]   run the plugin server
  event-intake --manifest                         print the manifest as JSON (for kigumi validate)
  event-intake --probe                            exit 0 if the plugin serving on its address is ready (container health checks)
  event-intake db status|migrate|check            look at or change its database (kigumi db runs it)
  event-intake -h                                 show this help

Environment: KIGUMI_TOKEN (required; or KIGUMI_TOKEN_FILE, a file holding it), KIGUMI_CORE (required:
the catalog, permissions, events and audit), KIGUMI_LISTEN (unix:<path>, overrides --listen),
KIGUMI_DATA_DIR (where it keeps the last day's events and their ids), KIGUMI_CONFIG (JSON
config; core also pushes it over HTTP).
`

func main() {
	os.Exit(realMain(os.Args[1:], envfile.Getenv(os.Getenv), os.Stdout, os.Stderr))
}

func realMain(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "db" {
		return store.Command(context.Background(), args[1:], getenv, migrations, stdout, stderr)
	}
	flags := flag.NewFlagSet("event-intake", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	listenAddr := flags.String("listen", "", "address to serve on when run on its own, such as 127.0.0.1:8081 or 127.0.0.1:0 for any free port; core gives a managed plugin a socket of its own")
	dataDir := flags.String("data-dir", getenv("KIGUMI_DATA_DIR"), "data directory")
	printManifest := flags.Bool("manifest", false, "print the plugin manifest as JSON and exit")
	probe := flags.Bool("probe", false, "ask this plugin, serving on its address, whether it is ready, and exit 0 if so; for container health checks")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stdout, usage)
			return 0
		}
		fmt.Fprintf(stderr, "event-intake: %v\n\n%s", err, usage)
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "event-intake: unexpected argument %q\n\n%s", flags.Arg(0), usage)
		return 2
	}
	if *printManifest {
		return writeManifest(stdout, stderr, getenv("KIGUMI_PLUGIN_NAME"))
	}
	logs.Setup(stderr, getenv)
	logs.Propagate(getenv("KIGUMI_CORE"))
	shutdownTracing, err := tracing.Setup(context.Background(), tracing.Options{Version: buildinfo.Version()})
	if err != nil {
		slog.Warn("cannot send spans; going on without", "err", err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		shutdownTracing(ctx)
	}()

	addr, err := listener.Address(*listenAddr, getenv)
	if err != nil {
		fmt.Fprintf(stderr, "event-intake: %v\n", err)
		return 2
	}
	if *probe {
		return listener.Probe(addr, getenv("KIGUMI_TOKEN"), stderr)
	}
	records, err := store.FromEnv(getenv)
	if err != nil {
		fmt.Fprintf(stderr, "event-intake: %v\n", err)
		return 2
	}
	records.DataDir = *dataDir
	if err := runServer(addr, getenv("KIGUMI_PLUGIN_NAME"), getenv("KIGUMI_TOKEN"), records, getenv("KIGUMI_CONFIG"), getenv("KIGUMI_CORE")); err != nil {
		fmt.Fprintf(stderr, "event-intake: %v\n", err)
		return 1
	}
	return 0
}

func runServer(addr, name, token string, records store.Options, rawConfig, core string) error {
	core = strings.TrimRight(core, "/")
	switch {
	case token == "":
		return errors.New("KIGUMI_TOKEN is required")
	case core == "":
		return errors.New("KIGUMI_CORE is required")
	}
	records.Migrations = migrations
	db, err := store.Open(context.Background(), records)
	if err != nil {
		return err
	}
	defer db.Close()
	s := newServer(token, core, db)
	if name != "" {
		s.name = name
	}
	if raw := strings.TrimSpace(rawConfig); raw != "" && raw != "{}" {
		if err := s.applyConfig([]byte(raw)); err != nil {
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
	s.run(ctx)
	if s.catalog.Core != "" {
		// An incoming webhook that changed is read again at once.
		w := catalog.NewWatcher(s.catalog.Core, token, catalog.WatcherOptions{})
		s.hooks.Watch(w, hookKind)
		go w.Run(ctx)
		// Each incoming webhook's conditions show on its page.
		s.status = catalog.NewStatusReporter(s.catalog.Core, token)
		go s.status.Run(ctx)
		go s.reconcileHooks(ctx, w)
		go observed.Run(ctx, s.db, s.status)
	}
	slog.Info("listening", "addr", ln.Addr().String())

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	err = hs.Shutdown(shutdown)
	// What is being written is finished, within the time core gives.
	ended := make(chan struct{})
	go func() { s.bg.Wait(); close(ended) }()
	select {
	case <-ended:
	case <-shutdown.Done():
		slog.Warn("stopping before everything was written; what is left goes on at the next start")
	}
	return err
}

// writeManifest prints the manifest with --manifest, so tools such as
// kigumi validate can check a configuration without running the plugin.
func writeManifest(stdout, stderr io.Writer, name string) int {
	s := &server{name: defaultPluginName}
	if name != "" {
		s.name = name
	}
	if err := writeJSONTo(stdout, s.manifest()); err != nil {
		fmt.Fprintf(stderr, "event-intake: %v\n", err)
		return 1
	}
	return 0
}
