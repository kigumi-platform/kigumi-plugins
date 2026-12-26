package main

import (
	"fmt"
	"net/http"
)

const (
	badgeCapability = "badge.v1"
	// unreadBadgeID is the global badge of the user's unread notifications,
	// which the bell shows.
	unreadBadgeID = "unread"
)

// handleBadges answers badge.v1: the user's unread notifications, in the
// tone of the most severe of them. It has no badges about entities.
func (s *server) handleBadges(w http.ResponseWriter, r *http.Request) {
	items := map[string]any{}
	if r.URL.Query().Get("entity") != "" {
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
		return
	}
	user, ok := s.owner(w, r)
	if !ok {
		return
	}
	box, unread, err := s.store.list(r.Context(), user) // unread first, the most severe first
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	if unread > 0 {
		tone := "info"
		switch box[0].Severity {
		case "danger", "warning":
			tone = box[0].Severity
		}
		label := "1 unread notification"
		if unread > 1 {
			label = fmt.Sprintf("%d unread notifications", unread)
		}
		items[unreadBadgeID] = map[string]any{"count": unread, "tone": tone, "label": label}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}
