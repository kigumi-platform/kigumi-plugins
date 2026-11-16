package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-ical"
)

var tokyo = mustZone("Asia/Tokyo")

func mustZone(name string) *time.Location {
	loc, err := time.LoadLocation(name)
	if err != nil {
		panic(err)
	}
	return loc
}

// calendar decodes the VEVENTs in events, in a calendar.
func calendar(t *testing.T, events ...string) *ical.Calendar {
	t.Helper()
	src := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//test//EN\r\n"
	for _, e := range events {
		src += "BEGIN:VEVENT\r\n" + strings.ReplaceAll(strings.TrimSpace(e), "\n", "\r\n") + "\r\nEND:VEVENT\r\n"
	}
	src += "END:VCALENDAR\r\n"
	cal, err := ical.NewDecoder(strings.NewReader(src)).Decode()
	if err != nil {
		t.Fatalf("%v\n%s", err, src)
	}
	return cal
}

// show writes periods as "start/end title", for comparing.
func show(ps []period) string {
	var out []string
	for _, p := range ps {
		v := p.Start
		if p.End != "" {
			v += "/" + p.End
		}
		if p.Title != "" {
			v += " " + p.Title
		}
		out = append(out, v)
	}
	return strings.Join(out, "\n")
}

func day(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, tokyo) }

func TestPeriods(t *testing.T) {
	from, to := day(2027, 1, 1), day(2027, 7, 1)
	for _, c := range []struct {
		name   string
		events []string
		want   []string
		probs  []string
	}{
		{"all-day events: one day, several days, an end the same day, none", []string{
			"UID:a\nSUMMARY:New Year's Day\nDTSTART;VALUE=DATE:20270101\nDTEND;VALUE=DATE:20270102",
			"UID:b\nSUMMARY:Golden Week\nDTSTART;VALUE=DATE:20270503\nDTEND;VALUE=DATE:20270506",
			"UID:c\nSUMMARY:Same day\nDTSTART;VALUE=DATE:20270201\nDTEND;VALUE=DATE:20270201",
			"UID:d\nSUMMARY:No end\nDTSTART;VALUE=DATE:20270301",
			"UID:e\nSUMMARY:Two days\nDTSTART;VALUE=DATE:20270310\nDURATION:P2D",
		}, []string{
			"2027-01-01 New Year's Day", "2027-02-01 Same day", "2027-03-01 No end",
			"2027-03-10/2027-03-11 Two days", "2027-05-03/2027-05-05 Golden Week",
		}, nil},
		{"times: in a zone, in UTC, without a zone (the feed's), a duration; an instant is none", []string{
			"UID:a\nSUMMARY:NY\nDTSTART;TZID=America/New_York:20270115T090000\nDTEND;TZID=America/New_York:20270115T100000",
			"UID:b\nSUMMARY:UTC\nDTSTART:20270116T000000Z\nDTEND:20270116T013000Z",
			"UID:c\nSUMMARY:Floating\nDTSTART:20270117T220000\nDTEND:20270118T020000",
			"UID:d\nSUMMARY:Lasts\nDTSTART:20270119T100000Z\nDURATION:PT45M",
			"UID:e\nSUMMARY:Instant\nDTSTART:20270120T100000Z",
		}, []string{
			"2027-01-15T09:00:00-05:00/2027-01-15T10:00:00-05:00 NY",
			"2027-01-16T00:00:00Z/2027-01-16T01:30:00Z UTC",
			"2027-01-17T22:00:00+09:00/2027-01-18T02:00:00+09:00 Floating",
			"2027-01-19T10:00:00Z/2027-01-19T10:45:00Z Lasts",
		}, nil},
		{"a weekly event: exceptions listed together, a time moved, a time cancelled, a cancelled event", []string{
			"UID:w\nSUMMARY:Standup\nDTSTART;TZID=Asia/Tokyo:20270104T090000\nDTEND;TZID=Asia/Tokyo:20270104T091500\nRRULE:FREQ=WEEKLY;COUNT=6\nEXDATE;TZID=Asia/Tokyo:20270111T090000,20270118T090000",
			"UID:w\nSUMMARY:Standup (moved)\nRECURRENCE-ID;TZID=Asia/Tokyo:20270125T090000\nDTSTART;TZID=Asia/Tokyo:20270126T100000\nDTEND;TZID=Asia/Tokyo:20270126T101500",
			"UID:w\nSTATUS:CANCELLED\nRECURRENCE-ID;TZID=Asia/Tokyo:20270201T090000\nDTSTART;TZID=Asia/Tokyo:20270201T090000\nDTEND;TZID=Asia/Tokyo:20270201T091500",
			"UID:x\nSUMMARY:Called off\nSTATUS:CANCELLED\nDTSTART:20270105T000000Z\nDTEND:20270105T010000Z",
			"UID:w\nSUMMARY:Standup (moved, rule copied)\nRECURRENCE-ID;TZID=Asia/Tokyo:20270208T090000\nDTSTART;TZID=Asia/Tokyo:20270208T080000\nDTEND;TZID=Asia/Tokyo:20270208T081500\nRRULE:FREQ=WEEKLY;COUNT=6",
		}, []string{
			"2027-01-04T09:00:00+09:00/2027-01-04T09:15:00+09:00 Standup",
			"2027-01-26T10:00:00+09:00/2027-01-26T10:15:00+09:00 Standup (moved)",
			"2027-02-08T08:00:00+09:00/2027-02-08T08:15:00+09:00 Standup (moved, rule copied)",
		}, nil},
		{"the same event twice is one period; a date excepts a timed event's time that day", []string{
			"UID:a\nSUMMARY:Twice\nDTSTART:20270301T010000Z\nDTEND:20270301T020000Z",
			"UID:a\nSUMMARY:Twice\nDTSTART:20270301T010000Z\nDTEND:20270301T020000Z",
			"UID:b\nSUMMARY:Daily\nDTSTART;TZID=Asia/Tokyo:20270310T090000\nDTEND;TZID=Asia/Tokyo:20270310T100000\nRRULE:FREQ=DAILY;COUNT=3\nEXDATE;VALUE=DATE:20270311",
		}, []string{
			"2027-03-01T01:00:00Z/2027-03-01T02:00:00Z Twice",
			"2027-03-10T09:00:00+09:00/2027-03-10T10:00:00+09:00 Daily",
			"2027-03-12T09:00:00+09:00/2027-03-12T10:00:00+09:00 Daily",
		}, nil},
		{"a recurring event keeps its time of day across summer time", []string{
			"UID:s\nSUMMARY:Sync\nDTSTART;TZID=Europe/Stockholm:20270322T090000\nDTEND;TZID=Europe/Stockholm:20270322T100000\nRRULE:FREQ=WEEKLY;UNTIL=20270405T235959Z",
		}, []string{
			"2027-03-22T09:00:00+01:00/2027-03-22T10:00:00+01:00 Sync",
			"2027-03-29T09:00:00+02:00/2027-03-29T10:00:00+02:00 Sync",
			"2027-04-05T09:00:00+02:00/2027-04-05T10:00:00+02:00 Sync",
		}, nil},
		{"a yearly all-day event, a date exception; extra dates", []string{
			"UID:y\nSUMMARY:Founding day\nDTSTART;VALUE=DATE:20200210\nRRULE:FREQ=YEARLY\nEXDATE;VALUE=DATE:20260210",
			"UID:r\nSUMMARY:Board\nDTSTART:20270301T010000Z\nDTEND:20270301T020000Z\nRDATE:20270401T010000Z,20270501T010000Z",
		}, []string{
			"2027-02-10 Founding day",
			"2027-03-01T01:00:00Z/2027-03-01T02:00:00Z Board",
			"2027-04-01T01:00:00Z/2027-04-01T02:00:00Z Board",
			"2027-05-01T01:00:00Z/2027-05-01T02:00:00Z Board",
		}, nil},
		{"only what overlaps the window: an event ending as it opens is out, one running into it in", []string{
			"UID:a\nSUMMARY:Before\nDTSTART;VALUE=DATE:20261231\nDTEND;VALUE=DATE:20270101",
			"UID:b\nSUMMARY:Into\nDTSTART;VALUE=DATE:20261230\nDTEND;VALUE=DATE:20270103",
			"UID:c\nSUMMARY:After\nDTSTART;VALUE=DATE:20270701",
			"UID:d\nSUMMARY:Monthly\nDTSTART;VALUE=DATE:20261201\nRRULE:FREQ=MONTHLY",
		}, []string{
			"2026-12-30/2027-01-02 Into",
			"2027-01-01 Monthly", "2027-02-01 Monthly", "2027-03-01 Monthly", "2027-04-01 Monthly", "2027-05-01 Monthly", "2027-06-01 Monthly",
		}, nil},
		{"what cannot be read is a problem, the rest is kept; titles are cleaned", []string{
			"UID:a\nSUMMARY:Nowhere\nDTSTART;TZID=Mars/Olympus:20270115T090000\nDTEND;TZID=Mars/Olympus:20270115T100000",
			"UID:b\nSUMMARY:No start\nDTEND:20270115T100000Z",
			"UID:c\nSUMMARY:Bad rule\nDTSTART:20270115T100000Z\nRRULE:FREQ=SOMETIMES",
			"UID:d\nSUMMARY:  Tab\\there  \nDTSTART;VALUE=DATE:20270120",
			"UID:e\nSUMMARY:Office\\, closed\\; back\\nMonday \\\\o/\nDTSTART;VALUE=DATE:20270121",
		}, []string{"2027-01-20 Tab\\there", "2027-01-21 Office, closed; back Monday \\o/"}, []string{
			`event "Nowhere": cannot read its start`, `event "No start": has no start (DTSTART)`, `event "Bad rule": cannot read when it recurs`,
		}},
	} {
		got, probs := periods(calendar(t, c.events...), tokyo, from, to)
		if show(got) != strings.Join(c.want, "\n") {
			t.Errorf("%s:\n got %s\nwant %s", c.name, show(got), strings.Join(c.want, "\n"))
		}
		if len(probs) != len(c.probs) {
			t.Errorf("%s: problems %q, want %q", c.name, probs, c.probs)
			continue
		}
		for i, p := range c.probs {
			if !strings.HasPrefix(probs[i], p) {
				t.Errorf("%s: problem %q, want %q", c.name, probs[i], p)
			}
		}
	}
}

func TestPeriodsBounded(t *testing.T) {
	// More events than a schedule holds: the first are kept.
	got, probs := periods(calendar(t, "UID:a\nSUMMARY:Daily\nDTSTART;VALUE=DATE:20270101\nRRULE:FREQ=DAILY"), tokyo, day(2027, 1, 1), day(2033, 1, 1))
	if len(got) != maxPeriods || got[0].Start != "2027-01-01" || len(probs) != 1 || !strings.Contains(probs[0], "more than a schedule holds") {
		t.Errorf("%d periods from %v, %q", len(got), got[0], probs)
	}
	// A rule that recurs without end, very often, stops.
	start := time.Now()
	got, probs = periods(calendar(t, "UID:b\nSUMMARY:Often\nDTSTART:20270101T000000Z\nDURATION:PT1S\nRRULE:FREQ=SECONDLY"), tokyo, day(2027, 1, 1), day(2028, 1, 1))
	if len(probs) == 0 || !strings.Contains(probs[0], fmt.Sprintf("more than %d times", maxOccurrences)) || len(got) != maxPeriods || time.Since(start) > 10*time.Second {
		t.Errorf("%d periods, %q, in %v", len(got), probs, time.Since(start))
	}
}

func TestClean(t *testing.T) {
	for in, want := range map[string]string{
		"  a\tb\x00c  ":          "a b c",
		strings.Repeat("é", 250): strings.Repeat("é", maxTitle),
	} {
		if got := clean(in, maxTitle); got != want {
			t.Errorf("clean(%q) = %q", in, got)
		}
	}
}

// TestWriteComponent checks that a calendar written back reads the same,
// parameters quoted where they must be, an event without DTSTAMP kept.
func TestWriteComponent(t *testing.T) {
	cal := calendar(t, "UID:a\nSUMMARY:Office\\, closed\nDTSTART;TZID=America/New_York:20270115T090000\nDTEND;TZID=America/New_York:20270115T100000\nATTENDEE;CN=\"Doe, J\":mailto:j@example.com")
	var b strings.Builder
	writeComponent(&b, cal.Component)
	if !strings.Contains(b.String(), `CN="Doe, J"`) {
		t.Errorf("parameter not quoted:\n%s", b.String())
	}
	again, err := ical.NewDecoder(strings.NewReader(b.String())).Decode()
	if err != nil {
		t.Fatalf("%v\n%s", err, b.String())
	}
	from, to := day(2027, 1, 1), day(2027, 2, 1)
	want, _ := periods(cal, tokyo, from, to)
	got, _ := periods(again, tokyo, from, to)
	if show(got) != show(want) || len(got) != 1 || got[0].Title != "Office, closed" {
		t.Errorf("got %s, want %s", show(got), show(want))
	}
}
