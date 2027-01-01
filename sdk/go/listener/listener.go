// Package listener opens the address a plugin serves on. A managed plugin
// is told it by core, as KIGUMI_LISTEN=unix:<path> (a socket of its own in
// core's private folder), so it needs no port; an external plugin is told
// it by whoever deploys it, with -listen or KIGUMI_LISTEN. A plugin never
// picks one itself: an address fixed in its code is one another plugin
// may have fixed too.
package listener

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"syscall"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/memlimit"
)

// Env is the variable core sets to the address a managed plugin serves on.
const Env = "KIGUMI_LISTEN"

// StopEnv is the variable core sets to "true" when it keeps a managed
// plugin's standard input open for as long as it runs.
const StopEnv = "KIGUMI_STOP_WITH_STDIN"

// stopWith waits until in ends, as core does, then has the plugin stop as if
// core had asked: a plugin that stayed would keep its records locked.
func stopWith(in io.Reader) {
	io.Copy(io.Discard, in)
	slog.Warn("core is gone; stopping")
	syscall.Kill(os.Getpid(), syscall.SIGTERM)
}

// ErrNoAddress is Address's error when the plugin was given none.
var ErrNoAddress = errors.New("no address to serve on: core sets " + Env + " for a managed plugin; run it on its own with -listen, such as -listen 127.0.0.1:9101, or -listen 127.0.0.1:0 for any free port")

// Address is the address to serve on: KIGUMI_LISTEN when set, else flag,
// the plugin's -listen; ErrNoAddress when neither is.
func Address(flag string, getenv func(string) string) (string, error) {
	if a := getenv(Env); a != "" {
		return a, nil
	}
	if flag != "" {
		return flag, nil
	}
	return "", ErrNoAddress
}

// Open listens on addr: "unix:<path>" for a unix socket, readable by its
// owner only, else a TCP address. close removes the socket. A socket left
// at path by a run that crashed is removed first, never anything else.
// As every plugin serves through it, it also has Go keep to the container's
// memory limit (memlimit), and stops the plugin when core is gone (StopEnv).
// The listener's Addr is where it listens, the port chosen for ":0".
func Open(addr string) (ln net.Listener, close func(), err error) {
	memlimit.Follow()
	if os.Getenv(StopEnv) == "true" {
		go stopWith(os.Stdin)
	}
	path, ok := strings.CutPrefix(addr, "unix:")
	if !ok {
		ln, err := net.Listen("tcp", addr)
		return ln, func() {}, err
	}
	if st, err := os.Lstat(path); err == nil && st.Mode().Type() == fs.ModeSocket {
		os.Remove(path)
	}
	if ln, err = net.Listen("unix", path); err != nil {
		return nil, nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		return nil, nil, err
	}
	return ln, func() { os.Remove(path) }, nil
}

// ProbeTimeout bounds Probe: a probe that waits longer than the platform's
// own timeout would be killed instead of answering.
const ProbeTimeout = 5 * time.Second

// Probe asks the plugin serving on addr for its GET /_kigumi/health, with
// the plugin's own token, and is the exit code of a plugin's -probe flag:
// 0 when it answers 200 (ready), 1 otherwise, saying why on stderr. It
// lets a container check its plugin without a shell, curl or the token in
// a probe's spec: a Kubernetes exec probe or a Docker HEALTHCHECK runs the
// plugin's own binary with -probe. A wildcard host (":8080", "0.0.0.0")
// is asked on loopback.
func Probe(addr, token string, stderr io.Writer) int {
	network, address := "tcp", addr
	if path, ok := strings.CutPrefix(addr, "unix:"); ok {
		network, address = "unix", path
	} else if host, port, err := net.SplitHostPort(addr); err == nil {
		if ip := net.ParseIP(host); host == "" || ip != nil && ip.IsUnspecified() {
			host = "127.0.0.1"
			if ip != nil && ip.To4() == nil {
				host = "::1"
			}
		}
		address = net.JoinHostPort(host, port)
	}
	ctx, cancel := context.WithTimeout(context.Background(), ProbeTimeout)
	defer cancel()
	dial := func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, address)
	}
	client := &http.Client{Transport: &http.Transport{DialContext: dial, DisableKeepAlives: true}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://plugin/_kigumi/health", nil)
	if err != nil {
		fmt.Fprintf(stderr, "probe: %v\n", err)
		return 1
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.Do(req)
	if err != nil {
		fmt.Fprintf(stderr, "probe: %v\n", err)
		return 1
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintf(stderr, "probe: not ready: %s\n", resp.Status)
		return 1
	}
	return 0
}
