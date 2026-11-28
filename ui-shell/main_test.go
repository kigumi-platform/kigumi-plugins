package main

import (
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/listener"
)

func TestRealMainArgs(t *testing.T) {
	cases := []struct {
		name   string
		args   []string
		env    map[string]string
		code   int
		stdout string
		stderr string
	}{
		{"help", []string{"-h"}, nil, 0, "usage:", ""},
		{"unknown flag", []string{"-nope"}, nil, 2, "", "usage:"},
		{"extra arg", []string{"x"}, nil, 2, "", "unexpected argument"},
		{"no token", []string{"-listen", "127.0.0.1:0"}, nil, 1, "", "KIGUMI_TOKEN is required"},
	}
	for _, tc := range cases {
		var out, errb strings.Builder
		got := realMain(tc.args, func(k string) string { return tc.env[k] }, &out, &errb)
		if got != tc.code {
			t.Errorf("%s: code %d, want %d (%s)", tc.name, got, tc.code, errb.String())
		}
		if !strings.Contains(out.String(), tc.stdout) || !strings.Contains(errb.String(), tc.stderr) {
			t.Errorf("%s: stdout %q stderr %q", tc.name, out.String(), errb.String())
		}
	}
}

func TestListenUnixAndTCP(t *testing.T) {
	ln, cleanup, err := listener.Open("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ln.Close()
	cleanup()
	ln, cleanup, err = listener.Open("unix:" + t.TempDir() + "/s.sock")
	if err != nil {
		t.Fatal(err)
	}
	ln.Close()
	cleanup()
}

func TestStartupConfig(t *testing.T) {
	s := newServer("ui-shell", "t")
	for _, raw := range []string{"", "{}", "  {}  ", `{"colors":{"primary":"red"}}`, "garbage"} {
		applyStartupConfig(s, raw)
		if s.current() != nil {
			t.Errorf("%q should wait", raw)
		}
	}
	applyStartupConfig(s, `{"title":"X"}`)
	if s.current() == nil {
		t.Error("valid startup config not applied")
	}
}
