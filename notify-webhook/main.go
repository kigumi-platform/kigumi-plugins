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
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/tracing"
)

const usage = `usage:
  notify-webhook [--listen ADDR] [--data-dir DIR]   run the plugin server
  notify-webhook --manifest                         print the manifest as JSON (for kigumi validate)
  notify-webhook -h                                 show this help

Environment: KIGUMI_TOKEN (required), KIGUMI_CORE (to read Webhook entities from
the catalog), KIGUMI_LISTEN (unix:<path>, overrides --listen), KIGUMI_DATA_DIR
(where it remembers what it sent), KIGUMI_CONFIG (JSON config; core also pushes
it over HTTP).
`

func main() {
	os.Exit(realMain(os.Args[1:], os.Getenv, os.Stdout, os.Stderr))
}

func realMain(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("notify-webhook", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	listenAddr := flags.String("listen", "127.0.0.1:9119", "listen address (external mode)")
	dataDir := flags.String("data-dir", getenv("KIGUMI_DATA_DIR"), "data directory")
	printManifest := flags.Bool("manifest", false, "print the plugin manifest as JSON and exit")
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
	shutdownTracing, err := tracing.Setup(context.Background(), tracing.Options{Version: pluginVersion})
	if err != nil {
		slog.Warn("cannot send spans; going on without", "err", err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		shutdownTracing(ctx)
	}()

	addr := *listenAddr
	if l := getenv("KIGUMI_LISTEN"); l != "" {
		addr = l
	}
	if err := runServer(addr, getenv("KIGUMI_PLUGIN_NAME"), getenv("KIGUMI_TOKEN"), *dataDir, getenv("KIGUMI_CONFIG"), getenv("KIGUMI_CORE")); err != nil {
		fmt.Fprintf(stderr, "notify-webhook: %v\n", err)
		return 1
	}
	return 0
}

func runServer(addr, name, token, dataDir, rawConfig, core string) error {
	switch {
	case token == "":
		return errors.New("KIGUMI_TOKEN is required")
	case dataDir == "":
		return errors.New("no data directory: set KIGUMI_DATA_DIR or pass --data-dir")
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return err
	}
	s, err := newServer(token, dataDir)
	if err != nil {
		return err
	}
	if name != "" {
		s.name = name
	}
	s.catalog.Core = strings.TrimRight(core, "/")
	if s.catalog.Core == "" {
		slog.Warn("KIGUMI_CORE is not set; no webhooks can be read from the catalog")
	}
	applyStartupConfig(s, rawConfig)

	ln, cleanup, err := listen(addr)
	if err != nil {
		return err
	}
	defer cleanup()

	hs := &http.Server{Handler: logs.Middleware(s), ReadHeaderTimeout: 10 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	errc := make(chan error, 1)
	go func() { errc <- hs.Serve(ln) }()
	if s.catalog.Core != "" {
		// A Webhook that changed is read again at once, not after hooksTTL.
		w := catalog.NewWatcher(s.catalog.Core, token, catalog.WatcherOptions{})
		s.hooks.Watch(w, webhookKind)
		go w.Run(ctx)
		// How each Webhook's deliveries go shows on its page.
		s.status = catalog.NewStatusReporter(s.catalog.Core, token)
		go s.status.Run(ctx)
		go s.reconcile(ctx, w)
	}
	slog.Info("listening", "addr", addr)

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return hs.Shutdown(shutdown)
}

// listen opens addr: "unix:<path>" for a unix socket, otherwise a TCP address.
func listen(addr string) (net.Listener, func(), error) {
	path, ok := strings.CutPrefix(addr, "unix:")
	if !ok {
		ln, err := net.Listen("tcp", addr)
		return ln, func() {}, err
	}
	// Remove a stale socket left by a crashed run, but never anything else.
	if st, err := os.Lstat(path); err == nil && st.Mode().Type() == fs.ModeSocket {
		os.Remove(path)
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		return nil, nil, err
	}
	return ln, func() { os.Remove(path) }, nil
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
