package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-ical"
)

// withZones decodes a calendar of the VTIMEZONEs in defs.
func withZones(t *testing.T, defs ...string) *ical.Calendar {
	t.Helper()
	src := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//test//EN\r\n"
	for _, d := range defs {
		src += strings.ReplaceAll(strings.TrimSpace(d), "\n", "\r\n") + "\r\n"
	}
	src += "END:VCALENDAR\r\n"
	cal, err := ical.NewDecoder(strings.NewReader(src)).Decode()
	if err != nil {
		t.Fatalf("%v\n%s", err, src)
	}
	return cal
}

func TestZones(t *testing.T) {
	cal := withZones(t,
		"BEGIN:VTIMEZONE\nTZID:JST\nBEGIN:STANDARD\nDTSTART:19700101T000000\nTZOFFSETFROM:+0900\nTZOFFSETTO:+0900\nEND:STANDARD\nEND:VTIMEZONE",
		"BEGIN:VTIMEZONE\nTZID:India\nBEGIN:STANDARD\nDTSTART:19700101T000000\nTZOFFSETFROM:+053000\nTZOFFSETTO:+053000\nEND:STANDARD\nEND:VTIMEZONE",
		"BEGIN:VTIMEZONE\nTZID:Office time\nX-LIC-LOCATION:Europe/Stockholm\nBEGIN:STANDARD\nDTSTART:19701025T030000\nTZOFFSETFROM:+0200\nTZOFFSETTO:+0100\nEND:STANDARD\nBEGIN:DAYLIGHT\nDTSTART:19700329T020000\nTZOFFSETFROM:+0100\nTZOFFSETTO:+0200\nEND:DAYLIGHT\nEND:VTIMEZONE",
		"BEGIN:VTIMEZONE\nTZID:Custom summer\nBEGIN:STANDARD\nDTSTART:19701025T030000\nRRULE:FREQ=YEARLY;BYMONTH=10;BYDAY=-1SU\nTZOFFSETFROM:+0200\nTZOFFSETTO:+0100\nEND:STANDARD\nBEGIN:DAYLIGHT\nDTSTART:19700329T020000\nRRULE:FREQ=YEARLY;BYMONTH=3;BYDAY=-1SU\nTZOFFSETFROM:+0100\nTZOFFSETTO:+0200\nEND:DAYLIGHT\nEND:VTIMEZONE",
		"BEGIN:VTIMEZONE\nTZID:No onsets\nEND:VTIMEZONE",
		"BEGIN:VTIMEZONE\nTZID:Bad offset\nBEGIN:STANDARD\nDTSTART:19700101T000000\nTZOFFSETFROM:+0900\nTZOFFSETTO:9\nEND:STANDARD\nEND:VTIMEZONE",
		"BEGIN:VTIMEZONE\nTZID:Two offsets\nBEGIN:STANDARD\nDTSTART:19700101T000000\nTZOFFSETFROM:+0100\nTZOFFSETTO:+0100\nEND:STANDARD\nBEGIN:STANDARD\nDTSTART:19900101T000000\nTZOFFSETFROM:+0100\nTZOFFSETTO:+0200\nEND:STANDARD\nEND:VTIMEZONE",
	)
	z := newZones(cal)
	// January and July at noon local, as offsets: summer time shows.
	for tzid, want := range map[string]string{
		"Asia/Tokyo":                               "+09:00 +09:00",
		"Tokyo Standard Time":                      "+09:00 +09:00",
		"(UTC+09:00) Osaka, Sapporo, Tokyo":        "+09:00 +09:00",
		"W. Europe Standard Time":                  "+01:00 +02:00",
		"Eastern Standard Time":                    "-05:00 -04:00",
		"/mozilla.org/20050126_1/Europe/Berlin":    "+01:00 +02:00",
		"/citadel.org/20190914_1/America/New_York": "-05:00 -04:00",
		`"Asia/Seoul"`:                             "+09:00 +09:00",
		"JST":                                      "+09:00 +09:00",
		"India":                                    "+05:30 +05:30",
		"Office time":                              "+01:00 +02:00",
		"KST":                                      "",
		"Custom summer":                            "+01:00 +02:00",
		"Two offsets":                              "+02:00 +02:00",
		"No onsets":                                "",
		"Bad offset":                               "",
		"IST":                                      "",
		"Local":                                    "",
		"Nowhere/Special":                          "",
	} {
		var got []string
		var err error
		for _, v := range []string{"20270115T120000", "20270715T120000"} {
			p := ical.NewProp(ical.PropDateTimeStart)
			p.Value = v
			p.Params.Set(ical.PropTimezoneID, tzid)
			var tm time.Time
			if tm, err = z.dateTime(p, time.UTC); err != nil {
				break
			}
			if tm.Hour() != 12 {
				t.Errorf("%s: %v is not noon there", tzid, tm)
			}
			got = append(got, tm.Format("-07:00"))
		}
		switch {
		case want == "" && (err == nil || !strings.Contains(err.Error(), "unknown time zone")):
			t.Errorf("%s: %v %v, want unknown", tzid, got, err)
		case want != "" && (err != nil || strings.Join(got, " ") != want):
			t.Errorf("%s: %v %v, want %s", tzid, got, err, want)
		}
	}
	// A date, or a time in UTC, ignores TZID.
	p := ical.NewProp(ical.PropDateTimeStart)
	p.Value = "20270115T120000Z"
	p.Params.Set(ical.PropTimezoneID, "Nowhere/Special")
	if tm, err := z.dateTime(p, tokyo); err != nil || tm.Location() != time.UTC || tm.Hour() != 12 {
		t.Errorf("UTC: %v %v", tm, err)
	}
	p.Value = "20270115"
	p.SetValueType(ical.ValueDate)
	if tm, err := z.dateTime(p, tokyo); err != nil || tm.Location() != tokyo {
		t.Errorf("date: %v %v", tm, err)
	}
}

// TestZonesInEvents checks that events read the zones zones finds.
func TestZonesInEvents(t *testing.T) {
	cal := calendar(t,
		"UID:a\nSUMMARY:Exchange\nDTSTART;TZID=Tokyo Standard Time:20270115T090000\nDTEND;TZID=Tokyo Standard Time:20270115T100000",
		"UID:b\nSUMMARY:Weekly\nDTSTART;TZID=W. Europe Standard Time:20270322T090000\nDTEND;TZID=W. Europe Standard Time:20270322T100000\nRRULE:FREQ=WEEKLY;COUNT=3\nEXDATE;TZID=W. Europe Standard Time:20270329T090000",
	)
	got, probs := periods(cal, time.UTC, day(2027, 1, 1), day(2027, 6, 1))
	want := "2027-01-15T09:00:00+09:00/2027-01-15T10:00:00+09:00 Exchange\n" +
		"2027-03-22T09:00:00+01:00/2027-03-22T10:00:00+01:00 Weekly\n" +
		"2027-04-05T09:00:00+02:00/2027-04-05T10:00:00+02:00 Weekly"
	if show(got) != want || len(probs) != 0 {
		t.Errorf("got %s, %q\nwant %s", show(got), probs, want)
	}
}

// TestWindowsZones checks CLDR's table: every zone it names loads, and the
// Windows IDs and display names calendars use are in it.
func TestWindowsZones(t *testing.T) {
	if len(windowsZones) < 250 {
		t.Errorf("only %d names", len(windowsZones))
	}
	for name, zone := range windowsZones {
		if iana(zone) == nil {
			t.Errorf("%s: %s does not load", name, zone)
		}
	}
	for _, name := range []string{"Tokyo Standard Time", "(UTC+09:00) Osaka, Sapporo, Tokyo", "GMT Standard Time", "India Standard Time", "Pacific Standard Time"} {
		if windowsZones[name] == "" {
			t.Errorf("%s missing", name)
		}
	}
}

func TestUTCOffset(t *testing.T) {
	for v, want := range map[string]int{"+0900": 32400, "-0500": -18000, "+053000": 19800, "-000030": -30} {
		if got, ok := utcOffset(v); !ok || got != want {
			t.Errorf("%s: %d %v", v, got, ok)
		}
	}
	for _, v := range []string{"0900", "+09:00", "+2400", "+0960", "+090060", "+09", ""} {
		if _, ok := utcOffset(v); ok {
			t.Errorf("%s read", v)
		}
	}
}

// TestRuleZones checks zones built from VTIMEZONE rules against the IANA
// zones they copy, at noon on the first of every month.
func TestRuleZones(t *testing.T) {
	cal := withZones(t,
		// As Outlook writes US Eastern, under a name of its own.
		"BEGIN:VTIMEZONE\nTZID:Our Eastern\n"+
			"BEGIN:STANDARD\nDTSTART:16011104T020000\nRRULE:FREQ=YEARLY;BYDAY=1SU;BYMONTH=11\nTZOFFSETFROM:-0400\nTZOFFSETTO:-0500\nTZNAME:EST\nEND:STANDARD\n"+
			"BEGIN:DAYLIGHT\nDTSTART:16010311T020000\nRRULE:FREQ=YEARLY;BYDAY=2SU;BYMONTH=3\nTZOFFSETFROM:-0500\nTZOFFSETTO:-0400\nTZNAME:EDT\nEND:DAYLIGHT\nEND:VTIMEZONE",
		// Central Europe: summer time ended in September until 1995, then
		// in October; the old rule ends at an UNTIL in UTC.
		"BEGIN:VTIMEZONE\nTZID:Our Berlin\n"+
			"BEGIN:STANDARD\nDTSTART:19810927T030000\nRRULE:FREQ=YEARLY;BYMONTH=9;BYDAY=-1SU;UNTIL=19950924T010000Z\nTZOFFSETFROM:+0200\nTZOFFSETTO:+0100\nEND:STANDARD\n"+
			"BEGIN:STANDARD\nDTSTART:19961027T030000\nRRULE:FREQ=YEARLY;BYMONTH=10;BYDAY=-1SU\nTZOFFSETFROM:+0200\nTZOFFSETTO:+0100\nEND:STANDARD\n"+
			"BEGIN:DAYLIGHT\nDTSTART:19810329T020000\nRRULE:FREQ=YEARLY;BYMONTH=3;BYDAY=-1SU\nTZOFFSETFROM:+0100\nTZOFFSETTO:+0200\nEND:DAYLIGHT\nEND:VTIMEZONE",
		"BEGIN:VTIMEZONE\nTZID:Spelled out\n"+
			"BEGIN:STANDARD\nDTSTART:16011104T020000\nRRULE:FREQ=YEARLY;BYDAY=1SU;BYMONTH=11\nTZOFFSETFROM:-0400\nTZOFFSETTO:-0500\nTZNAME:Eastern Standard Time\nEND:STANDARD\n"+
			"BEGIN:DAYLIGHT\nDTSTART:16010311T020000\nRRULE:FREQ=YEARLY;BYDAY=2SU;BYMONTH=3\nTZOFFSETFROM:-0500\nTZOFFSETTO:-0400\nTZNAME:Eastern Daylight Time\nEND:DAYLIGHT\nEND:VTIMEZONE",
		// Summer time in the 1950s only, then a new standard offset.
		"BEGIN:VTIMEZONE\nTZID:Ended\n"+
			"BEGIN:DAYLIGHT\nDTSTART:19500326T020000\nRRULE:FREQ=YEARLY;BYMONTH=3;BYDAY=-1SU;UNTIL=19590329T010000Z\nTZOFFSETFROM:+0100\nTZOFFSETTO:+0200\nEND:DAYLIGHT\n"+
			"BEGIN:STANDARD\nDTSTART:19501001T030000\nRRULE:FREQ=YEARLY;BYMONTH=10;BYDAY=1SU;UNTIL=19591004T010000Z\nTZOFFSETFROM:+0200\nTZOFFSETTO:+0100\nEND:STANDARD\n"+
			"BEGIN:STANDARD\nDTSTART:19600101T000000\nTZOFFSETFROM:+0100\nTZOFFSETTO:+0300\nEND:STANDARD\nEND:VTIMEZONE",
		// Extra onsets as RDATE.
		"BEGIN:VTIMEZONE\nTZID:Dated\n"+
			"BEGIN:STANDARD\nDTSTART:20261101T020000\nRDATE:20271107T020000\nTZOFFSETFROM:-0400\nTZOFFSETTO:-0500\nEND:STANDARD\n"+
			"BEGIN:DAYLIGHT\nDTSTART:20270314T020000\nTZOFFSETFROM:-0500\nTZOFFSETTO:-0400\nEND:DAYLIGHT\nEND:VTIMEZONE",
	)
	z := newZones(cal)
	// Every hour, so each change is at its minute.
	for tzid, c := range map[string]struct {
		like     string
		from, to time.Time
	}{
		"Our Eastern": {"America/New_York", time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2028, 1, 1, 0, 0, 0, 0, time.UTC)},
		"Our Berlin":  {"Europe/Berlin", time.Date(1995, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(1997, 1, 1, 0, 0, 0, 0, time.UTC)},
	} {
		l, err := z.zone(tzid)
		if err != nil {
			t.Fatal(err)
		}
		like := iana(c.like)
		for at := c.from; at.Before(c.to); at = at.Add(30 * time.Minute) {
			_, got := at.In(l).Zone()
			if _, want := at.In(like).Zone(); got != want {
				t.Errorf("%s at %s: offset %d, want %d", tzid, at.Format(time.RFC3339), got, want)
				break
			}
		}
	}
	for tzid, c := range map[string]struct {
		like     string
		from, to int
	}{
		"Our Eastern": {"America/New_York", 2020, 2037},
		"Our Berlin":  {"Europe/Berlin", 1981, 2030},
		"Dated":       {"America/New_York", 2027, 2027},
	} {
		like := iana(c.like)
		for y := c.from; y <= c.to; y++ {
			for m := time.January; m <= time.December; m++ {
				p := ical.NewProp(ical.PropDateTimeStart)
				p.Value = time.Date(y, m, 1, 12, 0, 0, 0, time.UTC).Format("20060102T150405")
				p.Params.Set(ical.PropTimezoneID, tzid)
				got, err := z.dateTime(p, time.UTC)
				if err != nil {
					t.Fatalf("%s: %v", tzid, err)
				}
				if want := time.Date(y, m, 1, 12, 0, 0, 0, like); !got.Equal(want) {
					t.Errorf("%s %d-%02d: %s, want %s", tzid, y, m, got.Format(time.RFC3339), want.Format(time.RFC3339))
				}
			}
		}
	}
	// Abbreviations come from TZNAME, when they are abbreviations.
	if l, _ := z.zone("Our Eastern"); time.Date(2027, 7, 1, 0, 0, 0, 0, l).Format("MST") != "EDT" {
		t.Error("TZNAME not kept")
	}
	if l, err := z.zone("Spelled out"); err != nil || time.Date(2027, 7, 1, 0, 0, 0, 0, l).Format("MST -07:00") != "-0400 -04:00" {
		t.Errorf("a TZNAME that is no abbreviation: %v %v", l, err)
	}
	// Before the first onset is what it changes from.
	if l, _ := z.zone("Dated"); time.Date(2026, 7, 1, 12, 0, 0, 0, l).Format("-07:00") != "-04:00" {
		t.Error("before the first onset: not what it changes from")
	}
	if l, _ := z.zone("Our Berlin"); time.Date(1979, 7, 1, 12, 0, 0, 0, l).Format("-07:00") != "+01:00" {
		t.Error("before the first onset, a summer time one: not standard time")
	}
	// A rule that ended long ago still holds until it ends.
	l, err := z.zone("Ended")
	if err != nil {
		t.Fatal(err)
	}
	for at, want := range map[time.Time]int{
		time.Date(1955, 7, 1, 12, 0, 0, 0, time.UTC): 7200,
		time.Date(1955, 1, 1, 12, 0, 0, 0, time.UTC): 3600,
		time.Date(2027, 7, 1, 12, 0, 0, 0, time.UTC): 10800,
	} {
		if _, got := at.In(l).Zone(); got != want {
			t.Errorf("ended rule at %s: %d, want %d", at.Format(time.DateOnly), got, want)
		}
	}
}

// TestRuleZoneManyNames checks a zone with more abbreviations than TZif
// indexes: those past it have none, and the offsets are still right.
func TestRuleZoneManyNames(t *testing.T) {
	def := "BEGIN:VTIMEZONE\nTZID:Many\n"
	for i := range 40 {
		def += fmt.Sprintf("BEGIN:STANDARD\nDTSTART:%d0101T000000\nTZOFFSETFROM:+0000\nTZOFFSETTO:+%02d00\nTZNAME:LONGNAMENUMBER%02d\nEND:STANDARD\n", 1980+i, i%12, i)
	}
	z := newZones(withZones(t, def+"END:VTIMEZONE"))
	l, err := z.zone("Many")
	if err != nil {
		t.Fatal(err)
	}
	for i := range 40 {
		at := time.Date(1980+i, 6, 1, 0, 0, 0, 0, time.UTC)
		name, off := at.In(l).Zone()
		if off != i%12*3600 {
			t.Errorf("%d: offset %d", 1980+i, off)
		}
		if name != fmt.Sprintf("LONGNAMENUMBER%02d", i) && name != "" {
			t.Errorf("%d: name %q", 1980+i, name)
		}
	}
	if name, _ := time.Date(1980, 6, 1, 0, 0, 0, 0, time.UTC).In(l).Zone(); name != "LONGNAMENUMBER00" {
		t.Errorf("first name %q", name)
	}
}
