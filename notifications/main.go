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
  notifications [--listen ADDR]   run the plugin server
  notifications --manifest        print the manifest as JSON (for kigumi validate)
  notifications -h                show this help

Environment: KIGUMI_TOKEN and KIGUMI_CORE (required), KIGUMI_DATA_DIR
(required: the inboxes), KIGUMI_LISTEN (unix:<path>, overrides --listen),
KIGUMI_CONFIG (JSON config; core also pushes it over HTTP).
`

func main() {
	os.Exit(realMain(os.Args[1:], os.Getenv, os.Stdout, os.Stderr))
}

func realMain(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("notifications", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	listenAddr := flags.String("listen", "127.0.0.1:9118", "listen address (external mode)")
	printManifest := flags.Bool("manifest", false, "print the plugin manifest as JSON and exit")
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
	if err := runServer(addr, getenv("KIGUMI_PLUGIN_NAME"), getenv("KIGUMI_TOKEN"), getenv("KIGUMI_DATA_DIR"), getenv("KIGUMI_CONFIG"), getenv("KIGUMI_CORE"), getenv("KIGUMI_BASE_URL")); err != nil {
		fmt.Fprintf(stderr, "notifications: %v\n", err)
		return 1
	}
	return 0
}

func runServer(addr, name, token, dataDir, rawConfig, core, baseURL string) error {
	switch {
	case token == "":
		return errors.New("KIGUMI_TOKEN is required")
	case core == "":
		return errors.New("KIGUMI_CORE is required")
	case dataDir == "":
		return errors.New("KIGUMI_DATA_DIR is required")
	}
	if name == "" {
		name = defaultPluginName
	}
	s, err := newServer(name, token, dataDir, core, baseURL)
	if err != nil {
		return err
	}
	if raw := strings.TrimSpace(rawConfig); raw != "" {
		if err := s.applyConfig([]byte(raw)); err != nil {
			slog.Error("ignoring invalid KIGUMI_CONFIG; waiting for config from core", "err", err)
		}
	}

	ln, cleanup, err := listen(addr)
	if err != nil {
		return err
	}
	defer cleanup()

	hs := &http.Server{Handler: logs.Middleware(s), ReadHeaderTimeout: 10 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	go s.events.Run(ctx)
	if core != "" {
		// A NotificationPolicy or Schedule that changed is read again at
		// once, not when its cache expires.
		w := catalog.NewWatcher(strings.TrimRight(core, "/"), token, catalog.WatcherOptions{})
		s.policies.Watch(w, policyKind)
		s.schedules.Watch(w, scheduleKind)
		// How each policy routes, and whether it or a schedule holds
		// anything back now, shows on their pages.
		s.status = catalog.NewStatusReporter(strings.TrimRight(core, "/"), token)
		kick := make(chan struct{}, 1)
		w.On([]string{policyKind, scheduleKind}, func(catalog.Change) {
			select {
			case kick <- struct{}{}:
			default:
			}
		})
		go w.Run(ctx)
		go s.status.Run(ctx)
		go s.reconcileStatus(ctx, kick)
	}
	go s.run(ctx, expireEvery)
	go s.work(ctx)
	errc := make(chan error, 1)
	go func() { errc <- hs.Serve(ln) }()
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
