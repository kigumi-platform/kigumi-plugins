package main

import (
	"cmp"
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

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/core"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/timezone"
)

const (
	sendPath   = "/_kigumi/cap/notify.v1/notifications"
	topicsPath = "/_kigumi/notification-topics"
	coreCaller = "kigumi" // X-Kigumi-Caller on calls core makes as itself

	maxTo         = 100
	maxTitle      = 120
	maxBody       = 2000
	maxLink       = 512
	maxKey        = 200
	maxLabels     = 10
	maxTimestamps = 10
	maxLabelValue = 200
	topicsTTL     = time.Minute
	// topicsRetry is how soon an unknown topic may have the topics fetched
	// again, so a sender with a wrong topic cannot keep core busy.
	topicsRetry = 10 * time.Second
)

var (
	topicRE    = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)
	labelKeyRE = regexp.MustCompile(`^[a-z][a-z0-9.-]{0,62}$`)
	// refRE is a user or group ref; the catalog's names.
	refRE = regexp.MustCompile(`^(user|group):([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)/([a-z0-9]([a-z0-9._-]{0,62}[a-z0-9])?)$`)
)

var severities = []string{"info", "warning", "danger"}

// sendRequest is a notify.v1 notification as a sender posts it.
type sendRequest struct {
	To        []string          `json:"to"`
	Topic     string            `json:"topic"`
	Title     string            `json:"title"`
	Body      string            `json:"body"`
	Link      string            `json:"link"`
	Severity  string            `json:"severity"`
	DedupeKey string            `json:"dedupeKey"`
	Labels    map[string]string `json:"labels"`
	// Timestamps are what the title and body write by name, {name} or
	// {name|date}, filled in for each recipient in their zone.
	Timestamps map[string]time.Time `json:"timestamps"`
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
	if len(in.Labels) > maxLabels {
		return "labels: at most " + strconv.Itoa(maxLabels)
	}
	for k, v := range in.Labels {
		if !labelKeyRE.MatchString(k) || !text(v, 0, maxLabelValue, false) {
			return "labels: " + strconv.Quote(k) + ": keys are lower case, such as entity, and values at most " + strconv.Itoa(maxLabelValue) + " characters on one line"
		}
	}
	if len(in.Timestamps) > maxTimestamps {
		return "timestamps: at most " + strconv.Itoa(maxTimestamps)
	}
	for k := range in.Timestamps {
		if !timezone.Name(k) {
			return "timestamps: " + strconv.Quote(k) + ": names start with a lower case letter, then letters and digits, such as expires"
		}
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
	t, known, err := s.topics.get(r.Context(), sender, in.Topic)
	if err != nil {
		slog.WarnContext(r.Context(), "cannot read the notification topics from core", "err", err)
		writeError(w, http.StatusServiceUnavailable, "unavailable", "cannot check the topic now; try again shortly")
		return
	}
	if !known {
		writeError(w, http.StatusBadRequest, "unknown_topic", "topic "+strconv.Quote(in.Topic)+" is not one the sending plugin declares in its manifest (notifications)")
		return
	}
	if !s.routingKnown(r.Context()) {
		if s.now().Before(s.started.Add(catalogWait)) {
			w.Header().Set("Retry-After", strconv.Itoa(int(catalog.DefaultRetry.Seconds())))
			writeError(w, http.StatusServiceUnavailable, "unavailable", "the catalog or the channels have not said everything yet, so who gets this and how is not known; try again shortly")
			return
		}
		slog.WarnContext(r.Context(), "routing with what the catalog and channels have said; they have not said everything", "plugin", sender, "topic", in.Topic)
	}
	cfg := s.config()
	if wait, ok := s.limiter.take(sender, cfg.SendsPerMinute, s.now()); !ok {
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
		writeError(w, http.StatusTooManyRequests, "rate_limited", "the plugin sends too many notifications; try again later")
		return
	}
	to, groups, err := s.recipients(r.Context(), in.To, cfg.MaxRecipients)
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
	n := sent{note: note{Plugin: sender, Topic: in.Topic, Title: in.Title, Body: in.Body, Link: in.Link, Severity: in.Severity, Key: in.DedupeKey,
		Labels: in.Labels, Timestamps: in.Timestamps, At: s.now().UTC()}, ID: newID(), Topic: t, Groups: groups, Required: t.Required}
	if _, err := s.route(r.Context(), to, n, cfg); err != nil {
		slog.ErrorContext(r.Context(), "cannot save the notification", "err", err)
		writeError(w, http.StatusServiceUnavailable, "unavailable", "cannot save the notification")
		return
	}
	slog.InfoContext(r.Context(), "notification sent", "audit", true, "plugin", sender, "topic", in.Topic, "to", in.To, "recipients", len(to), "dedupeKey", in.DedupeKey)
	writeJSON(w, http.StatusAccepted, map[string]int{"recipients": len(to)})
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

// recipient is one person a notification goes to, and every reason it
// reaches them: named (direct) first, then each group in the order the
// sender named them.
type recipient struct {
	User    string
	Reasons []reason
}

// group is a group the sender named, as the catalog has it.
type group struct {
	Ref   string
	Name  string
	Email string // its own address, profile.email
	// Zone is what the group as a whole reads times in: profile.timezone,
	// else kigumi.yml's. Never its members' zone.
	Zone *time.Location
}

// recipients answers the people to names, groups by their members as the
// catalog has them (memberCache), each once with every reason, sorted, and the
// groups: errTooMany past max people. A user ref needs no catalog; a
// group does.
func (s *server) recipients(ctx context.Context, to []string, max int) ([]recipient, []group, error) {
	seen := map[string]*recipient{}
	add := func(u string, why reason) error {
		r, ok := seen[u]
		if !ok {
			if len(seen) == max {
				return errTooMany
			}
			r = &recipient{User: u}
			seen[u] = r
		}
		if why.Type == reasonDirect {
			r.Reasons = append([]reason{why}, r.Reasons...)
		} else {
			r.Reasons = append(r.Reasons, why)
		}
		return nil
	}
	var groups []group
	for _, ref := range to {
		m := refRE.FindStringSubmatch(ref)
		kind, ns, name := m[1], m[2], m[4]
		if kind == "user" {
			if ns != "default" {
				return nil, nil, &badRecipient{ref, "users are in the default namespace"}
			}
			if err := add(ref, reason{Type: reasonDirect}); err != nil {
				return nil, nil, err
			}
			continue
		}
		g, members, err := s.members.get(ctx, ref, ns, name)
		if err != nil {
			return nil, nil, err
		}
		groups = append(groups, g)
		for _, u := range members {
			if err := add(u, reason{Type: reasonGroup, Ref: ref}); err != nil {
				return nil, nil, err
			}
		}
	}
	out := make([]recipient, 0, len(seen))
	for _, r := range seen {
		out = append(out, *r)
	}
	slices.SortFunc(out, func(a, b recipient) int { return strings.Compare(a.User, b.User) })
	return out, groups, nil
}

// memberCache keeps each group a sender named as the catalog last had it,
// for while the catalog is down: its people are still told, those known
// then. A catalog that answers is always asked.
type memberCache struct {
	s *server

	mu sync.Mutex
	m  map[string]cachedGroup
}

type cachedGroup struct {
	group   group
	members []string // user refs
}

const (
	// maxGroupsKept bounds the groups kept; more start it over.
	maxGroupsKept = 5000
	// knownWait is how long the catalog is waited for when what it last
	// had is known.
	knownWait = 2 * time.Second
)

// get answers the group ref and its members' user refs, or a
// *badRecipient when there is no such group.
func (c *memberCache) get(ctx context.Context, ref, ns, name string) (group, []string, error) {
	var e struct {
		Metadata struct {
			Title string `json:"title"`
		} `json:"metadata"`
		Spec struct {
			Profile struct {
				DisplayName string `json:"displayName"`
				Email       string `json:"email"`
				Timezone    string `json:"timezone"`
			} `json:"profile"`
		} `json:"spec"`
		Relations []struct {
			Type      string `json:"type"`
			TargetRef string `json:"targetRef"`
		} `json:"relations"`
	}
	c.mu.Lock()
	last, known := c.m[ref]
	c.mu.Unlock()
	ask := ctx
	if known { // a slow catalog doesn't cost the sender its time
		var cancel context.CancelFunc
		ask, cancel = context.WithTimeout(ctx, knownWait)
		defer cancel()
	}
	err := c.s.coreGet(ask, "/_kigumi/cap/catalog.v1/entities/group/"+ns+"/"+name, &e)
	if errors.Is(err, core.ErrNotFound) {
		c.mu.Lock()
		delete(c.m, ref)
		c.mu.Unlock()
		return group{}, nil, &badRecipient{ref, "no such group in the catalog"}
	}
	if err != nil {
		switch {
		case known:
			slog.WarnContext(ctx, "cannot read a group from the catalog; telling the members it last had", "group", ref, "err", err)
			return last.group, last.members, nil
		case errors.Is(err, core.ErrNotInstalled):
			return group{}, nil, &badRecipient{ref, "groups need a catalog, and none is installed"}
		}
		return group{}, nil, err
	}
	g := cachedGroup{group: group{Ref: ref, Name: cmp.Or(e.Spec.Profile.DisplayName, e.Metadata.Title, name), Email: e.Spec.Profile.Email,
		Zone: timezone.Load(e.Spec.Profile.Timezone, timezone.Org())}}
	// Service accounts are members too, but get no notifications.
	for _, rel := range e.Relations {
		if rel.Type == "hasMember" && strings.HasPrefix(rel.TargetRef, "user:default/") {
			g.members = append(g.members, rel.TargetRef)
		}
	}
	c.mu.Lock()
	if c.m == nil || len(c.m) >= maxGroupsKept {
		c.m = map[string]cachedGroup{}
	}
	c.m[ref] = g
	c.mu.Unlock()
	return g.group, g.members, nil
}

// topicCache holds the topics plugins declare, as core lists them, fetched
// again after topicsTTL, or sooner for a topic it does not have.
type topicCache struct {
	s *server

	mu      sync.Mutex
	topics  map[string]topic // "<plugin>/<id>"
	fetched time.Time
}

// topic is a topic a plugin declares.
type topic struct {
	Plugin      string `json:"plugin"`
	ID          string `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Required    bool   `json:"required,omitempty"`
}

// has reports whether plugin declares topic.
func (c *topicCache) has(ctx context.Context, plugin, id string) (bool, error) {
	_, ok, err := c.get(ctx, plugin, id)
	return ok, err
}

// title answers the title of plugin's topic, "" when it declares none such.
func (c *topicCache) title(ctx context.Context, plugin, id string) (string, error) {
	t, _, err := c.get(ctx, plugin, id)
	return t.Title, err
}

// get answers plugin's topic id, and whether it declares it.
func (c *topicCache) get(ctx context.Context, plugin, id string) (topic, bool, error) {
	all, err := c.load(ctx, plugin+"/"+id)
	t, ok := all[plugin+"/"+id]
	return t, ok, err
}

// all answers every declared topic.
func (c *topicCache) all(ctx context.Context) (map[string]topic, error) {
	return c.load(ctx, "")
}

// load answers the topics, fetching them again when they are old, or when
// want is missing and they are not just fetched.
func (c *topicCache) load(ctx context.Context, want string) (map[string]topic, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.s.now()
	age := now.Sub(c.fetched)
	_, have := c.topics[want]
	if c.topics != nil && (age < topicsTTL && (want == "" || have) || age < topicsRetry) {
		return c.topics, nil
	}
	var list struct {
		Items []topic `json:"items"`
	}
	if err := c.s.coreGet(ctx, topicsPath, &list); err != nil {
		if c.topics != nil { // keep what core said last
			return c.topics, nil
		}
		return nil, err
	}
	c.topics = map[string]topic{}
	for _, t := range list.Items {
		c.topics[t.Plugin+"/"+t.ID] = t
	}
	c.fetched = now
	return c.topics, nil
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
