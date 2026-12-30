package main

import (
	"cmp"
	"context"
	"encoding/csv"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/audit"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
)

// The Scorecards page: how the entities a person can read do on one
// scorecard. Every number is counted from those entities alone, so it never
// tells of one they can't see.

const (
	boardTTL    = 10 * time.Second
	boardStale  = 30 * time.Second
	boardUnused = time.Minute
	bigOutline  = 1000 // entities, from which the catalog's list is kept to ask whether it changed
	maxGroups   = 200
	defEntities = 25
	maxEntities = 200
	maxSearch   = 200
	// checkGap is the least time between two "Check again" of a scorecard.
	checkGap = time.Minute
)

// groupKinds are what the page groups by, and the kind of each.
var groupKinds = map[string]string{"owner": "", "system": "system", "domain": "domain"}

func (s *server) permCheck() string { return s.name + ".check.start" }
func (s *server) typeCheck() string { return s.name + ".check.start" }

// ---- a scorecard's results, kept for a moment ----

// stand is an entity's result, as small as the page needs it: a large
// catalog has many.
type stand struct {
	place
	at       int    // its place in standings
	statuses string // of the card's checks in order, a letter each
	goals    string
	since    time.Time
}

// letters are the statuses in a stand.
var letters = map[status]byte{passed: 'p', failed: 'f', notKnown: 'u', exempted: 'e', notApplicable: 'n', upcoming: 'c'}

var statusOf = func() map[byte]status {
	out := map[byte]status{}
	for s, l := range letters {
		out[l] = s
	}
	return out
}()

// board is the results on a scorecard, by entity.
type board struct {
	mu     sync.Mutex
	stands map[string]*stand
	kinds  []string
	read   time.Time
	again  bool      // being read again
	used   time.Time // guarded by boards.mu
}

// boards keeps them for boardTTL, so that many people on the page read the
// database once. After that they are read again while people still get the
// last ones, up to boardStale old, so that nobody waits for a big catalog's.
type boards struct {
	mu    sync.Mutex
	items map[string]*board
}

// board answers the results on c, worked out for the whole catalog at swept.
func (s *server) board(ctx context.Context, c *card, swept time.Time) (*board, error) {
	// Another scale, other checks and a new sweep are another board.
	key := c.ref + " " + swept.String()
	for _, l := range c.scale.levels {
		key += " " + l.ID
	}
	for _, k := range c.checks {
		key += "/" + k.id
	}
	now := time.Now()
	s.boards.mu.Lock()
	if s.boards.items == nil {
		s.boards.items = map[string]*board{}
	}
	maps.DeleteFunc(s.boards.items, func(_ string, b *board) bool { return now.Sub(b.used) > boardUnused })
	b := s.boards.items[key]
	if b == nil {
		b = &board{}
		s.boards.items[key] = b
	}
	b.used = now
	s.boards.mu.Unlock()

	b.mu.Lock()
	defer b.mu.Unlock()
	if age := now.Sub(b.read); b.stands != nil && age < boardStale {
		if age >= boardTTL && !b.again {
			b.again = true
			go func() {
				ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), boardStale)
				defer cancel()
				stands, kinds, err := s.readBoard(ctx, c)
				b.mu.Lock()
				defer b.mu.Unlock()
				b.again = false
				if err != nil {
					slog.WarnContext(ctx, "cannot read a scorecard's results again", "scorecard", c.ref, "err", err)
					return
				}
				b.stands, b.kinds, b.read = stands, kinds, now
			}()
		}
		return &board{stands: b.stands, kinds: b.kinds, read: b.read}, nil
	}
	stands, kinds, err := s.readBoard(ctx, c)
	if err != nil {
		return nil, err
	}
	b.stands, b.kinds, b.read = stands, kinds, now
	return &board{stands: stands, kinds: kinds, read: now}, nil
}

// readBoard reads the results on c from the database, and the kinds they
// are of.
func (s *server) readBoard(ctx context.Context, c *card) (map[string]*stand, []string, error) {
	index := map[string]int{}
	for i, k := range c.checks {
		index[k.id] = i
	}
	stands, kinds := map[string]*stand{}, map[string]bool{}
	err := s.rec.stands(ctx, c.ref, func(w row) {
		at, ok := c.standing(w.place)
		if !ok {
			return
		}
		st := []byte(strings.Repeat("n", len(c.checks)))
		for _, k := range w.kept() {
			if i, ok := index[k.ID]; ok {
				st[i] = letters[k.Status]
			}
		}
		stands[w.entity] = &stand{place: w.place, at: at, statuses: string(st), goals: w.goals, since: w.since}
		kind, _, _ := strings.Cut(w.entity, ":")
		kinds[kind] = true
	})
	return stands, slices.Sorted(maps.Keys(kinds)), err
}

// standingAt is one of the places an entity can have on a scorecard, with
// how many do.
type standingAt struct {
	State    string `json:"state"` // notEnoughData, unrated or rated
	Level    string `json:"level,omitempty"`
	Entities int    `json:"entities"`
}

const unratedState = "unrated" // rated, below the first level

// standings are the places on c, the lowest first.
func (c *card) standings() []standingAt {
	out := []standingAt{{State: string(notEnoughData)}, {State: unratedState}}
	for _, l := range c.scale.levels {
		out = append(out, standingAt{State: string(rated), Level: l.ID})
	}
	return out
}

// standing is where p is in standings; not ok for one that doesn't count:
// nothing applies to it, or its level is gone and it waits to be measured
// again.
func (c *card) standing(p place) (int, bool) {
	switch {
	case p.state == notEnoughData:
		return 0, true
	case p.state != rated:
		return 0, false
	case p.level == "":
		return 1, true
	}
	i := c.scale.index(p.level)
	return i + 2, i >= 0
}

// ---- the question ----

// asked is what the page asks for.
type asked struct {
	by            string
	owner, within string
	level, state  string
	check, q      string
	page, limit   int
}

func readAsked(q url.Values) (a asked, problem string) {
	a = asked{by: cmp.Or(q.Get("by"), "system"), owner: strings.ToLower(q.Get("owner")), within: strings.ToLower(q.Get("within")),
		level: q.Get("level"), state: q.Get("state"), check: q.Get("check"), q: strings.ToLower(strings.TrimSpace(q.Get("q"))), page: 1, limit: defEntities}
	if _, ok := groupKinds[a.by]; !ok {
		return a, "by is system, domain or owner"
	}
	if a.state != "" && a.state != unratedState && a.state != string(notEnoughData) {
		return a, "state is unrated or notEnoughData"
	}
	if len(a.q) > maxSearch {
		return a, "q is at most 200 characters"
	}
	for _, n := range []struct {
		name string
		to   *int
		most int
	}{{"page", &a.page, 1 << 20}, {"limit", &a.limit, maxEntities}} {
		if v := q.Get(n.name); v != "" {
			x, err := strconv.Atoi(v)
			if err != nil || x < 1 || x > n.most {
				return a, n.name + " is 1 to " + strconv.Itoa(n.most)
			}
			*n.to = x
		}
	}
	return a, ""
}

// seen is an entity the person can read, with its result.
type seen struct {
	catalog.OutlineItem
	*stand
}

// view is what a person sees of a scorecard.
type view struct {
	card     *card
	cards    []*card // all they can read, in the page's order
	asked    asked
	swept    sweep
	complete bool
	scoped   []seen // what owner, within and q select
	listed   []seen // of those, what level, state and check do, most to do first
	titles   map[string]string
	read     time.Time // when the results were read
}

// see answers the page's question, or writes why it can't. A nil card is a
// person who can read no scorecard. meanwhile, if any, is called with the
// scorecard as soon as it is known, for what else to ask about it.
func (s *server) see(w http.ResponseWriter, r *http.Request, meanwhile func(*card)) (*view, bool) {
	a, problem := readAsked(r.URL.Query())
	if problem != "" {
		writeError(w, http.StatusBadRequest, "bad_request", problem)
		return nil, false
	}
	cards, ok := s.cardsFor(w, r)
	if !ok {
		return nil, false
	}
	v := &view{cards: cards, asked: a, complete: true}
	if ref := r.URL.Query().Get("scorecard"); ref != "" {
		i := slices.IndexFunc(cards, func(c *card) bool { return c.ref == ref })
		if i < 0 {
			writeError(w, http.StatusNotFound, "not_found", "no scorecard "+ref)
			return nil, false
		}
		v.card = cards[i]
	} else if len(cards) > 0 {
		v.card = cards[0]
	}
	if v.card == nil {
		return v, true
	}
	if meanwhile != nil {
		meanwhile(v.card)
	}
	swept, err := s.rec.sweeps(r.Context())
	if err != nil {
		s.storeError(w, r, err)
		return nil, false
	}
	v.swept = swept[v.card.ref]
	b, err := s.board(r.Context(), v.card, v.swept.at)
	if err != nil {
		s.storeError(w, r, err)
		return nil, false
	}
	v.read = b.read
	// With what they belong to, for its titles.
	kinds := slices.Compact(slices.Sorted(slices.Values(append([]string{"domain", "group", "system"}, b.kinds...))))
	out, err := s.catalog.Outline(r.Context(), r.Header.Get("X-Kigumi-Identity"), s.outline.Load(), kinds...)
	if err != nil {
		s.catalogError(w, r, err)
		return nil, false
	}
	if len(out.Items) >= bigOutline {
		s.outline.Store(out)
	}
	v.complete = out.Complete && !v.swept.at.IsZero()
	v.titles = map[string]string{}
	for _, e := range out.Items {
		if e.Title != "" {
			v.titles[e.Ref] = e.Title
		}
		st := b.stands[e.Ref]
		if st == nil || a.owner != "" && e.Owner != a.owner || a.within != "" && !slices.Contains(e.Ancestors, a.within) ||
			a.q != "" && !strings.Contains(e.Ref, a.q) && !strings.Contains(strings.ToLower(e.Title), a.q) {
			continue
		}
		v.scoped = append(v.scoped, seen{e, st})
	}
	check := slices.IndexFunc(v.card.checks, func(k *check) bool { return k.id == a.check })
	for _, e := range v.scoped {
		if a.level != "" && e.level != a.level || a.state == unratedState && e.at != 1 || a.state == string(notEnoughData) && e.at != 0 {
			continue
		}
		if a.check != "" && (check < 0 || !open(e.statuses[check])) {
			continue
		}
		v.listed = append(v.listed, e)
	}
	slices.SortFunc(v.listed, func(a, b seen) int {
		return cmp.Or(cmp.Compare(a.at, b.at), cmp.Compare(a.score, b.score), strings.Compare(a.Ref, b.Ref))
	})
	return v, true
}

// open reports whether a check is still to fix.
func open(letter byte) bool { return letter == 'f' || letter == 'u' }

// cardsFor are the scorecards the person can read: the platform's own, as
// its level is the badge, then by title.
func (s *server) cardsFor(w http.ResponseWriter, r *http.Request) ([]*card, bool) {
	identity := r.Header.Get("X-Kigumi-Identity")
	if identity == "" {
		writeError(w, http.StatusUnauthorized, "unauthorized", "sign in to see scorecards")
		return nil, false
	}
	can, err := s.readable(r.Context(), identity, cardKind)
	if err != nil {
		s.catalogError(w, r, err)
		return nil, false
	}
	st, ok := s.loadSet(w, r)
	if !ok {
		return nil, false
	}
	var out []*card
	for ref, c := range st.cards {
		if can[ref] {
			out = append(out, c)
		}
	}
	slices.SortFunc(out, func(a, b *card) int {
		if a.badge != b.badge {
			if a.badge {
				return -1
			}
			return 1
		}
		return cmp.Or(strings.Compare(strings.ToLower(a.title), strings.ToLower(b.title)), strings.Compare(a.ref, b.ref))
	})
	return out, true
}

func (s *server) catalogError(w http.ResponseWriter, r *http.Request, err error) {
	slog.WarnContext(r.Context(), "cannot tell what the person can read", "err", err)
	writeError(w, http.StatusServiceUnavailable, "unavailable", "the catalog can't be read right now")
}

// ---- the answer ----

type goalJSON struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Level    string `json:"level"`
	By       string `json:"by"`
	Percent  int    `json:"percent"`
	Entities int    `json:"entities"` // that it is for
	Needed   int    `json:"needed"`
	Reached  int    `json:"reached"`
	State    string `json:"state"` // reached, open or missed
}

// counts reports whether g is for the entity st is of.
func (g *goal) counts(st *stand) bool {
	return g.all() || slices.Contains(strings.Fields(st.goals), g.id)
}

// goals are c's, counted over es.
func (c *card) progress(es []seen, now time.Time) []goalJSON {
	out := []goalJSON{}
	for _, g := range c.goals {
		j := goalJSON{ID: g.id, Title: g.title, Level: c.scale.levels[g.level].ID, By: g.by.Format(time.DateOnly), Percent: g.percent, State: "open"}
		for _, e := range es {
			if !g.counts(e.stand) {
				continue
			}
			j.Entities++
			if e.at >= g.level+2 {
				j.Reached++
			}
		}
		j.Needed = (j.Entities*g.percent + 99) / 100 // rounded up
		switch {
		case j.Entities > 0 && j.Reached >= j.Needed:
			j.State = "reached"
		case day(now).After(g.by):
			j.State = "missed"
		}
		out = append(out, j)
	}
	return out
}

type groupJSON struct {
	Ref      string `json:"ref,omitempty"` // none for the entities without one
	Title    string `json:"title,omitempty"`
	Entities int    `json:"entities"`
	Counts   []int  `json:"counts"` // as standings has them
}

// groups counts es by what they belong to, most to do first. An entity
// counts in every system or domain it is inside, at any depth, so that a
// domain's row is the same as the page narrowed to it.
func (v *view) groups(n int) []groupJSON {
	by := map[string]*groupJSON{}
	add := func(ref string, at int) {
		g := by[ref]
		if g == nil {
			g = &groupJSON{Ref: ref, Title: v.titles[ref], Counts: make([]int, n)}
			by[ref] = g
		}
		g.Entities++
		g.Counts[at]++
	}
	kind := groupKinds[v.asked.by]
	for _, e := range v.scoped {
		if kind == "" {
			add(e.Owner, e.at)
			continue
		}
		had := false
		for _, a := range e.Ancestors {
			if strings.HasPrefix(a, kind+":") {
				add(a, e.at)
				had = true
			}
		}
		if !had {
			add("", e.at)
		}
	}
	out := []groupJSON{}
	for _, g := range by {
		out = append(out, *g)
	}
	slices.SortFunc(out, func(a, b groupJSON) int {
		for i := range a.Counts[:n-1] { // the most at the lowest
			if a.Counts[i] != b.Counts[i] {
				return b.Counts[i] - a.Counts[i]
			}
		}
		return strings.Compare(a.Ref, b.Ref)
	})
	return out
}

type entityJSON struct {
	Ref        string `json:"ref"`
	Title      string `json:"title,omitempty"`
	Owner      string `json:"owner,omitempty"`
	OwnerTitle string `json:"ownerTitle,omitempty"`
	standingJSON
	Since   time.Time `json:"since"`
	Passing int       `json:"passing"`
	Counted int       `json:"counted"`
	Next    *nextJSON `json:"next,omitempty"`
}

func (v *view) entity(e seen) entityJSON {
	out := entityJSON{Ref: e.Ref, Title: e.Title, Owner: e.Owner, OwnerTitle: v.titles[e.Owner], standingJSON: e.place.json(), Since: e.since.UTC()}
	ks := make([]keptCheck, len(v.card.checks))
	for i, k := range v.card.checks {
		l := e.statuses[i]
		ks[i] = keptCheck{ID: k.id, Status: statusOf[l]}
		if l != 'n' && l != 'c' {
			out.Counted++
		}
		if l == 'p' || l == 'e' {
			out.Passing++
		}
	}
	out.Next = v.card.next(e.place, ks)
	return out
}

type checkCount struct {
	ID      string `json:"id"`
	Failing int    `json:"failing"`
	Unknown int    `json:"unknown"`
	Counted int    `json:"counted"`
}

// counts are how many of es each check is open for, the most first.
func (v *view) counts() []checkCount {
	out := make([]checkCount, len(v.card.checks))
	for i, k := range v.card.checks {
		out[i].ID = k.id
		for _, e := range v.scoped {
			switch e.statuses[i] {
			case 'f':
				out[i].Failing++
			case 'u':
				out[i].Unknown++
			case 'n', 'c':
				continue
			}
			out[i].Counted++
		}
	}
	slices.SortStableFunc(out, func(a, b checkCount) int { return cmp.Or(b.Failing-a.Failing, b.Unknown-a.Unknown) })
	return out
}

// handleOverview answers the whole page at once.
func (s *server) handleOverview(w http.ResponseWriter, r *http.Request) {
	canCheck := make(chan bool, 1)
	v, ok := s.see(w, r, func(c *card) {
		go func() { canCheck <- s.mayCheck(r, c) == nil }()
	})
	if !ok {
		return
	}
	type named struct {
		Ref   string `json:"ref"`
		Title string `json:"title"`
	}
	cards := []named{}
	for _, c := range v.cards {
		cards = append(cards, named{c.ref, c.title})
	}
	out := map[string]any{"scorecards": cards, "complete": v.complete}
	if v.card == nil {
		writeJSON(w, http.StatusOK, out)
		return
	}
	asks, err := s.rec.asks(r.Context())
	if err != nil {
		s.storeError(w, r, err)
		return
	}
	standings := v.card.standings()
	for _, e := range v.scoped {
		standings[e.at].Entities++
	}
	groups := v.groups(len(standings))
	items := []entityJSON{}
	from := min((v.asked.page-1)*v.asked.limit, len(v.listed))
	for _, e := range v.listed[from:min(from+v.asked.limit, len(v.listed))] {
		items = append(items, v.entity(e))
	}
	out["scorecard"] = v.card.json(s.now())
	if !v.swept.at.IsZero() {
		out["checkedAt"] = v.swept.at.UTC()
	}
	out["age"] = max(0, time.Since(v.read).Seconds())
	out["checking"] = asks[v.card.ref] != 0
	out["canCheck"] = <-canCheck
	out["entities"] = len(v.scoped)
	out["standings"] = standings
	out["goals"] = v.card.progress(v.scoped, s.now())
	out["checks"] = v.counts()
	out["groups"] = map[string]any{"by": v.asked.by, "items": groups[:min(len(groups), maxGroups)], "total": len(groups)}
	out["list"] = map[string]any{"items": items, "total": len(v.listed)}
	// The names of what the page is narrowed to.
	names := map[string]string{}
	for _, ref := range []string{v.asked.owner, v.asked.within} {
		if t := v.titles[ref]; t != "" {
			names[ref] = t
		}
	}
	out["titles"] = names
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}

// handleExport answers the entities the page lists, every page of them, as
// CSV.
func (s *server) handleExport(w http.ResponseWriter, r *http.Request) {
	v, ok := s.see(w, r, nil)
	if !ok {
		return
	}
	if v.card == nil {
		writeError(w, http.StatusNotFound, "not_found", "no scorecard")
		return
	}
	_, name, _ := strings.Cut(v.card.ref, "/")
	h := w.Header()
	h.Set("Content-Type", "text/csv; charset=utf-8")
	h.Set("Content-Disposition", `attachment; filename="scorecard-`+name+"-"+s.now().Format(time.DateOnly)+`.csv"`)
	h.Set("Cache-Control", "no-store")
	cw := csv.NewWriter(w)
	cw.Write([]string{"scorecard", "entity", "title", "owner", "system", "domain", "state", "level", "score", "since", "checks_passing", "checks_counted", "to_fix"})
	for _, e := range v.listed {
		j := v.entity(e)
		first := func(kind string) string {
			if i := slices.IndexFunc(e.Ancestors, func(a string) bool { return strings.HasPrefix(a, kind+":") }); i >= 0 {
				return e.Ancestors[i]
			}
			return ""
		}
		var fix []string
		for i, k := range v.card.checks {
			if open(e.statuses[i]) {
				fix = append(fix, k.id)
			}
		}
		score := ""
		if j.Score != nil {
			score = strconv.Itoa(*j.Score)
		}
		line := []string{v.card.ref, e.Ref, e.Title, e.Owner, first("system"), first("domain"), v.card.standings()[e.at].State, e.level, score,
			j.Since.Format(time.RFC3339), strconv.Itoa(j.Passing), strconv.Itoa(j.Counted), strings.Join(fix, " ")}
		for i := range line {
			line[i] = csvSafe(line[i])
		}
		cw.Write(line)
	}
	cw.Flush()
}

// csvSafe keeps a spreadsheet from running a cell as a formula.
func csvSafe(v string) string {
	if v != "" && strings.ContainsRune("=+-@\t\r", rune(v[0])) {
		return "'" + v
	}
	return v
}

// ---- Check again ----

var errMayNot = errors.New("may not")

// mayCheck is nil when the person can have c applied again.
func (s *server) mayCheck(r *http.Request, c *card) error {
	ok, err := s.authz.Allowed(r.Context(), r.Header.Get("X-Kigumi-Identity"), authz.Check{Permission: s.permCheck(),
		Resource: &authz.Resource{Type: "catalog-entity", Ref: c.ref}})
	if err == nil && !ok {
		return errMayNot
	}
	return err
}

// handleCheck has a scorecard applied to the whole catalog now, rather than
// within the hour.
func (s *server) handleCheck(w http.ResponseWriter, r *http.Request) {
	cards, ok := s.cardsFor(w, r)
	if !ok {
		return
	}
	ref := r.URL.Query().Get("scorecard")
	i := slices.IndexFunc(cards, func(c *card) bool { return c.ref == ref })
	if i < 0 {
		writeError(w, http.StatusNotFound, "not_found", "no scorecard "+ref)
		return
	}
	switch err := s.mayCheck(r, cards[i]); {
	case errors.Is(err, errMayNot):
		writeError(w, http.StatusForbidden, "forbidden", "You don't have permission to check this scorecard again. Ask an administrator.")
		return
	case err != nil:
		slog.WarnContext(r.Context(), "cannot check permissions", "err", err)
		writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "Your permissions can't be checked right now. Try again.")
		return
	}
	asks, err := s.rec.asks(r.Context())
	var swept map[string]sweep
	if err == nil {
		swept, err = s.rec.sweeps(r.Context())
	}
	if err != nil {
		s.storeError(w, r, err)
		return
	}
	if asks[ref] != 0 { // someone did already
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if left := checkGap - s.now().Sub(swept[ref].at); left > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int(left.Seconds())+1))
		writeError(w, http.StatusTooManyRequests, "too_many_requests", "It was checked less than a minute ago. Try again in a minute.")
		return
	}
	_, rest, _ := strings.Cut(ref, ":")
	ns, name, _ := strings.Cut(rest, "/")
	if err := s.audit.Record(r.Context(), r, audit.Event{Type: s.typeCheck(), Outcome: audit.Success,
		Resource: &audit.Resource{Type: "entity", Kind: "Scorecard", Namespace: ns, Name: name}}); err != nil {
		slog.ErrorContext(r.Context(), "not checking again: the audit trail did not record it", "err", err)
		writeError(w, http.StatusServiceUnavailable, "audit_unavailable", "This can't be recorded in the audit trail right now, so it wasn't started. Try again.")
		return
	}
	if err := s.rec.ask(r.Context(), ref, s.now()); err != nil {
		s.storeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}
