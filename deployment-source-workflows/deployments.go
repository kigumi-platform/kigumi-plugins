package main

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/core"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/imageref"
)

var errNoEngine = errors.New("no workflow engine could be reached")

const (
	defaultLimit = 20
	maxLimit     = 100
	maxCursor    = 1024
	// pageSize is how many runs are asked of an engine at once; maxPages
	// how many pages of each are read for one answer, its items and what
	// is live, so an entity with many runs costs a bounded number of calls.
	pageSize = 100
	maxPages = 5
	maxRuns  = 1 << 22
	// maxAnswers is how many answers the cache keeps.
	maxAnswers = 2000
)

// identityHeader carries who a call is for, as core signs it.
const identityHeader = "X-Kigumi-Identity"

// refRE is a full entity ref, kind:namespace/name.
var refRE = regexp.MustCompile(`^[a-z][a-z0-9.]*:[a-z0-9][a-z0-9._-]*/[a-z0-9][a-z0-9._-]*$`)

// run is what the plugin reads of a workflow.v1 RunInfo.
type run struct {
	ID          string            `json:"id"`
	Status      string            `json:"status"`
	StatusLabel string            `json:"statusLabel"`
	Workflow    string            `json:"workflow"`
	Entity      string            `json:"entity"`
	QueuedAt    string            `json:"queuedAt"`
	StartedAt   string            `json:"startedAt"`
	FinishedAt  string            `json:"finishedAt"`
	StartedBy   string            `json:"startedBy"`
	Trigger     string            `json:"trigger"`
	Href        string            `json:"href"`
	Params      map[string]string `json:"params"`
}

// at is when the run started, else was queued, for newest first.
func (r *run) at() time.Time {
	t, err := time.Parse(time.RFC3339, cmp.Or(r.StartedAt, r.QueuedAt))
	if err != nil {
		return time.Time{}
	}
	return t
}

// deployment is deployment-source.v1's Deployment.
type deployment struct {
	ID         string  `json:"id"`
	Version    string  `json:"version"`
	Revision   string  `json:"revision,omitempty"`
	Status     string  `json:"status"`
	StartedAt  string  `json:"startedAt"`
	FinishedAt string  `json:"finishedAt,omitempty"`
	By         string  `json:"by,omitempty"`
	URL        string  `json:"url,omitempty"`
	Run        *runRef `json:"run,omitempty"`
	Message    string  `json:"message,omitempty"`

	Images []ranImage `json:"images,omitempty"`
}

// ranImage is an image a deployment runs.
type ranImage struct {
	Image  string `json:"image"`
	Digest string `json:"digest,omitempty"`
}

type runRef struct {
	Engine string `json:"engine"`
	ID     string `json:"id"`
}

// answer is deployment-source.v1's Deployments.
type answer struct {
	Source     sourceInfo   `json:"source"`
	Current    *deployment  `json:"current,omitempty"`
	Items      []deployment `json:"items"`
	NextCursor string       `json:"nextCursor,omitempty"`
	Warnings   []string     `json:"warnings,omitempty"`

	// partial says something could not be read, so a deployment may be
	// missing: it is kept no longer than fallbackTTL, as nothing tells when
	// it can be read again.
	partial bool
}

type sourceInfo struct {
	Title string `json:"title"`
}

// statuses maps workflow.v1's run statuses to a deployment's.
var statuses = map[string]string{
	"queued": "in_progress", "waiting": "in_progress", "running": "in_progress",
	"succeeded": "succeeded", "failed": "failed", "cancelled": "cancelled",
}

// handleDeployments answers listDeployments: who asks may read the entity
// and hold deployment-source.history.read on it; the engines are read as the
// bound service account, and only what a deployment is goes back.
func (s *server) handleDeployments(w http.ResponseWriter, r *http.Request) {
	st := s.settings.Load()
	if st == nil {
		writeError(w, http.StatusServiceUnavailable, "not_configured", "the plugin is not configured yet")
		return
	}
	who := r.Header.Get(identityHeader)
	if who == "" {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "X-Kigumi-Identity is required")
		return
	}
	q := r.URL.Query()
	ref := q.Get("entity")
	if !refRE.MatchString(ref) {
		writeError(w, http.StatusBadRequest, "bad_entity", "entity must be a full ref, kind:namespace/name")
		return
	}
	limit := defaultLimit
	if l := q.Get("limit"); l != "" {
		n, err := strconv.Atoi(l)
		if err != nil || n < 1 || n > maxLimit {
			writeError(w, http.StatusBadRequest, "bad_limit", "limit must be 1 to 100")
			return
		}
		limit = n
	}
	cursor := q.Get("cursor")
	pos, ok := readCursor(cursor)
	if !ok {
		writeError(w, http.StatusBadRequest, "bad_cursor", "malformed cursor")
		return
	}
	// The user: whether they may read the entity, and the permission.
	_, err := s.catalog().ReadAs(r.Context(), ref, who)
	switch {
	case errors.Is(err, catalog.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "no such entity")
		return
	case err != nil:
		slog.WarnContext(r.Context(), "cannot read the entity", "entity", ref, "err", err)
		writeError(w, http.StatusServiceUnavailable, "catalog_unavailable", "the catalog is unavailable right now")
		return
	}
	allowed, err := s.permissions().Allowed(r.Context(), who, authz.Check{Permission: permHistory, Resource: &authz.Resource{Type: "catalog-entity", Ref: ref}})
	switch {
	case err != nil:
		slog.WarnContext(r.Context(), "cannot check a permission", "permission", permHistory, "err", err)
		writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "permissions can't be checked right now")
		return
	case !allowed:
		writeError(w, http.StatusForbidden, "forbidden", "you don't have permission to see this entity's deployments ("+permHistory+")")
		return
	}
	// The answer is the same for everyone who may see it from here on.
	key := ref + "\x00" + strconv.Itoa(limit) + "\x00" + cursor
	ttl := s.ttl(st)
	if ans, ok := s.answers.get(key, s.now(), ttl); ok {
		writeJSON(w, http.StatusOK, ans)
		return
	}
	// The tabs that show it: the entity's, and for an instance its
	// component's grid, told when it is dropped.
	// The entity as the plugin sees it, whoever asks.
	full, err := s.catalog().ReadAsPlugin(r.Context(), ref)
	switch {
	case errors.Is(err, catalog.ErrNotFound):
		slog.WarnContext(r.Context(), "this plugin doesn't have permission to read the entity", "entity", ref)
		writeError(w, http.StatusServiceUnavailable, "plugin_not_granted", "this plugin doesn't have permission to read "+ref+": grant its service account, or the plugin, catalog.entity.read")
		return
	case err != nil:
		slog.WarnContext(r.Context(), "cannot read the entity", "entity", ref, "err", err)
		writeError(w, http.StatusServiceUnavailable, "catalog_unavailable", "the catalog is unavailable right now")
		return
	}
	about := []string{ref}
	for _, rel := range relations(full) {
		if rel.Type == "instanceOf" && refRE.MatchString(strings.ToLower(rel.TargetRef)) {
			about = append(about, strings.ToLower(rel.TargetRef))
		}
	}
	gen := s.answers.generation()
	ans, refs, code, err := s.deployments(r.Context(), ref, full, limit, cursor == "", pos)
	if err != nil {
		errCode := "unavailable"
		switch {
		case code == http.StatusBadRequest:
			errCode = "bad_cursor"
		case errors.Is(err, errNoEngine):
			errCode = "source_unavailable"
		}
		writeError(w, code, errCode, err.Error())
		return
	}
	if ttl > 0 && len(ans.Warnings) == 0 {
		s.answers.put(key, ans, s.now(), refs, about, gen)
	}
	writeJSON(w, http.StatusOK, ans)
}

// deployments is the entity ref's answer, full being it as the catalog has
// it, with the refs it was made of: the entities read for it and the
// Workflows whose runs were, so a change to any of them drops it. On
// failure code is the status to answer with.
func (s *server) deployments(ctx context.Context, ref string, full json.RawMessage, limit int, first bool, pos position) (*answer, []string, int, error) {
	ans, a, streams, code, err := s.answer(ctx, ref, full, limit, first, pos)
	if err != nil {
		return nil, nil, code, err
	}
	refs := []string{ref}
	for _, st := range streams {
		refs = append(refs, st.ref)
		refs = append(refs, st.workflows...)
	}
	if a != nil {
		for r := range a.read {
			refs = append(refs, r)
		}
	}
	slices.Sort(refs)
	return ans, slices.Compact(refs), 0, nil
}

func (s *server) answer(ctx context.Context, ref string, full json.RawMessage, limit int, first bool, pos position) (*answer, *attribution, []*stream, int, error) {
	wfs, complete := s.workflows.Load(ctx)
	if !complete && len(wfs) == 0 {
		return nil, nil, nil, http.StatusServiceUnavailable, errors.New("the catalog has not read its Workflows yet")
	}
	ans := &answer{Source: sourceInfo{Title: "Workflows"}, Items: []deployment{}, partial: !complete}
	streams := s.streams(ref, full, wfs)
	if len(streams) == 0 {
		return ans, nil, nil, 0, nil
	}
	ans.Source.Title = s.title(ctx, streams)
	a := &attribution{s: s, ctx: ctx, ref: ref, byRef: map[string]*deployWorkflow{}, read: map[string]*readEntity{}, selects: map[string]bool{}}
	for i := range wfs {
		a.byRef[wfs[i].Ref] = &wfs[i]
	}
	m := &merger{s: s, ctx: ctx, streams: streams, a: a, down: map[string]bool{}}
	m.restore(pos)
	ans.Items = m.take(limit, nil)
	if m.badCursor {
		return nil, nil, nil, http.StatusBadRequest, errors.New("malformed cursor")
	}
	if m.more() {
		ans.NextCursor = m.cursor()
	}
	// What is live: among the items when they are the first, else read
	// from the newest on.
	if first {
		for i := range ans.Items {
			if ans.Items[i].Status == "succeeded" {
				ans.Current = &ans.Items[i]
				break
			}
		}
	}
	if ans.Current == nil && (!first || m.more()) {
		live := &merger{s: s, ctx: ctx, streams: s.streams(ref, full, wfs), a: a, down: map[string]bool{}}
		if found := live.take(1, func(d *deployment) bool { return d.Status == "succeeded" }); len(found) == 1 {
			ans.Current = &found[0]
		}
		m.failed = append(m.failed, live.failed...)
		for e := range live.down {
			m.down[e] = true
		}
	}
	ans.Warnings = unique(m.failed)
	ans.partial = ans.partial || a.partial
	if len(ans.Items) == 0 && ans.Current == nil && len(m.down) == len(engines(streams)) {
		return nil, nil, nil, http.StatusServiceUnavailable, fmt.Errorf("%w: %s", errNoEngine, strings.Join(ans.Warnings, "; "))
	}
	return ans, a, streams, 0, nil
}

func unique(s []string) []string {
	slices.Sort(s)
	return slices.Compact(s)
}

// engines are the engines streams read.
func engines(streams []*stream) []string {
	var out []string
	for _, st := range streams {
		if !slices.Contains(out, st.engine) {
			out = append(out, st.engine)
		}
	}
	return out
}

// streams are the runs to read for the entity ref: those of the deploy
// Workflows of each engine found through the entity, and, for an instance,
// those found through what it is an instance of whose Workflow deploys to
// an environment, as such a run may be this instance's (README, "Whose
// deployment").
func (s *server) streams(ref string, full json.RawMessage, wfs []deployWorkflow) []*stream {
	parent := ""
	for _, rel := range relations(full) {
		if rel.Type == "instanceOf" && refRE.MatchString(strings.ToLower(rel.TargetRef)) {
			parent = strings.ToLower(rel.TargetRef)
			break
		}
	}
	var out []*stream
	add := func(engine, of string, w *deployWorkflow) {
		for _, st := range out {
			if st.engine == engine && st.ref == of {
				if !slices.Contains(st.workflows, w.Ref) {
					st.workflows = append(st.workflows, w.Ref)
				}
				for _, p := range w.params() {
					if !slices.Contains(st.params, p) {
						st.params = append(st.params, p)
					}
				}
				return
			}
		}
		out = append(out, &stream{engine: engine, ref: of, workflows: []string{w.Ref}, params: w.params()})
	}
	for i := range wfs {
		w := &wfs[i]
		add(w.Engine, ref, w)
		if parent != "" && w.EnvField != "" {
			add(w.Engine, parent, w)
		}
	}
	// Bounded by what one listRuns takes.
	out = slices.DeleteFunc(out, func(st *stream) bool { return len(st.workflows) > 20 || len(st.params) > 10 })
	slices.SortFunc(out, func(a, b *stream) int { return strings.Compare(a.key(), b.key()) })
	return out
}

// title names the source: the engine's own title when one engine runs the
// entity's deploy Workflows, else Workflows.
func (s *server) title(ctx context.Context, streams []*stream) string {
	names := engines(streams)
	if len(names) != 1 {
		return "Workflows"
	}
	ctx, cancel := context.WithTimeout(ctx, catalogTimeout)
	defer cancel()
	ps, err := s.calls().Providers(ctx, engineCap, "")
	if err != nil {
		return names[0]
	}
	for _, p := range ps {
		if p.Name == names[0] && p.Title != "" && len(p.Title) <= 64 {
			return p.Title
		}
	}
	return names[0]
}

// calls is the client of core and of other plugins' capabilities.
func (s *server) calls() *core.Client {
	return &core.Client{URL: s.core, Token: s.coreToken, HTTP: s.client}
}

// relation is a catalog entity's relation.
type relation struct {
	Type      string `json:"type"`
	TargetRef string `json:"targetRef"`
}

func relations(full json.RawMessage) []relation {
	var e struct {
		Relations []relation `json:"relations"`
	}
	json.Unmarshal(full, &e)
	return e.Relations
}

// readEntity is an entity the plugin read, nil full for one not there.
type readEntity struct {
	full json.RawMessage
}

// attribution tells whose deployment a run is, for one answer, reading
// the catalog as the plugin, at most once an entity.
type attribution struct {
	s       *server
	ctx     context.Context
	ref     string // the entity the answer is about
	byRef   map[string]*deployWorkflow
	read    map[string]*readEntity
	selects map[string]bool
	partial bool // an entity, or whether a Workflow is for it, could not be read
}

func (a *attribution) entity(ref string) json.RawMessage {
	if e, ok := a.read[ref]; ok {
		return e.full
	}
	full, err := a.s.catalog().ReadAsPlugin(a.ctx, ref)
	if err != nil && !errors.Is(err, catalog.ErrNotFound) {
		slog.WarnContext(a.ctx, "cannot read an entity a deployment may be for", "entity", ref, "err", err)
		a.partial = true
	}
	a.read[ref] = &readEntity{full: full}
	return full
}

// targets is whether w may be started for the entity ref, full: only such
// runs are its deployments, so a run that only carries another entity's
// labels is not taken for one.
func (a *attribution) targets(w *deployWorkflow, ref string, full json.RawMessage) bool {
	key := w.Ref + "\x00" + ref
	if ok, seen := a.selects[key]; seen {
		return ok
	}
	ok := false
	if e, err := entitymatch.FromJSON(full); err == nil {
		for _, m := range w.Targets {
			hit, err := a.s.catalog().Selects(a.ctx, m, e)
			if err != nil {
				slog.WarnContext(a.ctx, "cannot tell whether a deploy workflow is for an entity", "workflow", w.Ref, "entity", ref, "err", err)
				a.partial = true
			}
			if err == nil && hit {
				ok = true
				break
			}
		}
	}
	a.selects[key] = ok
	return ok
}

// of is the deployment run is of the answer's entity, read through the
// entity of, or false when it is not one.
func (a *attribution) of(r *run, engine, of string) (deployment, bool) {
	w := a.byRef[r.Workflow]
	if w == nil || w.Engine != engine || r.Status == "cancelled" && r.StatusLabel == "skipped" {
		return deployment{}, false
	}
	status, known := statuses[r.Status]
	if !known {
		return deployment{}, false
	}
	// Whose run: as kigumi started it, else the entity it was found
	// through, by its labels.
	subject := cmp.Or(strings.ToLower(r.Entity), of)
	full := a.entity(subject)
	if full == nil || !a.targets(w, subject, full) {
		return deployment{}, false
	}
	target := subject
	if env := envRef(r.Params[w.EnvField]); w.EnvField != "" && env != "" {
		for _, rel := range relations(full) {
			if rel.Type != "hasInstance" {
				continue
			}
			inst := strings.ToLower(rel.TargetRef)
			if f := a.entity(inst); f != nil && slices.ContainsFunc(relations(f), func(x relation) bool {
				return x.Type == "inEnvironment" && strings.ToLower(x.TargetRef) == env
			}) {
				target = inst
				break
			}
		}
	}
	if target != a.ref {
		return deployment{}, false
	}
	d := deployment{ID: r.ID, Status: status, StartedAt: cmp.Or(r.StartedAt, r.QueuedAt), FinishedAt: r.FinishedAt, By: cmp.Or(r.StartedBy, r.Trigger), Run: &runRef{Engine: engine, ID: r.ID}}
	if strings.HasPrefix(r.Href, "http://") || strings.HasPrefix(r.Href, "https://") {
		d.URL = r.Href
	}
	if status == "in_progress" {
		d.FinishedAt = ""
	}
	if v := r.Params[w.Version]; v != "" {
		d.Version = clip(v, 128)
	} else {
		d.Version = "unknown"
		d.Message = "the run has no " + w.Version + " param, so its version is not known"
	}
	if w.Revision != "" {
		d.Revision = clip(r.Params[w.Revision], 128)
	}
	if img, err := imageref.Parse(r.Params[w.Image]); w.Image != "" && err == nil {
		d.Images = []ranImage{{Image: img.Tagged(), Digest: img.Digest}}
	}
	return d, d.StartedAt != ""
}

// envRef is an Environment's full ref from a field's value, which may be
// written short: prod, kigumi-system/prod, environment:kigumi-system/prod.
func envRef(v string) string {
	v = strings.ToLower(strings.TrimSpace(v))
	if v == "" {
		return ""
	}
	if !strings.Contains(v, ":") {
		v = "environment:" + v
	}
	if !strings.Contains(v, "/") {
		kind, name, _ := strings.Cut(v, ":")
		v = kind + ":default/" + name
	}
	if !refRE.MatchString(v) || !strings.HasPrefix(v, "environment:") {
		return ""
	}
	return v
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// stream is the runs of an engine's deploy Workflows found through one
// entity, read a page at a time, newest first.
type stream struct {
	engine    string
	ref       string   // the entity they are found through
	workflows []string // the Workflows whose runs they are
	params    []string // the fields read of each

	page    string // the engine's cursor of the page being read, "" the first
	n       int    // runs of it taken
	done    bool
	loaded  bool
	runs    []run
	next    string
	pages   int // read for this answer
	failure string
}

func (st *stream) key() string { return st.engine + "|" + st.ref }

// ended is whether st has no runs left, read or to read.
func (st *stream) ended() bool {
	return st.done || st.loaded && st.n >= len(st.runs) && st.next == ""
}

func (st *stream) head() *run {
	if st.done || !st.loaded || st.n >= len(st.runs) {
		return nil
	}
	return &st.runs[st.n]
}

// position is where a cursor says each stream is.
type position map[string]struct {
	Page string `json:"c,omitempty"`
	N    int    `json:"n,omitempty"`
	Done bool   `json:"d,omitempty"`
}

func readCursor(c string) (position, bool) {
	if c == "" {
		return nil, true
	}
	if len(c) > maxCursor {
		return nil, false
	}
	b, err := base64.RawURLEncoding.DecodeString(c)
	if err != nil {
		return nil, false
	}
	var p position
	if json.Unmarshal(b, &p) != nil || p == nil {
		return nil, false
	}
	for _, v := range p {
		if v.N < 0 || v.N > pageSize {
			return nil, false
		}
	}
	return p, true
}

// merger reads streams together, newest first, a run found through two
// entities once.
type merger struct {
	s       *server
	ctx     context.Context
	streams []*stream
	a       *attribution
	failed  []string // why engines could not be read
	down    map[string]bool
	// badCursor is an engine refusing the page a cursor named.
	badCursor bool
	cut       bool // stopped at maxPages with runs left
}

func (m *merger) restore(p position) {
	for _, st := range m.streams {
		if v, ok := p[st.key()]; ok {
			st.page, st.n, st.done = v.Page, v.N, v.Done
		}
	}
}

func (m *merger) more() bool {
	return m.cut || slices.ContainsFunc(m.streams, func(st *stream) bool { return !st.ended() })
}

func (m *merger) cursor() string {
	p := position{}
	for _, st := range m.streams {
		p[st.key()] = struct {
			Page string `json:"c,omitempty"`
			N    int    `json:"n,omitempty"`
			Done bool   `json:"d,omitempty"`
		}{st.page, st.n, st.done}
	}
	b, _ := json.Marshal(p)
	c := base64.RawURLEncoding.EncodeToString(b)
	if len(c) > maxCursor {
		return "" // too many streams to go on from; the first pages stand
	}
	return c
}

// fill reads streams' next pages until each has a run at its head or is
// done; false when one reached maxPages.
func (m *merger) fill() bool {
	for _, st := range m.streams {
		for !st.done && st.head() == nil {
			if st.loaded {
				if st.next == "" {
					st.done = true
					break
				}
				st.page, st.n, st.loaded = st.next, 0, false
			}
			if st.pages >= maxPages {
				return false
			}
			st.pages++
			m.load(st)
		}
	}
	return true
}

// take answers up to limit deployments of the entity, newest first, those
// want takes when it is set.
func (m *merger) take(limit int, want func(*deployment) bool) []deployment {
	out := []deployment{}
	for len(out) < limit {
		if !m.fill() {
			m.cut = true
			break
		}
		var best *run
		engine := ""
		for _, st := range m.streams {
			if h := st.head(); h != nil && (best == nil || h.at().After(best.at()) || h.at().Equal(best.at()) && h.ID > best.ID) {
				best, engine = h, st.engine
			}
		}
		if best == nil {
			break
		}
		id := best.ID
		var found *deployment
		for _, st := range m.streams {
			if h := st.head(); h != nil && st.engine == engine && h.ID == id {
				if found == nil {
					if d, ok := m.a.of(h, st.engine, st.ref); ok && (want == nil || want(&d)) {
						found = &d
					}
				}
				st.n++
			}
		}
		if found != nil {
			out = append(out, *found)
		}
	}
	return out
}

// load reads st's page from its engine, as the plugin: a call made for no
// user, which core makes as the service account kigumi.yml binds to the
// plugin, else as the plugin itself.
func (m *merger) load(st *stream) {
	q := url.Values{"entity": {st.ref}, "limit": {strconv.Itoa(pageSize)}, "workflow": st.workflows, "params": st.params}
	if st.page != "" {
		q.Set("cursor", st.page)
	}
	st.loaded, st.runs, st.next = true, nil, ""
	ctx, cancel := context.WithTimeout(m.ctx, engineTimeout)
	defer cancel()
	ans, err := m.s.calls().Do(ctx, core.Request{Path: core.Path(engineCap, st.engine, "/runs?"+q.Encode()), MaxAnswer: maxRuns})
	if err != nil {
		m.fail(st, st.engine+" is unreachable")
		return
	}
	switch ans.Status {
	case http.StatusOK:
	case http.StatusNotFound:
		st.done = true // the engine knows no such entity, or the account may not read it
		return
	case http.StatusBadRequest:
		if st.page != "" {
			st.done, m.badCursor = true, true // a cursor of ours it does not take: not its failure
			return
		}
		m.fail(st, st.engine+" answered "+strconv.Itoa(ans.Status)+" "+http.StatusText(ans.Status))
		return
	case http.StatusForbidden:
		m.fail(st, "this plugin doesn't have permission to read "+st.engine+"'s runs of "+st.ref+": grant its service account, or the plugin, workflow.run.read")
		return
	default:
		m.fail(st, st.engine+" answered "+strconv.Itoa(ans.Status)+" "+http.StatusText(ans.Status))
		return
	}
	var page struct {
		Items      []run  `json:"items"`
		NextCursor string `json:"nextCursor"`
	}
	if err := ans.Decode(&page); err != nil {
		m.fail(st, st.engine+" answered malformed runs")
		return
	}
	st.runs, st.next = page.Items, page.NextCursor
	if st.n > len(st.runs) {
		st.n = len(st.runs)
	}
}

func (m *merger) fail(st *stream, why string) {
	slog.WarnContext(m.ctx, "cannot read deploy runs", "engine", st.engine, "entity", st.ref, "why", why)
	st.done = true
	m.failed = append(m.failed, why)
	m.down[st.engine] = true
}

// answerCache keeps answers for everyone who may see them, until a change
// to what one was made of drops it (drop), or it is older than the TTL
// the caller gives, which is shorter while no change can be heard.
type answerCache struct {
	mu sync.Mutex
	m  map[string]cached
	// gen counts drops, so an answer made while one happened, which may
	// predate it, is not kept.
	gen uint64
}

type cached struct {
	ans   *answer
	at    time.Time
	refs  []string // what it was made of
	about []string // the entities whose tabs show it
}

func (c *answerCache) get(key string, now time.Time, ttl time.Duration) (*answer, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.m[key]
	if ok && v.ans.partial {
		ttl = min(ttl, fallbackTTL)
	}
	if !ok || !now.Before(v.at.Add(ttl)) {
		return nil, false
	}
	return v.ans, true
}

// generation is the count of drops, taken before an answer is made.
func (c *answerCache) generation() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.gen
}

// put keeps ans, made of refs and shown on the tabs of about, unless a
// drop happened since gen.
func (c *answerCache) put(key string, ans *answer, at time.Time, refs, about []string, gen uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if gen != c.gen {
		return
	}
	if c.m == nil || len(c.m) >= maxAnswers {
		c.m = map[string]cached{} // a burst of entities starts it over
	}
	c.m[key] = cached{ans, at, refs, about}
}

// drop forgets the answers made of any of refs, and answers the entities
// whose tabs showed them.
func (c *answerCache) drop(refs ...string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gen++
	var about []string
	for k, v := range c.m {
		if slices.ContainsFunc(v.refs, func(r string) bool { return slices.Contains(refs, r) }) {
			delete(c.m, k)
			about = append(about, v.about...)
		}
	}
	slices.Sort(about)
	return slices.Compact(about)
}

func (c *answerCache) clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gen++
	c.m = nil
}
