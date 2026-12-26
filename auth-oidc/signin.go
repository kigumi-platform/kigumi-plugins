package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	records "kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

const (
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

// signinStore keeps the sign-ins, for every replica.
type signinStore struct {
	db  *records.DB
	now func() time.Time
}

// create stores s and returns its new handle.
func (st *signinStore) create(ctx context.Context, s signin) (string, error) {
	handle := randomToken(32)
	_, err := st.db.Exec(ctx, `INSERT INTO signins (handle, subject, sid, expires, record) VALUES (?, ?, ?, ?, ?)`,
		handle, records.Text(s.Subject), records.Text(s.SID), records.Nanos(s.Expires), toJSON(s))
	if err != nil {
		return "", err
	}
	return handle, nil
}

// get returns the sign-in of handle if it has not expired.
func (st *signinStore) get(ctx context.Context, handle string) (signin, bool, error) {
	var rec string
	err := st.db.Row(ctx, `SELECT record FROM signins WHERE handle = ? AND expires > ?`, []any{records.Text(handle), records.Nanos(st.now())}, &rec)
	return readSignin(rec, err)
}

func readSignin(rec string, err error) (signin, bool, error) {
	var s signin
	if errors.Is(err, records.ErrNoRows) {
		return s, false, nil
	}
	if err == nil {
		err = json.Unmarshal([]byte(rec), &s)
	}
	return s, err == nil, err
}

// update replaces the sign-in of handle with s, while it is there.
func (st *signinStore) update(ctx context.Context, handle string, s signin) error {
	_, err := st.db.Exec(ctx, `UPDATE signins SET record = ? WHERE handle = ?`, toJSON(s), handle)
	return err
}

// remove deletes the sign-in of handle and returns it.
func (st *signinStore) remove(ctx context.Context, handle string) (s signin, had bool, err error) {
	handle = records.Text(handle)
	err = st.db.Tx(ctx, func(tx *records.Tx) error {
		var rec string
		err := tx.Row(`SELECT record FROM signins WHERE handle = ?`, []any{handle}, &rec)
		if s, had, err = readSignin(rec, err); err != nil || !had {
			return err
		}
		_, err = tx.Exec(`DELETE FROM signins WHERE handle = ?`, handle)
		return err
	})
	return s, had && err == nil, err
}

// removeMatching deletes the sign-ins a logout token names, by sid and sub
// where it has them, and returns their handles.
func (st *signinStore) removeMatching(ctx context.Context, sub, sid string) ([]string, error) {
	var where []string
	var args []any
	for _, c := range [][2]string{{"subject", sub}, {"sid", sid}} {
		if c[1] != "" {
			where, args = append(where, c[0]+" = ?"), append(args, records.Text(c[1]))
		}
	}
	if len(where) == 0 {
		return nil, nil // names no one
	}
	var out []string
	err := st.db.Tx(ctx, func(tx *records.Tx) error {
		out = nil
		err := tx.Each(`SELECT handle FROM signins WHERE `+strings.Join(where, " AND "), args, func(scan func(...any) error) error {
			var h string
			err := scan(&h)
			out = append(out, h)
			return err
		})
		if err != nil {
			return err
		}
		for _, h := range out {
			if _, err := tx.Exec(`DELETE FROM signins WHERE handle = ?`, h); err != nil {
				return err
			}
		}
		return nil
	})
	return out, err
}

// removeAll signs everyone out who signed in here, and says how many
// sign-ins that were.
func (st *signinStore) removeAll(ctx context.Context) (int64, error) {
	return st.db.Exec(ctx, `DELETE FROM signins`)
}

func (st *signinStore) expire(ctx context.Context) error {
	_, err := st.db.Exec(ctx, `DELETE FROM signins WHERE expires <= ?`, records.Nanos(st.now()))
	return err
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

// forget lets the token of jti be used again: what it asks for could not be
// done, and the provider may send it once more.
func (sl *seenLogouts) forget(jti string) {
	sl.mu.Lock()
	defer sl.mu.Unlock()
	delete(sl.m, jti)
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
