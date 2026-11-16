package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/emersion/go-ical"
	"github.com/emersion/go-webdav"
	"github.com/emersion/go-webdav/caldav"
)

const (
	maxFeedBytes  = 16 << 20
	maxSecretSize = 64 << 10
	productID     = "-//kigumi//catalog-source-ical//EN"
)

// feedState is what the plugin knows of one feed: its last good copy, kept
// in the data directory so a restart serves it before fetching again, and
// how the last fetch went.
type feedState struct {
	path string // the copy's file

	mu        sync.Mutex
	saved     savedFeed
	cal       *ical.Calendar // saved.ICS parsed; nil without a copy
	tried     bool           // fetched, or tried to, since start, or a copy was read
	err       string         // why the last fetch failed; "" when it worked
	failures  int
	nextFetch time.Time
}

// savedFeed is a feed's copy on disk. Source is a hash of where it came
// from, so a copy of another address is not served after a config change.
type savedFeed struct {
	Source       string    `json:"source"`
	ETag         string    `json:"etag,omitempty"`
	LastModified string    `json:"lastModified,omitempty"`
	ChangedAt    time.Time `json:"changedAt"`
	ICS          string    `json:"ics"`
}

// feedSnapshot is a feed's state for building its document.
type feedSnapshot struct {
	cal       *ical.Calendar
	changedAt time.Time
	tried     bool
	err       string
}

// source answers a hash of where a feed's events come from: its URL, or
// the file naming one, or its CalDAV collection and user.
func source(f *feedConfig) string {
	id := "url\x00" + f.URL
	switch {
	case f.URLFile != "":
		id = "urlFile\x00" + f.URLFile
	case f.CalDAV != nil:
		id = "caldav\x00" + f.CalDAV.URL + "\x00" + f.CalDAV.Username + "\x00" + f.CalDAV.TokenFile
	}
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:])
}

// loadFeedState reads a feed's copy from dataDir, when there is one of the
// same source: the feed then counts as read until a fetch says otherwise.
func loadFeedState(dataDir string, f *feedConfig) *feedState {
	name := f.Name
	if f.Namespace != "" {
		name = f.Namespace + "." + f.Name
	}
	st := &feedState{path: filepath.Join(dataDir, "feeds", name+".json")}
	b, err := os.ReadFile(st.path)
	if err != nil {
		return st
	}
	var saved savedFeed
	if err := json.Unmarshal(b, &saved); err != nil || saved.Source != source(f) {
		return st
	}
	cal, err := ical.NewDecoder(strings.NewReader(saved.ICS)).Decode()
	if err != nil {
		return st
	}
	st.saved, st.cal, st.tried = saved, cal, true
	return st
}

func (st *feedState) snapshot() feedSnapshot {
	st.mu.Lock()
	defer st.mu.Unlock()
	return feedSnapshot{st.cal, st.saved.ChangedAt, st.tried, st.err}
}

func (st *feedState) due(now time.Time) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	return !now.Before(st.nextFetch)
}

// sync fetches the feed's events in [from, to) and keeps them, or notes why
// it could not and keeps the last copy. It asks again after interval, or
// after a failure sooner: a minute, doubling up to interval.
func (st *feedState) sync(ctx context.Context, hc *http.Client, f *feedConfig, from, to, now time.Time, interval time.Duration) {
	st.mu.Lock()
	prev := st.saved // of this source: loadFeedState drops another's
	st.mu.Unlock()

	next, cal, err := fetch(ctx, hc, f, prev, from, to)

	st.mu.Lock()
	defer st.mu.Unlock()
	st.tried = true
	if err != nil {
		st.err = "cannot fetch the calendar: " + shorten(err)
		retry := firstRetry << min(st.failures, 16)
		st.failures++
		st.nextFetch = now.Add(min(retry, interval))
		slog.Warn("cannot fetch a calendar feed; keeping the last copy", "feed", f.location(), "err", err)
		return
	}
	st.err, st.failures, st.nextFetch = "", 0, now.Add(interval)
	if cal == nil {
		return // not modified
	}
	next.Source = source(f)
	next.ChangedAt = prev.ChangedAt
	if next.ICS != prev.ICS || next.ChangedAt.IsZero() {
		next.ChangedAt = now
	}
	st.saved, st.cal = next, cal
	if err := writeFileAtomic(st.path, next); err != nil {
		slog.Warn("cannot keep a copy of a calendar feed; a restart fetches it again", "feed", f.location(), "err", err)
	}
}

// fetch reads a feed: its events and the copy to keep, or a nil calendar
// when it has not changed since prev. Errors never hold its URL.
func fetch(ctx context.Context, hc *http.Client, f *feedConfig, prev savedFeed, from, to time.Time) (savedFeed, *ical.Calendar, error) {
	if f.CalDAV != nil {
		return fetchCalDAV(ctx, hc, f, from, to)
	}
	raw := f.URL
	if f.URLFile != "" {
		b, err := readSecret(f.URLFile, "urlFile")
		if err != nil {
			return savedFeed{}, nil, err
		}
		raw = b
	}
	u, err := feedURL(raw)
	if err != nil {
		return savedFeed{}, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return savedFeed{}, nil, errors.New("not a URL")
	}
	req.Header.Set("Accept", "text/calendar")
	if prev.ETag != "" {
		req.Header.Set("If-None-Match", prev.ETag)
	}
	if prev.LastModified != "" {
		req.Header.Set("If-Modified-Since", prev.LastModified)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return savedFeed{}, nil, hideURL(err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotModified && prev.ICS != "":
		return savedFeed{}, nil, nil
	case resp.StatusCode != http.StatusOK:
		return savedFeed{}, nil, fmt.Errorf("the server answered %s", resp.Status)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxFeedBytes+1))
	if err != nil {
		return savedFeed{}, nil, hideURL(err)
	}
	if len(b) > maxFeedBytes {
		return savedFeed{}, nil, fmt.Errorf("the calendar is larger than %d MiB", maxFeedBytes>>20)
	}
	cal, err := ical.NewDecoder(bytes.NewReader(b)).Decode()
	if err != nil {
		return savedFeed{}, nil, fmt.Errorf("not an iCalendar file: %v", err)
	}
	return savedFeed{ETag: resp.Header.Get("ETag"), LastModified: resp.Header.Get("Last-Modified"), ICS: string(b)}, cal, nil
}

// fetchCalDAV asks a CalDAV collection for its events overlapping [from,
// to), as a calendar-query REPORT (RFC 4791), and joins them into one
// calendar, the copy to keep.
func fetchCalDAV(ctx context.Context, hc *http.Client, f *feedConfig, from, to time.Time) (savedFeed, *ical.Calendar, error) {
	d := f.CalDAV
	u, err := feedURL(d.URL)
	if err != nil {
		return savedFeed{}, nil, err
	}
	var c webdav.HTTPClient = hc
	switch {
	case d.TokenFile != "":
		tok, err := readSecret(d.TokenFile, "caldav.tokenFile")
		if err != nil {
			return savedFeed{}, nil, err
		}
		c = bearerClient{hc, tok}
	case d.Username != "":
		pw, err := readSecret(d.PasswordFile, "caldav.passwordFile")
		if err != nil {
			return savedFeed{}, nil, err
		}
		c = webdav.HTTPClientWithBasicAuth(hc, d.Username, pw)
	}
	client, err := caldav.NewClient(c, u.String())
	if err != nil {
		return savedFeed{}, nil, errors.New("not a URL")
	}
	objs, err := client.QueryCalendar(ctx, u.Path, &caldav.CalendarQuery{
		CompRequest: caldav.CalendarCompRequest{Name: ical.CompCalendar, AllProps: true, AllComps: true},
		CompFilter: caldav.CompFilter{Name: ical.CompCalendar, Comps: []caldav.CompFilter{
			{Name: ical.CompEvent, Start: from.UTC(), End: to.UTC()},
		}},
	})
	if err != nil {
		return savedFeed{}, nil, scrub(hideURL(err), u.String(), u.Path)
	}
	cal := ical.NewCalendar()
	cal.Props.SetText(ical.PropProductID, productID)
	cal.Props.SetText(ical.PropVersion, "2.0")
	for _, o := range objs {
		if o.Data == nil {
			continue
		}
		for _, child := range o.Data.Children {
			if child.Name == ical.CompEvent || child.Name == ical.CompTimezone {
				cal.Children = append(cal.Children, child)
			}
		}
		for _, p := range []string{"X-WR-CALNAME", "X-WR-CALDESC"} {
			if v := o.Data.Props.Get(p); v != nil && cal.Props.Get(p) == nil {
				cal.Props.Set(v)
			}
		}
	}
	var buf strings.Builder
	writeComponent(&buf, cal.Component)
	return savedFeed{ICS: buf.String()}, cal, nil
}

// writeComponent writes c as iCalendar text, as it was read: values are
// kept escaped as written. Unlike go-ical's encoder it does not refuse
// what servers send that RFC 5545 requires otherwise, such as an event
// without DTSTAMP; lines are not folded, which readers accept.
func writeComponent(b *strings.Builder, c *ical.Component) {
	b.WriteString("BEGIN:" + c.Name + "\r\n")
	for _, name := range slices.Sorted(maps.Keys(c.Props)) {
		for _, p := range c.Props[name] {
			b.WriteString(p.Name)
			for _, k := range slices.Sorted(maps.Keys(p.Params)) {
				vs := make([]string, len(p.Params[k]))
				for i, v := range p.Params[k] {
					if strings.ContainsAny(v, ":;,") {
						v = `"` + strings.ReplaceAll(v, `"`, "") + `"`
					}
					vs[i] = v
				}
				b.WriteString(";" + k + "=" + strings.Join(vs, ","))
			}
			b.WriteString(":" + p.Value + "\r\n")
		}
	}
	for _, child := range c.Children {
		writeComponent(b, child)
	}
	b.WriteString("END:" + c.Name + "\r\n")
}

// bearerClient sends a bearer token with each request.
type bearerClient struct {
	hc    *http.Client
	token string
}

func (b bearerClient) Do(req *http.Request) (*http.Response, error) {
	req.Header.Set("Authorization", "Bearer "+b.token)
	return b.hc.Do(req)
}

// readSecret reads a file holding one secret, such as a password, without
// its trailing line break. Errors name the setting, never the contents.
func readSecret(path, key string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("cannot read %s", key)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxSecretSize+1))
	if err != nil || len(b) > maxSecretSize {
		return "", fmt.Errorf("cannot read %s", key)
	}
	v := strings.TrimRight(string(b), "\r\n")
	if v == "" || strings.ContainsAny(v, "\r\n") {
		return "", fmt.Errorf("%s must hold one line", key)
	}
	return v, nil
}

// hideURL keeps the reason of a failed request and drops the URL Go puts in
// front of it, which may hold a secret.
func hideURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		if errors.Is(ue.Err, context.DeadlineExceeded) || ue.Timeout() {
			return errors.New("the server did not answer in time")
		}
		return ue.Err
	}
	return err
}

// maxErrorText is how much of an error a problem shows: a server's answer
// to a failed request may be a whole page.
const maxErrorText = 300

// scrub drops each of secrets from err's text.
func scrub(err error, secrets ...string) error {
	msg := err.Error()
	for _, s := range secrets {
		if s != "" && s != "/" {
			msg = strings.ReplaceAll(msg, s, "…")
		}
	}
	return errors.New(msg)
}

// shorten cuts an error's text to maxErrorText runes.
func shorten(err error) string {
	msg := err.Error()
	if r := []rune(msg); len(r) > maxErrorText {
		msg = string(r[:maxErrorText]) + "…"
	}
	return msg
}

// writeFileAtomic writes v as JSON to path, readable only by this user,
// through a temporary file, so a crash leaves the old copy or the new one.
func writeFileAtomic(path string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".feed-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
