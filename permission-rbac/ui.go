package main

import (
	"bytes"
	"embed"
	"errors"
	"html/template"
	"log/slog"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/identity"
)

//go:embed templates/*.html
var templateFS embed.FS

// openapiDoc documents serveAPI; the manifest points core at it (api.openapi).
//
//go:embed openapi.yml
var openapiDoc []byte

const fallbackPrefix = "/permissions"

// pages are parsed once; each is the layout plus one page template.
var pages = func() map[string]*template.Template {
	m := map[string]*template.Template{}
	for _, name := range []string{"policies", "forbidden", "notfound"} {
		m[name] = template.Must(template.ParseFS(templateFS, "templates/layout.html", "templates/"+name+".html"))
	}
	return m
}()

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

// ---- views shared by the UI and the JSON API ----

// ScopeView is a resource selector.
type ScopeView struct {
	Types      []string `json:"types,omitempty"`
	Refs       []string `json:"refs,omitempty"`
	Kinds      []string `json:"kinds,omitempty"`
	Namespaces []string `json:"namespaces,omitempty"`
}

// String renders the scope for the UI, e.g. "types: catalog-entity; kinds: component".
func (s *ScopeView) String() string {
	var parts []string
	for _, f := range []struct {
		name string
		vals []string
	}{{"types", s.Types}, {"refs", s.Refs}, {"kinds", s.Kinds}, {"namespaces", s.Namespaces}} {
		if len(f.vals) > 0 {
			parts = append(parts, f.name+": "+strings.Join(f.vals, ", "))
		}
	}
	return strings.Join(parts, "; ")
}

func scopeView(s *Selector) *ScopeView {
	if s == nil {
		return nil
	}
	return &ScopeView{s.Types, s.Refs, s.Kinds, s.Namespaces}
}

type RoleView struct {
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Permissions []string `json:"permissions"`
	Source      string   `json:"source"`
	Line        int      `json:"line"`
}

type BindingView struct {
	Name         string     `json:"name"`
	Role         string     `json:"role"`
	Subjects     []string   `json:"subjects"`
	InheritDepth int        `json:"inheritDepth,omitempty"`
	Scope        *ScopeView `json:"scope,omitempty"`
	When         string     `json:"when,omitempty"`
	Source       string     `json:"source"`
	Line         int        `json:"line"`
}

type RuleView struct {
	Index        int        `json:"index"`
	Effect       string     `json:"effect"`
	Subjects     []string   `json:"subjects"`
	InheritDepth int        `json:"inheritDepth,omitempty"`
	Permissions  []string   `json:"permissions"`
	Scope        *ScopeView `json:"scope,omitempty"`
	When         string     `json:"when,omitempty"`
}

type PolicyView struct {
	Name        string     `json:"name"`
	Description string     `json:"description,omitempty"`
	Rules       []RuleView `json:"rules"`
	Source      string     `json:"source"`
	Line        int        `json:"line"`
}

// PoliciesView is the body of GET /api<mount>/policies and the data of the UI page.
type PoliciesView struct {
	Roles    []RoleView    `json:"roles"`
	Bindings []BindingView `json:"bindings"`
	Policies []PolicyView  `json:"policies"`
	Problems []Problem     `json:"problems"`
	LoadedAt time.Time     `json:"loadedAt"`
	// Declared are the permissions the plugins declare, and Warnings the
	// permission names no plugin declares. DeclaredError says why the
	// plugins' list could not be read; both are empty then.
	Declared      []DeclaredView `json:"declared"`
	Warnings      []Problem      `json:"warnings"`
	DeclaredError string         `json:"declaredError,omitempty"`
}

// nonNil keeps empty lists as [] in JSON.
func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func buildView(ps *PolicySet, probs []Problem, loadedAt time.Time) *PoliciesView {
	v := &PoliciesView{
		Roles: []RoleView{}, Bindings: []BindingView{}, Policies: []PolicyView{},
		Problems: append([]Problem{}, probs...), LoadedAt: loadedAt,
		Declared: []DeclaredView{}, Warnings: []Problem{},
	}
	for _, r := range ps.Roles {
		v.Roles = append(v.Roles, RoleView{r.Name, r.Description, nonNil(r.Permissions), r.Source, r.Line})
	}
	sort.Slice(v.Roles, func(i, j int) bool { return v.Roles[i].Name < v.Roles[j].Name })
	for _, b := range ps.Bindings {
		v.Bindings = append(v.Bindings, BindingView{b.Name, b.Role, nonNil(b.Subjects), b.InheritDepth, scopeView(b.Resources), b.When, b.Source, b.Line})
	}
	sort.Slice(v.Bindings, func(i, j int) bool { return v.Bindings[i].Name < v.Bindings[j].Name })
	for _, p := range ps.Policies {
		pv := PolicyView{Name: p.Name, Description: p.Description, Rules: []RuleView{}, Source: p.Source, Line: p.Line}
		for i, r := range p.Rules {
			pv.Rules = append(pv.Rules, RuleView{i, r.Effect, nonNil(r.Subjects), r.InheritDepth, nonNil(r.Permissions), scopeView(r.Resources), r.When})
		}
		v.Policies = append(v.Policies, pv)
	}
	sort.Slice(v.Policies, func(i, j int) bool { return v.Policies[i].Name < v.Policies[j].Name })
	return v
}

// view builds the view of snap with the plugins' declared permissions.
func (s *server) view(r *http.Request, snap snapshot) *PoliciesView {
	v := buildView(snap.set, snap.problems, snap.loadedAt)
	decl, err := s.declared(r.Context())
	if err != nil {
		v.DeclaredError = "cannot list the permissions plugins declare: " + err.Error()
		return v
	}
	addDeclared(v, snap.set, decl)
	return v
}

// ---- access control for the UI and API ----

var errForbidden = errors.New("forbidden")

// authorizePolicyRead verifies the request's identity and checks it may read
// policies. The error is errForbidden, errInvalidIdentity, errKeysUnavailable
// or errNotReady.
func (s *server) authorizePolicyRead(r *http.Request) (Identity, snapshot, *running, error) {
	tok := r.Header.Get(identity.Header)
	if tok == "" {
		return Identity{}, snapshot{}, nil, errForbidden
	}
	id, err := s.verifier.Verify(r.Context(), tok)
	if err != nil {
		return id, snapshot{}, nil, err
	}
	snap, run := s.policies()
	if snap.set == nil {
		return id, snapshot{}, nil, errNotReady
	}
	if !snap.set.Decide(id, Check{Permission: s.policyReadPerm(), GrantedBy: s.grantedBy(s.policyReadPerm())}, run.cfg.AllowedGrantPermissions).Allow {
		return id, snapshot{}, nil, errForbidden
	}
	return id, snap, run, nil
}

var errNotReady = errors.New("policies not loaded")

// serveAPI handles /api<mount>/policies.
func (s *server) serveAPI(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/api"+mountPrefix(r)+"/openapi.yml" && r.Method == http.MethodGet {
		w.Header().Set("Content-Type", "application/yaml")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Write(openapiDoc)
		return
	}
	if r.URL.Path != "/api"+mountPrefix(r)+"/policies" {
		writeError(w, http.StatusNotFound, "not_found", "no such endpoint")
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use GET")
		return
	}
	_, snap, _, err := s.authorizePolicyRead(r)
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, s.view(r, snap))
	case errors.Is(err, errForbidden):
		writeError(w, http.StatusForbidden, "forbidden", "you don't have permission to read policies")
	case errors.Is(err, identity.ErrUnavailable):
		writeError(w, http.StatusServiceUnavailable, errIdentityDown, "cannot fetch core's identity keys")
	case errors.Is(err, errNotReady):
		writeError(w, http.StatusServiceUnavailable, "policies_unavailable", "policies are not loaded")
	default:
		writeError(w, http.StatusUnauthorized, errBadIdentity, "the identity token is not valid")
	}
}

// page is the data for every template.
type page struct {
	Prefix string
	Data   *PoliciesView
}

func (s *server) serveUI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	prefix := mountPrefix(r)
	rest, ok := strings.CutPrefix(r.URL.Path, prefix)
	if ok && rest == "" {
		http.Redirect(w, r, prefix+"/", http.StatusFound)
		return
	}
	if !ok || rest != "/" {
		render(w, http.StatusNotFound, "notfound", &page{Prefix: prefix})
		return
	}
	_, snap, _, err := s.authorizePolicyRead(r)
	p := &page{Prefix: prefix}
	switch {
	case err == nil:
		p.Data = s.view(r, snap)
		render(w, http.StatusOK, "policies", p)
	case errors.Is(err, errForbidden):
		render(w, http.StatusForbidden, "forbidden", p)
	case errors.Is(err, identity.ErrUnavailable), errors.Is(err, errNotReady):
		http.Error(w, "permission-rbac is not ready yet", http.StatusServiceUnavailable)
	default:
		http.Error(w, "the identity token is not valid", http.StatusUnauthorized)
	}
}

// render executes into a buffer first so a template error never sends half a page.
func render(w http.ResponseWriter, code int, name string, p *page) {
	var buf bytes.Buffer
	if err := pages[name].ExecuteTemplate(&buf, "layout", p); err != nil {
		slog.Error("render", "page", name, "err", err)
		http.Error(w, "render error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	w.Write(buf.Bytes())
}
