package timezone

import (
	"testing"
	"time"
)

func TestOrg(t *testing.T) {
	t.Setenv(Env, "")
	if Org() != time.UTC {
		t.Error("unset is not UTC")
	}
	t.Setenv(Env, "+09:00")
	if Org() != time.UTC {
		t.Error("an offset is not UTC")
	}
	t.Setenv(Env, "Asia/Tokyo")
	if Org().String() != "Asia/Tokyo" {
		t.Errorf("Org = %s", Org())
	}
}

// Daylight saving time follows the zone: Berlin's clocks went forward on
// 29 March 2026 at 01:00 UTC, so the same zone writes CET, then CEST.
func TestFormatDST(t *testing.T) {
	berlin := Load("Europe/Berlin", nil)
	for in, want := range map[string]string{
		"2026-03-29T00:30:00Z": "Mar 29, 2026, 01:30 CET",
		"2026-03-29T01:30:00Z": "Mar 29, 2026, 03:30 CEST",
		"2026-10-25T00:30:00Z": "Oct 25, 2026, 02:30 CEST",
		"2026-10-25T01:30:00Z": "Oct 25, 2026, 02:30 CET", // the hour that repeats, told apart by its zone
	} {
		at, _ := time.Parse(time.RFC3339, in)
		if got := Format(at, berlin); got != want {
			t.Errorf("%s: %q, want %q", in, got, want)
		}
	}
}

func TestFill(t *testing.T) {
	at, _ := time.Parse(time.RFC3339, "2027-01-18T23:30:00Z")
	times := map[string]time.Time{"expires": at}
	tokyo := Load("Asia/Tokyo", nil)
	if got := Fill("Expires {expires|date}, at {expires}; {other} and {Bad} stay.", times, tokyo); got != "Expires Jan 19, 2027, at Jan 19, 2027, 08:30 JST; {other} and {Bad} stay." {
		t.Errorf("Tokyo: %q", got)
	}
	// The date is the date where the reader is.
	if got := Fill("{expires|date}", times, time.UTC); got != "Jan 18, 2027" {
		t.Errorf("UTC: %q", got)
	}
	if got := Fill("{expires}", nil, time.UTC); got != "{expires}" {
		t.Errorf("no times: %q", got)
	}
}

func TestName(t *testing.T) {
	for s, want := range map[string]bool{"expires": true, "nextRun2": true, "": false, "Expires": false, "a-b": false, "a_b": false} {
		if Name(s) != want {
			t.Errorf("%q: %v", s, !want)
		}
	}
}
