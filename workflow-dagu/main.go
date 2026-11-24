// Command workflow-dagu is a kigumi plugin that starts catalog Workflows in
// Dagu: it provides workflow.v1, describing their fields from the DAG's params
// and starting runs labelled from the entity.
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
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/tracing"
)

const usage = `usage:
  workflow-dagu [--listen ADDR]   run the plugin server
  workflow-dagu --manifest        print the manifest as JSON (for kigumi validate)
  workflow-dagu -h                show this help

Server environment: KIGUMI_TOKEN (required), KIGUMI_LISTEN (unix:<path>, overrides
--listen), KIGUMI_CONFIG, KIGUMI_DATA_DIR (where finished runs and pauses are
remembered; without it, runs are not told of and schedules not paused).
`

func main() {
	os.Exit(realMain(os.Args[1:], os.Getenv, os.Stdout, os.Stderr))
}

func realMain(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("workflow-dagu", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	listen := flags.String("listen", "127.0.0.1:9109", "listen address (external mode)")
	printManifest := flags.Bool("manifest", false, "print the plugin manifest as JSON and exit")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stdout, usage)
			return 0
		}
		fmt.Fprintf(stderr, "workflow-dagu: %v\n\n%s", err, usage)
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "workflow-dagu: unexpected argument %q\n\n%s", flags.Arg(0), usage)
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
	if err := runServer(addr, getenv("KIGUMI_PLUGIN_NAME"), getenv("KIGUMI_TOKEN"), getenv("KIGUMI_CONFIG"), getenv("KIGUMI_CORE"), getenv("KIGUMI_DATA_DIR")); err != nil {
		fmt.Fprintf(stderr, "workflow-dagu: %v\n", err)
		return 1
	}
	return 0
}

func runServer(addr, name, token, rawConfig, core, dataDir string) error {
	if token == "" {
		return errors.New("KIGUMI_TOKEN is required")
	}
	s := newServer(token)
	if name != "" {
		s.name = name
	}
	s.core = strings.TrimRight(core, "/")
	s.authz.Core = s.core
	s.catalog.Core = s.core
	if s.core == "" {
		slog.Warn("KIGUMI_CORE is not set; workflows are unavailable")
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

	if dataDir != "" && s.core != "" {
		w, err := openWatcher(dataDir, s.now())
		if err != nil {
			return err
		}
		s.watcher = w
	} else {
		slog.Info("no KIGUMI_DATA_DIR; finished runs are not told of")
	}
	if dataDir != "" {
		p, err := openPauses(dataDir)
		if err != nil {
			return err
		}
		s.pauses = p
	} else {
		slog.Info("no KIGUMI_DATA_DIR; schedules cannot be paused here")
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
	if s.core != "" {
		// A Workflow that changed is read again at once.
		w := catalog.NewWatcher(s.core, token, catalog.WatcherOptions{})
		s.workflows.Watch(w, "workflow")
		// Whether Dagu has each Workflow's DAG, and how it last ran, shows
		// on its page.
		s.status = catalog.NewStatusReporter(s.core, token)
		s.startStatus(ctx, w)
		go w.Run(ctx)
		// Runs that change, and schedules paused or resumed, are told to
		// browsers through core's event hub.
		s.events = events.NewPublisher(s.core, token)
		go s.events.Run(ctx)
		go s.watchRuns(ctx)
	}
	if s.pauses != nil {
		go s.resumePauses(ctx)
	}
	if s.watcher != nil {
		go s.watch(ctx)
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
