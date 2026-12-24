package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

// What became of each subscription's latest events, for its Deliveries
// tab: the last maxRecords, and every dead letter for keepRecords, kept
// with its event so it can be tried again. Kept in the data directory
// (events/<hash>.records.json), written anew at each change.

const (
	maxRecords   = 200
	maxExchanges = 50
	keepRecords  = 7 * 24 * time.Hour
)

// record is one event or resync done with.
type record struct {
	ID       string    `json:"id"`
	Type     string    `json:"type,omitempty"`
	Subject  string    `json:"subject,omitempty"`
	Resync   string    `json:"resync,omitempty"`
	Queued   time.Time `json:"queued"`
	At       time.Time `json:"at"`
	Attempts int       `json:"attempts"`
	Result   string    `json:"result"`
	// Status and Message are the endpoint's answer to the last try.
	Status  int    `json:"status,omitempty"`
	Message string `json:"message,omitempty"`
	// Item is a dead letter's, for Try again; nil once tried again.
	Item *item `json:"item,omitempty"`
	// Exchange is the last try's request and answer, kept for the newest
	// maxExchanges records and dead letters.
	Exchange *exchange `json:"exchange,omitempty"`
}

// records keeps every subscription's records.
type records struct {
	dir string
	now func() time.Time

	mu sync.Mutex
	by map[string][]record // newest first, by subscription ref
}

func newRecords(dir string, now func() time.Time) *records {
	return &records{dir: dir, now: now, by: map[string][]record{}}
}

func (r *records) path(ref string) string {
	sum := sha256.Sum256([]byte(ref))
	return filepath.Join(r.dir, queueDir, hex.EncodeToString(sum[:12])+".records.json")
}

// load answers ref's records, read from disk the first time.
func (r *records) load(ref string) []record {
	if recs, ok := r.by[ref]; ok {
		return recs
	}
	var recs []record
	if b, err := os.ReadFile(r.path(ref)); err == nil {
		_ = json.Unmarshal(b, &recs)
	}
	r.by[ref] = recs
	return recs
}

// add records what became of it after attempts tries.
func (r *records) add(ref string, it item, o outcome, attempts int, at time.Time) {
	rec := record{ID: it.ID, Resync: it.Resync, Queued: it.At, At: at, Attempts: attempts, Result: o.done, Status: o.res.status, Message: clip(o.res.message, 300), Exchange: o.res.exchange}
	if it.Event != nil {
		var ev struct{ Type, Subject string }
		_ = json.Unmarshal(it.Event, &ev)
		rec.Type, rec.Subject = ev.Type, ev.Subject
	}
	if o.done == resultDeadLettered {
		kept := it
		rec.Item = &kept
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	recs := append([]record{rec}, r.load(ref)...)
	r.by[ref] = r.prune(recs)
	r.save(ref)
}

// prune keeps the newest maxRecords, and dead letters younger than
// keepRecords. Callers hold r.mu.
func (r *records) prune(recs []record) []record {
	out := recs[:0]
	cut := r.now().Add(-keepRecords)
	for i, rec := range recs {
		if rec.At.Before(cut) {
			continue
		}
		if i >= maxExchanges && rec.Item == nil {
			rec.Exchange = nil
		}
		if i < maxRecords || rec.Item != nil {
			out = append(out, rec)
		}
	}
	return out
}

// save writes ref's records. Callers hold r.mu.
func (r *records) save(ref string) {
	b, _ := json.Marshal(r.by[ref])
	err := os.MkdirAll(filepath.Dir(r.path(ref)), 0o700)
	if err == nil {
		err = writePrivate(r.path(ref), b)
	}
	if err != nil {
		slog.Error("cannot keep a subscription's deliveries", "subscription", ref, "err", err)
	}
}

// list answers ref's records, newest first, and how many are dead letters
// still to try again.
func (r *records) list(ref string) ([]record, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	recs := r.prune(slices.Clone(r.load(ref)))
	dead := 0
	for _, rec := range recs {
		if rec.Item != nil {
			dead++
		}
	}
	return recs, dead
}

// get answers ref's record id.
func (r *records) get(ref, id string) (record, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	recs := r.load(ref)
	i := slices.IndexFunc(recs, func(rec record) bool { return rec.ID == id })
	if i < 0 {
		return record{}, false
	}
	return recs[i], true
}

var errNoDeadLetter = errors.New("no dead letter with that id")

// retry takes ref's dead letter id out of the records, to be queued again.
func (r *records) retry(ref, id string) (item, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	recs := r.load(ref)
	i := slices.IndexFunc(recs, func(rec record) bool { return rec.ID == id && rec.Item != nil })
	if i < 0 {
		return item{}, errNoDeadLetter
	}
	it := *recs[i].Item
	recs[i].Item, recs[i].Result = nil, resultRetried
	r.save(ref)
	return it, nil
}

// deadLetters counts every subscription's dead letters, for the metric.
func (r *records) deadLetters() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, recs := range r.by {
		for _, rec := range recs {
			if rec.Item != nil {
				n++
			}
		}
	}
	return n
}

// forget drops a removed subscription's records.
func (r *records) forget(ref string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.by, ref)
	if err := os.Remove(r.path(ref)); err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.Warn("cannot remove a removed subscription's records", "subscription", ref, "err", err)
	}
}
