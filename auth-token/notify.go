package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// The topics this plugin sends notifications on (notify.v1), declared in
// its manifest.
const (
	topicCreated  = "token-created"
	topicExpiring = "token-expiring"
	topicRevoked  = "token-revoked"
	topicLeaked   = "token-leaked"
	topicCLI      = "cli-sign-in"

	notifyPath = "/_kigumi/cap/notify.v1/notifications"
	// expiryCheckEvery is how often tokens are checked for one that stops
	// soon.
	expiryCheckEvery = 15 * time.Minute
	firstExpiryCheck = time.Minute
	notifyTimeout    = 10 * time.Second
	// notifyRetryFor is how long, waited in all, a notification notify.v1
	// answers 503 or 429 for is tried again: longer than it holds sends
	// while the catalog has not read every source after it starts.
	notifyRetryFor = 3 * time.Minute
	// notifyRetryAfter is the wait without a Retry-After; maxRetryAfter the
	// longest one believed.
	notifyRetryAfter = 5 * time.Second
	maxRetryAfter    = time.Minute
)

// topics are the manifest's notifications.
var topics = []map[string]any{
	{"id": topicCreated, "title": "API token made for your service account",
		"description": "Someone made an API token for a service account your team owns"},
	{"id": topicExpiring, "title": "API token stops soon",
		"description": "An API token of yours, or of your team's service accounts, expires soon or stops for going unused"},
	{"id": topicRevoked, "title": "API token revoked by someone else",
		"description": "An administrator or a teammate revoked an API token of yours, or of your team's service accounts"},
	{"id": topicLeaked, "title": "API token reported leaked", "required": true,
		"description": "An API token of yours, or of your team's service accounts, was reported leaked and revoked"},
	{"id": topicCLI, "title": "Command-line tool signed in",
		"description": "A command-line tool, such as kigumi auth login, was signed in as you and got an API token"},
}

// errNoNotify is notify.v1 not being installed: nothing to send to, and
// nothing to try again.
var errNoNotify = errors.New("no notify.v1 provider")

// notice is a notification about the tokens of one owner.
type notice struct {
	owner     string // the tokens' owner: a user, or a service account its team stands for
	also      []string
	topic     string
	title     string
	body      string
	severity  string
	dedupeKey string
	// timestamps are what title and body write by name, such as
	// {expires}: each reader reads them in their own zone.
	timestamps map[string]time.Time
}

// label names a token for people: its name, else its first characters.
func label(r record) string {
	if r.Name != "" {
		return strconv.Quote(r.Name)
	}
	return r.Hint + "…"
}

// whose says whose a token is, for a service account's: the account's name.
func whose(r record) string {
	if !isAccount(r.Owner.Sub) {
		return ""
	}
	name := r.Owner.Name
	if name == "" {
		name = strings.TrimPrefix(r.Owner.Sub, accountPrefix)
	}
	return " of service account " + name
}

// send delivers n in the background: requests do not wait on the
// notifications plugin. One it answers 503 or 429 for is tried again after
// Retry-After, for notifyRetryFor in all; another failure is only logged.
func (s *server) send(n notice) {
	s.sending.Add(1)
	go func() {
		defer s.sending.Done()
		for waited := time.Duration(0); ; {
			ctx, cancel := context.WithTimeout(context.Background(), notifyTimeout)
			err := s.deliver(ctx, n)
			cancel()
			var later *retryLater
			if errors.As(err, &later) && waited+later.after <= notifyRetryFor {
				waited += later.after
				s.sleep(later.after)
				continue
			}
			if err != nil && !errors.Is(err, errNoNotify) {
				slog.Warn("cannot send a notification", "topic", n.topic, "owner", n.owner, "err", err)
			}
			return
		}
	}()
}

// retryLater is an answer to try again after: 503 or 429.
type retryLater struct {
	err   error
	after time.Duration
}

func (e *retryLater) Error() string { return e.err.Error() }
func (e *retryLater) Unwrap() error { return e.err }

// retryAfter reads a Retry-After of seconds, notifyRetryAfter without one,
// and at most maxRetryAfter.
func retryAfter(h http.Header) time.Duration {
	n, err := strconv.Atoi(h.Get("Retry-After"))
	if err != nil || n < 1 {
		return notifyRetryAfter
	}
	return min(time.Duration(n)*time.Second, maxRetryAfter)
}

// deliver sends n through notify.v1. A user's tokens go to the user; a
// service account's go to the team that owns it, as core reads it now.
func (s *server) deliver(ctx context.Context, n notice) error {
	to := append([]string{}, n.also...)
	link := "/"
	switch {
	case n.owner == "":
	case !isAccount(n.owner):
		to = append(to, n.owner)
	default:
		link = "/accounts"
		a, err := s.serviceIdentity(ctx, n.owner)
		switch {
		case err == nil:
			to = append(to, a.Owner)
		case !errors.Is(err, errNoAccount):
			return err
		}
	}
	// A removed account has no team: only the others hear of it.
	if len(to) == 0 {
		return nil
	}
	mount, err := s.mount(ctx)
	if err != nil {
		return err
	}
	msg := map[string]any{"to": to, "topic": n.topic, "title": n.title, "body": n.body,
		"link": mount + link, "severity": n.severity, "dedupeKey": n.dedupeKey}
	if len(n.timestamps) > 0 {
		msg["timestamps"] = n.timestamps
	}
	body, _ := json.Marshal(msg)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.core+notifyPath, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+s.authz.Token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusAccepted {
		return nil
	}
	var e struct {
		Error struct{ Code, Message string } `json:"error"`
	}
	json.NewDecoder(io.LimitReader(resp.Body, maxBodyBytes)).Decode(&e)
	if resp.StatusCode == http.StatusNotFound && e.Error.Code == "capability_not_found" {
		return errNoNotify
	}
	err = fmt.Errorf("%s: status %d %s %s", notifyPath, resp.StatusCode, e.Error.Code, e.Error.Message)
	if resp.StatusCode == http.StatusServiceUnavailable || resp.StatusCode == http.StatusTooManyRequests {
		return &retryLater{err, retryAfter(resp.Header)}
	}
	return err
}

// mount answers where core mounts this plugin, for links to its pages.
func (s *server) mount(ctx context.Context) (string, error) {
	s.mu.RLock()
	m := s.mounted
	s.mu.RUnlock()
	if m != "" {
		return m, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.core+"/_kigumi/plugins", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+s.authz.Token)
	resp, err := s.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var list []struct{ Name, Mount string }
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&list) != nil {
		return "", fmt.Errorf("/_kigumi/plugins: status %d", resp.StatusCode)
	}
	for _, p := range list {
		if p.Name == s.name && strings.HasPrefix(p.Mount, "/") {
			s.mu.Lock()
			s.mounted = p.Mount
			s.mu.Unlock()
			return p.Mount, nil
		}
	}
	return "", errors.New("/_kigumi/plugins does not list this plugin's mount")
}

// notifyCreated tells a service account's team that someone made it a
// token. One's own tokens need no telling, nor exchanged ones: a pipeline
// makes them by the hundred, and its team set the trust rule.
func (s *server) notifyCreated(cfg *config, rec record) {
	if !cfg.Notify.Created || !isAccount(rec.Owner.Sub) || rec.Federated != nil {
		return
	}
	by := rec.CreatedBy.Name
	if by == "" {
		by = rec.CreatedBy.Sub
	}
	s.send(notice{owner: rec.Owner.Sub, topic: topicCreated, severity: "info", dedupeKey: "created-" + rec.ID,
		title:      "API token " + label(rec) + " made for" + strings.TrimPrefix(whose(rec), " of"),
		body:       by + " made it. It expires on {expires|date}. If nobody on your team expected it, revoke it.",
		timestamps: map[string]time.Time{"expires": rec.Expires}})
}

// notifyCLISignIn tells a person that a command-line tool was signed in as
// them, from where, so a sign-in they did not make stands out. They
// approved it themselves, but on a page that someone else may have sent
// them to.
func (s *server) notifyCLISignIn(cfg *config, rec record, from client) {
	if !cfg.Notify.CLISignIn || rec.Client == nil {
		return
	}
	where := "an unknown address"
	if from.IP != "" {
		where = from.IP
	}
	if from.UserAgent != "" {
		where += " (" + from.UserAgent + ")"
	}
	s.send(notice{owner: rec.Owner.Sub, topic: topicCLI, severity: "info", dedupeKey: "cli-sign-in-" + rec.ID,
		title: rec.Client.Name + " signed in on " + rec.Client.Host,
		body: "The request came from " + where + ". Its token " + label(rec) + " expires on {expires|date}." +
			" If you did not run it yourself, revoke the token on your API tokens page.",
		timestamps: map[string]time.Time{"expires": rec.Expires}})
}

// notifyEnded tells the owners of tokens that ended, one notification per
// owner, when someone else revoked them or they were reported leaked. by
// is who ended them ("" for whoever held them), byName how to call them.
func (s *server) notifyEnded(cfg *config, gone []record, reason, by, byName string) {
	owners := map[string][]record{}
	var order []string
	for _, r := range gone {
		if owners[r.Owner.Sub] == nil {
			order = append(order, r.Owner.Sub)
		}
		owners[r.Owner.Sub] = append(owners[r.Owner.Sub], r)
	}
	if byName == "" {
		byName = by
	}
	for _, sub := range order {
		recs := owners[sub]
		what := "API token " + label(recs[0]) + whose(recs[0]) + " was"
		if len(recs) > 1 {
			what = strconv.Itoa(len(recs)) + " API tokens" + whose(recs[0]) + " were"
		}
		self := by == sub
		switch {
		case reason == endLeaked:
			n := notice{owner: sub, topic: topicLeaked, severity: "danger", title: what + " reported leaked and revoked"}
			if by == "" {
				n.body = "It was reported by whoever found it, such as a secret scanner. "
			} else {
				n.body = byName + " reported it. "
			}
			n.body += "Find where it was exposed and what used it, and make a new one if it is still needed."
			if cfg.Notify.LeakGroup != "" {
				n.also = []string{cfg.Notify.LeakGroup}
			}
			// The owner who reported it knows; the security team still hears.
			if self {
				n.owner = ""
			}
			if n.owner != "" || len(n.also) > 0 {
				s.send(n)
			}
		case reason == endRevoked && cfg.Notify.Revoked && !self:
			s.send(notice{owner: sub, topic: topicRevoked, severity: "warning", title: what + " revoked",
				body: byName + " revoked it. Anything still using it now gets 401; make a new one if it is still needed."})
		}
	}
}

// warnExpiring tells owners of tokens in force that stop within one of the
// warning days: they expire, or stop for going unused. Each token is told
// once per warning day, the later warning replacing the earlier; one used
// again, so it no longer stops soon, can be told again.
func (s *server) warnExpiring(ctx context.Context) {
	cfg := s.config()
	if cfg == nil || len(cfg.Notify.ExpiryWarningDays) == 0 {
		return
	}
	now := s.now()
	// Exchanged tokens last minutes or hours, and their pipeline asks for
	// another: nobody needs telling they end.
	for _, rec := range s.store.list(func(r *record) bool { _, ended := s.store.ended(r); return !ended && r.Federated == nil }) {
		at, idle := s.store.stops(&rec)
		left := at.Sub(now)
		due := 0
		for _, d := range cfg.Notify.ExpiryWarningDays {
			if left <= time.Duration(d)*day {
				due = d
			}
		}
		switch {
		case due == 0 && rec.Warned == 0:
			continue
		case due == 0:
			s.markWarned(rec.ID, 0)
			continue
		case rec.Warned != 0 && rec.Warned <= due:
			continue
		}
		in := "within a day"
		if days := int((left + day - 1) / day); days > 1 {
			in = "in " + strconv.Itoa(days) + " days"
		}
		n := notice{owner: rec.Owner.Sub, topic: topicExpiring, severity: "warning", dedupeKey: "expiring-" + rec.ID,
			title:      "API token " + label(rec) + whose(rec) + " expires " + in,
			body:       "It expires at {stops}. Tokens can't be extended. Make a new one and switch to it before then.",
			timestamps: map[string]time.Time{"stops": at}}
		if idle {
			n.title = "API token " + label(rec) + whose(rec) + " stops " + in + " unless used"
			n.body = "It stops working at {stops}, after " + strconv.Itoa(cfg.MaxIdleDays) + " days without use. Use it to keep it active, or revoke it if nothing needs it."
		}
		switch err := s.deliver(ctx, n); {
		case err == nil, errors.Is(err, errNoNotify):
			s.markWarned(rec.ID, due)
		default:
			// Tried again on the next check.
			slog.Warn("cannot send a notification", "topic", n.topic, "owner", n.owner, "err", err)
		}
	}
}

func (s *server) markWarned(id string, days int) {
	if err := s.store.setWarned(id, days); err != nil && !errors.Is(err, errNotFound) {
		slog.Error("cannot save tokens", "err", err)
	}
}
