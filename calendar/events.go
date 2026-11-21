package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
)

const (
	// maxRange is the longest range asked for, as calendar-source.v1 has it.
	maxRange = 366 * 24 * time.Hour
	// maxEvents is the most events one source answers.
	maxEvents     = 5000
	maxLayers     = 100
	maxLayerTitle = 64
	maxLayerDesc  = 256
	maxTitle      = 200
	maxDesc       = 1000
	maxID         = 256
	maxRef        = 512
	dateLayout    = "2006-01-02"
)

// entityRefRE is an entity ref in full form, kindref:namespace/name.
var entityRefRE = regexp.MustCompile(`^[a-z][a-z0-9.-]{0,252}:[A-Za-z0-9._-]{1,63}/[A-Za-z0-9._-]{1,253}$`)

// linkRE is a path on this site, never //host.
var linkRE = regexp.MustCompile(`^/[^/\\]`)

// layer is a group of events, as calendar-source.v1 answers it.
type layer struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	Color       string `json:"color,omitempty"`
	Default     string `json:"default,omitempty"` // "on" or "off"
}

// event is a time something happens, as calendar-source.v1 answers it.
type event struct {
	ID          string `json:"id"`
	Layer       string `json:"layer"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	AllDay      bool   `json:"allDay"`
	Start       string `json:"start"`
	End         string `json:"end"`
	Entity      string `json:"entity,omitempty"`
	Owner       string `json:"owner,omitempty"`
	Link        string `json:"link,omitempty"`

	at time.Time // Start, for ordering
}

// answer is a source's layers and events.
type answer struct {
	Layers   []layer `json:"layers"`
	Events   []event `json:"events"`
	Complete bool    `json:"complete"`
}

// window is the range asked for, [from, to).
type window struct{ from, to time.Time }

var errBadRange = errors.New("bad range")

// parseWindow reads from and to, RFC 3339 times, to after from and at most
// maxRange later.
func parseWindow(from, to string) (window, error) {
	f, err := time.Parse(time.RFC3339, from)
	if err != nil {
		return window{}, fmt.Errorf("%w: from must be an RFC 3339 time with its offset, such as 2027-01-01T00:00:00+09:00", errBadRange)
	}
	t, err := time.Parse(time.RFC3339, to)
	if err != nil {
		return window{}, fmt.Errorf("%w: to must be an RFC 3339 time with its offset, such as 2027-02-01T00:00:00+09:00", errBadRange)
	}
	switch {
	case !t.After(f):
		return window{}, fmt.Errorf("%w: to must be after from", errBadRange)
	case t.Sub(f) > maxRange:
		return window{}, fmt.Errorf("%w: at most 366 days", errBadRange)
	}
	return window{f, t}, nil
}

// times reads e's start and end: dates for whole days, else times with
// their offsets; end after start.
func (e *event) times() (start, end time.Time, err error) {
	layout := time.RFC3339
	if e.AllDay {
		layout = dateLayout
	}
	if start, err = time.Parse(layout, e.Start); err != nil {
		return start, end, fmt.Errorf("start %q is not a %s", e.Start, kindOfTime(e.AllDay))
	}
	if end, err = time.Parse(layout, e.End); err != nil {
		return start, end, fmt.Errorf("end %q is not a %s", e.End, kindOfTime(e.AllDay))
	}
	if !end.After(start) {
		return start, end, errors.New("ends before it starts")
	}
	return start, end, nil
}

func kindOfTime(allDay bool) string {
	if allDay {
		return "date, YYYY-MM-DD"
	}
	return "RFC 3339 time"
}

// overlaps reports whether [start, end) overlaps w. Dates have no zone,
// so a whole day counts when it overlaps w anywhere on earth: at most 14
// hours ahead of UTC and 12 behind.
func (w window) overlaps(start, end time.Time, allDay bool) bool {
	if allDay {
		return end.Add(12*time.Hour).After(w.from) && start.Add(-14*time.Hour).Before(w.to)
	}
	return end.After(w.from) && start.Before(w.to)
}

// check cleans a provider's answer for w: it drops what calendar-source.v1
// does not allow, so a provider at fault cannot break the page, and says
// how much it dropped. Events come out in order of start, at most
// maxEvents.
func (a *answer) check(w window) (dropped []string) {
	known := map[string]bool{}
	layers := a.Layers[:0]
	for _, l := range a.Layers {
		l.Title = clean(l.Title, maxLayerTitle)
		switch {
		case !layerIDRE.MatchString(l.ID):
			dropped = append(dropped, fmt.Sprintf("layer %q: not a layer id", l.ID))
			continue
		case known[l.ID]:
			dropped = append(dropped, fmt.Sprintf("layer %q: listed twice", l.ID))
			continue
		case l.Title == "":
			l.Title = l.ID
		}
		if len(layers) == maxLayers {
			dropped = append(dropped, fmt.Sprintf("more than %d layers", maxLayers))
			break
		}
		l.Description = clean(l.Description, maxLayerDesc)
		if !slices.Contains(colors, l.Color) {
			l.Color = ""
		}
		known[l.ID] = true
		layers = append(layers, l)
	}
	a.Layers = layers
	events := a.Events[:0]
	bad := 0
	for _, e := range a.Events {
		start, end, err := e.times()
		e.Title = clean(e.Title, maxTitle)
		switch {
		case !known[e.Layer], err != nil, e.Title == "", e.ID == "", len(e.ID) > maxID:
			bad++
			continue
		case !w.overlaps(start, end, e.AllDay):
			continue
		}
		e.Description = clean(e.Description, maxDesc)
		if len(e.Entity) > maxRef || !entityRefRE.MatchString(e.Entity) {
			e.Entity = ""
		}
		if len(e.Owner) > maxRef || !entityRefRE.MatchString(e.Owner) {
			e.Owner = ""
		}
		if len(e.Link) > maxRef || !linkRE.MatchString(e.Link) {
			e.Link = ""
		}
		e.at = start
		events = append(events, e)
	}
	if bad > 0 {
		dropped = append(dropped, fmt.Sprintf("%d events: no layer of the answer's, no id or title, or bad times", bad))
	}
	sortEvents(events)
	if len(events) > maxEvents {
		dropped = append(dropped, fmt.Sprintf("more than %d events", maxEvents))
		events, a.Complete = events[:maxEvents], false
	}
	a.Events = events
	return dropped
}

func sortEvents(es []event) {
	slices.SortStableFunc(es, func(a, b event) int {
		return cmp.Or(a.at.Compare(b.at), strings.Compare(a.ID, b.ID))
	})
}

// clean drops control characters and spaces at either end, and cuts s to
// n runes.
func clean(s string, n int) string {
	s = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s))
	if r := []rune(s); len(r) > n {
		s = strings.TrimSpace(string(r[:n]))
	}
	return s
}

// decodeAnswer reads a provider's answer.
func decodeAnswer(b []byte) (*answer, error) {
	var a answer
	if err := json.Unmarshal(b, &a); err != nil {
		return nil, fmt.Errorf("not a calendar-source.v1 answer: %v", err)
	}
	return &a, nil
}
