package main

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/shortlived"
	records "kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

const (
	defaultKeyFile = "grants.key" // in the data directory, when keyFile is unset
	offlineAccess  = "offline_access"

	// redeemFor bounds redeeming a refresh token, and claimFor how long the
	// claim on it holds when the replica that has it stops: longer, so it
	// is never redeemed twice at once.
	redeemFor = 45 * time.Second
	claimFor  = time.Minute
	claimPoll = 50 * time.Millisecond

	// keyShared is SharedKey's condition, and keyCheckFor how long new
	// config waits for the key to be compared.
	keyShared   = "KeyShared"
	keyCheckFor = 5 * time.Second
)

// grant is what the plugin keeps of a user's latest sign-in to tell core
// who they are now: the provider's subject and what it said of them, beside
// a refresh token sealed with a key that is not in the database, so a copy
// of the database alone (as in a backup) gives no one the tokens.
type grant struct {
	Subject string    `json:"-"` // the provider's sub
	Updated time.Time `json:"-"`
	Name    string    `json:"name,omitempty"`
	Email   string    `json:"email,omitempty"`
	// Timezone is the zoneinfo claim of the latest answer.
	Timezone string `json:"timezone,omitempty"`
	// Groups and IdPGroups are the user's groups as of the latest answer,
	// for a refresh that comes without an ID token.
	Groups    []string `json:"groups,omitempty"`
	IdPGroups []string `json:"idpGroups,omitempty"`
}

// sealKey seals refresh tokens.
type sealKey struct {
	id   string // names the key in the database: a hash of it, never the key
	file []byte // what it was made of, to compare with other replicas'
	aead cipher.AEAD
}

func newSealKey(b []byte) sealKey {
	id := sha256.Sum256(append([]byte("kigumi auth-oidc grant key id\x00"), b...))
	key := sha256.Sum256(append([]byte("kigumi auth-oidc grant key\x00"), b...))
	block, err := aes.NewCipher(key[:])
	if err != nil {
		panic(err) // the key is 32 bytes
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		panic(err)
	}
	return sealKey{id: hex.EncodeToString(id[:4]), file: b, aead: aead}
}

// loadSealKeys answers the current key, then the previous ones: keyFile, or
// the data directory's own key when it is unset.
func loadSealKeys(dataDir, keyFile string, previous []string) ([]sealKey, error) {
	var b []byte
	var err error
	switch {
	case keyFile != "":
		b, err = records.KeyFile(keyFile)
	case dataDir != "":
		b, err = records.EnsureKeyFile(filepath.Join(dataDir, defaultKeyFile))
	default:
		err = errors.New("lookup needs it when the plugin has no data directory")
	}
	if err != nil {
		return nil, fmt.Errorf("invalid keyFile: %w", err)
	}
	keys := []sealKey{newSealKey(b)}
	for _, p := range previous {
		if b, err = records.KeyFile(p); err != nil {
			return nil, fmt.Errorf("invalid previousKeyFiles: %w", err)
		}
		keys = append(keys, newSealKey(b))
	}
	return keys, nil
}

// grantStore keeps one grant per user.
type grantStore struct {
	db  *records.DB
	now func() time.Time

	// shared says whether the running replicas know each other's keys.
	shared *shortlived.SharedKey

	mu   sync.RWMutex
	keys []sealKey // the first seals; none without lookup
}

// setKeys has the store use keys once they were compared with the other
// replicas'. Whoever wants a key waits for that.
func (st *grantStore) setKeys(keys []sealKey) {
	st.mu.Lock()
	defer st.mu.Unlock()
	had := len(st.keys) > 0
	st.keys = keys
	ctx, cancel := context.WithTimeout(context.Background(), keyCheckFor)
	defer cancel()
	if len(keys) == 0 {
		if had {
			_ = st.shared.Unset(ctx) // else the others forget it in a while
		}
		return
	}
	var previous [][]byte
	for _, k := range keys[1:] {
		previous = append(previous, k.file)
	}
	// The plugin's health says how it went, and it is tried again.
	_ = st.shared.Set(ctx, keys[0].file, previous...)
}

// sealKeys answers the keys, or an error while this replica may not use
// them: a grant it can't open could be one that only another replica can.
func (st *grantStore) sealKeys() ([]sealKey, error) {
	st.mu.RLock()
	defer st.mu.RUnlock()
	if len(st.keys) == 0 {
		return nil, errors.New("no key to encrypt refresh tokens with")
	}
	return st.keys, st.shared.Err()
}

// keyErr is why this replica can't keep refresh tokens now, with lookup. It
// then signs nobody in: their session and API tokens would not follow the
// provider.
func (s *server) keyErr(cfg *config) error {
	if !cfg.Lookup {
		return nil
	}
	return s.grants.shared.Err()
}

// setKeyCondition reports whether this replica's key goes with the others'.
// The whole plugin is not ready without, not lookups alone, so that
// sign-ins and session checks go to a replica that can follow the provider.
func (s *server) setKeyCondition(cfg *config) {
	if cfg == nil || !cfg.Lookup {
		s.health.Remove(keyShared)
		s.health.ReadyWhen(health.Configured, records.StoreReady)
		return
	}
	s.health.ReadyWhen(health.Configured, records.StoreReady, keyShared)
	if cfg.KeyFile == "" && errors.Is(s.grants.shared.Err(), shortlived.ErrOtherKey) {
		s.health.Set(keyShared, false, "OtherKey", "This replica made its own key for refresh tokens, and other running replicas have another one. Set keyFile, and give every replica the same file.")
		return
	}
	s.grants.shared.SetCondition(&s.health)
}

// aad binds a sealed token to its user, so one cannot be moved to another.
func aad(user string) []byte { return []byte("kigumi auth-oidc grant\x00" + user) }

// put keeps refreshToken as user's grant, with what the provider said of
// them. With claim it does so only while that claim on the grant holds, and
// ends it: a grant of a sign-in made in between stays.
func (st *grantStore) put(ctx context.Context, user, subject, refreshToken string, who identity, claim string) error {
	keys, err := st.sealKeys()
	if err != nil {
		return err
	}
	nonce := make([]byte, keys[0].aead.NonceSize())
	rand.Read(nonce) // never fails; see crypto/rand
	sealed := keys[0].aead.Seal(nonce, nonce, []byte(refreshToken), aad(user))
	rec := toJSON(grant{Name: who.Name, Email: who.Email, Timezone: who.Timezone, Groups: who.Groups, IdPGroups: who.IdPGroups})
	now := records.Nanos(st.now())
	if claim == "" {
		_, err = st.db.Exec(ctx, `INSERT INTO grants (person, subject, key_id, sealed, record, updated, claim, claimed) VALUES (?, ?, ?, ?, ?, ?, '', 0)
			ON CONFLICT (person) DO UPDATE SET subject = excluded.subject, key_id = excluded.key_id, sealed = excluded.sealed, record = excluded.record, updated = excluded.updated, claim = '', claimed = 0`,
			user, records.Text(subject), keys[0].id, sealed, rec, now)
	} else {
		_, err = st.db.Exec(ctx, `UPDATE grants SET key_id = ?, sealed = ?, record = ?, updated = ?, claim = '', claimed = 0 WHERE person = ? AND claim = ?`,
			keys[0].id, sealed, rec, now, user, claim)
	}
	return err
}

// get answers user's grant and its refresh token.
func (st *grantStore) get(ctx context.Context, user string) (g grant, refreshToken string, ok bool, err error) {
	keys, err := st.sealKeys()
	if err != nil {
		return grant{}, "", false, err
	}
	var keyID, rec string
	var sealed []byte
	var updated int64
	err = st.db.Row(ctx, `SELECT subject, key_id, sealed, record, updated FROM grants WHERE person = ?`, []any{user}, &g.Subject, &keyID, &sealed, &rec, &updated)
	if errors.Is(err, records.ErrNoRows) {
		return grant{}, "", false, nil
	}
	if err == nil {
		err = json.Unmarshal([]byte(rec), &g)
	}
	if err != nil {
		return grant{}, "", false, err
	}
	g.Updated = records.Time(updated)
	for _, k := range keys {
		n := k.aead.NonceSize()
		if k.id != keyID || len(sealed) < n {
			continue
		}
		if rt, err := k.aead.Open(nil, sealed[:n], sealed[n:], aad(user)); err == nil {
			return g, string(rt), true, nil
		}
	}
	slog.WarnContext(ctx, "cannot open a user's refresh token: it is under a key that is not configured", "user", user, "key", keyID)
	return grant{}, "", false, nil
}

// claim takes user's grant for this caller to redeem, waiting while another
// has it, here or in another replica: the provider may rotate a refresh
// token, and take one that is spent twice for a stolen one. The database's
// clock ends a claim, so replicas' own need not agree. "" is no grant.
func (st *grantStore) claim(ctx context.Context, user string) (string, error) {
	mine := randomToken(16)
	for {
		var n int64
		err := st.db.Tx(ctx, func(tx *records.Tx) error {
			now, err := tx.Now()
			if err != nil {
				return err
			}
			n, err = tx.Exec(`UPDATE grants SET claim = ?, claimed = ? WHERE person = ? AND (claim = '' OR claimed <= ?)`,
				mine, records.Nanos(now.Add(claimFor)), user, records.Nanos(now))
			return err
		})
		if err != nil {
			return "", err
		}
		if n > 0 {
			return mine, nil
		}
		var has int
		if err := st.db.Row(ctx, `SELECT count(*) FROM grants WHERE person = ?`, []any{user}, &has); err != nil || has == 0 {
			return "", err
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(claimPoll):
		}
	}
}

// release ends claim on user's grant.
func (st *grantStore) release(ctx context.Context, user, claim string) {
	if _, err := st.db.Exec(ctx, `UPDATE grants SET claim = '', claimed = 0 WHERE person = ? AND claim = ?`, user, claim); err != nil {
		slog.WarnContext(ctx, "cannot give a refresh token back; it is free again in a minute", "user", user, "err", err)
	}
}

// remove drops user's grant while claim on it holds. It answers whether it
// did: a user who signed in in between has another.
func (st *grantStore) remove(ctx context.Context, user, claim string) (bool, error) {
	n, err := st.db.Exec(ctx, `DELETE FROM grants WHERE person = ? AND claim = ?`, user, claim)
	return n > 0, err
}

// unreadable counts the grants under a key that is not configured.
func (st *grantStore) unreadable(ctx context.Context) (n int, err error) {
	keys, err := st.sealKeys()
	if err != nil {
		return 0, err
	}
	q, args := `SELECT count(*) FROM grants WHERE 1 = 1`, []any{}
	for _, k := range keys {
		q, args = q+` AND key_id <> ?`, append(args, k.id)
	}
	return n, st.db.Row(ctx, q, args, &n)
}

// keepGrant keeps the refresh token of a sign-in, for lookups. Without one
// the user's earlier grant, if any, stays.
func (s *server) keepGrant(ctx context.Context, user string, si signin, refreshToken string) {
	if refreshToken == "" {
		slog.WarnContext(ctx, "the provider gave no refresh token, so the user can't be looked up later; allow the offline_access scope for this client", "user", user)
		return
	}
	if err := s.grants.put(ctx, user, si.Subject, refreshToken, identity{Name: si.Name, Email: si.Email, Timezone: si.Timezone, Groups: si.Groups, IdPGroups: si.IdPGroups}, ""); err != nil {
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
		if errors.Is(err, records.ErrUnavailable) || errors.Is(err, shortlived.ErrOtherKey) {
			writeStoreError(w, r, err)
			return
		}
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
	// Asked with no wait first: most checks find what they need.
	asked := s.now()
	g, rt, ok, err := s.grants.get(ctx, user)
	if err != nil {
		return identity{}, refreshFailed, err
	}
	if !ok || subject != "" && g.Subject != subject {
		return identity{}, noGrant, nil
	}
	fresh := func(g grant) bool { return maxAge > 0 && s.now().Sub(g.Updated) < maxAge }
	if fresh(g) {
		return whoIs(user, g), refreshed, nil
	}
	ctx, cancel := context.WithTimeout(ctx, redeemFor)
	defer cancel()
	claim, err := s.grants.claim(ctx, user)
	if err != nil {
		return identity{}, refreshFailed, err
	}
	if claim == "" {
		return identity{}, noGrant, nil
	}
	defer s.grants.release(context.WithoutCancel(ctx), user, claim)
	// Another may have redeemed it, or the user signed in, before the claim.
	if g, rt, ok, err = s.grants.get(ctx, user); err != nil {
		return identity{}, refreshFailed, err
	}
	if !ok || subject != "" && g.Subject != subject {
		return identity{}, noGrant, nil
	}
	who = whoIs(user, g)
	if fresh(g) || g.Updated.After(asked) {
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
		slog.InfoContext(ctx, "the provider no longer vouches for a user", "user", user)
		return s.drop(ctx, user, claim)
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
			slog.InfoContext(ctx, "a user's account may no longer sign in", "user", user, "rule", rule)
			return s.drop(ctx, user, claim)
		}
		if cfg.username(claims) != user {
			// The account now signs in as another kigumi user.
			slog.InfoContext(ctx, "a user's account at the provider has another user name now", "user", user)
			return s.drop(ctx, user, claim)
		}
		who.Name, who.Email, who.Timezone = clean(claims.str("name")), clean(claims.str("email")), zoneinfo(claims)
		if cfg.GroupsClaim != "" && claims.all[cfg.GroupsClaim] != nil {
			who.Groups, who.IdPGroups = cfg.groupsOf(ctx, claims)
		}
	}
	if tr.RefreshToken != "" {
		rt = tr.RefreshToken // the provider rotated it
	}
	if err := s.saveRotated(ctx, user, g.Subject, rt, who, claim); err != nil {
		slog.ErrorContext(ctx, "cannot save a user's new refresh token; they may have to sign in again", "user", user, "err", err)
	}
	return who, refreshed, nil
}

// drop forgets the grant of a user the provider no longer vouches for.
func (s *server) drop(ctx context.Context, user, claim string) (identity, refreshResult, error) {
	had, err := s.grants.remove(ctx, user, claim)
	if err == nil && !had {
		err = errors.New("the user signed in while the provider was asked")
	}
	if err != nil {
		return identity{}, refreshFailed, err
	}
	return identity{}, gone, nil
}

// saveRotated keeps the refresh token the provider just gave, the only one
// that still works, so it tries more than once and outlasts the request.
func (s *server) saveRotated(ctx context.Context, user, subject, rt string, who identity, claim string) (err error) {
	ctx = context.WithoutCancel(ctx)
	for i := range 3 {
		if i > 0 {
			time.Sleep(500 * time.Millisecond)
		}
		if err = s.grants.put(ctx, user, subject, rt, who, claim); err == nil {
			return nil
		}
	}
	return err
}

func whoIs(user string, g grant) identity {
	return identity{Sub: user, Name: g.Name, Email: g.Email, Timezone: g.Timezone, Groups: g.Groups, IdPGroups: g.IdPGroups, IdPSubject: idpSubject(g.Subject)}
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
		if _, _, err := s.signins.remove(ctx, handle); err != nil {
			slog.WarnContext(ctx, "cannot drop a sign-in that ended", "user", si.User, "err", err)
		}
		slog.InfoContext(ctx, "ended a session: the provider no longer vouches for its user", "user", si.User)
		return signin{}, false
	case refreshFailed:
		s.askLater(si.User)
		slog.WarnContext(ctx, "cannot ask the provider who a signed-in user is now; the session keeps what it had", "user", si.User, "err", err)
	case refreshed:
		if si.Name != who.Name || si.Email != who.Email || si.Timezone != who.Timezone || !slices.Equal(si.Groups, who.Groups) || !slices.Equal(si.IdPGroups, who.IdPGroups) {
			si.Name, si.Email, si.Timezone, si.Groups, si.IdPGroups = who.Name, who.Email, who.Timezone, who.Groups, who.IdPGroups
			if err := s.signins.update(ctx, handle, si); err != nil {
				slog.WarnContext(ctx, "cannot save what the provider says of a user now", "user", si.User, "err", err)
			}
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
