package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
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

// Notifications to teams about the software they run (notify.v1).

const (
	notifyCapability = "notify.v1"

	topicEnding = "support-ending"
	topicEnded  = "support-ended"
)

const (
	noticeEvery = time.Minute
	// newsEvery is the least time between two notifications on a topic to
	// one team: what comes up meanwhile is in the next one. So the first
	// start, or new dates that move many ends, is one notification.
	newsEvery    = 20 * time.Hour
	roundEvery   = time.Hour // when everything was told
	notifyRetry  = 30 * time.Second
	maxNotifyTry = 10 * time.Minute // the longest Retry-After believed
	maxTold      = 10               // named in one notification
	maxNamed     = 3                // entities named for a version
	// maxTitleOut and maxBodyOut are notify.v1's.
	maxTitleOut   = 120
	maxBodyOut    = 2000
	maxNotifyDays = 10
	urgentDays    = 30 // from when on a notification is a warning
)

// defNotifyDays are the days before the last one on which teams are told.
var defNotifyDays = []int{180, 90, 30}

// topics are the manifest's notifications.
var topics = []map[string]any{
	{"id": topicEnding, "title": "Software support ends soon",
		"description": "Support for a version your team runs ends soon. At most one a day, with every version it is about"},
	{"id": topicEnded, "title": "Software out of support",
		"description": "A version your team runs isn't supported any more. At most one a day, with every version it is about"},
}

type notifyConfig struct {
	Days  *[]int `json:"days"`
	Ended *bool  `json:"ended"`
}

func (c *notifyConfig) check() error {
	if c.Days == nil {
		c.Days = &defNotifyDays
	}
	if len(*c.Days) > maxNotifyDays {
		return fmt.Errorf("notify.days: at most %d", maxNotifyDays)
	}
	for i, d := range *c.Days {
		if d < 0 || d > maxSoonDays {
			return fmt.Errorf("notify.days[%d]: 0 to %d days", i, maxSoonDays)
		}
	}
	if c.Ended == nil {
		yes := true
		c.Ended = &yes
	}
	return nil
}

// news is a version a team is to be told of.
type news struct {
	line
	what     string // the key it is kept under once told
	entities []string
}

// teller sends the notifications, in the replica that leads.
type teller struct {
	s       *server
	wait    time.Time // until when nothing is done
	outline *catalog.Outline
}

var (
	// errLater ends a round: notify.v1 can't take more now.
	errLater = errors.New("notifications are not taken right now")
	// errNobody ends one too: no plugin sends notifications. Nothing is
	// noted, so that one added later still tells.
	errNobody = errors.New("no plugin sends notifications")
)

// run sends what there is to tell until ctx ends.
func (t *teller) run(ctx context.Context) {
	tick := time.NewTicker(noticeEvery)
	defer tick.Stop()
	for ctx.Err() == nil {
		if t.s.configured.Load() {
			if err := t.step(ctx); err != nil && ctx.Err() == nil {
				slog.WarnContext(ctx, "can't tell teams about their software; trying again", "err", err)
			}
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
	if s.usedDates.Load() == 0 {
		return nil
	}
	if _, complete := s.support.Load(ctx); !complete {
		return nil // a company's date can be missing
	}
	v, err := s.current(ctx)
	if err != nil {
		return err
	}
	if len(v.entities) == 0 || v.reading() {
		return nil
	}
	o, err := s.catalog.Outline(ctx, "", t.outline, runKinds...)
	if err != nil {
		return err
	}
	if t.outline = o; !o.Complete {
		return nil
	}
	conf := s.config().Notify
	for topic, byOwner := range v.news(o, conf) {
		for _, owner := range slices.Sorted(maps.Keys(byOwner)) {
			err := t.tell(ctx, topic, owner, byOwner[owner], now)
			if errors.Is(err, errNobody) {
				t.wait = now.Add(roundEvery)
				return nil
			}
			if err != nil {
				return err
			}
		}
	}
	t.wait = now.Add(roundEvery)
	return nil
}

// reading reports whether something that runs was never looked at: what is
// told now would soon be followed by more.
func (v *view) reading() bool {
	for _, st := range v.entities {
		if st.waiting {
			return true
		}
		for _, i := range st.images {
			if i.reported == nil && i.kept == nil && i.Pinned() != "" {
				return true
			}
		}
	}
	return false
}

// news is what there is to tell, by topic and team, the first to end first.
// An instance counts with what it is one of.
func (v *view) news(o *catalog.Outline, conf notifyConfig) map[string]map[string][]*news {
	out := map[string]map[string][]*news{topicEnding: {}, topicEnded: {}}
	listed := make(map[string]bool, len(o.Items))
	for _, e := range o.Items {
		listed[e.Ref] = true
	}
	at := map[[2]string]*news{} // by team and what
	for _, e := range o.Items {
		st := v.entities[e.Ref]
		if st == nil || st.parent != "" && listed[st.parent] || !person(e.Owner) {
			continue
		}
		_, name, _ := strings.Cut(e.Ref, "/")
		name = cmp.Or(e.Title, name)
		had := map[string]bool{}
		for _, i := range st.images {
			for _, l := range i.lines {
				topic, near := l.tells(conf)
				if topic == "" {
					continue
				}
				k := l.key()
				what := strings.Join([]string{topic, k.software, k.release, k.until, near}, " ")
				if had[what] {
					continue
				}
				had[what] = true
				n := at[[2]string{e.Owner, what}]
				if n == nil {
					n = &news{line: l, what: what}
					at[[2]string{e.Owner, what}] = n
					out[topic][e.Owner] = append(out[topic][e.Owner], n)
				}
				n.entities = append(n.entities, name)
			}
		}
	}
	for _, byOwner := range out {
		for _, ns := range byOwner {
			slices.SortFunc(ns, func(a, b *news) int {
				return cmp.Or(strings.Compare(a.Until, b.Until), strings.Compare(a.what, b.what))
			})
			for _, n := range ns {
				slices.Sort(n.entities)
			}
		}
	}
	return out
}

// tells is the topic l is news on, "" for none, and which of the days it
// is about.
func (l *line) tells(conf notifyConfig) (topic, near string) {
	if !l.counts() {
		return "", ""
	}
	if l.State == stateEnded {
		if !*conf.Ended {
			return "", ""
		}
		return topicEnded, ""
	}
	if l.Days == nil || *l.Days < 0 {
		return "", ""
	}
	d := -1
	for _, n := range *conf.Days {
		if *l.Days <= n && (d < 0 || n < d) {
			d = n
		}
	}
	if d < 0 {
		return "", ""
	}
	return topicEnding, strconv.Itoa(d)
}

// person reports whether notifications can go to ref: a service account
// reads none.
func person(ref string) bool {
	return strings.HasPrefix(ref, "group:") || strings.HasPrefix(ref, "user:")
}

// tell sends owner what of ns it wasn't told of yet, unless it heard on the
// topic a short while ago.
func (t *teller) tell(ctx context.Context, topic, owner string, ns []*news, now time.Time) error {
	told, last, err := t.s.toldOf(ctx, topic, owner)
	if err != nil {
		return err
	}
	fresh := slices.DeleteFunc(slices.Clone(ns), func(n *news) bool { return told[n.what] })
	if len(fresh) == 0 || now.Sub(last) < newsEvery {
		return nil
	}
	if err := t.send(ctx, t.message(ctx, topic, owner, fresh, now)); err != nil {
		return err
	}
	return t.s.tell(ctx, topic, owner, fresh, now)
}

// message writes the notification about ns.
func (t *teller) message(ctx context.Context, topic, owner string, ns []*news, now time.Time) message {
	m := message{to: owner, topic: topic, severity: "warning", dedupe: strings.Join([]string{owner, topic, now.UTC().Format(day)}, " ")}
	if topic == topicEnding && !slices.ContainsFunc(ns, func(n *news) bool { return *n.Days <= urgentDays }) {
		m.severity = "info"
	}
	link := url.Values{"owner": {owner}}
	first := ns[0]
	switch one := len(ns) == 1; {
	case one && topic == topicEnded:
		m.title = first.name() + " isn't supported any more"
	case one:
		m.title = "Support for " + first.name() + " ends " + in(*first.Days)
	case topic == topicEnded:
		m.title = strconv.Itoa(len(ns)) + " versions you run aren't supported any more"
	default:
		m.title = "Support for " + strconv.Itoa(len(ns)) + " versions you run ends soon"
	}
	if len(ns) == 1 {
		k := first.key()
		link.Set("show", showEntities)
		link.Set("software", k.software)
		link.Set("release", k.release)
	}
	var b strings.Builder
	for i, n := range ns {
		if i == maxTold {
			fmt.Fprintf(&b, "And %d more.", len(ns)-i)
			break
		}
		b.WriteString(n.name())
		if until, err := time.Parse(day, n.Until); err == nil {
			date := timezone.FormatDate(until, until.Location())
			if topic == topicEnded {
				b.WriteString(", supported until " + date)
			} else {
				b.WriteString(", supported until " + date + " (" + in(*n.Days) + ")")
			}
		}
		b.WriteString(". Runs in " + names(n.entities) + ".")
		if n.MoveTo != "" {
			b.WriteString(" Move to " + n.MoveTo + ".")
		}
		b.WriteString("\n")
	}
	m.body = b.String()
	if mount := t.s.pageMount(ctx); mount != "" {
		m.link = mount + "/?" + link.Encode()
	}
	return m
}

func in(days int) string {
	switch days {
	case 0:
		return "today"
	case 1:
		return "tomorrow"
	}
	return "in " + strconv.Itoa(days) + " days"
}

// names lists up to maxNamed of all.
func names(all []string) string {
	if more := len(all) - maxNamed; more > 0 {
		return strings.Join(all[:maxNamed], ", ") + " and " + strconv.Itoa(more) + " more"
	}
	return strings.Join(all, ", ")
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

// toldOf is what recipient was told on topic, and when last.
func (s *server) toldOf(ctx context.Context, topic, recipient string) (told map[string]bool, last time.Time, _ error) {
	told = map[string]bool{}
	err := s.db.Each(ctx, `SELECT what, at FROM told WHERE recipient = ? AND topic = ?`, []any{recipient, topic}, func(scan func(...any) error) error {
		var what string
		var at int64
		err := scan(&what, &at)
		told[what] = true
		if t := store.Time(at); t.After(last) {
			last = t
		}
		return err
	})
	return told, last, err
}

func (s *server) tell(ctx context.Context, topic, recipient string, ns []*news, now time.Time) error {
	return s.db.Tx(ctx, func(tx *store.Tx) error {
		for _, n := range ns {
			if _, err := tx.Exec(`INSERT INTO told (what, recipient, topic, at) VALUES (?, ?, ?, ?) ON CONFLICT (what, recipient) DO NOTHING`, n.what, recipient, topic, store.Nanos(now)); err != nil {
				return err
			}
		}
		return nil
	})
}
