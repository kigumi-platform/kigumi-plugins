package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRealMainArgs(t *testing.T) {
	cases := []struct {
		name string
		args []string
		env  map[string]string
		code int
	}{
		{"help", []string{"-h"}, nil, 0},
		{"unknown flag", []string{"-nope"}, nil, 2},
		{"extra arg", []string{"x"}, nil, 2},
		{"no token", []string{"-listen", "127.0.0.1:0"}, map[string]string{"KIGUMI_CORE": "http://c"}, 1},
		{"no address", nil, map[string]string{"KIGUMI_TOKEN": "t", "KIGUMI_CORE": "http://c"}, 2},
		{"no core", []string{"-listen", "127.0.0.1:0"}, map[string]string{"KIGUMI_TOKEN": "t"}, 1},
	}
	for _, tc := range cases {
		var out, errb strings.Builder
		got := realMain(tc.args, func(k string) string { return tc.env[k] }, &out, &errb)
		if got != tc.code {
			t.Errorf("%s: code %d, want %d (%s)", tc.name, got, tc.code, errb.String())
		}
	}
}

func TestBuiltBinaryEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs the binary")
	}
	bin := filepath.Join(t.TempDir(), "permission-rbac")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	sockDir, err := os.MkdirTemp("", "pr")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(sockDir)
	sock := filepath.Join(sockDir, "s.sock")
	core := newFakeCore(t)
	key := core.addKey(testKid)
	policies := t.TempDir()
	write(t, filepath.Join(policies, "p.yaml"), testPolicies)

	var stderr strings.Builder
	srv := exec.Command(bin)
	srv.Env = append(os.Environ(), "KIGUMI_LISTEN=unix:"+sock, "KIGUMI_TOKEN=secret-token", "KIGUMI_PLUGIN_NAME="+testPlugin,
		"KIGUMI_CORE="+core.srv.URL, "KIGUMI_CONFIG=")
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
	do := func(method, path, body, token string, hdr ...string) (int, string) {
		req, _ := http.NewRequest(method, "http://plugin"+path, strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		for i := 0; i+1 < len(hdr); i += 2 {
			req.Header.Set(hdr[i], hdr[i+1])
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
	if code, body := do("PUT", "/_kigumi/config", `{"sources":[{"files":{"dir":"`+policies+`"}}]}`, "secret-token"); code != 204 {
		t.Fatalf("config: %d %s", code, body)
	}
	if code, _ := do("GET", "/_kigumi/health", "", "secret-token"); code != 200 {
		t.Fatalf("health after config: %d", code)
	}
	id := mint(t, tokenSpec{sub: "user:default/bob", key: key})
	code, body := do("POST", "/_kigumi/cap/permission.v1/authorize", `{"checks":[{"permission":"catalog.entity.read"}]}`, "secret-token", "X-Kigumi-Identity", id)
	if code != 200 || !strings.Contains(body, `"allow":true`) {
		t.Fatalf("authorize: %d %s", code, body)
	}
}
