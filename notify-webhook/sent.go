package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	sentFileName = "sent.json"
	// keepSent is how long a sent delivery is remembered: longer than the
	// hub keeps trying one.
	keepSent = 7 * 24 * time.Hour
	maxSent  = 100000
)

// sentLog remembers which deliveries were sent, in sent.json in the data
// directory, so a try whose answer was lost does not send again; and
// which are being sent now.
type sentLog struct {
	path string

	mu     sync.Mutex
	m      map[string]time.Time
	flight map[string]bool
}

func openSent(dir string) (*sentLog, error) {
	l := &sentLog{path: filepath.Join(dir, sentFileName), m: map[string]time.Time{}, flight: map[string]bool{}}
	b, err := os.ReadFile(l.path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return l, nil
	case err != nil:
		return nil, err
	}
	if err := json.Unmarshal(b, &l.m); err != nil {
		return nil, fmt.Errorf("%s: %v", l.path, err)
	}
	return l, nil
}

func (l *sentLog) get(id string) (time.Time, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	at, ok := l.m[id]
	return at, ok
}

// begin marks id as being sent; false when it already is.
func (l *sentLog) begin(id string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.flight[id] {
		return false
	}
	l.flight[id] = true
	return true
}

func (l *sentLog) done(id string) {
	l.mu.Lock()
	delete(l.flight, id)
	l.mu.Unlock()
}

// add remembers id as sent at, forgetting what is older than keepSent,
// and the oldest past maxSent.
func (l *sentLog) add(id string, at time.Time) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.m[id] = at
	var oldest string
	for k, t := range l.m {
		if at.Sub(t) > keepSent {
			delete(l.m, k)
		} else if oldest == "" || t.Before(l.m[oldest]) {
			oldest = k
		}
	}
	if len(l.m) > maxSent {
		delete(l.m, oldest)
	}
	b, err := json.Marshal(l.m)
	if err != nil {
		return err
	}
	return writePrivate(l.path, b)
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
