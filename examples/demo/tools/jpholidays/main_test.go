package main

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// The Cabinet Office's published holidays.
func TestHolidays(t *testing.T) {
	for y, want := range map[int][]string{
		2025: {"01-01", "01-13", "02-11", "02-23", "02-24", "03-20", "04-29", "05-03", "05-04", "05-05", "05-06", "07-21", "08-11", "09-15", "09-23", "10-13", "11-03", "11-23", "11-24"},
		2026: {"01-01", "01-12", "02-11", "02-23", "03-20", "04-29", "05-03", "05-04", "05-05", "05-06", "07-20", "08-11", "09-21", "09-22", "09-23", "10-12", "11-03", "11-23"},
		2027: {"01-01", "01-11", "02-11", "02-23", "03-21", "03-22", "04-29", "05-03", "05-04", "05-05", "07-19", "08-11", "09-20", "09-23", "10-11", "11-03", "11-23"},
	} {
		var got []string
		for _, h := range holidays(y) {
			got = append(got, h.date.Format("01-02"))
		}
		if !slices.Equal(got, want) {
			t.Errorf("%d:\n got %v\nwant %v", y, got, want)
		}
	}
}

func TestTitles(t *testing.T) {
	hs := holidays(2026)
	byDay := map[string]string{}
	for _, h := range hs {
		byDay[h.date.Format(time.DateOnly)] = h.title
	}
	for d, want := range map[string]string{
		"2026-05-06": "Constitution Memorial Day (observed)",
		"2026-09-22": "Citizens' Holiday",
		"2026-09-23": "Autumnal Equinox Day",
	} {
		if byDay[d] != want {
			t.Errorf("%s: %q, want %q", d, byDay[d], want)
		}
	}
}

func TestWrite(t *testing.T) {
	var b strings.Builder
	if err := write(&b, 2026, 2027); err != nil {
		t.Fatal(err)
	}
	s := b.String()
	for _, want := range []string{"kind: Schedule\n", "  type: holidays\n", "  timezone: Asia/Tokyo\n", `    - {start: 2026-02-23, title: "The Emperor's Birthday"}` + "\n", "    - {start: 2027-11-23, title:"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q", want)
		}
	}
	if n := strings.Count(s, "    - {start: "); n != 18+17 {
		t.Errorf("%d holidays, want 35", n)
	}
}
