// Command audit is a kigumi plugin that keeps core's audit trail of recent
// weeks in a store of its own, as an audit sink (audit-sink.v1), and shows
// it: an Audit page to search and export it, and an Audit tab on catalog
// entities with what was done to each and by each user.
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
	records "kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/tracing"
)

const usage = `usage:
  audit [--listen ADDR]   run the plugin server
  audit db status|migrate|check   look at or change its database (kigumi db runs it)
  audit --manifest        print the manifest as JSON (for kigumi validate)
  audit --probe           exit 0 if the plugin serving on its address is ready (container health checks)
  audit -h                show this help

Server environment: KIGUMI_TOKEN (required; or KIGUMI_TOKEN_FILE, a file holding it), KIGUMI_DATA_DIR or
KIGUMI_DATABASE_URL (required: where events are kept), KIGUMI_CORE, KIGUMI_LISTEN (unix:<path>, overrides --listen), KIGUMI_CONFIG.
`

func main() {
	os.Exit(realMain(os.Args[1:], envfile.Getenv(os.Getenv), os.Stdout, os.Stderr))
}

func realMain(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "db" {
		return records.Command(context.Background(), args[1:], getenv, migrations, stdout, stderr)
	}
	flags := flag.NewFlagSet("audit", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	listen := flags.String("listen", "", "address to serve on when run on its own, such as 127.0.0.1:8081 or 127.0.0.1:0 for any free port; core gives a managed plugin a socket of its own")
	printManifest := flags.Bool("manifest", false, "print the plugin manifest as JSON and exit")
	probe := flags.Bool("probe", false, "ask this plugin, serving on its address, whether it is ready, and exit 0 if so; for container health checks")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stdout, usage)
			return 0
		}
		fmt.Fprintf(stderr, "audit: %v\n\n%s", err, usage)
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "audit: unexpected argument %q\n\n%s", flags.Arg(0), usage)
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
		fmt.Fprintf(stderr, "audit: %v\n", err)
		return 2
	}
	if *probe {
		return listener.Probe(addr, getenv("KIGUMI_TOKEN"), stderr)
	}
	kept, err := records.FromEnv(getenv)
	if err != nil {
		fmt.Fprintf(stderr, "audit: %v\n", err)
		return 2
	}
	kept.Migrations = migrations
	if err := runServer(addr, getenv("KIGUMI_PLUGIN_NAME"), getenv("KIGUMI_TOKEN"), kept, getenv("KIGUMI_CONFIG"), getenv("KIGUMI_CORE")); err != nil {
		fmt.Fprintf(stderr, "audit: %v\n", err)
		return 1
	}
	return 0
}

func runServer(addr, name, token string, kept records.Options, rawConfig, core string) error {
	switch {
	case token == "":
		return errors.New("KIGUMI_TOKEN is required")
	case kept.DataDir == "" && kept.URL == "" && kept.Ask == nil:
		return errors.New("KIGUMI_DATA_DIR or KIGUMI_DATABASE_URL is required: the events are kept there")
	case strings.TrimSpace(core) == "":
		return errors.New("KIGUMI_CORE is required: permissions and identities are checked with core")
	}
	s := newServer(token)
	if name != "" {
		s.name = name
	}
	db, err := records.Open(context.Background(), kept)
	if err != nil {
		return fmt.Errorf("open the store: %w", err)
	}
	defer db.Close()
	s.store = newStore(db)
	s.connect(core)
	if strings.TrimSpace(rawConfig) != "" {
		if err := s.applyConfig([]byte(rawConfig)); err != nil {
			if strings.TrimSpace(rawConfig) == "{}" { // what core sends until it has the manifest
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
	go s.run(ctx)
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
