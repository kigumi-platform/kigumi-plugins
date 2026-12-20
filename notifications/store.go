package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

// The inboxes are in <data dir>/inboxes.json (mode 0600), rewritten on
// every change: each person's notifications, newest first. One replica
// keeps them; several need a shared store.

const storeFileName = "inboxes.json"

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

// sameThing reports whether n and m are about the same thing: the same
// sender's topic and dedupe key.
func (n *note) sameThing(m *note) bool {
	return n.Key != "" && n.Key == m.Key && n.Plugin == m.Plugin && n.Topic == m.Topic
}

type store struct {
	path string

	mu    sync.Mutex
	boxes map[string][]note // user ref -> notifications, newest first

	// onChange, when set, hears whose inboxes changed, once saved.
	onChange func(users ...string)
}

// changed tells onChange whose inboxes changed.
func (st *store) changed(users ...string) {
	if st.onChange != nil && len(users) > 0 {
		st.onChange(users...)
	}
}

// openStore loads dir's file. One that cannot be parsed is set aside, not
// fatal: inboxes start empty.
func openStore(dir string) (*store, error) {
	st := &store{path: filepath.Join(dir, storeFileName), boxes: map[string][]note{}}
	b, err := os.ReadFile(st.path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, err
	case json.Unmarshal(b, &st.boxes) != nil:
		bad := st.path + ".corrupt"
		if err := os.Rename(st.path, bad); err != nil {
			return nil, err
		}
		st.boxes = map[string][]note{}
		slog.Warn("the inboxes were corrupt; starting empty", "moved to", bad)
	}
	return st, nil
}

// deliver puts n in each recipient's inbox, unread, in place of one about
// the same thing, and keeps each inbox to max, dropping the oldest.
// inboxCopy is one person's inbox copy, and why it reached them.
type inboxCopy struct {
	User   string
	Reason reason
}

func (st *store) deliver(to []inboxCopy, n note, max int) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	old := make(map[string][]note, len(to))
	for _, rc := range to {
		u := rc.User
		box := st.boxes[u]
		old[u] = box
		m := n
		m.ID = newID()
		m.Read = false
		m.Reason = rc.Reason
		box = slices.DeleteFunc(slices.Clone(box), func(o note) bool { return o.sameThing(&m) })
		box = append([]note{m}, box...)
		if len(box) > max {
			box = box[:max]
		}
		st.boxes[u] = box
	}
	if err := st.saveLocked(); err != nil {
		for u, box := range old {
			if box == nil {
				delete(st.boxes, u)
			} else {
				st.boxes[u] = box
			}
		}
		return err
	}
	users := make([]string, 0, len(to))
	for _, rc := range to {
		users = append(users, rc.User)
	}
	st.changed(users...)
	return nil
}

// list answers a copy of user's inbox in the order people work through
// it, and how many are unread: the unread first, the most severe of them
// first, each newest first; then the read, newest first.
func (st *store) list(user string) ([]note, int) {
	st.mu.Lock()
	defer st.mu.Unlock()
	box := slices.Clone(st.boxes[user]) // newest first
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
	unread := 0
	for _, n := range box {
		if !n.Read {
			unread++
		}
	}
	return box, unread
}

// markRead marks user's notifications with ids read, or all of them, and
// answers how many are unread now.
func (st *store) markRead(user string, ids []string, all bool) (int, error) {
	return st.change(user, func(box []note) []note {
		for i := range box {
			if all || slices.Contains(ids, box[i].ID) {
				box[i].Read = true
			}
		}
		return box
	})
}

// dismiss removes user's notifications ids, and answers how many are
// unread now; ids that are not theirs are no error.
func (st *store) dismiss(user string, ids []string) (int, error) {
	return st.change(user, func(box []note) []note {
		return slices.DeleteFunc(box, func(n note) bool { return slices.Contains(ids, n.ID) })
	})
}

// change applies f to a copy of user's inbox and saves it, if it changed.
func (st *store) change(user string, f func([]note) []note) (int, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	old := st.boxes[user]
	box := f(slices.Clone(old))
	unread := 0
	for _, n := range box {
		if !n.Read {
			unread++
		}
	}
	// f only marks notifications read and drops them.
	if slices.EqualFunc(box, old, func(a, b note) bool { return a.ID == b.ID && a.Read == b.Read }) {
		return unread, nil
	}
	if len(box) == 0 {
		delete(st.boxes, user)
	} else {
		st.boxes[user] = box
	}
	if err := st.saveLocked(); err != nil {
		st.boxes[user] = old
		return 0, err
	}
	st.changed(user)
	return unread, nil
}

// expire forgets the notifications sent before cut.
func (st *store) expire(cut time.Time) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	var changed []string
	for u, box := range st.boxes {
		kept := slices.DeleteFunc(slices.Clone(box), func(n note) bool { return n.At.Before(cut) })
		if len(kept) == len(box) {
			continue
		}
		changed = append(changed, u)
		if len(kept) == 0 {
			delete(st.boxes, u)
		} else {
			st.boxes[u] = kept
		}
	}
	if len(changed) == 0 {
		return nil
	}
	if err := st.saveLocked(); err != nil {
		return err
	}
	st.changed(changed...)
	return nil
}

func (st *store) saveLocked() error {
	b, err := json.Marshal(st.boxes)
	if err != nil {
		return err
	}
	return writePrivate(st.path, b)
}

// writePrivate replaces path with b, readable by the plugin's user only,
// so a crash leaves the old file or the new one, never half of one.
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

func newID() string {
	b := make([]byte, 12)
	rand.Read(b)
	return hex.EncodeToString(b)
}
