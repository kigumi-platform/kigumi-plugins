// Package listener opens the address a plugin serves on. A managed plugin
// is told it by core, as KIGUMI_LISTEN=unix:<path> (a socket of its own in
// core's private folder), so it needs no port; an external plugin is told
// it by whoever deploys it, with -listen or KIGUMI_LISTEN. A plugin never
// picks one itself: an address fixed in its code is one another plugin
// may have fixed too.
package listener

import (
	"errors"
	"io/fs"
	"net"
	"os"
	"strings"
)

// Env is the variable core sets to the address a managed plugin serves on.
const Env = "KIGUMI_LISTEN"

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
// The listener's Addr is where it listens, the port chosen for ":0".
func Open(addr string) (ln net.Listener, close func(), err error) {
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
