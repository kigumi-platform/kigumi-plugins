package main

import (
	"cmp"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/core"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/findings"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/running"
)

// One entity with its problems, one problem with its entities, and the
// images that run.

// one reads the entity that the parameter names as the person asks for it,
// or writes why it can't. The kept one is nil when it isn't looked at.
func (s *server) one(w http.ResponseWriter, r *http.Request, param string) (*seen, *kept, bool) {
	identity := r.Header.Get(core.IdentityHeader)
	if identity == "" {
		writeError(w, http.StatusUnauthorized, "unauthorized", noIdentity)
		return nil, nil, false
	}
	ref := r.URL.Query().Get(param)
	if !entityRefRE.MatchString(ref) {
		writeError(w, http.StatusBadRequest, "bad_request", param+" is required: an entity's full ref, such as component:default/payments")
		return nil, nil, false
	}
	b, err := s.catalog.ReadAs(r.Context(), ref, identity)
	var e *entity
	if err == nil {
		e, err = readEntity(b)
	}
	if errors.Is(err, catalog.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "no entity "+ref)
		return nil, nil, false
	}
	if err != nil {
		s.unavailable(w, r, err, noCatalog)
		return nil, nil, false
	}
	have, err := s.snapshot(r.Context())
	if err != nil {
		s.unavailable(w, r, err, noResults)
		return nil, nil, false
	}
	p := &seen{records: have, today: dayOf(s.now()), inside: map[string][]*kept{}, within: *s.config().ScanWithin}
	ref = e.ref()
	for _, k := range have.entities {
		if k.parent == ref {
			p.inside[ref] = append(p.inside[ref], k)
		}
	}
	return p, have.entities[ref], true
}

// itemJSON is a problem of one entity.
type itemJSON struct {
	Key         string            `json:"key"`
	ID          string            `json:"id"`
	Aliases     []string          `json:"aliases"`
	Kind        findings.Kind     `json:"kind"`
	Severity    findings.Severity `json:"severity"`
	Title       string            `json:"title,omitempty"`
	Description string            `json:"description,omitempty"`
	URL         string            `json:"url,omitempty"`
	Scores      []findings.Score  `json:"scores"`
	Package     *packageJSON      `json:"package,omitempty"`
	Path        string            `json:"path,omitempty"`
	Line        int               `json:"line,omitempty"`
	Level       string            `json:"level"`
	Due         string            `json:"due,omitempty"`
	DaysLeft    *int              `json:"daysLeft,omitempty"`
	Known       string            `json:"knownSince"`
	Where       string            `json:"where"` // notDeployed, running or production
	Reasons     []string          `json:"reasons"`
	Exploited   *attacked         `json:"exploited,omitempty"`
	Likely      float32           `json:"likely,omitempty"`
	Tools       []toolJSON        `json:"tools"`
	Decided     *decidedJSON      `json:"decided,omitempty"`
}

type packageJSON struct {
	Name    string   `json:"name"`
	Version string   `json:"version,omitempty"`
	Purl    string   `json:"purl,omitempty"` // without its version
	System  bool     `json:"system"`         // of the image's operating system
	FixedIn []string `json:"fixedIn"`
	Fix     string   `json:"fix,omitempty"`
}

type toolJSON struct {
	Name     string            `json:"name"`
	Severity findings.Severity `json:"severity"`
}

// decidedJSON is who decided that it needs no fix.
type decidedJSON struct {
	Ref    string `json:"ref,omitempty"` // a RiskAcceptance
	State  string `json:"state,omitempty"`
	Reason string `json:"reason,omitempty"`
	By     string `json:"by,omitempty"`
}

var whereNames = [wheres]string{"notDeployed", "running", "production"}

var markNames = [marks]string{"exploited", "secret", "severe", "likely", "serious"}

// systemPackages are the types of packages an operating system has. Most
// often an update of the base image has the fix.
var systemPackages = []string{"deb", "rpm", "apk", "alpm", "wolfi"}

func (i *item) system() bool {
	if i.Package == nil {
		return false
	}
	t, _, _ := strings.Cut(strings.TrimPrefix(i.Package.Purl, "pkg:"), "/")
	return slices.Contains(systemPackages, t)
}

func webURL(s string) string {
	if u, err := url.Parse(s); err != nil || u.Scheme != "https" || u.Host == "" {
		return ""
	}
	return s
}

func (p *seen) item(i *item, l *lists, a about) itemJSON {
	ids := append([]string{i.ID}, i.Aliases...)
	out := itemJSON{Key: i.Key, ID: i.ID, Aliases: append([]string{}, i.Aliases...), Kind: i.Kind, Severity: i.Severity, Title: cmp.Or(i.Title, a.title), Description: a.description,
		URL: webURL(cmp.Or(i.URL, a.url)), Scores: append([]findings.Score{}, a.scores...), Level: i.Level.String(), Due: i.Due.String(), Known: i.First.String(), Where: whereNames[i.Where],
		Reasons: []string{}, Likely: max(0, l.likely(ids...)), Tools: []toolJSON{}}
	if i.Due != 0 {
		left := int(i.Due - p.today)
		out.DaysLeft = &left
	}
	for m := range marks {
		if i.Marks.is(m) {
			out.Reasons = append(out.Reasons, markNames[m])
		}
	}
	if x, ok := l.attack(ids...); ok {
		out.Exploited = &x
	}
	for _, t := range i.Tools {
		out.Tools = append(out.Tools, toolJSON{t.Tool, t.Severity})
	}
	if k := i.Package; k != nil {
		out.Package = &packageJSON{Name: k.Name, Version: k.Version, System: i.system(), FixedIn: append([]string{}, k.FixedIn...), Fix: k.Fix}
		if k.Purl != "" {
			out.Package.Purl = packageOf(k)
		}
	}
	if k := i.Location; k != nil {
		out.Path, out.Line = k.Path, k.Line
	}
	switch {
	case i.By == inTool && i.Decision != nil:
		out.Decided = &decidedJSON{State: string(i.Decision.State), Reason: i.Decision.Reason, By: i.Decision.By}
	case i.By != "":
		out.Decided = &decidedJSON{Ref: i.By}
	}
	return out
}

// stepJSON is one thing to do, which can fix many problems.
type stepJSON struct {
	Do      string    `json:"do"` // image, package, code, secret or nothing while there is no fix
	Package string    `json:"package,omitempty"`
	From    string    `json:"from,omitempty"`
	To      string    `json:"to,omitempty"`
	Path    string    `json:"path,omitempty"`
	First   *itemJSON `json:"first"` // the most urgent it fixes
	Fixes   int       `json:"fixes"`
}

// steps are what to do about open problems, the most urgent first. Packages
// of the operating system are one step: a newer base image.
func (p *seen) steps(items []*item, l *lists, abouts map[string]about) []stepJSON {
	out, at := []stepJSON{}, map[string]int{}
	for _, i := range items {
		if i.By != "" || i.Level == later {
			continue
		}
		n := stepJSON{Fixes: 1}
		key := ""
		switch {
		case i.Kind == findings.Secret:
			n.Do, n.Path, key = "secret", pathOf(i), "secret "+pathOf(i)
		case i.Package == nil:
			n.Do, n.Path, key = "code", pathOf(i), "code "+i.Key
		case !i.fixable():
			n.Do, n.Package, n.From, key = "none", i.Package.Name, i.Package.Version, "none "+packageOf(i.Package)
		case i.system():
			n.Do, key = "image", "image"
		default:
			n.Do, n.Package, n.From, n.To, key = "package", i.Package.Name, i.Package.Version, fixFor(i.Package), "package "+packageOf(i.Package)+"@"+i.Package.Version
		}
		if j, ok := at[key]; ok {
			out[j].Fixes++
			if n.To != "" && newer(n.To, out[j].To) {
				out[j].To = n.To
			}
			continue
		}
		first := p.item(i, l, abouts[i.ID])
		n.First = &first
		at[key] = len(out)
		out = append(out, n)
	}
	return out
}

func pathOf(i *item) string {
	if i.Location == nil {
		return ""
	}
	return i.Location.Path
}

// fixFor is the least of the versions with a fix that is newer than the one
// in use, or the first when none is.
func fixFor(k *findings.Package) string {
	best := ""
	for _, v := range k.FixedIn {
		if newer(v, k.Version) && (best == "" || newer(best, v)) {
			best = v
		}
	}
	if best == "" && len(k.FixedIn) > 0 {
		return k.FixedIn[0]
	}
	return best
}

// newer compares versions of any ecosystem well enough to choose one to
// show: number by number, and a release after what leads to it.
func newer(a, b string) bool {
	split := func(v string) []string {
		return strings.FieldsFunc(strings.TrimPrefix(v, "v"), func(r rune) bool { return strings.ContainsRune(".-+~:_", r) })
	}
	x, y := split(a), split(b)
	for i := range min(len(x), len(y)) {
		if x[i] == y[i] {
			continue
		}
		m, okX := digits(x[i])
		n, okY := digits(y[i])
		switch {
		case okX && okY && m != n:
			return m > n
		case okX != okY:
			return okX
		}
		return x[i] > y[i]
	}
	if len(x) == len(y) {
		return false
	}
	longer, isA := x, true
	if len(y) > len(x) {
		longer, isA = y, false
	}
	if _, ok := digits(longer[min(len(x), len(y))]); ok { // 1.2.1 is after 1.2, and 1.2-rc before it
		return isA
	}
	return !isA
}

func digits(s string) (n int, ok bool) {
	if s == "" || len(s) > 15 {
		return 0, false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0, false
		}
		n = n*10 + int(c-'0')
	}
	return n, true
}

type scanJSON struct {
	Tool     string          `json:"tool"`
	At       time.Time       `json:"at"`
	Kinds    []findings.Kind `json:"kinds"`
	Of       string          `json:"of"`
	URL      string          `json:"url,omitempty"`
	SentBy   string          `json:"sentBy,omitempty"`
	Counts   bool            `json:"counts"` // it is new enough
	Problems int             `json:"problems"`
	Cut      bool            `json:"truncated"`
}

// scans are the scans of what ref and its instances run, the newest first.
func (p *seen) scans(k *kept) []scanJSON {
	out, had := []scanJSON{}, map[string]bool{}
	oldest := time.Unix(int64(p.today)*86400, 0).AddDate(0, 0, -p.within)
	add := func(name, shown string) {
		sub := p.subjects[name]
		if sub == nil || had[name] {
			return
		}
		had[name] = true
		for _, a := range sub.answers {
			for _, sc := range a.Scans {
				x := scanJSON{Tool: sc.Tool, At: sc.ObservedAt, Kinds: sc.Kinds, Of: shown, URL: webURL(sc.URL), SentBy: sc.SentBy, Counts: !sc.ObservedAt.Before(oldest), Cut: a.Truncated}
				if len(a.Scans) == 1 {
					x.Problems = a.Count
				} else {
					x.Problems = -1 // told for all of the source's together
				}
				out = append(out, x)
			}
		}
	}
	for _, o := range append([]*kept{k}, p.inside[k.entity]...) {
		for _, u := range o.uses {
			add(u.Pinned(), u.Image)
		}
		add(o.entity, o.entity)
		for _, f := range o.folders {
			add(f.Repository, f.Repository)
		}
	}
	slices.SortFunc(out, func(a, b scanJSON) int {
		return cmp.Or(b.At.Compare(a.At), strings.Compare(a.Tool, b.Tool), strings.Compare(a.Of, b.Of))
	})
	return out[:min(len(out), 50)]
}

// itemsOf are the problems of one entity, with what is told of the first
// ones that are open.
func (s *server) itemsOf(r *http.Request, ref string) (out []*item, err error) {
	err = s.items(r.Context(), []string{ref}, func(_ string, items []*item) { out = items })
	return out, err
}

const cardSteps = 3

// handleEntity answers the card.
func (s *server) handleEntity(w http.ResponseWriter, r *http.Request) {
	p, k, ok := s.one(w, r, "ref")
	if !ok {
		return
	}
	if k == nil {
		k = &kept{entity: strings.ToLower(r.URL.Query().Get("ref")), message: "It hasn't been looked at yet."}
	}
	can, err := s.authz.Allowed(r.Context(), r.Header.Get(core.IdentityHeader), s.mayRead(k.entity))
	if err != nil {
		s.unavailable(w, r, err, noPermissions)
		return
	}
	st := (&unit{kept: k}).st()
	out := map[string]any{"entity": p.unit(&unit{OutlineItem: catalog.OutlineItem{Ref: k.entity}, kept: k, open: can}), "images": st.Images, "unscannedImages": st.Unscanned, "searchedForSecrets": st.Searched,
		"steps": []stepJSON{}, "moreSteps": 0, "scans": []scanJSON{}}
	if can {
		items, err := s.itemsOf(r, k.entity)
		if err != nil {
			s.unavailable(w, r, err, noResults)
			return
		}
		all := p.steps(items, s.lists.Load(), nil)
		first := all[:min(len(all), cardSteps)]
		ids := []string{}
		for _, x := range first {
			ids = append(ids, x.First.ID)
		}
		abouts, err := s.abouts(r.Context(), ids)
		if err != nil {
			s.unavailable(w, r, err, noResults)
			return
		}
		for i := range first {
			first[i].First.Title = cmp.Or(first[i].First.Title, abouts[first[i].First.ID].title)
		}
		out["steps"], out["moreSteps"], out["scans"] = first, len(all)-len(first), p.scans(k)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}

// handleEntityProblems answers all problems of one entity, page by page.
func (s *server) handleEntityProblems(w http.ResponseWriter, r *http.Request) {
	a, problem := readAsked(r.URL.Query())
	decided := r.URL.Query().Get("decided") == "true"
	if problem != "" {
		writeError(w, http.StatusBadRequest, "bad_request", problem)
		return
	}
	p, k, ok := s.one(w, r, "ref")
	if !ok {
		return
	}
	ref := strings.ToLower(r.URL.Query().Get("ref"))
	identity := r.Header.Get(core.IdentityHeader)
	if can, err := s.authz.Allowed(r.Context(), identity, s.mayRead(ref)); err != nil {
		s.unavailable(w, r, err, noPermissions)
		return
	} else if !can {
		writeError(w, http.StatusForbidden, "forbidden", "You don't have permission to see its security problems. Ask an administrator.")
		return
	}
	var items []*item
	where := map[string][]string{} // the environments a problem is in, by its key
	if k != nil {
		var err error
		if items, err = s.itemsOf(r, ref); err != nil {
			s.unavailable(w, r, err, noResults)
			return
		}
		inside, err := s.readableInside(r, ref, p.inside[ref])
		if err != nil {
			s.unavailable(w, r, err, noCatalog)
			return
		}
		err = s.items(r.Context(), sortedKeys(inside), func(at string, is []*item) {
			env := p.entities[at].environment
			if env == "" {
				return
			}
			_, name, _ := strings.Cut(env, "/")
			for _, i := range is {
				if !slices.Contains(where[i.Key], name) {
					where[i.Key] = append(where[i.Key], name)
				}
			}
		})
		if err != nil {
			s.unavailable(w, r, err, noResults)
			return
		}
	}
	items = slices.DeleteFunc(slices.Clone(items), func(i *item) bool {
		if (i.By != "") != decided {
			return true
		}
		n := *i
		n.By = ""
		if a.level == "" && n.Level == later { // here all are listed
			n.Level = plan
		}
		return !a.fitsItem(&n, p.today)
	})
	type row struct {
		itemJSON
		Environments []string `json:"environments"`
	}
	shown := cut(items, a.page, a.limit)
	ids := make([]string, len(shown))
	for i, x := range shown {
		ids[i] = x.ID
	}
	abouts, err := s.abouts(r.Context(), ids)
	if err != nil {
		s.unavailable(w, r, err, noResults)
		return
	}
	owner := ""
	if k != nil && len(k.owners) > 0 {
		owner = k.owners[0]
	}
	rows := []row{}
	for _, x := range shown {
		envs := append([]string{}, where[x.Key]...)
		slices.Sort(envs)
		rows = append(rows, row{p.item(x, s.lists.Load(), abouts[x.ID]), envs})
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"items": rows, "total": len(items), "owner": owner, "acceptance": s.config().rules()})
}

// rules are what the page needs to write a RiskAcceptance that counts.
func (c *config) rules() map[string]any {
	most := map[string]int{}
	for l, days := range c.acceptFor() {
		most[level(l).String()] = days
	}
	only := []string{}
	for _, l := range c.platformOnly() {
		only = append(only, l.String())
	}
	return map[string]any{"maxDays": most, "platformOnly": only, "globalNamespaces": append([]string{}, c.GlobalNamespaces...)}
}

// readableInside are the instances of ref the person can read.
func (s *server) readableInside(r *http.Request, ref string, inside []*kept) (map[string]bool, error) {
	out, cursor := map[string]bool{}, ""
	for len(inside) > 0 {
		page, err := s.catalog.QueryEntities(r.Context(), r.Header.Get(core.IdentityHeader), catalog.Select{Selector: entitymatch.Match{Kinds: []string{"instance"}, Within: []string{ref}}, Limit: 100, Cursor: cursor})
		if err != nil {
			return nil, err
		}
		for _, b := range page.Items {
			if e, err := readEntity(b); err == nil && slices.ContainsFunc(inside, func(k *kept) bool { return k.entity == e.ref() }) {
				out[e.ref()] = true
			}
		}
		if cursor = page.NextCursor; cursor == "" {
			break
		}
	}
	return out, nil
}

// What handleProblem lists.
const (
	amongAffected   = "affected"
	amongAccepted   = "accepted"
	amongFree       = "free"
	amongNotScanned = "notScanned"
)

// candidates are the entities that can have what is in the subjects: all
// that use one, and what those are instances of.
func (r *records) candidates(nums map[int64]bool) map[string]bool {
	names, out := map[string]bool{}, map[string]bool{}
	for name, k := range r.subjects {
		if nums[k.num] {
			names[name] = true
		}
	}
	for ref, k := range r.entities {
		if names[ref] || slices.ContainsFunc(k.folders, func(f running.Folder) bool { return names[f.Repository] }) || slices.ContainsFunc(k.uses, func(u running.Use) bool { return names[u.Pinned()] }) {
			out[ref] = true
			if k.parent != "" {
				out[k.parent] = true
			}
		}
	}
	return out
}

// handleProblem answers one problem: what it is, who has it, and also who
// was checked and is free of it, and who wasn't.
func (s *server) handleProblem(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	among := cmp.Or(r.URL.Query().Get("among"), amongAffected)
	if up := strings.ToUpper(id); strings.HasPrefix(up, "CVE-") {
		id = up
	}
	if id == "" || len(id) > 256 || !slices.Contains([]string{amongAffected, amongAccepted, amongFree, amongNotScanned}, among) {
		writeError(w, http.StatusBadRequest, "bad_request", "id is a CVE or the id of a tool's rule, and among one of affected, accepted, free, notScanned")
		return
	}
	p, ok := s.see(w, r)
	if !ok || !s.openUp(w, r, p.units) {
		return
	}
	done, err := s.heavy(r.Context())
	if err != nil {
		return
	}
	defer done()
	nums := map[int64]bool{}
	err = s.db.Each(r.Context(), `SELECT DISTINCT num FROM found WHERE id = ?`, []any{id}, func(scan func(...any) error) error {
		var n int64
		err := scan(&n)
		nums[n] = true
		return err
	})
	if err != nil {
		s.unavailable(w, r, err, noResults)
		return
	}
	type affected struct {
		*unit
		items []*item
	}
	refs, by := p.opened()
	maybe := p.candidates(nums)
	lists := map[string][]affected{}
	has := map[string]bool{}
	var worst *item
	err = s.items(r.Context(), slices.DeleteFunc(slices.Clone(refs), func(ref string) bool { return !maybe[ref] }), func(ref string, items []*item) {
		a := affected{unit: by[ref]}
		for _, i := range items {
			if i.ID == id || slices.Contains(i.Aliases, id) {
				a.items = append(a.items, i) // open ones first
				if worst == nil || urgency(i, worst) < 0 {
					worst = i
				}
			}
		}
		if len(a.items) == 0 {
			return
		}
		has[ref] = true
		to := amongAffected
		if a.items[0].By != "" {
			to = amongAccepted
		}
		lists[to] = append(lists[to], a)
	})
	if err != nil {
		s.unavailable(w, r, err, noResults)
		return
	}
	for _, ref := range refs {
		if u := by[ref]; !has[ref] {
			to := amongNotScanned
			if u.st().Scanned {
				to = amongFree
			}
			lists[to] = append(lists[to], affected{unit: u})
		}
	}
	for _, l := range lists {
		slices.SortFunc(l, func(a, b affected) int {
			if len(a.items) > 0 && len(b.items) > 0 {
				if d := cmp.Or(cmp.Compare(b.items[0].Level, a.items[0].Level), cmp.Compare(cmp.Or(a.items[0].Due, 1<<30), cmp.Or(b.items[0].Due, 1<<30))); d != 0 {
					return d
				}
			}
			return strings.Compare(a.Ref, b.Ref)
		})
	}
	ids := []string{id}
	if worst != nil {
		ids = append([]string{worst.ID}, worst.Aliases...)
	}
	abouts, err := s.abouts(r.Context(), ids)
	if err != nil {
		s.unavailable(w, r, err, noResults)
		return
	}
	known := about{id: id}
	for _, i := range ids {
		if a, ok := abouts[i]; ok {
			known = a
			break
		}
	}
	l := s.lists.Load()
	out := map[string]any{"id": id, "known": worst != nil}
	if worst != nil {
		i := p.item(worst, l, known)
		out["id"], out["problem"] = i.ID, i
	} else if a, ok := l.attack(id); ok {
		out["exploited"] = a
	}
	type row struct {
		unitJSON
		Items []itemJSON `json:"items"`
	}
	rows := []row{}
	for _, a := range cut(lists[among], p.page, p.limit) {
		x := row{p.unit(a.unit), []itemJSON{}}
		for _, i := range a.items[:min(len(a.items), maxNamed)] {
			n := p.item(i, l, about{})
			x.Items = append(x.Items, n)
		}
		rows = append(rows, x)
	}
	counts := map[string]int{}
	for _, k := range []string{amongAffected, amongAccepted, amongFree, amongNotScanned} {
		counts[k] = len(lists[k])
	}
	out["counts"], out["list"], out["complete"] = counts, map[string]any{"among": among, "items": rows, "total": len(lists[among])}, p.complete
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}

// handleImages lists the images that run, for a job that scans them.
func (s *server) handleImages(w http.ResponseWriter, r *http.Request) {
	identity := r.Header.Get(core.IdentityHeader)
	if identity == "" {
		writeError(w, http.StatusUnauthorized, "unauthorized", "sign in to list images")
		return
	}
	format := r.URL.Query().Get("format")
	if format != "" && format != "text" && format != "json" {
		writeError(w, http.StatusBadRequest, "bad_request", "format is json or text")
		return
	}
	can, err := s.authz.Allowed(r.Context(), identity, authz.Check{Permission: s.permImages()})
	if err != nil {
		s.unavailable(w, r, err, noPermissions)
		return
	}
	if !can {
		writeError(w, http.StatusForbidden, "forbidden", "you need "+s.permImages())
		return
	}
	have, err := s.snapshot(r.Context())
	if err != nil {
		s.unavailable(w, r, err, noResults)
		return
	}
	type image struct {
		Image   string     `json:"image"` // by its digest
		Running bool       `json:"running"`
		Scanned *time.Time `json:"scannedAt,omitempty"`
	}
	all, looked := map[string]*image{}, true
	for _, k := range have.entities {
		looked = looked && !k.looked.IsZero()
		for _, u := range k.uses {
			pin := u.Pinned()
			if pin == "" {
				continue
			}
			i := all[pin]
			if i == nil {
				i = &image{Image: pin}
				all[pin] = i
				if sub := have.subjects[pin]; sub != nil {
					for _, a := range sub.answers {
						for _, sc := range a.Scans {
							if slices.Contains(sc.Kinds, findings.Vulnerability) && (i.Scanned == nil || sc.ObservedAt.After(*i.Scanned)) {
								at := sc.ObservedAt
								i.Scanned = &at
							}
						}
					}
				}
			}
			i.Running = i.Running || k.how == running.Deployed
		}
	}
	items := make([]*image, 0, len(all))
	for _, i := range all {
		items = append(items, i)
	}
	slices.SortFunc(items, func(a, b *image) int { return strings.Compare(a.Image, b.Image) })
	w.Header().Set("Cache-Control", "no-store")
	if format == "text" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		for _, i := range items {
			w.Write([]byte(i.Image + "\n"))
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"complete": looked, "items": items})
}
