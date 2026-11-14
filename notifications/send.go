package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	sendPath   = "/_kigumi/cap/notify.v1/notifications"
	topicsPath = "/_kigumi/notification-topics"
	coreCaller = "kigumi" // X-Kigumi-Caller on calls core makes as itself

	maxTo     = 100
	maxTitle  = 120
	maxBody   = 2000
	maxLink   = 512
	maxKey    = 200
	topicsTTL = time.Minute
	// topicsRetry is how soon an unknown topic may have the topics fetched
	// again, so a sender with a wrong topic cannot keep core busy.
	topicsRetry = 10 * time.Second
)

var (
	topicRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)
	// refRE is a user or group ref; the catalog's names.
	refRE = regexp.MustCompile(`^(user|group):([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)/([a-z0-9]([a-z0-9._-]{0,62}[a-z0-9])?)$`)
)

var severities = []string{"info", "warning", "danger"}

// sendRequest is a notify.v1 notification as a sender posts it.
type sendRequest struct {
	To        []string `json:"to"`
	Topic     string   `json:"topic"`
	Title     string   `json:"title"`
	Body      string   `json:"body"`
	Link      string   `json:"link"`
	Severity  string   `json:"severity"`
	DedupeKey string   `json:"dedupeKey"`
}

// check answers what is wrong with the notification, "" for nothing.
func (in *sendRequest) check() string {
	switch {
	case len(in.To) < 1 || len(in.To) > maxTo:
		return "to must name 1 to " + strconv.Itoa(maxTo) + " users or groups"
	case !topicRE.MatchString(in.Topic):
		return "topic must be one of the sender's topic ids"
	case !text(in.Title, 1, maxTitle, false):
		return "title must be 1 to " + strconv.Itoa(maxTitle) + " characters on one line"
	case !text(in.Body, 0, maxBody, true):
		return "body must be at most " + strconv.Itoa(maxBody) + " characters of text"
	case in.Link != "" && !localPath(in.Link):
		return "link must be a path on this site, such as /tokens/"
	case !slices.Contains(severities, in.Severity):
		return "severity must be info, warning or danger"
	case !text(in.DedupeKey, 0, maxKey, false):
		return "dedupeKey must be at most " + strconv.Itoa(maxKey) + " characters on one line"
	}
	for _, ref := range in.To {
		if !refRE.MatchString(ref) {
			return "to: " + strconv.Quote(ref) + " is not a user or group ref, such as user:default/alice or group:default/dev"
		}
	}
	return ""
}

// text reports whether s is valid UTF-8 of min to max characters without
// control characters, but for line breaks and tabs where multiline.
func text(s string, min, max int, multiline bool) bool {
	n := utf8.RuneCountInString(s)
	if !utf8.ValidString(s) || n < min || n > max {
		return false
	}
	return !strings.ContainsFunc(s, func(r rune) bool {
		if multiline && (r == '\n' || r == '\t') {
			return false
		}
		return r < 0x20 || r == 0x7f || r >= 0x80 && r < 0xa0 || r == 0x2028 || r == 0x2029
	})
}

// localPath reports whether link is a path on this site: it starts with one
// slash and names no other host, however a browser reads it.
func localPath(link string) bool {
	if len(link) > maxLink || !strings.HasPrefix(link, "/") || strings.HasPrefix(link, "//") ||
		strings.ContainsAny(link, "\\\x00\t\r\n ") {
		return false
	}
	u, err := url.Parse(link)
	return err == nil && u.Scheme == "" && u.Host == "" && u.User == nil
}

// handleSend serves notify.v1: a plugin sends people a notification on one
// of its topics.
func (s *server) handleSend(w http.ResponseWriter, r *http.Request) {
	sender := r.Header.Get("X-Kigumi-Caller")
	if sender == "" || sender == coreCaller {
		writeError(w, http.StatusForbidden, "forbidden", "only plugins send notifications, each on its own topics")
		return
	}
	var in sendRequest
	dec := json.NewDecoder(io.LimitReader(r.Body, maxBodyBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "malformed body: "+err.Error())
		return
	}
	if in.Severity == "" {
		in.Severity = "info"
	}
	if msg := in.check(); msg != "" {
		writeError(w, http.StatusBadRequest, "bad_request", msg)
		return
	}
	known, err := s.topics.has(r.Context(), sender, in.Topic)
	if err != nil {
		slog.WarnContext(r.Context(), "cannot read the notification topics from core", "err", err)
		writeError(w, http.StatusServiceUnavailable, "unavailable", "cannot check the topic now; try again shortly")
		return
	}
	if !known {
		writeError(w, http.StatusBadRequest, "unknown_topic", "topic "+strconv.Quote(in.Topic)+" is not one the sending plugin declares in its manifest (notifications)")
		return
	}
	cfg := s.config()
	if wait, ok := s.limiter.take(sender, cfg.SendsPerMinute, s.now()); !ok {
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
		writeError(w, http.StatusTooManyRequests, "rate_limited", "the plugin sends too many notifications; try again later")
		return
	}
	to, err := s.recipients(r.Context(), in.To, cfg.MaxRecipients)
	var bad *badRecipient
	switch {
	case errors.Is(err, errTooMany):
		writeError(w, http.StatusRequestEntityTooLarge, "too_many_recipients", "the notification would go to more than "+strconv.Itoa(cfg.MaxRecipients)+" people")
		return
	case errors.As(err, &bad):
		writeError(w, http.StatusBadRequest, "bad_request", bad.Error())
		return
	case err != nil:
		slog.WarnContext(r.Context(), "cannot look up the members of a group", "err", err)
		writeError(w, http.StatusServiceUnavailable, "unavailable", "cannot look up group members now; try again shortly")
		return
	}
	n := note{Plugin: sender, Topic: in.Topic, Title: in.Title, Body: in.Body, Link: in.Link, Severity: in.Severity, Key: in.DedupeKey, At: s.now().UTC()}
	if len(to) > 0 {
		if err := s.route(to, n, cfg); err != nil {
			slog.ErrorContext(r.Context(), "cannot save the inboxes", "err", err)
			writeError(w, http.StatusServiceUnavailable, "unavailable", "cannot save the notification")
			return
		}
	}
	slog.InfoContext(r.Context(), "notification sent", "audit", true, "plugin", sender, "topic", in.Topic, "to", in.To, "recipients", len(to), "dedupeKey", in.DedupeKey)
	writeJSON(w, http.StatusAccepted, map[string]int{"recipients": len(to)})
}

// route hands n to the channels of each recipient. kigumi's inbox is the
// only channel yet, and everyone has it; others, and the choices that
// leave some out, come with them.
func (s *server) route(to []recipient, n note, cfg *config) error {
	return s.store.deliver(to, n, cfg.MaxPerUser)
}

var errTooMany = errors.New("too many recipients")

// badRecipient is a ref in to that names no one the plugin can reach.
type badRecipient struct{ ref, why string }

func (e *badRecipient) Error() string { return "to: " + e.ref + ": " + e.why }

// Why a notification reached a person (reason.Type).
const (
	reasonDirect = "direct" // the sender named them
	reasonGroup  = "group"  // the sender named a group they are in (Ref)
)

// reason is why a notification reached a person: Type, and the ref that
// caused it when there is one, such as the group.
type reason struct {
	Type string `json:"type"`
	Ref  string `json:"ref,omitempty"`
}

// recipient is one person a notification goes to, and why.
type recipient struct {
	User   string
	Reason reason
}

// recipients answers the people to names, groups by their members as the
// catalog has them now, each once, sorted: errTooMany past max. Someone
// named and in a group is named; someone in several groups is there
// through the first. A user ref needs no catalog; a group does.
func (s *server) recipients(ctx context.Context, to []string, max int) ([]recipient, error) {
	seen := map[string]reason{}
	add := func(u string, why reason) error {
		old, ok := seen[u]
		if !ok || old.Type != reasonDirect && why.Type == reasonDirect {
			seen[u] = why
			if len(seen) > max {
				return errTooMany
			}
		}
		return nil
	}
	for _, ref := range to {
		m := refRE.FindStringSubmatch(ref)
		kind, ns, name := m[1], m[2], m[4]
		if kind == "user" {
			if ns != "default" {
				return nil, &badRecipient{ref, "users are in the default namespace"}
			}
			if err := add(ref, reason{Type: reasonDirect}); err != nil {
				return nil, err
			}
			continue
		}
		var group struct {
			Relations []struct {
				Type      string `json:"type"`
				TargetRef string `json:"targetRef"`
			} `json:"relations"`
		}
		_, err := s.coreGet(ctx, "/_kigumi/cap/catalog.v1/entities/group/"+ns+"/"+name, &group)
		var ce *coreError
		if errors.As(err, &ce) && ce.status == http.StatusNotFound {
			if ce.code == "capability_not_found" {
				return nil, &badRecipient{ref, "groups need a catalog, and none is installed"}
			}
			return nil, &badRecipient{ref, "no such group in the catalog"}
		}
		if err != nil {
			return nil, err
		}
		// Service accounts are members too, but get no notifications.
		for _, rel := range group.Relations {
			if rel.Type == "hasMember" && strings.HasPrefix(rel.TargetRef, "user:default/") {
				if err := add(rel.TargetRef, reason{Type: reasonGroup, Ref: ref}); err != nil {
					return nil, err
				}
			}
		}
	}
	out := make([]recipient, 0, len(seen))
	for u, why := range seen {
		out = append(out, recipient{u, why})
	}
	slices.SortFunc(out, func(a, b recipient) int { return strings.Compare(a.User, b.User) })
	return out, nil
}

// topicCache holds the topics plugins declare, as core lists them, fetched
// again after topicsTTL, or sooner for a topic it does not have.
type topicCache struct {
	s *server

	mu      sync.Mutex
	topics  map[string]string // "<plugin> <id>" -> title
	fetched time.Time
}

// has reports whether plugin declares topic.
func (c *topicCache) has(ctx context.Context, plugin, topic string) (bool, error) {
	title, err := c.title(ctx, plugin, topic)
	return title != "", err
}

// title answers the title of plugin's topic, "" when it declares none such.
func (c *topicCache) title(ctx context.Context, plugin, topic string) (string, error) {
	key := plugin + " " + topic
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.s.now()
	age := now.Sub(c.fetched)
	if c.topics != nil && (age < topicsTTL && c.topics[key] != "" || age < topicsRetry) {
		return c.topics[key], nil
	}
	var list struct {
		Items []struct {
			Plugin string `json:"plugin"`
			ID     string `json:"id"`
			Title  string `json:"title"`
		} `json:"items"`
	}
	if _, err := c.s.coreGet(ctx, topicsPath, &list); err != nil {
		if c.topics != nil { // keep what core said last
			return c.topics[key], nil
		}
		return "", err
	}
	c.topics = map[string]string{}
	for _, t := range list.Items {
		c.topics[t.Plugin+" "+t.ID] = t.Title
	}
	c.fetched = now
	return c.topics[key], nil
}

// limiter is a token bucket for each sending plugin: perMinute
// notifications a minute, in bursts of as many.
type limiter struct {
	mu      sync.Mutex
	buckets map[string]*bucket
}

type bucket struct {
	tokens float64
	last   time.Time
}

// take spends one of plugin's tokens, or answers how long until one is
// back.
func (l *limiter) take(plugin string, perMinute int, now time.Time) (time.Duration, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	rate := float64(perMinute) / 60 // a second
	b := l.buckets[plugin]
	if b == nil {
		b = &bucket{tokens: float64(perMinute), last: now}
		l.buckets[plugin] = b
	}
	b.tokens = min(float64(perMinute), b.tokens+now.Sub(b.last).Seconds()*rate)
	b.last = now
	if b.tokens < 1 {
		return time.Duration((1 - b.tokens) / rate * float64(time.Second)), false
	}
	b.tokens--
	return 0, true
}
