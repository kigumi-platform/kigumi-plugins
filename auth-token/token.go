package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"hash/crc32"
	"strings"
)

// A token is tokenPrefix, secretLen random base62 characters (about 190
// bits) and a checksum of both, checksumLen base62 characters of their
// CRC32. The prefix lets secret scanners find leaked tokens and the
// checksum lets them, and this plugin, tell a token from random text
// without a lookup.
const (
	tokenPrefix = "kgm_"
	secretLen   = 32
	checksumLen = 6
	tokenLen    = len(tokenPrefix) + secretLen + checksumLen
	hintLen     = len(tokenPrefix) + 4 // shown to tell tokens apart
	base62      = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
)

// newToken returns a new random token.
func newToken() (string, error) {
	var b strings.Builder
	b.WriteString(tokenPrefix)
	buf := make([]byte, 64)
	for b.Len() < len(tokenPrefix)+secretLen {
		if _, err := rand.Read(buf); err != nil {
			return "", err
		}
		for _, c := range buf {
			// 248 is the largest multiple of 62 below 256: rejecting the
			// rest keeps every character equally likely.
			if c < 248 && b.Len() < len(tokenPrefix)+secretLen {
				b.WriteByte(base62[c%62])
			}
		}
	}
	body := b.String()
	return body + checksum(body), nil
}

// checksum is the base62 CRC32 of s, checksumLen characters.
func checksum(s string) string {
	n := crc32.ChecksumIEEE([]byte(s))
	out := make([]byte, checksumLen)
	for i := checksumLen - 1; i >= 0; i-- {
		out[i] = base62[n%62]
		n /= 62
	}
	return string(out)
}

// wellFormed reports whether tok looks like a token of this plugin: the
// prefix, the length, base62 characters and a matching checksum.
func wellFormed(tok string) bool {
	if len(tok) != tokenLen || !strings.HasPrefix(tok, tokenPrefix) {
		return false
	}
	for i := len(tokenPrefix); i < len(tok); i++ {
		if strings.IndexByte(base62, tok[i]) < 0 {
			return false
		}
	}
	body := tok[:len(tok)-checksumLen]
	return checksum(body) == tok[len(body):]
}

// hashToken is what is kept of a token: its SHA-256, in hex. A token has
// enough entropy that a fast hash is safe.
func hashToken(tok string) string {
	sum := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(sum[:])
}

// newID returns a token's public id: 16 hex characters.
func newID() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
