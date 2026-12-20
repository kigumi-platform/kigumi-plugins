package main

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// What the plugin knows is what core told it: for each user, what each auth
// plugin said when the user last signed in through it. The file is a cache
// the next sign-ins refill, so losing it hides users until they sign in
// again and nothing worse.

const storeFileName = "signins.json"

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

// store keeps the users who signed in in <data dir>/signins.json (mode
// 0600), rewritten on every change. version counts the changes.
type store struct {
	path string

	mu      sync.Mutex
	users   map[string]map[string]seen // user name -> auth plugin -> what it said
	version uint64
}

// openStore loads dir's file. One that cannot be parsed is set aside, not
// fatal: the users come back as they sign in.
func openStore(dir string) (*store, error) {
	st := &store{path: filepath.Join(dir, storeFileName), users: map[string]map[string]seen{}}
	b, err := os.ReadFile(st.path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, err
	case json.Unmarshal(b, &st.users) != nil:
		bad := st.path + ".corrupt"
		if err := os.Rename(st.path, bad); err != nil {
			return nil, err
		}
		st.users = map[string]map[string]seen{}
		slog.Warn("the list of users who signed in was corrupt; starting empty", "moved to", bad)
	}
	return st, nil
}

// note records that plugin said s of user, and answers whether anything
// changed. What is older than what the plugin said last is ignored, and an
// unchanged sign-in is noted again only once its time is refreshEvery old.
func (st *store) note(user, plugin string, s seen) (bool, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	byPlugin := st.users[user]
	old, had := byPlugin[plugin]
	if had && (!s.At.After(old.At) || sameSeen(old, s) && s.At.Sub(old.At) < refreshEvery) {
		return false, nil
	}
	if byPlugin == nil {
		byPlugin = map[string]seen{}
		st.users[user] = byPlugin
	}
	byPlugin[plugin] = s
	if err := st.saveLocked(); err != nil {
		if had {
			byPlugin[plugin] = old
		} else if delete(byPlugin, plugin); len(byPlugin) == 0 {
			delete(st.users, user)
		}
		return false, err
	}
	st.version++
	return true, nil
}

func sameSeen(a, b seen) bool {
	return a.IdPSubject == b.IdPSubject && a.Name == b.Name && a.Email == b.Email && a.Timezone == b.Timezone && slices.Equal(a.Groups, b.Groups)
}

// expire forgets what each plugin said longer than after before now, and
// the users nothing is left of.
func (st *store) expire(now time.Time, after time.Duration) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	cut := now.Add(-after)
	changed := false
	for user, byPlugin := range st.users {
		for plugin, s := range byPlugin {
			if s.At.Before(cut) {
				delete(byPlugin, plugin)
				changed = true
			}
		}
		if len(byPlugin) == 0 {
			delete(st.users, user)
		}
	}
	if !changed {
		return nil
	}
	st.version++ // what is served changes even when the file cannot
	return st.saveLocked()
}

// snapshot answers a copy of the users and the version it is of.
func (st *store) snapshot() (map[string]map[string]seen, uint64) {
	st.mu.Lock()
	defer st.mu.Unlock()
	out := make(map[string]map[string]seen, len(st.users))
	for user, byPlugin := range st.users {
		out[user] = maps.Clone(byPlugin)
	}
	return out, st.version
}

func (st *store) saveLocked() error {
	b, err := json.Marshal(st.users)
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

// nameOf answers the name in a ref of kind in the default namespace, "" for
// any other ref.
func nameOf(ref, kind string) string {
	name, ok := strings.CutPrefix(ref, kind+":default/")
	if !ok || !nameRE.MatchString(name) {
		return ""
	}
	return name
}
