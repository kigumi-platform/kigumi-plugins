package main

import (
	"strconv"
	"strings"
	"time"
	"unicode"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/timezone"
)

// History is when, and by whom, a source says an entity's definition was
// created and last changed (catalog-source.v1 createdAt, createdBy,
// updatedAt, updatedBy). Zero fields are unknown.
type History struct {
	CreatedAt time.Time `json:"createdAt,omitzero"`
	CreatedBy string    `json:"createdBy,omitempty"`
	UpdatedAt time.Time `json:"updatedAt,omitzero"`
	UpdatedBy string    `json:"updatedBy,omitempty"`
}

const maxHistoryBy = 128

// parseHistory reads a document's history fields. A field that cannot be
// used is left out, with a message saying why; nil when none is left.
func parseHistory(createdAt, createdBy, updatedAt, updatedBy string) (*History, []string) {
	var h History
	var msgs []string
	at := func(field, v string) time.Time {
		if v == "" {
			return time.Time{}
		}
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			msgs = append(msgs, field+" "+strconv.Quote(v)+" is not an RFC 3339 time; left out")
			return time.Time{}
		}
		return t.UTC()
	}
	by := func(field, v string) string {
		if len(v) > maxHistoryBy || strings.ContainsFunc(v, unicode.IsControl) {
			msgs = append(msgs, field+" is too long or has control characters; left out")
			return ""
		}
		return strings.TrimSpace(v)
	}
	h.CreatedAt, h.CreatedBy = at("createdAt", createdAt), by("createdBy", createdBy)
	h.UpdatedAt, h.UpdatedBy = at("updatedAt", updatedAt), by("updatedBy", updatedBy)
	if h == (History{}) {
		return nil, msgs
	}
	return &h, msgs
}

// now is the clock pages tell times by; tests set it.
var now = time.Now

// Created describes when, and by whom, the definition was created, such as
// "2 Mar 2026 by Alice"; "" when unknown.
func (h *History) Created() string { return describe(h.CreatedAt, h.CreatedBy, false) }

// Updated is Created for the last change, such as "3 days ago by Bob".
func (h *History) Updated() string { return describe(h.UpdatedAt, h.UpdatedBy, true) }

// CreatedTitle and UpdatedTitle are the exact times, for a tooltip.
func (h *History) CreatedTitle() string { return exact(h.CreatedAt) }
func (h *History) UpdatedTitle() string { return exact(h.UpdatedAt) }

func exact(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return timezone.Format(t, timezone.Org())
}

// describe says when t was, relative to now within a month when relative
// is set, else as a date, and by whom.
func describe(t time.Time, who string, relative bool) string {
	var when string
	switch {
	case t.IsZero():
	case relative:
		when = ago(now().Sub(t), t)
	default:
		when = timezone.FormatDate(t, timezone.Org())
	}
	switch {
	case when == "" && who == "":
		return ""
	case who == "":
		return when
	case when == "":
		return "by " + who
	}
	return when + " by " + who
}

// ago says how long d is, roughly, or the date t once that is past a month.
func ago(d time.Duration, t time.Time) string {
	plural := func(n int, unit string) string {
		if n == 1 {
			return "1 " + unit + " ago"
		}
		return strconv.Itoa(n) + " " + unit + "s ago"
	}
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return plural(int(d/time.Minute), "minute")
	case d < 24*time.Hour:
		return plural(int(d/time.Hour), "hour")
	case d < 31*24*time.Hour:
		return plural(int(d/(24*time.Hour)), "day")
	}
	return timezone.FormatDate(t, timezone.Org())
}
