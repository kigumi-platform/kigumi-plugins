package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLoadOrCreateKey(t *testing.T) {
	dir := t.TempDir()
	k1, err := loadOrCreateKey(dir)
	if err != nil || len(k1) != 32 {
		t.Fatalf("%d %v", len(k1), err)
	}
	st, err := os.Stat(filepath.Join(dir, "session.key"))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("mode: %v %v", err, st)
	}
	k2, err := loadOrCreateKey(dir)
	if err != nil || string(k1) != string(k2) {
		t.Fatalf("key not reused: %v", err)
	}
}

func TestLoadKeyRejectsWrongLength(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "session.key"), []byte("short"), 0o600)
	if _, err := loadOrCreateKey(dir); err == nil {
		t.Fatal("accepted short key")
	}
}

func testSigner() *signer {
	return &signer{key: []byte("0123456789abcdef0123456789abcdef"), now: func() time.Time { return time.Unix(1_000_000, 0) }}
}

func TestSessionSignVerify(t *testing.T) {
	s := testSigner()
	tok := s.sign("alice", "hash1", time.Hour)
	sp, ok := s.verify(tok)
	if !ok || sp.Sub != "alice" || sp.Iat != 1_000_000 || sp.Exp != 1_000_000+3600 || sp.Pwf != s.fingerprint("hash1") {
		t.Fatalf("%+v %v", sp, ok)
	}
	if s.fingerprint("hash1") == s.fingerprint("hash2") {
		t.Error("fingerprint ignores the hash")
	}
	if strings.Count(tok, ".") != 1 {
		t.Errorf("token format %q", tok)
	}
}

func TestSessionTamper(t *testing.T) {
	s := testSigner()
	tok := s.sign("alice", "hash1", time.Hour)
	parts := strings.Split(tok, ".")
	forged := s.sign("mallory", "hash1", time.Hour)
	fp := strings.Split(forged, ".")
	for name, bad := range map[string]string{
		"payload swapped": fp[0] + "." + parts[1],
		"sig truncated":   parts[0] + "." + parts[1][:len(parts[1])-2],
		"no dot":          parts[0],
		"empty":           "",
		"garbage":         "a.b",
		"extra part":      tok + ".x",
	} {
		if _, ok := s.verify(bad); ok {
			t.Errorf("%s accepted", name)
		}
	}
	other := &signer{key: []byte("ffffffffffffffffffffffffffffffff"), now: s.now}
	if _, ok := other.verify(tok); ok {
		t.Error("token verified with a different key")
	}
}

func TestSessionExpiry(t *testing.T) {
	s := testSigner()
	tok := s.sign("alice", "hash1", time.Hour)
	s.now = func() time.Time { return time.Unix(1_000_000, 0).Add(59 * time.Minute) }
	if _, ok := s.verify(tok); !ok {
		t.Fatal("rejected before expiry")
	}
	s.now = func() time.Time { return time.Unix(1_000_000, 0).Add(time.Hour) }
	if _, ok := s.verify(tok); ok {
		t.Fatal("accepted at expiry")
	}
}

func TestSessionFromCookieHeader(t *testing.T) {
	s := testSigner()
	tok := s.sign("alice", "hash1", time.Hour)
	for _, h := range [][]string{
		{"kigumi_session=" + tok},
		{"a=b; kigumi_session=" + tok + "; c=d"},
		{"a=b", "kigumi_session=" + tok},
	} {
		sp, ok := s.fromCookies(h)
		if !ok || sp.Sub != "alice" {
			t.Errorf("%v -> %q %v", h, sp.Sub, ok)
		}
	}
	for _, h := range [][]string{nil, {"other=1"}, {"kigumi_session=bad"}} {
		if _, ok := s.fromCookies(h); ok {
			t.Errorf("%v accepted", h)
		}
	}
}
