package main

import (
	"math"
	"strings"
	"time"
)

// How long software is supported, by the public dates and by the company's.

// The states of a version.
const (
	stateSupported = "supported"
	stateSecurity  = "securityOnly" // only security fixes
	stateSoon      = "endingSoon"
	stateEnded     = "ended"
	stateNoEnd     = "noEndAnnounced"
	stateUnknown   = "unknown"
)

// support is how long a version is supported.
type support struct {
	State string
	// Until is the last day that counts, the company's when it has one; ''
	// when nobody said, or it ended on a day nobody noted.
	Until string
	// Days are left until then, below 0 once it is over; nil without a day.
	Days *int
	// Vendor is the vendor's last day, and VendorEnded whether it is over.
	Vendor      string
	VendorEnded bool
	// Extended is until when the vendor sells support beyond that.
	Extended string
	// Company is the rule the day is from, nil when it is the vendor's.
	Company *versionRule
	// MoveTo is the version to change to, '' when it is fine or none is
	// known.
	MoveTo string
}

// allowed says that the company supports the version longer than its vendor
// did, and still does.
func (s *support) allowed() bool {
	return s.Company != nil && s.VendorEnded && s.State != stateEnded
}

// supportOf is how long rel of p is supported on today, a day in UTC. rel is
// nil for a version the dates don't have, rule for software without a rule
// of the company's.
func supportOf(p *product, rel *release, version string, rule *supportRule, today string, soonDays int) support {
	s := support{State: stateUnknown}
	if rel != nil {
		s.Vendor, s.Extended = rel.Ends, rel.Extended
		s.VendorEnded = rel.Ended || over(rel.Ends, today)
		s.Until = rel.Ends
		switch {
		case s.VendorEnded:
			s.State = stateEnded
		case rel.ActiveOver || over(rel.Active, today):
			s.State = stateSecurity
		case rel.Ends == "":
			s.State = stateNoEnd
		default:
			s.State = stateSupported
		}
	}
	if v := rule.version(version); v != nil {
		s.Company = v
		s.Until = v.SupportedUntil
		if over(v.SupportedUntil, today) {
			s.State = stateEnded
		} else if s.State != stateSecurity {
			s.State = stateSupported
		}
	}
	if s.Until != "" {
		n := daysBetween(today, s.Until)
		s.Days = &n
		if s.State != stateEnded && n <= soonDays {
			s.State = stateSoon
		}
	}
	if s.State == stateEnded || s.State == stateSoon || s.allowed() {
		s.MoveTo = moveTo(p, rel, s.Company, rule, today, soonDays)
	}
	return s
}

// over says whether a last day has passed. It counts in full.
func over(last, today string) bool { return last != "" && last < today }

func daysBetween(from, to string) int {
	a, err1 := time.Parse(day, from)
	b, err2 := time.Parse(day, to)
	if err1 != nil || err2 != nil {
		return 0
	}
	return int(math.Round(b.Sub(a).Hours() / 24))
}

// moveTo is the version to change to from rel: what the company says, else
// the newest that is out and supported, one with long-term support before
// others. It is never an older one, nor one that also ends soon.
func moveTo(p *product, rel *release, v *versionRule, rule *supportRule, today string, soonDays int) string {
	if v != nil && v.ReplacedBy != "" {
		return v.ReplacedBy
	}
	if p == nil || rel == nil {
		return ""
	}
	newest := ""
	for i := range p.Releases {
		r := &p.Releases[i]
		if r.Name == rel.Name {
			break // the rest are older
		}
		if r.Released == "" || r.Released > today {
			continue
		}
		if r.Ended || r.Ends != "" && daysBetween(today, r.Ends) <= soonDays {
			continue
		}
		if own := rule.version(r.Name); own != nil && daysBetween(today, own.SupportedUntil) <= soonDays {
			continue
		}
		if r.LTS && (r.LTSFrom == "" || r.LTSFrom <= today) {
			return r.Name
		}
		if newest == "" {
			newest = r.Name
		}
	}
	return newest
}

// versionParts are the parts of a version that are compared: without an
// epoch, a leading v or go, and what a distribution or a build adds.
func versionParts(v string) []string {
	v = strings.ToLower(strings.TrimSpace(v))
	if i := strings.IndexByte(v, ':'); i >= 0 {
		v = v[i+1:]
	}
	for _, pre := range []string{"go", "v"} {
		if t, ok := strings.CutPrefix(v, pre); ok && t != "" && t[0] >= '0' && t[0] <= '9' {
			v = t
			break
		}
	}
	return strings.FieldsFunc(v, func(r rune) bool { return strings.ContainsRune(".-_+~ ", r) })
}

// covers says whether version is of the line name, and how many parts they
// share: 7.4.33 is of 7.4 and of 7, and 17 isn't of 1.
func covers(name, version []string) int {
	if len(name) == 0 || len(name) > len(version) {
		return 0
	}
	for i, p := range name {
		if p != version[i] {
			return 0
		}
	}
	return len(name)
}

// releaseOf is the release version is of, the most exact one; nil when there
// is none, never the nearest. A version with fewer parts than any release,
// such as the tag 11 where only 11.0 exists, is the one it can only be.
func releaseOf(p *product, version string) *release {
	v := versionParts(version)
	if len(v) == 0 {
		return nil
	}
	var best, only *release
	most, longer := 0, 0
	for i := range p.Releases {
		r := &p.Releases[i]
		name := versionParts(r.Name)
		if n := covers(name, v); n > most {
			best, most = r, n
		}
		if covers(v, name) > 0 {
			only, longer = r, longer+1
		}
	}
	if best == nil && longer == 1 {
		return only
	}
	return best
}
