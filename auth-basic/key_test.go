package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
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

func TestFingerprint(t *testing.T) {
	k1, k2 := []byte("0123456789abcdef0123456789abcdef"), []byte("fedcba9876543210fedcba9876543210")
	a := fingerprint(k1, "$2a$12$hash-a")
	if a == "" || a != fingerprint(k1, "$2a$12$hash-a") {
		t.Fatalf("%q not stable", a)
	}
	if a == fingerprint(k1, "$2a$12$hash-b") || a == fingerprint(k2, "$2a$12$hash-a") {
		t.Error("the same fingerprint for another hash or key")
	}
	if strings.Contains(a, "hash") {
		t.Error("the fingerprint shows the hash")
	}
}
