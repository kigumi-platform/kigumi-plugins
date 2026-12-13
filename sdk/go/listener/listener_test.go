package listener

import (
	"bytes"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAddress(t *testing.T) {
	env := func(v string) func(string) string {
		return func(k string) string {
			if k == Env {
				return v
			}
			return ""
		}
	}
	for _, tc := range []struct{ flag, env, want string }{
		{"127.0.0.1:9101", "", "127.0.0.1:9101"},
		{"127.0.0.1:9101", "unix:/run/x.sock", "unix:/run/x.sock"}, // core's wins
		{"", "unix:/run/x.sock", "unix:/run/x.sock"},
	} {
		if got, err := Address(tc.flag, env(tc.env)); err != nil || got != tc.want {
			t.Errorf("Address(%q) with %q = %q, %v; want %q", tc.flag, tc.env, got, err, tc.want)
		}
	}
	if _, err := Address("", env("")); !errors.Is(err, ErrNoAddress) {
		t.Errorf("no address: %v", err)
	}
}

func TestOpen(t *testing.T) {
	ln, closeFn, err := Open("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if ln.Addr().String() == "127.0.0.1:0" {
		t.Error("Addr is not the port chosen")
	}
	ln.Close()
	closeFn()

	path := filepath.Join(t.TempDir(), "p.sock")
	for range 2 { // the second opens over the first's socket, as after a crash
		ln, _, err = Open("unix:" + path)
		if err != nil {
			t.Fatal(err)
		}
		ln.Close()
	}
	ln, closeFn, err = Open("unix:" + path)
	if err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("socket mode %v, %v", st.Mode(), err)
	}
	ln.Close()
	closeFn()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Error("close left the socket")
	}

	file := filepath.Join(t.TempDir(), "f")
	os.WriteFile(file, nil, 0o600)
	if _, _, err := Open("unix:" + file); err == nil {
		t.Error("opened over a file that is not a socket")
	}
	if _, err := os.Stat(file); err != nil {
		t.Error("removed a file that is not a socket")
	}
}

func TestProbe(t *testing.T) {
	status := http.StatusOK
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/_kigumi/health" || r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(status)
	})}
	tcp, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(t.TempDir(), "p.sock")
	unix, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(tcp)
	go srv.Serve(unix)
	defer srv.Close()
	_, port, _ := net.SplitHostPort(tcp.Addr().String())

	for _, addr := range []string{tcp.Addr().String(), ":" + port, "0.0.0.0:" + port, "unix:" + sock} {
		var out bytes.Buffer
		if code := Probe(addr, "tok", &out); code != 0 {
			t.Errorf("Probe(%q) = %d (%s); want 0", addr, code, out.String())
		}
	}
	var out bytes.Buffer
	if Probe(tcp.Addr().String(), "wrong", &out) != 1 || !strings.Contains(out.String(), "401") {
		t.Errorf("wrong token: %q", out.String())
	}
	status = http.StatusServiceUnavailable
	out.Reset()
	if Probe(tcp.Addr().String(), "tok", &out) != 1 || !strings.Contains(out.String(), "503") {
		t.Errorf("not ready: %q", out.String())
	}
	out.Reset()
	if Probe("unix:"+filepath.Join(t.TempDir(), "none.sock"), "tok", &out) != 1 || out.Len() == 0 {
		t.Errorf("nothing listening: %q", out.String())
	}
}
