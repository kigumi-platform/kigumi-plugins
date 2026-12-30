package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/software"
)

// How each service stands: what it runs, held against the dates as they are
// today. Nothing of it is kept in the database; each replica works it out
// from the records.

// line is software an image has, and how long it is supported.
type line struct {
	found
	support
}

// counts says that the software is for the service to act on.
func (l *line) counts() bool { return l.LeftOut == "" }

// standing is how an entity stands: a component or resource with all its
// instances.
type standing struct {
	ref, parent, environment string
	how                      string
	lost                     bool // looks at it have failed for too long
	images                   []standingImage
	// known says that the software of everything it runs is.
	known   bool
	message string // why not
	waiting bool   // nobody has looked at it yet
	state   string // the worst
	facts   endFacts
	sum     string // of the facts
}

type standingImage struct {
	use
	entity string // which of its instances runs it
	lines  []line
	known  bool
	kept   *keptImage // nil before anyone looked
	// reported is set when it is no image, but what a source reports.
	reported *reported
}

// endFacts are the numbers for scorecards. A nil one is "none".
type endFacts struct {
	Known bool // whether all below can be told
	Days  map[string]*int
	Ended []string
}

// The numbers' names.
const (
	daysAll      = "daysLeft"
	daysOS       = "osDaysLeft"
	daysRuntime  = "runtimeDaysLeft"
	daysDatabase = "databaseDaysLeft"
	daysVendor   = "vendorDaysLeft"
)

var daysOf = map[string]string{daysOS: catOS, daysRuntime: catLanguage, daysDatabase: catDatabase}

// view is how everything stands.
type view struct {
	key                        viewKey
	entities                   map[string]*standing
	knownImages, unknownImages int
}

// viewKey is what a view was made of.
type viewKey struct {
	rev      int64
	today    string
	hour     int64 // for maxAgeDays
	dates    *dates
	supports string
	cfg      *config
}

func (k viewKey) judges() viewKey { k.rev, k.hour = 0, 0; return k }

type judgedKey struct {
	from  any // the *keptImage or *reported
	image string
}

var errNotReady = errors.New("the dates have not been read yet")

// matcher finds software with the dates and SoftwareSupports of now.
func (s *server) matcher(ctx context.Context) (*matcher, *supports, error) {
	if s.usedDates.Load() == 0 {
		return nil, nil, errNotReady
	}
	sup, _ := s.support.Load(ctx)
	if sup == nil {
		return nil, nil, errors.New("the catalog has not listed the SoftwareSupports yet")
	}
	return newMatcher(s.dates.Load(), sup.rules, s.config().Count), sup, nil
}

// current is how everything stands now, by the newest there is in the
// database.
func (s *server) current(ctx context.Context) (*view, error) {
	m, sup, err := s.matcher(ctx)
	if err != nil {
		return nil, err
	}
	s.recMu.Lock()
	defer s.recMu.Unlock()
	if err := s.follow(ctx); err != nil {
		return nil, err
	}
	now := s.now().UTC()
	key := viewKey{s.records.rev, now.Format(day), now.Unix() / 3600, m.d, sup.key, s.config()}
	if s.view != nil && s.view.key == key {
		return s.view, nil
	}
	// What an image's software means changes only with the dates and rules.
	before := s.judged
	if s.view == nil || s.view.key.judges() != key.judges() {
		before = nil
	}
	s.judged = make(map[judgedKey][]line, len(before))
	s.view = makeView(s.records, m, key, now, before, s.judged)
	return s.view, nil
}

// makeView works out how everything stands. It takes what before has of the
// images, and puts what it used in after, which can be nil.
func makeView(have records, m *matcher, key viewKey, now time.Time, before, after map[judgedKey][]line) *view {
	v := &view{key: key, entities: make(map[string]*standing, len(have.entities))}
	oldest := now.AddDate(0, 0, -*key.cfg.MaxAgeDays)
	seen := map[string]bool{}
	for ref, k := range have.entities {
		st := &standing{ref: ref, parent: k.parent, environment: k.environment, how: k.how, message: k.message,
			waiting: k.looked.IsZero() && k.tries == 0}
		judged := func(from any, hits []hit, image string) []line {
			at := judgedKey{from, image}
			lines, ok := before[at]
			if !ok {
				lines = m.lines(m.judge(hits, image), key.today, *key.cfg.SoonDays)
			}
			if after != nil {
				after[at] = lines
			}
			return lines
		}
		if k.looked.Before(oldest) { // also never
			st.how, st.lost = "", k.tries > 0
		} else {
			for _, u := range k.uses {
				i := have.images[u.pinned()]
				si := standingImage{use: u, entity: ref, kept: i}
				if i != nil && i.known {
					si.lines, si.known = judged(i, i.hits, u.Image), true
				}
				if p := u.pinned(); p == "" || !seen[p] {
					if seen[p] = true; si.known {
						v.knownImages++
					} else {
						v.unknownImages++
					}
				}
				st.images = append(st.images, si)
			}
		}
		if r := k.reported; r != nil {
			si := standingImage{entity: ref, reported: r}
			switch {
			case r.Known && !r.Observed.Before(oldest):
				if st.how != howDeployed { // it runs, which the newest image isn't known to
					st.how, st.images = howDeployed, nil
				}
				si.lines, si.known = judged(r, r.Hits, ""), true
				st.images = append(st.images, si)
			case len(st.images) == 0:
				if !r.Unasked || r.Reason == string(software.Refused) {
					st.message = r.Message
				}
			case !r.Unasked && r.Reason != string(software.NoSoftware):
				st.images = append(st.images, si) // what it would tell can be what matters
			}
		}
		v.entities[ref] = st
	}
	inside := map[string][]*standing{}
	for _, st := range v.entities {
		if st.parent != "" {
			inside[st.parent] = append(inside[st.parent], st)
		}
	}
	type whole struct {
		how    string
		live   []standingImage
		failed bool
	}
	all := make(map[string]whole, len(v.entities))
	for ref, st := range v.entities {
		// What is known to run counts, and the newest image in its registry
		// only while nothing is.
		w := whole{failed: st.lost}
		if st.how == howDeployed {
			w.how, w.live = howDeployed, st.images
		}
		for _, in := range inside[ref] {
			w.failed = w.failed || in.lost
			if in.how == howDeployed {
				w.how, w.live = howDeployed, append(slices.Clip(w.live), in.images...)
			}
		}
		if w.how == "" {
			w.how, w.live = st.how, st.images
		}
		all[ref] = w
	}
	for ref, w := range all {
		st := v.entities[ref]
		st.how, st.images = w.how, w.live
		st.settle(w.failed, key.today)
	}
	return v
}

// pinned is the image by its digest, as sources take it; "" without one.
func (u *use) pinned() string {
	if u.Digest == "" {
		return ""
	}
	name := u.Image
	if c := strings.LastIndexByte(name, ':'); c > strings.LastIndexByte(name, '/') {
		name = name[:c]
	}
	return name + "@" + u.Digest
}

// lines is until when each of fs is supported.
func (m *matcher) lines(fs []found, today string, soonDays int) []line {
	out := make([]line, 0, len(fs))
	for _, f := range fs {
		p := m.product(f.Software)
		if p == nil {
			continue
		}
		out = append(out, line{f, supportOf(p, releaseOf(p, f.Version), f.Version, m.rules.by[f.Software], today, soonDays)})
	}
	return out
}

// The states from the best to the worst.
var worse = []string{stateNoEnd, stateSupported, stateSecurity, stateUnknown, stateSoon, stateEnded}

// settle works out st's state and facts from what runs. failed says that a
// part of it couldn't be looked at.
func (st *standing) settle(failed bool, today string) {
	st.known = len(st.images) > 0 && !failed && !slices.ContainsFunc(st.images, func(i standingImage) bool { return !i.known })
	f := endFacts{Known: st.known, Days: map[string]*int{}, Ended: []string{}}
	st.state = stateUnknown
	if st.known {
		st.state = stateNoEnd
	}
	least := func(name string, days int) {
		if was := f.Days[name]; was == nil || days < *was {
			f.Days[name] = &days
		}
	}
	for _, i := range st.images {
		for _, l := range i.lines {
			if !l.counts() {
				continue
			}
			if slices.Index(worse, l.State) > slices.Index(worse, st.state) {
				st.state = l.State
			}
			if l.State == stateUnknown {
				f.Known = false // nobody has a date for this version
			}
			if l.State == stateEnded {
				if name := strings.TrimSpace(l.Title + " " + cmp.Or(l.Release, l.Version)); !slices.Contains(f.Ended, name) {
					f.Ended = append(f.Ended, name)
				}
			}
			days := l.Days
			if days == nil && l.State == stateEnded {
				gone := -1 // on a day nobody noted
				days = &gone
			}
			if days != nil {
				least(daysAll, *days)
				for name, category := range daysOf {
					if l.Category == category {
						least(name, *days)
					}
				}
			}
			if l.Vendor != "" {
				least(daysVendor, daysBetween(today, l.Vendor))
			} else if l.VendorEnded {
				least(daysVendor, -1)
			}
		}
	}
	slices.Sort(f.Ended)
	st.facts = f
	b, _ := json.Marshal([]any{st.known, f})
	st.sum = string(b)
}
