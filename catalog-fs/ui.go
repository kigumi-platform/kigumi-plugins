package main

import (
	"bytes"
	"embed"
	"encoding/json"
	"html/template"
	"log/slog"
	"net/http"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

//go:embed templates/*.html
var templateFS embed.FS

const fallbackPrefix = "/catalog"

// pages are parsed once; each is the layout plus one page template.
var pages = func() map[string]*template.Template {
	m := map[string]*template.Template{}
	for _, name := range []string{"list", "entity", "source", "problems", "notfound", "forbidden", "unavailable"} {
		m[name] = template.Must(template.ParseFS(templateFS, "templates/layout.html", "templates/"+name+".html"))
	}
	return m
}()

type kindCount struct {
	Name  string
	Count int
}

type relView struct {
	Type, Target, Href string
}

// view is the data for every page.
type view struct {
	Prefix   string
	Problems []Problem
	NProbs   int
	// ShowProblems is false when the user may not read problems.
	ShowProblems bool

	Kind, Q   string
	Kinds     []kindCount
	Entities  []*Entity
	Entity    *Entity
	SpecYAML  string
	Relations []relView

	// Format is "yaml" or "json" and Source the entity in it, on the source page.
	Format, Source string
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
		http.Error(w, "catalog-fs is not configured yet", http.StatusServiceUnavailable)
		return
	}
	prefix := mountPrefix(r)
	identity := r.Header.Get("X-Kigumi-Identity") // UI requests always come through core with a user
	v := &view{Prefix: prefix, NProbs: len(x.problems), ShowProblems: !s.enforcing()}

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
	case rest == "/problems":
		ok, err := s.allowed(r.Context(), identity, permProblemsRead)
		if err != nil {
			render(w, http.StatusServiceUnavailable, "unavailable", v)
			return
		}
		if !ok {
			render(w, http.StatusForbidden, "forbidden", v)
			return
		}
		v.ShowProblems = true
		v.Problems = x.problems
		render(w, http.StatusOK, "problems", v)
	case len(segs) == 3:
		e := s.uiEntity(w, r, x, v, identity, segs)
		if e == nil {
			return
		}
		spec, err := yaml.Marshal(e.Spec)
		if err != nil {
			spec = []byte(err.Error())
		}
		v.SpecYAML = string(spec)
		for _, rel := range e.Relations {
			rv := relView{Type: rel.Type, Target: rel.TargetRef}
			if t := x.get(rel.TargetRef); t != nil {
				rv.Href = entityHref(prefix, t)
			}
			v.Relations = append(v.Relations, rv)
		}
		render(w, http.StatusOK, "entity", v)
	case len(segs) == 4 && segs[3] == "source":
		s.sourcePage(w, r, x, v, identity, segs[:3])
	default:
		render(w, http.StatusNotFound, "notfound", v)
	}
}

// uiEntity looks up the entity named by kind, namespace and name in segs,
// redacted for the user. When there is none to show it renders the error page
// and returns nil; an entity the user may not read looks missing.
func (s *server) uiEntity(w http.ResponseWriter, r *http.Request, x *index, v *view, identity string, segs []string) *Entity {
	ref := strings.ToLower(segs[0] + ":" + segs[1] + "/" + segs[2])
	e := x.get(ref)
	var asked []*Entity
	probe := ref
	if e != nil {
		asked, probe = []*Entity{e}, ""
	}
	rs, err := s.readable(r.Context(), identity, x, asked, probe, permProblemsRead)
	if err != nil {
		render(w, http.StatusServiceUnavailable, "unavailable", v)
		return nil
	}
	v.ShowProblems = rs.allows(permProblemsRead)
	if e != nil && !rs.can(e) {
		e = nil // same page as a missing entity
	}
	if e == nil {
		render(w, http.StatusNotFound, "notfound", v)
		return nil
	}
	v.Entity = rs.redact(x, e)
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
	e := s.uiEntity(w, r, x, v, identity, segs)
	if e == nil {
		return
	}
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
		slog.Error("render source", "ref", e.Ref(), "err", err)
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

func entityHref(prefix string, e *Entity) string {
	return prefix + "/" + strings.ToLower(e.Kind) + "/" + e.Metadata.Namespace + "/" + e.Metadata.Name
}

func (s *server) listPage(w http.ResponseWriter, r *http.Request, x *index, v *view, identity string) {
	v.Kind, v.Q = r.URL.Query().Get("kind"), r.URL.Query().Get("q")
	rs, err := s.readable(r.Context(), identity, x, x.entities, "", permProblemsRead)
	if err != nil {
		render(w, http.StatusServiceUnavailable, "unavailable", v)
		return
	}
	v.ShowProblems = rs.allows(permProblemsRead)
	counts := map[string]int{}
	for _, e := range rs.filter(x.entities) {
		counts[e.Kind]++
	}
	for k, n := range counts {
		v.Kinds = append(v.Kinds, kindCount{k, n})
	}
	sort.Slice(v.Kinds, func(i, j int) bool { return v.Kinds[i].Name < v.Kinds[j].Name })
	v.Entities = []*Entity{}
	for _, e := range x.query(Filter{Kind: v.Kind, Q: v.Q}) {
		if rs.can(e) {
			v.Entities = append(v.Entities, e)
		}
	}
	render(w, http.StatusOK, "list", v)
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
	w.WriteHeader(code)
	w.Write(buf.Bytes())
}

// href returns the link for an entity; used by templates.
func (v *view) Href(e *Entity) string { return entityHref(v.Prefix, e) }
