package main

import (
	"cmp"
	"encoding/csv"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
)

// The End of life page: how long the software of everything a person can
// read is supported. Every number is counted from those entities alone, so
// it never tells of one they can't see.

const (
	defRows    = 25
	maxRows    = 200
	maxSearch  = 200
	bigOutline = 1000 // entities, from which the catalog's list is kept to ask whether it changed
	trendDays  = 90
	maxOwners  = 5 // named for one piece of software
)

// What the page lists.
const (
	showSoftware = "software"
	showEntities = "entities"
	showUnknown  = "unknown"
	showAllowed  = "allowed"
)

// asked is what the page asks for.
type asked struct {
	show                       string
	owner, within, environment string
	state, q                   string
	software, release          string
	page, limit                int
}

func readAsked(q url.Values) (a asked, problem string) {
	a = asked{show: cmp.Or(q.Get("show"), showSoftware), owner: strings.ToLower(q.Get("owner")), within: strings.ToLower(q.Get("within")),
		environment: strings.ToLower(q.Get("environment")), state: q.Get("state"), q: strings.ToLower(strings.TrimSpace(q.Get("q"))),
		software: q.Get("software"), release: q.Get("release")}
	if !slices.Contains([]string{showSoftware, showEntities, showUnknown, showAllowed}, a.show) {
		return a, "show is software, entities, unknown or allowed"
	}
	if a.state != "" && !slices.Contains(worse, a.state) {
		return a, "state is one of " + strings.Join(worse, ", ")
	}
	if len(a.q) > maxSearch {
		return a, fmt.Sprintf("q is at most %d characters", maxSearch)
	}
	a.page, a.limit, problem = paging(q)
	return a, problem
}

// unit is something the page counts: a component or resource with all its
// instances or, in one environment, an instance.
type unit struct {
	catalog.OutlineItem
	*standing
	lines []*line // those that count and were asked for, each once, the most urgent first
}

// lineKey says which lines are the same row of the page.
type lineKey struct{ software, release, state, until string }

func (l *line) key() lineKey {
	return lineKey{l.Software, cmp.Or(l.Release, l.Version), l.State, l.Until}
}

// seen is what a person sees.
type seen struct {
	asked
	view         *view
	complete     bool
	units        []*unit // what all but state and show select
	titles       map[string]string
	environments []string
}

// see answers the page's question, or writes why it can't.
func (s *server) see(w http.ResponseWriter, r *http.Request) (*seen, bool) {
	a, problem := readAsked(r.URL.Query())
	if problem != "" {
		writeError(w, http.StatusBadRequest, "bad_request", problem)
		return nil, false
	}
	identity := r.Header.Get("X-Kigumi-Identity")
	if identity == "" {
		writeError(w, http.StatusUnauthorized, "unauthorized", "sign in to see how long software is supported")
		return nil, false
	}
	v, ok := s.viewFor(w, r)
	if !ok {
		return nil, false
	}
	// With what they belong to, for its titles.
	out, err := s.catalog.Outline(r.Context(), identity, s.outline.Load(), "component", "domain", "environment", "group", "instance", "resource", "system")
	if err != nil {
		s.catalogError(w, r, err)
		return nil, false
	}
	if len(out.Items) >= bigOutline {
		s.outline.Store(out)
	}
	p := &seen{asked: a, view: v, complete: out.Complete, titles: map[string]string{}, environments: []string{}}
	can := make(map[string]bool, len(out.Items))
	for _, e := range out.Items {
		can[e.Ref] = true
		if e.Title != "" {
			p.titles[e.Ref] = e.Title
		}
		if strings.HasPrefix(e.Ref, "environment:") {
			p.environments = append(p.environments, e.Ref)
		}
	}
	slices.Sort(p.environments)
	for _, e := range out.Items {
		st := v.entities[e.Ref]
		if st == nil {
			continue
		}
		p.complete = p.complete && !st.waiting
		if a.environment != "" {
			if st.environment != a.environment {
				continue
			}
		} else if st.parent != "" && can[st.parent] {
			continue // it counts with what it is an instance of
		}
		if a.owner != "" && e.Owner != a.owner || a.within != "" && !slices.Contains(e.Ancestors, a.within) {
			continue
		}
		u := &unit{OutlineItem: e, standing: st}
		named := a.q == "" || strings.Contains(e.Ref, a.q) || strings.Contains(strings.ToLower(e.Title), a.q)
		had := map[lineKey]bool{}
		for i := range st.images {
			for j := range st.images[i].lines {
				l := &st.images[i].lines[j]
				if !l.counts() || had[l.key()] || a.software != "" && l.Software != a.software || a.release != "" && l.key().release != a.release ||
					!named && !strings.Contains(strings.ToLower(l.name()), a.q) {
					continue
				}
				had[l.key()] = true
				u.lines = append(u.lines, l)
			}
		}
		if len(u.lines) == 0 && (!named || a.software != "") {
			continue
		}
		slices.SortFunc(u.lines, urgency)
		p.units = append(p.units, u)
	}
	return p, true
}

// softwareRow is a release of software, with who has it.
type softwareRow struct {
	*line
	units []*unit
}

// software are the rows of the software in the units, the most urgent first.
func (p *seen) software(rows func(*line) bool) []*softwareRow {
	by := map[lineKey]*softwareRow{}
	for _, u := range p.units {
		for _, l := range u.lines {
			if !rows(l) {
				continue
			}
			r := by[l.key()]
			if r == nil {
				r = &softwareRow{line: l}
				by[l.key()] = r
			}
			r.units = append(r.units, u)
		}
	}
	out := make([]*softwareRow, 0, len(by))
	for _, r := range by {
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b *softwareRow) int {
		return cmp.Or(urgency(a.line, b.line), strings.Compare(a.key().release, b.key().release))
	})
	return out
}

// listed are the units the page lists, the most urgent first.
func (p *seen) listed() []*unit {
	var out []*unit
	for _, u := range p.units {
		if p.state != "" && u.state != p.state || p.show == showUnknown && u.known ||
			p.show == showAllowed && !slices.ContainsFunc(u.lines, func(l *line) bool { return l.allowed() }) {
			continue
		}
		out = append(out, u)
	}
	slices.SortFunc(out, func(a, b *unit) int {
		if d := slices.Index(worse, b.state) - slices.Index(worse, a.state); d != 0 {
			return d
		}
		if len(a.lines) > 0 && len(b.lines) > 0 {
			if d := urgency(a.lines[0], b.lines[0]); d != 0 {
				return d
			}
		}
		return cmp.Or(len(b.lines)-len(a.lines), strings.Compare(a.Ref, b.Ref))
	})
	return out
}

type refJSON struct {
	Ref   string `json:"ref"`
	Title string `json:"title,omitempty"`
}

func (p *seen) named(ref string) refJSON { return refJSON{ref, p.titles[ref]} }

type softwareJSON struct {
	lineJSON
	Entities int       `json:"entities"`
	Owners   []refJSON `json:"owners"`
	Teams    int       `json:"teams"` // all there are
}

func (p *seen) row(r *softwareRow) softwareJSON {
	out := softwareJSON{lineJSON: r.line.json(), Entities: len(r.units), Owners: []refJSON{}}
	out.Release, out.Version = cmp.Or(r.Release, r.Version), ""
	most := map[string]int{}
	for _, u := range r.units {
		if u.Owner != "" {
			most[u.Owner]++
		}
	}
	owners := make([]string, 0, len(most))
	for o := range most {
		owners = append(owners, o)
	}
	slices.SortFunc(owners, func(a, b string) int { return cmp.Or(most[b]-most[a], strings.Compare(a, b)) })
	out.Teams = len(owners)
	for _, o := range owners[:min(len(owners), maxOwners)] {
		out.Owners = append(out.Owners, p.named(o))
	}
	return out
}

type unitJSON struct {
	Ref     string     `json:"ref"`
	Title   string     `json:"title,omitempty"`
	Owner   *refJSON   `json:"owner,omitempty"`
	State   string     `json:"state"`
	Known   bool       `json:"known"`
	Running bool       `json:"running"`
	Message string     `json:"message,omitempty"`
	Items   []lineJSON `json:"items"`
}

func (p *seen) unit(u *unit) unitJSON {
	out := unitJSON{Ref: u.Ref, Title: u.Title, State: u.state, Known: u.known, Running: u.how == howDeployed, Message: u.why(), Items: []lineJSON{}}
	if u.Owner != "" {
		o := p.named(u.Owner)
		out.Owner = &o
	}
	for _, l := range u.lines {
		out.Items = append(out.Items, l.json())
	}
	return out
}

type trendDay struct {
	Day string `json:"day"`
	stateCounts
}

// stateCounts are how many entities are in each state.
type stateCounts struct {
	Ended   int `json:"ended"`
	Soon    int `json:"endingSoon"`
	Unknown int `json:"unknown"`
	All     int `json:"entities"`

	Supported int `json:"supported"`
	Security  int `json:"securityOnly"`
	NoEnd     int `json:"noEndAnnounced"`
}

// of is c's number for state, or nil for one that isn't a state.
func (c *stateCounts) of(state string) *int {
	return map[string]*int{stateEnded: &c.Ended, stateSoon: &c.Soon, stateUnknown: &c.Unknown,
		stateSupported: &c.Supported, stateSecurity: &c.Security, stateNoEnd: &c.NoEnd}[state]
}

func (c *stateCounts) add(state string, n int) {
	c.All += n
	if of := c.of(state); of != nil {
		*of += n
	}
}

// trend is how the units stood on each day, from the first one noted, at
// most trendDays back.
func (s *server) trend(units []*unit, today string) []trendDay {
	end, err := time.Parse(day, today)
	if err != nil {
		return []trendDay{}
	}
	days := make([]trendDay, trendDays)
	at := make(map[string]int, trendDays)
	for i := range days {
		days[i].Day = end.AddDate(0, 0, i-trendDays+1).Format(day)
		at[days[i].Day] = i
	}
	// What changes on each day, summed up after.
	first := trendDays - 1
	s.recMu.Lock()
	defer s.recMu.Unlock()
	for _, u := range units {
		was, had := "", false
		for _, h := range s.records.history[u.Ref] {
			i, ok := at[h.day]
			if !ok {
				if h.day > today {
					break
				}
				i = 0 // before the first day shown
			}
			if had {
				days[i].add(was, -1)
			}
			days[i].add(h.state, 1)
			was, had, first = h.state, true, min(first, i)
		}
	}
	for i := 1; i < trendDays; i++ {
		a, b := &days[i-1], &days[i]
		b.All += a.All
		for _, state := range []string{stateEnded, stateSoon, stateUnknown, stateSupported, stateSecurity, stateNoEnd} {
			*b.of(state) += *a.of(state)
		}
	}
	return days[first:]
}

type teamDay struct {
	Owner *refJSON `json:"owner,omitempty"` // nil for what nobody owns
	stateCounts
}

func (t *teamDay) owner() string {
	if t.Owner == nil {
		return ""
	}
	return t.Owner.Ref
}

// teams are how the units stood when last ended, by who owns them now, and
// the first day there is.
func (s *server) teams(p *seen, last string) (teams []teamDay, first string) {
	owners := map[string]*teamDay{}
	s.recMu.Lock()
	defer s.recMu.Unlock()
	for _, u := range p.units {
		h := s.records.history[u.Ref]
		if len(h) > 0 && (first == "" || h[0].day < first) {
			first = h[0].day
		}
		// A day without a row is as the one before it.
		n := 0
		for n < len(h) && h[n].day <= last {
			n++
		}
		if n == 0 {
			continue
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
		t.add(h[n-1].state, 1)
	}
	teams = []teamDay{}
	for _, t := range owners {
		teams = append(teams, *t)
	}
	slices.SortFunc(teams, func(a, b teamDay) int {
		return cmp.Or(b.Ended-a.Ended, b.Soon-a.Soon, b.Unknown-a.Unknown, strings.Compare(a.owner(), b.owner()))
	})
	return teams, first
}

// askedDay is the day the person asks about, today without one.
func (s *server) askedDay(w http.ResponseWriter, r *http.Request) (string, bool) {
	now := s.now().UTC()
	today, v := now.Format(day), r.URL.Query().Get("day")
	if v == "" {
		return today, true
	}
	if _, err := time.Parse(day, v); err != nil || v > today || v <= now.AddDate(0, 0, -historyDays).Format(day) {
		writeError(w, http.StatusBadRequest, "bad_request", "day is a day such as 2027-01-31, at most "+strconv.Itoa(historyDays)+" days ago")
		return "", false
	}
	return v, true
}

const showTeams = "teams" // only as a file; the page asks for it apart

// seeTeams is what the person sees of the team, system and environment they
// ask for, whatever list the page was on.
func (s *server) seeTeams(w http.ResponseWriter, r *http.Request) (p *seen, teams []teamDay, last, first string, ok bool) {
	if last, ok = s.askedDay(w, r); !ok {
		return
	}
	q := url.Values{}
	for _, k := range []string{"owner", "within", "environment"} {
		q.Set(k, r.URL.Query().Get(k))
	}
	r.URL.RawQuery = q.Encode()
	if p, ok = s.see(w, r); ok {
		teams, first = s.teams(p, last)
	}
	return
}

// handleTeams answers how each team stood when a day ended.
func (s *server) handleTeams(w http.ResponseWriter, r *http.Request) {
	p, teams, last, first, ok := s.seeTeams(w, r)
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"day": last, "firstDay": first, "teams": teams, "complete": p.complete})
}

// cut is the asked page of all.
func cut[T any](all []T, page, limit int) []T {
	from := min((page-1)*limit, len(all))
	return all[from:min(from+limit, len(all))]
}

// handleOverview answers the whole page at once.
func (s *server) handleOverview(w http.ResponseWriter, r *http.Request) {
	p, ok := s.see(w, r)
	if !ok {
		return
	}
	row, err := s.datesRow(r.Context())
	if err != nil {
		slog.WarnContext(r.Context(), "cannot read when the dates were read", "err", err)
		writeError(w, http.StatusServiceUnavailable, "unavailable", "The results can't be read right now.")
		return
	}
	type count struct {
		State    string `json:"state"`
		Entities int    `json:"entities"`
	}
	states := make([]count, len(worse))
	for i, st := range worse { // the worst first
		states[len(worse)-1-i].State = st
	}
	for _, u := range p.units {
		states[len(worse)-1-slices.Index(worse, u.state)].Entities++
	}
	items, total := []any{}, 0
	if p.show == showSoftware || p.show == showAllowed {
		rows := p.software(func(l *line) bool {
			return (p.state == "" || l.State == p.state) && (p.show != showAllowed || l.allowed())
		})
		total = len(rows)
		for _, x := range cut(rows, p.page, p.limit) {
			items = append(items, p.row(x))
		}
	} else {
		us := p.listed()
		total = len(us)
		for _, u := range cut(us, p.page, p.limit) {
			items = append(items, p.unit(u))
		}
	}
	envs := []refJSON{}
	for _, e := range p.environments {
		envs = append(envs, p.named(e))
	}
	dates := map[string]any{"source": s.config().Dates.Source}
	if row.checked > 0 {
		dates["checkedAt"] = time.Unix(row.checked, 0).UTC()
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"complete": p.complete, "entities": len(p.units), "states": states, "soonDays": *s.config().SoonDays,
		"trend": s.trend(p.units, p.view.key.today), "list": map[string]any{"show": p.show, "items": items, "total": total}, "environments": envs, "dates": dates})
}

// handleExport answers what the page lists as CSV: a line for each piece of
// software of each entity.
func (s *server) handleExport(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("show") == showTeams {
		s.exportTeams(w, r)
		return
	}
	p, ok := s.see(w, r)
	if !ok {
		return
	}
	// By software, a state is the software's and not the entity's.
	bySoftware := p.show == showSoftware || p.show == showAllowed
	state := p.state
	if bySoftware {
		p.state = ""
	}
	cw, write := csvFile(w, p.view.key.today)
	write("entity", "title", "owner", "system", "domain", "running", "software", "version", "release", "category", "state", "supported_until", "days_left",
		"vendor_until", "company_reason", "move_to", "note")
	for _, u := range p.listed() {
		first := func(kind string) string {
			if i := slices.IndexFunc(u.Ancestors, func(a string) bool { return strings.HasPrefix(a, kind+":") }); i >= 0 {
				return u.Ancestors[i]
			}
			return ""
		}
		head := []string{u.Ref, u.Title, u.Owner, first("system"), first("domain"), strconv.FormatBool(u.how == howDeployed)}
		for _, l := range u.lines {
			if bySoftware && (state != "" && l.State != state || p.show == showAllowed && !l.allowed()) {
				continue
			}
			days, reason := "", ""
			if l.Days != nil {
				days = strconv.Itoa(*l.Days)
			}
			if l.Company != nil {
				reason = l.Company.Reason
			}
			write(append(slices.Clone(head), l.Title, l.Version, l.Release, l.Category, l.State, l.Until, days, l.Vendor, reason, l.MoveTo, "")...)
		}
		if !u.known && p.show != showAllowed && (!bySoftware || state == "" || state == stateUnknown) {
			write(append(slices.Clone(head), "", "", "", "", stateUnknown, "", "", "", "", "", u.why())...)
		}
	}
	cw.Flush()
}

// exportTeams answers how each team stood on a day as CSV.
func (s *server) exportTeams(w http.ResponseWriter, r *http.Request) {
	_, teams, last, _, ok := s.seeTeams(w, r)
	if !ok {
		return
	}
	cw, write := csvFile(w, "teams-"+last)
	n := strconv.Itoa
	write("day", "team", "title", "services", "out_of_support", "ending_soon", "not_known", "security_fixes_only", "supported", "no_end_announced")
	for _, t := range teams {
		o := refJSON{}
		if t.Owner != nil {
			o = *t.Owner
		}
		write(last, o.Ref, o.Title, n(t.All), n(t.Ended), n(t.Soon), n(t.Unknown), n(t.Security), n(t.Supported), n(t.NoEnd))
	}
	cw.Flush()
}

func csvFile(w http.ResponseWriter, name string) (*csv.Writer, func(line ...string)) {
	h := w.Header()
	h.Set("Content-Type", "text/csv; charset=utf-8")
	h.Set("Content-Disposition", `attachment; filename="end-of-life-`+name+`.csv"`)
	h.Set("Cache-Control", "no-store")
	cw := csv.NewWriter(w)
	return cw, func(line ...string) {
		for i := range line {
			line[i] = csvSafe(line[i])
		}
		cw.Write(line)
	}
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
