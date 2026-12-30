package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"crypto/x509"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

// Keeping the public dates current. One replica reads them from their
// source into the database, and each takes them from there. The last good
// ones stay while the source is away or has something that can't be right.

//go:embed migrations/*.sql
var migrationFiles embed.FS

var migrations = store.MustLoad(migrationFiles, "migrations")

const (
	publicDates = "https://endoflife.date/api/v1/products/full"
	// readEvery is how often an address is asked, and a file looked at.
	readEvery     = 24 * time.Hour
	readFileEvery = 5 * time.Minute
	readSpread    = time.Hour // so that not everyone asks at once
	// retryFirst and retryMost are the waits after a failure.
	retryFirst = 5 * time.Minute
	retryMost  = 6 * time.Hour
	readFor    = 2 * time.Minute
	// mostLost is how much of the software newer dates may lack, in percent.
	mostLost = 10
	// staleAfter is how long dates are used without a word.
	staleAfter = 7 * 24 * time.Hour

	condDates = "DatesCurrent"
)

// stepEvery is how often each replica looks at what is due. Tests change it.
var stepEvery = 30 * time.Second

type datesConfig struct {
	Source string `json:"source"` // url, file or off
	URL    struct {
		Address string `json:"address"`
		CAFile  string `json:"caFile"`
	} `json:"url"`
	File struct {
		Path string `json:"path"`
	} `json:"file"`
}

const (
	sourceURL  = "url"
	sourceFile = "file"
	sourceOff  = "off"
)

func (c *datesConfig) check() error {
	switch c.Source {
	case "":
		c.Source = sourceURL
	case sourceURL, sourceFile, sourceOff:
	default:
		return fmt.Errorf("dates.source: %q is not one of url, file, off", c.Source)
	}
	if c.Source != sourceURL && (c.URL.Address != "" || c.URL.CAFile != "") {
		return fmt.Errorf("dates.url is only for source url, not %s", c.Source)
	}
	if c.Source != sourceFile && c.File.Path != "" {
		return fmt.Errorf("dates.file is only for source file, not %s", c.Source)
	}
	switch c.Source {
	case sourceURL:
		if c.URL.Address == "" {
			c.URL.Address = publicDates
		}
		u, err := url.Parse(c.URL.Address)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
			return errors.New("dates.url.address: an https address without a password in it")
		}
	case sourceFile:
		if c.File.Path == "" {
			return errors.New("dates.file.path: name the file")
		}
	}
	return nil
}

func (c *datesConfig) origin() string {
	switch c.Source {
	case sourceFile:
		return "file:" + c.File.Path
	case sourceOff:
		return ""
	}
	return c.URL.Address
}

// datesRow is what is noted of the dates in the database.
type datesRow struct {
	origin, etag, failure string
	products              int64
	read, checked, failed int64
}

func (s *server) datesRow(ctx context.Context) (*datesRow, error) {
	r := &datesRow{}
	err := s.db.Row(ctx, `SELECT origin, etag, products, read_at, checked_at, failed_at, failure FROM dates WHERE id = 1`, nil,
		&r.origin, &r.etag, &r.products, &r.read, &r.checked, &r.failed, &r.failure)
	if errors.Is(err, store.ErrNoRows) {
		return r, nil
	}
	return r, err
}

// takeDates uses the dates in the database when they are others than those
// in use, and says in the health how old they are.
func (s *server) takeDates(ctx context.Context) {
	c := s.config()
	if c.Dates.Source == sourceOff {
		if s.usedDates.Swap(-1) != -1 {
			s.setDates(noDates())
		}
		s.health.Remove(condDates)
		return
	}
	row, err := s.datesRow(ctx)
	if err != nil {
		slog.WarnContext(ctx, "can't look for newer dates", "err", err)
		return
	}
	if row.read != 0 && row.read != s.usedDates.Load() {
		var body []byte
		var d *dates
		if err = s.db.Row(ctx, `SELECT body, read_at FROM dates WHERE id = 1`, nil, &body, &row.read); err == nil {
			d, err = unpackDates(body)
		}
		if err != nil {
			slog.WarnContext(ctx, "can't use the dates in the database", "err", err)
			return
		}
		s.setDates(d)
		s.usedDates.Store(row.read)
		slog.InfoContext(ctx, "using the public dates", "software", len(d.Products), "generated", d.Generated)
	}
	now := s.now()
	s.metrics.dates(row)
	switch checked := time.Unix(row.checked, 0); {
	case row.read == 0 && row.failed != 0:
		s.health.Set(condDates, false, "NoDates", "The public dates can't be read: "+row.failure)
	case row.read == 0:
		s.health.SetStatus(condDates, health.Unknown, "Reading", "Reading the public dates")
	case now.Sub(checked) > staleAfter:
		msg := "The public dates are from " + checked.UTC().Format(day)
		if row.failure != "" {
			msg += ": " + row.failure
		}
		s.health.Set(condDates, false, "Old", msg)
	default:
		s.health.Set(condDates, true, "Current", "")
	}
}

func (s *server) setDates(d *dates) {
	s.dates.Store(d)
	s.support.Invalidate()
}

// refreshDates is the work of the replica that reads the source.
func (s *server) refreshDates(ctx context.Context) {
	var next time.Time
	var tries int
	origin := ""
	t := time.NewTicker(stepEvery)
	defer t.Stop()
	for ctx.Err() == nil {
		c := s.config()
		if s.configured.Load() && c.Dates.Source != sourceOff {
			now := s.now()
			if o := c.Dates.origin(); o != origin {
				// After a restart, or for another source: what the database has
				// tells when it is due.
				if row, err := s.datesRow(ctx); err == nil {
					origin, tries, next = o, 0, time.Time{}
					if row.origin == o && row.failed == 0 {
						next = time.Unix(row.checked, 0).Add(c.Dates.every())
					}
				}
			}
			if origin != "" && !now.Before(next) {
				wait, err := s.readSource(ctx, &c.Dates)
				if err == nil {
					tries, next = 0, now.Add(c.Dates.every())
				} else if ctx.Err() == nil {
					tries++
					next = now.Add(max(wait, min(retryFirst<<min(tries-1, 10), retryMost)))
					if c.Dates.Source == sourceFile {
						next = now.Add(readFileEvery)
					}
					slog.WarnContext(ctx, "can't read newer dates", "from", origin, "again", next.Sub(now).Round(time.Second), "err", err)
				}
				s.takeDates(ctx)
			}
		}
		select {
		case <-ctx.Done():
		case <-s.wake:
		case <-t.C:
		}
	}
}

func (c *datesConfig) every() time.Duration {
	if c.Source == sourceFile {
		return readFileEvery
	}
	return readEvery + rand.N(readSpread)
}

// readSource reads newer dates into the database. wait is how long the
// source asked to be left alone.
func (s *server) readSource(ctx context.Context, c *datesConfig) (wait time.Duration, err error) {
	ctx, cancel := context.WithTimeout(ctx, readFor)
	defer cancel()
	row, err := s.datesRow(ctx)
	if err != nil {
		return 0, err
	}
	same := row.origin == c.origin() && row.read != 0
	result := "error"
	defer func() { s.metrics.dateReads.WithLabelValues(result).Inc() }()
	var d *dates
	etag := ""
	if c.Source == sourceFile {
		d, err = readDatesFile(c.File.Path)
	} else {
		known := ""
		if same {
			known = row.etag
		}
		d, etag, wait, err = s.download(ctx, c, known)
	}
	now := s.now().Unix()
	if err == nil && d != nil && same && int64(len(d.Products)) < row.products*(100-mostLost)/100 {
		result = "refused"
		err = fmt.Errorf("the newer dates have %d kinds of software, the last had %d, so they look incomplete", len(d.Products), row.products)
	}
	if err != nil {
		if err2 := s.noteFailure(ctx, now, clip(err.Error(), 300)); err2 != nil {
			slog.WarnContext(ctx, "can't note that the dates can't be read", "err", err2)
		}
		return wait, err
	}
	if d == nil {
		result = "unchanged"
		_, err = s.db.Exec(ctx, `UPDATE dates SET checked_at = ?, failed_at = 0, failure = '' WHERE id = 1`, now)
		return 0, err
	}
	body, err := packDates(d)
	if err != nil {
		return 0, err
	}
	// A file read again is most often the same.
	read := now
	if same {
		var old []byte
		if err := s.db.Row(ctx, `SELECT body FROM dates WHERE id = 1`, nil, &old); err == nil && bytes.Equal(old, body) {
			read, result = row.read, "unchanged"
		} else if read <= row.read {
			read = row.read + 1 // it tells replicas that these are others
		}
	}
	if result != "unchanged" {
		result = "new"
	}
	_, err = s.db.Exec(ctx, `INSERT INTO dates (id, origin, etag, body, products, read_at, checked_at, failed_at, failure) VALUES (1, ?, ?, ?, ?, ?, ?, 0, '')
		ON CONFLICT (id) DO UPDATE SET origin = excluded.origin, etag = excluded.etag, body = excluded.body, products = excluded.products,
		read_at = excluded.read_at, checked_at = excluded.checked_at, failed_at = 0, failure = ''`, c.origin(), etag, body, len(d.Products), read, now)
	return 0, err
}

func (s *server) noteFailure(ctx context.Context, now int64, msg string) error {
	_, err := s.db.Exec(ctx, `INSERT INTO dates (id, origin, etag, body, products, read_at, checked_at, failed_at, failure) VALUES (1, '', '', ?, 0, 0, 0, ?, ?)
		ON CONFLICT (id) DO UPDATE SET failed_at = excluded.failed_at, failure = excluded.failure`, []byte{}, now, msg)
	return err
}

func readDatesFile(path string) (*dates, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return readDates(f)
}

// download reads the dates from their address; nil when they are still
// those of etag. The request tells nothing about who asks.
func (s *server) download(ctx context.Context, c *datesConfig, known string) (d *dates, etag string, wait time.Duration, err error) {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	defer tr.CloseIdleConnections()
	if c.URL.CAFile != "" {
		pem, err := os.ReadFile(c.URL.CAFile)
		if err != nil {
			return nil, "", 0, fmt.Errorf("dates.url.caFile: %w", err)
		}
		pool, err := x509.SystemCertPool()
		if err != nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, "", 0, errors.New("dates.url.caFile has no certificate")
		}
		tr.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	}
	hc := &http.Client{Transport: logs.Transport(tr), CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 || req.URL.Scheme != "https" {
			return errors.New("redirected too often, or to a page without TLS")
		}
		return nil
	}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.URL.Address, nil)
	if err != nil {
		return nil, "", 0, err
	}
	req.Header.Set("User-Agent", "kigumi")
	req.Header.Set("Accept", "application/json")
	if known != "" {
		req.Header.Set("If-None-Match", known)
	}
	res, err := hc.Do(req)
	if err != nil {
		return nil, "", 0, err
	}
	defer res.Body.Close()
	switch {
	case res.StatusCode == http.StatusNotModified && known != "":
		return nil, known, 0, nil
	case res.StatusCode != http.StatusOK:
		if n, err := strconv.Atoi(res.Header.Get("Retry-After")); err == nil && n > 0 {
			wait = min(time.Duration(min(n, 86400))*time.Second, readEvery)
		}
		return nil, "", wait, fmt.Errorf("%s answered %s", c.URL.Address, res.Status)
	}
	if etag = res.Header.Get("ETag"); len(etag) > 200 {
		etag = ""
	}
	d, err = readDates(res.Body)
	return d, etag, 0, err
}

func packDates(d *dates) ([]byte, error) {
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	if err := json.NewEncoder(z).Encode(d); err != nil {
		return nil, err
	}
	if err := z.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

func unpackDates(b []byte) (*dates, error) {
	z, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	d := &dates{}
	if err := json.NewDecoder(io.LimitReader(z, 4*maxDates)).Decode(d); err != nil {
		return nil, err
	}
	return d.index(), nil
}
