package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog/observed"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/serviceaccount"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

// Each subscription's sender takes its queue's oldest item and sends it,
// in order, as a CloudEvent: an event only when the subscription's account
// holds its type's permission on one of the entities it is about, with
// the refs it can't read left out; a resync as it is. One the endpoint
// can take later is tried again with backoff, holding those after it, up
// to events.maxAge; past that, or refused for good, it is dead-lettered,
// kept for Try again on the Deliveries tab, and the next one goes.

const (
	retryMin     = time.Second
	retryMax     = 5 * time.Minute
	allowTTL     = 30 * time.Second
	maxAllowed   = 10000
	ceType       = "application/cloudevents+json"
	ceSpec       = "1.0"
	resyncSuffix = ".resync.v1"
)

// Results of an item, in records and metrics.
const (
	resultDelivered    = "delivered"
	resultDeadLettered = "dead_lettered"
	resultNotAllowed   = "not_allowed"
	resultNotSelected  = "not_selected"
	resultRetried      = "retried"
)

// outcome is what became of one try.
type outcome struct {
	done   string        // a result when the item is done with; "" to try again
	wait   time.Duration // before trying again, at least
	res    result        // the request's, when one was made
	reason string        // the Delivering condition's reason, and a note
	note   string
}

// send sends ref's items until ctx ends.
func (s *server) send(ctx context.Context, q *queues, ref string, kick <-chan struct{}) {
	attempts := 0
	pause := func(d time.Duration) {
		select {
		case <-ctx.Done():
		case <-time.After(d):
		}
	}
	for ctx.Err() == nil {
		it, ok, err := q.head(ctx, ref)
		if err != nil {
			if ctx.Err() == nil && !errors.Is(err, store.ErrUnavailable) {
				slog.Error("cannot read an event subscription's queue; trying again", "subscription", ref, "err", err)
			}
			pause(2 * time.Second)
			continue
		}
		if !ok {
			select {
			case <-ctx.Done():
				return
			case <-kick:
			}
			continue
		}
		attempts++
		o := s.sendItem(ctx, ref, it)
		if o.reason != "" {
			s.reportSending(ctx, ref, o)
		}
		if o.done == "" {
			wait := max(o.wait, min(retryMin<<min(attempts-1, 10), retryMax))
			s.m.deliveries.WithLabelValues(resultRetried).Inc()
			pause(wait)
			continue
		}
		s.m.deliveries.WithLabelValues(o.done).Inc()
		// It was sent, so that is kept also while stopping, and not sent
		// again only because the store was away for a moment.
		at := s.now().UTC()
		for try := 0; ; try++ {
			err := s.records.finish(context.WithoutCancel(ctx), ref, it, o, attempts, at)
			if err == nil {
				break
			}
			if ctx.Err() != nil {
				slog.Error("cannot take a sent event off its queue; it may be sent again", "subscription", ref, "err", err)
				break
			}
			if try == 0 {
				slog.Error("cannot take a sent event off its queue; trying again before the next", "subscription", ref, "err", err)
			}
			pause(min(time.Second<<min(try, 5), 30*time.Second))
		}
		attempts = 0
	}
}

// sendGrace is how long a request under way may go on once its sender is to
// stop: less than what is left of its lease then, and than core waits for a
// plugin to end.
const sendGrace = 5 * time.Second

// finishing is ctx for a request: it ends sendGrace after ctx does. Cut off
// at once, one that had arrived would count as not sent, and be sent again.
func finishing(ctx context.Context) (context.Context, func()) {
	out, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stop := context.AfterFunc(ctx, func() {
		select {
		case <-out.Done():
		case <-time.After(sendGrace):
			cancel()
		}
	})
	return out, func() { stop(); cancel() }
}

// sendItem tries it once for the subscription ref.
func (s *server) sendItem(ctx context.Context, ref string, it item) outcome {
	c := s.config()
	if c == nil {
		return outcome{wait: 30 * time.Second}
	}
	subs, complete := s.subs.Load(ctx)
	i := slices.IndexFunc(subs, func(sub *subscription) bool { return sub.Ref == ref })
	if i < 0 && !complete {
		return outcome{wait: retryMin} // not read yet isn't gone
	}
	if i < 0 || subs[i].Suspend {
		return outcome{wait: 30 * time.Second} // reconcile ends this sender, or empties the queue
	}
	sub := subs[i]
	if s.now().Sub(it.At) > c.EventsMaxAge {
		return outcome{done: resultDeadLettered, reason: "DeadLettered", note: "An event waited longer than " + c.EventsMaxAge.String() + " and was dead-lettered; try it again on the Deliveries tab",
			res: result{message: "not sent within " + c.EventsMaxAge.String()}}
	}
	hooks, complete := s.hooks.Load(ctx)
	j := slices.IndexFunc(hooks, func(h *webhook) bool { return h.Ref == sub.Webhook })
	if j < 0 && !complete {
		return outcome{wait: 10 * time.Second} // not read yet isn't missing
	}
	if j < 0 {
		return outcome{wait: time.Minute, reason: "WebhookMissing", note: "There's no outgoing webhook " + sub.Webhook + "; events wait"}
	}
	h := hooks[j]
	if !slices.Contains(h.Groups, sub.Owner) {
		return outcome{wait: time.Minute, reason: "WebhookNotAllowed", note: sub.Owner + " can't use outgoing webhook " + sub.Webhook + "; events wait"}
	}
	var body []byte
	if it.Resync != "" {
		body = s.cloudEvent(it.ID, s.name+resyncSuffix, s.name, sub.Ref, it.At, sub.Ref, map[string]string{"subscription": sub.Ref, "reason": it.Resync})
	} else {
		var ev events.Received
		if err := json.Unmarshal(it.Event, &ev); err != nil {
			return outcome{done: resultDeadLettered, res: result{message: "the queued event can't be read: " + err.Error()}}
		}
		data, o := s.prepare(ctx, sub, ev)
		if data == nil {
			return o
		}
		body = s.cloudEvent(it.ID, ev.Type, ev.Source, ev.Subject, ev.Time, sub.Ref, data)
	}
	if wait := s.sends.Take(ctx, h.Name, 1, c.PerMinute); wait > 0 {
		return outcome{wait: wait}
	}
	if ctx.Err() != nil {
		return outcome{} // stopping: whoever is next sends it
	}
	under, end := finishing(ctx)
	defer end()
	res := s.post(under, c, h, request{id: it.ID, contentType: ceType, body: func(time.Time) ([]byte, error) { return body, nil }, headers: sub.Headers})
	note := strings.Replace(res.note, "notification", "event", 1)
	switch {
	case res.sent:
		return outcome{done: resultDelivered, res: res, reason: res.reason, note: note}
	case res.retryAfter > 0:
		return outcome{wait: res.retryAfter, res: res, reason: res.reason, note: note}
	}
	return outcome{done: resultDeadLettered, res: res, reason: res.reason, note: strings.TrimSuffix(note, "; not sent") + "; dead-lettered: try it again on the Deliveries tab"}
}

// prepare answers ev's data as sub's account may have it, or why not: nil
// data with the outcome. Every check is as the account, which the plugin
// assumes for the subscription; core audits each time it does.
func (s *server) prepare(ctx context.Context, sub *subscription, ev events.Received) (any, outcome) {
	x, err := s.types.lookup(ctx, ev.Type)
	if err != nil {
		return nil, outcome{wait: 30 * time.Second, reason: "PermissionUnavailable", note: "Couldn't read which events may leave kigumi; events wait"}
	}
	if x == nil {
		return nil, outcome{done: resultNotAllowed} // its type no longer may leave kigumi
	}
	token, acct, err := s.assume.Assume(ctx, sub.Account, sub.Ref)
	switch {
	case errors.Is(err, serviceaccount.ErrNotAssumable) || errors.Is(err, serviceaccount.ErrNoAccount):
		return nil, outcome{wait: time.Minute, reason: "AccountNotAssumable", note: sub.Account + " can't be assumed by " + s.name + "; events wait"}
	case err != nil:
		return nil, outcome{wait: 30 * time.Second, reason: "PermissionUnavailable", note: "Couldn't act as " + sub.Account + "; events wait"}
	case acct.Owner != sub.Owner:
		return nil, outcome{wait: time.Minute, reason: "AccountNotOwned", note: sub.Account + " isn't " + sub.Owner + "'s; events wait"}
	}
	ents := entitiesOf(x, ev.Subject, ev.Data)
	refPaths := map[string][]string{}
	var refs []string
	for _, p := range x.Refs {
		refPaths[p] = refsAt(p, "", ev.Data)
		refs = append(refs, refPaths[p]...)
	}
	allowed, err := s.allowed(ctx, sub.Account, token, x.perm(), ents, refs)
	if err != nil {
		return nil, outcome{wait: 30 * time.Second, reason: "PermissionUnavailable", note: "Couldn't check permissions: " + err.Error() + "; events wait"}
	}
	var kept []string
	for _, e := range ents {
		if allowed[x.perm()+" "+e] {
			kept = append(kept, e)
		}
	}
	if len(kept) == 0 {
		return nil, outcome{done: resultNotAllowed}
	}
	var entity json.RawMessage
	if sub.Entities != nil || sub.Include == includeEntity {
		var selected []string
		for _, ref := range kept {
			raw, err := s.catalog.ReadAs(ctx, ref, token)
			if errors.Is(err, catalog.ErrNotFound) {
				continue // gone, or no longer the account's to read
			}
			if err != nil {
				return nil, outcome{wait: 30 * time.Second, reason: "PermissionUnavailable", note: "Couldn't read " + ref + " as " + sub.Account + "; events wait"}
			}
			if sub.Entities != nil {
				e, err := entitymatch.FromJSON(raw)
				if err != nil {
					continue
				}
				ok, err := s.catalog.Selects(ctx, *sub.Entities, e)
				if err != nil {
					return nil, outcome{wait: 30 * time.Second, reason: "PermissionUnavailable", note: "Couldn't match entities; events wait"}
				}
				if !ok {
					continue
				}
			}
			if entity == nil {
				entity = raw
			}
			selected = append(selected, ref)
		}
		if len(selected) == 0 {
			return nil, outcome{done: resultNotSelected}
		}
		kept = selected
	}
	data := filtered(ev.Data, x, kept, refPaths, func(ref string) bool { return allowed["catalog.entity.read "+ref] })
	if sub.Include == includeEntity {
		return map[string]any{"data": data, "entity": entity}, outcome{}
	}
	return data, outcome{}
}

// filtered is data with the entities field holding only kept, and each
// refs field only the refs readable answers for.
func filtered(data json.RawMessage, x *export, kept []string, refPaths map[string][]string, readable func(string) bool) json.RawMessage {
	var fields map[string]json.RawMessage
	if json.Unmarshal(data, &fields) != nil {
		return data
	}
	set := func(path string, keep func(string) bool) {
		f, ok := strings.CutPrefix(path, "data.")
		if !ok || fields[f] == nil {
			return
		}
		var one string
		if json.Unmarshal(fields[f], &one) == nil {
			if !keep(one) {
				delete(fields, f)
			}
			return
		}
		var many []string
		if json.Unmarshal(fields[f], &many) != nil {
			return
		}
		out := []string{}
		for _, v := range many {
			if keep(v) {
				out = append(out, v)
			}
		}
		fields[f], _ = json.Marshal(out)
	}
	set(x.Entities, func(r string) bool { return slices.Contains(kept, r) })
	for p := range refPaths {
		set(p, readable)
	}
	b, _ := json.Marshal(fields)
	return b
}

// allowCache keeps permission answers for an account for allowTTL, and
// forgets them all when policies or entities change.
type allowCache struct {
	mu sync.Mutex
	m  map[string]allowAnswer
}

type allowAnswer struct {
	allow bool
	at    time.Time
}

func (c *allowCache) forget() {
	c.mu.Lock()
	c.m = nil
	c.mu.Unlock()
}

// allowed answers, as the account whose identity token is token, whether
// it holds perm on each of ents and catalog.entity.read on each of refs,
// keyed "<permission> <ref>". Without a permission provider nothing is
// allowed: events never leave kigumi unchecked.
func (s *server) allowed(ctx context.Context, acct, token, perm string, ents, refs []string) (map[string]bool, error) {
	out := map[string]bool{}
	var checks []authz.Check
	var keys []string
	now := s.now()
	ask := func(p, ref string) {
		k := p + " " + ref
		if _, dup := out[k]; dup || slices.Contains(keys, k) {
			return
		}
		s.allow.mu.Lock()
		a, ok := s.allow.m[acct+" "+k]
		s.allow.mu.Unlock()
		if ok && now.Sub(a.at) < allowTTL {
			out[k] = a.allow
			return
		}
		keys = append(keys, k)
		checks = append(checks, authz.Check{Permission: p, Resource: &authz.Resource{Type: "catalog-entity", Ref: ref}})
	}
	for _, e := range ents {
		ask(perm, e)
	}
	for _, r := range refs {
		ask("catalog.entity.read", r)
	}
	if len(checks) == 0 {
		return out, nil
	}
	allow, enforced, err := s.authz.Authorize(ctx, token, checks)
	if err != nil {
		return nil, err
	}
	if !enforced {
		return nil, errors.New("kigumi has no permission provider, and events never leave it unchecked")
	}
	s.allow.mu.Lock()
	if s.allow.m == nil || len(s.allow.m) > maxAllowed {
		s.allow.m = map[string]allowAnswer{}
	}
	for i, k := range keys {
		out[k] = allow[i]
		s.allow.m[acct+" "+k] = allowAnswer{allow[i], now}
	}
	s.allow.mu.Unlock()
	return out, nil
}

// cloudEvent is the request body: CloudEvents 1.0 in structured JSON, with
// the subscription as the kigumisubscription extension.
func (s *server) cloudEvent(id, typ, publisher, subject string, at time.Time, sub string, data any) []byte {
	ev := map[string]any{
		"specversion": ceSpec, "id": id, "type": typ, "source": s.source(publisher), "time": at.UTC().Format(time.RFC3339Nano),
		"datacontenttype": "application/json", "kigumisubscription": sub,
	}
	if subject != "" {
		ev["subject"] = subject
	}
	if data != nil {
		ev["data"] = data
	}
	b, _ := json.Marshal(ev)
	return b
}

// source is the CloudEvents source of a publisher's events: kigumi's
// address, then the plugin.
func (s *server) source(publisher string) string {
	base := strings.TrimRight(cmpOr(s.baseURL, "urn:kigumi"), "/")
	if strings.HasPrefix(base, "urn:") {
		return base + ":" + publisher
	}
	return base + "/plugins/" + publisher
}

// reportSending reports how a subscription's events go, as its Delivering
// condition: False until one is sent again.
func (s *server) reportSending(ctx context.Context, ref string, o outcome) {
	c := catalog.Condition{Type: "Delivering", Status: "False", Reason: o.reason, Message: clip(o.note, 500)}
	switch {
	case o.done == resultDelivered:
		c.Status = "True"
	case o.done == "":
		c.Severity = catalog.SeverityWarning // tried again: it may yet go
	}
	observed.Report(ctx, s.db, s.status, ref, c)
}
