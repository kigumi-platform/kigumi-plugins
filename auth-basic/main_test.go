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

	"golang.org/x/crypto/bcrypt"
)

func TestBuiltBinaryEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs the binary")
	}
	bin := filepath.Join(t.TempDir(), "auth-basic")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	sockDir, err := os.MkdirTemp("", "ab")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(sockDir)
	sock := filepath.Join(sockDir, "s.sock")
	dataDir := filepath.Join(t.TempDir(), "data")

	// Add a user through the CLI with a real (cost 12) hash.
	add := exec.Command(bin, "users", "add", "alice", "--groups", "dev", "--data-dir", dataDir)
	add.Stdin = strings.NewReader("wonderland1\nwonderland1\n")
	if out, err := add.CombinedOutput(); err != nil {
		t.Fatalf("users add: %v\n%s", err, out)
	}
	f, err := readUsers(dataDir)
	if err != nil || len(f.Users) != 1 {
		t.Fatalf("%v %+v", err, f)
	}
	if c, _ := bcrypt.Cost([]byte(f.Users[0].PasswordHash)); c != 12 {
		t.Fatalf("hash cost %d, want 12", c)
	}

	var stderr strings.Builder
	srv := exec.Command(bin)
	srv.Env = append(os.Environ(), "KIGUMI_LISTEN=unix:"+sock, "KIGUMI_TOKEN=secret-token", "KIGUMI_DATA_DIR="+dataDir, "KIGUMI_CONFIG=", "KIGUMI_PLUGIN_NAME=auth-basic")
	srv.Stderr = &stderr
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- srv.Wait() }()
	defer func() { srv.Process.Kill() }()

	client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", sock)
	}}, Timeout: 10 * time.Second}
	call := func(method, path, body, token string) (int, string) {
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
		if time.Now().After(deadline) {
			t.Fatalf("socket never appeared; stderr: %s", stderr.String())
		}
		time.Sleep(20 * time.Millisecond)
	}

	if code, _ := call("GET", "/_kigumi/manifest", "", ""); code != 401 {
		t.Errorf("no token: %d", code)
	}
	code, body := call("GET", "/_kigumi/manifest", "", "secret-token")
	var m map[string]any
	if code != 200 || json.Unmarshal([]byte(body), &m) != nil || m["name"] != "auth-basic" || m["mount"] != "/auth" {
		t.Fatalf("manifest %d %s", code, body)
	}
	if code, _ := call("GET", "/_kigumi/health", "", "secret-token"); code != 503 {
		t.Errorf("health before config: %d", code)
	}
	if code, _ := call("PUT", "/_kigumi/config", `{"sessionTTL":"1h"}`, "secret-token"); code != 204 {
		t.Fatalf("config: %d", code)
	}
	if code, _ := call("GET", "/_kigumi/health", "", "secret-token"); code != 200 {
		t.Errorf("health after config: %d", code)
	}
	req := `{"method":"GET","path":"/","host":"h","headers":{"Authorization":["Basic YWxpY2U6d29uZGVybGFuZDE="]}}`
	code, body = call("POST", "/_kigumi/cap/auth.v1/authenticate", req, "secret-token")
	if code != 200 || !strings.Contains(body, `"sub":"alice"`) || !strings.Contains(body, `"dev"`) {
		t.Fatalf("authenticate %d %s", code, body)
	}

	srv.Process.Signal(syscall.SIGTERM)
	select {
	case err := <-exited:
		if err != nil {
			t.Errorf("exit after SIGTERM: %v\n%s", err, stderr.String())
		}
	case <-time.After(10 * time.Second):
		t.Error("did not exit on SIGTERM")
	}
}

func TestServerRequiresToken(t *testing.T) {
	var out, errb strings.Builder
	code := realMain([]string{"--data-dir", t.TempDir(), "-listen", "127.0.0.1:0"}, func(string) string { return "" }, strings.NewReader(""), &out, &errb)
	if code == 0 || !strings.Contains(errb.String(), "KIGUMI_TOKEN") {
		t.Fatalf("%d %q", code, errb.String())
	}
}

func TestServerRequiresDataDir(t *testing.T) {
	var out, errb strings.Builder
	env := func(k string) string {
		if k == "KIGUMI_TOKEN" {
			return "t"
		}
		return ""
	}
	code := realMain([]string{"-listen", "127.0.0.1:0"}, env, strings.NewReader(""), &out, &errb)
	if code == 0 || !strings.Contains(errb.String(), "data") {
		t.Fatalf("%d %q", code, errb.String())
	}
}

func TestHelpFlag(t *testing.T) {
	var out, errb strings.Builder
	code := realMain([]string{"-h"}, func(string) string { return "" }, strings.NewReader(""), &out, &errb)
	if code != 0 || !strings.Contains(out.String(), "auth-basic users") {
		t.Fatalf("%d %q %q", code, out.String(), errb.String())
	}
}
