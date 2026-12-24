package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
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

	deliveriesFileName = "deliveries.json"
	channelPath        = "/_kigumi/cap/notify-channel.v1@%s/channel"
	deliverPath        = "/_kigumi/cap/notify-channel.v1@%s/deliveries"
	previewPath        = "/_kigumi/cap/notify-channel.v1@%s/preview"
	providersPath      = "/_kigumi/providers/notify-channel.v1"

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

// deliveryLog keeps the deliveries in deliveries.json, newest first.
type deliveryLog struct {
	path string

	mu   sync.Mutex
	list []*delivery
}

func openDeliveries(dir string) (*deliveryLog, error) {
	l := &deliveryLog{path: filepath.Join(dir, deliveriesFileName)}
	b, err := os.ReadFile(l.path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return l, nil
	case err != nil:
		return nil, err
	}
	if err := json.Unmarshal(b, &l.list); err != nil {
		return nil, fmt.Errorf("%s: %v", l.path, err)
	}
	return l, nil
}

func (l *deliveryLog) saveLocked() error {
	b, err := json.Marshal(l.list)
	if err != nil {
		return err
	}
	return writePrivate(l.path, b)
}

// add records ds, keeping at most max (waiting ones are never dropped).
func (l *deliveryLog) add(ds []*delivery, max int) error {
	if len(ds) == 0 {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	was := l.list
	l.list = append(slices.Clone(ds), l.list...)
	l.trimLocked(max)
	if err := l.saveLocked(); err != nil {
		l.list = was
		return err
	}
	return nil
}

func (l *deliveryLog) trimLocked(max int) {
	for i := len(l.list) - 1; i >= 0 && len(l.list) > max; i-- {
		if l.list[i].Status != statusPending {
			l.list = slices.Delete(l.list, i, i+1)
		}
	}
}

// due leases up to n waiting deliveries whose time has come, answering
// copies.
func (l *deliveryLog) due(now time.Time, n int) []delivery {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []delivery
	for i := len(l.list) - 1; i >= 0 && len(out) < n; i-- {
		d := l.list[i]
		if d.Status == statusPending && !now.Before(d.Next) {
			d.Next = now.Add(leaseFor)
			out = append(out, *d)
		}
	}
	return out
}

// update applies f to delivery id and saves.
// get answers delivery id.
func (l *deliveryLog) get(id string) (delivery, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, d := range l.list {
		if d.ID == id {
			return *d, true
		}
	}
	return delivery{}, false
}

func (l *deliveryLog) update(id string, f func(*delivery)) (delivery, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, d := range l.list {
		if d.ID == id {
			was := *d
			f(d)
			if err := l.saveLocked(); err != nil {
				*d = was
				return was, err
			}
			return *d, nil
		}
	}
	return delivery{}, errNotFound
}

// expire forgets deliveries done before cut.
func (l *deliveryLog) expire(cut time.Time) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := len(l.list)
	l.list = slices.DeleteFunc(l.list, func(d *delivery) bool { return d.Status != statusPending && d.Updated.Before(cut) })
	if len(l.list) == n {
		return nil
	}
	return l.saveLocked()
}

// page answers the deliveries match selects, newest first, from after
// (an id; "" for the start) and past the first skip of them, at most limit;
// the id to go on from; and how many match in all.
func (l *deliveryLog) page(match func(*delivery) bool, after string, skip, limit int) ([]delivery, string, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []delivery
	next, total := "", 0
	started := after == ""
	for _, d := range l.list {
		m := match(d)
		if m {
			total++
		}
		if !started {
			started = d.ID == after // which need not match: filters may have changed
			continue
		}
		if !m {
			continue
		}
		if skip > 0 {
			skip--
			continue
		}
		if len(out) == limit {
			if next == "" {
				next = out[len(out)-1].ID
			}
			continue
		}
		out = append(out, *d)
	}
	return out, next, total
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
	var providers struct {
		Items []struct{ Name string } `json:"items"`
	}
	if _, err := c.s.coreGet(ctx, providersPath, &providers); err != nil {
		var ce *coreError
		if errors.As(err, &ce) && ce.status == http.StatusNotFound {
			// No plugin delivers: no channels, and that is settled.
			c.list, c.fetched, c.complete = []channel{}, c.s.now(), true
			return c.list
		}
		slog.Warn("cannot list the notification channels", "err", err)
		if c.list == nil {
			return nil
		}
		return c.list
	}
	list := []channel{}
	seen := map[string]bool{}
	failed := false  // ask again soon
	missing := false // a channel that answered nothing yet
	for _, p := range providers.Items {
		var ans struct {
			channel
			Complete bool `json:"complete"`
		}
		_, err := c.s.coreGet(ctx, fmt.Sprintf(channelPath, p.Name), &ans)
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
		s.countQueue(s.now())
		for _, d := range s.deliveries.due(s.now(), 50) {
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
	updated, uerr := s.deliveries.update(d.ID, func(x *delivery) {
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

// post hands d to its channel plugin.
// preview is the message delivery d's channel sends for it, as its
// notify-channel.v1 preview answers it; nil when the channel has none.
func (s *server) preview(ctx context.Context, d delivery) (json.RawMessage, error) {
	body, _ := json.Marshal(map[string]any{"id": d.ID, "attempt": max(d.Attempts, 1), "to": d.To, "notification": d.Payload})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.core+fmt.Sprintf(previewPath, d.Provider), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+s.coreTok)
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	switch {
	case err != nil:
		return nil, err
	case resp.StatusCode == http.StatusNotFound:
		return nil, nil
	case resp.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("the channel answered %d", resp.StatusCode)
	}
	var m struct {
		Kind    string `json:"kind"`
		Headers []struct {
			Name  string `json:"name"`
			Value string `json:"value"`
		} `json:"headers"`
		Body string `json:"body"`
	}
	if err := json.Unmarshal(b, &m); err != nil || m.Kind == "" {
		return nil, errors.New("the channel's preview is not one")
	}
	// Only what the contract has goes on to the browser.
	return json.Marshal(m)
}

func (s *server) post(ctx context.Context, d delivery) (msg string, retryAfter time.Duration, err error) {
	body, _ := json.Marshal(map[string]any{"id": d.ID, "attempt": d.Attempts + 1, "to": d.To, "notification": d.Payload})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.core+fmt.Sprintf(deliverPath, d.Provider), bytes.NewReader(body))
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("Authorization", "Bearer "+s.coreTok)
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()
	var out struct {
		Message string                         `json:"message"`
		Error   struct{ Code, Message string } `json:"error"`
	}
	json.NewDecoder(io.LimitReader(resp.Body, maxBodyBytes)).Decode(&out)
	if resp.StatusCode == http.StatusAccepted {
		return out.Message, 0, nil
	}
	if secs, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && secs > 0 {
		retryAfter = min(time.Duration(secs)*time.Second, maxBackoff)
	}
	why := strings.TrimSpace(fmt.Sprintf("%d %s: %s", resp.StatusCode, out.Error.Code, out.Error.Message))
	switch c := resp.StatusCode; {
	case c == http.StatusNotFound && out.Error.Code == "capability_not_found":
		// The channel's plugin is gone; it may come back.
		return "", retryAfter, errors.New(why)
	case c >= 400 && c < 500 && c != http.StatusRequestTimeout && c != http.StatusTooManyRequests:
		return "", 0, &permanent{why}
	}
	return "", retryAfter, errors.New(why)
}
