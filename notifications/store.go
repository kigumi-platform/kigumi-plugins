package main

import (
	"context"
	"crypto/rand"
	"embed"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/shortlived"
	records "kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

var migrations = records.Join(records.MustLoad(migrationFiles, "migrations"), shortlived.Migrations)

// atOnce is how many rows one statement names.
const atOnce = 200

// marks is n parameters of a statement: ?, ?, ?.
func marks(n int) string { return "?" + strings.Repeat(", ?", n-1) }

// anys are vs as a statement's parameters.
func anys(vs []string) []any {
	out := make([]any, len(vs))
	for i, v := range vs {
		out[i] = records.Text(v)
	}
	return out
}

// numbered takes n numbers of name's, answering the first. The row it
// changes keeps other replicas waiting until tx ends, so what is numbered
// later is seen later.
func numbered(tx *records.Tx, name string, n int) (int64, error) {
	if _, err := tx.Exec(`UPDATE numbers SET last = last + ? WHERE name = ?`, n, name); err != nil {
		return 0, err
	}
	var last int64
	err := tx.Row(`SELECT last FROM numbers WHERE name = ?`, []any{name}, &last)
	return last - int64(n) + 1, err
}

// writeStoreError answers that the hub's database can't be used now.
func writeStoreError(w http.ResponseWriter, r *http.Request, err error) {
	slog.WarnContext(r.Context(), "the hub's records can't be used", "err", err)
	w.Header().Set("Retry-After", "5")
	writeError(w, http.StatusServiceUnavailable, "store_unavailable", "Couldn't use the notification records. Try again in a moment.")
}

// note is one notification in one person's inbox.
type note struct {
	ID       string `json:"id"`
	Plugin   string `json:"plugin"`
	Topic    string `json:"topic"`
	Title    string `json:"title"`
	Body     string `json:"body,omitempty"`
	Link     string `json:"link,omitempty"`
	Severity string `json:"severity"`
	Key      string `json:"dedupeKey,omitempty"`
	// Reason is why it reached the person: named, or through a group.
	Reason reason            `json:"reason"`
	Labels map[string]string `json:"labels,omitempty"`
	// Timestamps are the sender's times its title and body write by
	// name, filled in when the person reads it, in their zone then.
	Timestamps map[string]time.Time `json:"timestamps,omitempty"`
	Read       bool                 `json:"read"`
	At         time.Time            `json:"at"`
}

// thing is what n is about, the same for each notification of one
// sender's topic and dedupe key; "" without a key.
func (n *note) thing() string {
	if n.Key == "" {
		return ""
	}
	return records.Text(n.Plugin + "/" + n.Topic + "/" + n.Key)
}

// store keeps the inboxes.
type store struct {
	db *records.DB
	// onChange, when set, hears whose inboxes changed, once saved.
	onChange func(users ...string)
}

// changed tells onChange whose inboxes changed.
func (st *store) changed(users ...string) {
	if st.onChange != nil && len(users) > 0 {
		st.onChange(users...)
	}
}

// inboxCopy is one person's inbox copy, and why it reached them.
type inboxCopy struct {
	User   string
	Reason reason
}

// deliver puts n in each recipient's inbox, unread, in place of one about
// the same thing, and keeps each inbox to max, dropping the oldest.
func deliver(tx *records.Tx, to []inboxCopy, n note, max int) error {
	if len(to) == 0 {
		return nil
	}
	seq, err := numbered(tx, "inbox", len(to))
	if err != nil {
		return err
	}
	thing := n.thing()
	for part := range slices.Chunk(to, atOnce) {
		people := make([]string, len(part))
		var rows []any
		for i, rc := range part {
			m := n
			m.ID, m.Read, m.Reason = newID(), false, rc.Reason
			b, err := json.Marshal(m)
			if err != nil {
				return err
			}
			people[i] = rc.User
			rows = append(rows, m.ID, records.Text(rc.User), seq, records.Nanos(n.At), 1, thing, string(b))
			seq++
		}
		if thing != "" {
			if _, err := tx.Exec(`DELETE FROM inbox WHERE thing = ? AND person IN (`+marks(len(people))+`)`, append([]any{thing}, anys(people)...)...); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`INSERT INTO inbox (id, person, seq, at, unread, thing, note) VALUES (?, ?, ?, ?, ?, ?, ?)`+
			strings.Repeat(`, (?, ?, ?, ?, ?, ?, ?)`, len(part)-1), rows...); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM inbox WHERE id IN (SELECT id FROM (
			SELECT id, row_number() OVER (PARTITION BY person ORDER BY seq DESC) AS place FROM inbox WHERE person IN (`+marks(len(people))+`)) AS placed WHERE place > ?)`,
			append(anys(people), max)...); err != nil {
			return err
		}
	}
	return nil
}

// list answers user's inbox in the order people work through it, and how
// many are unread: the unread first, the most severe of them first, each
// newest first; then the read, newest first.
func (st *store) list(ctx context.Context, user string) ([]note, int, error) {
	box, unread := []note{}, 0
	err := st.db.Each(ctx, `SELECT unread, note FROM inbox WHERE person = ? ORDER BY seq DESC`, []any{records.Text(user)}, func(scan func(...any) error) error {
		var (
			new int
			b   string
			n   note
		)
		if err := scan(&new, &b); err != nil {
			return err
		}
		if err := json.Unmarshal([]byte(b), &n); err != nil {
			return err
		}
		n.Read = new == 0
		unread += new
		box = append(box, n)
		return nil
	})
	if err != nil {
		return nil, 0, err
	}
	slices.SortStableFunc(box, func(a, b note) int {
		switch {
		case a.Read != b.Read:
			if a.Read {
				return 1
			}
			return -1
		case a.Read:
			return 0
		}
		return slices.Index(severities, b.Severity) - slices.Index(severities, a.Severity)
	})
	return box, unread, nil
}

// markRead marks user's notifications with ids read, or all of them, and
// answers how many are unread now.
func (st *store) markRead(ctx context.Context, user string, ids []string, all bool) (int, error) {
	q := `UPDATE inbox SET unread = 0 WHERE person = ? AND unread = 1`
	if all {
		return st.change(ctx, user, q, nil)
	}
	return st.change(ctx, user, q+` AND id IN (`, ids)
}

// dismiss removes user's notifications ids, and answers how many are
// unread now; ids that are not theirs are no error.
func (st *store) dismiss(ctx context.Context, user string, ids []string) (int, error) {
	return st.change(ctx, user, `DELETE FROM inbox WHERE person = ? AND id IN (`, ids)
}

// change runs q on user's inbox, q ending with an open list for ids when
// there are any.
func (st *store) change(ctx context.Context, user, q string, ids []string) (int, error) {
	args := []any{records.Text(user)}
	if len(ids) > 0 {
		q, args = q+marks(len(ids))+`)`, append(args, anys(ids)...)
	}
	var (
		n      int64
		unread int
	)
	err := st.db.Tx(ctx, func(tx *records.Tx) error {
		var err error
		if n, err = tx.Exec(q, args...); err != nil {
			return err
		}
		return tx.Row(`SELECT count(*) FROM inbox WHERE person = ? AND unread = 1`, args[:1], &unread)
	})
	if err != nil {
		return 0, err
	}
	if n > 0 {
		st.changed(user)
	}
	return unread, nil
}

// expire forgets the notifications sent before cut.
func (st *store) expire(ctx context.Context, cut time.Time) error {
	var people []string
	err := st.db.Tx(ctx, func(tx *records.Tx) error {
		people = nil
		err := tx.Each(`SELECT DISTINCT person FROM inbox WHERE at < ?`, []any{records.Nanos(cut)}, func(scan func(...any) error) error {
			var p string
			err := scan(&p)
			people = append(people, p)
			return err
		})
		if err != nil || len(people) == 0 {
			return err
		}
		_, err = tx.Exec(`DELETE FROM inbox WHERE at < ?`, records.Nanos(cut))
		return err
	})
	if err != nil {
		return err
	}
	st.changed(people...)
	return nil
}

func newID() string {
	b := make([]byte, 12)
	rand.Read(b)
	return hex.EncodeToString(b)
}
