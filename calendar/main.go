// Command calendar is a kigumi plugin that shows when things happen: the
// catalog's schedules, such as public holidays and business hours, and the
// events of every calendar-source.v1 provider, such as maintenance windows
// or notification mutes, in layers each viewer turns on and off.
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
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/listener"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/tracing"
)

const usage = `usage:
  calendar [--listen ADDR]           run the plugin server
  calendar --manifest                print the manifest as JSON (for kigumi validate)
  calendar --probe                   exit 0 if the plugin serving on its address is ready (container health checks)
  calendar db status|migrate|check   look at or change its database (kigumi db runs it)
  calendar -h                        show this help

Server environment: KIGUMI_TOKEN (or KIGUMI_TOKEN_FILE, a file holding it), KIGUMI_CORE (required), KIGUMI_DATA_DIR (required without a KIGUMI_DATABASE_URL),
KIGUMI_LISTEN (unix:<path>, overrides --listen), KIGUMI_CONFIG.
`

func main() {
	os.Exit(realMain(os.Args[1:], envfile.Getenv(os.Getenv), os.Stdout, os.Stderr))
}

func realMain(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "db" {
		return store.Command(context.Background(), args[1:], getenv, migrations, stdout, stderr)
	}
	flags := flag.NewFlagSet("calendar", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	listen := flags.String("listen", "", "address to serve on when run on its own, such as 127.0.0.1:8081 or 127.0.0.1:0 for any free port; core gives a managed plugin a socket of its own")
	printManifest := flags.Bool("manifest", false, "print the plugin manifest as JSON and exit")
	probe := flags.Bool("probe", false, "ask this plugin, serving on its address, whether it is ready, and exit 0 if so; for container health checks")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stdout, usage)
			return 0
		}
		fmt.Fprintf(stderr, "calendar: %v\n\n%s", err, usage)
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "calendar: unexpected argument %q\n\n%s", flags.Arg(0), usage)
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

	addr, err := listener.Address(*listen, getenv)
	if err != nil {
		fmt.Fprintf(stderr, "calendar: %v\n", err)
		return 2
	}
	if *probe {
		return listener.Probe(addr, getenv("KIGUMI_TOKEN"), stderr)
	}
	records, err := store.FromEnv(getenv)
	if err != nil {
		fmt.Fprintf(stderr, "calendar: %v\n", err)
		return 2
	}
	if err := runServer(addr, getenv("KIGUMI_PLUGIN_NAME"), getenv("KIGUMI_TOKEN"), records, getenv("KIGUMI_CONFIG"), getenv("KIGUMI_CORE")); err != nil {
		fmt.Fprintf(stderr, "calendar: %v\n", err)
		return 1
	}
	return 0
}

func runServer(addr, name, token string, records store.Options, rawConfig, core string) error {
	switch {
	case token == "":
		return errors.New("KIGUMI_TOKEN is required")
	case core == "":
		return errors.New("KIGUMI_CORE is required")
	}
	if name == "" {
		name = defaultPluginName
	}
	records.Migrations = migrations
	db, err := store.Open(context.Background(), records)
	if err != nil {
		return err
	}
	defer db.Close()
	s := newServer(name, token, db, strings.TrimRight(core, "/"))
	if raw := strings.TrimSpace(rawConfig); raw != "" {
		if err := s.applyConfig([]byte(raw)); err != nil {
			if raw == "{}" { // what core sends until it has the manifest
				slog.Info("waiting for configuration from core")
			} else {
				slog.Error("ignoring invalid KIGUMI_CONFIG; waiting for config from core", "err", err)
			}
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
	return hs.Shutdown(shutdown)
}
