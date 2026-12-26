package main

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	records "kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

const (
	cookieName = "kigumi_guest"
	keyLen     = 32
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

var migrations = records.MustLoad(migrationFiles, "migrations")

// newSigner signs with the key db keeps, the same for every replica. With
// no db the key is random and lasts until the process exits, so guest
// sessions end with it.
func newSigner(db *records.DB) *signer {
	s := &signer{now: time.Now}
	if db != nil {
		keys := records.NewKeys(db, "keys")
		s.key = func(ctx context.Context) ([]byte, error) { return keys.Get(ctx, "session", keyLen) }
		return s
	}
	key := make([]byte, keyLen)
	rand.Read(key) // never fails; see crypto/rand
	s.key = func(context.Context) ([]byte, error) { return key, nil }
	return s
}

// signer creates and verifies guest tokens:
// base64url(payload).base64url(HMAC-SHA256(key, payload)). A token says only
// "this browser chose to be a guest until exp"; it names nobody.
type signer struct {
	key func(context.Context) ([]byte, error)
	now func() time.Time
}

type guestPayload struct {
	Iat int64 `json:"iat"` // issued at, unix seconds
	Exp int64 `json:"exp"`
}

var b64 = base64.RawURLEncoding

func mac(key, payload []byte) []byte {
	h := hmac.New(sha256.New, key)
	h.Write(payload)
	return h.Sum(nil)
}

func (s *signer) sign(ctx context.Context, ttl time.Duration) (string, error) {
	key, err := s.key(ctx)
	if err != nil {
		return "", err
	}
	now := s.now()
	payload, _ := json.Marshal(guestPayload{Iat: now.Unix(), Exp: now.Add(ttl).Unix()})
	return b64.EncodeToString(payload) + "." + b64.EncodeToString(mac(key, payload)), nil
}

// verify reports whether token is correctly signed, unexpired and, with ttl
// lowered since it was issued, still within ttl of its issue time.
func (s *signer) verify(key []byte, token string, ttl time.Duration) bool {
	p, sig, ok := strings.Cut(token, ".")
	if !ok || strings.Contains(sig, ".") {
		return false
	}
	payload, err := b64.DecodeString(p)
	if err != nil {
		return false
	}
	got, err := b64.DecodeString(sig)
	if err != nil || !hmac.Equal(got, mac(key, payload)) {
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
func (s *signer) fromCookies(ctx context.Context, headers []string, ttl time.Duration) (bool, error) {
	r := http.Request{Header: http.Header{"Cookie": headers}}
	for _, c := range r.Cookies() {
		if c.Name != cookieName {
			continue
		}
		key, err := s.key(ctx)
		if err != nil {
			return false, err
		}
		if s.verify(key, c.Value, ttl) {
			return true, nil
		}
	}
	return false, nil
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
