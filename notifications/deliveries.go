package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/core"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	records "kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

// Deliveries are the hub's record of what went out on each channel other
// than the inbox, and of what silences held back on any channel. Those
// waiting are tried by a worker until they are sent, fail for good or run
// out of attempts.
const (
	statusPending  = "pending"
	statusSent     = "sent"
	statusFailed   = "failed"
	statusSilenced = "silenced"

	channelInbox = "inbox"

	channelCapability = "notify-channel.v1"

	channelsTTL   = time.Minute
	channelsRetry = 5 * time.Second // when a channel could not say what it is
	firstBackoff  = 30 * time.Second
	maxBackoff    = time.Hour
	workEvery     = 2 * time.Second
	workParallel  = 4
	leaseFor      = time.Minute // a delivery being tried is not picked again for this long
	deliverWithin = 15 * time.Second
)

// payload is a notification as a channel gets it (notify-channel.v1).
type payload struct {
	ID         string            `json:"id"`
	Plugin     string            `json:"plugin"`
	Topic      string            `json:"topic"`
	TopicTitle string            `json:"topicTitle,omitempty"`
	Title      string            `json:"title"`
	Body       string            `json:"body,omitempty"`
	URL        string            `json:"url,omitempty"`
	Severity   string            `json:"severity"`
	At         time.Time         `json:"at"`
	Reason     reason            `json:"reason"`
	Labels     map[string]string `json:"labels,omitempty"`
	Required   bool              `json:"required,omitempty"`
	// Timestamps are the sender's, in UTC, for channels that send
	// machines more than text; the title and body have them written in.
	Timestamps map[string]time.Time `json:"timestamps,omitempty"`
}

// address is who a delivery is for, with what the channel needs.
type address struct {
	Ref         string `json:"ref"`
	Name        string `json:"name,omitempty"`
	Email       string `json:"email,omitempty"`
	Destination string `json:"destination,omitempty"`
	// Timezone is the zone the title and body are written in.
	Timezone string `json:"timezone,omitempty"`
}

type delivery struct {
	ID       string  `json:"id"`
	Channel  string  `json:"channel"`            // inbox, email, webhook, ...
	Provider string  `json:"provider,omitempty"` // the channel's plugin
	To       address `json:"to"`
	Payload  payload `json:"notification"`
	Status   string  `json:"status"`
	Silence  string  `json:"silence,omitempty"`
	// Mute is the group's mute that held it back, such as
	// "notificationpolicy.notify.kigumi:default/dev mute[0]", or the
	// route's mutedDuring, "... routes[1]".
	Mute string `json:"mute,omitempty"`
	// Route is the policy route that sent a group's delivery, such as
	// "notificationpolicy.notify.kigumi:default/dev to webhook/dev-pager".
	Route string `json:"route,omitempty"`
	// TraceParent is the W3C traceparent of the send that made it, so
	// each attempt is a span in that trace, retries too; empty for one
	// made before deliveries kept it, whose attempts start their own.
	TraceParent string    `json:"traceparent,omitempty"`
	Attempts    int       `json:"attempts"`
	Next        time.Time `json:"nextAttemptAt,omitzero"`
	Error       string    `json:"error,omitempty"`
	Message     string    `json:"message,omitempty"`
	Created     time.Time `json:"createdAt"`
	Updated     time.Time `json:"updatedAt"`
}

// deliveryLog keeps the deliveries. Every replica tries those that wait:
// due takes each for one of them.
type deliveryLog struct{ db *records.DB }

// scanDelivery reads a row of the columns delivery and next.
func scanDelivery(scan func(...any) error) (delivery, error) {
	var (
		b    string
		next int64
		d    delivery
	)
	if err := scan(&b, &next); err != nil {
		return d, err
	}
	err := json.Unmarshal([]byte(b), &d)
	d.Next = records.Time(next)
	return d, err
}

// addDeliveries records ds, the first the newest, keeping at most max
// (waiting ones are never dropped).
func addDeliveries(tx *records.Tx, ds []*delivery, max int) error {
	if len(ds) == 0 {
		return nil
	}
	seq, err := numbered(tx, "deliveries", len(ds))
	if err != nil {
		return err
	}
	for part := range slices.Chunk(slices.Collect(backward(ds)), atOnce/2) {
		var rows []any
		for _, d := range part {
			b, err := json.Marshal(d)
			if err != nil {
				return err
			}
			rows = append(rows, d.ID, seq, d.Channel, records.Text(d.To.Ref), d.Payload.ID, d.Status, records.Nanos(d.Created), records.Nanos(d.Updated), records.Nanos(d.Next), string(b))
			seq++
		}
		if _, err := tx.Exec(`INSERT INTO deliveries (id, seq, channel, recipient, notification, status, created, updated, next, delivery) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`+
			strings.Repeat(`, (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, len(part)-1), rows...); err != nil {
			return err
		}
	}
	var n int
	if err := tx.Row(`SELECT count(*) FROM deliveries`, nil, &n); err != nil || n <= max {
		return err
	}
	_, err = tx.Exec(`DELETE FROM deliveries WHERE id IN (SELECT id FROM deliveries WHERE status <> ? ORDER BY seq LIMIT ?)`, statusPending, n-max)
	return err
}

func backward(ds []*delivery) iter.Seq[*delivery] {
	return func(yield func(*delivery) bool) {
		for _, d := range slices.Backward(ds) {
			if !yield(d) {
				return
			}
		}
	}
}

// due takes up to n waiting deliveries whose time has come, for leaseFor:
// one whose replica stops before it is recorded is then tried again.
func (l *deliveryLog) due(ctx context.Context, now time.Time, n int) ([]delivery, error) {
	var out []delivery
	err := l.db.Tx(ctx, func(tx *records.Tx) error {
		out = nil
		var waiting []delivery
		err := tx.Each(`SELECT delivery, next FROM deliveries WHERE status = 'pending' AND next <= ? ORDER BY seq LIMIT ?`, []any{records.Nanos(now), n}, func(scan func(...any) error) error {
			d, err := scanDelivery(scan)
			waiting = append(waiting, d)
			return err
		})
		if err != nil {
			return err
		}
		for _, d := range waiting {
			// Another replica that took it first has changed next.
			took, err := tx.Exec(`UPDATE deliveries SET next = ? WHERE id = ? AND status = 'pending' AND next = ?`, records.Nanos(now.Add(leaseFor)), d.ID, records.Nanos(d.Next))
			if err != nil {
				return err
			}
			if took == 1 {
				d.Next = now.Add(leaseFor)
				out = append(out, d)
			}
		}
		return nil
	})
	return out, err
}

// get answers delivery id.
func (l *deliveryLog) get(ctx context.Context, id string) (delivery, bool, error) {
	var (
		d  delivery
		ok bool
	)
	err := l.db.Each(ctx, `SELECT delivery, next FROM deliveries WHERE id = ?`, []any{records.Text(id)}, func(scan func(...any) error) (err error) {
		ok = true
		d, err = scanDelivery(scan)
		return err
	})
	return d, ok, err
}

// update applies f to delivery id, keeping what f changed when it answers
// nil.
func (l *deliveryLog) update(ctx context.Context, id string, f func(*delivery) error) (delivery, error) {
	var d delivery
	err := l.db.Tx(ctx, func(tx *records.Tx) error {
		// The update keeps other replicas from changing it meanwhile.
		n, err := tx.Exec(`UPDATE deliveries SET updated = updated WHERE id = ?`, records.Text(id))
		if err != nil {
			return err
		}
		if n == 0 {
			return errNotFound
		}
		err = tx.Each(`SELECT delivery, next FROM deliveries WHERE id = ?`, []any{records.Text(id)}, func(scan func(...any) error) (err error) {
			d, err = scanDelivery(scan)
			return err
		})
		if err != nil {
			return err
		}
		if err := f(&d); err != nil {
			return err
		}
		b, err := json.Marshal(d)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`UPDATE deliveries SET status = ?, updated = ?, next = ?, delivery = ? WHERE id = ?`, d.Status, records.Nanos(d.Updated), records.Nanos(d.Next), string(b), id)
		return err
	})
	return d, err
}

// expire forgets deliveries done before cut.
func (l *deliveryLog) expire(ctx context.Context, cut time.Time) error {
	_, err := l.db.Exec(ctx, `DELETE FROM deliveries WHERE status <> 'pending' AND updated < ?`, records.Nanos(cut))
	return err
}

// deliveryFilter is which deliveries a page has: every one of a field
// left empty.
type deliveryFilter struct {
	Recipients                        []string // nil is everyone
	Status, Channel, To, Notification string
}

func (f deliveryFilter) where() (string, []any) {
	q, args := `1 = 1`, []any{}
	if f.Recipients != nil {
		q, args = q+` AND recipient IN (`+marks(max(len(f.Recipients), 1))+`)`, anys(f.Recipients)
		if len(args) == 0 {
			args = []any{""} // no one's
		}
	}
	for _, c := range [][2]string{{"status", f.Status}, {"channel", f.Channel}, {"recipient", f.To}, {"notification", f.Notification}} {
		if c[1] != "" {
			q, args = q+` AND `+c[0]+` = ?`, append(args, records.Text(c[1]))
		}
	}
	return q, args
}

// page answers the deliveries f selects, newest first, from after (an id,
// which f need not select; "" for the start) and past the first skip of
// them, at most limit; the id to go on from; and how many f selects in all.
func (l *deliveryLog) page(ctx context.Context, f deliveryFilter, after string, skip, limit int) (out []delivery, next string, total int, err error) {
	where, args := f.where()
	if err := l.db.Row(ctx, `SELECT count(*) FROM deliveries WHERE `+where, args, &total); err != nil {
		return nil, "", 0, err
	}
	if after != "" {
		where, args = where+` AND seq < (SELECT seq FROM deliveries WHERE id = ?)`, append(args, records.Text(after))
	}
	err = l.db.Each(ctx, `SELECT delivery, next FROM deliveries WHERE `+where+` ORDER BY seq DESC LIMIT ? OFFSET ?`, append(args, limit+1, skip), func(scan func(...any) error) error {
		d, err := scanDelivery(scan)
		out = append(out, d)
		return err
	})
	if err != nil {
		return nil, "", 0, err
	}
	if len(out) > limit {
		out, next = out[:limit], out[limit-1].ID
	}
	return out, next, total, nil
}

// backoff is how long to wait before try attempts+1: doubling from
// firstBackoff up to maxBackoff, with a tenth either way so retries of a
// burst spread out.
func backoff(attempts int) time.Duration {
	d := firstBackoff << min(attempts-1, 10)
	d = min(d, maxBackoff)
	return d + time.Duration((rand.Float64()*0.2-0.1)*float64(d))
}

// ---- channels ----

// channel is a channel plugin (notify-channel.v1) as it describes itself.
type channel struct {
	Plugin       string        `json:"plugin"`
	ID           string        `json:"id"`
	Title        string        `json:"title"`
	Address      string        `json:"address"`
	Destinations []destination `json:"destinations,omitempty"`
	// complete is what the channel said (notify-channel.v1 complete):
	// whether Destinations lists every one it has.
	complete bool
}

type destination struct {
	Name  string `json:"name"`
	Title string `json:"title,omitempty"`
	// Groups may pick it: group refs, or "*" for any group. The channel's
	// administrator decides, so a group cannot send to another's endpoint.
	Groups []string `json:"groups"`
	// Source is the entity it is declared by, such as an OutgoingWebhook.
	Source string `json:"source,omitempty"`
}

// allows reports whether group may pick d.
func (d destination) allows(group string) bool {
	return slices.Contains(d.Groups, "*") || slices.Contains(d.Groups, group)
}

// channelCache holds the channels core's providers of notify-channel.v1
// describe, fetched again after channelsTTL.
type channelCache struct {
	s *server

	mu      sync.Mutex
	list    []channel
	fetched time.Time
	// complete is whether every channel answered last time, completely.
	complete bool
}

// all answers the channels, in kigumi.yml order; the first of an id wins.
// settled is whether every channel answered last time, completely.
func (c *channelCache) settled() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.complete
}

func (c *channelCache) all(ctx context.Context) []channel {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.list != nil && c.s.now().Sub(c.fetched) < channelsTTL {
		return c.list
	}
	providers, err := c.s.calls().Providers(ctx, channelCapability, "")
	if err != nil {
		slog.Warn("cannot list the notification channels", "err", err)
		return c.list
	}
	if len(providers) == 0 {
		// No plugin delivers: no channels, and that is settled.
		c.list, c.fetched, c.complete = []channel{}, c.s.now(), true
		return c.list
	}
	list := []channel{}
	seen := map[string]bool{}
	failed := false  // ask again soon
	missing := false // a channel that answered nothing yet
	for _, p := range providers {
		var ans struct {
			channel
			Complete bool `json:"complete"`
		}
		err := c.s.coreGet(ctx, core.Path(channelCapability, p.Name, "/channel"), &ans)
		ch := ans.channel
		ch.complete = ans.Complete
		// An incomplete answer takes nothing away from a complete one.
		if old := slices.IndexFunc(c.list, func(old channel) bool { return old.Plugin == p.Name }); err == nil && !ch.complete && old >= 0 && c.list[old].complete {
			failed = true
			if !seen[c.list[old].ID] {
				seen[c.list[old].ID] = true
				list = append(list, c.list[old])
			}
			continue
		}
		if err != nil {
			// Starting, or briefly down: what it said last stands, and it is
			// asked again soon rather than a minute on.
			slog.Warn("cannot ask a notification channel what it is", "plugin", p.Name, "err", err)
			failed = true
			i := slices.IndexFunc(c.list, func(old channel) bool { return old.Plugin == p.Name })
			missing = missing || i < 0
			if i >= 0 && !seen[c.list[i].ID] {
				seen[c.list[i].ID] = true
				list = append(list, c.list[i])
			}
			continue
		}
		if seen[ch.ID] || (ch.Address != "email" && ch.Address != "destination") {
			continue
		}
		seen[ch.ID] = true
		ch.Plugin = p.Name
		list = append(list, ch)
		failed = failed || !ch.complete
	}
	c.list, c.fetched = list, c.s.now()
	c.complete = !missing && !slices.ContainsFunc(list, func(ch channel) bool { return !ch.complete })
	if failed {
		c.fetched = c.fetched.Add(channelsRetry - channelsTTL)
	}
	return list
}

// known reports whether every channel has answered completely, so a
// channel or destination missing is missing, not starting or loading.
func (c *channelCache) known(ctx context.Context) bool {
	c.all(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.complete
}

// byAddress answers the first channel delivering to address kind, if any.
func byAddress(chs []channel, kind string) (channel, bool) {
	for _, ch := range chs {
		if ch.Address == kind {
			return ch, true
		}
	}
	return channel{}, false
}

// ---- the worker ----

// work tries due deliveries every workEvery until ctx ends.
func (s *server) work(ctx context.Context) {
	t := time.NewTicker(workEvery)
	defer t.Stop()
	sem := make(chan struct{}, workParallel)
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		due, err := s.deliveries.due(ctx, s.now(), 50)
		if err != nil && ctx.Err() == nil {
			slog.Warn("cannot read the deliveries that wait; trying again", "err", err)
		}
		for _, d := range due {
			sem <- struct{}{}
			wg.Add(1)
			go func() {
				defer func() { <-sem; wg.Done() }()
				s.attempt(ctx, d)
			}()
		}
	}
}

// attempt tries delivery d once and records how it went.
func (s *server) attempt(ctx context.Context, d delivery) {
	kept := context.WithoutCancel(ctx) // how it went is recorded though the plugin stops
	ctx, cancel := context.WithTimeout(ctx, deliverWithin)
	defer cancel()
	// A span of its own when the plugin traces, in the send's trace, so
	// retries sit under the send that made the delivery.
	ctx, end := logs.Internal(logs.WithTraceParent(ctx, d.TraceParent), "deliver "+d.Channel, map[string]string{
		"kigumi.delivery.id": d.ID, "kigumi.delivery.channel": d.Channel, "kigumi.delivery.attempt": strconv.Itoa(d.Attempts + 1)})
	msg, retryAfter, err := s.post(ctx, d)
	end(err)
	tries := s.config().DeliveryAttempts
	now := s.now()
	kept, done := context.WithTimeout(kept, 5*time.Second)
	defer done()
	updated, uerr := s.deliveries.update(kept, d.ID, func(x *delivery) error {
		x.Attempts++
		x.Updated = now
		x.Message = msg
		var perm *permanent
		switch {
		case err == nil:
			x.Status, x.Error, x.Next = statusSent, "", time.Time{}
		case errors.As(err, &perm) || x.Attempts >= tries:
			x.Status, x.Error, x.Next = statusFailed, err.Error(), time.Time{}
		default:
			x.Error = err.Error()
			x.Next = now.Add(max(backoff(x.Attempts), retryAfter))
		}
		return nil
	})
	if uerr != nil {
		slog.Error("cannot save the deliveries", "err", uerr)
		return
	}
	result := attemptRetry
	switch updated.Status {
	case statusSent:
		result = attemptSent
		metrics.Observe(ctx, s.metrics.latency.WithLabelValues(d.Channel), now.Sub(d.Created).Seconds())
	case statusFailed:
		result = attemptFailed
	}
	s.metrics.attempts.WithLabelValues(d.Channel, result).Inc()
	if updated.Status == statusFailed {
		slog.Warn("notification delivery failed", "audit", true, "delivery", d.ID, "channel", d.Channel, "to", d.To.Ref, "attempts", updated.Attempts, "err", updated.Error)
	}
}

// permanent is a channel saying a delivery will never go through.
type permanent struct{ msg string }

func (e *permanent) Error() string { return e.msg }

// preview is the message delivery d's channel sends for it, as its
// notify-channel.v1 preview answers it; nil when the channel has none.
func (s *server) preview(ctx context.Context, d delivery) (json.RawMessage, error) {
	ans, err := s.calls().Do(ctx, core.Request{Method: http.MethodPost, Path: core.Path(channelCapability, d.Provider, "/preview"), MaxAnswer: maxBodyBytes, Repeatable: true,
		Body: map[string]any{"id": d.ID, "attempt": max(d.Attempts, 1), "to": d.To, "notification": d.Payload}})
	switch {
	case err != nil:
		return nil, err
	case ans.Status == http.StatusNotFound:
		return nil, nil
	case ans.Status != http.StatusOK:
		return nil, fmt.Errorf("the channel answered %d", ans.Status)
	}
	var m struct {
		Kind    string `json:"kind"`
		Headers []struct {
			Name  string `json:"name"`
			Value string `json:"value"`
		} `json:"headers"`
		Body string `json:"body"`
	}
	if err := ans.Decode(&m); err != nil || m.Kind == "" {
		return nil, errors.New("the channel's preview is not one")
	}
	// Only what the contract has goes on to the browser.
	return json.Marshal(m)
}

// post hands d to its channel plugin. It is not asked twice at once: the
// channel may have sent it.
func (s *server) post(ctx context.Context, d delivery) (msg string, retryAfter time.Duration, err error) {
	ans, err := s.calls().Do(ctx, core.Request{Method: http.MethodPost, Path: core.Path(channelCapability, d.Provider, "/deliveries"), MaxAnswer: maxBodyBytes,
		Body: map[string]any{"id": d.ID, "attempt": d.Attempts + 1, "to": d.To, "notification": d.Payload}})
	if err != nil {
		return "", 0, err
	}
	if ans.Status == http.StatusAccepted {
		var out struct {
			Message string `json:"message"`
		}
		ans.Decode(&out)
		return out.Message, 0, nil
	}
	if secs, err := strconv.Atoi(ans.Header.Get("Retry-After")); err == nil && secs > 0 {
		retryAfter = min(time.Duration(secs)*time.Second, maxBackoff)
	}
	e := &core.Error{Status: ans.Status}
	errors.As(ans.Err(), &e)
	why := strings.TrimSpace(fmt.Sprintf("%d %s: %s", e.Status, e.Code, e.Message))
	switch c := ans.Status; {
	case errors.Is(e, core.ErrNotInstalled):
		// The channel's plugin is gone; it may come back.
		return "", retryAfter, errors.New(why)
	case c >= 400 && c < 500 && c != http.StatusRequestTimeout && c != http.StatusTooManyRequests:
		return "", 0, &permanent{why}
	}
	return "", retryAfter, errors.New(why)
}
