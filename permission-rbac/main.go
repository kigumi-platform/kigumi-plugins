// Command permission-rbac is a kigumi plugin providing permission.v1 from
// role, role binding and policy documents, with a small read-only UI.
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
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/envfile"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/listener"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/tracing"
)

const defaultPluginName = "permission-rbac"

const usage = `usage:
  permission-rbac [--listen ADDR]   run the plugin server
  permission-rbac --manifest        print the manifest as JSON (for kigumi validate)
  permission-rbac --probe           exit 0 if the plugin serving on its address is ready (container health checks)
  permission-rbac -h                show this help

Environment: KIGUMI_TOKEN (required; or KIGUMI_TOKEN_FILE, a file holding it), KIGUMI_CORE (core's local URL, required;
identity keys are fetched from <KIGUMI_CORE>/_kigumi/jwks), KIGUMI_PLUGIN_NAME
(default permission-rbac; the audience of identity tokens), KIGUMI_LISTEN
(unix:<path>, overrides --listen), KIGUMI_CONFIG (JSON config; core also pushes
it over HTTP).
`

func main() {
	os.Exit(realMain(os.Args[1:], envfile.Getenv(os.Getenv), os.Stdout, os.Stderr))
}

func realMain(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("permission-rbac", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	listenAddr := flags.String("listen", "", "address to serve on when run on its own, such as 127.0.0.1:8081 or 127.0.0.1:0 for any free port; core gives a managed plugin a socket of its own")
	printManifest := flags.Bool("manifest", false, "print the plugin manifest as JSON and exit")
	probe := flags.Bool("probe", false, "ask this plugin, serving on its address, whether it is ready, and exit 0 if so; for container health checks")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stdout, usage)
			return 0
		}
		fmt.Fprintf(stderr, "permission-rbac: %v\n\n%s", err, usage)
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "permission-rbac: unexpected argument %q\n\n%s", flags.Arg(0), usage)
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
		fmt.Fprintf(stderr, "permission-rbac: %v\n", err)
		return 2
	}
	if *probe {
		return listener.Probe(addr, getenv("KIGUMI_TOKEN"), stderr)
	}
	name := getenv("KIGUMI_PLUGIN_NAME")
	if name == "" {
		name = defaultPluginName
	}
	if err := runServer(addr, name, getenv("KIGUMI_TOKEN"), getenv("KIGUMI_CORE"), getenv("KIGUMI_CONFIG")); err != nil {
		fmt.Fprintf(stderr, "permission-rbac: %v\n", err)
		return 1
	}
	return 0
}

func runServer(addr, name, token, core, rawConfig string) error {
	if token == "" {
		return errors.New("KIGUMI_TOKEN is required")
	}
	if core == "" {
		return errors.New("KIGUMI_CORE is required")
	}
	s := newServer(name, token, core, nil)
	defer s.Close()
	s.core = &coreClient{base: strings.TrimRight(core, "/"), token: token}
	// Whether each policy entity is in force shows on its page, from the
	// first load on.
	s.status = catalog.NewStatusReporter(strings.TrimRight(core, "/"), token)
	s.audit = audit.New(strings.TrimRight(core, "/"), token)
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
	w := catalog.NewWatcher(strings.TrimRight(core, "/"), token, catalog.WatcherOptions{})
	w.On(catalogKinds, s.catalogChanged)
	go w.Run(ctx)
	go s.status.Run(ctx)
	go s.audit.Run(ctx)
	go s.watchDeclared(ctx)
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
