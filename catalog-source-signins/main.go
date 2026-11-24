// Command catalog-source-signins is a kigumi catalog source of the users
// who sign in: core tells it of each sign-in (signin-observer.v1), and it
// provides catalog-source.v1 with a User entity for each user, and a Group
// for each of their groups, as observed documents that yield to any other
// source's definition.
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

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/tracing"
)

const usage = `usage:
  catalog-source-signins [--listen ADDR]   run the plugin server
  catalog-source-signins --manifest        print the manifest as JSON (for kigumi validate)
  catalog-source-signins -h                show this help

Environment: KIGUMI_TOKEN (required), KIGUMI_DATA_DIR (required: who signed
in), KIGUMI_LISTEN (unix:<path>, overrides --listen), KIGUMI_CONFIG (JSON
config; core also pushes it over HTTP).
`

func main() {
	os.Exit(realMain(os.Args[1:], os.Getenv, os.Stdout, os.Stderr))
}

func realMain(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("catalog-source-signins", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	listenAddr := flags.String("listen", "127.0.0.1:9116", "listen address (external mode)")
	printManifest := flags.Bool("manifest", false, "print the plugin manifest as JSON and exit")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stdout, usage)
			return 0
		}
		fmt.Fprintf(stderr, "catalog-source-signins: %v\n\n%s", err, usage)
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "catalog-source-signins: unexpected argument %q\n\n%s", flags.Arg(0), usage)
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
	if err := runServer(addr, getenv("KIGUMI_PLUGIN_NAME"), getenv("KIGUMI_TOKEN"), getenv("KIGUMI_DATA_DIR"), getenv("KIGUMI_CONFIG")); err != nil {
		fmt.Fprintf(stderr, "catalog-source-signins: %v\n", err)
		return 1
	}
	return 0
}

func runServer(addr, name, token, dataDir, rawConfig string) error {
	if token == "" {
		return errors.New("KIGUMI_TOKEN is required")
	}
	if dataDir == "" {
		return errors.New("KIGUMI_DATA_DIR is required")
	}
	s, err := newServer(token, dataDir, time.Now)
	if err != nil {
		return err
	}
	if name != "" {
		s.name = name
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

// applyStartupConfig applies KIGUMI_CONFIG. Every key has a default, so the
// plugin runs with them until core pushes its config; only a non-empty
// invalid value is an error.
func applyStartupConfig(s *server, rawConfig string) {
	raw := strings.TrimSpace(rawConfig)
	if raw == "" {
		return
	}
	if err := s.applyConfig([]byte(raw)); err != nil {
		slog.Error("ignoring invalid KIGUMI_CONFIG; waiting for config from core", "err", err)
	}
}
