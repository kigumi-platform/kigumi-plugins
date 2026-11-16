package main

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"sync"
)

// Each person's layer choices are in <data dir>/prefs.json (mode 0600),
// rewritten on every change, by identity sub. One replica keeps them;
// several need a shared store.

const (
	prefsFileName = "prefs.json"
	// maxPrefLayers is the most layers one person chooses about.
	maxPrefLayers = 500
)

// prefs is one person's choices: a layer on or off, by name, in place of
// its default.
type prefs struct {
	Layers map[string]bool `json:"layers"`
}

type prefStore struct {
	path string

	mu  sync.Mutex
	all map[string]prefs // sub -> choices
}

// openPrefs loads dir's file. One that cannot be parsed is set aside, not
// fatal: everyone starts with the defaults.
func openPrefs(dir string) (*prefStore, error) {
	st := &prefStore{path: filepath.Join(dir, prefsFileName), all: map[string]prefs{}}
	b, err := os.ReadFile(st.path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, err
	case json.Unmarshal(b, &st.all) != nil:
		bad := st.path + ".corrupt"
		if err := os.Rename(st.path, bad); err != nil {
			return nil, err
		}
		st.all = map[string]prefs{}
		slog.Warn("the layer choices were corrupt; starting with the defaults", "moved to", bad)
	}
	return st, nil
}

// get answers sub's choices, none when they made none.
func (st *prefStore) get(sub string) prefs {
	st.mu.Lock()
	defer st.mu.Unlock()
	return prefs{Layers: maps.Clone(st.all[sub].Layers)}
}

// set replaces sub's choices; none forgets them.
func (st *prefStore) set(sub string, p prefs) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	old, had := st.all[sub]
	if len(p.Layers) == 0 {
		delete(st.all, sub)
	} else {
		st.all[sub] = prefs{Layers: maps.Clone(p.Layers)}
	}
	if err := st.save(); err != nil {
		if had {
			st.all[sub] = old
		} else {
			delete(st.all, sub)
		}
		return err
	}
	return nil
}

// save writes the file whole, through a temporary one, so a crash leaves
// the old or the new.
func (st *prefStore) save() error {
	b, err := json.Marshal(st.all)
	if err != nil {
		return err
	}
	tmp := st.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, st.path)
}
