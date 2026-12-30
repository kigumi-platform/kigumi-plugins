package main

import (
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
)

const (
	defChanges = 50
	maxChanges = 200
)

type standingJSON struct {
	State state  `json:"state"`
	Level string `json:"level,omitempty"`
	Score *int   `json:"score,omitempty"`
}

func (p place) json() standingJSON {
	out := standingJSON{State: p.state, Level: p.level}
	if p.score >= 0 {
		out.Score = &p.score
	}
	return out
}

type resultJSON struct {
	Scorecard string `json:"scorecard"`
	standingJSON
	Since  time.Time         `json:"since"`
	Next   *nextJSON         `json:"next,omitempty"`
	Checks []checkResultJSON `json:"checks"`
}

// nextJSON is what it takes to reach the level above.
type nextJSON struct {
	Level  string   `json:"level"`
	Score  *int     `json:"score,omitempty"`
	Checks []string `json:"checks"`
}

// next is what it takes from p to the level above on c, nil at the highest
// and where there is no level.
func (c *card) next(p place, checks []keptCheck) *nextJSON {
	at := c.scale.index(p.level) + 1 // the first, below it
	if p.state != rated || at >= len(c.scale.levels) {
		return nil
	}
	l := c.scale.levels[at]
	out := &nextJSON{Level: l.ID, Checks: []string{}}
	if c.method == byScore && l.MinScore != nil && p.score < *l.MinScore {
		out.Score = l.MinScore
	}
	open := map[string]bool{}
	for _, k := range checks {
		open[k.ID] = k.Status == failed || k.Status == notKnown
	}
	var needed, more []*check
	for _, k := range c.checks {
		switch {
		case !open[k.id]:
		case k.level >= 0 && k.level <= at:
			needed = append(needed, k)
		case out.Score != nil:
			more = append(more, k)
		}
	}
	slices.SortStableFunc(needed, func(a, b *check) int { return a.level - b.level })
	slices.SortStableFunc(more, func(a, b *check) int { return b.weight - a.weight })
	for _, k := range append(needed, more...) {
		out.Checks = append(out.Checks, k.id)
	}
	return out
}

type checkResultJSON struct {
	keptCheck
	Facts []factJSON `json:"facts,omitempty"`
}

type factJSON struct {
	Name       string          `json:"name"`
	Value      json.RawMessage `json:"value,omitempty"`
	Sensitive  bool            `json:"sensitive,omitempty"`
	ObservedAt time.Time       `json:"observedAt"`
	URL        string          `json:"url,omitempty"`
}

// reader answers the ref the request names, once it is clear that the person
// can read that entity, and the scorecards they can read.
func (s *server) reader(w http.ResponseWriter, r *http.Request) (ref string, can map[string]bool, ok bool) {
	identity := r.Header.Get("X-Kigumi-Identity")
	if identity == "" {
		writeError(w, http.StatusUnauthorized, "unauthorized", "sign in to see results")
		return "", nil, false
	}
	ref = strings.ToLower(r.PathValue("kind")) + ":" + r.PathValue("namespace") + "/" + r.PathValue("name")
	b, err := s.catalog.ReadAs(r.Context(), ref, identity)
	if err == nil {
		var e *entity
		if e, err = readEntity(b); err == nil {
			ref = e.ref()
			can, err = s.readable(r.Context(), identity, cardKind)
		}
	}
	switch {
	case errors.Is(err, catalog.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "no entity "+ref)
	case err != nil:
		slog.WarnContext(r.Context(), "cannot tell what the person can read", "err", err)
		writeError(w, http.StatusServiceUnavailable, "unavailable", "the catalog can't be read right now")
	}
	return ref, can, err == nil
}

func (s *server) storeError(w http.ResponseWriter, r *http.Request, err error) {
	slog.WarnContext(r.Context(), "cannot read results", "err", err)
	writeError(w, http.StatusServiceUnavailable, "store_unavailable", "Results can't be read right now. Try again.")
}

func (s *server) handleResults(w http.ResponseWriter, r *http.Request) {
	if items, complete, _, ok := s.resultsOf(w, r); ok {
		writeJSON(w, http.StatusOK, map[string]any{"items": items, "complete": complete})
	}
}

// resultsOf are the results of the entity r names on the scorecards the
// person can read, by title, or it writes why there are none.
func (s *server) resultsOf(w http.ResponseWriter, r *http.Request) (items []resultJSON, complete bool, st *set, ok bool) {
	ref, can, ok := s.reader(w, r)
	if !ok {
		return nil, false, nil, false
	}
	if st, ok = s.loadSet(w, r); !ok {
		return nil, false, nil, false
	}
	all, err := s.rec.of(r.Context(), ref)
	if err != nil {
		s.storeError(w, r, err)
		return nil, false, nil, false
	}
	swept, err := s.rec.sweeps(r.Context())
	if err != nil {
		s.storeError(w, r, err)
		return nil, false, nil, false
	}
	complete = true
	names := map[string]bool{}
	for card, c := range st.cards {
		if can[card] {
			_, ok := swept[card]
			complete = complete && ok
			for _, n := range c.facts() {
				names[n] = true
			}
		}
	}
	known, err := s.rec.facts(r.Context(), []string{ref}, slices.Sorted(maps.Keys(names)))
	if err != nil {
		s.storeError(w, r, err)
		return nil, false, nil, false
	}
	items = []resultJSON{}
	for _, k := range all {
		// One with a problem is not applied, so it is not shown.
		c := st.cards[k.card]
		if c == nil || !can[k.card] || k.level != "" && c.scale.index(k.level) < 0 {
			continue
		}
		items = append(items, s.resultJSON(st.facts, c, ref, k, known))
	}
	slices.SortFunc(items, func(a, b resultJSON) int {
		if n := strings.Compare(strings.ToLower(st.cards[a.Scorecard].title), strings.ToLower(st.cards[b.Scorecard].title)); n != 0 {
			return n
		}
		return strings.Compare(a.Scorecard, b.Scorecard)
	})
	return items, complete, st, true
}

func (s *server) resultJSON(reg *registry, c *card, ref string, k kept, known map[factKey]heard) resultJSON {
	out := resultJSON{Scorecard: k.card, standingJSON: k.place.json(), Since: k.since.UTC(), Checks: []checkResultJSON{}}
	var checks []keptCheck
	json.Unmarshal([]byte(k.checks), &checks)
	out.Next = c.next(k.place, checks)
	for _, kc := range checks {
		cr := checkResultJSON{keptCheck: kc}
		if i := slices.IndexFunc(c.checks, func(x *check) bool { return x.id == kc.ID }); i >= 0 && kc.Status != notApplicable {
			seen := map[string]bool{}
			for _, x := range c.checks[i].exprs() {
				for _, n := range x.facts {
					if seen[n] {
						continue
					}
					seen[n] = true
					if h, ok := s.pick(reg, ref, n, known); ok {
						f := factJSON{Name: n, ObservedAt: h.observedAt.UTC(), URL: h.url, Sensitive: reg.facts[n].Sensitive}
						if !f.Sensitive {
							f.Value = json.RawMessage(h.value)
						} else {
							f.URL = ""
						}
						cr.Facts = append(cr.Facts, f)
					}
				}
			}
		}
		out.Checks = append(out.Checks, cr)
	}
	return out
}

// pick is the kept value that counts for a fact, as factsOf chooses it.
func (s *server) pick(reg *registry, ref, name string, known map[factKey]heard) (out heard, ok bool) {
	for _, p := range reg.sources[name] {
		h, had := known[factKey{ref, name, p}]
		if !had || s.now().Sub(h.observedAt) > reg.facts[name].MaxAge {
			continue
		}
		if !ok || out.value == "null" && h.value != "null" {
			out, ok = h, true
		}
	}
	return out, ok
}

func (s *server) handleChanges(w http.ResponseWriter, r *http.Request) {
	limit := defChanges
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > maxChanges {
			writeError(w, http.StatusBadRequest, "bad_request", "limit is 1 to 200")
			return
		}
		limit = n
	}
	card := r.URL.Query().Get("scorecard")
	if card == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "scorecard is required: a Scorecard's full ref")
		return
	}
	ref, can, ok := s.reader(w, r)
	if !ok {
		return
	}
	if !can[card] {
		writeError(w, http.StatusNotFound, "not_found", "no scorecard "+card)
		return
	}
	ms, err := s.rec.changes(r.Context(), card, ref, limit)
	if err != nil {
		s.storeError(w, r, err)
		return
	}
	type changeJSON struct {
		At     time.Time    `json:"at"`
		From   standingJSON `json:"from"`
		To     standingJSON `json:"to"`
		Reason string       `json:"reason"`
	}
	items := []changeJSON{}
	for _, m := range ms {
		items = append(items, changeJSON{m.at.UTC(), m.from.json(), m.to.json(), m.reason})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}
