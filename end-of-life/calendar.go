package main

import (
	"cmp"
	"context"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// calendar-source.v1: the last days of support of the software in use, one
// event for each release. It answers as the viewer: only what runs in the
// entities they can read.

const (
	calendarCapability = "calendar-source.v1"
	calendarMaxRange   = 366 * 24 * time.Hour
	calendarMaxEvents  = 5000
	calendarMaxAge     = "max-age=60"
	calendarNamed      = 10 // entities in an event's description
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
	case r.Header.Get("X-Kigumi-Identity") == "":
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
	events, complete := p.events(from, to, entity, s.pageMount(r.Context())), p.complete
	if len(events) > calendarMaxEvents {
		events, complete = events[:calendarMaxEvents], false
	}
	w.Header().Set("Cache-Control", calendarMaxAge)
	writeJSON(w, http.StatusOK, map[string]any{"events": events, "complete": complete, "layers": []map[string]string{{
		"id": "software", "title": "End of support", "color": "red", "default": "off", "description": "The last day that software your services run is supported"}}})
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

// events are the last days of the units' software in [from, to).
func (p *seen) events(from, to time.Time, entity, mount string) []calendarEvent {
	out := []calendarEvent{}
	// A day alone is that day wherever the viewer is.
	first, last := from.Format(day), to.Add(-time.Nanosecond).Format(day)
	for _, r := range p.software(func(l *line) bool { return l.Until >= first && l.Until <= last }) {
		until, err := time.Parse(day, r.Until)
		if err != nil {
			continue
		}
		k := r.key()
		e := calendarEvent{ID: k.software + "/" + k.release + "/" + k.until, Layer: "software", Title: clip(r.name()+": last day of support", 200),
			AllDay: true, Start: r.Until, End: until.AddDate(0, 0, 1).Format(day)}
		var names []string
		for _, u := range r.units {
			names = append(names, cmp.Or(u.Title, environmentName(u.Ref)))
		}
		slices.Sort(names)
		if n := len(names); n > calendarNamed {
			names = append(names[:calendarNamed], strconv.Itoa(n-calendarNamed)+" more")
		}
		text := "In " + strings.Join(names, ", ") + "."
		if r.MoveTo != "" {
			text += "\nMove to " + r.MoveTo + "."
		}
		if r.Company != nil {
			text += "\n" + r.Company.Reason
		}
		e.Description = clip(text, 1000)
		if len(r.units) == 1 {
			e.Entity = r.units[0].Ref
		}
		if mount != "" {
			e.Link = mount + "/?" + url.Values{"show": {showEntities}, "software": {k.software}, "release": {k.release}}.Encode()
		}
		out = append(out, e)
	}
	slices.SortStableFunc(out, func(a, b calendarEvent) int {
		return cmp.Or(strings.Compare(a.Start, b.Start), strings.Compare(a.ID, b.ID))
	})
	return out
}
