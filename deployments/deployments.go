package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	sourceCapability = "deployment-source.v1"
	catalogTimeout   = 5 * time.Second
	sourceTimeout    = 5 * time.Second
	maxEntity        = 16 << 20
	maxAnswer        = 4 << 20
	// maxInstances is how many instances of an entity the grid shows.
	maxInstances = 50
	// fanOut is how many calls one request makes at once.
	fanOut = 8
)

// refRE is a full entity ref, kind:namespace/name.
var refRE = regexp.MustCompile(`^([a-z][a-z0-9.]*):([a-z0-9][a-z0-9._-]*)/([A-Za-z0-9][A-Za-z0-9._-]*)$`)

// pluginRE is a plugin name.
var pluginRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// tiers is the order of Environment tiers in the grid, production first;
// an instance in no environment the user may read comes last.
var tiers = []string{"production", "staging", "testing", "development", "other"}

// catalogEntity is what the plugin reads of a catalog entity.
type catalogEntity struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Metadata   struct {
		Name        string            `json:"name"`
		Namespace   string            `json:"namespace"`
		Title       string            `json:"title"`
		Labels      map[string]string `json:"labels"`
		Annotations map[string]string `json:"annotations"`
		Tags        []string          `json:"tags"`
	} `json:"metadata"`
	Spec struct {
		Type        string `json:"type"`
		Lifecycle   string `json:"lifecycle"`
		Environment string `json:"environment"`
		Tier        string `json:"tier"`
	} `json:"spec"`
	Relations []struct {
		Type      string `json:"type"`
		TargetRef string `json:"targetRef"`
	} `json:"relations"`
}

func (e *catalogEntity) title() string { return cmp.Or(e.Metadata.Title, e.Metadata.Name) }

// related are the targets of e's relations of type t, as the user reads e.
func (e *catalogEntity) related(t string) []string {
	var out []string
	for _, r := range e.Relations {
		if r.Type == t {
			out = append(out, r.TargetRef)
		}
	}
	return out
}

// entity reads an entity from catalog.v1 as the user. On failure code is
// the status to answer with.
func (s *server) entity(ctx context.Context, identity, ref string) (e *catalogEntity, code int, err error) {
	m := refRE.FindStringSubmatch(ref)
	if m == nil {
		return nil, http.StatusBadRequest, errors.New("ref must be kind:namespace/name")
	}
	if s.core == "" {
		return nil, http.StatusServiceUnavailable, errors.New("the catalog cannot be reached")
	}
	ctx, cancel := context.WithTimeout(ctx, catalogTimeout)
	defer cancel()
	u := s.core + "/_kigumi/cap/catalog.v1/entities/" + url.PathEscape(m[1]) + "/" + url.PathEscape(m[2]) + "/" + url.PathEscape(m[3])
	resp, err := s.coreGet(ctx, identity, u)
	if err != nil {
		return nil, http.StatusBadGateway, errors.New("the catalog cannot be reached")
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusForbidden:
		return nil, http.StatusNotFound, errors.New("no such entity")
	case resp.StatusCode != http.StatusOK:
		return nil, http.StatusBadGateway, errors.New("the catalog answered " + resp.Status)
	}
	e = &catalogEntity{}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxEntity)).Decode(e); err != nil {
		return nil, http.StatusBadGateway, errors.New("malformed entity")
	}
	return e, 0, nil
}

// coreGet asks core for u, for the user identity when set.
func (s *server) coreGet(ctx context.Context, identity, u string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+s.coreToken)
	if identity != "" {
		req.Header.Set("X-Kigumi-Identity", identity)
	}
	return s.client.Do(req)
}

// providers lists the plugins that provide deployment-source.v1; none
// when nothing does.
func (s *server) providers(ctx context.Context) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, catalogTimeout)
	defer cancel()
	resp, err := s.coreGet(ctx, "", s.core+"/_kigumi/providers/"+sourceCapability)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New("core answered " + resp.Status)
	}
	var out struct {
		Items []struct {
			Name string `json:"name"`
		} `json:"items"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxAnswer)).Decode(&out); err != nil {
		return nil, err
	}
	var names []string
	for _, it := range out.Items {
		if pluginRE.MatchString(it.Name) {
			names = append(names, it.Name)
		}
	}
	return names, nil
}

// source is one provider's answer about one entity, as the tab shows it;
// Error says why it has none, the others answering all the same.
type source struct {
	Plugin     string          `json:"plugin"`
	Title      string          `json:"title"`
	URL        string          `json:"url,omitempty"`
	Current    json.RawMessage `json:"current,omitempty"`
	Health     json.RawMessage `json:"health,omitempty"`
	Items      []deployment    `json:"items"`
	NextCursor string          `json:"nextCursor,omitempty"`
	Error      string          `json:"error,omitempty"`
	// Forbidden is the user without deployment-source.history.read there.
	Forbidden bool     `json:"forbidden,omitempty"`
	Warnings  []string `json:"warnings,omitempty"`
}

// deployment is a provider's Deployment, of which the plugin reads only
// what it needs to tell the grid's latest apart; the rest goes on as is.
type deployment = json.RawMessage

// empty is whether the source says nothing about the entity.
func (a *source) empty() bool {
	return a.Error == "" && !a.Forbidden && a.Current == nil && len(a.Items) == 0
}

// shows is whether the source has something the user may see.
func (a *source) shows() bool { return !a.empty() && !a.Forbidden }

// ask asks provider plugin for the entity ref's deployments, as the user.
func (s *server) ask(ctx context.Context, identity, plugin, ref string, limit int, cursor string) source {
	ctx, cancel := context.WithTimeout(ctx, sourceTimeout)
	defer cancel()
	q := url.Values{"entity": {ref}, "limit": {strconv.Itoa(limit)}}
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	out := source{Plugin: plugin, Title: plugin, Items: []deployment{}}
	resp, err := s.coreGet(ctx, identity, s.core+"/_kigumi/cap/"+sourceCapability+"@"+plugin+"/deployments?"+q.Encode())
	if err != nil {
		out.Error = "it cannot be reached"
		return out
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return out // gone for this user since the entity was read: nothing
	case http.StatusForbidden:
		out.Forbidden = true
		return out
	default:
		var e struct {
			Error struct{ Message string } `json:"error"`
		}
		json.NewDecoder(io.LimitReader(resp.Body, maxAnswer)).Decode(&e)
		slog.WarnContext(ctx, "deployment source answered an error", "source", plugin, "status", resp.StatusCode, "message", e.Error.Message)
		out.Error = "it answered " + resp.Status
		if e.Error.Message != "" {
			out.Error += ": " + e.Error.Message
		}
		return out
	}
	var a struct {
		Source struct {
			Title string `json:"title"`
			URL   string `json:"url"`
		} `json:"source"`
		Current    json.RawMessage `json:"current"`
		Health     json.RawMessage `json:"health"`
		Items      []deployment    `json:"items"`
		NextCursor string          `json:"nextCursor"`
		Warnings   []string        `json:"warnings"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxAnswer)).Decode(&a); err != nil {
		out.Error = "its answer cannot be read"
		return out
	}
	out.Title, out.URL, out.Current, out.Health, out.NextCursor = cmp.Or(a.Source.Title, plugin), a.Source.URL, a.Current, a.Health, a.NextCursor
	if a.Items != nil {
		out.Items = a.Items
	}
	for _, w := range a.Warnings[:min(len(a.Warnings), 10)] {
		out.Warnings = append(out.Warnings, clip(w, 300))
	}
	return out
}

// askAll asks every provider about ref at once, in providers' order,
// leaving out those that say nothing about it.
func (s *server) askAll(ctx context.Context, identity string, providers []string, ref string, limit int) []source {
	all := make([]source, len(providers))
	each(len(providers), func(i int) { all[i] = s.ask(ctx, identity, providers[i], ref, limit, "") })
	out := []source{}
	for _, a := range all {
		if !a.empty() {
			out = append(out, a)
		}
	}
	return out
}

// clip cuts s to at most n bytes.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// each runs f for 0..n-1, fanOut at a time, and waits.
func each(n int, f func(int)) {
	var wg sync.WaitGroup
	sem := make(chan struct{}, fanOut)
	for i := range n {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer func() { <-sem; wg.Done() }()
			f(i)
		}()
	}
	wg.Wait()
}

// tabEntity reads the entity the request's ref names as the user, which
// must have the tab. On failure it has answered.
func (s *server) tabEntity(w http.ResponseWriter, r *http.Request, identity string) (*catalogEntity, string, bool) {
	ref := r.URL.Query().Get("ref")
	e, code, err := s.entity(r.Context(), identity, ref)
	if err != nil {
		writeError(w, code, errorCode(code), err.Error())
		return nil, "", false
	}
	if st := s.settings.Load(); st == nil || !s.hasTab(r.Context(), st.tab, e) {
		writeError(w, http.StatusNotFound, "not_found", "this entity has no Deployments tab")
		return nil, "", false
	}
	return e, ref, true
}

// handleDeployments serves GET /api<mount>/deployments?ref=: what each
// deploy tool says is live for the entity, and its deployments; with
// source and cursor, the next page of one.
func (s *server) handleDeployments(w http.ResponseWriter, r *http.Request) {
	identity, ok := signedIn(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	one, cursor := q.Get("source"), q.Get("cursor")
	if one != "" && !pluginRE.MatchString(one) || len(cursor) > 1024 || cursor != "" && one == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "cursor needs source, a plugin name, and is at most 1024 characters")
		return
	}
	_, ref, ok := s.tabEntity(w, r, identity)
	if !ok {
		return
	}
	providers, err := s.providers(r.Context())
	if err != nil {
		slog.WarnContext(r.Context(), "cannot list deployment sources", "err", err)
		writeError(w, http.StatusBadGateway, "sources_unavailable", "the deployment sources cannot be listed")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if one != "" {
		if !slices.Contains(providers, one) {
			writeError(w, http.StatusNotFound, "not_found", "no such deployment source")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"sources": []source{s.ask(r.Context(), identity, one, ref, pageSize, cursor)}})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sources": s.askAll(r.Context(), identity, providers, ref, pageSize)})
}

// pageSize is how many deployments of a source a page holds.
const pageSize = 20

// row is an instance in the grid: where it runs, and what each deploy tool
// says is live there and went last.
type row struct {
	Ref         string       `json:"ref"`
	Title       string       `json:"title"`
	Environment *environment `json:"environment,omitempty"`
	Sources     []source     `json:"sources"`
}

type environment struct {
	Ref   string `json:"ref"`
	Title string `json:"title"`
	Tier  string `json:"tier,omitempty"`
}

// handleEnvironments serves GET /api<mount>/environments?ref=: the
// entity's instances the user may read, by tier, production first, each
// with what every deploy tool says is live there and its latest
// deployment. An entity with no instances has no rows.
func (s *server) handleEnvironments(w http.ResponseWriter, r *http.Request) {
	identity, ok := signedIn(w, r)
	if !ok {
		return
	}
	e, _, ok := s.tabEntity(w, r, identity)
	if !ok {
		return
	}
	rows, err := s.rows(r.Context(), identity, e)
	if err != nil {
		slog.WarnContext(r.Context(), "cannot list deployment sources", "err", err)
		writeError(w, http.StatusBadGateway, "sources_unavailable", "the deployment sources cannot be listed")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"rows": rows})
}

// rows are e's instances as the grid shows them.
func (s *server) rows(ctx context.Context, identity string, e *catalogEntity) ([]row, error) {
	refs := e.related("hasInstance")
	if len(refs) == 0 {
		return []row{}, nil
	}
	refs = refs[:min(len(refs), maxInstances)]
	providers, err := s.providers(ctx)
	if err != nil {
		return nil, err
	}
	insts := make([]*catalogEntity, len(refs))
	each(len(refs), func(i int) { insts[i], _, _ = s.entity(ctx, identity, refs[i]) })
	// Each Environment once; one the user may not read is left out.
	envs := map[string]*environment{}
	var mu sync.Mutex
	var envRefs []string
	for _, in := range insts {
		if in != nil && in.Spec.Environment != "" && !slices.Contains(envRefs, in.Spec.Environment) {
			envRefs = append(envRefs, in.Spec.Environment)
		}
	}
	each(len(envRefs), func(i int) {
		if env, _, err := s.entity(ctx, identity, envRefs[i]); err == nil {
			mu.Lock()
			envs[envRefs[i]] = &environment{envRefs[i], env.title(), env.Spec.Tier}
			mu.Unlock()
		}
	})
	rows := make([]row, len(refs))
	each(len(refs), func(i int) {
		if insts[i] == nil {
			return
		}
		// A tool the user may not see is no part of the grid.
		rows[i] = row{Ref: refs[i], Title: insts[i].title(), Environment: envs[insts[i].Spec.Environment],
			Sources: slices.DeleteFunc(s.askAll(ctx, identity, providers, refs[i], 1), func(a source) bool { return a.Forbidden })}
	})
	rows = slices.DeleteFunc(rows, func(r row) bool { return r.Ref == "" })
	rank := func(r row) int {
		if r.Environment == nil {
			return len(tiers) + 1
		}
		if i := slices.Index(tiers, r.Environment.Tier); i >= 0 {
			return i
		}
		return len(tiers)
	}
	slices.SortStableFunc(rows, func(a, b row) int {
		return cmp.Or(cmp.Compare(rank(a), rank(b)), strings.Compare(envTitle(a), envTitle(b)), strings.Compare(a.Title, b.Title))
	})
	return rows, nil
}

func envTitle(r row) string {
	if r.Environment == nil {
		return ""
	}
	return r.Environment.Title
}

// handlePresence answers catalog-entity-ui.v1's presence call: whether the
// Deployments tab has anything for the entity the user may see: a deploy
// tool that says something of it, or of one of its instances, that the
// user may see: when every tool forbids them, there is no tab.
func (s *server) handlePresence(w http.ResponseWriter, r *http.Request) {
	identity := r.Header.Get("X-Kigumi-Identity")
	if identity == "" || s.core == "" {
		writeError(w, http.StatusServiceUnavailable, "unavailable", "asked without a user, or core's address is not known")
		return
	}
	ref := r.URL.Query().Get("entity")
	e, code, err := s.entity(r.Context(), identity, ref)
	if err != nil {
		writeError(w, code, errorCode(code), err.Error())
		return
	}
	items := map[string]any{}
	if st := s.settings.Load(); st != nil && s.hasTab(r.Context(), st.tab, e) {
		present := false
		providers, err := s.providers(r.Context())
		if err != nil {
			writeError(w, http.StatusBadGateway, "sources_unavailable", "the deployment sources cannot be listed")
			return
		}
		if len(providers) > 0 {
			// The entity itself too: a tool may deploy it as a whole, such
			// as an Argo CD app of apps over its instances' apps.
			targets := append([]string{ref}, e.related("hasInstance")...)
			targets = targets[:min(len(targets), maxInstances+1)]
			found := make([]bool, len(targets))
			each(len(targets), func(i int) {
				found[i] = slices.ContainsFunc(s.askAll(r.Context(), identity, providers, targets[i], 1), func(a source) bool { return a.shows() })
			})
			present = slices.Contains(found, true)
		}
		items[tabID] = map[string]bool{"present": present}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// signedIn answers GET requests of the signed-in user and reports whether
// r is one.
func signedIn(w http.ResponseWriter, r *http.Request) (string, bool) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use GET")
		return "", false
	}
	identity := r.Header.Get("X-Kigumi-Identity")
	if identity == "" {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "sign in first")
		return "", false
	}
	return identity, true
}

func errorCode(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "bad_ref"
	case http.StatusNotFound:
		return "not_found"
	case http.StatusServiceUnavailable:
		return "catalog_unavailable"
	}
	return "catalog_error"
}
