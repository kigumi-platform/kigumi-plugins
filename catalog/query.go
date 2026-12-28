package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/identity"
)

const (
	queryLimit    = 20
	queryMaxLimit = 100
	maxQueryText  = 256 // the longest q
	maxCursorLen  = 1024
)

// found is an entity a search shows, with the answer to whether the user may
// read it and what it relates to, which says what of it they may see.
type found struct {
	e  *Entity
	rs *readSet
	// starred is an entity the user starred, listed first (see starredHits).
	starred bool
}

// errIdentityDown is core's keys, which say who the user is, not reachable.
var errIdentityDown = errors.New("cannot check who the user is")

// who is the user a selector is applied for: nil for a call without one,
// for a guest, and when m asks for neither me nor my-groups, so that a
// selector that does not care never depends on knowing. An invalid token
// is identity.ErrInvalid, and core's keys being down errIdentityDown. Only
// the verified token says who the user is, never a parameter.
func (s *server) who(ctx context.Context, token string, x *index, m *entitymatch.Match) (*entitymatch.Identity, error) {
	if !m.UsesIdentity() {
		return nil, nil
	}
	sub, err := s.signedIn(ctx, token)
	if sub == "" {
		return nil, err
	}
	return x.whoIs(sub), nil
}

// signedIn is the ref of the user the identity token says, "" for none (no
// token, no core to check it with) and for a guest. An invalid token is
// identity.ErrInvalid, and core's keys being down errIdentityDown.
func (s *server) signedIn(ctx context.Context, token string) (string, error) {
	if token == "" || s.core == "" {
		return "", nil
	}
	s.idMu.Lock()
	if s.verifier == nil || s.verifierCore != s.core || s.verifierName != s.name {
		s.verifier, s.verifierCore, s.verifierName = identity.NewVerifier(s.core, s.name, nil), s.core, s.name
	}
	v := s.verifier
	s.idMu.Unlock()
	id, err := v.Verify(ctx, token)
	switch {
	case errors.Is(err, identity.ErrUnavailable):
		return "", errIdentityDown
	case err != nil:
		return "", err
	case id.Guest:
		return "", nil
	}
	return id.Sub, nil
}

// starrer is the user whose stars a call with the identity token reads: a
// signed-in user, never a guest or a service account, else "".
func (s *server) starrer(ctx context.Context, token string) (string, error) {
	sub, err := s.signedIn(ctx, token)
	if !strings.HasPrefix(sub, "user:") {
		sub = ""
	}
	return sub, err
}

// problemCounts is how many problems each entity of x has, as the validators
// last said; it is kept until the index or what they said changes.
func (s *server) problemCounts(x *index) problemCounts {
	v := s.validated.Load()
	if c := s.counts.Load(); c != nil && c.x == x && c.v == v {
		return c.counts
	}
	out := problemCounts{}
	for _, p := range s.problems(x) {
		if p.Entity == "" {
			continue
		}
		c := out[p.Entity]
		c[0]++
		if p.Severity != "warning" {
			c[1]++
		}
		out[p.Entity] = c
	}
	s.counts.Store(&countsCache{x, v, out})
	return out
}

// countsCache is problemCounts for the index and validators' answer it was
// made from.
type countsCache struct {
	x      *index
	v      *validated
	counts problemCounts
}

// search runs a selector search for the caller: up to limit entities that
// the user whose identity is token may read (every one for a call without
// a user), best first after the cursor, and the cursor of the next page,
// "" for none. With stars (the user's, asked for: non-nil), the starred
// entities come first (starredHits). Permissions are asked for in batches,
// and no more of them than a page needs. It fails closed:
// authz.ErrUnavailable. With discover, the page also has the entities
// the user may only find (catalog.entity.discover) that finding finds, as
// the list finds them: only when m is narrowed by findBy alone, and text is
// in their name or title (foundBy); rs.limited says which they are.
func (s *server) search(ctx context.Context, token string, x *index, m entitymatch.Match, who *entitymatch.Identity, text string, limit int, cur string, discover bool, stars []string) (page []found, next string, err error) {
	words := tokens(text)
	discover = discover && token != "" && findableBy(m)
	rm := x.resolveKinds(m)
	counts := s.problemCounts(x)
	// The selector is the caller's, so it is applied to the entity as the
	// user may see it, never to what is redacted from them: else selecting
	// by an owner or relation they cannot see would tell them it is there.
	// What they may read is known only after the index narrows down, with
	// the match widened on the whole entity, so each readable entity is then
	// tested with all of it on its view (onView).
	narrowed := widened(rm)
	hits := x.search(&narrowed, who, words, counts, discover)
	var first map[int]bool
	if stars != nil {
		if first, err = s.starredHits(ctx, token, x, rm, who, hits, len(words) == 0, counts, stars); err != nil {
			return nil, "", err
		}
		hits = starFirst(hits, first)
	}
	bound := bind(m, words, discover, x.refsAt(first), stars != nil)
	var after cursor
	if cur != "" {
		if after, err = decodeCursor(cur, bound); err != nil {
			return nil, "", err
		}
	}
	pos := 0
	if cur != "" {
		pos = x.after(hits, after)
	}
	var last hit
	more := false
	for size := pickerBatch; pos < len(hits) && !more; size = min(4*size, maxPickerBatch) {
		end := min(pos+size, len(hits))
		batch := make([]*Entity, 0, end-pos)
		for _, h := range hits[pos:end] {
			batch = append(batch, x.entities[h.at])
		}
		rs := &readSet{}
		if token != "" {
			if rs, err = s.readable(ctx, token, x, batch, ""); err != nil {
				return nil, "", err
			}
		}
		if discover {
			var hidden []*Entity
			for _, e := range batch {
				if !rs.can(e) {
					hidden = append(hidden, e)
				}
			}
			if err = s.discover(ctx, token, rs, hidden); err != nil {
				return nil, "", err
			}
		}
		for i, e := range batch {
			if !rs.can(e) && !(rs.limited(e) && foundBy(e, text)) || !x.onView(rm, who, e, rs, counts) {
				continue
			}
			if len(page) == limit {
				more = true // one is left beyond the page
				break
			}
			page = append(page, found{e, rs, first[hits[pos+i].at]})
			last = hits[pos+i]
		}
		pos = end
		// Entities remain that were not asked about: there may be more.
		more = more || len(page) == limit && pos < len(hits)
	}
	if more {
		next = cursor{bound, last.rank, last.at, x.entities[last.at].Ref()}.encode()
	}
	return page, next, nil
}

// findableBy is findable for a selector: whether it is narrowed by findBy
// alone, as its query-string form names its fields, with no not or filter,
// which have none.
func findableBy(m entitymatch.Match) bool {
	return len(m.Not) == 0 && !m.HasFilter() && findable(maps.Keys(m.Params()))
}

// starBoost lifts the rank of a starred hit above every other's.
const starBoost = 1 << 20

// starredHits are the places in the index of the hits that the user starred
// (stars) that they may read now and the whole selector takes on their view,
// as the page would show them: in hits' order, and with few (no search text)
// the first starredFirst of them. Only those are asked about, at once, so a
// star of an entity they may not read, or that is gone, changes nothing in
// the answer.
func (s *server) starredHits(ctx context.Context, token string, x *index, rm entitymatch.Match, who *entitymatch.Identity, hits []hit, few bool, counts problemCounts, stars []string) (map[int]bool, error) {
	if len(stars) == 0 {
		return nil, nil
	}
	starred := make(map[string]bool, len(stars))
	for _, r := range stars {
		starred[r] = true
	}
	var asked []*Entity
	var at []int
	for _, h := range hits {
		if e := x.entities[h.at]; starred[e.key()] {
			asked, at = append(asked, e), append(at, h.at)
		}
	}
	if len(asked) == 0 {
		return nil, nil
	}
	rs := &readSet{}
	if token != "" {
		var err error
		if rs, err = s.readable(ctx, token, x, asked, ""); err != nil {
			return nil, err
		}
	}
	out := map[int]bool{}
	for i, e := range asked {
		if few && len(out) == starredFirst {
			break
		}
		if rs.can(e) && x.onView(rm, who, e, rs, counts) {
			out[at[i]] = true
		}
	}
	return out, nil
}

// starFirst is hits with those at the places first lifted before the rest,
// each group keeping its order.
func starFirst(hits []hit, first map[int]bool) []hit {
	if len(first) == 0 {
		return hits
	}
	out := slices.Clone(hits)
	for i := range out {
		if first[out[i].at] {
			out[i].rank -= starBoost
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].before(out[j]) })
	return out
}

// refsAt is the refs of the entities at the places at, in index order.
func (x *index) refsAt(at map[int]bool) []string {
	places := slices.Sorted(maps.Keys(at))
	refs := make([]string, len(places))
	for i, p := range places {
		refs[i] = x.entities[p].key()
	}
	return refs
}

// handleQuery serves catalog.v1 queryEntities.
func (s *server) handleQuery(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	x := s.ready(w)
	if x == nil {
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes+1))
	if err != nil || len(body) > maxBodyBytes {
		writeError(w, http.StatusBadRequest, "bad_request", "the request body is unreadable or larger than 1 MiB")
		return
	}
	var req struct {
		Selector json.RawMessage `json:"selector"`
		Q        string          `json:"q"`
		Limit    *int            `json:"limit"`
		Cursor   string          `json:"cursor"`
		Starred  bool            `json:"starred"`
		Discover bool            `json:"discover"`
		Rows     bool            `json:"rows"`
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || dec.More() {
		msg := "the request body is not an object with selector, q, limit, cursor, starred, discover and rows"
		if err != nil {
			msg += ": " + err.Error()
		}
		writeError(w, http.StatusBadRequest, "bad_request", msg)
		return
	}
	m, err := parseSelector(req.Selector)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_selector", err.Error())
		return
	}
	limit := queryLimit
	if req.Limit != nil {
		limit = *req.Limit
		if limit < 1 || limit > queryMaxLimit {
			writeError(w, http.StatusBadRequest, "bad_param", "limit must be an integer from 1 to "+strconv.Itoa(queryMaxLimit))
			return
		}
	}
	if len(req.Q) > maxQueryText {
		writeError(w, http.StatusBadRequest, "bad_param", "q is longer than "+strconv.Itoa(maxQueryText)+" characters")
		return
	}
	if len(req.Cursor) > maxCursorLen {
		writeError(w, http.StatusBadRequest, "bad_param", "cursor is longer than "+strconv.Itoa(maxCursorLen)+" characters")
		return
	}
	token := callerIdentity(r)
	who, ok := s.whoOrFail(w, r, token, x, &m)
	if !ok {
		return
	}
	var stars []string
	if req.Starred {
		stars = s.userStars(r.Context(), token)
	}
	page, next, err := s.search(r.Context(), token, x, m, who, req.Q, limit, req.Cursor, req.Discover, stars)
	switch {
	case errors.Is(err, errBadCursor):
		writeError(w, http.StatusBadRequest, "bad_cursor", err.Error())
		return
	case err != nil:
		permissionUnavailable(w)
		return
	}
	items := make([]any, len(page))
	var counts problemCounts
	if req.Rows {
		counts = s.problemCounts(x)
	}
	prefix := mountPrefix(r)
	for i, f := range page {
		var item map[string]any
		if !f.rs.can(f.e) {
			// Only what finding shows, as the list's Limited row.
			st := stub(f.e)
			st.Metadata.Labels, st.Metadata.Annotations, st.Metadata.Tags = map[string]string{}, map[string]string{}, []string{}
			item = asMap(st)
			item["limited"] = true
			if req.Rows {
				item["row"] = limitedSuggestion(x, f, prefix)
			}
		} else {
			item = asMap(f.rs.redact(x, f.e))
			if f.starred {
				item["starred"] = true
			}
			if req.Rows {
				// The entity picker's row, so a picker of another plugin shows
				// it exactly as the catalog's does.
				item["row"] = suggestion(x, f, prefix, counts)
			}
		}
		items[i] = item
	}
	out := map[string]any{"items": items, "complete": x.complete}
	if next != "" {
		out["nextCursor"] = next
	}
	s.searched(r.Context(), searchQuery, start, len(items))
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}

// asMap is e as its JSON object, to add an answer's marks to; numbers
// stay as written.
func asMap(e *Entity) map[string]any {
	b, _ := json.Marshal(e)
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var m map[string]any
	dec.Decode(&m)
	return m
}

// userStars is the stars of the user the identity token says, none (but not
// nil, as asked) for a call without a user, a guest or a service account. A
// token that cannot be checked has none too: stars only order an answer,
// which is the user's whoever they are.
func (s *server) userStars(ctx context.Context, token string) []string {
	user, _ := s.starrer(ctx, token)
	if stars, _ := s.stars.shown(ctx, user); stars != nil {
		return stars
	}
	return []string{}
}

// whoOrFail is who, answering the request with why not when it cannot.
func (s *server) whoOrFail(w http.ResponseWriter, r *http.Request, token string, x *index, m *entitymatch.Match) (*entitymatch.Identity, bool) {
	who, err := s.who(r.Context(), token, x, m)
	switch {
	case errors.Is(err, errIdentityDown):
		writeError(w, http.StatusServiceUnavailable, "identity_unavailable", "cannot check who you are right now")
	case err != nil:
		writeError(w, http.StatusUnauthorized, "invalid_identity", "the identity is not valid")
	default:
		return who, true
	}
	return nil, false
}

// parseSelector reads a selector, which is the empty one when raw is not
// there, and checks it against selector.yml, naming what is wrong.
func parseSelector(raw json.RawMessage) (entitymatch.Match, error) {
	var m entitymatch.Match
	if len(bytes.TrimSpace(raw)) == 0 || string(bytes.TrimSpace(raw)) == "null" {
		return m, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return m, errors.New("selector: " + strings.TrimPrefix(err.Error(), "json: "))
	}
	if err := m.CheckWithFilter(); err != nil {
		return m, errors.New("selector: " + err.Error())
	}
	return m, nil
}
