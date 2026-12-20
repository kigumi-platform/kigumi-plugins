package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/identity"
	"kigumi.sadman.xyz/kigumi/spec/schedule"
)

// The hub is a calendar-source.v1 provider: when groups' notifications are
// held back or sent by the time, from their NotificationPolicies, never
// the notifications themselves. Two layers, both off unless a person turns
// them on:
//
//   - mutes: each mute's schedules, and each route's mutedDuring;
//   - routes: each route's activeDuring, when it sends.
//
// Routes and mutes always in force are no events. It answers as the
// viewer: the policies and schedules the catalog lets them read.

const (
	calendarCapability = "calendar-source.v1"
	calendarEventsPath = "/_kigumi/cap/" + calendarCapability + "/events"
	// calendarMaxRange and calendarMaxEvents are the contract's.
	calendarMaxRange  = 366 * 24 * time.Hour
	calendarMaxEvents = 5000
	calendarMaxAge    = "max-age=30"
	layerMutes        = "mutes"
	layerRoutes       = "routes"
)

// entityRefRE is an entity ref in full form.
var entityRefRE = regexp.MustCompile(`^[a-z][a-z0-9.-]{0,252}:[A-Za-z0-9._-]{1,63}/[A-Za-z0-9._-]{1,253}$`)

type calendarLayer struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Color       string `json:"color"`
	Default     string `json:"default"`
}

type calendarEvent struct {
	ID          string `json:"id"`
	Layer       string `json:"layer"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	AllDay      bool   `json:"allDay"`
	Start       string `json:"start"`
	End         string `json:"end"`
	Entity      string `json:"entity"`
	Owner       string `json:"owner"`

	at time.Time // Start, for ordering
}

var calendarLayers = []calendarLayer{
	{ID: layerMutes, Title: "Notification mutes", Color: "gray", Default: "off",
		Description: "When groups' notification policies hold notifications back; required topics still get through"},
	{ID: layerRoutes, Title: "Notification routes", Color: "purple", Default: "off",
		Description: "When groups' notification policies send to a channel only at certain times"},
}

// handleCalendarEvents answers calendar-source.v1's events.
func (s *server) handleCalendarEvents(w http.ResponseWriter, r *http.Request) {
	raw := r.Header.Get(identity.Header)
	if _, err := s.verifier.Verify(r.Context(), raw); err != nil {
		if errors.Is(err, identity.ErrUnavailable) {
			writeError(w, http.StatusServiceUnavailable, "unavailable", "cannot check who is asking now; try again shortly")
			return
		}
		writeError(w, http.StatusUnauthorized, "unauthenticated", "invalid identity")
		return
	}
	q := r.URL.Query()
	from, err := time.Parse(time.RFC3339, q.Get("from"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_range", "from must be an RFC 3339 time with its offset, such as 2027-01-01T00:00:00+09:00")
		return
	}
	to, err := time.Parse(time.RFC3339, q.Get("to"))
	switch {
	case err != nil:
		writeError(w, http.StatusBadRequest, "bad_range", "to must be an RFC 3339 time with its offset, such as 2027-02-01T00:00:00+09:00")
		return
	case !to.After(from):
		writeError(w, http.StatusBadRequest, "bad_range", "to must be after from")
		return
	case to.Sub(from) > calendarMaxRange:
		writeError(w, http.StatusBadRequest, "bad_range", "at most 366 days")
		return
	}
	entity := q.Get("entity")
	if entity != "" && !entityRefRE.MatchString(entity) {
		writeError(w, http.StatusBadRequest, "bad_entity", "entity must be an entity ref in full form, such as group:default/platform")
		return
	}
	ps, pComplete, err := s.fetchPolicies(r.Context(), raw)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "source_unavailable", "the catalog is unavailable right now, so notification policies can't be read")
		return
	}
	scheds, sComplete, err := s.fetchSchedulesAs(r.Context(), raw)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "source_unavailable", "the catalog is unavailable right now, so schedules can't be read")
		return
	}
	events := policyEvents(ps, scheds, from, to, entity)
	complete := pComplete && sComplete
	if len(events) > calendarMaxEvents {
		events, complete = events[:calendarMaxEvents], false
	}
	w.Header().Set("Cache-Control", calendarMaxAge)
	writeJSON(w, http.StatusOK, map[string]any{"layers": calendarLayers, "events": events, "complete": complete})
}

// policyEvents answers when ps hold back or send by the time in [from,
// to), about entity: the group, the policy or a schedule it names; all
// when entity is empty. In order of start.
func policyEvents(ps []*policy, scheds map[string]scheduleEntry, from, to time.Time, entity string) []calendarEvent {
	slices.SortFunc(ps, func(a, b *policy) int { return strings.Compare(a.Group, b.Group) })
	out := []calendarEvent{}
	for pi, p := range ps {
		group := refName(p.Group)
		// add adds an event for each time a schedule of refs is active.
		add := func(layer, what string, i int, refs []string, title, description string) {
			for j, ref := range refs {
				e, ok := scheds[ref]
				if !ok || e.err != nil || (entity != "" && entity != p.Group && entity != p.Ref && entity != ref) {
					continue
				}
				for _, sp := range e.s.DaySpans(from, to) {
					ev := calendarEvent{Layer: layer, Title: title, Description: description, AllDay: sp.AllDay, Entity: p.Group, Owner: p.Group, at: sp.Start}
					if sp.AllDay {
						ev.Start, ev.End = sp.Start.Format(time.DateOnly), sp.End.Format(time.DateOnly)
					} else {
						ev.Start, ev.End = sp.Start.Format(time.RFC3339), sp.End.Format(time.RFC3339)
					}
					ev.ID = fmt.Sprintf("%d.%s.%d.%d@%s", pi, what, i, j, ev.Start)
					out = append(out, ev)
				}
			}
		}
		for i, m := range p.Mute {
			add(layerMutes, "mute", i, m.During, clip(group+": notifications muted", 200),
				describe(m.Comment, "Holds back "+matching(m.Match), "Required topics still get through."))
		}
		for i, rt := range p.Routes {
			to := routeTitle(rt.To)
			add(layerRoutes, "route", i, rt.ActiveDuring, clip(group+": sends to "+to, 200),
				describe("Sends "+filterText(rt.MinSeverity, rt.Topics, rt.Match)+" to "+to+" only at these times."))
			add(layerMutes, "routemute", i, rt.MutedDuring, clip(group+": "+to+" muted", 200),
				describe("Holds back what goes to "+to+".", "Required topics still get through."))
		}
	}
	slices.SortStableFunc(out, func(a, b calendarEvent) int { return cmp.Or(a.at.Compare(b.at), strings.Compare(a.ID, b.ID)) })
	return out
}

// routeTitle names a route's destination: the group's email, or the
// destination of "<channel>/<destination>".
func routeTitle(to string) string {
	if to == routeEmail {
		return "the group's email"
	}
	return to
}

// matching says what matchers match: everything without any.
func matching(ms []matcher) string {
	if len(ms) == 0 {
		return "everything the group takes."
	}
	parts := make([]string, len(ms))
	for i, m := range ms {
		parts[i] = m.Name + " " + m.Op + " " + m.Value
	}
	return "what matches " + strings.Join(parts, ", ") + "."
}

// filterText says what a route's filter lets through.
func filterText(min string, topics []string, ms []matcher) string {
	var parts []string
	if min != "" {
		parts = append(parts, min+" and above")
	}
	if len(topics) > 0 {
		parts = append(parts, "topics "+strings.Join(topics, ", "))
	}
	if len(ms) > 0 {
		parts = append(parts, strings.TrimSuffix(strings.TrimPrefix(matching(ms), "what "), "."))
	}
	if len(parts) == 0 {
		return "what the group takes"
	}
	return strings.Join(parts, "; ")
}

// describe joins lines, cut to the contract's 1000 characters.
func describe(lines ...string) string {
	return clip(strings.Join(slices.DeleteFunc(lines, func(l string) bool { return l == "" }), "\n"), 1000)
}

// clip cuts s to n characters.
func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

// fetchSchedulesAs reads the Schedules the person whose identity raw is
// may read; raw "" reads all, as the plugin. Also whether the catalog's
// answer is complete.
func (s *server) fetchSchedulesAs(ctx context.Context, raw string) (map[string]scheduleEntry, bool, error) {
	out := map[string]scheduleEntry{}
	complete, err := s.catalog.List(ctx, catalog.Query{Kind: scheduleKind}, raw, func(b json.RawMessage) {
		var e struct {
			Metadata struct {
				Name      string `json:"name"`
				Namespace string `json:"namespace"`
			} `json:"metadata"`
			Spec map[string]any `json:"spec"`
		}
		if json.Unmarshal(b, &e) != nil {
			return
		}
		ref := scheduleKind + ":" + e.Metadata.Namespace + "/" + e.Metadata.Name
		sc, err := schedule.Parse(e.Spec)
		if err != nil {
			err = fmt.Errorf("schedule %s cannot be used: %v", ref, err)
		}
		out[ref] = scheduleEntry{sc, err}
	})
	if errors.Is(err, catalog.ErrNoCatalog) {
		return out, true, nil // nothing to route by
	}
	return out, complete, err
}
