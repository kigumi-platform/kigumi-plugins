// Command notify-webhook is kigumi's webhook channel: it provides
// notify-channel.v1, so the notifications hub can send groups'
// notifications to named HTTP endpoints, such as a chat or incident tool.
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

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/audit"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/buildinfo"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog/observed"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/envfile"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/listener"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/serviceaccount"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/tracing"
)

const usage = `usage:
  notify-webhook [--listen ADDR] [--data-dir DIR]   run the plugin server
  notify-webhook --manifest                         print the manifest as JSON (for kigumi validate)
  notify-webhook --probe                            exit 0 if the plugin serving on its address is ready (container health checks)
  notify-webhook db status|migrate|check            look at or change its database (kigumi db runs it)
  notify-webhook -h                                 show this help

Environment: KIGUMI_TOKEN (required; or KIGUMI_TOKEN_FILE, a file holding it), KIGUMI_CORE (to read Webhook entities from
the catalog), KIGUMI_LISTEN (unix:<path>, overrides --listen), KIGUMI_DATA_DIR
(where it remembers what it sent), KIGUMI_CONFIG (JSON config; core also pushes
it over HTTP).
`

func main() {
	os.Exit(realMain(os.Args[1:], envfile.Getenv(os.Getenv), os.Stdout, os.Stderr))
}

func realMain(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "db" {
		return store.Command(context.Background(), args[1:], getenv, migrations, stdout, stderr)
	}
	flags := flag.NewFlagSet("notify-webhook", flag.ContinueOnError)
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
		fmt.Fprintf(stderr, "notify-webhook: %v\n\n%s", err, usage)
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "notify-webhook: unexpected argument %q\n\n%s", flags.Arg(0), usage)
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
		fmt.Fprintf(stderr, "notify-webhook: %v\n", err)
		return 2
	}
	if *probe {
		return listener.Probe(addr, getenv("KIGUMI_TOKEN"), stderr)
	}
	records, err := store.FromEnv(getenv)
	if err != nil {
		fmt.Fprintf(stderr, "notify-webhook: %v\n", err)
		return 2
	}
	records.DataDir = *dataDir
	if err := runServer(addr, getenv("KIGUMI_PLUGIN_NAME"), getenv("KIGUMI_TOKEN"), records, getenv("KIGUMI_CONFIG"), getenv("KIGUMI_CORE"), getenv("KIGUMI_BASE_URL")); err != nil {
		fmt.Fprintf(stderr, "notify-webhook: %v\n", err)
		return 1
	}
	return 0
}

func runServer(addr, name, token string, records store.Options, rawConfig, core, baseURL string) error {
	switch {
	case token == "":
		return errors.New("KIGUMI_TOKEN is required")
	}
	records.Migrations = migrations
	db, err := store.Open(context.Background(), records)
	if err != nil {
		return err
	}
	defer db.Close()
	s := newServer(token, db)
	if name != "" {
		s.name = name
	}
	s.catalog.Core = strings.TrimRight(core, "/")
	s.types.core, s.authz.Core, s.baseURL = s.catalog.Core, s.catalog.Core, baseURL
	if s.catalog.Core == "" {
		slog.Warn("KIGUMI_CORE is not set; no webhooks can be read from the catalog")
	}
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
	var sending chan struct{} // closed once events out have stopped
	if s.catalog.Core != "" {
		// An outgoing webhook that changed is read again at once, not after hooksTTL.
		w := catalog.NewWatcher(s.catalog.Core, token, catalog.WatcherOptions{})
		s.hooks.Watch(w, webhookKind)
		go w.Run(ctx)
		// How each outgoing webhook's deliveries go shows on its page.
		s.status = catalog.NewStatusReporter(s.catalog.Core, token)
		go s.status.Run(ctx)
		go s.reconcile(ctx, w)
		go observed.Run(ctx, s.db, s.status)
		// Events out: the subscriptions, read again at each change, and
		// the exporter, which queues the events they take and sends them.
		s.subs.Watch(w, subscriptionKind)
		s.assume = serviceaccount.NewAssumer(s.catalog.Core, token, nil)
		s.audit = audit.New(s.catalog.Core, token)
		go s.audit.Run(ctx)
		s.exporter = newExporter(s, db)
		w.On(nil, func(catalog.Change) { s.allow.forget() }) // policies, or what they are about, may have changed
		changed := s.watchSubscriptions(w)
		sending = make(chan struct{})
		go func() { defer close(sending); s.exporter.run(ctx, changed) }()
	}
	slog.Info("listening", "addr", ln.Addr().String())

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err = hs.Shutdown(shutdown)
	if sending != nil {
		// What is being sent is recorded, and another replica goes on at once.
		select {
		case <-sending:
		case <-shutdown.Done():
			slog.Warn("stopping before an event was sent; it is sent at the next start")
		}
	}
	return err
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
