// Package timezone writes times as text for people, in the zone kigumi
// gives them: kigumi.yml's timezone (KIGUMI_TIMEZONE, default UTC) for text
// written once for everyone, such as a status message, and a person's or
// group's own zone for what is sent to them. Machine fields, such as API
// answers, events and logs, stay UTC (RFC 3339) and never go through here.
//
//	timezone.Format(t, timezone.Org())   // "Jan 19, 2027, 09:00 CET"
//	timezone.FormatDate(t, loc)          // "Jan 19, 2027"
//	timezone.Fill("Expires {expires|date}.", map[string]time.Time{"expires": t}, loc)
//
// A zone is an IANA name, so daylight saving time follows its rules: the
// same zone writes CET in winter and CEST in summer, and the zone is always
// written, so nobody guesses which.
package timezone

import (
	"os"
	"regexp"
	"time"
	_ "time/tzdata" // zones work where the host has no tzdata, such as distroless images

	"kigumi.sadman.xyz/kigumi/spec"
)

// Env is the variable core gives managed plugins kigumi.yml's timezone in.
const Env = "KIGUMI_TIMEZONE"

const (
	layout     = "Jan 2, 2006, 15:04 MST"
	dateLayout = "Jan 2, 2006"
)

// Org is kigumi.yml's timezone, from KIGUMI_TIMEZONE: UTC when it is not
// set or not an IANA zone (core checks it, so that is a plugin run by hand).
func Org() *time.Location {
	return Load(os.Getenv(Env), time.UTC)
}

// Load is the zone name names, or fallback when name is empty or not an
// IANA zone, such as an offset.
func Load(name string, fallback *time.Location) *time.Location {
	if name == "" || spec.CheckTimezone(name) != nil {
		return fallback
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return fallback
	}
	return loc
}

// Format writes t in loc for people, with the date, the time and the zone,
// such as "Jan 19, 2027, 09:00 CET".
func Format(t time.Time, loc *time.Location) string {
	return t.In(loc).Format(layout)
}

// FormatDate writes the date t falls on in loc, such as "Jan 19, 2027": the
// date there, which across midnight is not the date in UTC.
func FormatDate(t time.Time, loc *time.Location) string {
	return t.In(loc).Format(dateLayout)
}

const namePattern = `[a-z][a-zA-Z0-9]{0,30}`

var (
	// placeholder is {name} or {name|date} in a notification's text
	// (notify.v1 timestamps).
	placeholder = regexp.MustCompile(`\{(` + namePattern + `)(\|date)?\}`)
	nameRE      = regexp.MustCompile(`^` + namePattern + `$`)
)

// Name reports whether s can name a time Fill writes in, such as expires:
// a lower case letter, then up to 30 letters and digits (notify.v1
// timestamps).
func Name(s string) bool { return nameRE.MatchString(s) }

// Fill writes each {name} of text as timestamps[name] in loc (Format), and
// each {name|date} as its date (FormatDate). A name not in timestamps stays
// as written.
func Fill(text string, timestamps map[string]time.Time, loc *time.Location) string {
	if len(timestamps) == 0 {
		return text
	}
	return placeholder.ReplaceAllStringFunc(text, func(m string) string {
		p := placeholder.FindStringSubmatch(m)
		t, ok := timestamps[p[1]]
		if !ok {
			return m
		}
		if p[2] != "" {
			return FormatDate(t, loc)
		}
		return Format(t, loc)
	})
}
