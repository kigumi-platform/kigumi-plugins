package main

import (
	"cmp"
	"context"
	"encoding/binary"
	"encoding/csv"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// How entities stood: day by day for the chart, and as of one day for a
// report, by team. And everything the page lists, as a file.

const trendDays = 90

type standingDay struct {
	Day string `json:"day"`
	countsJSON
	Entities int `json:"entities"`
	Scanned  int `json:"scanned"`
}

type teamDay struct {
	Owner *refJSON `json:"owner,omitempty"` // nil for what nobody owns
	countsJSON
	Entities int `json:"entities"`
	Scanned  int `json:"scanned"`
}

func (d dayCounts) numbers() countsJSON {
	return countsJSON{d.FixNow, d.FixSoon, d.Plan, d.Later, d.Late, d.Accepted + d.InTools}
}

// stoodOn is how an entity stood from a day on.
type stoodOn struct {
	day day
	countsJSON
	scanned bool
}

// packed are an entity's days, the oldest first, as varints: some 8 bytes
// each. A large company's change nearly every day, so as structs they would
// take most of the plugin's memory.
type packed []byte

func packDays(all []stoodOn) packed {
	var out packed
	var was day
	for _, d := range all {
		for _, n := range []int{int(d.day - was), d.FixNow, d.FixSoon, d.Plan, d.Later, d.Late, d.Accepted<<1 | int(bit(d.scanned))} {
			out = binary.AppendUvarint(out, uint64(n))
		}
		was = d.day
	}
	return slices.Clip(out)
}

func (p packed) each(f func(stoodOn)) {
	var d stoodOn
	next := func() int {
		n, size := binary.Uvarint(p)
		p = p[max(size, 1):]
		return int(n)
	}
	for len(p) > 0 {
		d.day += day(next())
		d.FixNow, d.FixSoon, d.Plan, d.Later, d.Late = next(), next(), next(), next(), next()
		last := next()
		d.Accepted, d.scanned = last>>1, last&1 == 1
		f(d)
	}
}

// with has more, a day of which replaces its own. Of those before from only
// the last stays: it is how the entity stood when from began.
func (p packed) with(more []stoodOn, from day) packed {
	all := slices.Clone(more)
	p.each(func(d stoodOn) {
		if !slices.ContainsFunc(more, func(m stoodOn) bool { return m.day == d.day }) {
			all = append(all, d)
		}
	})
	slices.SortFunc(all, func(a, b stoodOn) int { return cmp.Compare(a.day, b.day) })
	for len(all) > 1 && all[1].day <= from {
		all = all[1:]
	}
	return packDays(all)
}

func readCounts(of string) (c countsJSON, scanned bool, err error) {
	var d dayCounts
	err = json.Unmarshal([]byte(of), &d)
	return d.numbers(), d.Scanned, err
}

// followDays brings the chart's days up to rev. s.recMu is held.
func (s *server) followDays(ctx context.Context, have map[string]packed, after, rev int64) error {
	from := dayOf(s.now()) - trendDays + 1
	if after < 0 { // how they stood when the chart starts
		err := s.asOf(ctx, from-1, func(ref string, _ day, on *stoodOn) {
			if on != nil {
				have[ref] = packDays([]stoodOn{*on})
			}
		})
		if err != nil {
			return err
		}
	}
	var ref string
	var more []stoodOn
	flush := func() {
		if len(more) > 0 {
			have[ref] = have[ref].with(more, from)
		}
		more = more[:0]
	}
	err := s.db.Each(ctx, `SELECT entity, day, counts FROM days WHERE rev > ? AND rev <= ? AND day >= ? ORDER BY entity, day`, []any{after, rev, from.String()}, func(scan func(...any) error) error {
		var e, on, counts string
		if err := scan(&e, &on, &counts); err != nil {
			return err
		}
		if e != ref {
			flush()
			ref = e
		}
		at, err := parseDay(on)
		if err != nil {
			return err
		}
		c, scanned, err := readCounts(counts)
		more = append(more, stoodOn{at, c, scanned})
		return err
	})
	flush()
	return err
}

// asOf tells of every entity its first day, 0 without one, and how it stood
// when last ended, nil when it had none by then.
func (s *server) asOf(ctx context.Context, last day, tell func(ref string, first day, on *stoodOn)) error {
	return s.db.Each(ctx, `SELECT e.entity, COALESCE((SELECT MIN(f.day) FROM days f WHERE f.entity = e.entity), ''), COALESCE(d.counts, '')
		FROM entities e LEFT JOIN days d ON d.entity = e.entity AND d.day = (SELECT MAX(l.day) FROM days l WHERE l.entity = e.entity AND l.day <= ?)`, []any{last.String()}, func(scan func(...any) error) error {
		var ref, began, counts string
		if err := scan(&ref, &began, &counts); err != nil || began == "" {
			return err
		}
		first, err := parseDay(began)
		if err != nil || counts == "" {
			tell(ref, first, nil)
			return err
		}
		on := &stoodOn{day: last}
		on.countsJSON, on.scanned, err = readCounts(counts)
		tell(ref, first, on)
		return err
	})
}

// trend is how the units stood on each day, from the first one noted, at
// most trendDays back. A day without a row is as the one before it.
func (p *seen) trend() []standingDay {
	from := p.today - trendDays + 1
	// What changes on each day, summed up after.
	var changes [trendDays]standingDay
	first := trendDays
	for _, u := range p.units {
		var was *stoodOn
		p.days[u.Ref].each(func(d stoodOn) {
			at := max(0, int(d.day-from))
			if at >= trendDays {
				return // of tomorrow, by another replica's clock
			}
			if was != nil {
				changes[at].add(*was, -1)
			}
			changes[at].add(d, 1)
			was, first = &d, min(first, at)
		})
	}
	out := []standingDay{}
	var sum standingDay
	for i := first; i < trendDays; i++ {
		c := changes[i]
		sum.countsJSON.add(c.countsJSON)
		sum.Entities, sum.Scanned, sum.Day = sum.Entities+c.Entities, sum.Scanned+c.Scanned, (from + day(i)).String()
		out = append(out, sum)
	}
	return out
}

func (s *standingDay) add(d stoodOn, times int) {
	s.countsJSON.add(countsJSON{d.FixNow * times, d.FixSoon * times, d.Plan * times, d.Later * times, d.Late * times, d.Accepted * times})
	s.Entities += times
	s.Scanned += times * int(bit(d.scanned))
}

// teams are how the units stood when last ended, by who owns them now, and
// the first day there is.
func (s *server) teams(ctx context.Context, p *seen, last day) (teams []teamDay, first day, err error) {
	by := make(map[string]*unit, len(p.units))
	for _, u := range p.units {
		by[u.Ref] = u
	}
	owners := map[string]*teamDay{}
	err = s.asOf(ctx, last, func(ref string, began day, on *stoodOn) {
		u := by[ref]
		if u == nil {
			return
		}
		if first == 0 || began < first {
			first = began
		}
		if on == nil {
			return
		}
		t := owners[u.Owner]
		if t == nil {
			t = &teamDay{}
			if u.Owner != "" {
				o := p.named(u.Owner)
				t.Owner = &o
			}
			owners[u.Owner] = t
		}
		t.add(on.countsJSON)
		t.Entities++
		t.Scanned += int(bit(on.scanned))
	})
	teams = []teamDay{}
	for _, t := range owners {
		teams = append(teams, *t)
	}
	slices.SortFunc(teams, func(a, b teamDay) int {
		return cmp.Or(b.FixNow-a.FixNow, b.Late-a.Late, b.FixSoon-a.FixSoon, b.Plan-a.Plan, b.Later-a.Later, strings.Compare(a.owner(), b.owner()))
	})
	return teams, first, err
}

func (t *teamDay) owner() string {
	if t.Owner == nil {
		return ""
	}
	return t.Owner.Ref
}

// askedDay is the day the person asks about, today without one.
func (s *server) askedDay(w http.ResponseWriter, r *http.Request) (day, bool) {
	today := dayOf(s.now())
	v := r.URL.Query().Get("day")
	if v == "" {
		return today, true
	}
	d, err := parseDay(v)
	if err != nil || d > today || d <= today-historyDays {
		writeError(w, http.StatusBadRequest, "bad_request", "day is a day such as 2027-01-31, at most "+strconv.Itoa(historyDays)+" days ago")
		return 0, false
	}
	return d, true
}

// handleTeams answers how each team stood when a day ended.
func (s *server) handleTeams(w http.ResponseWriter, r *http.Request) {
	last, ok := s.askedDay(w, r)
	if !ok {
		return
	}
	p, ok := s.see(w, r)
	if !ok {
		return
	}
	teams, first, err := s.teams(r.Context(), p, last)
	if err != nil {
		s.unavailable(w, r, err, noResults)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"day": last.String(), "firstDay": first.String(), "teams": teams, "complete": p.complete})
}

const showTeams = "teams" // only as a file; the page asks for it apart

// handleExport answers what the page lists as CSV, all pages of it: of
// problems, a line for each in each entity.
func (s *server) handleExport(w http.ResponseWriter, r *http.Request) {
	byTeam := r.URL.Query().Get("show") == showTeams
	if byTeam {
		q := r.URL.Query()
		q.Del("show")
		r.URL.RawQuery = q.Encode()
	}
	last, ok := s.askedDay(w, r)
	if !ok {
		return
	}
	p, ok := s.see(w, r)
	if !ok {
		return
	}
	if !byTeam && p.show == showProblems && !s.openUp(w, r, p.withProblems()) || !byTeam && p.show == showAccepted && !s.openUp(w, r, p.units) {
		return
	}
	n := strconv.Itoa
	var head []string
	var lines [][]string
	first := func(u *unit, kind string) string {
		if i := slices.IndexFunc(u.Ancestors, func(a string) bool { return strings.HasPrefix(a, kind+":") }); i >= 0 {
			return u.Ancestors[i]
		}
		return ""
	}
	var err error
	show := p.show
	switch {
	case byTeam:
		show = showTeams
		var teams []teamDay
		teams, _, err = s.teams(r.Context(), p, last)
		head = []string{"day", "team", "title", "services", "scanned", "fix_now", "fix_soon", "plan", "later", "late", "accepted"}
		for _, t := range teams {
			o := refJSON{}
			if t.Owner != nil {
				o = *t.Owner
			}
			lines = append(lines, []string{last.String(), o.Ref, o.Title, n(t.Entities), n(t.Scanned), n(t.FixNow), n(t.FixSoon), n(t.Plan), n(t.Later), n(t.Late), n(t.Accepted)})
		}
	case p.show == showProblems:
		head = []string{"entity", "title", "owner", "system", "problem", "kind", "severity", "level", "due", "days_left", "known_since", "package", "version", "fixed_in", "file", "tools", "attacked_since", "epss"}
		var done func()
		if done, err = s.heavy(r.Context()); err != nil {
			return
		}
		defer done()
		refs, by := p.opened()
		// Written as it is read: a company can have millions.
		cw := s.csv(w, show, last)
		cw.line(head...)
		err = s.fitting(r.Context(), p, refs, by, func(ref string, items []*item) {
			u := by[ref]
			for _, i := range items {
				if !p.fitsItem(i, p.today) {
					continue
				}
				x := p.item(i, s.lists.Load(), about{})
				left, since, pkg, tools := "", "", packageJSON{}, []string{}
				if x.DaysLeft != nil {
					left = n(*x.DaysLeft)
				}
				if x.Exploited != nil {
					since = x.Exploited.Since
				}
				if x.Package != nil {
					pkg = *x.Package
				}
				for _, t := range x.Tools {
					tools = append(tools, t.Name)
				}
				cw.line(u.Ref, u.Title, u.Owner, first(u, "system"), x.ID, string(x.Kind), string(x.Severity), x.Level, x.Due, left, x.Known, pkg.Name, pkg.Version, strings.Join(pkg.FixedIn, " "), x.Path,
					strings.Join(tools, " "), since, strconv.FormatFloat(float64(x.Likely), 'g', -1, 32))
			}
		})
		if err != nil {
			panic(http.ErrAbortHandler) // the file is cut, and the browser says so
		}
		cw.Flush()
		return
	case p.show == showAccepted:
		head = []string{"risk_acceptance", "problem", "decision", "owner", "reason", "since", "until", "ends_earlier", "services", "applied", "not_counted", "link"}
		var all []acceptedJSON
		all, err = s.decided(r.Context(), p)
		for _, a := range all {
			lines = append(lines, []string{a.Ref, a.Problem, a.Decision, a.Owner.Ref, a.Reason, a.Since, a.Until, a.Earlier, n(a.Entities), n(a.Applied), a.NotCounts, a.Link})
		}
	default:
		head = []string{"entity", "title", "owner", "system", "state", "fix_now", "fix_soon", "plan", "later", "late", "most_days_late", "next_due", "accepted", "scanned", "oldest_scan", "note"}
		for _, u := range p.listed() {
			x := p.unit(u)
			oldest := ""
			if x.OldestAt != nil {
				oldest = x.OldestAt.UTC().Format(time.RFC3339)
			}
			lines = append(lines, []string{u.Ref, u.Title, u.Owner, first(u, "system"), x.State, n(x.Counts.FixNow), n(x.Counts.FixSoon), n(x.Counts.Plan), n(x.Counts.Later), n(x.Counts.Late), n(x.DaysLate), x.NextDue,
				n(x.Counts.Accepted), strconv.FormatBool(x.Scanned), oldest, x.Message})
		}
	}
	if err != nil {
		s.unavailable(w, r, err, noResults)
		return
	}
	cw := s.csv(w, show, last)
	cw.line(head...)
	for _, l := range lines {
		cw.line(l...)
	}
	cw.Flush()
}

type csvFile struct{ *csv.Writer }

func (s *server) csv(w http.ResponseWriter, what string, at day) csvFile {
	h := w.Header()
	h.Set("Content-Type", "text/csv; charset=utf-8")
	h.Set("Content-Disposition", `attachment; filename="security-`+strings.ToLower(what)+`-`+at.String()+`.csv"`)
	h.Set("Cache-Control", "no-store")
	return csvFile{csv.NewWriter(w)}
}

func (c csvFile) line(cells ...string) {
	for i := range cells {
		cells[i] = csvSafe(cells[i])
	}
	c.Write(cells)
}

// csvSafe keeps a spreadsheet from running a cell as a formula.
func csvSafe(v string) string {
	if v != "" && strings.ContainsRune("=+-@\t\r", rune(v[0])) {
		if _, err := strconv.Atoi(v); err != nil { // days left can be below 0
			return "'" + v
		}
	}
	return v
}
