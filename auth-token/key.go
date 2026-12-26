package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"

	records "kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

const (
	defaultKeyFile = "token.key" // in the data directory, when keyFile is unset
)

// hmacKey hashes tokens: what is kept of a token is its HMAC-SHA256 under
// the key, so the database alone cannot even confirm that a token found
// elsewhere is real.
type hmacKey struct {
	id  string // names the key in the database: a hash of it, never the key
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

func readKey(path string) (hmacKey, error) { return asKey(records.KeyFile(path)) }

func asKey(b []byte, err error) (hmacKey, error) {
	if err != nil {
		return hmacKey{}, err
	}
	return newHMACKey(b), nil
}

// loadKeys answers the current key, then the previous ones: keyFile, or
// the data directory's own key when it is unset.
func loadKeys(dataDir string, cfg *config) ([]hmacKey, error) {
	var keys []hmacKey
	var cur hmacKey
	var err error
	switch {
	case cfg.KeyFile != "":
		cur, err = readKey(cfg.KeyFile)
	case dataDir != "":
		cur, err = asKey(records.EnsureKeyFile(filepath.Join(dataDir, defaultKeyFile)))
	default:
		err = errors.New("keyFile is required when the plugin has no data directory")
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
