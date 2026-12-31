package main

import (
	"cmp"
	"context"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/core"
)

// calendar-source.v1: until when problems are to be fixed, one event for each
// entity and day. It answers as the viewer, and tells only how many there
// are.

const (
	calendarCapability = "calendar-source.v1"
	calendarMaxRange   = 366 * 24 * time.Hour
	calendarMaxEvents  = 5000
	calendarMaxAge     = "max-age=60"
)

// entityRefRE is an entity ref in full form.
var entityRefRE = regexp.MustCompile(`^[a-z][a-z0-9.-]{0,252}:[A-Za-z0-9._-]{1,63}/[A-Za-z0-9._-]{1,253}$`)

type calendarEvent struct {
	ID          string `json:"id"`
	Layer       string `json:"layer"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	AllDay      bool   `json:"allDay"`
	Start       string `json:"start"`
	End         string `json:"end"`
	Entity      string `json:"entity,omitempty"`
	Link        string `json:"link,omitempty"`
}

func (s *server) handleCalendarEvents(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	from, err1 := time.Parse(time.RFC3339, q.Get("from"))
	to, err2 := time.Parse(time.RFC3339, q.Get("to"))
	entity := q.Get("entity")
	switch {
	case r.Header.Get(core.IdentityHeader) == "":
		writeError(w, http.StatusUnauthorized, "unauthenticated", "sign in to see the calendar")
		return
	case err1 != nil || err2 != nil:
		writeError(w, http.StatusBadRequest, "bad_range", "from and to must be RFC 3339 times with their offset, such as 2027-01-01T00:00:00+09:00")
		return
	case !to.After(from):
		writeError(w, http.StatusBadRequest, "bad_range", "to must be after from")
		return
	case to.Sub(from) > calendarMaxRange:
		writeError(w, http.StatusBadRequest, "bad_range", "at most 366 days")
		return
	case entity != "" && !entityRefRE.MatchString(entity):
		writeError(w, http.StatusBadRequest, "bad_entity", "entity must be an entity ref in full form, such as component:default/payments")
		return
	}
	r.URL.RawQuery = "" // everything the person can read
	p, ok := s.see(w, r)
	if !ok {
		return
	}
	if entity != "" {
		p.units = slices.DeleteFunc(p.units, func(u *unit) bool { return u.Ref != entity && u.Owner != entity })
	}
	events, complete := p.events(from, to, s.pageMount(r.Context())), p.complete
	if len(events) > calendarMaxEvents {
		events, complete = events[:calendarMaxEvents], false
	}
	w.Header().Set("Cache-Control", calendarMaxAge)
	writeJSON(w, http.StatusOK, map[string]any{"events": events, "complete": complete, "layers": []map[string]string{{
		"id": "due", "title": "Security due dates", "color": "orange", "default": "off", "description": "The day by which security problems in your services are to be fixed"}}})
}

// pageMount is where the plugin's page is, "" when that can't be told.
func (s *server) pageMount(ctx context.Context) string {
	ps, err := s.calls().Providers(ctx, calendarCapability, "")
	if err != nil {
		return ""
	}
	for _, p := range ps {
		if p.Name == s.name && strings.HasPrefix(p.Mount, "/") {
			return strings.TrimRight(p.Mount, "/")
		}
	}
	return ""
}

// events are the due days of the units' problems in [from, to).
func (p *seen) events(from, to time.Time, mount string) []calendarEvent {
	out := []calendarEvent{}
	// A day alone is that day wherever the viewer is.
	first, last := from.Format(time.DateOnly), to.Add(-time.Nanosecond).Format(time.DateOnly)
	for _, u := range p.units {
		for d, n := range u.st().Due {
			if at := d.String(); at < first || at > last {
				continue
			}
			name := cmp.Or(u.Title, u.Ref[strings.IndexByte(u.Ref, '/')+1:])
			e := calendarEvent{ID: u.Ref + "/" + d.String(), Layer: "due", Title: clip(name+": fix "+plural(n, "security problem", "security problems"), 200), AllDay: true, Start: d.String(), End: (d + 1).String(), Entity: u.Ref}
			if d < p.today {
				e.Description = "It is late."
				if n > 1 {
					e.Description = "They are late."
				}
			}
			if mount != "" {
				e.Link = mount + "/?" + url.Values{"q": {u.Ref}}.Encode()
			}
			out = append(out, e)
		}
	}
	slices.SortFunc(out, func(a, b calendarEvent) int {
		return cmp.Or(strings.Compare(a.Start, b.Start), strings.Compare(a.ID, b.ID))
	})
	return out
}
