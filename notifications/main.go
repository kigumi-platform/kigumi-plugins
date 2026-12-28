// Command notifications is kigumi's notifications plugin: other plugins
// send people notifications through it (notify.v1), such as that an API
// token of theirs expires soon, and it keeps each person's inbox, which
// the shell's bell shows (inbox.v1) and its page lists in full.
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
	"sync"
	"syscall"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/buildinfo"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/envfile"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/listener"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
	records "kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/tracing"
)

const usage = `usage:
  notifications [--listen ADDR]           run the plugin server
  notifications --manifest                print the manifest as JSON (for kigumi validate)
  notifications --probe                   exit 0 if the plugin serving on its address is ready (container health checks)
  notifications db status|migrate|check   look at or change its database (kigumi db runs it)
  notifications -h                        show this help

Environment: KIGUMI_TOKEN (or KIGUMI_TOKEN_FILE, a file holding it) and KIGUMI_CORE (required), KIGUMI_DATA_DIR
(required without a KIGUMI_DATABASE_URL), KIGUMI_LISTEN (unix:<path>, overrides --listen),
KIGUMI_CONFIG (JSON config; core also pushes it over HTTP).
`

func main() {
	os.Exit(realMain(os.Args[1:], envfile.Getenv(os.Getenv), os.Stdout, os.Stderr))
}

func realMain(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "db" {
		return records.Command(context.Background(), args[1:], getenv, migrations, stdout, stderr)
	}
	flags := flag.NewFlagSet("notifications", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	listenAddr := flags.String("listen", "", "address to serve on when run on its own, such as 127.0.0.1:8081 or 127.0.0.1:0 for any free port; core gives a managed plugin a socket of its own")
	printManifest := flags.Bool("manifest", false, "print the plugin manifest as JSON and exit")
	probe := flags.Bool("probe", false, "ask this plugin, serving on its address, whether it is ready, and exit 0 if so; for container health checks")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stdout, usage)
			return 0
		}
		fmt.Fprintf(stderr, "notifications: %v\n\n%s", err, usage)
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "notifications: unexpected argument %q\n\n%s", flags.Arg(0), usage)
		return 2
	}
	if *printManifest {
		return writeManifest(stdout, stderr, getenv("KIGUMI_PLUGIN_NAME"))
	}
	logs.Setup(stderr, getenv)
	logs.Propagate(getenv("KIGUMI_CORE")) // calls to core carry the request's id and trace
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

	addr, err := listener.Address(*listenAddr, getenv)
	if err != nil {
		fmt.Fprintf(stderr, "notifications: %v\n", err)
		return 2
	}
	if *probe {
		return listener.Probe(addr, getenv("KIGUMI_TOKEN"), stderr)
	}
	kept, err := records.FromEnv(getenv)
	if err != nil {
		fmt.Fprintf(stderr, "notifications: %v\n", err)
		return 2
	}
	if err := runServer(addr, getenv("KIGUMI_PLUGIN_NAME"), getenv("KIGUMI_TOKEN"), kept, getenv("KIGUMI_CONFIG"), getenv("KIGUMI_CORE"), getenv("KIGUMI_BASE_URL")); err != nil {
		fmt.Fprintf(stderr, "notifications: %v\n", err)
		return 1
	}
	return 0
}

func runServer(addr, name, token string, kept records.Options, rawConfig, core, baseURL string) error {
	switch {
	case token == "":
		return errors.New("KIGUMI_TOKEN is required")
	case core == "":
		return errors.New("KIGUMI_CORE is required")
	}
	if name == "" {
		name = defaultPluginName
	}
	kept.Migrations = migrations
	db, err := records.Open(context.Background(), kept)
	if err != nil {
		return err
	}
	defer db.Close()
	s := newServer(name, token, db, core, baseURL)
	if raw := strings.TrimSpace(rawConfig); raw != "" {
		if err := s.applyConfig([]byte(raw)); err != nil {
			slog.Error("ignoring invalid KIGUMI_CONFIG; waiting for config from core", "err", err)
		}
	}

	ln, cleanup, err := listener.Open(addr)
	if err != nil {
		return err
	}
	defer cleanup()

	hs := &http.Server{Handler: logs.Middleware(s), ReadHeaderTimeout: 10 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	go s.events.Run(ctx)
	changed := make(chan struct{}, 1)
	if core != "" {
		// A NotificationPolicy or Schedule that changed is read again at
		// once, not when its cache expires.
		w := catalog.NewWatcher(strings.TrimRight(core, "/"), token, catalog.WatcherOptions{})
		s.policies.Watch(w, policyKind)
		s.schedules.Watch(w, scheduleKind)
		// How each policy routes, and whether it or a schedule holds
		// anything back now, shows on their pages.
		s.status = catalog.NewStatusReporter(strings.TrimRight(core, "/"), token)
		w.On([]string{policyKind, scheduleKind}, func(catalog.Change) {
			select {
			case changed <- struct{}{}:
			default:
			}
		})
		go w.Run(ctx)
		go s.status.Run(ctx)
	}
	var tending sync.WaitGroup
	tending.Go(func() { db.Lead(ctx, "tend", func(ctx context.Context) { s.tend(ctx, changed) }) })
	tending.Go(func() { s.work(ctx) })
	errc := make(chan error, 1)
	go func() { errc <- hs.Serve(ln) }()
	slog.Info("listening", "addr", ln.Addr().String())

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err = hs.Shutdown(shutdown)
	tending.Wait() // what is being sent is recorded before the database closes
	return err
}
