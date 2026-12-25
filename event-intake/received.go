package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
)

// What came to each incoming webhook, for its Received tab: the latest
// maxRecords requests checked as the tool's, and apart from them the
// latest maxRefused refused, so a flood of strangers' requests can't push
// the tool's out. Kept in the data directory (received/<hash>.json),
// written a moment after a change.

const (
	maxRecords   = 200
	maxRefused   = 20
	maxExchanges = 50
	maxShownBody = 16 << 10
	flushEvery   = 2 * time.Second
)

// Results of a request, beside cdevents.v1's statuses.
const (
	resultRefused  = "refused"
	resultFiltered = "filtered"
)

// request is one request to an incoming webhook, as its Received tab shows it.
type request struct {
	ID      string    `json:"id"`
	Seq     uint64    `json:"seq"` // its order among its webhook's, for those at one time
	At      time.Time `json:"at"`
	Address string    `json:"address,omitempty"`
	Result  string    `json:"result"`
	Status  int       `json:"status"`
	Message string    `json:"message,omitempty"`
	Type    string    `json:"type,omitempty"`
	EventID string    `json:"eventId,omitempty"`
	Entity  string    `json:"entity,omitempty"`
	// Exchange is the request and the CDEvent made of it, for the newest
	// maxExchanges; a refused request keeps its headers only.
	Exchange *exchange `json:"exchange,omitempty"`
}

type exchange struct {
	Headers   map[string][]string `json:"headers"`
	Body      string              `json:"body,omitempty"`
	Truncated bool                `json:"truncated,omitempty"`
	Event     json.RawMessage     `json:"event,omitempty"`
}

type hookRecords struct {
	Owner   string    `json:"owner"`   // whose the incoming webhook was
	Taken   []request `json:"taken"`   // newest first
	Refused []request `json:"refused"` // newest first
	Seq     uint64    `json:"seq"`     // the last request's
}

// received keeps every incoming webhook's records.
type received struct {
	dir string

	mu    sync.Mutex
	by    map[string]*hookRecords
	dirty map[string]bool
}

func newReceived(dir string) *received {
	return &received{dir: dir, by: map[string]*hookRecords{}, dirty: map[string]bool{}}
}

func (r *received) path(ref string) string {
	sum := sha256.Sum256([]byte(ref))
	return filepath.Join(r.dir, hex.EncodeToString(sum[:12])+".json")
}

// load answers ref's records, read from disk the first time. Callers hold
// r.mu.
func (r *received) load(ref string) *hookRecords {
	if h, ok := r.by[ref]; ok {
		return h
	}
	h := &hookRecords{}
	if b, err := os.ReadFile(r.path(ref)); err == nil {
		_ = json.Unmarshal(b, h)
	}
	r.by[ref] = h
	return h
}

// owned answers ref's records if they are owner's. An incoming webhook of
// the same name that another team has now starts with none: what was sent
// to the one before isn't theirs to see. Callers hold r.mu.
func (r *received) owned(ref, owner string) *hookRecords {
	h := r.load(ref)
	if h.Owner != owner {
		h = &hookRecords{Owner: owner, Seq: h.Seq}
		r.by[ref], r.dirty[ref] = h, true
	}
	return h
}

func (r *received) add(ref, owner string, rec request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	h := r.owned(ref, owner)
	h.Seq++
	rec.Seq = h.Seq
	if rec.Result == resultRefused {
		h.Refused = keep(append([]request{rec}, h.Refused...), maxRefused)
	} else {
		h.Taken = keep(append([]request{rec}, h.Taken...), maxRecords)
	}
	r.dirty[ref] = true
}

// keep cuts recs to n, and drops exchanges past maxExchanges.
func keep(recs []request, n int) []request {
	recs = recs[:min(len(recs), n)]
	for i := maxExchanges; i < len(recs); i++ {
		recs[i].Exchange = nil
	}
	return recs
}

// list answers ref's records, taken and refused together, newest first, if
// they are owner's.
func (r *received) list(ref, owner string) []request {
	r.mu.Lock()
	defer r.mu.Unlock()
	h := r.load(ref)
	if h.Owner != owner {
		return nil
	}
	out := append(slices.Clone(h.Taken), h.Refused...)
	slices.SortFunc(out, func(a, b request) int { return cmp.Or(b.At.Compare(a.At), cmp.Compare(b.Seq, a.Seq)) })
	return out
}

func (r *received) get(ref, owner, id string) (request, bool) {
	for _, rec := range r.list(ref, owner) {
		if rec.ID == id {
			return rec, true
		}
	}
	return request{}, false
}

// only drops the records of incoming webhooks not in owners (ref → owner),
// also those removed while the plugin was stopped.
func (r *received) only(owners map[string]string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	files := map[string]bool{}
	for ref, owner := range owners {
		files[r.path(ref)] = true
		if owner != "" {
			if _, err := os.Stat(r.path(ref)); err == nil || r.by[ref] != nil {
				r.owned(ref, owner)
			}
		}
	}
	for ref := range r.by {
		if _, ok := owners[ref]; !ok {
			delete(r.by, ref)
			delete(r.dirty, ref)
		}
	}
	kept, _ := filepath.Glob(filepath.Join(r.dir, "*.json"))
	for _, f := range kept {
		if files[f] {
			continue
		}
		if err := os.Remove(f); err != nil && !errors.Is(err, os.ErrNotExist) {
			slog.Warn("cannot remove a removed incoming webhook's records", "err", err)
		}
	}
}

// flush writes the records changed since the last flush.
func (r *received) flush() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.dirty) == 0 {
		return
	}
	if err := os.MkdirAll(r.dir, 0o700); err != nil {
		slog.Error("cannot keep incoming webhooks' records", "err", err)
		return
	}
	for ref := range r.dirty {
		if err := writeJSONFile(r.path(ref), r.by[ref]); err != nil {
			slog.Error("cannot keep an incoming webhook's records", "webhook", ref, "err", err)
			continue
		}
		delete(r.dirty, ref)
	}
}

func (r *received) run(ctx context.Context) {
	t := time.NewTicker(flushEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			r.flush()
			return
		case <-t.C:
			r.flush()
		}
	}
}

// capture keeps the status and body a handler answers with.
type capture struct {
	http.ResponseWriter
	code int
	body bytes.Buffer
}

func (c *capture) WriteHeader(code int) {
	c.code = code
	c.ResponseWriter.WriteHeader(code)
}

func (c *capture) Write(b []byte) (int, error) {
	if c.code == 0 {
		c.code = http.StatusOK
	}
	if c.body.Len() < 64<<10 {
		c.body.Write(b)
	}
	return c.ResponseWriter.Write(b)
}

// outcome reads what a request to an incoming webhook came to from its
// answer: one event's result, an error's code, or filtered.
func (rec *request) outcome(c *capture) {
	rec.Status = c.code
	if c.code == http.StatusNoContent {
		rec.Result = resultFiltered
		return
	}
	var ans struct {
		Results []result `json:"results"`
		Error   struct {
			Code, Message string
		} `json:"error"`
	}
	_ = json.Unmarshal(c.body.Bytes(), &ans)
	switch {
	case len(ans.Results) > 0:
		res := ans.Results[0]
		rec.Result, rec.Entity, rec.Message = res.Status, res.Entity, clip(res.Message, 300)
	case rec.Result == resultRefused:
	default:
		rec.Result, rec.Message = cmpOr(ans.Error.Code, "error"), clip(ans.Error.Message, 300)
	}
}

// shownHeaders are a request's headers as the Received tab shows them:
// credentials, signatures and the header verify reads as "…".
func shownHeaders(h http.Header, v *verify) map[string][]string {
	secret := map[string]bool{"authorization": true, "x-kigumi-webhook-authorization": true, "cookie": true,
		"webhook-signature": true, "x-kigumi-identity": true, "proxy-authorization": true}
	if v.HMAC != nil {
		secret[strings.ToLower(cmpOr(v.HMAC.Header, "X-Hub-Signature-256"))] = true
	}
	if v.Token != nil {
		secret[strings.ToLower(cmpOr(v.Token.Header, "Authorization"))] = true
	}
	out := map[string][]string{}
	for k, vs := range h {
		lk := strings.ToLower(k)
		switch {
		case lk == "authorization" || strings.HasPrefix(lk, "x-kigumi-") && lk != "x-kigumi-webhook-authorization":
			continue // core's own, not the tool's
		case lk == "x-kigumi-webhook-authorization":
			out["authorization"] = []string{"…"} // the tool's, as core passes it on
			continue
		}
		if secret[lk] || strings.Contains(lk, "token") || strings.Contains(lk, "secret") || strings.Contains(lk, "signature") || strings.Contains(lk, "key") {
			out[lk] = []string{"…"}
			continue
		}
		out[lk] = slices.Clone(vs)
	}
	return out
}

// shownBody is body as the Received tab shows it, cut at maxShownBody.
func shownBody(b []byte) (string, bool) {
	if len(b) <= maxShownBody {
		return strings.ToValidUTF8(string(b), "�"), false
	}
	return strings.ToValidUTF8(string(b[:maxShownBody]), "�"), true
}

// ---- conditions ----

// receivingReasons are the Receiving condition's reason for each result of
// a request checked as the tool's; a refused one changes nothing, so
// strangers can't make a webhook look broken.
var receivingReasons = map[string]struct {
	ok              bool
	reason, message string
}{
	statusAccepted:    {true, "Taken", "Its last request made an event"},
	statusDuplicate:   {true, "Taken", "Its last request was one sent before"},
	resultFiltered:    {true, "Filtered", "Its last request was one no mapping takes"},
	statusUnmatched:   {false, "Unmatched", "Its last request's event is about no entity its account can read"},
	statusForbidden:   {false, "Forbidden", "Its last request's event is about an entity its account can't send events about"},
	"map_failed":      {false, "MapFailed", "Its mappings couldn't make an event of its last request"},
	statusInvalid:     {false, "Invalid", "Its mappings made an event that isn't valid"},
	statusTooOld:      {false, "TooOld", "Its last request's event is more than a day old"},
	statusUnsupported: {false, "Invalid", "Its mappings made an event of a type that isn't taken"},
}

// reportReceiving reports how ref's last request checked as the tool's
// went, as its Receiving condition.
func (s *server) reportReceiving(ref string, rec request) {
	x, ok := receivingReasons[rec.Result]
	if !ok {
		return // unavailable or rate limited: the tool tries again
	}
	c := catalog.Condition{Type: "Receiving", Status: "True", Reason: x.reason, Message: x.message}
	if !x.ok {
		c.Status = "False"
		if rec.Message != "" {
			c.Message += ": " + clip(rec.Message, 300)
		}
	}
	s.status.Report(ref, c)
}

// reportHooks reports each incoming webhook's Ready condition: what the
// validator finds, or that it takes requests. Each removed one's records
// and conditions go.
func (s *server) reportHooks(ctx context.Context, all []*hookEntity) {
	c := s.config()
	if c == nil {
		return
	}
	seen, owners := map[string]bool{}, map[string]string{}
	for _, e := range all {
		ref := e.ref()
		owners[ref] = e.owner()
		seen[ref] = true
		if s.status == nil {
			continue
		}
		if ps := s.validate(ctx, c, e); len(ps) > 0 {
			s.status.Report(ref, catalog.Condition{Type: catalog.ConditionReady, Status: "False", Reason: "NotUsable", Message: clip(ps[0].Message, 500)})
			continue
		}
		s.status.Report(ref, catalog.Condition{Type: catalog.ConditionReady, Status: "True", Reason: "Configured", Message: "Takes the tool's requests"})
	}
	s.mu.Lock()
	gone := []string{}
	for ref := range s.known {
		if !seen[ref] {
			gone = append(gone, ref)
		}
	}
	s.known = seen
	s.mu.Unlock()
	s.received.only(owners)
	for _, ref := range gone {
		s.status.Clear(ref)
	}
}

// writeJSONFile writes v to path through a temporary file, so a crash
// leaves the old or the new.
func writeJSONFile(path string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
