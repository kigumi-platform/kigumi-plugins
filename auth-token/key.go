package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
)

const (
	defaultKeyFile = "token.key" // in the data directory, when keyFile is unset
	minKeyBytes    = 32
)

// hmacKey hashes tokens: what is kept of a token is its HMAC-SHA256 under
// the key, so tokens.json alone cannot even confirm that a token found
// elsewhere is real.
type hmacKey struct {
	id  string // names the key in tokens.json: a hash of it, never the key
	key []byte
}

func newHMACKey(b []byte) hmacKey {
	sum := sha256.Sum256(append([]byte("kigumi auth-token key id\x00"), b...))
	return hmacKey{id: hex.EncodeToString(sum[:4]), key: b}
}

// sum is tok's HMAC-SHA256 under k, in hex.
func (k hmacKey) sum(tok string) string {
	m := hmac.New(sha256.New, k.key)
	m.Write([]byte(tok))
	return hex.EncodeToString(m.Sum(nil))
}

// readKey reads a key file: at least minKeyBytes bytes, surrounding space
// trimmed, such as 64 hex characters.
func readKey(path string) (hmacKey, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return hmacKey{}, err
	}
	b = bytes.TrimSpace(b)
	if len(b) < minKeyBytes {
		return hmacKey{}, fmt.Errorf("%s: a key needs at least %d bytes, such as the output of openssl rand -hex 32", path, minKeyBytes)
	}
	if st, err := os.Stat(path); err == nil && st.Mode().Perm()&0o077 != 0 {
		slog.Warn("the token key file can be read by other users; make it readable by this plugin only", "path", path, "mode", st.Mode().Perm())
	}
	return newHMACKey(b), nil
}

// ensureKey reads the key at path, first writing a new random one there
// if there is none.
func ensureKey(path string) (hmacKey, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return hmacKey{}, err
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return hmacKey{}, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	switch {
	case errors.Is(err, os.ErrExist):
		return readKey(path)
	case err != nil:
		return hmacKey{}, err
	}
	_, err = f.WriteString(hex.EncodeToString(raw) + "\n")
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(path)
		return hmacKey{}, err
	}
	slog.Info("made a new token key", "path", path)
	return readKey(path)
}

// loadKeys answers the current key, then the previous ones: keyFile, or
// the data directory's own key when it is unset.
func loadKeys(dataDir string, cfg *config) ([]hmacKey, error) {
	var keys []hmacKey
	var cur hmacKey
	var err error
	if cfg.KeyFile == "" {
		cur, err = ensureKey(filepath.Join(dataDir, defaultKeyFile))
	} else {
		cur, err = readKey(cfg.KeyFile)
	}
	if err != nil {
		return nil, fmt.Errorf("token key: %w", err)
	}
	keys = append(keys, cur)
	for _, p := range cfg.PreviousKeyFiles {
		k, err := readKey(p)
		if err != nil {
			return nil, fmt.Errorf("previous token key: %w", err)
		}
		if k.id != cur.id {
			keys = append(keys, k)
		}
	}
	return keys, nil
}
