package main

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/findings"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/running"
	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

// How each entity stands. The replica that works holds the problems of what
// runs against the clocks, the lists and the config, and keeps the counts.

// standing is how an entity stands: a component or resource with all its
// instances, each problem once.
type standing struct {
	At     time.Time `json:"at"`
	How    string    `json:"how,omitempty"`
	Images int       `json:"images,omitempty"`
	// Unscanned are the images among them without a scan for vulnerabilities
	// that is new enough.
	Unscanned int `json:"unscanned,omitempty"`
	// Scanned says that all that runs is known, and has one.
	Scanned bool      `json:"scanned"`
	Oldest  time.Time `json:"oldest,omitzero"` // the oldest scan that counts
	// Searched says that all its code was scanned for secrets.
	Searched bool `json:"searched,omitempty"`
	counts
	// Due are how many problems are due on each day, so that who is late can
	// be told on any later day.
	Due map[day]int `json:"due,omitempty"`
	// Outcomes are what became of the RiskAcceptances that are about one of
	// its problems, by ref.
	Outcomes map[string]outcome `json:"outcomes,omitempty"`
	Tools    []string           `json:"tools,omitempty"` // that found any problem in it
	Hash     string             `json:"hash,omitempty"`  // of its problems, as they are kept
}

// counts are the open problems by what matters of them, and how many don't
// count because somebody decided so.
type counts struct {
	FixNow   int `json:"fixNow,omitempty"`
	FixSoon  int `json:"fixSoon,omitempty"`
	Plan     int `json:"plan,omitempty"`
	Later    int `json:"later,omitempty"`
	Critical int `json:"critical,omitempty"`
	High     int `json:"high,omitempty"`
	Secrets  int `json:"secrets,omitempty"`
	Accepted int `json:"accepted,omitempty"` // by a RiskAcceptance
	InTools  int `json:"inTools,omitempty"`  // decided in the tool that found it
}

// late is how many problems are past their due day, and by how many days at
// most.
func (s *standing) late(today day) (n, most int) {
	for d, c := range s.Due {
		if d < today {
			n += c
			most = max(most, int(today-d))
		}
	}
	return n, most
}

// sum changes when something people or scorecards see does.
func (s *standing) sum() string {
	if s == nil {
		return ""
	}
	n := *s
	n.At, n.Hash = time.Time{}, ""
	late, most := s.late(dayOf(s.At))
	b, _ := json.Marshal([]any{n, late, most})
	return string(b)
}

// stands is a problem as it is for one entity.
type stands struct {
	*problem
	level level
	due   day
	first day    // since when it is known there
	marks marked // what makes it urgent
	where where
	by    string // who decided that it needs no fix: a RiskAcceptance's ref or inTool, "" for nobody
}

const inTool = "tool"

type judged map[string]*stands

// add adds a problem, or what is worse of it when it is there. One that is
// open somewhere is open.
func (j judged) add(p *stands) {
	was := j[p.Key]
	if was == nil || was.by != "" && p.by == "" {
		j[p.Key] = p
		return
	}
	if was.by == "" && p.by != "" {
		return
	}
	n := *was
	if p.level > n.level {
		n.level, n.by = p.level, p.by
	}
	n.marks, n.where, n.first = n.marks|p.marks, max(n.where, p.where), min(n.first, p.first)
	if p.due != 0 && (n.due == 0 || p.due < n.due) {
		n.due = p.due
	}
	if p.Severity.Worse(n.Severity) {
		n.problem = p.problem
	}
	j[p.Key] = &n
}

func (j judged) count(to *standing) {
	to.Due = map[day]int{}
	for _, p := range j {
		if p.by == inTool {
			to.InTools++
			continue
		} else if p.by != "" {
			to.Accepted++
			continue
		}
		switch p.level {
		case fixNow:
			to.FixNow++
		case fixSoon:
			to.FixSoon++
		case plan:
			to.Plan++
		default:
			to.Later++
		}
		switch p.Severity {
		case findings.Critical:
			to.Critical++
		case findings.High:
			to.High++
		}
		if p.Kind == findings.Secret {
			to.Secrets++
		}
		if p.due != 0 {
			to.Due[p.due]++
		}
	}
}

// clockOf is the clock of p among those of a place. Another tool can have
// brought a better name for it since, which doesn't make it new.
func clockOf(cs map[string]*clock, p *problem) (*clock, string) {
	if c := cs[p.Key]; c != nil {
		return c, p.Key
	}
	_, pkg, ok := strings.Cut(p.Key, "|")
	if !ok || p.Kind != findings.Vulnerability {
		return nil, ""
	}
	var first *clock
	at := ""
	for _, a := range p.Aliases {
		if c := cs[a+"|"+pkg]; c != nil && (first == nil || c.First < first.First) {
			first, at = c, a+"|"+pkg
		}
	}
	return first, at
}

// tick brings the clocks of a place up to date with the problems its
// subjects have today.
func tick(cs map[string]*clock, subjects [][]*problem, today day, l *lists, c *config) {
	seen := map[string][marks]bool{}
	for _, ps := range subjects {
		for _, p := range ps {
			has := marksOf(p, l, c)
			for m, was := range seen[p.Key] {
				has[m] = has[m] || was
			}
			if _, at := clockOf(cs, p); at != "" && at != p.Key {
				cs[p.Key] = cs[at]
				delete(cs, at)
			}
			seen[p.Key] = has
		}
	}
	for key, has := range seen {
		if cs[key] == nil {
			cs[key] = &clock{}
		}
		cs[key].see(has, today)
	}
	for key, k := range cs {
		if _, ok := seen[key]; !ok && k.miss(today) {
			delete(cs, key)
		}
	}
}

// world is what standings are worked out from in one step.
type world struct {
	records
	what     *running.Map
	inside   map[string][]string        // the instances of each
	places   map[string]map[string]bool // the subjects of each place
	usedBy   map[string]map[string]bool // the families that have what is in a place
	tiers    map[string]string
	accepted map[string][]*acceptance // those for each entity
	owners   map[string]func(string) []string
	config   *config
	lists    *lists
	today    day
	now      time.Time
	problems func(context.Context, *subject) ([]*problem, error)
	clocks   func(context.Context, string) (map[string]*clock, error)
}

func put(m map[string]map[string]bool, at, what string) {
	if m[at] == nil {
		m[at] = map[string]bool{}
	}
	m[at][what] = true
}

// newWorld finds who has what in it.
func newWorld(have records, what *running.Map, tiers map[string]string, accepted map[string]*acceptance, c *config, l *lists, now time.Time) *world {
	w := &world{records: have, what: what, inside: map[string][]string{}, places: map[string]map[string]bool{}, usedBy: map[string]map[string]bool{},
		tiers: tiers, accepted: map[string][]*acceptance{}, owners: map[string]func(string) []string{}, config: c, lists: l, today: dayOf(now), now: now}
	for _, name := range slices.Sorted(maps.Keys(accepted)) {
		if a := accepted[name]; !a.over(w.today) {
			for _, ref := range a.Entities {
				w.accepted[ref] = append(w.accepted[ref], a)
			}
		}
	}
	for ref, k := range have.entities {
		if strings.HasPrefix(ref, "repository:") {
			continue
		}
		family := cmp.Or(k.parent, ref)
		if k.parent != "" {
			w.inside[k.parent] = append(w.inside[k.parent], ref)
		}
		put(w.places, ref, ref)
		put(w.usedBy, ref, family)
		for _, u := range k.uses {
			if p := u.Pinned(); p != "" {
				put(w.places, u.Name(), p)
				put(w.usedBy, u.Name(), family)
			}
		}
		if t := what.Targets[ref]; t != nil {
			for _, f := range t.Folders {
				put(w.usedBy, f.Repository, family)
			}
		}
	}
	for ref, r := range what.Repositories {
		if r.Image == "" && !r.Archived {
			put(w.places, ref, ref)
			put(w.usedBy, ref, ref)
			w.owners[ref] = what.Owners(ref)
		}
	}
	return w
}

// family are the entities whose standing is worked out together with ref's.
func (w *world) family(ref string) []string {
	return append([]string{ref}, slices.Sorted(slices.Values(w.inside[ref]))...)
}

// where is how far what an entity runs got. Production is the safe guess
// for an environment nobody described.
func (w *world) where(k *kept) where {
	if k.how == running.Newest {
		return notDeployed
	}
	if tier := w.tiers[k.environment]; tier != "" && tier != "production" {
		return runs
	}
	return inProduction
}

// member is what is worked out of one entity of a family.
type member struct {
	k      *kept
	itself *subject // what sources tell of itself, nil for nothing
	since  map[string]since
	images judged // what is in the images it runs
	own    judged // what was found in itself, or its code
	stands standing
	all    map[string]outcome // of its RiskAcceptances
	lost   bool               // nobody could tell for too long what it runs
	// ownScan is the newest scan of itself for vulnerabilities.
	ownScan time.Time
	// searched says that all its code was scanned for secrets.
	searched bool
	scans    map[string]time.Time // the newest of each image, zero for none that counts
}

// newestScan is when k was last scanned for vulnerabilities, zero when that
// is too long ago.
func (w *world) newestScan(k *subject) (at time.Time) {
	if k == nil {
		return at
	}
	for _, a := range k.answers {
		for _, sc := range a.Scans {
			if slices.Contains(sc.Kinds, findings.Vulnerability) && sc.ObservedAt.After(at) {
				at = sc.ObservedAt
			}
		}
	}
	if at.Before(w.now.AddDate(0, 0, -*w.config.ScanWithin)) {
		return time.Time{}
	}
	return at
}

// searched says whether somebody looked for secrets in all of a folder
// lately.
func (w *world) searched(k *subject, folder string) bool {
	if k == nil {
		return false
	}
	for _, a := range k.answers {
		for _, sc := range a.Scans {
			if slices.Contains(sc.Kinds, findings.Secret) && !sc.ObservedAt.Before(w.now.AddDate(0, 0, -*w.config.ScanWithin)) && (sc.Path == "" || catalogspec.RepositoryPathContains(sc.Path, folder)) {
				return true
			}
		}
	}
	return false
}

// decide tells who decided that p needs no fix in the entity of k, "" for
// nobody, and notes what became of each RiskAcceptance about it.
func (w *world) decide(k *kept, all map[string]outcome, p *problem, l level, reached day) (by string) {
	for _, a := range slices.Concat(w.accepted[k.entity], w.accepted[k.parent]) {
		if !a.about(p) {
			continue
		}
		o := a.counts(p, l, reached, w.today, w.config)
		note(all, a.Ref, o)
		if o.Why == "" && by == "" {
			by = a.Ref
		}
	}
	if by == "" && p.Decision != nil && w.config.byTool(l) {
		return inTool
	}
	return by
}

// judgeAll adds what k has to j, as it is for the entity of, that has it
// since.
func (w *world) judgeAll(ctx context.Context, of *kept, all map[string]outcome, j judged, k *subject, place string, from since, at where, only func(*problem) bool) error {
	if k == nil {
		return nil
	}
	ps, err := w.problems(ctx, k)
	if err != nil || len(ps) == 0 {
		return err
	}
	cs, err := w.clocks(ctx, place)
	if err != nil {
		return err
	}
	for _, p := range ps {
		if only != nil && !only(p) {
			continue
		}
		c, _ := clockOf(cs, p)
		if c == nil { // its place is looked at next
			c = &clock{}
			c.see(marksOf(p, w.lists, w.config), w.today)
		}
		l, due := judge(c, &from, at, w.config.within())
		j.add(&stands{problem: p, level: l, due: due, first: max(c.First, from.From[notDeployed]), marks: c.has(), where: at, by: w.decide(of, all, p, l, reached(c, &from, at, l))})
	}
	return nil
}

// fileOf is where in its Repository a problem is: its file, or the folder
// its scan looked at.
func fileOf(p *problem, k *subject) string {
	if p.Location != nil {
		return p.Location.Path
	}
	for _, b := range p.By {
		if a := k.answers[b.Source]; a != nil {
			for _, sc := range a.Scans {
				if sc.ID == b.Scan && sc.Path != "" {
					return sc.Path
				}
			}
		}
	}
	return ""
}

// work works out how ref, a component or resource, and its instances stand.
func (w *world) work(ctx context.Context, ref string) ([]*kept, error) {
	if strings.HasPrefix(ref, "repository:") {
		return w.repository(ctx, ref)
	}
	var ms []*member
	oldest := w.now.AddDate(0, 0, -*w.config.MaxAgeDays)
	for _, r := range w.family(ref) {
		k := w.entities[r]
		if k == nil {
			continue
		}
		m := &member{k: k, since: maps.Clone(k.since), images: judged{}, own: judged{}, all: map[string]outcome{}, scans: map[string]time.Time{}}
		if m.since == nil {
			m.since = map[string]since{}
		}
		ms = append(ms, m)
		at := w.where(k)
		here := func(place string) since {
			s := m.since[place]
			s.at(at, w.today)
			m.since[place] = s
			return s
		}
		own := here("")
		if k.looked.Before(oldest) { // also never
			m.lost = k.tries > 0
		} else {
			for _, u := range k.uses {
				image := w.subjects[u.Pinned()]
				m.scans[cmp.Or(u.Pinned(), u.Image)] = w.newestScan(image)
				if err := w.judgeAll(ctx, k, m.all, m.images, image, u.Name(), here(u.Name()), at, nil); err != nil {
					return nil, err
				}
			}
			m.stands.How = k.how
		}
		itself := w.subjects[r]
		m.itself, m.ownScan = itself, w.newestScan(itself)
		if err := w.judgeAll(ctx, k, m.all, m.own, itself, r, own, at, nil); err != nil {
			return nil, err
		}
		m.searched = w.searched(itself, "")
		if t := w.what.Targets[r]; t != nil {
			done := map[string]bool{}
			m.searched = m.searched || len(t.Folders) > 0 && !slices.ContainsFunc(t.Folders, func(f running.Folder) bool { return !w.searched(w.subjects[f.Repository], f.Path) })
			for _, f := range t.Folders {
				owners, code := w.owners[f.Repository], w.subjects[f.Repository]
				if owners == nil || code == nil || done[f.Repository] {
					continue
				}
				done[f.Repository] = true
				err := w.judgeAll(ctx, k, m.all, m.own, code, f.Repository, here(f.Repository), at, func(p *problem) bool { return slices.Contains(owners(fileOf(p, code)), r) })
				if err != nil {
					return nil, err
				}
			}
		}
		for place, s := range m.since {
			if w.today-s.Last >= backWithin {
				delete(m.since, place)
			}
		}
	}
	var out []*kept
	for i, m := range ms {
		of := ms[i : i+1]
		if i == 0 {
			of = ms // with all its instances
		}
		n := *m.k
		all := judged{}
		n.since, n.standing = m.since, w.settle(of, m, all)
		if err := n.keepItems(m.k, all); err != nil {
			return nil, err
		}
		out = append(out, &n)
	}
	return out, nil
}

// settle is how m stands with all of ms, and puts its problems in all. What is known to run counts, and
// the newest image in a registry only while nothing is.
func (w *world) settle(ms []*member, m *member, all judged) *standing {
	st := &standing{At: w.now, Searched: m.searched}
	st.Outcomes = map[string]outcome{}
	scans := map[string]time.Time{}
	deployed := slices.ContainsFunc(ms, func(m *member) bool { return m.stands.How == running.Deployed })
	lost := false
	for _, x := range ms {
		lost = lost || x.lost
		for ref, o := range x.all {
			note(st.Outcomes, ref, o)
		}
		if x == m || x.stands.How != running.Newest {
			for _, p := range x.own {
				all.add(p)
			}
		}
		if deployed && x.stands.How != running.Deployed || !deployed && x != m {
			continue
		}
		st.How = x.stands.How
		maps.Copy(scans, x.scans)
		for _, p := range x.images {
			all.add(p)
		}
	}
	if len(scans) == 0 && !m.ownScan.IsZero() {
		scans[m.k.entity] = m.ownScan // a tool that knows the service, not its images
	} else if len(scans) == 0 {
		scans = instanceScans(ms)
	} else {
		st.Images = len(scans)
	}
	for _, at := range scans {
		if at.IsZero() {
			st.Unscanned++
		} else if st.Oldest.IsZero() || at.Before(st.Oldest) {
			st.Oldest = at
		}
	}
	st.Scanned = len(scans) > 0 && st.Unscanned == 0 && !lost
	all.count(st)
	return st
}

// instanceScans are the newest scans of the instances in ms by tools that know
// what each one runs, but not its images. An instance that such a tool has no
// scan of has a zero one.
func instanceScans(ms []*member) map[string]time.Time {
	tools := map[string]bool{}
	for _, x := range ms {
		if x.itself != nil && !x.ownScan.IsZero() {
			for source, a := range x.itself.answers {
				tools[source] = tools[source] || slices.ContainsFunc(a.Scans, func(s findings.Scan) bool { return slices.Contains(s.Kinds, findings.Vulnerability) })
			}
		}
	}
	scans := map[string]time.Time{}
	for _, x := range ms {
		if x.itself == nil {
			continue
		}
		for source := range x.itself.answers {
			if tools[source] {
				scans[x.k.entity] = x.ownScan
			}
		}
	}
	return scans
}

// repository works out what is in files of a Repository that are in no
// service's folder. It has a standing only when somebody scanned it.
func (w *world) repository(ctx context.Context, ref string) ([]*kept, error) {
	k, code, owners := w.entities[ref], w.subjects[ref], w.owners[ref]
	scanned := false
	if code != nil {
		for _, a := range code.answers {
			scanned = scanned || len(a.Scans) > 0
		}
	}
	if owners == nil || k == nil && !scanned {
		return nil, nil
	}
	n := &kept{entity: ref, uses: []running.Use{}}
	if k != nil {
		*n = *k
	}
	if r := w.what.Repositories[ref]; r != nil {
		n.owners = r.Owners
	}
	from := n.since[""]
	from.at(inProduction, w.today)
	n.since = map[string]since{"": from}
	j, all := judged{}, map[string]outcome{}
	if err := w.judgeAll(ctx, n, all, j, code, ref, from, inProduction, func(p *problem) bool { return len(owners(fileOf(p, code))) == 0 }); err != nil {
		return nil, err
	}
	n.standing = &standing{Outcomes: all, At: w.now, Oldest: w.newestScan(code)}
	n.standing.Scanned = !n.standing.Oldest.IsZero()
	n.standing.Searched = w.searched(code, "")
	j.count(n.standing)
	if err := n.keepItems(k, j); err != nil {
		return nil, err
	}
	return []*kept{n}, nil
}
