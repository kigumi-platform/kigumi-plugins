package main

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	cookieName  = "kigumi_session"
	keyFileName = "session.key"
	keyLen      = 32
)

// loadOrCreateKey returns the HMAC key, generating it (mode 0600) on first start.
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

// signer creates and verifies session tokens: base64url(payload).base64url(HMAC-SHA256(key, payload)).
type signer struct {
	key []byte
	now func() time.Time
}

type sessionPayload struct {
	Sub string `json:"sub"`
	Iat int64  `json:"iat"` // issued at, unix seconds
	Exp int64  `json:"exp"`
	Pwf string `json:"pwf"` // password fingerprint, see fingerprint
}

var b64 = base64.RawURLEncoding

func (s *signer) mac(payload []byte) []byte {
	h := hmac.New(sha256.New, s.key)
	h.Write(payload)
	return h.Sum(nil)
}

// fingerprint binds a session to one password hash: the first 16 bytes of
// HMAC-SHA256(key, hash), so changing the password invalidates the session.
func (s *signer) fingerprint(passwordHash string) string {
	return b64.EncodeToString(s.mac([]byte(passwordHash))[:16])
}

func (s *signer) sign(sub, passwordHash string, ttl time.Duration) string {
	now := s.now()
	payload, _ := json.Marshal(sessionPayload{Sub: sub, Iat: now.Unix(), Exp: now.Add(ttl).Unix(), Pwf: s.fingerprint(passwordHash)})
	return b64.EncodeToString(payload) + "." + b64.EncodeToString(s.mac(payload))
}

// verify returns the payload of a correctly signed, unexpired token.
func (s *signer) verify(token string) (sessionPayload, bool) {
	var sp sessionPayload
	p, sig, ok := strings.Cut(token, ".")
	if !ok || strings.Contains(sig, ".") {
		return sessionPayload{}, false
	}
	payload, err := b64.DecodeString(p)
	if err != nil {
		return sessionPayload{}, false
	}
	got, err := b64.DecodeString(sig)
	if err != nil || !hmac.Equal(got, s.mac(payload)) {
		return sessionPayload{}, false
	}
	if err := json.Unmarshal(payload, &sp); err != nil || sp.Sub == "" {
		return sessionPayload{}, false
	}
	if s.now().Unix() >= sp.Exp {
		return sessionPayload{}, false
	}
	return sp, true
}

// fromCookies finds a valid session in the values of Cookie request headers.
func (s *signer) fromCookies(headers []string) (sessionPayload, bool) {
	r := http.Request{Header: http.Header{"Cookie": headers}}
	for _, c := range r.Cookies() {
		if c.Name != cookieName {
			continue
		}
		if sp, ok := s.verify(c.Value); ok {
			return sp, true
		}
	}
	return sessionPayload{}, false
}

func sessionCookie(value string, ttl time.Duration, secure bool) *http.Cookie {
	return &http.Cookie{
		Name:     cookieName,
		Value:    value,
		Path:     "/",
		MaxAge:   int(ttl / time.Second),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   secure,
	}
}

func clearCookie(secure bool) *http.Cookie {
	c := sessionCookie("", 0, secure)
	c.MaxAge = -1 // serialises as Max-Age=0
	return c
}
