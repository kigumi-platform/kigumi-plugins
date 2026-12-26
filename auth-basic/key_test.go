package main

import (
	"strings"
	"testing"
)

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
