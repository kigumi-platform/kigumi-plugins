// Command software-source-upload is a kigumi plugin that provides
// software-source.v1 from SBOMs sent to it: for what a service runs that has
// no image in a registry kigumi reads, or an image that has no SBOM there.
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
  software-source-upload [--listen ADDR]   run the plugin server
  software-source-upload --manifest        print the manifest as JSON (for kigumi validate)
  software-source-upload db ...            look after the records: software-source-upload db -h
  software-source-upload --probe           exit 0 if the plugin serving on its address is ready (container health checks)
  software-source-upload -h                show this help

Environment: KIGUMI_TOKEN (required; or KIGUMI_TOKEN_FILE, a file holding it), KIGUMI_CORE (required), KIGUMI_LISTEN
(unix:<path>, overrides --listen), KIGUMI_CONFIG, KIGUMI_DATA_DIR.
`

func main() {
	os.Exit(realMain(os.Args[1:], envfile.Getenv(os.Getenv), os.Stdout, os.Stderr))
}

func realMain(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "db" {
		return store.Command(context.Background(), args[1:], getenv, migrations, stdout, stderr)
	}
	flags := flag.NewFlagSet("software-source-upload", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	listen := flags.String("listen", "", "address to serve on when run on its own, such as 127.0.0.1:8081 or 127.0.0.1:0 for any free port; core gives a managed plugin a socket of its own")
	printManifest := flags.Bool("manifest", false, "print the plugin manifest as JSON and exit")
	probe := flags.Bool("probe", false, "ask this plugin, serving on its address, whether it is ready, and exit 0 if so; for container health checks")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stdout, usage)
			return 0
		}
		fmt.Fprintf(stderr, "software-source-upload: %v\n\n%s", err, usage)
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "software-source-upload: unexpected argument %q\n\n%s", flags.Arg(0), usage)
		return 2
	}
	if *printManifest {
		return writeManifest(stdout, stderr, getenv("KIGUMI_PLUGIN_NAME"))
	}
	logs.Setup(stderr, getenv)
	logs.Propagate(getenv("KIGUMI_CORE")) // calls to core carry the request's id and trace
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
		fmt.Fprintf(stderr, "software-source-upload: %v\n", err)
		return 2
	}
	if *probe {
		return listener.Probe(addr, getenv("KIGUMI_TOKEN"), stderr)
	}
	records, err := store.FromEnv(getenv)
	if err != nil {
		fmt.Fprintf(stderr, "software-source-upload: %v\n", err)
		return 2
	}
	if err := runServer(addr, getenv("KIGUMI_PLUGIN_NAME"), getenv("KIGUMI_TOKEN"), records, getenv("KIGUMI_CONFIG"), getenv("KIGUMI_CORE")); err != nil {
		fmt.Fprintf(stderr, "software-source-upload: %v\n", err)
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
	s := newServer(name, token, core, db)
	if raw := strings.TrimSpace(rawConfig); raw != "" && raw != "{}" {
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
	errc := make(chan error, 1)
	go func() { errc <- hs.Serve(ln) }()
	ended := make(chan struct{})
	go func() { s.run(ctx); close(ended) }()
	slog.Info("listening", "addr", ln.Addr().String())

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	err = hs.Shutdown(shutdown)
	select {
	case <-ended:
	case <-shutdown.Done():
	}
	return err
}

func writeManifest(stdout, stderr io.Writer, name string) int {
	s := &server{name: defaultPluginName}
	if name != "" {
		s.name = name
	}
	if err := encode(stdout, s.manifest()); err != nil {
		fmt.Fprintf(stderr, "software-source-upload: %v\n", err)
		return 1
	}
	return 0
}
