package main

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	signinsFileName = "signins.json"
	// legacySessionsFileName is where sessions were kept before core kept
	// them. It holds ID tokens, so it is removed.
	legacySessionsFileName = "sessions.json"

	// flowTTL is how long a started sign-in may take at the provider.
	flowTTL = 10 * time.Minute
	// maxFlows caps sign-ins in progress, so unauthenticated visitors
	// starting logins cannot grow memory without bound.
	maxFlows = 10000
	// maxSeenLogouts caps the logout token ids remembered against replay.
	maxSeenLogouts = 10000
)

// b64 is the base64url encoding without padding, as JOSE and PKCE use.
var b64 = base64.RawURLEncoding

// randomToken returns n random bytes, base64url encoded.
func randomToken(n int) string {
	b := make([]byte, n)
	rand.Read(b) // never fails; see crypto/rand
	return b64.EncodeToString(b)
}

// signin is what the plugin keeps of a sign-in it handed to core, under a
// random handle that is the session's externalId: enough to say whether it
// still stands, to end it at the provider and to find it when the provider
// reports a logout.
type signin struct {
	User      string    `json:"user"`
	Name      string    `json:"name,omitempty"`
	Email     string    `json:"email,omitempty"`
	Timezone  string    `json:"timezone,omitempty"`  // the zoneinfo claim, when an IANA zone
	Groups    []string  `json:"groups,omitempty"`    // as handed over: see config.GroupsAs
	IdPGroups []string  `json:"idpGroups,omitempty"` // as handed over
	Subject   string    `json:"sub"`                 // the provider's sub, which logout tokens name
	SID       string    `json:"sid,omitempty"`       // the provider's session id, when it gives one
	IDToken   string    `json:"idToken"`             // for id_token_hint at logout
	Expires   time.Time `json:"expires"`
}

// signinStore keeps sign-ins in memory and in <data dir>/signins.json
// (mode 0600), rewritten atomically on every change, so a plugin restart
// keeps them. Deleting the file drops them all, also while the plugin runs.
type signinStore struct {
	path string
	now  func() time.Time

	mu sync.Mutex
	m  map[string]signin // by handle
}

// openSignins loads the sign-ins file in dir. A missing file is an empty
// store; a corrupt one is logged and replaced, which signs those users out
// at their next session check.
func openSignins(dir string, now func() time.Time) (*signinStore, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if err := os.Remove(filepath.Join(dir, legacySessionsFileName)); err == nil {
		slog.Info("removed the sessions file of an older version; core keeps sessions now")
	}
	st := &signinStore{path: filepath.Join(dir, signinsFileName), now: now, m: map[string]signin{}}
	b, err := os.ReadFile(st.path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, err
	case json.Unmarshal(b, &st.m) != nil:
		slog.Warn("sign-ins file is corrupt; starting with none", "path", st.path)
		st.m = map[string]signin{}
	}
	return st, nil
}

// dropDeletedLocked forgets every sign-in when the file is gone: an
// administrator deleted it to sign everyone out. st.mu must be held.
func (st *signinStore) dropDeletedLocked() {
	if len(st.m) == 0 {
		return
	}
	if _, err := os.Stat(st.path); errors.Is(err, fs.ErrNotExist) {
		slog.Warn("the sign-ins file was deleted; everyone who signed in here is signed out", "path", st.path, "signins", len(st.m))
		st.m = map[string]signin{}
	}
}

// create stores s and returns its new handle.
func (st *signinStore) create(s signin) (string, error) {
	handle := randomToken(32)
	st.mu.Lock()
	defer st.mu.Unlock()
	st.dropDeletedLocked()
	st.m[handle] = s
	if err := st.saveLocked(); err != nil {
		delete(st.m, handle)
		return "", err
	}
	return handle, nil
}

// get returns the sign-in of handle if it has not expired.
func (st *signinStore) get(handle string) (signin, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.dropDeletedLocked()
	s, ok := st.m[handle]
	if !ok || !st.now().Before(s.Expires) {
		return signin{}, false
	}
	return s, true
}

// update replaces the sign-in of handle with s, while it is there.
func (st *signinStore) update(handle string, s signin) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.dropDeletedLocked()
	if _, ok := st.m[handle]; !ok {
		return
	}
	st.m[handle] = s
	if err := st.saveLocked(); err != nil {
		slog.Error("cannot save sign-ins", "err", err)
	}
}

// remove deletes the sign-in of handle and returns it.
func (st *signinStore) remove(handle string) (signin, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.dropDeletedLocked()
	s, ok := st.m[handle]
	if !ok {
		return signin{}, false
	}
	delete(st.m, handle)
	if err := st.saveLocked(); err != nil {
		slog.Error("cannot save sign-ins", "err", err)
	}
	return s, true
}

// removeMatching deletes the sign-ins a logout token names, by sid and sub
// where it has them, and returns their handles.
func (st *signinStore) removeMatching(sub, sid string) []string {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.dropDeletedLocked()
	var out []string
	for h, s := range st.m {
		if (sid == "" || s.SID == sid) && (sub == "" || s.Subject == sub) {
			delete(st.m, h)
			out = append(out, h)
		}
	}
	if len(out) > 0 {
		if err := st.saveLocked(); err != nil {
			slog.Error("cannot save sign-ins", "err", err)
		}
	}
	return out
}

// saveLocked drops expired sign-ins and writes the file through a temp file
// and rename. st.mu must be held.
func (st *signinStore) saveLocked() error {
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
	return writePrivate(st.path, b)
}

// writePrivate replaces the file at path with b, readable by this plugin
// alone, through a temp file and rename.
func writePrivate(path string, b []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*")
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
	return os.Rename(tmp.Name(), path)
}

// seenLogouts remembers the jti of each logout token until it would be
// refused anyway, so a captured one cannot be replayed.
type seenLogouts struct {
	now func() time.Time

	mu sync.Mutex
	m  map[string]time.Time // jti -> until
}

// first reports whether jti is new, remembering it until until. When full
// it forgets those past their time first, then refuses.
func (sl *seenLogouts) first(jti string, until time.Time) bool {
	sl.mu.Lock()
	defer sl.mu.Unlock()
	now := sl.now()
	if t, ok := sl.m[jti]; ok && now.Before(t) {
		return false
	}
	if len(sl.m) >= maxSeenLogouts {
		for k, t := range sl.m {
			if !now.Before(t) {
				delete(sl.m, k)
			}
		}
		if len(sl.m) >= maxSeenLogouts {
			return false
		}
	}
	sl.m[jti] = until
	return true
}

// flow is a sign-in in progress, between the redirect to the provider and
// its callback. Kept in memory only: a restart in between means starting
// again. Core's login cookie binds it to the browser: the ticket it ends
// with only redeems there.
type flow struct {
	login       string // core's login id, which ties the sign-in to the browser that started it
	verifier    string // PKCE code_verifier
	nonce       string
	redirectURI string
	created     time.Time
	// reauth is a sign-in core started to have the user prove again who
	// they are: the provider is asked to (prompt=login, max_age=0).
	reauth bool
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
