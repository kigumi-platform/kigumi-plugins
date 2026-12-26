package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

// What the plugin knows is what core told it: for each user, what each auth
// plugin said when the user last signed in through it. The next sign-ins
// refill it, so losing it hides users until they sign in again and nothing
// worse.

//go:embed migrations/*.sql
var migrationFiles embed.FS

var migrations = store.MustLoad(migrationFiles, "migrations")

// refreshEvery is how stale a sign-in's time may get before an unchanged
// sign-in is noted again: session checks come every few seconds, and
// expiry needs no more than this.
const refreshEvery = time.Hour

// seen is what one auth plugin last said of a user.
type seen struct {
	IdPSubject string    `json:"idpSubject,omitempty"`
	Groups     []string  `json:"groups,omitempty"`
	Name       string    `json:"name,omitempty"`
	Email      string    `json:"email,omitempty"`
	Timezone   string    `json:"timezone,omitempty"`
	At         time.Time `json:"at"`
}

// signins are the users who signed in, in the plugin's store.
type signins struct{ db *store.DB }

const nextVersion = `UPDATE signins_version SET version = version + 1`

// note records that plugin said s of user, and answers whether anything
// changed. What is older than what the plugin said last is ignored, and an
// unchanged sign-in is noted again only once its time is refreshEvery old.
func (st *signins) note(ctx context.Context, user, plugin string, s seen) (changed bool, err error) {
	err = st.db.Tx(ctx, func(tx *store.Tx) error {
		changed = false
		var said string
		err := tx.Row(`SELECT said FROM signins WHERE person = ? AND plugin = ?`, []any{user, plugin}, &said)
		switch {
		case errors.Is(err, store.ErrNoRows):
		case err != nil:
			return err
		default:
			var old seen
			if err := json.Unmarshal([]byte(said), &old); err != nil {
				return err
			}
			if !s.At.After(old.At) || sameSeen(old, s) && s.At.Sub(old.At) < refreshEvery {
				return nil
			}
		}
		b, err := json.Marshal(s)
		if err != nil {
			return err
		}
		// Of two at once the later sign-in stays.
		n, err := tx.Exec(`INSERT INTO signins (person, plugin, at, said) VALUES (?, ?, ?, ?)
			ON CONFLICT (person, plugin) DO UPDATE SET at = excluded.at, said = excluded.said WHERE signins.at < excluded.at`,
			user, plugin, store.Nanos(s.At), store.Text(string(b)))
		if err != nil || n == 0 {
			return err
		}
		changed = true
		_, err = tx.Exec(nextVersion)
		return err
	})
	return changed, err
}

func sameSeen(a, b seen) bool {
	return a.IdPSubject == b.IdPSubject && a.Name == b.Name && a.Email == b.Email && a.Timezone == b.Timezone && slices.Equal(a.Groups, b.Groups)
}

// expire forgets what each plugin said longer than after before now, and
// answers the version then.
func (st *signins) expire(ctx context.Context, now time.Time, after time.Duration) (version int64, err error) {
	var old int
	if err := st.db.Row(ctx, `SELECT COUNT(*) FROM signins WHERE at < ?`, []any{store.Nanos(now.Add(-after))}, &old); err != nil {
		return 0, err
	}
	if old > 0 {
		if err := st.db.Tx(ctx, func(tx *store.Tx) error {
			if _, err := tx.Exec(`DELETE FROM signins WHERE at < ?`, store.Nanos(now.Add(-after))); err != nil {
				return err
			}
			_, err := tx.Exec(nextVersion)
			return err
		}); err != nil {
			return 0, err
		}
	}
	err = st.db.Row(ctx, `SELECT version FROM signins_version`, nil, &version)
	return version, err
}

// all answers what each plugin said of each user, and a version it is at
// least of: a change in between is read again at the next one.
func (st *signins) all(ctx context.Context) (map[string]map[string]seen, int64, error) {
	var version int64
	if err := st.db.Row(ctx, `SELECT version FROM signins_version`, nil, &version); err != nil {
		return nil, 0, err
	}
	out := map[string]map[string]seen{}
	err := st.db.Each(ctx, `SELECT person, plugin, said FROM signins`, nil, func(scan func(...any) error) error {
		var user, plugin, said string
		if err := scan(&user, &plugin, &said); err != nil {
			return err
		}
		var s seen
		if err := json.Unmarshal([]byte(said), &s); err != nil {
			return err
		}
		if out[user] == nil {
			out[user] = map[string]seen{}
		}
		out[user][plugin] = s
		return nil
	})
	return out, version, err
}

// nameOf answers the name in a ref of kind in the default namespace, "" for
// any other ref.
func nameOf(ref, kind string) string {
	name, ok := strings.CutPrefix(ref, kind+":default/")
	if !ok || !nameRE.MatchString(name) {
		return ""
	}
	return name
}
