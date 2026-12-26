package store

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
)

const minKeyBytes = 32

// KeyFile reads a key that is kept apart from the database it protects: at
// least 32 bytes, surrounding space trimmed, such as 64 hex characters.
func KeyFile(path string) ([]byte, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	b = bytes.TrimSpace(b)
	if len(b) < minKeyBytes {
		return nil, fmt.Errorf("%s: a key needs at least %d bytes, such as the output of openssl rand -hex 32", path, minKeyBytes)
	}
	if st, err := os.Stat(path); err == nil && st.Mode().Perm()&0o077 != 0 {
		slog.Warn("a key file can be read by other users; make it readable by this plugin only", "path", path, "mode", st.Mode().Perm())
	}
	return b, nil
}

// EnsureKeyFile is KeyFile, first writing a new random key at path when
// there is none.
func EnsureKeyFile(path string) ([]byte, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	switch {
	case errors.Is(err, os.ErrExist):
		return KeyFile(path)
	case err != nil:
		return nil, err
	}
	raw := make([]byte, minKeyBytes)
	rand.Read(raw) // never fails; see crypto/rand
	_, err = f.WriteString(hex.EncodeToString(raw) + "\n")
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		os.Remove(path)
		return nil, err
	}
	slog.Info("made a new key", "path", path)
	return KeyFile(path)
}
