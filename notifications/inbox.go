package main

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/identity"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/timezone"
)

const (
	inboxPath        = "/_kigumi/cap/inbox.v1/inbox"
	inboxReadPath    = "/_kigumi/cap/inbox.v1/inbox/read"
	inboxDismissPath = "/_kigumi/cap/inbox.v1/inbox/dismiss"

	defaultLatest = 10
	maxLatest     = 20
	maxReadIDs    = 100
)

// item is a notification as the inbox shows it.
type item struct {
	ID       string    `json:"id"`
	Plugin   string    `json:"plugin"`
	Topic    string    `json:"topic"`
	Title    string    `json:"title"`
	Body     string    `json:"body,omitempty"`
	Link     string    `json:"link,omitempty"`
	Severity string    `json:"severity"`
	Reason   reason    `json:"reason"`
	Read     bool      `json:"read"`
	At       time.Time `json:"at"`
}

// itemOf is n as its reader sees it, with its times written in loc.
func itemOf(n note, loc *time.Location) item {
	return item{ID: n.ID, Plugin: n.Plugin, Topic: n.Topic, Title: timezone.Fill(n.Title, n.Timestamps, loc), Body: timezone.Fill(n.Body, n.Timestamps, loc),
		Link: n.Link, Severity: n.Severity, Reason: n.Reason, Read: n.Read, At: n.At}
}

// readerZone is the zone user reads their inbox in: the page's (the
// timezone parameter, the zone the page shows every time in), else the
// one they chose, their profile's or kigumi.yml's.
func (s *server) readerZone(r *http.Request, user string) *time.Location {
	if z := r.URL.Query().Get("timezone"); z != "" {
		if loc := timezone.Load(z, nil); loc != nil {
			return loc
		}
	}
	if user == "" {
		return timezone.Org()
	}
	return s.userZone(r.Context(), user)
}

// owner answers whose inbox a request is for: the person in
// X-Kigumi-Identity, "" for a guest or a service account, who have none.
// It writes why there is no answer when ok is false.
func (s *server) owner(w http.ResponseWriter, r *http.Request) (user string, ok bool) {
	raw := r.Header.Get(identity.Header)
	if raw == "" {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "sign in to see your notifications")
		return "", false
	}
	id, err := s.verifier.Verify(r.Context(), raw)
	switch {
	case errors.Is(err, identity.ErrUnavailable):
		writeError(w, http.StatusServiceUnavailable, "unavailable", "cannot check who you are now; try again shortly")
		return "", false
	case err != nil:
		writeError(w, http.StatusUnauthorized, "unauthenticated", "invalid identity")
		return "", false
	case id.Guest || !strings.HasPrefix(id.Sub, "user:"):
		return "", true
	}
	return id.Sub, true
}

// handleInbox serves inbox.v1: the user's unread count and latest
// notifications, for the shell's bell.
func (s *server) handleInbox(w http.ResponseWriter, r *http.Request) {
	limit := defaultLatest
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || n > maxLatest {
			writeError(w, http.StatusBadRequest, "bad_request", "limit is 0 to "+strconv.Itoa(maxLatest))
			return
		}
		limit = n
	}
	user, ok := s.owner(w, r)
	if !ok {
		return
	}
	box, unread := s.store.list(user)
	items := []item{}
	loc := s.readerZone(r, user)
	for _, n := range box[:min(limit, len(box))] {
		items = append(items, itemOf(n, loc))
	}
	answer := map[string]any{"unread": unread, "items": items, "page": mountPrefix(r) + "/"}
	if user != "" {
		p, _ := s.prefs.get(user)
		answer["popups"] = p.popups()
	}
	writeJSON(w, http.StatusOK, answer)
}

// handleInboxRead serves inbox.v1: marks the user's notifications read.
func (s *server) handleInboxRead(w http.ResponseWriter, r *http.Request) {
	if !sameOrigin(r) {
		writeError(w, http.StatusForbidden, "cross_origin", "requests from other sites are refused")
		return
	}
	user, ok := s.owner(w, r)
	if !ok {
		return
	}
	s.markRead(w, r, user)
}

// handleInboxDismiss serves inbox.v1: removes the user's notifications.
func (s *server) handleInboxDismiss(w http.ResponseWriter, r *http.Request) {
	if !sameOrigin(r) {
		writeError(w, http.StatusForbidden, "cross_origin", "requests from other sites are refused")
		return
	}
	user, ok := s.owner(w, r)
	if !ok {
		return
	}
	var in struct {
		IDs []string `json:"ids"`
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, maxBodyBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "malformed body: "+err.Error())
		return
	}
	if len(in.IDs) == 0 || len(in.IDs) > maxReadIDs {
		writeError(w, http.StatusBadRequest, "bad_request", "give 1 to "+strconv.Itoa(maxReadIDs)+" ids")
		return
	}
	s.dismiss(w, r, user, in.IDs)
}

// dismiss removes user's notifications ids and answers how many are
// unread now.
func (s *server) dismiss(w http.ResponseWriter, r *http.Request, user string, ids []string) {
	if user == "" {
		writeJSON(w, http.StatusOK, map[string]int{"unread": 0})
		return
	}
	unread, err := s.store.dismiss(user, ids)
	if err != nil {
		slog.ErrorContext(r.Context(), "cannot save the inboxes", "err", err)
		writeError(w, http.StatusServiceUnavailable, "unavailable", "cannot save that now")
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"unread": unread})
}

func (s *server) markRead(w http.ResponseWriter, r *http.Request, user string) {
	var in struct {
		IDs []string `json:"ids"`
		All bool     `json:"all"`
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, maxBodyBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "malformed body: "+err.Error())
		return
	}
	if len(in.IDs) > maxReadIDs || !in.All && len(in.IDs) == 0 {
		writeError(w, http.StatusBadRequest, "bad_request", "give 1 to "+strconv.Itoa(maxReadIDs)+" ids, or all")
		return
	}
	if user == "" {
		writeJSON(w, http.StatusOK, map[string]int{"unread": 0})
		return
	}
	unread, err := s.store.markRead(user, in.IDs, in.All)
	if err != nil {
		slog.ErrorContext(r.Context(), "cannot save the inboxes", "err", err)
		writeError(w, http.StatusServiceUnavailable, "unavailable", "cannot save that now")
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"unread": unread})
}

// serveAPI answers the plugin's own API, /api<mount>/notifications[/...]:
// rest is what follows /notifications. Its pages call it.
func (s *server) serveAPI(w http.ResponseWriter, r *http.Request, rest string) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead && !sameOrigin(r) {
		writeError(w, http.StatusForbidden, "cross_origin", "requests from other sites are refused")
		return
	}
	user, ok := s.owner(w, r)
	if !ok {
		return
	}
	switch {
	case rest == "" && (r.Method == http.MethodGet || r.Method == http.MethodHead):
		box, unread := s.store.list(user)
		type listed struct {
			item
			TopicTitle string            `json:"topicTitle,omitempty"`
			Labels     map[string]string `json:"labels,omitempty"`
		}
		items := make([]listed, len(box))
		loc := s.readerZone(r, user)
		for i, n := range box {
			// The topic's name for people, while its plugin declares it.
			title, _ := s.topics.title(r.Context(), n.Plugin, n.Topic)
			items[i] = listed{itemOf(n, loc), title, n.Labels}
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items, "unread": unread})
	case rest == "/read" && r.Method == http.MethodPost:
		s.markRead(w, r, user)
	case strings.HasPrefix(rest, "/") && strings.Count(rest, "/") == 1 && rest != "/read" && r.Method == http.MethodDelete:
		s.dismiss(w, r, user, []string{rest[1:]})
	case rest == "" || rest == "/read" || strings.Count(rest, "/") == 1:
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
	default:
		writeError(w, http.StatusNotFound, "not_found", "not found")
	}
}

// sameOrigin reports whether a browser sent r from this site's own pages.
// Requests from outside browsers carry neither header.
func sameOrigin(r *http.Request) bool {
	if v := r.Header.Get("Sec-Fetch-Site"); v != "" {
		return v == "same-origin"
	}
	if o := r.Header.Get("Origin"); o != "" {
		host := r.Header.Get("X-Forwarded-Host")
		if host == "" {
			host = r.Host
		}
		u, err := url.Parse(o)
		return err == nil && u.Host == host
	}
	return true
}
