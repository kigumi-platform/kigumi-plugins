package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	sessionCookieName = "kigumi_oidc"
	flowCookieName    = "kigumi_oidc_flow"
	sessionsFileName  = "sessions.json"

	// flowTTL is how long a started sign-in may take at the provider.
	flowTTL = 10 * time.Minute
	// maxFlows caps sign-ins in progress, so unauthenticated visitors
	// starting logins cannot grow memory without bound.
	maxFlows = 10000
)

// randomToken returns n random bytes, base64url encoded.
func randomToken(n int) string {
	b := make([]byte, n)
	rand.Read(b) // never fails; see crypto/rand
	return b64.EncodeToString(b)
}

// tokenKey is how a cookie value is stored: its SHA-256, so the sessions
// file does not hold live cookie values.
func tokenKey(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// session is one signed-in browser, kept server-side.
type session struct {
	User    string    `json:"user"`
	Name    string    `json:"name,omitempty"`
	Email   string    `json:"email,omitempty"`
	IDToken string    `json:"idToken"` // for id_token_hint at logout
	Created time.Time `json:"created"`
	Expires time.Time `json:"expires"`
}

// sessionStore keeps sessions in memory and in <data dir>/sessions.json
// (mode 0600), rewritten atomically on every change, so a plugin restart
// does not sign everyone out. Keys are SHA-256 hashes of the cookie values.
type sessionStore struct {
	path string
	now  func() time.Time

	mu sync.Mutex
	m  map[string]session
}

// openSessions loads the sessions file in dir. A missing file is an empty
// store; an unreadable or corrupt one is logged and replaced, since losing
// sessions only means signing in again.
func openSessions(dir string, now func() time.Time) (*sessionStore, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	st := &sessionStore{path: filepath.Join(dir, sessionsFileName), now: now, m: map[string]session{}}
	b, err := os.ReadFile(st.path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, err
	case json.Unmarshal(b, &st.m) != nil:
		slog.Warn("sessions file is corrupt; starting with no sessions", "path", st.path)
		st.m = map[string]session{}
	}
	return st, nil
}

// create stores s and returns the new cookie value.
func (st *sessionStore) create(s session) (string, error) {
	token := randomToken(32)
	st.mu.Lock()
	defer st.mu.Unlock()
	k := tokenKey(token)
	st.m[k] = s
	if err := st.saveLocked(); err != nil {
		delete(st.m, k)
		return "", err
	}
	return token, nil
}

// get returns the session for a cookie value if it exists, has not expired
// and is younger than ttl (so lowering sessionTTL ends older sessions).
func (st *sessionStore) get(token string, ttl time.Duration) (session, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	s, ok := st.m[tokenKey(token)]
	now := st.now()
	if !ok || !now.Before(s.Expires) || !now.Before(s.Created.Add(ttl)) {
		return session{}, false
	}
	return s, true
}

// remove deletes the session for a cookie value and returns it.
func (st *sessionStore) remove(token string) (session, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	k := tokenKey(token)
	s, ok := st.m[k]
	if !ok {
		return session{}, false
	}
	delete(st.m, k)
	if err := st.saveLocked(); err != nil {
		slog.Error("cannot save sessions", "err", err)
	}
	return s, true
}

// saveLocked drops expired sessions and writes the file through a temp file
// and rename. st.mu must be held.
func (st *sessionStore) saveLocked() error {
	now := st.now()
	for k, s := range st.m {
		if !now.Before(s.Expires) {
			delete(st.m, k)
		}
	}
	b, err := json.Marshal(st.m)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(st.path), sessionsFileName+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op after the rename
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), st.path)
}

// flow is a sign-in in progress, between the redirect to the provider and
// its callback. Kept in memory only: a restart in between means starting
// again.
type flow struct {
	bind        string // the flow cookie's value, tying the callback to this browser
	verifier    string // PKCE code_verifier
	nonce       string
	next        string
	redirectURI string
	created     time.Time
}

type flowStore struct {
	now func() time.Time

	mu sync.Mutex
	m  map[string]flow // by state
}

func newFlowStore(now func() time.Time) *flowStore {
	return &flowStore{now: now, m: map[string]flow{}}
}

// put stores f under a new state value and returns it. When full it drops
// expired flows first, then refuses.
func (fs *flowStore) put(f flow) (string, error) {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	now := fs.now()
	if len(fs.m) >= maxFlows {
		for k, v := range fs.m {
			if now.Sub(v.created) >= flowTTL {
				delete(fs.m, k)
			}
		}
		if len(fs.m) >= maxFlows {
			return "", fmt.Errorf("too many sign-ins in progress (%d)", maxFlows)
		}
	}
	state := randomToken(32)
	f.created = now
	fs.m[state] = f
	return state, nil
}

// take removes and returns the flow for state if it has not expired. A state
// is good for one callback only.
func (fs *flowStore) take(state string) (flow, bool) {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	f, ok := fs.m[state]
	if !ok {
		return flow{}, false
	}
	delete(fs.m, state)
	if fs.now().Sub(f.created) >= flowTTL {
		return flow{}, false
	}
	return f, true
}

func cookie(name, value, path string, maxAge int, secure bool) *http.Cookie {
	return &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     path,
		MaxAge:   maxAge,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   secure,
	}
}

// expired returns a cookie that deletes name at path (Max-Age=0).
func expired(name, path string, secure bool) *http.Cookie {
	return cookie(name, "", path, -1, secure)
}
