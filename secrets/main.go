// Command secrets is a kigumi plugin that shows people their secrets: where
// each is kept, how it is and what uses it, never its value. It asks the
// plugins that connect secret backends (secret-store.v1).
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

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/envfile"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/listener"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/tracing"
)

const usage = `usage:
  secrets [--listen ADDR]   run the plugin server
  secrets --manifest        print the manifest as JSON (for kigumi validate)
  secrets --probe           exit 0 if the plugin serving on its address is ready (container health checks)
  secrets -h                show this help

Server environment: KIGUMI_TOKEN (required; or KIGUMI_TOKEN_FILE, a file holding it), KIGUMI_LISTEN (unix:<path>, overrides
--listen), KIGUMI_CONFIG, KIGUMI_CORE and KIGUMI_DATA_DIR (required).
`

func main() {
	os.Exit(realMain(os.Args[1:], envfile.Getenv(os.Getenv), os.Stdout, os.Stderr))
}

func realMain(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("secrets", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	listen := flags.String("listen", "", "address to serve on when run on its own, such as 127.0.0.1:8081 or 127.0.0.1:0 for any free port; core gives a managed plugin a socket of its own")
	printManifest := flags.Bool("manifest", false, "print the plugin manifest as JSON and exit")
	probe := flags.Bool("probe", false, "ask this plugin, serving on its address, whether it is ready, and exit 0 if so; for container health checks")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stdout, usage)
			return 0
		}
		fmt.Fprintf(stderr, "secrets: %v\n\n%s", err, usage)
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "secrets: unexpected argument %q\n\n%s", flags.Arg(0), usage)
		return 2
	}
	if *printManifest {
		return writeManifest(stdout, stderr, getenv("KIGUMI_PLUGIN_NAME"))
	}
	logs.Setup(stderr, getenv)
	logs.Propagate(getenv("KIGUMI_CORE")) // calls to core carry the request's id and trace
	// The plugin's own spans, sent where core says (sdk/go/tracing); without
	// a collector it does nothing, and it never stops the plugin.
	shutdownTracing, err := tracing.Setup(context.Background(), tracing.Options{Version: pluginVersion})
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
		fmt.Fprintf(stderr, "secrets: %v\n", err)
		return 2
	}
	if *probe {
		return listener.Probe(addr, getenv("KIGUMI_TOKEN"), stderr)
	}
	if err := runServer(addr, getenv("KIGUMI_PLUGIN_NAME"), getenv("KIGUMI_TOKEN"), getenv("KIGUMI_DATA_DIR"), getenv("KIGUMI_CONFIG"), getenv("KIGUMI_CORE")); err != nil {
		fmt.Fprintf(stderr, "secrets: %v\n", err)
		return 1
	}
	return 0
}

func runServer(addr, name, token, dataDir, rawConfig, core string) error {
	core = strings.TrimRight(core, "/")
	switch {
	case token == "":
		return errors.New("KIGUMI_TOKEN is required")
	case dataDir == "":
		return errors.New("KIGUMI_DATA_DIR is required: what people were told is kept there")
	case core == "":
		return errors.New("KIGUMI_CORE is required: SecretStores are read through core")
	}
	seen, err := openSeen(dataDir)
	if err != nil {
		return err
	}
	s := newServer(token, core, seen)
	if name != "" {
		s.name = name
	}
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
	var background sync.WaitGroup
	background.Go(func() { s.watch(ctx) })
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
	background.Wait() // the last audit events and events go out
	return err
}
