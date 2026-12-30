// Package catalog lists entities from the catalog.v1 provider, through
// core, caches what a plugin acts on, and reads an entity for a permission
// check about a person (Read). The catalog may answer before
// every source has (catalog.v1 complete false), leaving out what those
// sources hold, such as while a git source still clones: a plugin that
// acts on an entity being absent, such as falling back to defaults or
// denying, must not take such an answer as the truth. List reports
// whether an answer is complete; Cache keeps the last complete one.
package catalog

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/core"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/glob"
)

const (
	listPath    = "/_kigumi/cap/catalog.v1/entities"
	queryPath   = listPath + "/query"
	pageSize    = 1000 // the most catalog.v1 lists at once
	maxPages    = 100
	maxResponse = 64 << 20
	// DefaultRetry is how soon a Cache asks again after a failure or an
	// incomplete answer, unless it says otherwise.
	DefaultRetry = 5 * time.Second
	// staleWait is how long a Cache that has an answer waits for a newer
	// one, and fetchTimeout how long a read of the catalog may take.
	staleWait    = time.Second
	fetchTimeout = time.Minute
)

// Client lists catalog.v1 entities at Core with the plugin's Token.
type Client struct {
	Core  string       // KIGUMI_CORE without a trailing slash
	Token string       // KIGUMI_TOKEN
	HTTP  *http.Client // nil = a client like http.DefaultClient that sends the trace on to core
}

// ErrNoCatalog is core saying no catalog.v1 provider is installed. Whether
// that is no entities or a misconfiguration is the caller's to say.
var ErrNoCatalog = errors.New("catalog.v1: no catalog is installed")

// Query is what List lists: every entity of Kind, in Namespace when set.
type Query struct {
	Kind      string
	Namespace string
}

// Error is an answer from core other than 200, with its error code. It is
// the kinds of failure core.Error is, such as core.ErrUnavailable.
type Error struct {
	Status int
	Code   string
}

func (e *Error) Error() string { return fmt.Sprintf("catalog.v1: status %d %s", e.Status, e.Code) }

// Is tells which kind of failure it is.
func (e *Error) Is(target error) bool {
	return (&core.Error{Status: e.Status, Code: e.Code}).Is(target)
}

// List calls each with every entity q names, as the plugin or, with
// identity (an X-Kigumi-Identity token, sent on unchanged), as that
// person, so they get only those they may read. complete reports whether
// the catalog had read every source for every page. A catalog that does
// not load the kind has none, completely; no catalog installed is
// ErrNoCatalog.
func (c *Client) List(ctx context.Context, q Query, identity string, each func(json.RawMessage)) (complete bool, err error) {
	if c.Core == "" {
		return false, errors.New("catalog.v1: core's address is not known")
	}
	complete = true
	for page, offset := 0, 0; ; page++ {
		if page == maxPages {
			return false, fmt.Errorf("catalog.v1: more than %d %s entities", maxPages*pageSize, q.Kind)
		}
		v := url.Values{"kind": {q.Kind}, "limit": {strconv.Itoa(pageSize)}, "offset": {strconv.Itoa(offset)}}
		if q.Namespace != "" {
			v.Set("namespace", q.Namespace)
		}
		var ans struct {
			Items    []json.RawMessage `json:"items"`
			Total    int               `json:"total"`
			Complete bool              `json:"complete"`
		}
		if err := c.get(ctx, listPath+"?"+v.Encode(), identity, &ans); err != nil {
			var e *Error
			switch {
			case errors.As(err, &e) && e.Status == http.StatusBadRequest:
				return true, nil // the catalog does not load the kind
			case errors.As(err, &e) && e.Code == "capability_not_found":
				return false, ErrNoCatalog
			}
			return false, err
		}
		complete = complete && ans.Complete
		for _, it := range ans.Items {
			each(it)
		}
		offset += len(ans.Items)
		if len(ans.Items) == 0 || offset >= ans.Total {
			return complete, nil
		}
	}
}

// Select is what QueryEntities asks: the entities Selector picks that Q
// finds, a page of at most Limit (1 to 100; the catalog's default, 20, when
// 0), after Cursor, the NextCursor of the page before for the same selector,
// Q and Starred. Starred lists the person's starred entities first, each
// item marked "starred": true. Discover also answers the entities the person
// may only find, with only what finding shows, each marked "limited": true
// (Limited): for a caller that names what is picked and shows no more. Rows
// gives each item its "row", the picker.v1 suggestion the catalog's entity
// picker shows for it.
type Select struct {
	Selector entitymatch.Match
	Q        string
	Limit    int
	Cursor   string
	Starred  bool
	Discover bool
	Rows     bool
}

// Limited says a QueryEntities item is one the person may only find: never
// show more of it than it says, and read it in full (ReadFull) only for a
// permission check.
func Limited(item json.RawMessage) bool {
	var v struct {
		Limited bool `json:"limited"`
	}
	return json.Unmarshal(item, &v) == nil && v.Limited
}

// Page is a page of entities, as the user the query was made for may read
// them, best first. NextCursor is empty on the last page. Complete is as
// for List.
type Page struct {
	Items      []json.RawMessage
	NextCursor string
	Complete   bool
}

// QueryEntities asks the catalog (queryEntities) for the entities in.Selector
// picks, as the person identity is: the catalog applies the whole selector
// itself, including what an entity's JSON does not say (its tier, its
// problems) and the person (me, my-groups), and answers only what they may
// read. A selector the catalog refuses is an *Error with status 400; no
// catalog installed is ErrNoCatalog.
func (c *Client) QueryEntities(ctx context.Context, identity string, in Select) (*Page, error) {
	if identity == "" {
		return nil, errors.New("catalog.v1: QueryEntities is for a person; give their identity")
	}
	return c.query(ctx, identity, in)
}

// QueryAsPlugin is QueryEntities as the plugin, for no person: the catalog
// applies the selector to every entity in full, whoever may read it. It is
// for selectors those who run kigumi wrote, such as a plugin's config,
// which say what the plugin does with an entity and must not depend on who
// looks; never answer what it finds to a person, and never apply a
// person's selector with it. me and my-groups select nothing.
func (c *Client) QueryAsPlugin(ctx context.Context, in Select) (*Page, error) {
	return c.query(ctx, "", in)
}

// Selects says m takes the entity e is, as the catalog applies m to the
// whole entity, for a selector those who run kigumi wrote, such as a
// plugin's entityTab.match, by which the catalog shows a tab. What e says
// answers most; for what only the catalog knows, an entity's tier, its
// problems and what it is inside (within), the catalog is asked as the
// plugin (QueryAsPlugin), so the answer never depends on who looks and is
// the catalog's own. me and my-groups select nothing, with no person to ask
// for. Never use it for a person's selector: QueryEntities applies those as
// the person sees entities.
func (c *Client) Selects(ctx context.Context, m entitymatch.Match, e entitymatch.Entity) (bool, error) {
	if a := m.Asks(); a == "" || a == "user" {
		return m.Matches(e), nil
	}
	ns := cmp.Or(e.Namespace, "default")
	var ok bool
	if m.Namespaces, ok = pin(m.Namespaces, ns); !ok {
		return false, nil
	}
	if m.Names, ok = pin(m.Names, e.Name); !ok {
		return false, nil
	}
	page, err := c.QueryAsPlugin(ctx, Select{Selector: m, Limit: maxSelects})
	if err != nil {
		return false, err
	}
	kind := strings.ToLower(entitymatch.KindRef(e.APIVersion, e.Kind))
	for _, item := range page.Items {
		f, err := entitymatch.FromJSON(item)
		if err == nil && strings.ToLower(entitymatch.KindRef(f.APIVersion, f.Kind)) == kind && cmp.Or(f.Namespace, "default") == ns && f.Name == e.Name {
			return true, nil
		}
	}
	return false, nil
}

// maxSelects is how many entities of one namespace and name Selects asks
// for, the most catalog.v1 answers at once: at most one in each kind.
const maxSelects = 100

// pin narrows patterns, a selector's list, to v alone, when one of them
// takes it.
func pin(patterns []string, v string) ([]string, bool) {
	if len(patterns) == 0 || slices.ContainsFunc(patterns, func(p string) bool { return glob.Match(p, v) }) {
		return []string{v}, true
	}
	return nil, false
}

func (c *Client) query(ctx context.Context, identity string, in Select) (*Page, error) {
	if c.Core == "" {
		return nil, errors.New("catalog.v1: core's address is not known")
	}
	body := map[string]any{"selector": in.Selector}
	if in.Q != "" {
		body["q"] = in.Q
	}
	if in.Limit > 0 {
		body["limit"] = in.Limit
	}
	if in.Cursor != "" {
		body["cursor"] = in.Cursor
	}
	if in.Discover {
		body["discover"] = true
	}
	if in.Rows {
		body["rows"] = true
	}
	if in.Starred {
		body["starred"] = true
	}
	var ans struct {
		Items      []json.RawMessage `json:"items"`
		NextCursor string            `json:"nextCursor"`
		Complete   bool              `json:"complete"`
	}
	if err := c.do(ctx, http.MethodPost, queryPath, identity, body, &ans); err != nil {
		if e := (*Error)(nil); errors.As(err, &e) && e.Code == "capability_not_found" {
			return nil, ErrNoCatalog
		}
		return nil, err
	}
	return &Page{ans.Items, ans.NextCursor, ans.Complete}, nil
}

// ErrNotFound is an entity the person may not read, or that is not there,
// which is the same to them.
var ErrNotFound = errors.New("catalog.v1: no such entity")

// ErrIncomplete is a full read of an entity that refers to entities the
// plugin may not read: the catalog refuses rather than answer less, which a
// permission check could wrongly pass on. Grant the plugin (or its service
// account) catalog.entity.read on what the entity refers to.
var ErrIncomplete = errors.New("catalog.v1: the plugin may not read everything the entity refers to, so it cannot be read in full")

// Entity is one entity, read for a permission check about a person.
type Entity struct {
	// AsUser is the entity as the person reads it: the closed catalog
	// leaves out refs to entities they may not read, such as an
	// spec.environment. Show them this, and fill their values from it.
	AsUser json.RawMessage
	// Full is the entity as the catalog has it, for the plugin's own use,
	// such as telling whose a deployment is. Never show it to them or put
	// it in what they can read, such as a run's params. A permission check
	// needs none: name the entity by ref (authz.Resource, authz.Entity) and
	// the permission provider reads it in full.
	Full json.RawMessage
}

// Read reads the entity ref names (kind:namespace/name, a full ref) for
// the person identity is: first as them, so one they may not read is
// ErrNotFound, then as the plugin, in full (ReadFull), which needs the
// plugin to read what the entity refers to. For a permission check alone,
// ReadAs is enough.
func (c *Client) Read(ctx context.Context, ref, identity string) (*Entity, error) {
	var out Entity
	var err error
	if out.AsUser, err = c.ReadAs(ctx, ref, identity); err != nil {
		return nil, err
	}
	// Gone between the two reads is gone.
	if out.Full, err = c.ReadFull(ctx, ref); err != nil {
		return nil, err
	}
	return &out, nil
}

// ReadAs reads the entity ref names (kind:namespace/name, a full ref) as the
// person identity is: ErrNotFound for one they may not read. Enough
// for a permission check about it, which names it by ref: the permission
// provider reads it in full itself.
func (c *Client) ReadAs(ctx context.Context, ref, identity string) (json.RawMessage, error) {
	if c.Core == "" {
		return nil, errors.New("catalog.v1: core's address is not known")
	}
	if identity == "" {
		return nil, errors.New("catalog.v1: ReadAs is for a person; give their identity")
	}
	kind, rest, ok := strings.Cut(ref, ":")
	ns, name, ok2 := strings.Cut(rest, "/")
	if !ok || !ok2 || kind == "" || ns == "" || name == "" {
		return nil, ErrNotFound
	}
	var out json.RawMessage
	err := c.get(ctx, listPath+"/"+url.PathEscape(kind)+"/"+url.PathEscape(ns)+"/"+url.PathEscape(name), identity, &out)
	if errors.Is(err, core.ErrNotInstalled) {
		return nil, ErrNoCatalog // not "no such entity": nobody looked
	}
	if e := (*Error)(nil); errors.As(err, &e) && (e.Status == http.StatusNotFound || e.Status == http.StatusForbidden) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ReadAsPlugin reads the entity ref names (kind:namespace/name, a full ref)
// as the plugin sees it: what it is granted, with refs to entities it may
// not read left out, as a person's read leaves them out. For the plugin's
// own use; ErrNotFound for one it may not read or that is not there.
func (c *Client) ReadAsPlugin(ctx context.Context, ref string) (json.RawMessage, error) {
	if c.Core == "" {
		return nil, errors.New("catalog.v1: core's address is not known")
	}
	kind, rest, ok := strings.Cut(ref, ":")
	ns, name, ok2 := strings.Cut(rest, "/")
	if !ok || !ok2 || kind == "" || ns == "" || name == "" {
		return nil, ErrNotFound
	}
	var out json.RawMessage
	err := c.get(ctx, listPath+"/"+url.PathEscape(kind)+"/"+url.PathEscape(ns)+"/"+url.PathEscape(name), "", &out)
	if errors.Is(err, core.ErrNotInstalled) {
		return nil, ErrNoCatalog // not "no such entity": nobody looked
	}
	if e := (*Error)(nil); errors.As(err, &e) && (e.Status == http.StatusNotFound || e.Status == http.StatusForbidden) {
		return nil, ErrNotFound
	}
	return out, err
}

// ReadFull reads the entity ref names (kind:namespace/name, a full ref) as
// the plugin, in full, without asking whether any person may read it: for a
// permission check about an entity the person has already been shown, such as
// a row of a picker. ErrNotFound for one that is not there, or that the
// plugin may not read; ErrIncomplete for one that refers to entities the
// plugin may not read, as the catalog never answers it less those.
func (c *Client) ReadFull(ctx context.Context, ref string) (json.RawMessage, error) {
	if c.Core == "" {
		return nil, errors.New("catalog.v1: core's address is not known")
	}
	kind, rest, ok := strings.Cut(ref, ":")
	ns, name, ok2 := strings.Cut(rest, "/")
	if !ok || !ok2 || kind == "" || ns == "" || name == "" {
		return nil, ErrNotFound
	}
	var full json.RawMessage
	err := c.get(ctx, listPath+"/"+url.PathEscape(kind)+"/"+url.PathEscape(ns)+"/"+url.PathEscape(name)+"?full=true", "", &full)
	switch e := (*Error)(nil); {
	case errors.Is(err, core.ErrNotInstalled):
		return nil, ErrNoCatalog
	case errors.As(err, &e) && e.Status == http.StatusNotFound:
		return nil, ErrNotFound
	case errors.As(err, &e) && e.Status == http.StatusForbidden && e.Code == "incomplete":
		return nil, ErrIncomplete
	}
	return full, err
}

func (c *Client) get(ctx context.Context, path, identity string, v any) error {
	return c.do(ctx, http.MethodGet, path, identity, nil, v)
}

// do calls core, with body as JSON when it is not nil, and decodes the
// answer into v.
func (c *Client) do(ctx context.Context, method, path, identity string, body any, v any) error {
	err := c.calls().JSON(ctx, core.Request{Method: method, Path: path, Identity: identity, Body: body, MaxAnswer: maxResponse, Repeatable: true}, v)
	return asError(err)
}

func (c *Client) calls() *core.Client {
	return &core.Client{URL: c.Core, Token: c.Token, HTTP: c.HTTP}
}

// asError is err with an answer that is no success as an *Error.
func asError(err error) error {
	if e := (*core.Error)(nil); errors.As(err, &e) {
		return &Error{e.Status, e.Code}
	}
	return err
}

// Cache holds what a plugin last read from the catalog and reads it again
// after TTL. An incomplete answer replaces only another incomplete one, as
// the best known, and is asked again after Retry; a complete answer stays
// until another complete one replaces it, so a catalog that restarts and
// answers before its sources do takes nothing away. When the catalog
// cannot be asked, the last answer stays.
type Cache[T any] struct {
	What  string        // what it holds, for the log, such as "notification policies"
	TTL   time.Duration // how long a complete answer is used before asking again
	Retry time.Duration // 0 = DefaultRetry
	// Fetch reads it, and reports whether the catalog's answer was
	// complete, as List does.
	Fetch func(context.Context) (T, bool, error)
	Now   func() time.Time // nil = time.Now

	mu       sync.Mutex
	val      T
	read     bool // asked at least once since Forget
	complete bool // val is a complete answer
	next     time.Time
	flight   *flight     // the read under way; nil = none
	began    time.Time   // when it began
	stale    atomic.Bool // Invalidate was called: read again at the next Load
}

// Load answers what the catalog has, reading it again first when due,
// and whether that answer is complete: only then is something absent
// from it absent from the catalog.
//
// One read serves every Load that waits for it. Load waits for it only
// briefly (staleWait) when the cache has a complete answer already: a slow
// catalog then costs a page the newest data, not its time. Else it waits
// until ctx is done.
func (c *Cache[T]) Load(ctx context.Context) (T, bool) {
	now := c.clock()
	for {
		c.mu.Lock()
		if c.read && now.Before(c.next) && !c.stale.Load() {
			defer c.mu.Unlock()
			return c.val, c.complete
		}
		f, mine := c.flight, c.flight == nil
		if mine {
			f = &flight{done: make(chan struct{})}
			c.flight, c.began = f, time.Now()
			c.stale.Store(false)
			// The read outlives a request that leaves: others wait for it.
			go c.fetch(context.WithoutCancel(ctx), f)
		}
		var enough <-chan time.Time
		if c.complete {
			enough = time.After(staleWait - time.Since(c.began))
		}
		c.mu.Unlock()
		waited := false
		select {
		case <-f.done:
			waited = true
		case <-enough:
		case <-ctx.Done():
		}
		// A read that was under way before may be older than an Invalidate
		// since, and one Forget dropped answers nothing: then it is read
		// again, never taken for an empty catalog.
		c.mu.Lock()
		if !waited && (c.complete || ctx.Err() != nil) || waited && mine && !f.dropped {
			defer c.mu.Unlock()
			return c.val, c.complete
		}
		c.mu.Unlock()
	}
}

// flight is one read of the catalog that several Loads wait for.
type flight struct {
	done    chan struct{} // closed when it is in
	dropped bool          // Forget was called meanwhile: its answer isn't kept
}

func (c *Cache[T]) clock() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// fetch reads the catalog for the Loads waiting on flight.
func (c *Cache[T]) fetch(ctx context.Context, f *flight) {
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	v, complete, err := c.Fetch(ctx)
	now := c.clock() // from when it is in, so a slow read isn't due again at once
	c.mu.Lock()
	defer c.mu.Unlock()
	defer close(f.done)
	if c.flight != f {
		f.dropped = true
		return
	}
	c.flight = nil
	retry := c.Retry
	if retry == 0 {
		retry = DefaultRetry
	}
	c.next = now.Add(retry)
	switch {
	case err != nil && !c.complete:
		slog.Warn("cannot read "+c.What+" from the catalog; going without them until it answers", "err", err)
	case err != nil:
		slog.Warn("cannot read "+c.What+" from the catalog; keeping the last ones", "err", err)
	case complete:
		c.val, c.complete, c.next = v, true, now.Add(c.TTL)
	case !c.complete:
		c.val = v
	default:
		slog.Warn("the catalog has not read every source again yet; keeping the last " + c.What)
	}
	c.read = true
}

// Forget drops what the cache holds, so the next Load reads afresh.
func (c *Cache[T]) Forget() {
	c.mu.Lock()
	defer c.mu.Unlock()
	var zero T
	c.val, c.read, c.complete, c.flight = zero, false, false, nil
}

// Hierarchy is the catalog's hierarchy, as listAncestors answers it.
type Hierarchy struct {
	// Ancestors are, by the lower-case ref of every entity inside another
	// or with another inside it, the refs of what it is inside at any
	// depth, nearest first; empty for one inside nothing.
	Ancestors map[string][]string
	// Complete says the catalog had read every source, so an entity not
	// in Ancestors is inside nothing.
	Complete bool
	ETag     string
}

// ancestorsPath is listAncestors.
const ancestorsPath = "/_kigumi/cap/catalog.v1/ancestors"

// Hierarchy reads listAncestors as the plugin, for no person: the whole
// hierarchy. Given the last answer, it asks with its ETag and answers last
// again while the catalog says it is unchanged. No catalog installed, or
// one older than listAncestors, is ErrNoCatalog.
func (c *Client) Hierarchy(ctx context.Context, last *Hierarchy) (*Hierarchy, error) {
	if c.Core == "" {
		return nil, errors.New("catalog.v1: core's address is not known")
	}
	hdr := http.Header{}
	if last != nil && last.ETag != "" {
		hdr.Set("If-None-Match", last.ETag)
	}
	resp, err := c.calls().Do(ctx, core.Request{Path: ancestorsPath, Header: hdr, MaxAnswer: maxHierarchy})
	if err != nil {
		return nil, err
	}
	switch resp.Status {
	case http.StatusNotModified:
		if last != nil {
			return last, nil
		}
		return nil, errors.New("catalog.v1: listAncestors said unchanged, but nothing was asked")
	case http.StatusNotFound:
		return nil, ErrNoCatalog
	case http.StatusOK:
	default:
		return nil, asError(resp.Err())
	}
	var ans struct {
		Items []struct {
			Ref       string   `json:"ref"`
			Ancestors []string `json:"ancestors"`
		} `json:"items"`
		Complete bool `json:"complete"`
	}
	if err := resp.Decode(&ans); err != nil {
		return nil, fmt.Errorf("catalog.v1: listAncestors: %w", err)
	}
	h := &Hierarchy{Ancestors: make(map[string][]string, len(ans.Items)), Complete: ans.Complete, ETag: resp.Header.Get("ETag")}
	for _, it := range ans.Items {
		h.Ancestors[strings.ToLower(it.Ref)] = it.Ancestors
	}
	return h, nil
}

// Outline is every entity of some kinds in short, as listOutline answers
// it: what it takes to name, count and group them.
type Outline struct {
	Items []OutlineItem `json:"items"`
	// Complete says the catalog had read every source, so none is missing.
	Complete bool `json:"complete"`
	// ETag names the answer, for the next Outline.
	ETag string `json:"-"`
}

// OutlineItem is an entity of an Outline. Refs are full, in lower case.
type OutlineItem struct {
	Ref       string   `json:"ref"`
	Title     string   `json:"title"`
	Owner     string   `json:"owner"`
	Ancestors []string `json:"ancestors"` // nearest first
}

// Outline lists every entity of kinds in short, as the plugin or, with
// identity (an X-Kigumi-Identity token, sent on unchanged), as that person:
// only what they may read, without the owners and ancestors they may not.
// Given an earlier answer, it asks with its ETag and answers last again when
// this one is the same. last may be another person's: the catalog says so
// only when this person's own answer is no different.
func (c *Client) Outline(ctx context.Context, identity string, last *Outline, kinds ...string) (*Outline, error) {
	if c.Core == "" {
		return nil, errors.New("catalog.v1: core's address is not known")
	}
	hdr := http.Header{}
	if last != nil && last.ETag != "" {
		hdr.Set("If-None-Match", last.ETag)
	}
	resp, err := c.calls().Do(ctx, core.Request{Path: outlinePath + "?" + url.Values{"kind": kinds}.Encode(), Identity: identity, Header: hdr, MaxAnswer: maxHierarchy})
	if err != nil {
		return nil, err
	}
	switch resp.Status {
	case http.StatusOK:
	case http.StatusNotModified:
		if hdr.Get("If-None-Match") != "" {
			return last, nil
		}
		return nil, errors.New("catalog.v1: listOutline said unchanged, but nothing was asked")
	default:
		return nil, asError(resp.Err())
	}
	out := &Outline{ETag: resp.Header.Get("ETag")}
	if err := resp.Decode(out); err != nil {
		return nil, fmt.Errorf("catalog.v1: listOutline: %w", err)
	}
	return out, nil
}

// outlinePath is listOutline.
const outlinePath = "/_kigumi/cap/catalog.v1/outline"

// maxHierarchy bounds a listAncestors or listOutline answer: a catalog of a few hundred
// thousand entities, each some levels deep.
const maxHierarchy = 256 << 20

// Of is what the entity the full ref names is inside, for celx's within:
// nil for one inside nothing; an error while it cannot be told, as h is
// nil (the hierarchy is unavailable) or, for an entity not in it, the
// catalog had not read every source.
func (h *Hierarchy) Of(ref string) ([]string, error) {
	if h == nil {
		return nil, errors.New("the catalog's hierarchy is unavailable")
	}
	as, ok := h.Ancestors[strings.ToLower(ref)]
	if !ok && !h.Complete {
		return nil, errors.New("the catalog has not read every source yet")
	}
	return as, nil
}
