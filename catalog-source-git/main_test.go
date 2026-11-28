package main

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestBuiltBinaryEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs the binary")
	}
	_, url := newRemote(t, map[string]string{"svc/catalog-info.yaml": group("dev") + "---\n" + group("ops")})
	bin := filepath.Join(t.TempDir(), "catalog-source-git")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	sockDir, err := os.MkdirTemp("", "cf")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(sockDir)
	sock := filepath.Join(sockDir, "s.sock")

	var stderr strings.Builder
	srv := exec.Command(bin)
	srv.Env = append(os.Environ(), "KIGUMI_LISTEN=unix:"+sock, "KIGUMI_TOKEN=secret-token", "KIGUMI_PLUGIN_NAME=catalog-source-git", "KIGUMI_CONFIG=", "KIGUMI_DATA_DIR="+filepath.Join(t.TempDir(), "data"))
	srv.Stderr = &stderr
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- srv.Wait() }()
	defer srv.Process.Kill()

	client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", sock)
	}}, Timeout: 10 * time.Second}
	do := func(method, path, body, token string) (int, string) {
		req, _ := http.NewRequest(method, "http://plugin"+path, strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(sock); err == nil {
			break
		}
		select {
		case err := <-exited:
			t.Fatalf("exited early: %v\n%s", err, stderr.String())
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("no socket\n%s", stderr.String())
		}
		time.Sleep(10 * time.Millisecond)
	}

	if code, _ := do("GET", "/_kigumi/health", "", ""); code != 401 {
		t.Fatalf("no token: %d", code)
	}
	if code, _ := do("GET", "/_kigumi/health", "", "secret-token"); code != 503 {
		t.Fatalf("health before config: %d", code)
	}
	cfg, _ := json.Marshal(map[string]any{"url": url, "interval": "5s"})
	if code, body := do("PUT", "/_kigumi/config", string(cfg), "secret-token"); code != 204 {
		t.Fatalf("config: %d %s", code, body)
	}
	eventually(t, "cloned", func() bool {
		code, _ := do("GET", "/_kigumi/health", "", "secret-token")
		return code == 200
	})
	code, body := do("GET", "/_kigumi/cap/catalog-source.v1/documents", "", "secret-token")
	var d documentsResp
	if code != 200 || json.Unmarshal([]byte(body), &d) != nil || len(d.Items) != 2 || d.Items[0].Location != "svc/catalog-info.yaml" {
		t.Fatalf("documents: %d %s", code, body)
	}

	srv.Process.Signal(syscall.SIGTERM)
	select {
	case err := <-exited:
		if err != nil {
			t.Fatalf("unclean exit: %v\n%s", err, stderr.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("did not exit on SIGTERM")
	}
	if _, err := os.Stat(sock); !os.IsNotExist(err) {
		t.Error("socket not removed on shutdown")
	}
}

func TestRealMainErrors(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	var out, errb strings.Builder
	if code := realMain([]string{"-h"}, env(nil), &out, &errb); code != 0 || !strings.Contains(out.String(), "usage") {
		t.Errorf("-h: %d %q", code, out.String())
	}
	out.Reset()
	errb.Reset()
	if code := realMain([]string{"extra"}, env(nil), &out, &errb); code != 2 {
		t.Errorf("extra arg: %d", code)
	}
	errb.Reset()
	if code := realMain([]string{"-listen", "127.0.0.1:0"}, env(nil), &out, &errb); code != 1 || !strings.Contains(errb.String(), "KIGUMI_TOKEN") {
		t.Errorf("no token: %d %q", code, errb.String())
	}
	errb.Reset()
	if code := realMain([]string{"-listen", "127.0.0.1:0"}, env(map[string]string{"KIGUMI_TOKEN": "x"}), &out, &errb); code != 1 || !strings.Contains(errb.String(), "data directory") {
		t.Errorf("no data dir: %d %q", code, errb.String())
	}
}
