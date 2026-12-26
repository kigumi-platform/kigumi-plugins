package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/netip"
	"strings"
	"time"

	records "kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

// login is a command-line sign-in waiting for its person, or approved and
// waiting for its tool to take the token. Its id, user code and one-time
// code are never kept, only hashes; the token is made as it is taken.
type login struct {
	ID          string        `json:"-"`
	Flow        string        `json:"flow"`
	Client      loginClient   `json:"client"`
	RedirectURI string        `json:"redirectUri,omitempty"` // loopback
	State       string        `json:"state,omitempty"`       // loopback
	Challenge   string        `json:"challenge"`             // BASE64URL(SHA256(codeVerifier))
	Scopes      []string      `json:"scopes,omitempty"`
	Permissions []string      `json:"permissions,omitempty"`
	Days        int           `json:"days"`
	From        client        `json:"from"` // the address and User-Agent that started it
	Created     time.Time     `json:"created"`
	Expires     time.Time     `json:"expires"`
	Interval    time.Duration `json:"interval"`
	LastPoll    time.Time     `json:"lastPoll,omitzero"`
	Status      string        `json:"status"`
	Approver    owner         `json:"approver,omitzero"`  // who approved it, once approved
	Code        string        `json:"-"`                  // a loopback login's one-time code, as it is approved
	CodeHash    string        `json:"codeHash,omitempty"` // Code's sha256
	UserCode    string        `json:"-"`                  // a device login's, as 8 letters, as it starts
}

// logins are the command-line sign-ins in progress, for every replica: one
// starts a login, another has it approved, a third gives its token.
type logins struct {
	db   *records.DB
	keys func() ([]hmacKey, error)
	now  func() time.Time // replaces the database's clock, in tests
}

func digest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// deviceID is the id of the device login with user code code. User codes
// are short enough to try them all against a plain hash, so the key makes
// the id, whose hash then finds the login by its code too.
func (k hmacKey) deviceID(code string) string { return k.sum("device login\x00" + code) }

// tx runs do alone among the changes under lock, of every replica, at the
// time now; "" is no lock.
func (ls *logins) tx(ctx context.Context, lock string, do func(tx *records.Tx, now time.Time) error) error {
	return ls.db.Tx(ctx, func(tx *records.Tx) error {
		if lock != "" {
			if err := tx.Lock(lock); err != nil {
				return err
			}
		}
		if ls.now != nil {
			return do(tx, ls.now())
		}
		now, err := tx.Now()
		if err != nil {
			return err
		}
		return do(tx, now)
	})
}

// change is tx for what changes login id. A replica that could not make the
// login's token leaves it alone.
func (ls *logins) change(ctx context.Context, id string, do func(tx *records.Tx, now time.Time) error) error {
	if _, err := ls.keys(); err != nil {
		return err
	}
	return ls.tx(ctx, "cli_logins "+digest(id), do)
}

// find answers the login with one of ids, nil when there is none. One that
// expired is found for a loginTTL more, so a tool asking late hears
// expired_token.
func (ls *logins) find(tx *records.Tx, now time.Time, ids ...string) (*login, error) {
	args := []any{records.Nanos(now.Add(-loginTTL))}
	for _, id := range ids {
		args = append(args, digest(id))
	}
	var l *login
	err := tx.Each(`SELECT id, record FROM cli_logins WHERE expires >= ? AND id IN (?`+strings.Repeat(`, ?`, len(ids)-1)+`)`, args, func(scan func(...any) error) error {
		var hash, rec string
		if err := scan(&hash, &rec); err != nil {
			return err
		}
		l = &login{}
		for _, id := range ids {
			if digest(id) == hash {
				l.ID = id
			}
		}
		return json.Unmarshal([]byte(rec), l)
	})
	return l, err
}

func (ls *logins) put(tx *records.Tx, l *login) error {
	b, err := json.Marshal(l)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`UPDATE cli_logins SET record = ? WHERE id = ?`, string(b), digest(l.ID))
	return err
}

func (ls *logins) forget(tx *records.Tx, id string) error {
	_, err := tx.Exec(`DELETE FROM cli_logins WHERE id = ?`, digest(id))
	return err
}

// add keeps l from now for loginTTL, giving it an id, and for a device
// login a user code unused by any other, unless too many logins are waiting
// from its address or in all.
func (ls *logins) add(ctx context.Context, l *login) error {
	keys, err := ls.keys()
	if err != nil {
		return err
	}
	return ls.tx(ctx, "cli_logins", func(tx *records.Tx, now time.Time) error {
		addr := addressKey(l.From.IP)
		var all, fromAddr int
		if err := tx.Row(`SELECT count(*), count(CASE WHEN address = ? THEN 1 END) FROM cli_logins WHERE expires > ?`, []any{addr, records.Nanos(now)}, &all, &fromAddr); err != nil {
			return err
		}
		if all >= maxLogins || fromAddr >= maxLoginsPerAddr {
			return errBusy
		}
		l.Created, l.Expires = now, now.Add(loginTTL)
		b, err := json.Marshal(l)
		if err != nil {
			return err
		}
		for {
			if l.Flow == flowDevice {
				if l.UserCode, err = newUserCode(); err != nil {
					return err
				}
				l.ID = keys[0].deviceID(l.UserCode)
			} else if l.ID, err = randomString(16); err != nil {
				return err
			}
			n, err := tx.Exec(`INSERT INTO cli_logins (id, address, expires, record) VALUES (?, ?, ?, ?) ON CONFLICT (id) DO NOTHING`,
				digest(l.ID), addr, records.Nanos(l.Expires), string(b))
			if err != nil || n == 1 {
				return err
			}
		}
	})
}

// addressKey is what the per-address cap counts logins by: an IPv4
// address, or an IPv6 address's /64, since one host commonly holds a whole
// /64 and could otherwise spread its logins over it.
func addressKey(ip string) string {
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return ""
	}
	if addr = addr.Unmap(); addr.Is4() {
		return addr.String()
	}
	return netip.PrefixFrom(addr, 64).Masked().String()
}

// get answers login id, or why there is none waiting: errLoginGone,
// errLoginEnded or errAnswered. Another error is the store's.
func (ls *logins) get(ctx context.Context, id string) (login, error) {
	var l *login
	err := ls.tx(ctx, "", func(tx *records.Tx, now time.Time) (err error) {
		if l, err = ls.find(tx, now, id); err != nil {
			return err
		}
		return l.waiting(now)
	})
	if err != nil {
		return login{}, err
	}
	return *l, nil
}

// waiting is why l, nil for none, does not wait for its person.
func (l *login) waiting(now time.Time) error {
	switch {
	case l == nil:
		return errLoginGone
	case !now.Before(l.Expires):
		return errLoginEnded
	case l.Status != loginPending:
		return errAnswered
	}
	return nil
}

// lookup answers the device login whose user code is code, for the person
// sub, counting a code that is none against them, or errLookupLimit once
// they have entered too many wrong codes lately.
func (ls *logins) lookup(ctx context.Context, sub, code string) (login, error) {
	keys, err := ls.keys()
	if err != nil {
		return login{}, err
	}
	var ids []string
	for _, k := range keys {
		ids = append(ids, k.deviceID(normaliseUserCode(code)))
	}
	var l *login
	var why error // the count is kept, so it is not the transaction's error
	err = ls.tx(ctx, "cli_login_fails "+sub, func(tx *records.Tx, now time.Time) (err error) {
		var fails int
		if err := tx.Row(`SELECT count(*) FROM cli_login_fails WHERE person = ? AND at > ?`, []any{sub, records.Nanos(now.Add(-lookupWindow))}, &fails); err != nil {
			return err
		}
		if fails >= maxLookupFails {
			why = errLookupLimit
			return nil
		}
		if l, err = ls.find(tx, now, ids...); err != nil {
			return err
		}
		why = l.waiting(now)
		if l == nil {
			_, err = tx.Exec(`INSERT INTO cli_login_fails (person, at) VALUES (?, ?)`, sub, records.Nanos(now))
		}
		return err
	})
	if err == nil {
		err = why
	}
	if err != nil {
		return login{}, err
	}
	return *l, nil
}

// answer approves login id for by, with the scopes and permissions checked
// for them, or denies it, and answers it as it is then.
func (ls *logins) answer(ctx context.Context, id string, approve bool, by owner, scopes, perms []string, days int) (login, error) {
	var l *login
	err := ls.change(ctx, id, func(tx *records.Tx, now time.Time) (err error) {
		if l, err = ls.find(tx, now, id); err != nil {
			return err
		}
		if err := l.waiting(now); err != nil {
			return err
		}
		if !approve {
			l.Status = loginDenied
			return ls.put(tx, l)
		}
		if l.Flow == flowLoopback {
			if l.Code, err = randomString(32); err != nil {
				return err
			}
			l.CodeHash = digest(l.Code)
		}
		l.Status, l.Approver, l.Scopes, l.Permissions, l.Days = loginApproved, by, scopes, perms, days
		return ls.put(tx, l)
	})
	if err != nil {
		return login{}, err
	}
	return *l, nil
}

// take answers an approved login to the tool that proves it is its own,
// forgetting it, or the error code of why not: authorization_pending,
// slow_down, access_denied, expired_token or invalid_grant. A wrong
// verifier or code ends the login, and so does every answer but waiting.
// After an error nothing is known, and no token may be given.
func (ls *logins) take(ctx context.Context, id, verifier, code string) (got login, why string, err error) {
	err = ls.change(ctx, id, func(tx *records.Tx, now time.Time) error {
		got = login{}
		l, err := ls.find(tx, now, id)
		if err != nil {
			return err
		}
		if l == nil {
			why = "invalid_grant"
			return nil
		}
		sum := sha256.Sum256([]byte(verifier))
		want := base64.RawURLEncoding.EncodeToString(sum[:])
		switch {
		case subtle.ConstantTimeCompare([]byte(want), []byte(l.Challenge)) != 1:
			why = "invalid_grant"
		case !now.Before(l.Expires):
			why = "expired_token"
		case l.Status == loginPending:
			why = "authorization_pending"
			if !l.LastPoll.IsZero() && now.Sub(l.LastPoll) < l.Interval {
				l.Interval += loginInterval
				why = "slow_down"
			}
			l.LastPoll = now
			return ls.put(tx, l)
		case l.Status == loginDenied:
			why = "access_denied"
		case l.Flow == flowLoopback && (l.CodeHash == "" || subtle.ConstantTimeCompare([]byte(digest(code)), []byte(l.CodeHash)) != 1):
			why = "invalid_grant"
		default:
			why, got = "", *l
		}
		return ls.forget(tx, id)
	})
	if err != nil {
		return login{}, "", err
	}
	return got, why, nil
}

// sweep deletes logins that expired a loginTTL ago, and wrong codes older
// than lookupWindow.
func (ls *logins) sweep(ctx context.Context) error {
	return ls.tx(ctx, "", func(tx *records.Tx, now time.Time) error {
		if _, err := tx.Exec(`DELETE FROM cli_logins WHERE expires < ?`, records.Nanos(now.Add(-loginTTL))); err != nil {
			return err
		}
		_, err := tx.Exec(`DELETE FROM cli_login_fails WHERE at <= ?`, records.Nanos(now.Add(-lookupWindow)))
		return err
	})
}
