// Package spool keeps webhooks a plugin took on disk until they are worked
// on, so a plugin that stops loses none.
//
// Each lane, such as a git host, is worked on by itself, oldest first: a
// lane whose host is slow holds up no other. Within a lane, an item that
// has to wait (Later) holds up only those of its group, such as a
// repository, whose order matters.
package spool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// Item is a webhook taken.
type Item struct {
	ID       string              `json:"id"`
	Lane     string              `json:"lane"`
	Source   string              `json:"source"` // such as direct or forwarded
	Received time.Time           `json:"received"`
	Header   map[string][]string `json:"header"`
	Body     []byte              `json:"body"`
	// Confirmed is an item the sender's own host confirmed.
	Confirmed bool `json:"confirmed,omitempty"`
}

// entry is an item on disk, by its file.
type entry struct {
	name  string
	id    string
	group string // once worked on
	next  time.Time
	tries int
}

// Spool keeps items in a directory, one file each.
type Spool struct {
	dir string

	mu    sync.Mutex
	max   int
	count int
	lanes map[string][]*entry
	wakes map[string]chan struct{}
	start func(lane string) // starts a lane's work, once Work runs
}

// ErrFull is a spool at its limit: the sender is asked to try again.
var ErrFull = errors.New("spool full")

// Later is what work answers for an item that can't be worked on yet for a
// reason of its own: others go on, except those of its group. Any other
// error holds up the lane.
type Later struct{ Err error }

func (l *Later) Error() string { return l.Err.Error() }
func (l *Later) Unwrap() error { return l.Err }

const sep = "~" // in file names: <time>~<lane>~<id>.json

// Open opens the spool in dir, or makes one, for at most max items.
func Open(dir string, max int) (*Spool, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	sp := &Spool{dir: dir, max: max, lanes: map[string][]*entry{}, wakes: map[string]chan struct{}{}}
	files, err := os.ReadDir(dir) // by name, so by time
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		name := f.Name()
		if strings.HasPrefix(name, ".tmp-") {
			// Half written when the plugin stopped; its sender was never
			// told it was taken.
			os.Remove(filepath.Join(dir, name))
			continue
		}
		part := strings.Split(strings.TrimSuffix(name, ".json"), sep)
		if strings.HasPrefix(name, ".") {
			continue
		}
		if !strings.HasSuffix(name, ".json") || len(part) != 3 {
			slog.Warn("ignoring a file that isn't a webhook taken", "file", filepath.Join(dir, name))
			continue
		}
		sp.lanes[part[1]] = append(sp.lanes[part[1]], &entry{name: name, id: part[2]})
		sp.count++
	}
	return sp, nil
}

// SetMax sets how many items it keeps.
func (sp *Spool) SetMax(n int) {
	sp.mu.Lock()
	sp.max = n
	sp.mu.Unlock()
}

// Depth is how many items wait.
func (sp *Spool) Depth() int {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return sp.count
}

// Has reports whether the lane's item id waits.
func (sp *Spool) Has(lane, id string) bool {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return slices.ContainsFunc(sp.lanes[lane], func(e *entry) bool { return e.id == id })
}

// Put writes it durably: to a temporary file, synced, then renamed. Its
// lane and id are letters, digits, - and _ (see SafeID).
func (sp *Spool) Put(it *Item) error {
	if it.Lane != SafeID(it.Lane) || it.ID != SafeID(it.ID) {
		return fmt.Errorf("lane %q or id %q can't be in a file name", it.Lane, it.ID)
	}
	b, err := json.Marshal(it)
	if err != nil {
		return err
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.count >= sp.max {
		return ErrFull
	}
	name := strings.Join([]string{fmt.Sprintf("%020d", it.Received.UnixNano()), it.Lane, it.ID}, sep) + ".json"
	tmp := filepath.Join(sp.dir, ".tmp-"+name)
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err == nil {
		err = os.Rename(tmp, filepath.Join(sp.dir, name))
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	dir, err := os.Open(sp.dir)
	if err == nil {
		err = errors.Join(dir.Sync(), dir.Close())
	}
	if err != nil {
		// Not sure to be there after a crash, so not taken.
		os.Remove(filepath.Join(sp.dir, name))
		return err
	}
	sp.lanes[it.Lane] = append(sp.lanes[it.Lane], &entry{name: name, id: it.ID})
	sp.count++
	if sp.start != nil {
		sp.start(it.Lane)
		select {
		case sp.wakes[it.Lane] <- struct{}{}:
		default:
		}
	}
	return nil
}

// SafeID makes an id fit a file name.
func SafeID(id string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, id)
}

// Work has every item worked on until ctx ends and what was being worked on
// has stopped, and lets go of each once
// do answers nil. group is what an item belongs to within its lane; done,
// when not nil, is called after each one done.
func (sp *Spool) Work(ctx context.Context, group func(*Item) string, do func(context.Context, *Item) error, done func()) {
	var wg sync.WaitGroup
	sp.mu.Lock()
	sp.start = func(lane string) { // with sp.mu held
		if sp.wakes[lane] == nil {
			wake := make(chan struct{}, 1)
			sp.wakes[lane] = wake
			wg.Go(func() { sp.work(ctx, lane, wake, group, do, done) })
		}
	}
	for lane := range sp.lanes {
		sp.start(lane)
	}
	sp.mu.Unlock()
	<-ctx.Done()
	sp.mu.Lock()
	sp.start = nil // what is taken from here on waits for the next start
	sp.wakes = map[string]chan struct{}{}
	sp.mu.Unlock()
	wg.Wait()
}

func (sp *Spool) work(ctx context.Context, lane string, wake <-chan struct{}, group func(*Item) string, do func(context.Context, *Item) error, done func()) {
	backoff := time.Second
	for ctx.Err() == nil {
		wait, err := sp.pass(ctx, lane, group, do, done)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			slog.Warn("can't work on webhooks yet; trying again", "from", lane, "err", err, "in", backoff)
			select {
			case <-ctx.Done():
			case <-time.After(backoff):
			}
			backoff = min(backoff*2, time.Minute)
			continue
		}
		backoff = time.Second
		select {
		case <-ctx.Done():
		case <-wake:
		case <-time.After(wait):
		}
	}
}

// pass works on the lane's items that can be, oldest first. It answers how
// long until one that waits is due, or the error that holds up the lane.
func (sp *Spool) pass(ctx context.Context, lane string, group func(*Item) string, do func(context.Context, *Item) error, done func()) (time.Duration, error) {
	sp.mu.Lock()
	entries := slices.Clone(sp.lanes[lane])
	sp.mu.Unlock()
	wait := time.Minute
	held := map[string]bool{}
	for _, e := range entries {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		if e.group != "" && held[e.group] {
			continue
		}
		if left := time.Until(e.next); left > 0 {
			wait, held[e.group] = min(wait, left), true
			continue
		}
		it, err := sp.read(e)
		if err != nil {
			return 0, err
		}
		if it == nil {
			sp.remove(lane, e)
			continue
		}
		if e.group == "" {
			if e.group = group(it); e.group == "" {
				e.group = e.name // of none, so it holds up none
			}
			if held[e.group] {
				continue
			}
		}
		err = do(ctx, it)
		var later *Later
		switch {
		case err != nil && ctx.Err() != nil:
			return 0, ctx.Err()
		case errors.As(err, &later):
			pause := min(time.Second<<min(e.tries, 6), time.Minute)
			slog.Info("a webhook waits; trying again", "from", lane, "delivery", it.ID, "err", err, "in", pause)
			e.tries++
			e.next = time.Now().Add(pause)
			wait, held[e.group] = min(wait, pause), true
			continue
		case err != nil:
			return 0, err
		}
		if err := os.Remove(filepath.Join(sp.dir, e.name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return 0, err // worked on again, which makes nothing twice
		}
		sp.remove(lane, e)
		if done != nil {
			done()
		}
	}
	return wait, nil
}

// read reads e's item, or sets one that is damaged aside, never tried for
// ever, and answers nil.
func (sp *Spool) read(e *entry) (*Item, error) {
	path := filepath.Join(sp.dir, e.name)
	b, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	var it Item
	if err == nil {
		err = json.Unmarshal(b, &it)
	}
	if err == nil {
		return &it, nil
	}
	slog.Error("can't read a webhook; setting it aside", "file", e.name, "err", err)
	if err := os.Rename(path, filepath.Join(sp.dir, ".bad-"+e.name)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return nil, nil
}

// remove forgets e.
func (sp *Spool) remove(lane string, e *entry) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	sp.lanes[lane] = slices.DeleteFunc(sp.lanes[lane], func(o *entry) bool { return o == e })
	sp.count--
}
