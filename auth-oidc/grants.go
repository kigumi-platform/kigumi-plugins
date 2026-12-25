package main

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	grantsFileName   = "grants.json"
	grantKeyFileName = "grants.key"
	offlineAccess    = "offline_access"
)

// grant is what the plugin keeps of a user's latest sign-in to tell core
// who they are now: the provider's subject and a refresh token, sealed with
// the key in grants.key so a copy of grants.json alone (as in a backup)
// gives no one the tokens.
type grant struct {
	Subject string `json:"sub"` // the provider's sub
	Sealed  []byte `json:"rt"`  // the refresh token, AES-256-GCM: nonce || ciphertext
	Name    string `json:"name,omitempty"`
	Email   string `json:"email,omitempty"`
	// Timezone is the zoneinfo claim of the latest answer.
	Timezone string `json:"timezone,omitempty"`
	// Groups and IdPGroups are the user's groups as of the latest answer,
	// for a refresh that comes without an ID token.
	Groups    []string  `json:"groups,omitempty"`
	IdPGroups []string  `json:"idpGroups,omitempty"`
	Updated   time.Time `json:"updated"`
}

// grantStore keeps one grant per user in <data dir>/grants.json (mode
// 0600), rewritten on every change.
type grantStore struct {
	path string
	aead cipher.AEAD
	now  func() time.Time

	mu sync.Mutex
	m  map[string]grant // by kigumi user name
}

// openGrants loads the grants in dir with the key in grants.key, made on
// first use. A corrupt file is logged and replaced: those users' tokens
// then rely on core's ownerMaxIdle until they sign in again.
func openGrants(dir string, now func() time.Time) (*grantStore, error) {
	key, err := grantKey(filepath.Join(dir, grantKeyFileName))
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	st := &grantStore{path: filepath.Join(dir, grantsFileName), aead: aead, now: now, m: map[string]grant{}}
	b, err := os.ReadFile(st.path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, err
	case json.Unmarshal(b, &st.m) != nil:
		slog.Warn("grants file is corrupt; starting with none", "path", st.path)
		st.m = map[string]grant{}
	}
	return st, nil
}

// grantKey reads the 32-byte key at path, making it on first use.
func grantKey(path string) ([]byte, error) {
	key, err := os.ReadFile(path)
	switch {
	case err == nil && len(key) == 32:
		return key, nil
	case err == nil:
		return nil, fmt.Errorf("grant key %s: want 32 bytes", path)
	case !errors.Is(err, fs.ErrNotExist):
		return nil, fmt.Errorf("grant key: %w", err)
	}
	key = make([]byte, 32)
	rand.Read(key) // never fails; see crypto/rand
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if err := writePrivate(path, key); err != nil {
		return nil, fmt.Errorf("grant key: %w", err)
	}
	return key, nil
}

// aad binds a sealed token to its user, so one cannot be moved to another.
func aad(user string) []byte { return []byte("kigumi auth-oidc grant\x00" + user) }

// put keeps refreshToken as user's grant, with what the provider said of
// them.
func (st *grantStore) put(user, subject, refreshToken string, who identity) error {
	nonce := make([]byte, st.aead.NonceSize())
	rand.Read(nonce)
	g := grant{Subject: subject, Sealed: st.aead.Seal(nonce, nonce, []byte(refreshToken), aad(user)), Name: who.Name, Email: who.Email, Timezone: who.Timezone,
		Groups: who.Groups, IdPGroups: who.IdPGroups, Updated: st.now().UTC()}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.m[user] = g
	return st.saveLocked()
}

// get answers user's grant and its refresh token.
func (st *grantStore) get(user string) (grant, string, bool) {
	st.mu.Lock()
	g, ok := st.m[user]
	st.mu.Unlock()
	n := st.aead.NonceSize()
	if !ok || len(g.Sealed) < n {
		return grant{}, "", false
	}
	rt, err := st.aead.Open(nil, g.Sealed[:n], g.Sealed[n:], aad(user))
	if err != nil {
		slog.Warn("cannot open a user's refresh token; was grants.key replaced?", "user", user)
		return grant{}, "", false
	}
	return g, string(rt), true
}

// remove drops user's grant.
func (st *grantStore) remove(user string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if _, ok := st.m[user]; !ok {
		return
	}
	delete(st.m, user)
	if err := st.saveLocked(); err != nil {
		slog.Error("cannot save grants", "err", err)
	}
}

func (st *grantStore) saveLocked() error {
	b, err := json.Marshal(st.m)
	if err != nil {
		return err
	}
	return writePrivate(st.path, b)
}

// keepGrant keeps the refresh token of a sign-in, for lookups. Without one
// the user's earlier grant, if any, stays.
func (s *server) keepGrant(ctx context.Context, user string, si signin, refreshToken string) {
	if refreshToken == "" {
		slog.WarnContext(ctx, "the provider gave no refresh token, so the user can't be looked up later; allow the offline_access scope for this client", "user", user)
		return
	}
	if err := s.grants.put(user, si.Subject, refreshToken, identity{Name: si.Name, Email: si.Email, Timezone: si.Timezone, Groups: si.Groups, IdPGroups: si.IdPGroups}); err != nil {
		slog.ErrorContext(ctx, "cannot save grants", "err", err)
	}
}

// handleUser answers core's user lookup by redeeming the user's refresh
// token: a provider that still issues tokens vouches for them, and its
// refreshed ID token, when it sends one, gives their name and email now.
// A refused grant (invalid_grant: removed, disabled, lapsed or revoked)
// answers null; a user without a grant, or lookup off, answers unknown.
func (s *server) handleUser(w http.ResponseWriter, r *http.Request) {
	cfg, idp := s.current()
	if cfg == nil {
		notConfigured(w)
		return
	}
	var in struct {
		Sub string `json:"sub"`
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes))
	if err != nil || !isJSONObject(raw) || json.Unmarshal(raw, &in) != nil {
		badRequest(w, `body must be a JSON object with "sub"`)
		return
	}
	user, ok := strings.CutPrefix(in.Sub, "user:default/")
	if !ok || !usernameRE.MatchString(user) {
		writeJSON(w, http.StatusOK, map[string]any{"identity": nil})
		return
	}
	if !cfg.Lookup {
		writeJSON(w, http.StatusOK, map[string]any{"unknown": true})
		return
	}
	who, res, err := s.refreshUser(r.Context(), cfg, idp, user, "", 0)
	switch res {
	case noGrant:
		writeJSON(w, http.StatusOK, map[string]any{"unknown": true})
	case gone:
		writeJSON(w, http.StatusOK, map[string]any{"identity": nil})
	case refreshFailed:
		slog.WarnContext(r.Context(), "cannot ask the provider who a user is", "user", user, "err", err)
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": map[string]string{"code": "provider_unavailable", "message": "the sign-in provider is unavailable right now"}})
	default:
		writeJSON(w, http.StatusOK, map[string]any{"identity": who})
	}
}

// refreshResult is what refreshUser learnt of a user.
type refreshResult int

const (
	refreshed     refreshResult = iota // who they are now
	noGrant                            // the plugin keeps no refresh token for them
	gone                               // the provider no longer vouches for them as this user; the grant is dropped
	refreshFailed                      // the provider could not be asked
)

// refreshUser redeems user's refresh token: a provider that still issues
// tokens vouches for them, and its refreshed ID token, when it sends one,
// gives their name, email and groups now. A refused grant (invalid_grant:
// removed, disabled, lapsed or revoked), an account that may no longer
// sign in here, or one that signs in as another user now, is gone. With
// subject, only a grant of that provider subject counts. With maxAge, a
// grant updated within it is answered as it is, without asking.
func (s *server) refreshUser(ctx context.Context, cfg *config, idp *provider, user, subject string, maxAge time.Duration) (who identity, res refreshResult, err error) {
	unlock := s.refreshing.lock(user)
	defer unlock()
	g, rt, ok := s.grants.get(user)
	if !ok || subject != "" && g.Subject != subject {
		return identity{}, noGrant, nil
	}
	who = identity{Sub: user, Name: g.Name, Email: g.Email, Timezone: g.Timezone, Groups: g.Groups, IdPGroups: g.IdPGroups, IdPSubject: idpSubject(g.Subject)}
	if maxAge > 0 && s.now().Sub(g.Updated) < maxAge {
		return who, refreshed, nil
	}
	// Counted from here: the provider is asked.
	defer func() { s.refreshes.WithLabelValues(refreshResults[res]).Inc() }()
	m, err := idp.metadata(ctx)
	if err != nil {
		return identity{}, refreshFailed, err
	}
	tr, err := idp.refresh(ctx, m, cfg, rt)
	switch {
	case errors.Is(err, errInvalidGrant):
		s.grants.remove(user)
		slog.InfoContext(ctx, "the provider no longer vouches for a user", "user", user)
		return identity{}, gone, nil
	case err != nil:
		return identity{}, refreshFailed, err
	}
	if tr.IDToken != "" {
		claims, err := idp.verifyRefreshedIDToken(ctx, m, cfg.ClientID, tr.IDToken, g.Subject)
		if err != nil {
			return identity{}, refreshFailed, err
		}
		if ok, rule := cfg.admit(claims); !ok {
			// The provider still vouches for the account, but it may no
			// longer sign in here.
			s.grants.remove(user)
			slog.InfoContext(ctx, "a user's account may no longer sign in", "user", user, "rule", rule)
			return identity{}, gone, nil
		}
		if cfg.username(claims) != user {
			// The account now signs in as another kigumi user.
			s.grants.remove(user)
			slog.InfoContext(ctx, "a user's account at the provider has another user name now", "user", user)
			return identity{}, gone, nil
		}
		who.Name, who.Email, who.Timezone = clean(claims.str("name")), clean(claims.str("email")), zoneinfo(claims)
		if cfg.GroupsClaim != "" && claims.all[cfg.GroupsClaim] != nil {
			who.Groups, who.IdPGroups = cfg.groupsOf(ctx, claims)
		}
	}
	if tr.RefreshToken != "" {
		rt = tr.RefreshToken // the provider rotated it
	}
	if err := s.grants.put(user, g.Subject, rt, who); err != nil {
		slog.ErrorContext(ctx, "cannot save grants", "err", err)
	}
	return who, refreshed, nil
}

// retryAfterFailure is how long session checks leave a user's provider
// alone after it could not be asked about them.
const retryAfterFailure = 5 * time.Minute

// followProvider brings the sign-in of handle up to date with the provider,
// when identityRefresh says what the plugin knows of its user is too old:
// their name, email, zone and groups now. ok is false when the provider no longer
// vouches for the user; the sign-in is then dropped, which ends the session.
// When the provider cannot be asked, the sign-in stands as it is.
func (s *server) followProvider(ctx context.Context, handle string, si signin) (signin, bool) {
	cfg, idp := s.current()
	if cfg == nil || !cfg.Lookup || cfg.IdentityRefresh == 0 || !s.mayAsk(si.User) {
		return si, true
	}
	who, res, err := s.refreshUser(ctx, cfg, idp, si.User, si.Subject, cfg.IdentityRefresh)
	switch res {
	case gone:
		s.signins.remove(handle)
		slog.InfoContext(ctx, "ended a session: the provider no longer vouches for its user", "user", si.User)
		return signin{}, false
	case refreshFailed:
		s.askLater(si.User)
		slog.WarnContext(ctx, "cannot ask the provider who a signed-in user is now; the session keeps what it had", "user", si.User, "err", err)
	case refreshed:
		if si.Name != who.Name || si.Email != who.Email || si.Timezone != who.Timezone || !slices.Equal(si.Groups, who.Groups) || !slices.Equal(si.IdPGroups, who.IdPGroups) {
			si.Name, si.Email, si.Timezone, si.Groups, si.IdPGroups = who.Name, who.Email, who.Timezone, who.Groups, who.IdPGroups
			s.signins.update(handle, si)
		}
	}
	return si, true
}

// mayAsk reports whether a session check may ask the provider about user:
// not within retryAfterFailure of a failed ask.
func (s *server) mayAsk(user string) bool {
	s.retryMu.Lock()
	defer s.retryMu.Unlock()
	at, ok := s.retryAt[user]
	if ok && s.now().Before(at) {
		return false
	}
	delete(s.retryAt, user)
	return true
}

func (s *server) askLater(user string) {
	s.retryMu.Lock()
	defer s.retryMu.Unlock()
	if s.retryAt == nil {
		s.retryAt = map[string]time.Time{}
	}
	s.retryAt[user] = s.now().Add(retryAfterFailure)
}

// keyedMutex is a mutex per key; the zero value is ready.
type keyedMutex struct {
	mu    sync.Mutex
	locks map[string]*keyedLock
}

type keyedLock struct {
	sync.Mutex
	users int
}

// lock locks key and answers the function that unlocks it.
func (k *keyedMutex) lock(key string) (unlock func()) {
	k.mu.Lock()
	if k.locks == nil {
		k.locks = map[string]*keyedLock{}
	}
	l := k.locks[key]
	if l == nil {
		l = &keyedLock{}
		k.locks[key] = l
	}
	l.users++
	k.mu.Unlock()
	l.Lock()
	return func() {
		l.Unlock()
		k.mu.Lock()
		if l.users--; l.users == 0 {
			delete(k.locks, key)
		}
		k.mu.Unlock()
	}
}
