// Command jpholidays writes the demo's jp-holidays Schedule: Japan's
// public holidays from last year to two years ahead, as the Act on
// National Holidays sets them, so the demo's calendar and holiday mutes
// never run out of dates. run.sh runs it into the demo's catalog
// repository. kigumi ships no holiday data; this is demo data, worked out
// offline:
//
//   - fixed days, and the Mondays of the Happy Monday system;
//   - the equinoxes by the usual approximation, right from 1980 to 2099
//     (the official dates are announced each February for the next year);
//   - a substitute holiday: a holiday on a Sunday moves to the next day
//     that is not a holiday;
//   - a citizens' holiday: a weekday between two holidays.
//
// Years before 2022 had one-off moves (the 2020 and 2021 Olympics) that
// it leaves out.
package main

import (
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"sort"
	"time"
)

type holiday struct {
	date  time.Time
	title string
}

// date is a day in Japan, as a UTC midnight to keep arithmetic simple.
func date(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, time.UTC) }

// nthMonday is the n-th Monday of y's month m.
func nthMonday(y int, m time.Month, n int) time.Time {
	first := date(y, m, 1)
	offset := (int(time.Monday) - int(first.Weekday()) + 7) % 7
	return first.AddDate(0, 0, offset+7*(n-1))
}

// equinox is the day of the vernal (base 20.8431) or autumnal (23.2488)
// equinox in y, by the approximation valid from 1980 to 2099.
func equinox(y int, base float64) int {
	return int(base + 0.242194*float64(y-1980) - float64((y-1980)/4))
}

// holidays answers y's public holidays, in order.
func holidays(y int) []holiday {
	hs := []holiday{
		{date(y, time.January, 1), "New Year's Day"},
		{nthMonday(y, time.January, 2), "Coming of Age Day"},
		{date(y, time.February, 11), "National Foundation Day"},
		{date(y, time.February, 23), "The Emperor's Birthday"},
		{date(y, time.March, equinox(y, 20.8431)), "Vernal Equinox Day"},
		{date(y, time.April, 29), "Showa Day"},
		{date(y, time.May, 3), "Constitution Memorial Day"},
		{date(y, time.May, 4), "Greenery Day"},
		{date(y, time.May, 5), "Children's Day"},
		{nthMonday(y, time.July, 3), "Marine Day"},
		{date(y, time.August, 11), "Mountain Day"},
		{nthMonday(y, time.September, 3), "Respect for the Aged Day"},
		{date(y, time.September, equinox(y, 23.2488)), "Autumnal Equinox Day"},
		{nthMonday(y, time.October, 2), "Sports Day"},
		{date(y, time.November, 3), "Culture Day"},
		{date(y, time.November, 23), "Labour Thanksgiving Day"},
	}
	is := map[time.Time]bool{}
	for _, h := range hs {
		is[h.date] = true
	}
	// Citizens' holidays, from the law's holidays only.
	var extra []holiday
	for _, h := range hs {
		mid := h.date.AddDate(0, 0, 1)
		if !is[mid] && is[mid.AddDate(0, 0, 1)] && mid.Weekday() != time.Sunday {
			extra = append(extra, holiday{mid, "Citizens' Holiday"})
		}
	}
	for _, h := range extra {
		is[h.date] = true
	}
	// Substitute holidays.
	for _, h := range hs {
		if h.date.Weekday() != time.Sunday {
			continue
		}
		d := h.date.AddDate(0, 0, 1)
		for is[d] {
			d = d.AddDate(0, 0, 1)
		}
		is[d] = true
		extra = append(extra, holiday{d, h.title + " (observed)"})
	}
	hs = append(hs, extra...)
	sort.Slice(hs, func(i, j int) bool { return hs[i].date.Before(hs[j].date) })
	return hs
}

// write writes the Schedule with the holidays of the years from to to.
func write(w io.Writer, from, to int) error {
	_, err := fmt.Fprintf(w, `# Written by tools/jpholidays when run.sh runs: Japan's public holidays,
# %d to %d. kigumi ships no holiday data; real installations read them
# from a calendar feed (catalog-source-ical) or write them as code.
apiVersion: kigumi/v1
kind: Schedule
metadata:
  name: jp-holidays
  title: Japanese public holidays
  access:   # everyone reads them, whoever owns them
    - role: everyone
      permissions: [catalog.entity.read]
spec:
  type: holidays
  owner: admins
  timezone: Asia/Tokyo
  periods:
`, from, to)
	for y := from; y <= to && err == nil; y++ {
		for _, h := range holidays(y) {
			if _, err = fmt.Fprintf(w, "    - {start: %s, title: %q}\n", h.date.Format(time.DateOnly), h.title); err != nil {
				break
			}
		}
	}
	return err
}

func main() {
	out := flag.String("out", "", "the file to write (standard output if not given)")
	flag.Parse()
	tokyo, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		log.Fatal(err)
	}
	y := time.Now().In(tokyo).Year()
	w := io.Writer(os.Stdout)
	if *out != "" {
		f, err := os.Create(*out)
		if err != nil {
			log.Fatal(err)
		}
		defer f.Close()
		w = f
	}
	if err := write(w, y-1, y+2); err != nil {
		log.Fatal(err)
	}
}
