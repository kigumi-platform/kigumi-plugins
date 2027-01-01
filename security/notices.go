package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/core"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/timezone"
)

// Notifications to teams about their security problems (notify.v1).
//
// They go to whole groups, by mail and chat too, where nobody checks who can
// see the problems of an entity. So they never name a problem: they have how
// many there are, where and until when, and a link to the page, which checks.

const notifyCapability = "notify.v1"

const (
	topicFixNow     = "fix-now"
	topicNew        = "new-problems"
	topicLate       = "late"
	topicAccepted   = "acceptance-ending"
	topicNotScanned = "not-scanned"
)

// topics are the manifest's notifications.
var topics = []map[string]any{
	{"id": topicFixNow, "title": "Security problems to fix now",
		"description": "What your team runs has a security problem to fix now. Sent at once, and then at most every hour"},
	{"id": topicNew, "title": "New security problems",
		"description": "What your team runs has new security problems to fix soon. At most one a day"},
	{"id": topicLate, "title": "Late security problems",
		"description": "Security problems of your team are past their due date. At most one a week"},
	{"id": topicAccepted, "title": "Accepted risks that end",
		"description": "A decision that a security problem needs no fix ends soon, or has ended. At most one a day"},
	{"id": topicNotScanned, "title": "Security scans that stopped",
		"description": "Something your team runs was scanned for security problems and isn't any more. At most one a week"},
}

func topicIDs() (out []string) {
	for _, t := range topics {
		out = append(out, t["id"].(string))
	}
	return out
}

const (
	daily  = 20 * time.Hour // a bit less, so that the time of day doesn't move on
	weekly = 7*24*time.Hour - 4*time.Hour
)

// gaps are the least time between two notifications on a topic to one team.
// What comes up meanwhile is in the next one, so the first start, a new
// scanner or new lists are one notification and not one for each problem.
var gaps = map[string]time.Duration{topicFixNow: time.Hour, topicNew: daily, topicLate: weekly, topicAccepted: daily, topicNotScanned: weekly}

const (
	noticeEvery = 15 * time.Second
	noneEvery   = time.Hour // when no plugin sends notifications
	// settleFor is for how long teams aren't told while results are still
	// being worked out.
	settleFor    = time.Hour
	forgetAfter  = 400 * 24 * time.Hour
	rereadTold   = 24 * time.Hour
	endsSoon     = 14 // days before a RiskAcceptance ends
	endedLately  = 14 // for how many days after it its end is told
	quietFor     = 3  // days without a scan until that is told
	maxTold      = 10 // entities or decisions listed in one notification
	notifyRetry  = 30 * time.Second
	maxNotifyTry = 10 * time.Minute // the longest Retry-After believed
	// maxTitleOut, maxBodyOut and maxLinkOut are notify.v1's.
	maxTitleOut = 120
	maxBodyOut  = 2000
	maxLinkOut  = 512
)

var (
	// errLater ends a round: notify.v1 can't take more now.
	errLater = errors.New("notifications are not taken right now")
	// errNobody ends one too: no plugin sends notifications. Nothing is
	// noted, so that one added later still tells.
	errNobody = errors.New("no plugin sends notifications")
)

// toldKey is what somebody is told about: an entity or a RiskAcceptance.
// Without about it has when they were last told on the topic.
type toldKey struct{ recipient, topic, about string }

// toldOne is one thing that was told, by a hash of its name.
type toldOne struct {
	what uint64
	gone day // since when it isn't there, 0 while it is
}

// teller sends the notifications, in the replica that leads.
type teller struct {
	s         *server
	wait      time.Time // until when nothing is done
	outline   *catalog.Outline
	unsettled time.Time // since when results are being worked out
	told      map[toldKey][]toldOne
	last      map[toldKey]time.Time
	read      time.Time          // when told was
	urgent    map[string][]brief // the problems that can't wait, by entity
}

func hashOf(parts ...string) uint64 {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\n")))
	return binary.BigEndian.Uint64(sum[:])
}

// run sends what there is to tell until ctx ends.
func (t *teller) run(ctx context.Context) {
	tick := time.NewTicker(noticeEvery)
	defer tick.Stop()
	for ctx.Err() == nil {
		if t.s.configured.Load() {
			if err := t.step(ctx); err != nil && ctx.Err() == nil {
				slog.WarnContext(ctx, "can't tell teams about their security problems; trying again", "err", err)
			}
		}
		select {
		case <-ctx.Done():
		case <-tick.C:
		}
	}
}

// news is what one is told of an entity or a RiskAcceptance.
type news struct {
	about, name string
	what        []uint64 // what is new
	all         []uint64 // with what was told before
	count       int
	due         day
	ended       bool
}

func (t *teller) step(ctx context.Context) error {
	s, now := t.s, t.s.now()
	on := s.config().Notify.Topics
	if now.Before(t.wait) || len(on) == 0 {
		return nil
	}
	have, err := s.snapshot(ctx)
	if err != nil {
		return err
	}
	if len(have.entities) == 0 {
		return nil
	}
	if !have.settled() {
		if t.unsettled.IsZero() {
			t.unsettled = now
		}
		if now.Sub(t.unsettled) < settleFor {
			return nil
		}
	} else {
		t.unsettled = time.Time{}
	}
	o, err := s.catalog.Outline(ctx, "", t.outline, "component", "instance", "repository", "resource")
	if err != nil {
		return err
	}
	if t.outline = o; !o.Complete {
		return nil
	}
	if err := t.remember(ctx, now); err != nil {
		return err
	}
	units := unitsOf(o, have)
	if t.urgent, err = s.urgentOnes(ctx, have, units); err != nil {
		return err
	}
	today := dayOf(now)
	by := map[string]map[string][]*news{}
	for topic := range gaps {
		by[topic] = map[string][]*news{}
	}
	for _, u := range units {
		for topic, n := range t.newsOf(u, have, today) {
			by[topic][u.Owner] = append(by[topic][u.Owner], n)
		}
	}
	if err := t.decisions(ctx, units, by[topicAccepted], today); err != nil {
		return err
	}
	for _, id := range topicIDs() {
		if !slices.Contains(on, id) {
			continue
		}
		for _, owner := range sortedOwners(by[id]) {
			err := t.tell(ctx, id, owner, by[id][owner], now)
			if errors.Is(err, errNobody) {
				t.wait = now.Add(noneEvery)
				return nil
			}
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func sortedOwners(by map[string][]*news) []string {
	out := make([]string, 0, len(by))
	for owner := range by {
		out = append(out, owner)
	}
	slices.Sort(out)
	return out
}

// settled says whether everything that runs was looked at: what is told
// before would soon be followed by more.
func (r *records) settled() bool {
	for _, k := range r.entities {
		if k.standing == nil {
			return false
		}
		for _, u := range k.uses {
			if p := u.Pinned(); p != "" {
				if sub := r.subjects[p]; sub == nil || sub.asked == "" && sub.tries == 0 {
					return false
				}
			}
		}
	}
	return true
}

// person reports whether notifications can go to ref: a service account
// reads none.
func person(ref string) bool {
	return strings.HasPrefix(ref, "group:") || strings.HasPrefix(ref, "user:")
}

// unitsOf are what teams are told about: what has an owner who can be told.
// An instance counts with what it is one of.
func unitsOf(o *catalog.Outline, have records) []*unit {
	listed := make(map[string]bool, len(o.Items))
	for _, e := range o.Items {
		listed[e.Ref] = true
	}
	var out []*unit
	for _, e := range o.Items {
		k := have.entities[e.Ref]
		if k == nil || k.standing == nil || k.parent != "" && listed[k.parent] || !person(e.Owner) {
			continue
		}
		out = append(out, &unit{OutlineItem: e, kept: k})
	}
	return out
}

func nameOf(ref, title string) string {
	_, name, _ := strings.Cut(ref, "/")
	return cmp.Or(title, name)
}

// newsOf is what there is to tell of u, by topic.
func (t *teller) newsOf(u *unit, have records, today day) map[string]*news {
	out := map[string]*news{}
	name := nameOf(u.Ref, u.Title)
	told := func(topic string, what uint64) bool {
		return slices.ContainsFunc(t.told[toldKey{u.Owner, topic, u.Ref}], func(o toldOne) bool { return o.what == what })
	}
	if all := t.urgent[u.Ref]; len(all) > 0 {
		for l, topic := range map[level]string{fixNow: topicFixNow, fixSoon: topicNew} {
			n := &news{about: u.Ref, name: name}
			for _, p := range all {
				if p.level != l {
					continue
				}
				n.all = append(n.all, p.what)
				// What was to be fixed now and can wait a bit longer is no news.
				if told(topic, p.what) || l == fixSoon && told(topicFixNow, p.what) {
					continue
				}
				n.what = append(n.what, p.what)
				if p.due != 0 && (n.due == 0 || p.due < n.due) {
					n.due = p.due
				}
			}
			if n.count = len(n.what); n.count > 0 {
				out[topic] = n
			}
		}
	}
	if late, _ := u.standing.late(today); late > 0 {
		out[topicLate] = &news{about: u.Ref, name: name, count: late}
	}
	if since := have.days[u.Ref].unscannedSince(); !u.standing.Scanned && !strings.HasPrefix(u.Ref, "repository:") && since != 0 && today-since >= quietFor {
		// Once for each time that they stop.
		what := hashOf(since.String())
		if !told(topicNotScanned, what) {
			out[topicNotScanned] = &news{about: u.Ref, name: name, what: []uint64{what}, all: []uint64{what}, due: since, count: 1}
		}
	}
	return out
}

// unscannedSince is the day from which on something isn't scanned that was
// before, 0 when it is, or never was.
func (p packed) unscannedSince() (since day) {
	had := false
	p.each(func(d stoodOn) {
		switch {
		case d.scanned:
			had, since = true, 0
		case had && since == 0:
			since = d.day
		}
	})
	return since
}

// decisions adds the RiskAcceptances that end soon, or ended lately.
func (t *teller) decisions(ctx context.Context, units []*unit, to map[string][]*news, today day) error {
	list, complete := t.s.accepts.Load(ctx)
	if !complete {
		return nil
	}
	applied, err := t.s.acceptances(ctx)
	if err != nil {
		return err
	}
	titles := map[string]string{}
	early := map[string]day{} // where a shorter limit counts
	for _, u := range units {
		titles[u.Ref] = u.Title
		for ref, o := range u.standing.Outcomes {
			if o.Ends != 0 && (o.Why == "" || o.Why == whyLate) && (early[ref] == 0 || o.Ends < early[ref]) {
				early[ref] = o.Ends
			}
		}
	}
	c := t.s.config()
	for _, ent := range list.ents {
		a, fs := readAcceptance(ent, c, today)
		if a == nil || stopped(fs) || !person(a.Spec.Owner) {
			continue
		}
		ends := a.Until
		if e := early[a.Ref]; e != 0 && (ends == 0 || e < ends) {
			ends = e
		}
		// Its own name often has the problem in it, so it goes by what it is for.
		refs := a.Spec.AppliesTo.Entities // as it was written, once it is over
		if was := applied[a.Ref]; was != nil {
			refs = was.Entities
		}
		names := make([]string, len(refs))
		for i, ref := range refs {
			names[i] = nameOf(ref, titles[ref])
		}
		ended := ends < today
		if ends == 0 || ends > today+endsSoon || ends < today-endedLately || !ended && applied[a.Ref] == nil {
			continue
		}
		what := hashOf(ends.String(), strconv.FormatBool(ended))
		if slices.ContainsFunc(t.told[toldKey{a.Spec.Owner, topicAccepted, a.Ref}], func(o toldOne) bool { return o.what == what }) {
			continue
		}
		to[a.Spec.Owner] = append(to[a.Spec.Owner], &news{about: a.Ref, name: inShort(names), what: []uint64{what}, all: []uint64{what}, count: 1, due: ends, ended: ended})
	}
	return nil
}

// tell sends owner what of ns is new, unless they heard on the topic a short
// while ago.
func (t *teller) tell(ctx context.Context, topic, owner string, ns []*news, now time.Time) error {
	if last, ok := t.last[toldKey{owner, topic, ""}]; ok && now.Sub(last) < gaps[topic] {
		return nil
	}
	slices.SortFunc(ns, func(a, b *news) int {
		if topic == topicAccepted {
			return cmp.Or(cmp.Compare(a.due, b.due), strings.Compare(a.about, b.about))
		}
		return cmp.Or(b.count-a.count, strings.Compare(a.about, b.about))
	})
	m := t.message(topic, owner, ns, dayOf(now))
	if mount := t.s.pageMount(ctx); mount != "" {
		m.link = mount + "/?" + m.link
	} else {
		m.link = ""
	}
	if err := t.send(ctx, m); err != nil {
		return err
	}
	return t.keep(ctx, topic, owner, ns, now)
}

// message writes the notification about ns. Its link has only the page's
// filters yet.
func (t *teller) message(topic, owner string, ns []*news, today day) message {
	m := message{to: owner, topic: topic, severity: "warning"}
	link, one, first := url.Values{}, len(ns) == 1, ns[0]
	link.Set("owner", owner)
	in := first.name
	if !one {
		in = strconv.Itoa(len(ns)) + " services"
	}
	total := 0
	for _, n := range ns {
		total += n.count
	}
	// The same problem in two services is one to fix in each.
	problems := plural(total, "security problem", "security problems")
	var line func(n *news) string
	switch topic {
	case topicFixNow:
		m.severity, m.title = "danger", problems+" to fix now in "+in
		line = func(n *news) string { return n.name + ": " + strconv.Itoa(n.count) + n.by(" to fix, due ", " to fix") }
		link.Set("show", showProblems)
		link.Set("level", fixNow.String())
	case topicNew:
		m.title = plural(total, "new security problem", "new security problems") + " to fix soon in " + in
		line = func(n *news) string {
			return n.name + ": " + strconv.Itoa(n.count) + n.by(" new, the first due ", " new")
		}
		link.Set("show", showProblems)
		link.Set("level", fixSoon.String())
	case topicLate:
		m.title = plural(total, "security problem is", "security problems are") + " late in " + in
		line = func(n *news) string { return n.name + ": " + strconv.Itoa(n.count) + " late" }
		link.Set("show", showProblems)
		link.Set("late", "true")
	case topicAccepted:
		over := 0
		for _, n := range ns {
			if n.ended {
				over++
			}
		}
		switch {
		case one && first.ended:
			m.title = "An accepted risk has ended" + forWhat(first.name)
		case one:
			m.title = "An accepted risk ends " + inDays(int(first.due-today)) + forWhat(first.name)
		case over == len(ns):
			m.title = strconv.Itoa(over) + " accepted risks have ended"
		case over > 0:
			m.title = strconv.Itoa(len(ns)) + " accepted risks end soon or have ended"
		default:
			m.title = strconv.Itoa(len(ns)) + " accepted risks end soon"
		}
		line = func(n *news) string {
			if n.ended {
				return cmp.Or(n.name, "Nothing that runs") + n.by(": counted until ", "") + ". Its problem is open again"
			}
			return cmp.Or(n.name, "Nothing that runs") + n.by(": counts until ", "") + ". Fix the problem, or decide again"
		}
		if link.Set("show", showAccepted); over == len(ns) { // they aren't listed there any more
			link.Set("show", showProblems)
		}
	case topicNotScanned:
		if m.title = in + " isn't scanned any more"; !one {
			m.title = in + " aren't scanned any more"
		}
		line = func(n *news) string { return n.name + n.by(": no scan counts since ", "") }
		link.Set("show", showNotScanned)
	}
	var b strings.Builder
	what := []string{owner, topic}
	for i, n := range ns {
		if i == maxTold {
			fmt.Fprintf(&b, "And %d more.", len(ns)-i)
		} else if i < maxTold {
			b.WriteString(line(n) + ".\n")
		}
		what = append(what, n.about)
		for _, h := range n.what {
			what = append(what, strconv.FormatUint(h, 36))
		}
	}
	if topic == topicLate {
		what = append(what, today.String())
	}
	slices.Sort(what[2:])
	m.body, m.link, m.dedupe = b.String(), link.Encode(), strings.Join(what, " ")
	return m
}

// by is with and the due day, or without.
func (n *news) by(with, without string) string {
	if n.due == 0 {
		return without
	}
	return with + timezone.FormatDate(time.Unix(int64(n.due)*86400, 0), time.UTC)
}

func forWhat(names string) string {
	if names == "" {
		return ""
	}
	return " for " + names
}

// inShort lists the first few of all.
func inShort(all []string) string {
	if more := len(all) - 3; more > 0 {
		return strings.Join(all[:3], ", ") + " and " + strconv.Itoa(more) + " more"
	}
	return strings.Join(all, ", ")
}

func inDays(days int) string {
	switch days {
	case 0:
		return "today"
	case 1:
		return "tomorrow"
	}
	return "in " + strconv.Itoa(days) + " days"
}

// message is a notification as notify.v1 takes it.
type message struct {
	to, topic, title, body, link, severity string
	// dedupe names it: sent again after a lost answer, it replaces itself.
	dedupe string
}

// send gives m to notify.v1. One it refuses is left out.
func (t *teller) send(ctx context.Context, m message) error {
	sum := sha256.Sum256([]byte(m.dedupe))
	body := map[string]any{"to": []string{m.to}, "topic": m.topic, "title": clip(m.title, maxTitleOut), "body": clip(strings.TrimSpace(m.body), maxBodyOut),
		"severity": m.severity, "dedupeKey": hex.EncodeToString(sum[:])}
	if m.link != "" && len(m.link) <= maxLinkOut {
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
		return errNobody
	case errors.Is(err, core.ErrUnavailable), ctx.Err() != nil:
		result = "failed"
		t.wait = t.s.now().Add(wait)
		return fmt.Errorf("%w: %w", errLater, err)
	}
	result = "refused"
	slog.WarnContext(ctx, "a notification was refused", "topic", m.topic, "err", err)
	return nil
}

// remember reads what was told, and drops what was long ago.
func (t *teller) remember(ctx context.Context, now time.Time) error {
	if t.told != nil && now.Sub(t.read) < rereadTold {
		return nil
	}
	if _, err := t.s.db.Exec(ctx, `DELETE FROM told WHERE at < ?`, store.Nanos(now.Add(-forgetAfter))); err != nil {
		return err
	}
	told, last := map[toldKey][]toldOne{}, map[toldKey]time.Time{}
	err := t.s.db.Each(ctx, `SELECT recipient, topic, about, what, at FROM told`, nil, func(scan func(...any) error) error {
		var k toldKey
		var what []byte
		var at int64
		if err := scan(&k.recipient, &k.topic, &k.about, &what, &at); err != nil {
			return err
		}
		if k.about == "" {
			last[k] = store.Time(at)
		} else {
			told[k] = unpackTold(what)
		}
		return nil
	})
	if err == nil {
		t.told, t.last, t.read = told, last, now
	}
	return err
}

const toldSize = 8 + 4

func packTold(all []toldOne) []byte {
	out := make([]byte, 0, toldSize*len(all))
	for _, o := range all {
		out = binary.BigEndian.AppendUint64(out, o.what)
		out = binary.BigEndian.AppendUint32(out, uint32(o.gone))
	}
	return out
}

func unpackTold(b []byte) (out []toldOne) {
	for ; len(b) >= toldSize; b = b[toldSize:] {
		out = append(out, toldOne{binary.BigEndian.Uint64(b), day(binary.BigEndian.Uint32(b[8:]))})
	}
	return out
}

// withNow is what was told with what is there now. What is gone stays for a
// while, so that a problem that comes and goes is told once.
func withNow(was []toldOne, now []uint64, today day) []toldOne {
	out := make([]toldOne, 0, len(now))
	for _, h := range now {
		out = append(out, toldOne{what: h})
	}
	for _, o := range was {
		if slices.Contains(now, o.what) {
			continue
		}
		if o.gone == 0 {
			o.gone = today
		}
		if today-o.gone < backWithin {
			out = append(out, o)
		}
	}
	return out
}

// keep notes that owner was told of ns.
func (t *teller) keep(ctx context.Context, topic, owner string, ns []*news, now time.Time) error {
	rows := map[toldKey][]toldOne{{owner, topic, ""}: nil}
	for _, n := range ns {
		if len(n.what) > 0 {
			k := toldKey{owner, topic, n.about}
			rows[k] = withNow(t.told[k], n.all, dayOf(now))
		}
	}
	err := t.s.db.Tx(ctx, func(tx *store.Tx) error {
		for k, all := range rows {
			if _, err := tx.Exec(`INSERT INTO told (recipient, topic, about, what, at) VALUES (?, ?, ?, ?, ?) ON CONFLICT (recipient, topic, about) DO UPDATE SET what = excluded.what, at = excluded.at`,
				k.recipient, k.topic, k.about, packTold(all), store.Nanos(now)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.told = nil // what the database has counts
		return err
	}
	for k, all := range rows {
		if k.about == "" {
			t.last[k] = now
		} else {
			t.told[k] = all
		}
	}
	return nil
}
