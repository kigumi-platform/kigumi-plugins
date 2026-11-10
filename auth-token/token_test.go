package main

import (
	"strings"
	"testing"
)

func TestToken(t *testing.T) {
	seen := map[string]bool{}
	for range 200 {
		tok, err := newToken()
		if err != nil {
			t.Fatal(err)
		}
		if len(tok) != tokenLen || !strings.HasPrefix(tok, tokenPrefix) || !wellFormed(tok) {
			t.Fatalf("token %q is not well formed", tok)
		}
		if seen[tok] {
			t.Fatalf("token %q made twice", tok)
		}
		seen[tok] = true
	}
}

func TestWellFormed(t *testing.T) {
	tok, _ := newToken()
	flip := func(i int) string {
		b := []byte(tok)
		if b[i] == 'a' {
			b[i] = 'b'
		} else {
			b[i] = 'a'
		}
		return string(b)
	}
	for name, s := range map[string]string{
		"empty":           "",
		"no prefix":       "xyz_" + tok[4:],
		"short":           tok[:len(tok)-1],
		"long":            tok + "a",
		"secret changed":  flip(10),
		"checksum change": flip(len(tok) - 1),
		"not base62":      tok[:10] + "-" + tok[11:],
	} {
		if wellFormed(s) {
			t.Errorf("%s: %q is well formed", name, s)
		}
	}
}

func TestHMACKey(t *testing.T) {
	a, b := testKey("a"), testKey("b")
	if a.id == b.id || len(a.id) != 8 || strings.Contains(string(a.key), a.id) {
		t.Errorf("ids %q %q", a.id, b.id)
	}
	if h := a.sum("kgm_x"); len(h) != 64 || h == a.sum("kgm_y") || h == b.sum("kgm_x") {
		t.Errorf("sum %q", h)
	}
}
