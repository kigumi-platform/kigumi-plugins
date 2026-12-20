package main

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Lists of other users' tokens come in pages, newest first.
const (
	defaultPageSize = 50
	maxPageSize     = 200
	maxQueryLen     = 64
)

// listPage is what a list of other users' tokens asks for: which tokens, and
// where in their order to start.
type listPage struct {
	limit  int
	status string // "", active or ended
	kind   string // "", user or serviceaccount: whose tokens
	origin originFilter
	q      string // lower-case text the name contains, or the token starts with
	after  *cursor
	offset int // the tokens to skip, to show a page by its number
	now    time.Time
	idle   time.Duration // maxIdleDays, for whether a token ended unused
}

// cursor is the last token of a page: the next page starts after it, so
// tokens made meanwhile do not shift it.
type cursor struct {
	Created time.Time `json:"c"`
	ID      string    `json:"i"`
}

// readPage reads limit, cursor or offset, status, kind and q, or writes
// why it cannot.
func readPage(w http.ResponseWriter, q url.Values, now time.Time, idle time.Duration) (listPage, bool) {
	bad := func(msg string) (listPage, bool) {
		writeError(w, http.StatusBadRequest, "bad_request", msg)
		return listPage{}, false
	}
	p := listPage{limit: defaultPageSize, status: q.Get("status"), kind: q.Get("kind"), q: strings.ToLower(strings.TrimSpace(q.Get("q"))), now: now, idle: idle}
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > maxPageSize {
			return bad("limit is 1 to " + strconv.Itoa(maxPageSize))
		}
		p.limit = n
	}
	if p.status != "" && p.status != "active" && p.status != "ended" {
		return bad("status is active or ended")
	}
	if p.kind != "" && p.kind != "user" && p.kind != "serviceaccount" {
		return bad("kind is user or serviceaccount")
	}
	var ok bool
	if p.origin, ok = readOrigin(w, q); !ok {
		return listPage{}, false
	}
	if len(p.q) > maxQueryLen {
		return bad("q has at most " + strconv.Itoa(maxQueryLen) + " characters")
	}
	if v := q.Get("cursor"); v != "" {
		raw, err := base64.RawURLEncoding.DecodeString(v)
		var c cursor
		if err != nil || json.Unmarshal(raw, &c) != nil || c.ID == "" {
			return bad("cursor is not one this API gave")
		}
		p.after = &c
	}
	if v := q.Get("offset"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return bad("offset is a number from 0")
		}
		if p.after != nil {
			return bad("give cursor or offset, not both")
		}
		p.offset = n
	}
	return p, true
}

// match reports whether r is a token the page's filters keep. q matches
// the name anywhere, or the start of the token (its hint), so a pasted
// token prefix finds it.
func (p listPage) match(r *record) bool {
	if _, ended := r.end(p.now, p.idle); p.status == "active" && ended || p.status == "ended" && !ended {
		return false
	}
	if p.kind != "" && !strings.HasPrefix(r.Owner.Sub, p.kind+":") {
		return false
	}
	if !p.origin.match(r) {
		return false
	}
	if p.q == "" {
		return true
	}
	hint := strings.ToLower(r.Hint)
	return strings.Contains(strings.ToLower(r.Name), p.q) || strings.HasPrefix(hint, p.q) || strings.HasPrefix(p.q, hint)
}

// cut answers the page of recs, which are in list order, and the cursor of
// the next page, "" when this is the last.
func (p listPage) cut(recs []record) ([]record, string) {
	if c := p.after; c != nil {
		start := 0
		for start < len(recs) && !after(recs[start], *c) {
			start++
		}
		recs = recs[start:]
	}
	recs = recs[min(p.offset, len(recs)):]
	if len(recs) <= p.limit {
		return recs, ""
	}
	recs = recs[:p.limit]
	last := recs[len(recs)-1]
	b, _ := json.Marshal(cursor{Created: last.Created, ID: last.ID})
	return recs, base64.RawURLEncoding.EncodeToString(b)
}

// after reports whether r comes after c in list order: newest first, then
// by id.
func after(r record, c cursor) bool {
	if !r.Created.Equal(c.Created) {
		return r.Created.Before(c.Created)
	}
	return r.ID > c.ID
}

// Origins of a token, as the origin filter takes them: made by someone
// (in the web UI, by the CLI's login or the plugin's own command) or
// exchanged by a CI job for its platform's token (token-exchange.v1).
const (
	originMade      = "made"
	originExchanged = "exchanged"
)

// originFilter keeps tokens of one origin, and with exchanged, of one
// trust rule; the zero filter keeps every token, as before there were
// exchanged ones.
type originFilter struct {
	origin string // "", made or exchanged
	rule   string // with exchanged: the trust rule's label
}

// readOrigin reads origin and rule from q, or writes why it cannot.
func readOrigin(w http.ResponseWriter, q url.Values) (originFilter, bool) {
	f := originFilter{origin: q.Get("origin"), rule: q.Get("rule")}
	switch {
	case f.origin != "" && f.origin != originMade && f.origin != originExchanged:
		writeError(w, http.StatusBadRequest, "bad_request", "origin is made or exchanged")
		return f, false
	case f.rule != "" && f.origin != originExchanged:
		writeError(w, http.StatusBadRequest, "bad_request", "rule is only with origin=exchanged")
		return f, false
	case len(f.rule) > maxNameLen:
		writeError(w, http.StatusBadRequest, "bad_request", "rule has at most "+strconv.Itoa(maxNameLen)+" characters")
		return f, false
	}
	return f, true
}

func (f originFilter) match(r *record) bool {
	switch f.origin {
	case originMade:
		return r.Federated == nil
	case originExchanged:
		return r.Federated != nil && (f.rule == "" || r.Federated.Rule == f.rule)
	}
	return true
}
