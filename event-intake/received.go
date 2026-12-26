package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog/observed"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

// What came to each incoming webhook, for its Received tab: the latest
// maxRecords requests checked as the tool's, and apart from them the
// latest maxRefused refused, so a flood of strangers' requests can't push
// the tool's out. Written to the store a moment after they came, together,
// so the flood can't keep it busy either.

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

// received keeps every incoming webhook's records.
type received struct {
	db *store.DB

	mu    sync.Mutex
	fresh map[string]*fresh // came since the last flush
}

// fresh is what came to a webhook of owner's since the last flush, oldest
// first.
type fresh struct {
	owner string
	recs  []request
}

func newReceived(db *store.DB) *received { return &received{db: db, fresh: map[string]*fresh{}} }

func (r *received) add(ref, owner string, rec request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	f := r.fresh[ref]
	if f == nil || f.owner != owner {
		f = &fresh{owner: owner}
		r.fresh[ref] = f
	}
	f.recs = append(f.recs, rec)
	refused := rec.Result == resultRefused
	n := 0
	for _, x := range f.recs {
		if (x.Result == resultRefused) == refused {
			n++
		}
	}
	if n > keepOf(refused) {
		i := slices.IndexFunc(f.recs, func(x request) bool { return (x.Result == resultRefused) == refused })
		f.recs = slices.Delete(f.recs, i, i+1)
	}
}

func keepOf(refused bool) int {
	if refused {
		return maxRefused
	}
	return maxRecords
}

// flush writes what came since the last flush. What cannot be written
// stays for the next.
func (r *received) flush(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for ref, f := range r.fresh {
		if err := r.write(ctx, ref, f); err != nil {
			return err
		}
		delete(r.fresh, ref)
	}
	return nil
}

func (r *received) write(ctx context.Context, ref string, f *fresh) error {
	return r.db.Tx(ctx, func(tx *store.Tx) error {
		// An incoming webhook of the same name that another team has now
		// starts with none: what was sent to the one before isn't theirs
		// to see. The row is locked until the end.
		if _, err := tx.Exec(`INSERT INTO received_hooks (webhook, owner, seq) VALUES (?, ?, 0) ON CONFLICT (webhook) DO UPDATE SET seq = received_hooks.seq`, ref, f.owner); err != nil {
			return err
		}
		var owner string
		var seq int64
		if err := tx.Row(`SELECT owner, seq FROM received_hooks WHERE webhook = ?`, []any{ref}, &owner, &seq); err != nil {
			return err
		}
		if owner != f.owner {
			if _, err := tx.Exec(`DELETE FROM received_requests WHERE webhook = ?`, ref); err != nil {
				return err
			}
		}
		for _, rec := range f.recs {
			seq++
			x, refused := "", 0
			if rec.Exchange != nil {
				b, err := json.Marshal(rec.Exchange)
				if err != nil {
					return err
				}
				x = store.Text(string(b))
			}
			if rec.Result == resultRefused {
				refused = 1
			}
			rec.Exchange = nil
			b, err := json.Marshal(rec)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO received_requests (webhook, seq, refused, at, record, exchange) VALUES (?, ?, ?, ?, ?, ?)`, ref, seq, refused, store.Nanos(rec.At), store.Text(string(b)), x); err != nil {
				return err
			}
		}
		// past is the newest of its sort not among the latest n.
		const past = `(SELECT seq FROM received_requests WHERE webhook = ? AND refused = ? ORDER BY seq DESC LIMIT 1 OFFSET ?)`
		for refused := range 2 {
			if _, err := tx.Exec(`DELETE FROM received_requests WHERE webhook = ? AND refused = ? AND seq <= `+past, ref, refused, ref, refused, keepOf(refused == 1)); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE received_requests SET exchange = '' WHERE webhook = ? AND refused = ? AND exchange <> '' AND seq <= `+past, ref, refused, ref, refused, maxExchanges); err != nil {
				return err
			}
		}
		_, err := tx.Exec(`UPDATE received_hooks SET owner = ?, seq = ? WHERE webhook = ?`, f.owner, seq, ref)
		return err
	})
}

// list answers ref's records, taken and refused together, newest first, if
// they are owner's.
func (r *received) list(ctx context.Context, ref, owner string) ([]request, error) {
	if err := r.flush(ctx); err != nil {
		return nil, err
	}
	var out []request
	err := r.db.Each(ctx, `SELECT r.record, r.exchange FROM received_requests r JOIN received_hooks h ON h.webhook = r.webhook
		WHERE r.webhook = ? AND h.owner = ? ORDER BY r.at DESC, r.seq DESC`, []any{ref, owner}, func(scan func(...any) error) error {
		var b, x string
		if err := scan(&b, &x); err != nil {
			return err
		}
		var rec request
		if err := json.Unmarshal([]byte(b), &rec); err != nil {
			return err
		}
		if x != "" {
			rec.Exchange = &exchange{}
			if err := json.Unmarshal([]byte(x), rec.Exchange); err != nil {
				return err
			}
		}
		out = append(out, rec)
		return nil
	})
	return out, err
}

func (r *received) get(ctx context.Context, ref, owner, id string) (request, bool, error) {
	recs, err := r.list(ctx, ref, owner)
	for _, rec := range recs {
		if rec.ID == id {
			return rec, true, nil
		}
	}
	return request{}, false, err
}

// only drops the records of incoming webhooks not in owners (ref → owner),
// also those removed while the plugin was stopped, and of those another
// team has now.
func (r *received) only(ctx context.Context, owners map[string]string) error {
	r.mu.Lock()
	for ref := range r.fresh {
		if _, ok := owners[ref]; !ok {
			delete(r.fresh, ref)
		}
	}
	r.mu.Unlock()
	return r.db.Tx(ctx, func(tx *store.Tx) error {
		var gone []string
		if err := tx.Each(`SELECT webhook, owner FROM received_hooks ORDER BY webhook`, nil, func(scan func(...any) error) error {
			var ref, owner string
			err := scan(&ref, &owner)
			if now, ok := owners[ref]; !ok || now != "" && now != owner {
				gone = append(gone, ref)
			}
			return err
		}); err != nil {
			return err
		}
		for _, ref := range gone {
			for _, q := range []string{`DELETE FROM received_hooks WHERE webhook = ?`, `DELETE FROM received_requests WHERE webhook = ?`} {
				if _, err := tx.Exec(q, ref); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

func (r *received) run(ctx context.Context) {
	t := time.NewTicker(flushEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			if err := r.flush(context.WithoutCancel(ctx)); err != nil {
				slog.Error("cannot keep incoming webhooks' last requests", "err", err)
			}
			return
		case <-t.C:
			if err := r.flush(ctx); err != nil && !errors.Is(err, store.ErrUnavailable) {
				slog.Error("cannot keep incoming webhooks' requests; trying again", "err", err)
			}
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
func (s *server) reportReceiving(ctx context.Context, ref string, rec request) {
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
	observed.Report(ctx, s.db, s.status, ref, c)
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
	if err := s.received.only(ctx, owners); err != nil && !errors.Is(err, store.ErrUnavailable) {
		slog.Warn("cannot remove removed incoming webhooks' records; trying again", "err", err)
	}
	observed.Only(ctx, s.db, hookKind, seen)
	for _, ref := range gone {
		s.status.Clear(ref)
	}
}
