package main

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"os"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/download"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

// Keeping the public lists current. One replica reads them into the
// database, and each takes them from there. The last good ones stay while a
// source is away or has something that can't be right.

//go:embed migrations/*.sql
var migrationFiles embed.FS

var migrations = store.MustLoad(migrationFiles, "migrations")

const (
	readEvery     = 24 * time.Hour
	readFileEvery = 5 * time.Minute
	readSpread    = time.Hour // so that not everyone asks at once
	retryFirst    = 5 * time.Minute
	retryMost     = 6 * time.Hour
	readFor       = 2 * time.Minute
	// mostLost is how many of its entries a newer list may lack, in percent.
	mostLost = 10
	// staleAfter is how long a list is used without a word.
	staleAfter = 7 * 24 * time.Hour

	condLists = "ListsCurrent"
)

// stepEvery is how often each replica looks at what is due. Tests change it.
var stepEvery = 30 * time.Second

var listTitles = map[string]string{listKEV: "the list of attacked vulnerabilities (KEV)", listEPSS: "the list of EPSS scores"}

// listRow is what is noted of a list in the database.
type listRow struct {
	origin, etag, failure          string
	entries, read, checked, failed int64
}

func (s *server) listRow(ctx context.Context, name string) (*listRow, error) {
	r := &listRow{}
	err := s.db.Row(ctx, `SELECT origin, etag, entries, read_at, checked_at, failed_at, failure FROM lists WHERE name = ?`, []any{name},
		&r.origin, &r.etag, &r.entries, &r.read, &r.checked, &r.failed, &r.failure)
	if errors.Is(err, store.ErrNoRows) {
		return r, nil
	}
	return r, err
}

// takeLists uses the lists in the database when they are others than those
// in use, and says in the health how old they are.
func (s *server) takeLists(ctx context.Context) {
	c, now := s.config(), s.now()
	reason, msg, tried := "", "", true
	for _, name := range listNames {
		if c.list(name).Source == sourceOff {
			if s.usedLists[name] != -1 {
				s.usedLists[name] = -1
				l, _ := s.lists.Load().with(name, nil)
				s.lists.Store(l)
			}
			s.metrics.checked.DeleteLabelValues(name)
			s.metrics.entries.DeleteLabelValues(name)
			continue
		}
		row, err := s.listRow(ctx, name)
		if err != nil {
			slog.WarnContext(ctx, "can't look for a newer list", "list", name, "err", err)
			return
		}
		if row.read != 0 && row.read != s.usedLists[name] {
			var body []byte
			l := (*lists)(nil)
			if err = s.db.Row(ctx, `SELECT body, read_at FROM lists WHERE name = ?`, []any{name}, &body, &row.read); err == nil {
				l, err = s.lists.Load().with(name, body)
			}
			if err != nil {
				slog.WarnContext(ctx, "can't use the list in the database", "list", name, "err", err)
				return
			}
			s.lists.Store(l)
			s.usedLists[name] = row.read
			slog.InfoContext(ctx, "using a public list", "list", name, "entries", row.entries)
		}
		tried = tried && (row.read != 0 || row.failed != 0)
		s.metrics.checked.WithLabelValues(name).Set(float64(row.checked))
		s.metrics.entries.WithLabelValues(name).Set(float64(row.entries))
		if reason != "" {
			continue
		}
		title := listTitles[name]
		switch checked := time.Unix(row.checked, 0); {
		case row.read == 0 && row.failed != 0:
			reason, msg = "NoList", "Can't read "+title+": "+row.failure
		case row.read == 0:
			reason, msg = "Reading", "Reading "+title
		case now.Sub(checked) > staleAfter:
			reason, msg = "Old", "Using "+title+" of "+checked.UTC().Format(time.DateOnly)
			if row.failure != "" {
				msg += ": " + row.failure
			}
		}
	}
	if tried {
		s.listsTried.Store(true)
	}
	switch reason {
	case "":
		s.health.Set(condLists, true, "Current", "")
	case "Reading":
		s.health.SetStatus(condLists, health.Unknown, reason, msg)
	default:
		s.health.Set(condLists, false, reason, msg)
	}
}

// refreshList is the work of the replica that reads the source of a list.
func (s *server) refreshList(ctx context.Context, name string) {
	var next time.Time
	var tries int
	origin := ""
	t := time.NewTicker(stepEvery)
	defer t.Stop()
	for ctx.Err() == nil {
		if c := s.config().list(name); s.configured.Load() && c.Source != sourceOff {
			now := s.now()
			if o := c.origin(); o != origin {
				// After a restart, or for another source: what the database has
				// tells when it is due.
				if row, err := s.listRow(ctx, name); err == nil {
					origin, tries, next = o, 0, time.Time{}
					if row.origin == o && row.failed == 0 {
						next = time.Unix(row.checked, 0).Add(c.every())
					}
				}
			}
			if origin != "" && !now.Before(next) {
				wait, err := s.readList(ctx, name, c)
				if err == nil {
					tries, next = 0, now.Add(c.every())
				} else if ctx.Err() == nil {
					tries++
					next = now.Add(max(wait, min(retryFirst<<min(tries-1, 10), retryMost)))
					if c.Source == sourceFile {
						next = now.Add(readFileEvery)
					}
					slog.WarnContext(ctx, "can't read a newer list", "list", name, "from", origin, "again", next.Sub(now).Round(time.Second), "err", err)
				}
			}
		}
		select {
		case <-ctx.Done():
		case <-t.C:
		}
	}
}

func (c *listConfig) every() time.Duration {
	if c.Source == sourceFile {
		return readFileEvery
	}
	return readEvery + rand.N(readSpread)
}

// readList reads a newer list into the database. wait is how long the source
// asked to be left alone.
func (s *server) readList(ctx context.Context, name string, c *listConfig) (wait time.Duration, err error) {
	ctx, cancel := context.WithTimeout(ctx, readFor)
	defer cancel()
	row, err := s.listRow(ctx, name)
	if err != nil {
		return 0, err
	}
	same := row.origin == c.origin() && row.read != 0
	outcome := "error"
	defer func() { s.metrics.listReads.WithLabelValues(name, outcome).Inc() }()
	var body []byte
	entries, etag, changed := 0, "", true
	take := func(r io.Reader) (err error) {
		body, entries, err = takeList(name, r)
		return err
	}
	if c.Source == sourceFile {
		var f *os.File
		if f, err = os.Open(c.File.Path); err == nil {
			err = take(f)
			f.Close()
		}
	} else {
		from := download.From{Address: c.URL.Address, CAFile: c.URL.CAFile}
		if same {
			from.ETag = row.etag
		}
		etag, changed, err = download.Read(ctx, from, take)
		if l := (*download.Later)(nil); errors.As(err, &l) {
			wait = l.Wait
		}
	}
	now := s.now().Unix()
	if err == nil && changed && same && int64(entries) < row.entries*(100-mostLost)/100 {
		outcome = "refused"
		err = fmt.Errorf("the newer list has %d entries, the last had %d, so it looks incomplete", entries, row.entries)
	}
	if err != nil {
		if _, err2 := s.db.Exec(ctx, `INSERT INTO lists (name, origin, etag, body, entries, read_at, checked_at, failed_at, failure) VALUES (?, '', '', ?, 0, 0, 0, ?, ?)
			ON CONFLICT (name) DO UPDATE SET failed_at = excluded.failed_at, failure = excluded.failure`, name, []byte{}, now, clip(err.Error(), maxMessage)); err2 != nil {
			slog.WarnContext(ctx, "can't note that a list can't be read", "err", err2)
		}
		return wait, err
	}
	if !changed {
		outcome = "unchanged"
		_, err = s.db.Exec(ctx, `UPDATE lists SET checked_at = ?, failed_at = 0, failure = '' WHERE name = ?`, now, name)
		return 0, err
	}
	// A file read again is most often the same.
	read, result := now, "new"
	if same {
		var old []byte
		if err := s.db.Row(ctx, `SELECT body FROM lists WHERE name = ?`, []any{name}, &old); err == nil && bytes.Equal(old, body) {
			read, result = row.read, "unchanged"
		} else if read <= row.read {
			read = row.read + 1 // it tells replicas that this is another
		}
	}
	_, err = s.db.Exec(ctx, `INSERT INTO lists (name, origin, etag, body, entries, read_at, checked_at, failed_at, failure) VALUES (?, ?, ?, ?, ?, ?, ?, 0, '')
		ON CONFLICT (name) DO UPDATE SET origin = excluded.origin, etag = excluded.etag, body = excluded.body, entries = excluded.entries,
		read_at = excluded.read_at, checked_at = excluded.checked_at, failed_at = 0, failure = ''`, name, c.origin(), etag, body, entries, read, now)
	if err == nil {
		outcome = result
	}
	return 0, err
}
