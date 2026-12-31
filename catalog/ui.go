package main

import (
	"bytes"
	"cmp"
	"embed"
	"encoding/json"
	"html/template"
	"io/fs"
	"iter"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/pager"
	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed web
var webFS embed.FS

// webAssets are the files under web/, served at /assets/ (public, see the
// manifest): the page's extensions.js and ext/ modules, and the sandbox/
// document extensions run in.
var webAssets = func() map[string][]byte {
	m := map[string][]byte{}
	err := fs.WalkDir(webFS, "web", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := webFS.ReadFile(p)
		m["/assets"+strings.TrimPrefix(p, "web")] = b
		return err
	})
	if err != nil {
		panic(err)
	}
	return m
}()

// pageCSP lets pages run scripts from the site only: no inline scripts or
// event handlers, so markup an extension renders from entity data cannot run
// code. shell.js adds inline speculation rules.
const pageCSP = "default-src 'self'; script-src 'self' 'inline-speculation-rules'; style-src 'self' 'unsafe-inline'; " +
	"img-src 'self' data:; font-src 'self' data:; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"

// frameCSP is pageCSP for the sandboxed document entity extensions run in
// (web/sandbox/sandbox.html), which only the site's own pages may frame.
const frameCSP = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; " +
	"img-src 'self' data:; font-src 'self' data:; object-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'self'"

const fallbackPrefix = "/catalog"

// pages are parsed once; each is the layout plus one page template.
var pages = func() map[string]*template.Template {
	m := map[string]*template.Template{}
	for _, name := range []string{"list", "entity", "source", "relations", "dependencies", "instances", "extension", "problems", "limited", "notfound", "forbidden", "unavailable", "loading"} {
		files := []string{"templates/layout.html", "templates/" + name + ".html"}
		if name == "entity" || name == "relations" || name == "dependencies" || name == "instances" || name == "extension" {
			files = append(files, "templates/entityhead.html")
		}
		m[name] = template.Must(template.ParseFS(templateFS, files...))
	}
	return m
}()

type relView struct {
	Type, Target, Href string
}

// starView is the star toggle of an entity's page: whether the user starred
// it, and the API path that stars and unstars it.
type starView struct {
	Starred bool
	API     string
}

// personView is a row of a group's Subgroups or Members card or a user's
// Groups or Owned card. Name is the target's ref when the catalog does not have it, and
// Href is then empty. Kind, Owner and OwnerHref are the Owned card's; Ref
// is the target's full ref, for its preview, on the Metadata card's.
type personView struct {
	Name, Href, Type, Email, Description, Ref string
	Kind, Owner, OwnerHref                    string
	// Picture is the inline image to show, else Initial on a background of
	// Hue. Group shapes it as a group's.
	Picture template.URL
	Initial string
	Hue     int
	Group   bool
}

// view is the data for every page.
type view struct {
	Prefix string
	// Picker is the catalog's entity picker, <plugin>/entity, which an
	// entity ref's preview card (<kigumi-entity-ref>) asks.
	Picker   string
	Problems problemRows
	// Columns are the entity list's optional ones.
	Columns listColumns
	// NProbs is how many problems the user may see, on the list.
	NProbs int
	// EntityProblems are the problems of the entity of the page.
	EntityProblems problemRows
	// EntityStatus is what plugins report about the entity; nil for none.
	EntityStatus *statusView
	// Complete is false while the catalog has not read every source, so
	// an entity may be missing that is not.
	Complete bool

	Q         string
	Filters   []filterSelect // the entity list's sidebar
	Active    []param        // the list filters set
	Carry     []param        // what links and forms carry to keep the list's filters (see carriedFilters)
	ClearHref string         // the list without filters, keeping the search
	Entities  []*Entity
	Pager     pager.Pager
	Entity    *Entity
	SpecYAML  string
	// SpecFills mark the fields of the Spec card defaults filled in.
	SpecFills []*fillMark
	Relations []relView
	// Subgroups and Members are a group's, for its cards; Groups and Owned a
	// user's.
	Subgroups, Members, Groups, Owned []personView
	// Origin is who made the entity with which workflow, from its
	// kigumi/created-by and kigumi/created-with annotations; Type is the row's
	// label.
	Origin []personView

	// Format is "yaml" or "json" and Source the entity in it, on the source
	// page; Filled is how many fields defaults providers filled in, which
	// it leaves out.
	Format, Source string
	Filled         int

	// Tab is the ref of the entity tab shown ("catalog/relations", an
	// extension's "<plugin>/<id>"), or "" for Overview.
	Tab string
	// Tabs are the entity tabs after Overview and Cards the Overview cards,
	// as the entity's layout arranges them (see pagelayout.go); Ext is the
	// extension tab the page shows.
	Tabs, Cards []item
	Menu        []*extension // what extensions add to the entity's menu
	// Layout is the entity's page layout, Tone its tone rule (the zero one
	// when none applies).
	Layout pageLayout
	Tone   toneRule
	// HeadBadges are the badge.v1 badges beside its kind, plugin/id.
	HeadBadges []string
	Ext        *extension
	Graph      *graphView
	styles     *kindStyles // how kinds are drawn
	Depth      int
	// Deps are the sections of the dependencies or contains tab, DepsName
	// that tab's name and DepsNone what it says with no sections.
	Deps               []depSection
	DepsName, DepsNone string

	// Star is the entity page's star toggle, for a user who may star; nil
	// otherwise. starred is the entity list's: the user's stars they may
	// read, by ref, for its Starred filter.
	Star *starView
	// Mine is whether the entity is the signed-in person's own User: its
	// page links their Settings.
	Mine    bool
	starred map[string]bool

	reads *readSet
	x     *index // set with reads, for names of what it lets the user read
	// Owner is the owner of an entity the user may only find, on its page.
	Owner *relView
	// Repo is a Repository's card and UsedBy its Used by card; Repos the
	// Repositories card of an entity that names repositories.
	Repo          *repoView
	UsedBy, Repos []repoRow
}

var prefixRE = regexp.MustCompile(`^(/[A-Za-z0-9._~-]+)+$`)

// mountPrefix reads X-Forwarded-Prefix. Only plain absolute paths are accepted
// (never "//host" or a scheme), so links built from it cannot leave the site.
func mountPrefix(r *http.Request) string {
	p := strings.TrimRight(r.Header.Get("X-Forwarded-Prefix"), "/")
	if prefixRE.MatchString(p) {
		return p
	}
	return fallbackPrefix
}

func (s *server) serveUI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	x := s.index()
	if x == nil {
		http.Error(w, "catalog is not configured yet", http.StatusServiceUnavailable)
		return
	}
	prefix := mountPrefix(r)
	identity := r.Header.Get("X-Kigumi-Identity") // UI requests always come through core with a user
	v := &view{Prefix: prefix, Picker: s.name + "/" + entityPicker, Complete: x.complete, styles: s.styles.Load()}

	rest, ok := strings.CutPrefix(r.URL.Path, prefix)
	if ok && rest == "" {
		http.Redirect(w, r, prefix+"/", http.StatusFound)
		return
	}
	if !ok || !strings.HasPrefix(rest, "/") {
		render(w, http.StatusNotFound, "notfound", v)
		return
	}
	switch segs := strings.Split(strings.Trim(rest, "/"), "/"); {
	case rest == "/":
		s.listPage(w, r, x, v, identity)
	// Before entity pages, which /assets/ext/<file> would look like.
	case webAssets[rest] != nil:
		h := w.Header()
		switch path.Ext(rest) {
		case ".html":
			h.Set("Content-Type", "text/html; charset=utf-8")
			h.Set("Content-Security-Policy", frameCSP)
		case ".svg":
			h.Set("Content-Type", "image/svg+xml")
		default:
			h.Set("Content-Type", "text/javascript; charset=utf-8")
		}
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cache-Control", "no-cache")
		w.Write(webAssets[rest])
	case rest == "/problems":
		ps, rs, err := s.visibleProblems(r.Context(), identity, x)
		if err != nil {
			render(w, http.StatusServiceUnavailable, "unavailable", v)
			return
		}
		v.Problems = rowsOf(v.Prefix, x, rs, ps)
		render(w, http.StatusOK, "problems", v)
	case len(segs) == 3:
		// A user's Owned card reads what their groups own, a relation further.
		hops := 0
		if strings.EqualFold(segs[0], "user") {
			hops = 1
		}
		e := s.uiEntity(w, r, x, v, identity, segs, hops, true)
		if e == nil {
			return
		}
		spec, err := yaml.Marshal(e.Spec)
		if err != nil {
			spec = []byte(err.Error())
		}
		v.SpecYAML = string(spec)
		for _, f := range e.Defaults {
			if f.Path[0] == "spec" {
				v.SpecFills = append(v.SpecFills, v.fillMark(f))
			}
		}
		s.addItems(r, v, identity)
		for _, rel := range e.Relations {
			rv := relView{Type: rel.Type, Target: rel.TargetRef}
			if t := x.get(rel.TargetRef); t != nil {
				rv.Href = entityHref(prefix, t)
			}
			v.Relations = append(v.Relations, rv)
		}
		v.Subgroups, v.Members = groupRows(x, prefix, e, "parentOf"), groupRows(x, prefix, e, "hasMember")
		switch {
		case e.is("User"):
			v.Groups, v.Owned = groupRows(x, prefix, e, "memberOf"), ownedRows(x, v.reads, prefix, e)
		case e.is("ServiceAccount"):
			v.Groups = groupRows(x, prefix, e, "memberOf")
		}
		v.Origin = originRows(x, v.reads, prefix, e)
		if e.is("Repository") {
			v.Repo, v.UsedBy = repoViewOf(x, v.reads, prefix, e), usedByRows(x, v.reads, prefix, e)
		}
		v.Repos = repositoryRows(x, v.reads, prefix, e)
		render(w, http.StatusOK, "entity", v)
	case len(segs) == 4 && segs[3] == "source":
		s.sourcePage(w, r, x, v, identity, segs[:3])
	case len(segs) == 4 && segs[3] == "relations":
		s.relationsPage(w, r, x, v, identity, segs[:3])
	case len(segs) == 4 && segs[3] == "dependencies":
		s.dependenciesPage(w, r, x, v, identity, segs[:3])
	case len(segs) == 4 && segs[3] == "contains":
		s.containsPage(w, r, x, v, identity, segs[:3])
	case len(segs) == 4 && segs[3] == "instances":
		s.instancesPage(w, r, x, v, identity, segs[:3])
	case len(segs) == 6 && segs[3] == "-":
		s.extensionPage(w, r, x, v, identity, segs)
	default:
		render(w, http.StatusNotFound, "notfound", v)
	}
}

// groupRows are the targets of e's relations of type relation, which e
// (redacted) holds only when the user may read them.
func groupRows(x *index, prefix string, e *Entity, relation string) []personView {
	var rows []personView
	for _, rel := range e.Relations {
		if rel.Type != relation {
			continue
		}
		row := personView{Name: rel.TargetRef}
		if t := x.get(rel.TargetRef); t != nil {
			row = personView{Name: displayName(t), Href: entityHref(prefix, t), Type: specString(t, "type"),
				Email: profileEmail(t), Description: t.Metadata.Description, Picture: profilePicture(t), Group: t.is("Group")}
			row.Initial, row.Hue = initial(row.Name), nameHue(row.Name)
		}
		rows = append(rows, row)
	}
	return rows
}

// Workflows that create entities may say who started them, and which
// Workflow it was, in these annotations (workflow-dagu hands both to a run
// that declares KIGUMI_STARTED_BY and KIGUMI_WORKFLOW). They are what the
// file says, for people to read, not a record anyone vouches for.
const (
	createdByAnnotation   = "kigumi/created-by"
	createdWithAnnotation = "kigumi/created-with"
)

var origins = []struct{ key, kind, label string }{
	{createdByAnnotation, "user", "Created by"},
	{createdWithAnnotation, "workflow", "Created with"},
}

// originRefs are the full refs e's origin annotations name, those that
// parse; readable asks about them with the entity's relations.
func originRefs(e *Entity) []string {
	var refs []string
	for _, o := range origins {
		if full, err := parseRef(e.Metadata.Annotations[o.key], o.kind); err == nil {
			refs = append(refs, full)
		}
	}
	return refs
}

// originRows are the Metadata card's Created by and Created with rows: a
// link to the user and the Workflow when the reader may see them, else the
// ref as written.
func originRows(x *index, rs *readSet, prefix string, e *Entity) []personView {
	var rows []personView
	for _, o := range origins {
		ref := strings.TrimSpace(e.Metadata.Annotations[o.key])
		if ref == "" {
			continue
		}
		row := personView{Name: ref, Type: o.label}
		if full, err := parseRef(ref, o.kind); err == nil {
			if t := x.get(full); t != nil && rs.can(t) {
				row.Name, row.Href, row.Ref = displayName(t), entityHref(prefix, t), t.Ref()
			}
		}
		rows = append(rows, row)
	}
	return rows
}

// ownedRows is what user e (redacted) owns, directly or through a group it is
// a member of, that the user reading the page may see: by kind, then name.
func ownedRows(x *index, rs *readSet, prefix string, e *Entity) []personView {
	var rows []personView
	seen := map[string]bool{}
	add := func(owner *Entity) {
		for _, rel := range owner.Relations {
			t := x.get(rel.TargetRef)
			if rel.Type != "ownerOf" || t == nil || seen[t.Ref()] || !rs.can(t) {
				continue
			}
			seen[t.Ref()] = true
			rows = append(rows, personView{Name: displayName(t), Href: entityHref(prefix, t), Kind: t.Kind, Type: specString(t, "type"),
				Description: t.Metadata.Description, Owner: displayName(owner), OwnerHref: entityHref(prefix, owner)})
		}
	}
	add(e)
	for _, rel := range e.Relations {
		if g := x.get(rel.TargetRef); rel.Type == "memberOf" && g != nil {
			add(g)
		}
	}
	slices.SortFunc(rows, func(a, b personView) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)))
	})
	return rows
}

// Face is the avatar in the header of a user's or group's page, else nil; for
// templates.
func (v *view) Face() *personView {
	e := v.Entity
	if !e.is("User") && !e.is("Group") {
		return nil
	}
	name := displayName(e)
	return &personView{Picture: profilePicture(e), Initial: initial(name), Hue: nameHue(name), Group: e.is("Group")}
}

// fillMark is how the entity page marks a field an entity-defaults
// provider filled in: who and, linked when the user may read it, the rule.
type fillMark struct {
	Fill
	RuleHref string
}

// Field is the field under spec, dotted, as the Spec card lists it.
func (m *fillMark) Field() string { return strings.Join(m.Path[1:], ".") }

// FillMark answers the mark of the entity's field at path, nil when its
// file sets it; for templates.
func (v *view) FillMark(path ...string) *fillMark {
	for _, f := range v.Entity.Defaults {
		if slices.Equal(f.Path, path) {
			return v.fillMark(f)
		}
	}
	return nil
}

func (v *view) fillMark(f Fill) *fillMark {
	m := &fillMark{Fill: f}
	if t := v.x.get(f.Rule); t != nil && v.reads.can(t) {
		m.RuleHref = entityHref(v.Prefix, t)
	}
	return m
}

// Described reports whether any of rows has a description, so a table has no
// empty Description column; for templates.
func (v *view) Described(rows []personView) bool {
	return slices.ContainsFunc(rows, func(r personView) bool { return r.Description != "" })
}

// uiEntity looks up the entity named by kind, namespace and name in segs,
// redacted for the user. When there is none to show it renders the error page
// and returns nil; an entity the user may not read looks missing. Readability
// is asked in one batch for the entity, the entities up to hops relations
// away and their relation targets; v.reads keeps the answer. With findable,
// an entity the user may only find renders the limited page instead.
func (s *server) uiEntity(w http.ResponseWriter, r *http.Request, x *index, v *view, identity string, segs []string, hops int, findable bool) *Entity {
	ref := x.refOf(segs[0], segs[1], segs[2])
	e := x.get(ref)
	var asked []*Entity
	var probs []Problem
	probe := ref
	if e != nil {
		for _, p := range s.problems(x) {
			if p.Entity == ref {
				probs = append(probs, p)
			}
		}
		// The rules its problems name are asked too, to link the readable.
		asked, probe = problemEntities(x, probs, neighbourhood(x, e, hops, maxAsked)), ""
	}
	rs, err := s.readable(r.Context(), identity, x, asked, probe, permProblemsRead)
	if err != nil {
		render(w, http.StatusServiceUnavailable, "unavailable", v)
		return nil
	}
	v.reads, v.x = rs, x
	if e != nil && !rs.can(e) && findable {
		if err := s.discover(r.Context(), identity, rs, []*Entity{e}); err != nil {
			render(w, http.StatusServiceUnavailable, "unavailable", v)
			return nil
		}
		if rs.limited(e) {
			v.Entity, v.reads, v.x = stub(e), rs, x
			for _, rel := range v.Entity.Relations {
				v.Owner = &relView{Type: rel.Type, Target: rel.TargetRef}
				if t := x.get(rel.TargetRef); t != nil && rs.can(t) {
					v.Owner.Href = entityHref(v.Prefix, t)
				}
			}
			render(w, http.StatusOK, "limited", v)
			return nil
		}
	}
	if e != nil && !rs.can(e) {
		e = nil // same page as a missing entity
	}
	switch {
	case e == nil && !x.complete:
		w.Header().Set("Retry-After", retryAfterIncomplete)
		render(w, http.StatusServiceUnavailable, "loading", v)
		return nil
	case e == nil:
		render(w, http.StatusNotFound, "notfound", v)
		return nil
	}
	v.Entity = rs.redact(x, e)
	v.EntityProblems = rowsOf(v.Prefix, x, rs, probs)
	v.EntityStatus = s.statusOf(r.Context(), x, e)
	user, _ := s.starrer(r.Context(), identity)
	if user != "" && s.stars != nil {
		if refs, ok := s.stars.shown(r.Context(), user); ok {
			v.Star = &starView{slices.Contains(refs, e.key()),
				"/api" + v.Prefix + "/stars/" + e.KindRef() + "/" + e.Metadata.Namespace + "/" + e.Metadata.Name}
		}
	}
	v.Mine = user != "" && strings.EqualFold(user, e.Ref())
	return v.Entity
}

// sourcePage shows the entity as the API returns it, in YAML (the default) or
// JSON with ?format=json. With ?raw=1 it sends the bare document instead.
func (s *server) sourcePage(w http.ResponseWriter, r *http.Request, x *index, v *view, identity string, segs []string) {
	q := r.URL.Query()
	format := q.Get("format")
	if format == "" {
		format = "yaml"
	}
	if format != "yaml" && format != "json" {
		render(w, http.StatusNotFound, "notfound", v)
		return
	}
	e := s.uiEntity(w, r, x, v, identity, segs, 0, false)
	if e == nil {
		return
	}
	// As its source has it: what defaults providers filled in is not in
	// the file, and the entity's page marks it.
	v.Filled = len(e.Defaults)
	e = e.asAuthored()
	var (
		body []byte
		err  error
		ct   = "application/yaml; charset=utf-8"
	)
	if format == "json" {
		body, err = json.MarshalIndent(e, "", "  ")
		body = append(body, '\n')
		ct = "application/json"
	} else {
		var buf bytes.Buffer
		enc := yaml.NewEncoder(&buf)
		enc.SetIndent(2)
		if err = enc.Encode(e); err == nil {
			err = enc.Close()
		}
		body = buf.Bytes()
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "render source", "ref", e.Ref(), "err", err)
		http.Error(w, "render error", http.StatusInternalServerError)
		return
	}
	if q.Get("raw") == "1" {
		h := w.Header()
		h.Set("Content-Type", ct)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Content-Disposition", `inline; filename="`+e.Metadata.Name+"."+format+`"`)
		w.Write(body)
		return
	}
	v.Format, v.Source = format, string(body)
	render(w, http.StatusOK, "source", v)
}

// maxAsked bounds the entities one page asks about.
const maxAsked = 500

// relationsPage draws the entity and its neighbours as a graph, one relation
// deep or with ?depth=2 two, without the kinds listed in ?hide.
func (s *server) relationsPage(w http.ResponseWriter, r *http.Request, x *index, v *view, identity string, segs []string) {
	depth := 1
	switch r.URL.Query().Get("depth") {
	case "", "1":
	case "2":
		depth = 2
	default:
		render(w, http.StatusNotFound, "notfound", v)
		return
	}
	// Readability of everything within depth hops: the neighbourhood one hop
	// short of it plus its relation targets.
	e := s.uiEntity(w, r, x, v, identity, segs, depth-1, false)
	if e == nil {
		return
	}
	v.Tab, v.Depth = "catalog/relations", depth
	if !s.addItems(r, v, identity) {
		render(w, http.StatusNotFound, "notfound", v)
		return
	}
	var hide []string
	if h := r.URL.Query().Get("hide"); h != "" {
		for _, k := range strings.Split(h, ",") {
			hide = append(hide, x.filterKind(k))
		}
	}
	v.Graph = buildGraph(x, v.reads, x.get(e.Ref()), depth, v.Prefix, hide)
	for _, n := range v.Graph.Nodes {
		n.Icon = v.KindIcon(n.KindRef)
	}
	render(w, http.StatusOK, "relations", v)
}

// depGroups are the sections of the dependencies tab, by relation type.
var depGroups = []struct{ typ, title string }{
	{"dependsOn", "Depends on"},
	{"dependencyOf", "Depended on by"},
	{"providesApi", "Provides APIs"},
	{"consumesApi", "Consumes APIs"},
	{"apiProvidedBy", "Provided by"},
	{"apiConsumedBy", "Consumed by"},
}

// containsGroups are the sections of the contains tab, by the kind of part,
// in order: parts of the page's own kind, its subdomains, subsystems or
// subcomponents, come before the rest.
var containsGroups = []struct{ kind, title string }{
	{"Domain", "Domains"},
	{"System", "Systems"},
	{"Component", "Components"},
	{"API", "APIs"},
	{"Resource", "Resources"},
}

type depRow struct {
	Ref    string
	Entity *Entity // nil when the target is not in the catalog
}

type depSection struct {
	Title string
	Rows  []depRow
}

// dependenciesPage lists what the entity depends on, what depends on it and
// the APIs between them.
func (s *server) dependenciesPage(w http.ResponseWriter, r *http.Request, x *index, v *view, identity string, segs []string) {
	e := s.uiEntity(w, r, x, v, identity, segs, 0, false)
	if e == nil {
		return
	}
	v.Tab, v.DepsName, v.DepsNone = "catalog/dependencies", "dependencies", "No dependencies."
	if !s.addItems(r, v, identity) {
		render(w, http.StatusNotFound, "notfound", v)
		return
	}
	for _, g := range depGroups {
		sec := depSection{Title: g.title}
		for _, rel := range e.Relations { // redacted: unreadable targets are gone
			if rel.Type == g.typ {
				sec.Rows = append(sec.Rows, depRow{rel.TargetRef, x.get(rel.TargetRef)})
			}
		}
		if len(sec.Rows) > 0 {
			v.Deps = append(v.Deps, sec)
		}
	}
	render(w, http.StatusOK, "dependencies", v)
}

// hasParts is whether e, as the user sees it, has parts.
func hasParts(e *Entity) bool {
	return slices.ContainsFunc(e.Relations, func(r Relation) bool { return r.Type == "hasPart" })
}

// containsPage lists the parts of a domain, system or component.
func (s *server) containsPage(w http.ResponseWriter, r *http.Request, x *index, v *view, identity string, segs []string) {
	e := s.uiEntity(w, r, x, v, identity, segs, 0, false)
	if e == nil {
		return
	}
	v.Tab, v.DepsName, v.DepsNone = "catalog/contains", "contains", "Contains nothing."
	if !s.addItems(r, v, identity) {
		render(w, http.StatusNotFound, "notfound", v)
		return
	}
	for _, g := range containsGroups {
		sec := depSection{Title: g.title}
		if e.is(g.kind) {
			sec.Title = "Sub" + strings.ToLower(g.title)
		}
		for _, rel := range e.Relations { // redacted: unreadable targets are gone
			if t := x.get(rel.TargetRef); rel.Type == "hasPart" && t != nil && t.is(g.kind) {
				sec.Rows = append(sec.Rows, depRow{rel.TargetRef, t})
			}
		}
		if len(sec.Rows) > 0 {
			v.Deps = append(v.Deps, sec)
		}
	}
	render(w, http.StatusOK, "dependencies", v)
}

func hasInstances(e *Entity) bool {
	return slices.ContainsFunc(e.Relations, func(r Relation) bool { return r.Type == "hasInstance" })
}

// instancesPage lists the instances of a component or resource, by the tier
// of their environment, production first; those in an environment with no
// tier last.
func (s *server) instancesPage(w http.ResponseWriter, r *http.Request, x *index, v *view, identity string, segs []string) {
	e := s.uiEntity(w, r, x, v, identity, segs, 0, false)
	if e == nil {
		return
	}
	v.Tab, v.DepsName, v.DepsNone = "catalog/instances", "instances", "No instances."
	if !s.addItems(r, v, identity) {
		render(w, http.StatusNotFound, "notfound", v)
		return
	}
	for _, tier := range append(slices.Clone(catalogspec.Tiers), "") {
		sec := depSection{Title: "No tier"}
		if tier != "" {
			sec.Title = strings.ToUpper(tier[:1]) + tier[1:]
		}
		for _, rel := range e.Relations { // redacted: unreadable instances are gone
			if t := x.get(rel.TargetRef); rel.Type == "hasInstance" && t != nil && t.tier == tier {
				sec.Rows = append(sec.Rows, depRow{rel.TargetRef, t})
			}
		}
		if len(sec.Rows) > 0 {
			v.Deps = append(v.Deps, sec)
		}
	}
	render(w, http.StatusOK, "instances", v)
}

func entityHref(prefix string, e *Entity) string {
	return prefix + "/" + e.KindRef() + "/" + e.Metadata.Namespace + "/" + e.Metadata.Name
}

func (s *server) listPage(w http.ResponseWriter, r *http.Request, x *index, v *view, identity string) {
	var defaults map[string]string
	if p := s.listDefaults.Load(); p != nil {
		defaults = *p
	}
	f, defaulted := listFilter(r.URL.Query(), defaults)
	v.Q = r.URL.Query().Get("q")
	rs, err := s.readable(r.Context(), identity, x, x.entities, "", permProblemsRead)
	if err != nil {
		render(w, http.StatusServiceUnavailable, "unavailable", v)
		return
	}
	v.NProbs = len(problemsFor(s.problems(x), x, rs))
	// What the user may only find shows too, as stubs: asked about at once.
	var hidden []int32
	if rs.enforced {
		for i := range int32(len(x.entities)) {
			if !rs.canAt(i) {
				hidden = append(hidden, i)
			}
		}
	}
	if err := s.discoverAt(r.Context(), identity, rs, hidden, nil, nil); err != nil {
		render(w, http.StatusServiceUnavailable, "unavailable", v)
		return
	}
	if user, _ := s.starrer(r.Context(), identity); user != "" {
		v.starred = map[string]bool{}
		refs, _ := s.stars.shown(r.Context(), user)
		for _, ref := range refs {
			if e := x.get(ref); e != nil && rs.can(e) {
				v.starred[ref] = true
			}
		}
	}
	v.Filters = listFilters(x, rs, v.starred, f, defaulted)
	v.Active = activeFilters(f)
	v.Carry = carriedFilters(f, defaults)
	// The rows a page holds, when chosen, stay as the filters change or
	// are cleared.
	var rowsChosen []param
	if _, size := pager.Parse(r.URL.Query(), pageSize); size != pageSize {
		rowsChosen = []param{{Name: pager.SizeParam, Value: strconv.Itoa(size)}}
		v.Carry = append(v.Carry, rowsChosen...)
	}
	// Clear filters shows All, so the defaults are cleared too.
	clear := url.Values{}
	for _, p := range append(carriedFilters(nil, defaults), rowsChosen...) {
		clear.Set(p.Name, p.Value)
	}
	if v.Q != "" {
		clear.Set("q", v.Q)
	}
	v.ClearHref = v.Prefix + "/"
	if len(clear) > 0 {
		v.ClearHref += "?" + clear.Encode()
	}
	var matches []int32
	qf, ok := queryFilter(f, v.Q)
	// An owner the user may not read matches nothing, as if it did not exist.
	if t := x.get(qf.Owner); t != nil && !rs.can(t) {
		ok = false
	}
	if ok {
		matches = listMatches(x, rs, f, qf)
	}
	if f["starred"] != "" {
		matches = slices.DeleteFunc(matches, func(i int32) bool { return !v.starred[x.entities[i].key()] })
	}
	v.reads, v.x = rs, x
	v.setListColumns(matches, f["namespace"])
	v.paginate(matches, r.URL.Query())
	render(w, http.StatusOK, "list", v)
}

// listMatches is what the list shows for qf: the entities the user may read
// that match it and those they may only find, which are shown as stubs. Entities are found
// only by what finding shows (findable, foundBy), so a filter on anything
// else, or a search matching only what is hidden, never finds one. rs knows
// what the user may find. It answers their places in x.
func listMatches(x *index, rs *readSet, f map[string]string, qf Filter) []int32 {
	matches := []int32{}
	if !rs.enforced || !findable(maps.Keys(f)) {
		for _, i := range x.queryAt(qf) {
			if rs.canAt(i) {
				matches = append(matches, i)
			}
		}
		return matches
	}
	wide := qf
	wide.Q = ""
	for _, i := range x.queryAt(wide) {
		switch e := x.entities[i]; {
		case rs.canAt(i) && (qf.Q == "" || textMatches(e, strings.ToLower(qf.Q))):
			matches = append(matches, i)
		case rs.findsAt(i) && foundBy(e, qf.Q):
			matches = append(matches, i) // paginate shows its stub
		}
	}
	return matches
}

// findBy are the filters, of the list and of the entity picker alike, by
// which an entity the user may only find is found: what finding shows of it.
// name is there for one value asked about by its ref, as an engine asks of a
// Workflow field's value.
var findBy = []string{"kind", "namespace", "name", "owner"}

// findable reports whether a search narrowed by the filters named may find
// entities the user may only find: it is narrowed by findBy alone.
func findable(names iter.Seq[string]) bool {
	for name := range names {
		if !slices.Contains(findBy, name) {
			return false
		}
	}
	return true
}

// foundBy reports whether the search text q finds e when the user may only
// find it: q, ignoring case, is in its name or title, which finding shows.
// An empty q finds it.
func foundBy(e *Entity, q string) bool {
	if q == "" {
		return true
	}
	q = strings.ToLower(q)
	t := e.text()
	return strings.Contains(t.name, q) || strings.Contains(t.title, q)
}

// OwnerName names e's owner: its title when the user may read it, else the
// name in its ref; "" without one. For templates.
func (v *view) OwnerName(e *Entity) string { return ownerName(v.x, v.reads, e) }

// ownerName is OwnerName for the user whose readable entities are rs.
func ownerName(x *index, rs *readSet, e *Entity) string {
	for _, rel := range e.Relations {
		if rel.Type != "ownedBy" {
			continue
		}
		if t := x.get(rel.TargetRef); t != nil && rs.can(t) && t.Metadata.Title != "" {
			return t.Metadata.Title
		}
		return rel.TargetRef[strings.LastIndex(rel.TargetRef, "/")+1:]
	}
	return ""
}

// Limited reports whether e is shown only as found, not read; for templates.
func (v *view) Limited(e *Entity) bool { return v.reads.limited(e) }

// ListType is the type the list shows for e: "" when it has none, and for one
// the user may only find, whose type is a detail like the rest of its spec.
func (v *view) ListType(e *Entity) string {
	if v.Limited(e) {
		return ""
	}
	return specString(e, "type")
}

// ListOwner is e's owner in the list, nil without one or when the user may
// not read it, as on e's page. One the user may only find always names its
// owner: that is who to ask.
func (v *view) ListOwner(e *Entity) *listOwner {
	for _, rel := range e.Relations {
		if rel.Type != "ownedBy" {
			continue
		}
		o := &listOwner{Name: v.OwnerName(e)}
		if t := v.x.get(rel.TargetRef); t != nil && v.reads.can(t) {
			o.Href = v.Href(t)
		} else if t != nil && !v.Limited(e) {
			return nil
		}
		return o
	}
	return nil
}

type listOwner struct{ Name, Href string }

// listColumns are the list's columns that not every list has: one that would
// be blank, or the same on each row, says nothing. They are of all the
// matches, so they stay from page to page.
type listColumns struct{ Type, Owner, Namespace bool }

func (v *view) setListColumns(matches []int32, namespace string) {
	for _, i := range matches {
		if v.Columns.Type && v.Columns.Owner && (v.Columns.Namespace || namespace != "") {
			return
		}
		e := v.x.entities[i]
		v.Columns.Type = v.Columns.Type || v.reads.canAt(i) && specString(e, "type") != ""
		v.Columns.Owner = v.Columns.Owner || v.ListOwner(e) != nil
		v.Columns.Namespace = v.Columns.Namespace || namespace == "" && e.Metadata.Namespace != "default"
	}
}

// pageSize is the number of entities on one page of the list, unless the
// Rows choice says otherwise.
const pageSize = 50

// paginate keeps the matches on the page and of the size query asks for. A
// page that is not a number or is out of range shows the nearest page
// instead. Its links keep the filters and search.
func (v *view) paginate(matches []int32, query url.Values) {
	page, size := pager.Parse(query, pageSize)
	q := url.Values{}
	for _, p := range v.Carry {
		if p.Name != pager.SizeParam {
			q.Set(p.Name, p.Value)
		}
	}
	if v.Q != "" {
		q.Set("q", v.Q)
	}
	v.Pager = pager.Pager{Size: size, DefaultSize: pageSize, Total: len(matches), Query: q, Path: v.Prefix + "/", Label: "Pages of entities"}
	page = min(page, v.Pager.Pages())
	from, to := (page-1)*size, min(page*size, len(matches))
	v.Entities = make([]*Entity, 0, to-from)
	for _, i := range matches[from:to] {
		e := v.x.entities[i]
		if v.reads.findsAt(i) {
			e = stub(e)
		}
		v.Entities = append(v.Entities, e)
	}
	v.Pager.Page, v.Pager.Count = page, len(v.Entities)
}

// render executes into a buffer first so a template error never sends half a page.
func render(w http.ResponseWriter, code int, page string, v *view) {
	var buf bytes.Buffer
	if err := pages[page].ExecuteTemplate(&buf, "layout", v); err != nil {
		slog.Error("render", "page", page, "err", err)
		http.Error(w, "render error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", pageCSP)
	w.WriteHeader(code)
	w.Write(buf.Bytes())
}

// addItems puts the page's tabs and cards into v, as the entity's layout
// arranges them, and reports whether the tab v shows (v.Tab) is one of them.
func (s *server) addItems(r *http.Request, v *view, identity string) bool {
	var ls []pageLayout
	if p := s.layouts.Load(); p != nil {
		ls = *p
	}
	match := v.Entity
	if x := s.index(); x != nil {
		if e := x.get(v.Entity.Ref()); e != nil {
			match = e
		}
	}
	exts := s.extensionsFor(r.Context(), identity, v.Entity)
	empty := emptyRule{current: v.Tab}
	if p := s.pageEmpty.Load(); p != nil {
		empty.global = *p
	}
	// Ask only about what would be hidden: not the tab shown, nor cards
	// off the Overview, nor what empty says to show anyway.
	sel := s.selection(r.Context(), identity, match)
	l := layoutFor(ls, sel)
	ask := slices.DeleteFunc(slices.Clone(exts), func(x *extension) bool {
		ref := x.Plugin + "/" + x.ID
		if x.Placement == placedInMenu {
			return x.Unavailable
		}
		return ref == v.Tab || x.Placement == "card" && v.Tab != "" || emptyOf(l, empty.global, ref) != "hide"
	})
	empty.absent = s.absentExtensions(r.Context(), identity, v.Entity.Ref(), ask)
	v.Tabs, v.Cards, v.Layout = pageItems(ls, match, sel, exts, empty)
	v.Menu = menuItems(v.Layout, exts, empty.absent)
	if v.Entity.is("Component") && v.Tab != "catalog/contains" && !hasParts(v.Entity) {
		// Most components have no parts: no Contains tab saying so. As the
		// user sees it, so a part they may not read is not given away.
		v.Tabs = slices.DeleteFunc(v.Tabs, func(t item) bool { return t.Ref == "catalog/contains" })
	}
	if len(repositoryRows(v.x, v.reads, v.Prefix, v.Entity)) == 0 {
		// Most entities name no repositories: no card saying so.
		v.Cards = slices.DeleteFunc(v.Cards, func(c item) bool { return c.Ref == "catalog/repositories" })
	}
	if v.Tab != "catalog/instances" && !hasInstances(v.Entity) {
		// What runs in one environment, or none, has no instances.
		v.Tabs = slices.DeleteFunc(v.Tabs, func(t item) bool { return t.Ref == "catalog/instances" })
	}
	if v.HeadBadges = v.Layout.Badges; v.HeadBadges == nil {
		if p := s.headBadges.Load(); p != nil {
			v.HeadBadges = *p
		}
	}
	if p := s.tones.Load(); p != nil {
		if t := toneFor(*p, sel); t != nil {
			v.Tone = *t
		}
	}
	if v.Tab == "" {
		return true
	}
	for _, t := range v.Tabs {
		if t.Ref == v.Tab {
			v.Ext = t.Ext
			return true
		}
	}
	return false
}

// ShellTone is the tone for the site's top bar (<kigumi-shell tone>), or "".
func (v *view) ShellTone() string {
	if v.Tone.Bar {
		return v.Tone.Tone
	}
	return ""
}

// Loader reports whether the page has extensions for web/extensions.js to
// mount.
func (v *view) Loader() bool {
	return v.Ext != nil || len(v.Menu) > 0 || slices.ContainsFunc(v.Cards, func(c item) bool { return c.Ext != nil })
}

// extensionPage shows an extension tab: segs are kind, namespace, name, "-",
// plugin and extension id.
func (s *server) extensionPage(w http.ResponseWriter, r *http.Request, x *index, v *view, identity string, segs []string) {
	if s.uiEntity(w, r, x, v, identity, segs[:3], 0, false) == nil {
		return
	}
	v.Tab = segs[4] + "/" + segs[5]
	if !s.addItems(r, v, identity) || v.Ext == nil {
		render(w, http.StatusNotFound, "notfound", v)
		return
	}
	render(w, http.StatusOK, "extension", v)
}

// Capital is s with a capital first letter, as badges are written.
func (v *view) Capital(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	return string(unicode.ToUpper(r)) + s[n:]
}

// HasBadges reports whether the header or a tab shows a badge.v1 badge, so
// the page loads what asks for them.
func (v *view) HasBadges() bool {
	return len(v.HeadBadges) > 0 || slices.ContainsFunc(v.Tabs, func(t item) bool { return t.Badge != "" })
}

// TabHref is the link to tab t of e.
func (v *view) TabHref(e *Entity, t item) string {
	if t.Ext == nil {
		return entityHref(v.Prefix, e) + "/" + strings.TrimPrefix(t.Ref, "catalog/")
	}
	return entityHref(v.Prefix, e) + "/-/" + t.Ext.Plugin + "/" + t.Ext.ID
}

// href returns the link for an entity; used by templates.
func (v *view) Href(e *Entity) string { return entityHref(v.Prefix, e) }

// knownKinds, the built-in ones, have their own colour and icon; any
// other kind is drawn grey.
var knownKinds = func() map[string]bool {
	m := map[string]bool{}
	for _, k := range catalogspec.Kinds {
		m[strings.ToLower(k)] = true
	}
	return m
}()

// KindClass is the CSS class that colours an entity of kind.
func (v *view) KindClass(kind string) string { return v.styles.style(kind).Class }

// KindIcon is the href of the symbol of an entity of kind: one of web/kinds.svg,
// or of the shell's icons.
func (v *view) KindIcon(kind string) string {
	icon := v.styles.style(kind).Icon
	if strings.HasPrefix(icon, "#") {
		return v.Prefix + "/assets/kinds.svg" + icon
	}
	return icon
}

// SpecStr returns a string field of the entity's spec, or "".
func (v *view) SpecStr(e *Entity, key string) string {
	s, _ := e.Spec[key].(string)
	return s
}
