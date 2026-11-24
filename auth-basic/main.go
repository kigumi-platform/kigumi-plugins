// Command auth-basic is a kigumi plugin providing auth.v1 with username and
// password users kept in its own data directory.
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
  auth-basic [--listen ADDR] [--data-dir DIR]  run the plugin server
  auth-basic users <command> [--data-dir DIR]  manage users
  auth-basic --manifest                        print the manifest as JSON (for kigumi validate)
  auth-basic -h                                show this help

Server environment: KIGUMI_TOKEN (required), KIGUMI_LISTEN (unix:<path>, overrides
--listen), KIGUMI_DATA_DIR, KIGUMI_CONFIG, KIGUMI_CORE (where sign-ins are handed to).

` + usersUsage

func main() {
	os.Exit(realMain(os.Args[1:], os.Getenv, os.Stdin, os.Stdout, os.Stderr))
}

func realMain(args []string, getenv func(string) string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "users" {
		return runUsers(args[1:], stdin, stdout, stderr)
	}
	flags := flag.NewFlagSet("auth-basic", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	listen := flags.String("listen", "127.0.0.1:9100", "listen address (external mode)")
	printManifest := flags.Bool("manifest", false, "print the plugin manifest as JSON and exit")
	dataDir := flags.String("data-dir", getenv("KIGUMI_DATA_DIR"), "data directory")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stdout, usage)
			return 0
		}
		fmt.Fprintf(stderr, "auth-basic: %v\n\n%s", err, usage)
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "auth-basic: unexpected argument %q\n\n%s", flags.Arg(0), usage)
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

	addr := *listen
	if l := getenv("KIGUMI_LISTEN"); l != "" {
		addr = l
	}
	if err := runServer(addr, getenv("KIGUMI_PLUGIN_NAME"), getenv("KIGUMI_TOKEN"), *dataDir, getenv("KIGUMI_CONFIG"), getenv("KIGUMI_CORE")); err != nil {
		fmt.Fprintf(stderr, "auth-basic: %v\n", err)
		return 1
	}
	return 0
}

func runServer(addr, name, token, dataDir, rawConfig, core string) error {
	if token == "" {
		return errors.New("KIGUMI_TOKEN is required")
	}
	if dataDir == "" {
		return errors.New("no data directory: set KIGUMI_DATA_DIR or pass --data-dir")
	}
	s, err := newServer(token, dataDir)
	if err != nil {
		return err
	}
	if name != "" {
		s.name = name
	}
	s.core = strings.TrimRight(core, "/")
	if s.core == "" {
		slog.Warn("KIGUMI_CORE is not set; browser sign-in is unavailable")
	}
	if s.store.count() == 0 {
		slog.Info("no users: run auth-basic users add <name>")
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
