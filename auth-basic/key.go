package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
)

// fingerprint names one password hash of a user without revealing it: the
// first 16 bytes of HMAC-SHA256(key, hash). A sign-in hands it to core as
// its externalId, and the session check compares it with the user's current
// hash, so changing the password, or the key, ends the user's sessions.
func fingerprint(key []byte, passwordHash string) string {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(passwordHash))
	return base64.RawURLEncoding.EncodeToString(h.Sum(nil)[:16])
}

// fingerprintOf is u's password's fingerprint under the session key.
func (s *store) fingerprintOf(ctx context.Context, u *User) (string, error) {
	key, err := s.sessionKey(ctx)
	if err != nil {
		return "", err
	}
	return fingerprint(key, u.PasswordHash), nil
}
