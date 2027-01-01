package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/celx"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/core"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/timezone"
)

// The topics of the notifications the plugin sends (notify.v1).
const (
	notifyCapability = "notify.v1"

	topicDropped   = "level-dropped"
	topicChanged   = "scorecard-changed"
	topicGoal      = "goal-near"
	topicExemption = "exemption-ending"
)

const (
	noticeEvery = 15 * time.Second
	datesEvery  = time.Hour // for goals and exemptions
	// settleFor is how long a drop waits: others of the same owner join it
	// in one notification, and one that is made up for is not told at all.
	settleFor = 2 * time.Minute
	// noticeOld is when a drop that couldn't be told is no news anymore.
	noticeOld    = 24 * time.Hour
	notifyRetry  = 30 * time.Second
	maxNotifyTry = 10 * time.Minute // the longest Retry-After believed
	maxNamed     = 10               // entities named in a notification
	maxTo        = 100              // recipients of one, notify.v1's limit
	// maxTitleOut and maxBodyOut are notify.v1's.
	maxTitleOut = 120
	maxBodyOut  = 2000
	maxDays     = 10 // of notify.goalDays and notify.exemptionDays
	// maxHints is how many entities get an event of their own when they
	// change together; more are one event about the scorecard.
	maxHints = 200
	// resultChanged is scorecard.v1's own event.
	resultChanged = "scorecard.result.changed.v1"
)

// defaultDays are the days before a date on which people are told.
var defaultDays = []int{14, 3}

// topics are the manifest's notifications.
var topics = []map[string]any{
	{"id": topicDropped, "title": "Level dropped on a scorecard",
		"description": "Something your team owns dropped to a lower level on a scorecard"},
	{"id": topicChanged, "title": "Level dropped because a scorecard changed",
		"description": "A scorecard, its levels or an exemption changed, and entities your team owns dropped to a lower level. One notification for each change"},
	{"id": topicGoal, "title": "Scorecard goal due soon",
		"description": "A goal's date is near, and entities your team owns aren't there yet"},
	{"id": topicExemption, "title": "Scorecard exemption ends soon",
		"description": "An exemption your team answers for, or that covers entities your team owns, ends soon"},
}

// ownerRE is a full ref events and notifications can go to.
var ownerRE = regexp.MustCompile(`^(user|group|serviceaccount):[a-z0-9]([a-z0-9._-]{0,62}[a-z0-9])?/[a-z0-9]([a-z0-9._-]{0,62}[a-z0-9])?$`)

// ownerOf is a full ref of who owns something, "" for one nobody can be
// told by.
func ownerOf(s string) string {
	ref := celx.NormalizeRef(s, "group")
	if !ownerRE.MatchString(ref) {
		return ""
	}
	return ref
}

func (e *entity) owner() string {
	spec, _ := e.raw["spec"].(map[string]any)
	o, _ := spec["owner"].(string)
	return ownerOf(o)
}

// person reports whether notifications can go to ref: service accounts get
// none.
func person(ref string) bool { return ref != "" && !strings.HasPrefix(ref, "serviceaccount:") }

// dropped reports whether to is a lower level than from. Not having enough
// data is no lower level, and neither is a level the scale no longer has.
func (c *card) dropped(from string, to place) bool {
	i := c.scale.index(from)
	return i >= 0 && to.state == rated && c.scale.index(to.level) < i
}

// ---- events ----

// hints are the results on a scorecard that changed together.
type hints struct {
	owners map[string]string // by entity, up to maxHints
	n      int
}

// add notes a change people would see.
func (h *hints) add(c change) {
	if c.was != nil && c.was.place == c.place && c.was.checks == c.checks {
		return
	}
	if h.owners == nil {
		h.owners = map[string]string{}
	}
	if h.n++; h.n <= maxHints {
		h.owners[c.entity] = c.owner
	}
}

// publish tells open pages and other plugins to look again.
func (s *server) publish(ctx context.Context, c *card, h *hints) {
	if s.events == nil || h.n == 0 {
		return
	}
	data := map[string]string{"scorecard": c.ref}
	keeper := ownerOf(c.owner)
	to := func(refs ...string) []string {
		slices.Sort(refs)
		return slices.DeleteFunc(slices.Compact(refs), func(r string) bool { return r == "" })
	}
	if h.n > maxHints {
		if to := to(keeper); len(to) > 0 {
			s.events.PublishContext(ctx, events.Event{Type: resultChanged, Subject: c.ref, Data: data, To: to})
		}
		return
	}
	var evs []events.Event
	for _, ref := range slices.Sorted(maps.Keys(h.owners)) {
		if to := to(keeper, h.owners[ref]); len(to) > 0 {
			evs = append(evs, events.Event{Type: resultChanged, Subject: ref, Data: data, To: to})
		}
	}
	s.events.PublishContext(ctx, evs...)
}

// ---- notifications ----

// notice is a drop its owner is not told of yet.
type notice struct {
	card, entity, owner, was, reason string
	first, last                      time.Time
}

// teller sends the notifications, in the replica that leads.
type teller struct {
	s     *server
	wait  time.Time // until when notify.v1 is not asked again
	dates time.Time // when goals and exemptions were last looked at
	// outline is the last catalog.v1 listing, to ask whether it changed.
	outline *catalog.Outline
}

// errLater ends a round: notify.v1 can't take more now.
var errLater = errors.New("notifications are not taken right now")

// run sends what there is to tell until ctx ends.
func (t *teller) run(ctx context.Context) {
	tick := time.NewTicker(noticeEvery)
	defer tick.Stop()
	for ctx.Err() == nil {
		if err := t.step(ctx); err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "cannot tell owners about their scorecards; trying again", "err", err)
		}
		select {
		case <-ctx.Done():
		case <-tick.C:
		}
	}
}

func (t *teller) step(ctx context.Context) error {
	s, now := t.s, t.s.now()
	if now.Before(t.wait) {
		return nil
	}
	set, complete := s.sets.Load(ctx)
	if !complete || set == nil || set.facts.unread {
		return nil
	}
	swept, err := s.rec.sweeps(ctx)
	if err != nil {
		return err
	}
	// Only once everything was measured by today's rule: half a sweep would
	// tell half of it.
	current := func(c *card) bool { return swept[c.ref].rule == set.rule(c, now) }
	if err := t.drops(ctx, set, current, now); err != nil {
		return err
	}
	if now.Sub(t.dates) < datesEvery {
		return nil
	}
	waiting, err := t.goals(ctx, set, current, now)
	if err != nil {
		return err
	}
	if err := t.exemptions(ctx, set, now); err != nil {
		return err
	}
	if !waiting {
		t.dates = now
	}
	return nil
}

// drops tells owners of levels that dropped: one notification for an owner,
// a scorecard and whether the scorecard is why.
func (t *teller) drops(ctx context.Context, set *set, current func(*card) bool, now time.Time) error {
	s := t.s
	all, err := s.rec.notices(ctx)
	if err != nil {
		return err
	}
	type key struct {
		card, owner string
		rule        bool
	}
	groups := map[key][]notice{}
	for _, n := range all {
		k := key{n.card, n.owner, n.reason == becauseCard}
		groups[k] = append(groups[k], n)
	}
	for _, k := range slices.SortedFunc(maps.Keys(groups), func(a, b key) int {
		return cmp.Or(cmp.Compare(a.card, b.card), cmp.Compare(a.owner, b.owner), strings.Compare(strconv.FormatBool(a.rule), strconv.FormatBool(b.rule)))
	}) {
		ns := groups[k]
		first := slices.MinFunc(ns, func(a, b notice) int { return a.first.Compare(b.first) }).first
		c := set.cards[k.card]
		switch {
		case now.Sub(first) > noticeOld, c != nil && !c.notify, set.ents[k.card] == nil:
			if err := s.rec.settled(ctx, ns); err != nil {
				return err
			}
			continue
		case c == nil, now.Sub(first) < settleFor, !current(c):
			continue
		}
		refs := make([]string, len(ns))
		for i, n := range ns {
			refs[i] = n.entity
		}
		rows := map[string]*row{}
		for page := range slices.Chunk(refs, pageSize) {
			got, err := s.rec.rows(ctx, c.ref, page)
			if err != nil {
				return err
			}
			maps.Copy(rows, got)
		}
		still := slices.DeleteFunc(slices.Clone(ns), func(n notice) bool {
			w := rows[n.entity]
			return w == nil || !c.dropped(n.was, w.place)
		})
		if len(still) > 0 {
			titles, _, err := t.catalog(ctx, set)
			if err != nil {
				return err
			}
			if err := t.send(ctx, t.dropped(ctx, c, k.owner, k.rule, still, rows, titles, first)); err != nil {
				return err
			}
		}
		if err := s.rec.settled(ctx, ns); err != nil {
			return err
		}
	}
	return nil
}

// dropped writes the notification about ns, which are of one owner.
func (t *teller) dropped(ctx context.Context, c *card, owner string, rule bool, ns []notice, rows map[string]*row, titles map[string]string, first time.Time) message {
	name := func(level string) string {
		if i := c.scale.index(level); i >= 0 {
			return c.scale.levels[i].Title
		}
		return c.scale.unrated
	}
	fixes := func(w *row) string {
		var out []string
		checks := w.kept()
		if n := c.next(w.place, checks); n != nil {
			for _, id := range n.Checks {
				i := slices.IndexFunc(c.checks, func(k *check) bool { return k.id == id })
				if i < 0 {
					continue
				}
				title := c.checks[i].title
				if slices.ContainsFunc(checks, func(k keptCheck) bool { return k.ID == id && k.Status == notKnown }) {
					title += " (unknown)"
				}
				out = append(out, title)
			}
		}
		if more := len(out) - 3; more > 0 {
			out = append(out[:3], strconv.Itoa(more)+" more")
		}
		return strings.Join(out, ", ")
	}
	m := message{to: []string{owner}, topic: topicDropped, severity: "warning",
		// The same drops, sent again after a lost answer, replace the first.
		dedupe: strings.Join([]string{c.ref, owner, strconv.FormatBool(rule), strconv.FormatInt(first.Unix(), 10)}, " ")}
	var b strings.Builder
	if rule {
		m.topic = topicChanged
		m.title = c.title + " changed: " + amount(len(ns), "entity", "entities") + " of yours dropped a level"
		b.WriteString("The scorecard, its levels or an exemption changed, not your entities.\n\n")
	}
	if len(ns) == 1 {
		n, w := ns[0], rows[ns[0].entity]
		if !rule {
			m.title = titles[n.entity] + " dropped to " + name(w.level) + " on " + c.title
		}
		fmt.Fprintf(&b, "%s was at %s and is now at %s.", titles[n.entity], name(n.was), name(w.level))
		if f := fixes(w); f != "" {
			b.WriteString(" To get back up: " + f + ".")
		}
		m.link = t.entityPage(ctx, n.entity)
	} else {
		if !rule {
			m.title = strconv.Itoa(len(ns)) + " of your entities dropped a level on " + c.title
		}
		for i, n := range ns {
			if i == maxNamed {
				fmt.Fprintf(&b, "And %d more.", len(ns)-i)
				break
			}
			w := rows[n.entity]
			fmt.Fprintf(&b, "%s: %s → %s", titles[n.entity], name(n.was), name(w.level))
			if f := fixes(w); f != "" {
				b.WriteString(". Fix: " + f)
			}
			b.WriteString("\n")
		}
		m.link = t.page(ctx, c, owner)
	}
	m.body = b.String()
	return m
}

// goals tells owners what isn't there yet when a goal's date is near.
// waiting says that a scorecard is still being worked out.
func (t *teller) goals(ctx context.Context, set *set, current func(*card) bool, now time.Time) (waiting bool, _ error) {
	s := t.s
	for _, ref := range slices.Sorted(maps.Keys(set.cards)) {
		c := set.cards[ref]
		due := map[string]int{}
		for _, g := range c.goals {
			if d, ok := near(set.conf.goalDays, g.by, now); ok {
				due[g.id] = d
			}
		}
		if len(due) == 0 || !c.notify {
			continue
		}
		if !current(c) {
			waiting = true
			continue
		}
		stands, _, err := s.readBoard(ctx, c)
		if err != nil {
			return waiting, err
		}
		titles, owners, err := t.catalog(ctx, set)
		if err != nil {
			return waiting, err
		}
		es := make([]seen, 0, len(stands))
		for ref, st := range stands {
			es = append(es, seen{catalog.OutlineItem{Ref: ref}, st})
		}
		slices.SortFunc(es, func(a, b seen) int { return strings.Compare(a.Ref, b.Ref) })
		progress := c.progress(es, now)
		for i, g := range c.goals {
			d, ok := due[g.id]
			if !ok || progress[i].State != "open" {
				continue
			}
			behind := map[string][]string{} // titles, by owner
			for _, e := range es {
				if o := owners[e.Ref]; person(o) && g.counts(e.stand) && e.at < g.level+2 {
					behind[o] = append(behind[o], titles[e.Ref])
				}
			}
			what := strings.Join([]string{"goal", c.ref, g.id, g.by.Format(time.DateOnly), strconv.Itoa(d)}, " ")
			told, err := s.rec.toldOf(ctx, what)
			if err != nil {
				return waiting, err
			}
			level := c.scale.levels[g.level].Title
			for _, o := range slices.Sorted(maps.Keys(behind)) {
				if told[o] {
					continue
				}
				if err := t.send(ctx, message{to: []string{o}, topic: topicGoal, severity: "info", dedupe: strings.Join([]string{"goal", c.ref, g.id, o}, " "),
					title: "Goal due " + in(g.by, now) + ": " + g.title,
					body: fmt.Sprintf("%s of yours still to reach %s on %s by %s: %s.",
						amount(len(behind[o]), "entity", "entities"), level, c.title, date(g.by), names(behind[o])),
					link: t.page(ctx, c, o)}); err != nil {
					return waiting, err
				}
				if err := s.rec.tell(ctx, what, []string{o}, now); err != nil {
					return waiting, err
				}
			}
		}
	}
	return waiting, nil
}

// exemptions tells whoever answers for an exemption that ends soon, and the
// owners of what it excuses.
func (t *teller) exemptions(ctx context.Context, set *set, now time.Time) error {
	s := t.s
	for _, ref := range slices.Sorted(maps.Keys(set.exemptions)) {
		x := set.exemptions[ref]
		c := set.cards[x.card]
		d, ok := near(set.conf.exemptionDays, x.expires, now)
		if !ok || c == nil || !c.notify {
			continue
		}
		what := strings.Join([]string{"exemption", x.ref, x.expires.Format(time.DateOnly), strconv.Itoa(d)}, " ")
		told, err := s.rec.toldOf(ctx, what)
		if err != nil {
			return err
		}
		to := map[string]bool{}
		add := func(o string) {
			if person(o) && !told[o] {
				to[o] = true
			}
		}
		add(x.owner)
		var failed error
		done, err := s.each(ctx, set.conf, c.namespace, x.match, 0, func(es []*entity) {
			refs, owner := []string{}, map[string]string{}
			for _, e := range es {
				refs = append(refs, e.ref())
				owner[e.ref()] = e.owner()
			}
			rows, err := s.rec.rows(ctx, c.ref, refs) // the scorecard's own only
			failed = cmp.Or(failed, err)
			for ref := range rows {
				add(owner[ref])
			}
		})
		if err := cmp.Or(err, failed); err != nil {
			return err
		}
		if !done {
			return errors.New("the catalog has not listed every entity yet")
		}
		var checks []string
		for _, k := range c.checks {
			if slices.Contains(x.checks, k.id) {
				checks = append(checks, k.title)
			}
		}
		for page := range slices.Chunk(slices.Sorted(maps.Keys(to)), maxTo) {
			if err := t.send(ctx, message{to: page, topic: topicExemption, severity: "warning", dedupe: x.ref,
				title: "Exemption ends " + in(x.expires, now) + ": " + set.ents[x.ref].title(),
				body: fmt.Sprintf("From %s on, these checks of %s count again: %s. Fix them before then, or ask for a later date.",
					date(x.expires.AddDate(0, 0, 1)), c.title, names(checks)),
				link: t.entityPage(ctx, x.ref)}); err != nil {
				return err
			}
			if err := s.rec.tell(ctx, what, page, now); err != nil {
				return err
			}
		}
	}
	return nil
}

// near is the smallest of days that by is at most as many days away as, not
// ok when it is further away or over.
func near(days []int, by, now time.Time) (d int, ok bool) {
	left := int(by.Sub(day(now)).Hours() / 24)
	for _, n := range days {
		if left >= 0 && left <= n && (!ok || n < d) {
			d, ok = n, true
		}
	}
	return d, ok
}

func in(by, now time.Time) string {
	switch left := int(by.Sub(day(now)).Hours() / 24); left {
	case 0:
		return "today"
	case 1:
		return "tomorrow"
	default:
		return "in " + strconv.Itoa(left) + " days"
	}
}

// date is a day, which is the same one in every time zone.
func date(d time.Time) string { return timezone.FormatDate(d, d.Location()) }

func amount(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}

// names lists up to maxNamed of all.
func names(all []string) string {
	if more := len(all) - maxNamed; more > 0 {
		return strings.Join(all[:maxNamed], ", ") + " and " + strconv.Itoa(more) + " more"
	}
	return strings.Join(all, ", ")
}

// catalog is the title and the owner of every entity a scorecard can be
// for, by ref.
func (t *teller) catalog(ctx context.Context, set *set) (titles, owners map[string]string, _ error) {
	kinds := map[string]bool{}
	for _, c := range set.cards {
		for _, k := range c.match.Kinds {
			kinds[k] = true
		}
	}
	o, err := t.s.catalog.Outline(ctx, "", t.outline, slices.Sorted(maps.Keys(kinds))...)
	if err != nil {
		return nil, nil, err
	}
	t.outline = o
	titles, owners = make(map[string]string, len(o.Items)), make(map[string]string, len(o.Items))
	for _, i := range o.Items {
		_, name, _ := strings.Cut(i.Ref, "/")
		titles[i.Ref], owners[i.Ref] = cmp.Or(i.Title, name), ownerOf(i.Owner)
	}
	return titles, owners, nil
}

// mount is where capability's provider has its pages, "" when that can't be
// told: a notification without a link is still one.
func (t *teller) mount(ctx context.Context, capability string) string {
	ps, err := t.s.calls().Providers(ctx, capability, "")
	if err != nil || len(ps) == 0 || !strings.HasPrefix(ps[0].Mount, "/") {
		return ""
	}
	return strings.TrimRight(ps[0].Mount, "/")
}

func (t *teller) entityPage(ctx context.Context, ref string) string {
	if m := t.mount(ctx, "catalog.v1"); m != "" {
		return m + "/" + strings.Replace(ref, ":", "/", 1)
	}
	return ""
}

// page is the Scorecards page on c, with what owner has.
func (t *teller) page(ctx context.Context, c *card, owner string) string {
	m, err := t.s.calls().Mount(ctx, t.s.name)
	if err != nil {
		slog.WarnContext(ctx, "a link to the Scorecards page is left out", "err", err)
	} else {
		return m + "/?" + url.Values{"scorecard": {c.ref}, "owner": {owner}}.Encode()
	}
	return ""
}

// message is a notification as notify.v1 takes it.
type message struct {
	to                                 []string
	topic, title, body, link, severity string
	dedupe                             string
}

// send gives m to notify.v1. One it refuses is left out, and one nobody
// takes because no such plugin is installed; errLater says to stop for now.
func (t *teller) send(ctx context.Context, m message) error {
	body := map[string]any{"to": m.to, "topic": m.topic, "title": shorten(m.title, maxTitleOut), "body": shorten(strings.TrimSpace(m.body), maxBodyOut),
		"severity": m.severity, "dedupeKey": hash(m.dedupe)}
	if m.link != "" && len(m.link) <= 512 {
		body["link"] = m.link
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	ans, err := t.s.calls().Do(ctx, core.Request{Method: http.MethodPost, Path: core.Path(notifyCapability, "", "/notifications"), Body: body, MaxAnswer: maxBodyBytes})
	wait := notifyRetry
	if err == nil {
		if n, aerr := strconv.Atoi(ans.Header.Get("Retry-After")); aerr == nil && n > 0 {
			wait = min(time.Duration(n)*time.Second, maxNotifyTry)
		}
		err = ans.Err()
	}
	result := "sent"
	defer func() { t.s.metrics.told.WithLabelValues(m.topic, result).Inc() }()
	switch {
	case err == nil:
		return nil
	case errors.Is(err, core.ErrNotInstalled):
		result = "not_installed"
		return nil
	case errors.Is(err, core.ErrUnavailable), ctx.Err() != nil:
		result = "failed"
		t.wait = t.s.now().Add(wait)
		return fmt.Errorf("%w: %w", errLater, err)
	}
	result = "refused"
	slog.WarnContext(ctx, "a notification was refused", "topic", m.topic, "err", err)
	return nil
}

// ---- records ----

// notices are the drops no owner was told of yet.
func (r *records) notices(ctx context.Context) ([]notice, error) {
	var out []notice
	err := r.db.Each(ctx, `SELECT scorecard, entity, owner, was_level, reason, first_at, last_at FROM notices ORDER BY scorecard, entity`, nil, func(scan func(...any) error) error {
		var n notice
		var first, last int64
		err := scan(&n.card, &n.entity, &n.owner, &n.was, &n.reason, &first, &last)
		n.first, n.last = store.Time(first), store.Time(last)
		out = append(out, n)
		return err
	})
	return out, err
}

// settled drops ns, but not one that dropped again since it was read.
func (r *records) settled(ctx context.Context, ns []notice) error {
	return r.db.Tx(ctx, func(tx *store.Tx) error {
		for _, n := range ns {
			if _, err := tx.Exec(`DELETE FROM notices WHERE scorecard = ? AND entity = ? AND last_at = ?`, n.card, n.entity, store.Nanos(n.last)); err != nil {
				return err
			}
		}
		return nil
	})
}

// toldOf is who was told of what.
func (r *records) toldOf(ctx context.Context, what string) (map[string]bool, error) {
	out := map[string]bool{}
	err := r.db.Each(ctx, `SELECT recipient FROM told WHERE what = ?`, []any{what}, func(scan func(...any) error) error {
		var who string
		err := scan(&who)
		out[who] = true
		return err
	})
	return out, err
}

func (r *records) tell(ctx context.Context, what string, who []string, now time.Time) error {
	return r.db.Tx(ctx, func(tx *store.Tx) error {
		for _, w := range who {
			if _, err := tx.Exec(`INSERT INTO told (what, recipient, at) VALUES (?, ?, ?) ON CONFLICT (what, recipient) DO NOTHING`, what, w, store.Nanos(now)); err != nil {
				return err
			}
		}
		return nil
	})
}
