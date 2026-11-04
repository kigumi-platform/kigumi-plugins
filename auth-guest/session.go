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
	cookieName  = "kigumi_guest"
	keyFileName = "guest.key"
	keyLen      = 32
)

// loadOrCreateKey returns the HMAC key kept in dir, generating it (mode 0600)
// on first start. With no dir the key is random and lasts until the process
// exits, so guest cookies end with it.
func loadOrCreateKey(dir string) ([]byte, error) {
	if dir == "" {
		key := make([]byte, keyLen)
		_, err := rand.Read(key)
		return key, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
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

// signer creates and verifies guest tokens:
// base64url(payload).base64url(HMAC-SHA256(key, payload)). A token says only
// "this browser chose to be a guest until exp"; it names nobody.
type signer struct {
	key []byte
	now func() time.Time
}

type guestPayload struct {
	Iat int64 `json:"iat"` // issued at, unix seconds
	Exp int64 `json:"exp"`
}

var b64 = base64.RawURLEncoding

func (s *signer) mac(payload []byte) []byte {
	h := hmac.New(sha256.New, s.key)
	h.Write(payload)
	return h.Sum(nil)
}

func (s *signer) sign(ttl time.Duration) string {
	now := s.now()
	payload, _ := json.Marshal(guestPayload{Iat: now.Unix(), Exp: now.Add(ttl).Unix()})
	return b64.EncodeToString(payload) + "." + b64.EncodeToString(s.mac(payload))
}

// verify reports whether token is correctly signed, unexpired and, with ttl
// lowered since it was issued, still within ttl of its issue time.
func (s *signer) verify(token string, ttl time.Duration) bool {
	p, sig, ok := strings.Cut(token, ".")
	if !ok || strings.Contains(sig, ".") {
		return false
	}
	payload, err := b64.DecodeString(p)
	if err != nil {
		return false
	}
	got, err := b64.DecodeString(sig)
	if err != nil || !hmac.Equal(got, s.mac(payload)) {
		return false
	}
	var gp guestPayload
	if err := json.Unmarshal(payload, &gp); err != nil || gp.Iat == 0 {
		return false
	}
	now := s.now().Unix()
	return now < gp.Exp && now < gp.Iat+int64(ttl/time.Second)
}

// fromCookies reports whether the Cookie request headers hold a valid guest token.
func (s *signer) fromCookies(headers []string, ttl time.Duration) bool {
	r := http.Request{Header: http.Header{"Cookie": headers}}
	for _, c := range r.Cookies() {
		if c.Name == cookieName && s.verify(c.Value, ttl) {
			return true
		}
	}
	return false
}

func guestCookie(value string, ttl time.Duration, secure bool) *http.Cookie {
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
	c := guestCookie("", 0, secure)
	c.MaxAge = -1 // serialises as Max-Age=0
	return c
}
