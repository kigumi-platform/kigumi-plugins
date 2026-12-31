package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/findings"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/shortlived"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/software"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

var migrations = store.Join(store.MustLoad(migrationFiles, "migrations"), shortlived.Migrations)

const (
	maxList = 4 << 20 // of one list or scan, compressed
	// maxImages is how many images of one name are kept. The one nobody
	// asked about for longest goes first.
	maxImages = 100
	// forgetAfter is how long an image nobody asks about is kept.
	forgetAfter = 90 * 24 * time.Hour
	// tellFor is how long after an entity's SBOM or scan stopped counting
	// its page can tell why.
	tellFor = 90 * 24 * time.Hour
)

var (
	errFull         = errors.New("no room for more")
	errPlaceFull    = errors.New("no room for more of it")
	errListTooLarge = errors.New("the list is too large")
	errManyScans    = errors.New("too many scans of it")
)

// kept is a software list somebody sent.
type kept struct {
	contents *software.Contents
	by       string
	at       time.Time
}

// keep puts k and scans, all of sub, in the place of what was sent before:
// all of it, or nothing. It answers what each scan took the place of.
func (s *server) keep(ctx context.Context, sub *subject, k *kept, scans []*keptScan) ([]replaced, error) {
	type row struct {
		zipped []byte
		scan   *keptScan // nil for the software list
	}
	var rows []row
	size, ids := int64(0), []any{}
	add := func(v any, scan *keptScan) error {
		b, err := zip(v)
		if err != nil {
			return err
		}
		if len(b) > maxList {
			return errListTooLarge
		}
		rows, size = append(rows, row{b, scan}), size+int64(len(b))
		return nil
	}
	if k != nil {
		if err := add(k.contents, nil); err != nil {
			return nil, err
		}
	}
	for _, x := range scans {
		if err := add(x.item, x); err != nil {
			return nil, err
		}
		ids = append(ids, x.id)
	}
	most, now := s.cfg.Load().MaxKeptBytes, s.now()
	before := make([]replaced, len(scans))
	err := s.db.Tx(ctx, func(tx *store.Tx) error {
		if sub.digest != "" {
			for _, table := range []string{"sboms", "scans"} {
				if _, err := tx.Exec(`DELETE FROM `+table+` WHERE place = ? AND subject <> ? AND subject IN (
					SELECT subject FROM `+table+` WHERE place = ? AND subject <> ? GROUP BY subject ORDER BY MAX(asked_at) DESC, MAX(sent_at) DESC, subject LIMIT 1000 OFFSET ?)`, sub.place, sub.name, sub.place, sub.name, maxImages-1); err != nil {
					return err
				}
			}
		}
		for i, x := range scans {
			var found, at int64
			switch err := tx.Row(`SELECT findings, sent_at FROM scans WHERE subject = ? AND id = ?`, []any{sub.name, x.id}, &found, &at); {
			case errors.Is(err, sql.ErrNoRows):
			case err != nil:
				return err
			default:
				before[i] = replaced{int(found), store.Time(at)}
			}
		}
		// What takes the place of something doesn't need room of its own.
		others := func(table string) (string, []any) {
			if table == "sboms" {
				if k == nil {
					return "1 = 1", nil
				}
				return "subject <> ?", []any{sub.name}
			}
			if len(ids) == 0 {
				return "1 = 1", nil
			}
			return "NOT (subject = ? AND id IN (?" + strings.Repeat(", ?", len(ids)-1) + "))", append([]any{sub.name}, ids...)
		}
		var all, here int64
		for _, table := range []string{"sboms", "scans"} {
			where, args := others(table)
			var a, h int64
			if err := tx.Row(`SELECT COALESCE(SUM(size), 0), COALESCE(SUM(CASE WHEN place = ? THEN size ELSE 0 END), 0) FROM `+table+` WHERE `+where, append([]any{sub.place}, args...), &a, &h); err != nil {
				return err
			}
			all, here = all+a, here+h
		}
		if here+size > most/4 {
			return errPlaceFull
		}
		if all+size > most {
			return errFull
		}
		if len(scans) > 0 {
			where, args := others("scans")
			var n int
			if err := tx.Row(`SELECT COUNT(*) FROM scans WHERE subject = ? AND observed_at > ? AND `+where, append([]any{sub.name, store.Nanos(s.scannedSince(now))}, args...), &n); err != nil {
				return err
			}
			if n+len(scans) > findings.MaxScans {
				return errManyScans
			}
		}
		for _, x := range rows {
			var err error
			if c := x.scan; c == nil {
				_, err = tx.Exec(`INSERT INTO sboms (subject, place, contents, size, sent_by, sent_at, asked_at) VALUES (?, ?, ?, ?, ?, ?, ?)
					ON CONFLICT (subject) DO UPDATE SET contents = excluded.contents, size = excluded.size, sent_by = excluded.sent_by, sent_at = excluded.sent_at, asked_at = excluded.asked_at`,
					sub.name, sub.place, x.zipped, len(x.zipped), k.by, store.Nanos(k.at), store.Nanos(k.at))
			} else {
				_, err = tx.Exec(`INSERT INTO scans (subject, id, place, tool, category, path, contents, size, findings, sent_by, sent_at, observed_at, asked_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
					ON CONFLICT (subject, id) DO UPDATE SET contents = excluded.contents, size = excluded.size, findings = excluded.findings, sent_by = excluded.sent_by, sent_at = excluded.sent_at, observed_at = excluded.observed_at, asked_at = excluded.asked_at`,
					sub.name, c.id, sub.place, c.tool, c.category, c.path, x.zipped, len(x.zipped), len(c.item.Findings), c.by, store.Nanos(c.at), store.Nanos(c.observed), store.Nanos(c.at))
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
	return before, err
}

// images answers software-source.v1 for images: one nobody sent an SBOM of
// is left out.
func (s *server) images(ctx context.Context, images []string) (*software.Answer, error) {
	have, err := s.sent(ctx, images)
	if err != nil {
		return nil, err
	}
	out := &software.Answer{}
	for _, i := range images {
		if k := have[i]; k != nil {
			c := *k.contents
			c.Image = i
			out.Items = append(out.Items, c)
		}
	}
	return out, nil
}

// entities answers it for entities, whose SBOMs count for renewDays.
func (s *server) entities(ctx context.Context, refs []string) (*software.Answer, error) {
	have, err := s.sent(ctx, refs)
	if err != nil {
		return nil, err
	}
	days := s.cfg.Load().RenewDays
	out := &software.Answer{}
	for _, ref := range refs {
		k := have[ref]
		switch {
		case k == nil:
		case !s.now().Before(k.at.AddDate(0, 0, days)):
			out.Failures = append(out.Failures, software.Failure{Entity: ref, Reason: software.NoSoftware, Message: "Its SBOM was last sent more than " + strconv.Itoa(days) + " days ago. Send a new one."})
		default:
			c := *k.contents
			c.Entity = ref
			out.Items = append(out.Items, c)
		}
	}
	return out, nil
}

// sent reads what was sent for subjects, and notes the day they were asked
// about.
func (s *server) sent(ctx context.Context, subjects []string) (map[string]*kept, error) {
	if s.cfg.Load() == nil {
		return nil, errors.New("not configured yet")
	}
	args := make([]any, len(subjects))
	for i, x := range subjects {
		args[i] = x
	}
	out := map[string]*kept{}
	var old []string
	now := s.now()
	err := s.db.Each(ctx, `SELECT subject, contents, sent_by, sent_at, asked_at FROM sboms WHERE subject IN (?`+strings.Repeat(", ?", len(subjects)-1)+`)`, args, func(scan func(...any) error) error {
		var name string
		var zipped []byte
		var at, asked int64
		k := &kept{}
		if err := scan(&name, &zipped, &k.by, &at, &asked); err != nil {
			return err
		}
		c := &software.Contents{}
		if err := unzip(zipped, c); err != nil {
			slog.ErrorContext(ctx, "leaving out a software list that was not kept well", "of", name, "err", err)
			return nil
		}
		c.SentBy = k.by
		k.contents, k.at = c, store.Time(at)
		out[name] = k
		if now.Sub(store.Time(asked)) >= 24*time.Hour {
			old = append(old, name)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, name := range old {
		if _, err := s.db.Exec(ctx, `UPDATE sboms SET asked_at = ? WHERE subject = ?`, store.Nanos(now), name); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// forget drops what no longer counts, each hour, and measures the rest.
func (s *server) forget(ctx context.Context) {
	tick := time.NewTicker(forgetEvery)
	defer tick.Stop()
	for {
		if err := s.tidy(ctx); err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "can't drop old software lists", "err", err)
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
			return
		}
	}
}

func (s *server) tidy(ctx context.Context) error {
	c := s.cfg.Load()
	if c == nil {
		c = &config{RenewDays: maxRenewDays, ScanDays: maxRenewDays} // forgets nothing that may still count
	}
	now := s.now()
	for table, of := range map[string]struct {
		from string
		days int
	}{"sboms": {"sent_at", c.RenewDays}, "scans": {"observed_at", c.ScanDays}} {
		if _, err := s.db.Exec(ctx, `DELETE FROM `+table+` WHERE subject LIKE '%@sha256:%' AND asked_at < ?`, store.Nanos(now.Add(-forgetAfter))); err != nil {
			return err
		}
		if _, err := s.db.Exec(ctx, `DELETE FROM `+table+` WHERE subject NOT LIKE '%@sha256:%' AND `+of.from+` < ?`, store.Nanos(now.AddDate(0, 0, -of.days).Add(-tellFor))); err != nil {
			return err
		}
	}
	var total int64
	for table, typ := range map[string]string{"sboms": typeSBOM, "scans": typeScan} {
		var images, entities, size int64
		if err := s.db.Row(ctx, `SELECT COALESCE(SUM(CASE WHEN subject LIKE '%@sha256:%' THEN 1 ELSE 0 END), 0), COALESCE(SUM(CASE WHEN subject LIKE '%@sha256:%' THEN 0 ELSE 1 END), 0), COALESCE(SUM(size), 0) FROM `+table, nil, &images, &entities, &size); err != nil {
			return err
		}
		s.m.kept.WithLabelValues(typ, "image").Set(float64(images))
		s.m.kept.WithLabelValues(typ, "entity").Set(float64(entities))
		total += size
	}
	s.m.bytes.Set(float64(total))
	return nil
}

func zip(v any) ([]byte, error) {
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	if err := json.NewEncoder(z).Encode(v); err != nil {
		return nil, err
	}
	if err := z.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

func unzip(b []byte, v any) error {
	z, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return err
	}
	raw, err := io.ReadAll(z)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, v)
}
