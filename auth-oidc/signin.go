package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/shortlived"
	records "kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

const (
	// flowTTL is how long a started sign-in may take at the provider.
	flowTTL = 10 * time.Minute
	// maxFlows caps sign-ins in progress, so unauthenticated visitors
	// starting logins cannot grow the database without bound.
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
// refused anyway, so a captured one cannot be replayed at any replica.
type seenLogouts struct{ kept *shortlived.Values }

// What is kept of a logout token: that a replica works on it, or that what
// it asks for was done.
const (
	logoutStarted = "started"
	logoutDone    = "done"
)

// logoutFor is how long a replica has for a logout token. If it stops, or
// the database goes away, the provider can send the token again after that.
// It is longer than a call to the store takes.
const logoutFor = time.Minute

var (
	errLogoutUsed    = errors.New("replayed jti")
	errLogoutStarted = errors.New("the logout token is being worked on")
)

// start has this caller alone do what the token of jti asks for, to end with
// done or forget.
func (sl *seenLogouts) start(ctx context.Context, jti string) error {
	return sl.kept.Update(ctx, jti, func(_ time.Time, old string, had bool) (string, time.Duration, error) {
		switch {
		case !had:
			return logoutStarted, logoutFor, nil
		case old == logoutStarted:
			return "", 0, errLogoutStarted
		default:
			return "", 0, errLogoutUsed
		}
	})
}

// done refuses the token of jti from now on, for keep.
func (sl *seenLogouts) done(ctx context.Context, jti string, keep time.Duration) error {
	return sl.kept.Put(context.WithoutCancel(ctx), jti, logoutDone, keep)
}

// forget lets the token of jti be used again: what it asks for could not be
// done, and the provider may send it once more.
func (sl *seenLogouts) forget(ctx context.Context, jti string) {
	if err := sl.kept.Delete(context.WithoutCancel(ctx), jti); err != nil {
		slog.WarnContext(ctx, "cannot let a logout token be sent again; it can be in a minute", "err", err)
	}
}

// flow is a sign-in in progress, between the redirect to the provider and
// its callback, which can reach another replica. Core's login cookie binds
// it to the browser: the ticket it ends with only redeems there.
//
// It is kept as it is, Verifier and Nonce included. They sign nobody in by
// themselves: whoever reads the database also needs the authorization code,
// which only the user's browser gets. The state is kept as a hash.
type flow struct {
	Login       string    `json:"login"`    // core's login id, which ties the sign-in to the browser that started it
	Verifier    string    `json:"verifier"` // PKCE code_verifier
	Nonce       string    `json:"nonce"`
	RedirectURI string    `json:"redirectURI"`
	Created     time.Time `json:"created"`
	// Reauth is a sign-in core started to have the user prove again who
	// they are: the provider is asked to (prompt=login, max_age=0).
	Reauth bool `json:"reauth,omitempty"`
}

// flowStore keeps the sign-ins in progress, by state, for every replica.
type flowStore struct{ kept *shortlived.Values }

// put stores f under a new state value and returns it; shortlived.ErrFull
// is too many in progress.
func (fs *flowStore) put(ctx context.Context, f flow) (string, error) {
	state := randomToken(32)
	return state, fs.kept.Put(ctx, state, toJSON(f), flowTTL)
}

// take removes and returns the flow for state if it has not expired. A state
// is good for one callback only.
func (fs *flowStore) take(ctx context.Context, state string) (f flow, ok bool, err error) {
	if state == "" {
		return flow{}, false, nil
	}
	rec, ok, err := fs.kept.Take(ctx, state)
	if err != nil || !ok {
		return flow{}, false, err
	}
	if err := json.Unmarshal([]byte(rec), &f); err != nil {
		return flow{}, false, err
	}
	return f, true, nil
}
