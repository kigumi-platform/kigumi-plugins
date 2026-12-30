package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/shortlived"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/software"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

var migrations = store.Join(store.MustLoad(migrationFiles, "migrations"), shortlived.Migrations)

const (
	maxList = 4 << 20 // of one list, compressed
	// maxImages is how many images of one name are kept. The one nobody
	// asked about for longest goes first.
	maxImages = 100
	// forgetAfter is how long an image nobody asks about is kept.
	forgetAfter = 90 * 24 * time.Hour
	// tellFor is how long after an entity's SBOM stopped counting its page
	// can tell why.
	tellFor = 90 * 24 * time.Hour
)

var (
	errFull         = errors.New("no room for more")
	errPlaceFull    = errors.New("no room for more of it")
	errListTooLarge = errors.New("the list is too large")
)

// kept is a software list somebody sent.
type kept struct {
	contents *software.Contents
	by       string
	at       time.Time
}

// keep puts k in the place of what was sent for sub before.
func (s *server) keep(ctx context.Context, sub *subject, k *kept) error {
	zipped, err := zip(k.contents)
	if err != nil {
		return err
	}
	if len(zipped) > maxList {
		return errListTooLarge
	}
	most := s.cfg.Load().MaxKeptBytes
	return s.db.Tx(ctx, func(tx *store.Tx) error {
		if sub.digest != "" {
			if _, err := tx.Exec(`DELETE FROM sboms WHERE subject IN (
				SELECT subject FROM sboms WHERE place = ? AND subject <> ? ORDER BY asked_at DESC, sent_at DESC, subject LIMIT 1000 OFFSET ?)`, sub.place, sub.name, maxImages-1); err != nil {
				return err
			}
		}
		var all, here int64
		if err := tx.Row(`SELECT COALESCE(SUM(size), 0), COALESCE(SUM(CASE WHEN place = ? THEN size ELSE 0 END), 0) FROM sboms WHERE subject <> ?`, []any{sub.place, sub.name}, &all, &here); err != nil {
			return err
		}
		size := int64(len(zipped))
		if here+size > most/4 {
			return errPlaceFull
		}
		if all+size > most {
			return errFull
		}
		_, err := tx.Exec(`INSERT INTO sboms (subject, place, contents, size, sent_by, sent_at, asked_at) VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (subject) DO UPDATE SET contents = excluded.contents, size = excluded.size, sent_by = excluded.sent_by, sent_at = excluded.sent_at, asked_at = excluded.asked_at`,
			sub.name, sub.place, zipped, size, k.by, store.Nanos(k.at), store.Nanos(k.at))
		return err
	})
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
		c, err := unzip(zipped)
		if err != nil {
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
		c = &config{RenewDays: maxRenewDays} // forgets nothing that may still count
	}
	now := s.now()
	if _, err := s.db.Exec(ctx, `DELETE FROM sboms WHERE subject LIKE '%@sha256:%' AND asked_at < ?`, store.Nanos(now.Add(-forgetAfter))); err != nil {
		return err
	}
	if _, err := s.db.Exec(ctx, `DELETE FROM sboms WHERE subject NOT LIKE '%@sha256:%' AND sent_at < ?`, store.Nanos(now.AddDate(0, 0, -c.RenewDays).Add(-tellFor))); err != nil {
		return err
	}
	var images, entities, size int64
	if err := s.db.Row(ctx, `SELECT COALESCE(SUM(CASE WHEN subject LIKE '%@sha256:%' THEN 1 ELSE 0 END), 0), COALESCE(SUM(CASE WHEN subject LIKE '%@sha256:%' THEN 0 ELSE 1 END), 0), COALESCE(SUM(size), 0) FROM sboms`, nil, &images, &entities, &size); err != nil {
		return err
	}
	s.m.kept.WithLabelValues("image").Set(float64(images))
	s.m.kept.WithLabelValues("entity").Set(float64(entities))
	s.m.bytes.Set(float64(size))
	return nil
}

func zip(c *software.Contents) ([]byte, error) {
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	if err := json.NewEncoder(z).Encode(c); err != nil {
		return nil, err
	}
	if err := z.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

func unzip(b []byte) (*software.Contents, error) {
	z, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	raw, err := io.ReadAll(z)
	if err != nil {
		return nil, err
	}
	var c software.Contents
	return &c, json.Unmarshal(raw, &c)
}
