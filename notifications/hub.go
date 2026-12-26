package main

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/core"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
	records "kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/timezone"
)

// sent is a notification on its way through the hub.
type sent struct {
	note
	ID       string // the hub's id for it, the same for every recipient
	Topic    topic
	Groups   []group // the groups the sender named
	Required bool
}

// route decides, for each recipient and each group, what goes out on
// which channel, and hands it there: the inbox at once, other channels
// through the delivery record.
//
//   - A person's inbox copy goes out when any way they are reached wants
//     it: named, unless they turned the topic off; through a group, when
//     the group takes it (inbox on, severity and topics) and they turned
//     neither the topic nor that group off. A silence covering one way
//     leaves the others. Its reason is the first way that wants it.
//   - Their own email goes out for what names them, when they opted in
//     for the topic.
//   - A required topic reaches everyone's inbox and own email whatever
//     they chose; only a global silence holds it back.
//   - Each named group's routes go out when the group takes it, every
//     route that matches and is active (activeDuring), once each: to its
//     email or a destination, such as its webhook (see policy.go).
//   - A route's mutedDuring holds back what it sends while its schedules
//     are active; never a required topic.
//   - A group's mutes hold back, while their schedules are active, what
//     matches of what reaches people through the group and of its routes,
//     as the group's silences do; never a required topic.
func (s *server) route(ctx context.Context, to []recipient, n sent, cfg *config) (int, error) {
	now := s.now().UTC()
	key := n.Plugin + "/" + n.Topic.ID
	policies := map[string]*policy{}
	groupOf := func(ref string) *policy {
		p, ok := policies[ref]
		if !ok {
			p = s.policyOf(ctx, ref, cfg)
			policies[ref] = p
		}
		return p
	}
	subj := func(channel, recipient, via string) *subject {
		return &subject{Plugin: n.Plugin, Topic: n.Topic.ID, Severity: n.Severity, Channel: channel,
			Recipient: recipient, Group: via, Labels: n.Labels, Required: n.Required}
	}
	pay := func(why reason) payload {
		p := payload{ID: n.ID, Plugin: n.Plugin, Topic: n.Topic.ID, TopicTitle: n.Topic.Title, Title: n.Title, Body: n.Body,
			Severity: n.Severity, At: n.At, Reason: why, Labels: n.Labels, Required: n.Required}
		if n.Link != "" && s.baseURL != "" {
			p.URL = s.baseURL + n.Link
		}
		return p
	}
	var ds []*delivery
	viaRoute := ""
	record := func(ch channel, chID string, addr address, why reason, h held, failed string) {
		p := pay(why)
		if len(n.Timestamps) > 0 {
			loc := s.zoneFor(ctx, addr.Ref, n.Groups)
			addr.Timezone = loc.String()
			p.Title, p.Body = timezone.Fill(p.Title, n.Timestamps, loc), timezone.Fill(p.Body, n.Timestamps, loc)
			p.Timestamps = n.Timestamps
		}
		d := &delivery{ID: newID(), Channel: chID, Provider: ch.Plugin, To: addr, Payload: p,
			Status: statusPending, Created: now, Updated: now, Route: viaRoute, TraceParent: logs.TraceParent(ctx)}
		switch {
		case h.silence != "" || h.mute != "":
			d.Status, d.Silence, d.Mute = statusSilenced, h.silence, h.mute
		case failed != "":
			d.Status, d.Error = statusFailed, failed
		}
		ds = append(ds, d)
	}
	chs := sync.OnceValue(func() []channel { return s.channels.all(ctx) })
	sched := s.schedules.lookup(ctx)
	silenced, err := s.silences.all(ctx)
	if err != nil {
		return 0, err
	}
	people := make([]string, len(to))
	for i, r := range to {
		people[i] = r.User
	}
	choices, err := s.prefs.of(ctx, people)
	if err != nil {
		return 0, err
	}
	// holder is what holds back d, sent through group g when g is not nil,
	// by g's route route (-1 for none): a silence first, then the route's
	// mutedDuring, then one of g's mutes.
	holder := func(d *subject, g *policy, route int) held {
		if id := silencedBy(silenced, d, now); id != "" {
			return held{silence: id}
		}
		if g == nil {
			return held{}
		}
		if route >= 0 {
			if id := g.routeMuting(route, d, now, sched); id != "" {
				return held{mute: id}
			}
		}
		return held{mute: g.muting(d, now, sched)}
	}

	var inbox []inboxCopy
	for _, r := range to {
		p := choices[r.User]
		var chosen *reason
		var hold held
		for i, why := range r.Reasons {
			via := ""
			var g *policy
			want := n.Required || p.inbox(key)
			if why.Type == reasonGroup {
				via = why.Ref
				g = groupOf(why.Ref)
				want = n.Required || want && g.Inbox && g.takes(subj(channelInbox, r.User, via)) && p.groupInbox(why.Ref, key)
			}
			if !want {
				continue
			}
			if h := holder(subj(channelInbox, r.User, via), g, -1); h.any() {
				hold = h
				continue
			}
			chosen = &r.Reasons[i]
			break
		}
		switch {
		case chosen != nil:
			inbox = append(inbox, inboxCopy{r.User, *chosen})
		case hold.any():
			record(channel{}, channelInbox, address{Ref: r.User}, r.Reasons[0], hold, "")
		}

		direct := r.Reasons[0].Type == reasonDirect
		if !n.Required && !(direct && p.email(key, cfg.PersonalEmail)) {
			continue
		}
		ch, ok := byAddress(chs(), "email")
		if !ok {
			continue
		}
		why := r.Reasons[0]
		if h := holder(subj(ch.ID, r.User, ""), nil, -1); h.any() {
			record(ch, ch.ID, address{Ref: r.User}, why, h, "")
			continue
		}
		u, err := s.people.get(ctx, r.User)
		switch {
		case err != nil:
			slog.Warn("cannot look up a person's email address", "user", r.User, "err", err)
			record(ch, ch.ID, address{Ref: r.User}, why, held{}, "cannot look up their email address: "+err.Error())
		case u.Email != "":
			record(ch, ch.ID, address{Ref: r.User, Name: u.Name, Email: u.Email}, why, held{}, "")
		case !n.Required:
			// They asked for email, but the catalog has no address for them.
			record(ch, ch.ID, address{Ref: r.User, Name: u.Name}, why, held{}, "the catalog has no email address for them (profile.email)")
		}
	}

	for _, g := range n.Groups {
		p := groupOf(g.Ref)
		if !p.takes(subj("", g.Ref, g.Ref)) {
			continue
		}
		why := reason{Type: reasonGroup, Ref: g.Ref}
		sent := map[string]bool{}
		for i := range p.Routes {
			rt := &p.Routes[i]
			viaRoute = cmpOr(p.Ref, "groupDefaults") + " to " + rt.To
			if !rt.activeAt(now, sched) {
				continue
			}
			if rt.To == routeEmail {
				ch, ok := byAddress(chs(), "email")
				if !ok || sent[ch.ID] || !rt.matches(subj(ch.ID, g.Ref, g.Ref)) {
					continue
				}
				sent[ch.ID] = true
				switch h := holder(subj(ch.ID, g.Ref, g.Ref), p, i); {
				case h.any():
					record(ch, ch.ID, address{Ref: g.Ref, Name: g.Name}, why, h, "")
				case g.Email == "":
					record(ch, ch.ID, address{Ref: g.Ref, Name: g.Name}, why, held{}, "the catalog has no email address for the group (profile.email)")
				default:
					record(ch, ch.ID, address{Ref: g.Ref, Name: g.Name, Email: g.Email}, why, held{}, "")
				}
				continue
			}
			ch, chID, dest, err := p.resolve(rt, chs())
			addr := address{Ref: g.Ref, Name: g.Name, Destination: dest}
			if sent[chID+"/"+dest] || !rt.matches(subj(chID, g.Ref, g.Ref)) {
				continue
			}
			sent[chID+"/"+dest] = true
			switch h := holder(subj(chID, g.Ref, g.Ref), p, i); {
			case err != nil:
				record(ch, chID, addr, why, held{}, err.Error())
			case h.any():
				record(ch, chID, addr, why, h, "")
			default:
				record(ch, chID, addr, why, held{}, "")
			}
		}
		viaRoute = ""
	}

	// Both or neither, so a send tried again after a failure tells no one
	// twice.
	err = s.db.Tx(ctx, func(tx *records.Tx) error {
		if err := deliver(tx, inbox, n.note, cfg.MaxPerUser); err != nil {
			return err
		}
		return addDeliveries(tx, ds, cfg.MaxDeliveries)
	})
	if err != nil {
		return 0, err
	}
	reached := make([]string, len(inbox))
	for i, c := range inbox {
		reached[i] = c.User
	}
	s.store.changed(reached...)
	m := s.metrics
	m.received.WithLabelValues(n.Plugin, n.Severity).Inc()
	m.inbox.WithLabelValues(n.Severity).Add(float64(len(inbox)))
	for _, d := range ds {
		switch {
		case d.Silence != "":
			m.held.WithLabelValues(d.Channel, "silence").Inc()
		case d.Mute != "":
			m.held.WithLabelValues(d.Channel, "mute").Inc()
		case d.Status == statusFailed: // it could not be addressed: never tried
			m.attempts.WithLabelValues(d.Channel, attemptFailed).Inc()
		}
	}
	return len(inbox), nil
}

// held is what holds a delivery back: a silence, by id, or a group's
// mute, as policy.muting names it.
type held struct{ silence, mute string }

func (h held) any() bool { return h.silence != "" || h.mute != "" }

func channelByID(chs []channel, id string) (channel, bool) {
	for _, ch := range chs {
		if ch.ID == id {
			return ch, true
		}
	}
	return channel{}, false
}

func (ch channel) has(dest string) bool {
	_, ok := ch.destination(dest)
	return ok
}

func (ch channel) destination(name string) (destination, bool) {
	for _, d := range ch.Destinations {
		if d.Name == name {
			return d, true
		}
	}
	return destination{}, false
}

// allows reports whether group may use the destination name.
func (ch channel) allows(name, group string) bool {
	d, ok := ch.destination(name)
	return ok && d.allows(group)
}

// ---- people ----

// person is a user as the catalog has them, for their email.
type person struct {
	Name     string
	Email    string
	Timezone string // profile.timezone, "" for none
}

// peopleCache holds people the hub looked up, for peopleTTL.
type peopleCache struct {
	s *server

	mu sync.Mutex
	m  map[string]cachedPerson
}

type cachedPerson struct {
	person
	at time.Time
}

const peopleTTL = 5 * time.Minute

// get answers user from the catalog; one it does not have has no address.
func (c *peopleCache) get(ctx context.Context, user string) (person, error) {
	c.mu.Lock()
	last, known := c.m[user]
	c.mu.Unlock()
	if known {
		if c.s.now().Sub(last.at) < peopleTTL {
			return last.person, nil
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, knownWait)
		defer cancel()
	}
	var e struct {
		Metadata struct {
			Title string `json:"title"`
		} `json:"metadata"`
		Spec struct {
			Profile struct {
				DisplayName string `json:"displayName"`
				Email       string `json:"email"`
				Timezone    string `json:"timezone"`
			} `json:"profile"`
		} `json:"spec"`
	}
	_, name, _ := strings.Cut(strings.TrimPrefix(user, "user:"), "/")
	err := c.s.coreGet(ctx, core.Path("catalog.v1", "", "/entities/user/default/"+name), &e)
	if err != nil && !errors.Is(err, core.ErrNotFound) { // nobody of that name: all empty
		if known {
			return last.person, nil // as the catalog last had them
		}
		return person{}, err
	}
	p := person{Name: e.Spec.Profile.DisplayName, Email: e.Spec.Profile.Email, Timezone: e.Spec.Profile.Timezone}
	if p.Name == "" {
		p.Name = e.Metadata.Title
	}
	c.mu.Lock()
	if c.m == nil {
		c.m = map[string]cachedPerson{}
	}
	c.m[user] = cachedPerson{p, c.s.now()}
	c.mu.Unlock()
	return p, nil
}
