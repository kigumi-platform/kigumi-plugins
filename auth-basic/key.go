package main

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

const (
	keyFileName = "session.key"
	keyLen      = 32
)

// loadOrCreateKey returns the key fingerprints are made with, generating it
// (mode 0600) on first start.
func loadOrCreateKey(dir string) ([]byte, error) {
	path := filepath.Join(dir, keyFileName)
	for range 2 {
		b, err := os.ReadFile(path)
		if err == nil {
			if len(b) != keyLen {
				return nil, fmt.Errorf("%s: expected %d bytes, found %d", keyFileName, keyLen, len(b))
			}
			return b, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		key := make([]byte, keyLen)
		if _, err := rand.Read(key); err != nil {
			return nil, err
		}
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, fs.ErrExist) {
			continue // another process created it first; read theirs
		}
		if err != nil {
			return nil, err
		}
		_, werr := f.Write(key)
		if cerr := f.Close(); werr == nil {
			werr = cerr
		}
		if werr != nil {
			os.Remove(path)
			return nil, werr
		}
		return key, nil
	}
	return nil, fmt.Errorf("could not create %s", keyFileName)
}

// fingerprint names one password hash of a user without revealing it: the
// first 16 bytes of HMAC-SHA256(key, hash). A sign-in hands it to core as
// its externalId, and the session check compares it with the user's current
// hash, so changing the password, or the key, ends the user's sessions.
func fingerprint(key []byte, passwordHash string) string {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(passwordHash))
	return base64.RawURLEncoding.EncodeToString(h.Sum(nil)[:16])
}
