package main

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/emersion/go-ical"
	"github.com/teambition/rrule-go"
)

//go:generate go run windowszones_gen.go

// zones finds the zone a TZID names, as calendars write them, the way
// Python's icalendar and Mozilla's ical.js do: an IANA name; a Windows ID
// or display name, as Exchange and Outlook write, by CLDR's table; an IANA
// name behind a prefix, such as /mozilla.org/20050126_1/Europe/Berlin; else
// the calendar's own VTIMEZONE (RFC 5545 requires one for each TZID), by
// its X-LIC-LOCATION or else its rules, summer time included. Abbreviations
// such as JST are not guessed: many name several zones, and the feed's
// VTIMEZONE says what it means by one.
type zones struct {
	defs  map[string]*ical.Component // the calendar's VTIMEZONEs, by TZID
	found map[string]*time.Location
}

func newZones(cal *ical.Calendar) *zones {
	z := &zones{defs: map[string]*ical.Component{}, found: map[string]*time.Location{}}
	for _, c := range cal.Children {
		if c.Name != ical.CompTimezone {
			continue
		}
		if id, err := c.Props.Text(ical.PropTimezoneID); err == nil && id != "" {
			z.defs[id] = c
		}
	}
	return z
}

// dateTime reads a date or time property, a time with a TZID in that zone.
func (z *zones) dateTime(p *ical.Prop, loc *time.Location) (time.Time, error) {
	// go-ical would load TZID itself, knowing IANA names only.
	one := *p
	one.Params = ical.Params{}
	for k, v := range p.Params {
		if k != ical.PropTimezoneID {
			one.Params[k] = v
		}
	}
	tzid := p.Params.Get(ical.PropTimezoneID)
	if tzid == "" || isDate(p) || strings.HasSuffix(p.Value, "Z") {
		return one.DateTime(loc)
	}
	zl, err := z.zone(tzid)
	if err != nil {
		return time.Time{}, err
	}
	return one.DateTime(zl)
}

func (z *zones) zone(tzid string) (*time.Location, error) {
	if l, ok := z.found[tzid]; ok {
		return l, nil
	}
	l := z.find(tzid)
	if l == nil {
		return nil, fmt.Errorf("unknown time zone %q", tzid)
	}
	z.found[tzid] = l
	return l, nil
}

func (z *zones) find(tzid string) *time.Location {
	name := strings.Trim(strings.TrimSpace(tzid), `"`)
	if l := iana(name); l != nil {
		return l
	}
	if l := iana(windowsZones[name]); l != nil {
		return l
	}
	// An IANA name after a prefix: the longest last parts that are one.
	parts := strings.Split(strings.Trim(name, "/"), "/")
	for i := 1; i < len(parts)-1; i++ {
		if l := iana(strings.Join(parts[i:], "/")); l != nil {
			return l
		}
	}
	if def := z.defs[tzid]; def != nil {
		if loc, err := def.Props.Text("X-LIC-LOCATION"); err == nil {
			if l := iana(loc); l != nil {
				return l
			}
		}
		return ruleZone(name, def)
	}
	return nil
}

// iana loads an IANA zone by name; never Local, which is the host's.
func iana(name string) *time.Location {
	if name == "" || name == "Local" {
		return nil
	}
	l, err := time.LoadLocation(name)
	if err != nil {
		return nil
	}
	return l
}

// ruleZone builds the zone a VTIMEZONE defines: each STANDARD and
// DAYLIGHT onset, from its DTSTART, RRULE and RDATE, written in the offset
// it changes from, up to 2037, as a TZif zone (RFC 8536) for Go to load.
// nil when it defines no onset or cannot be read.
func ruleZone(name string, def *ical.Component) *time.Location {
	type onset struct {
		at     int64 // Unix seconds
		from   int
		offset int
		dst    bool
		abbr   string
	}
	var onsets []onset
	for _, c := range def.Children {
		if c.Name != "STANDARD" && c.Name != "DAYLIGHT" {
			continue
		}
		from, ok1 := propOffset(c, "TZOFFSETFROM")
		to, ok2 := propOffset(c, "TZOFFSETTO")
		start := c.Props.Get(ical.PropDateTimeStart)
		if !ok1 || !ok2 || start == nil {
			return nil
		}
		// Local times, as if in UTC; each is from offset from.
		walls, err := onsetTimes(c, start, from)
		if err != nil {
			return nil
		}
		abbr, _ := c.Props.Text("TZNAME")
		if !abbrRE.MatchString(abbr) {
			abbr = ""
		}
		for _, w := range walls {
			onsets = append(onsets, onset{w.Unix() - int64(from), from, to, c.Name == "DAYLIGHT", abbr})
		}
	}
	if len(onsets) == 0 {
		return nil
	}
	slices.SortFunc(onsets, func(a, b onset) int { return cmp.Compare(a.at, b.at) })
	// Zone types, the first the one before any onset: what the first onset
	// changes from, which Go takes for times before it.
	type ztype struct {
		offset int
		dst    bool
		abbr   string
	}
	types := []ztype{{onsets[0].from, !onsets[0].dst, ""}}
	// Type 0 is used by no onset, so Go takes it for times before them.
	index := func(t ztype) byte {
		if i := slices.Index(types[1:], t); i >= 0 {
			return byte(i + 1)
		}
		types = append(types, t)
		return byte(len(types) - 1)
	}
	var times []int32
	var idx []byte
	for _, o := range onsets {
		if o.at < math.MinInt32 || o.at > math.MaxInt32 || len(types) > 250 {
			continue
		}
		times = append(times, int32(o.at))
		idx = append(idx, index(ztype{o.offset, o.dst, o.abbr}))
	}
	// Abbreviations, indexed by a byte: past that, a type has none.
	chars := []byte{0}
	abbrAt := map[string]byte{"": 0}
	for _, t := range types {
		if _, ok := abbrAt[t.abbr]; !ok && len(chars)+len(t.abbr) < 255 {
			abbrAt[t.abbr] = byte(len(chars))
			chars = append(append(chars, t.abbr...), 0)
		}
	}
	var b bytes.Buffer
	b.WriteString("TZif")
	b.Write(make([]byte, 16)) // version 1, padding
	for _, n := range []int{0, 0, 0, len(times), len(types), len(chars)} {
		binary.Write(&b, binary.BigEndian, uint32(n))
	}
	binary.Write(&b, binary.BigEndian, times)
	b.Write(idx)
	for _, t := range types {
		binary.Write(&b, binary.BigEndian, int32(t.offset))
		dst := byte(0)
		if t.dst {
			dst = 1
		}
		b.Write([]byte{dst, abbrAt[t.abbr]})
	}
	b.Write(chars)
	l, err := time.LoadLocationFromTZData(name, b.Bytes())
	if err != nil {
		return nil
	}
	return l
}

// abbrRE is what a zone abbreviation may be in TZif.
var abbrRE = regexp.MustCompile(`^[A-Za-z0-9+-]{1,16}$`)

// maxOnsets bounds the onsets of one STANDARD or DAYLIGHT rule.
const maxOnsets = 1000

// onsetsUntil is the last year onsets are read for: TZif version 1 counts
// in 32 bits, and the last zone type holds after.
var onsetsUntil = time.Date(2038, 1, 1, 0, 0, 0, 0, time.UTC)

// onsetTimes answers when a STANDARD or DAYLIGHT rule begins, as local
// times in UTC's clothing: its DTSTART, each time of its RRULE and each of
// its RDATEs. An UNTIL in UTC is moved into local time by from.
func onsetTimes(c *ical.Component, start *ical.Prop, from int) ([]time.Time, error) {
	t0, err := time.ParseInLocation("20060102T150405", start.Value, time.UTC)
	if err != nil {
		return nil, err
	}
	out := []time.Time{t0} // the first onset, whatever the rule says (RFC 5545 3.8.5.3)
	if p := c.Props.Get(ical.PropRecurrenceRule); p != nil {
		opt, err := rrule.StrToROptionInLocation(p.Value, time.UTC)
		if err != nil {
			return nil, err
		}
		if !opt.Until.IsZero() && untilUTCRE.MatchString(p.Value) {
			opt.Until = opt.Until.Add(time.Duration(from) * time.Second)
		}
		// Outlook anchors rules in 1601, and rrule-go gives up long before
		// today from there: a yearly rule starts in 1902, where TZif's
		// times begin, instead, on the same day and time.
		opt.Dtstart = t0
		if opt.Freq == rrule.YEARLY && t0.Year() < 1902 {
			opt.Dtstart = t0.AddDate(1902-t0.Year(), 0, 0)
		}
		r, err := rrule.NewRRule(*opt)
		if err != nil {
			return nil, err
		}
		next := r.Iterator()
		for t, ok := next(); ok && t.Before(onsetsUntil) && len(out) < maxOnsets; t, ok = next() {
			out = append(out, t)
		}
	}
	for _, p := range c.Props.Values(ical.PropRecurrenceDates) {
		for _, v := range strings.Split(p.Value, ",") {
			t, err := time.ParseInLocation("20060102T150405", strings.TrimSpace(v), time.UTC)
			if err != nil {
				return nil, err
			}
			out = append(out, t)
		}
	}
	return out, nil
}

// untilUTCRE matches an RRULE whose UNTIL is a time in UTC.
var untilUTCRE = regexp.MustCompile(`(?i)(^|;)UNTIL=\d{8}T\d{6}Z(;|$)`)

func propOffset(c *ical.Component, name string) (int, bool) {
	p := c.Props.Get(name)
	if p == nil {
		return 0, false
	}
	return utcOffset(p.Value)
}

// utcOffset reads an RFC 5545 UTC-OFFSET, such as +0900 or -053000, in
// seconds.
func utcOffset(v string) (int, bool) {
	if len(v) != 5 && len(v) != 7 || v[0] != '+' && v[0] != '-' {
		return 0, false
	}
	var h, m, s int
	if _, err := fmt.Sscanf(v[1:5], "%02d%02d", &h, &m); err != nil || h > 23 || m > 59 {
		return 0, false
	}
	if len(v) == 7 {
		if _, err := fmt.Sscanf(v[5:], "%02d", &s); err != nil || s > 59 {
			return 0, false
		}
	}
	o := h*3600 + m*60 + s
	if v[0] == '-' {
		o = -o
	}
	return o, true
}
