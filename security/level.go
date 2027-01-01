package main

import "time"

// How urgent a problem is, and until when it is to be fixed.
//
// A problem has marks, such as being known to be attacked. What a mark means
// goes by where the problem runs. Marks are kept with the day they came, so
// that a due date can be told, and moves only for a reason.

// level says what to do about a problem. Their order and names are the same
// everywhere; companies set what leads to them, and the days.
type level int

const (
	later level = iota
	plan
	fixSoon
	fixNow
)

var levelNames = [...]string{"later", "plan", "fixSoon", "fixNow"}

func (l level) String() string { return levelNames[l] }

// mark is what makes a problem urgent.
type mark int

const (
	exploited mark = iota // known to be attacked
	leaked                // a secret in the code
	severe                // of a severity that levels.fixSoon.severities has
	probable              // likely to be attacked, by levels.fixSoon.likely
	serious               // critical or high
	marks                 // how many there are
)

// where says how far a problem got.
type where int

const (
	notDeployed where = iota // only in the newest image of a registry
	runs                     // in an environment that isn't production
	inProduction
	wheres
)

// levelOf is what a mark means there. It never gets less further on.
var levelOf = [marks][wheres]level{
	exploited: {fixSoon, fixNow, fixNow},
	leaked:    {fixNow, fixNow, fixNow},
	severe:    {plan, plan, fixSoon},
	probable:  {later, later, fixSoon},
	serious:   {later, plan, plan},
}

// day is a day in UTC, counted from 1970; 0 for none.
type day int32

func dayOf(t time.Time) day { return day(t.Unix() / 86400) }

func (d day) String() string {
	if d == 0 {
		return ""
	}
	return time.Unix(int64(d)*86400, 0).UTC().Format(time.DateOnly)
}

const (
	// calmAfter is for how many days a mark must be away before it counts
	// no more, so that scores that go up and down don't move due dates.
	calmAfter = 7
	// backWithin is for how many days a problem that is gone keeps its first
	// day.
	backWithin = 30
)

// clock is since when a problem is known in a place: an image's repository,
// or an entity.
type clock struct {
	First day        `json:"f"`
	Gone  day        `json:"g,omitempty"` // the first day it wasn't there
	On    [marks]day `json:"m"`           // since when it has each mark
	Off   [marks]day `json:"o,omitzero"`  // the first day it didn't, while the mark still counts
}

// see notes that the problem is there today, with these marks.
func (c *clock) see(has [marks]bool, today day) {
	if c.First == 0 {
		c.First = today
	}
	c.Gone = 0
	for m := range marks {
		switch {
		case has[m]:
			if c.Off[m] = 0; c.On[m] == 0 {
				c.On[m] = today
			}
		case c.On[m] == 0:
		case c.Off[m] == 0:
			c.Off[m] = today
		case today-c.Off[m] >= calmAfter:
			c.On[m], c.Off[m] = 0, 0
		}
	}
}

// miss notes that the problem isn't there today, and answers whether the
// clock is of use no more.
func (c *clock) miss(today day) bool {
	if c.Gone == 0 {
		c.Gone = today
	}
	return today-c.Gone >= backWithin
}

// since is from which day an entity has what is from a place: not deployed,
// running and in production. Last is the last day it did.
type since struct {
	From [wheres]day `json:"from"`
	Last day         `json:"last"`
}

// at notes that it is there today, that far.
func (s *since) at(w where, today day) {
	s.Last = today
	for i := range wheres {
		switch {
		case i > w:
			s.From[i] = 0
		case s.From[i] == 0:
			s.From[i] = today
		}
	}
}

// reached is the day on which the problem of c became as urgent as l there.
func reached(c *clock, s *since, w where, l level) day {
	out := day(0)
	for m := range marks {
		for i := range w + 1 {
			if c.On[m] != 0 && levelOf[m][i] == l {
				if d := max(c.On[m], s.From[i]); out == 0 || d < out {
					out = d
				}
			}
		}
	}
	return max(out, c.First)
}

// has are the marks that count now.
func (c *clock) has() (out marked) {
	for m := range marks {
		if c.On[m] != 0 {
			out |= 1 << m
		}
	}
	return out
}

// marked is a set of marks.
type marked uint8

func (m marked) is(of mark) bool { return m&(1<<of) != 0 }

// judge is how urgent the problem of c is for an entity, and its due day, 0
// for none. The days count from when the problem got a mark there, or from
// when the entity got it, whichever is later. Of all that led to a due day
// the earliest counts, so becoming more urgent never gives more time.
func judge(c *clock, s *since, w where, within [4]int) (level, day) {
	l := later
	for m := range marks {
		if c.On[m] != 0 {
			l = max(l, levelOf[m][w])
		}
	}
	if l == later {
		return later, 0
	}
	due := day(0)
	for m := range marks {
		if c.On[m] == 0 {
			continue
		}
		for i := range w + 1 {
			if at := levelOf[m][i]; at != later {
				if d := max(c.On[m], s.From[i]) + day(within[at]); due == 0 || d < due {
					due = d
				}
			}
		}
	}
	return l, due
}
