package main

import (
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/emersion/go-ical"
	"github.com/teambition/rrule-go"
)

const (
	// maxPeriods is the most a Schedule holds (its schema's periods.maxItems).
	maxPeriods = 2000
	// maxOccurrences bounds the expansion of one recurring event, so a rule
	// such as every minute for years cannot hold the plugin up.
	maxOccurrences = 100_000
	maxTitle       = 200
	dateLayout     = "2006-01-02"
	timeLayout     = "2006-01-02T15:04:05Z07:00"
)

// period is one Schedule period, as the kind writes it.
type period struct {
	Start string `json:"start"`
	End   string `json:"end,omitempty"`
	Title string `json:"title,omitempty"`

	at time.Time // Start, for ordering
}

// occurrence is one time an event happens: whole days from a date start,
// or [start, end) in time.
type occurrence struct {
	start, end time.Time
	allDay     bool
	title      string
}

// periods answers the events of cal that happen in [from, to) as Schedule
// periods, in order, each recurring event once per time it happens, and
// the problems of events it could not read. All-day events, and times
// without a zone, are in loc. Cancelled events, and times a recurring event
// does not happen, are left out; an event that moves one time of a
// recurring one (RECURRENCE-ID) replaces it.
func periods(cal *ical.Calendar, loc *time.Location, from, to time.Time) ([]period, []string) {
	var probs []string
	bad := func(e ical.Event, format string, a ...any) {
		what := "an event"
		if t := summary(e); t != "" {
			what = fmt.Sprintf("event %q", t)
		}
		probs = append(probs, what+": "+fmt.Sprintf(format, a...))
	}
	z := newZones(cal)
	events := cal.Events()
	// The times of recurring events that one of their own replaces.
	moved := map[string]map[string]bool{}
	for _, e := range events {
		rid := e.Props.Get(ical.PropRecurrenceID)
		if rid == nil {
			continue
		}
		t, err := z.dateTime(rid, loc)
		if err != nil {
			bad(e, "cannot read RECURRENCE-ID: %v", err)
			continue
		}
		uid := uidOf(e)
		if moved[uid] == nil {
			moved[uid] = map[string]bool{}
		}
		moved[uid][instanceKey(t, isDate(rid))] = true
	}
	var occs []occurrence
	for _, e := range events {
		if st, _ := e.Status(); st == ical.EventCancelled {
			continue
		}
		start := e.Props.Get(ical.PropDateTimeStart)
		if start == nil {
			bad(e, "has no start (DTSTART)")
			continue
		}
		allDay := isDate(start)
		// In its own zone: TZID's, UTC, or else loc, which a recurring
		// event keeps its time of day in.
		t0, err := z.dateTime(start, loc)
		if err != nil {
			bad(e, "cannot read its start: %v", err)
			continue
		}
		days, dur, err := length(z, e, allDay, t0, loc)
		if err != nil {
			bad(e, "cannot read its end: %v", err)
			continue
		}
		at := func(t time.Time) occurrence {
			o := occurrence{start: t, allDay: allDay, title: summary(e)}
			if allDay {
				o.end = t.AddDate(0, 0, days)
			} else {
				o.end = t.Add(dur)
			}
			return o
		}
		recurs := e.Props.Get(ical.PropRecurrenceRule) != nil || len(e.Props.Values(ical.PropRecurrenceDates)) > 0
		if !recurs || e.Props.Get(ical.PropRecurrenceID) != nil {
			if o := at(t0); o.end.After(from) && o.start.Before(to) {
				occs = append(occs, o)
			}
			continue
		}
		set, err := recurrence(z, e, t0, loc)
		if err != nil {
			bad(e, "cannot read when it recurs: %v", err)
			continue
		}
		skip := moved[uidOf(e)]
		next, n := set.Iterator(), 0
		for t, ok := next(); ok && t.Before(to); t, ok = next() {
			if n++; n > maxOccurrences {
				bad(e, "recurs more than %d times in the window; the rest are left out", maxOccurrences)
				break
			}
			if o := at(t); o.end.After(from) && !skip[instanceKey(t, allDay)] {
				occs = append(occs, o)
			}
		}
	}
	ps := make([]period, 0, len(occs))
	for _, o := range occs {
		if p, ok := toPeriod(o); ok {
			ps = append(ps, p)
		}
	}
	slices.SortFunc(ps, func(a, b period) int {
		if c := a.at.Compare(b.at); c != 0 {
			return c
		}
		return strings.Compare(a.End+"\x00"+a.Title, b.End+"\x00"+b.Title)
	})
	ps = slices.CompactFunc(ps, func(a, b period) bool { return a.Start == b.Start && a.End == b.End && a.Title == b.Title })
	if len(ps) > maxPeriods {
		probs = append(probs, fmt.Sprintf("has %d events in the window, more than a schedule holds; the %d after the first %d are left out: make daysBack or daysAhead smaller", len(ps), len(ps)-maxPeriods, maxPeriods))
		ps = ps[:maxPeriods]
	}
	return ps, probs
}

// length answers how long an event is: in days for an all-day one, else
// in time. Without DTEND or DURATION, an all-day event is one day and
// another an instant (RFC 5545 3.6.1).
func length(z *zones, e ical.Event, allDay bool, start time.Time, loc *time.Location) (int, time.Duration, error) {
	if end := e.Props.Get(ical.PropDateTimeEnd); end != nil {
		t, err := z.dateTime(end, loc)
		if err != nil {
			return 0, 0, err
		}
		if allDay {
			// Dates in the event's zone, whatever DTEND says, as calendars do.
			t = time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, start.Location())
			return max(1, int(t.Sub(start).Round(24*time.Hour)/(24*time.Hour))), 0, nil
		}
		return 0, t.Sub(start), nil
	}
	if p := e.Props.Get(ical.PropDuration); p != nil {
		d, err := p.Duration()
		if err != nil {
			return 0, 0, err
		}
		if allDay {
			return max(1, int(d.Round(24*time.Hour)/(24*time.Hour))), 0, nil
		}
		return 0, d, nil
	}
	if allDay {
		return 1, 0, nil
	}
	return 0, 0, nil
}

// recurrence answers when a recurring event happens, from its RRULE, RDATE
// and EXDATE, each of which may list several times.
func recurrence(z *zones, e ical.Event, start time.Time, loc *time.Location) (*rrule.Set, error) {
	set := &rrule.Set{}
	if p := e.Props.Get(ical.PropRecurrenceRule); p != nil {
		opt, err := rrule.StrToROptionInLocation(p.Value, start.Location())
		if err != nil {
			return nil, err
		}
		opt.Dtstart = start
		r, err := rrule.NewRRule(*opt)
		if err != nil {
			return nil, err
		}
		set.RRule(r)
	} else {
		set.RDate(start) // RDATE alone: the start is one of its times
	}
	set.DTStart(start)
	for _, name := range []string{ical.PropRecurrenceDates, ical.PropExceptionDates} {
		for _, p := range e.Props.Values(name) {
			for _, v := range strings.Split(p.Value, ",") {
				one := p
				one.Value = strings.TrimSpace(v)
				t, err := z.dateTime(&one, loc)
				if err != nil {
					return nil, fmt.Errorf("%s: %v", name, err)
				}
				t = t.In(start.Location())
				if isDate(&one) {
					t = time.Date(t.Year(), t.Month(), t.Day(), start.Hour(), start.Minute(), start.Second(), 0, start.Location())
				}
				if name == ical.PropRecurrenceDates {
					set.RDate(t)
				} else {
					set.ExDate(t)
				}
			}
		}
	}
	return set, nil
}

// toPeriod writes an occurrence as a period: dates for whole days, the
// last one included, as the Schedule kind reads them; else times with
// their offsets. An instant is no period.
func toPeriod(o occurrence) (period, bool) {
	if o.allDay {
		p := period{Start: o.start.Format(dateLayout), Title: o.title, at: o.start}
		if last := o.end.AddDate(0, 0, -1); last.After(o.start) {
			p.End = last.Format(dateLayout)
		}
		return p, true
	}
	if !o.end.After(o.start) {
		return period{}, false
	}
	return period{Start: o.start.Format(timeLayout), End: o.end.Format(timeLayout), Title: o.title, at: o.start}, true
}

func isDate(p *ical.Prop) bool {
	return p.ValueType() == ical.ValueDate || p.ValueType() == ical.ValueDefault && len(p.Value) == len("20060102")
}

// instanceKey names one time of a recurring event, as RECURRENCE-ID does.
func instanceKey(t time.Time, date bool) string {
	if date {
		return t.Format(dateLayout)
	}
	return t.UTC().Format(time.RFC3339)
}

func uidOf(e ical.Event) string {
	uid, _ := e.Props.Text(ical.PropUID)
	return uid
}

func summary(e ical.Event) string { return text(e.Props, ical.PropSummary, maxTitle) }

// calText answers a calendar's text property, cleaned to at most n runes.
func calText(cal *ical.Calendar, name string, n int) string { return text(cal.Props, name, n) }

// text answers a text property unescaped and cleaned to n runes. It reads
// what calendars write that RFC 5545 does not allow, as written: a comma
// not escaped is part of the text, and an escape it does not know is kept.
func text(props ical.Props, name string, n int) string {
	p := props.Get(name)
	if p == nil {
		return ""
	}
	return clean(textEscapes.Replace(p.Value), n)
}

// textEscapes undoes RFC 5545's escapes in a TEXT value (3.3.11).
var textEscapes = strings.NewReplacer(`\\`, `\`, `\,`, ",", `\;`, ";", `\n`, "\n", `\N`, "\n")

// clean drops control characters and spaces at either end, and cuts s to
// n runes, as titles are shown.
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
