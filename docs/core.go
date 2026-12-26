package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/core"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
)

const (
	sourceCapability = "docs-source.v1"
	maxAnswer        = 10 << 20 // a source's files are at most 8 MiB
	providersTTL     = 30 * time.Second
	// providersRetry is how soon providers that couldn't be asked are again.
	providersRetry = 3 * time.Second
)

// calls is the client of core and of other plugins' capabilities.
func (s *server) calls() *core.Client {
	return &core.Client{URL: s.core, Token: s.coreToken, HTTP: s.client}
}

// errorMessage is the message of an error answer, or its status.
func errorMessage(a *core.Answer) string {
	if e := (*core.Error)(nil); errors.As(a.Err(), &e) && e.Message != "" {
		return e.Message
	}
	return fmt.Sprintf("HTTP %d", a.Status)
}

func errorCode(a *core.Answer) string {
	if e := (*core.Error)(nil); errors.As(a.Err(), &e) {
		return e.Code
	}
	return ""
}

// ---- the catalog ----

// entity is the part of a catalog entity used here.
type entity struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Metadata   struct {
		Name        string            `json:"name"`
		Namespace   string            `json:"namespace"`
		Title       string            `json:"title"`
		Description string            `json:"description"`
		Labels      map[string]string `json:"labels"`
		Annotations map[string]string `json:"annotations"`
		Tags        []string          `json:"tags"`
	} `json:"metadata"`
	Spec      map[string]any `json:"spec"`
	Relations []struct {
		Type      string `json:"type"`
		TargetRef string `json:"targetRef"`
	} `json:"relations"`
}

// forMatch is e as an entity selector looks at it.
func (e *entity) forMatch() entitymatch.Entity {
	m := entitymatch.Entity{
		APIVersion: e.APIVersion, Kind: e.Kind, Namespace: e.Metadata.Namespace, Name: e.Metadata.Name,
		Type: e.spec("type"), Lifecycle: e.spec("lifecycle"), Tags: e.Metadata.Tags, Labels: e.Metadata.Labels,
		Annotations: e.Metadata.Annotations, Spec: e.Spec,
		Metadata: map[string]any{"name": e.Metadata.Name, "namespace": e.Metadata.Namespace, "title": e.Metadata.Title, "description": e.Metadata.Description},
	}
	for _, r := range e.Relations {
		m.Relations = append(m.Relations, entitymatch.Relation{Type: r.Type, Target: r.TargetRef})
	}
	return m
}

func (e *entity) ref() string {
	return entitymatch.KindRef(e.APIVersion, e.Kind) + ":" + e.Metadata.Namespace + "/" + e.Metadata.Name
}

func (e *entity) title() string {
	if e.Metadata.Title != "" {
		return e.Metadata.Title
	}
	return e.Metadata.Name
}

func (e *entity) spec(field string) string {
	v, _ := e.Spec[field].(string)
	return v
}

// related lists the targets of e's relations of type t.
func (e *entity) related(t string) []string {
	var out []string
	for _, r := range e.Relations {
		if r.Type == t {
			out = append(out, r.TargetRef)
		}
	}
	return out
}

// tabRefs are the entities whose docs e's Docs tab shows: e, and for an
// Instance what it is an instance of, whose docs are where it runs too.
func (e *entity) tabRefs() []string {
	return append([]string{e.ref()}, e.related("instanceOf")...)
}

// documentsAny is whether doc d documents one of refs.
func (d *entity) documentsAny(refs []string) bool {
	return slices.ContainsFunc(d.related("documents"), func(t string) bool { return slices.Contains(refs, t) })
}

var errNotFound = errors.New("not found")

// getEntity reads an entity as the user. errNotFound covers entities the
// user may not read, which the catalog answers as missing.
func (s *server) getEntity(ctx context.Context, identity, kind, ns, name string) (*entity, error) {
	var e entity
	err := s.calls().JSON(ctx, core.Request{
		Path:     core.Path("catalog.v1", "", "/entities/"+url.PathEscape(strings.ToLower(kind))+"/"+url.PathEscape(ns)+"/"+url.PathEscape(name)),
		Identity: identity,
	}, &e)
	switch {
	case errors.Is(err, core.ErrNotFound), errors.Is(err, core.ErrForbidden):
		return nil, errNotFound
	case err != nil:
		return nil, fmt.Errorf("reading the catalog: %w", err)
	}
	return &e, nil
}

// listDocs lists the Documentation entities the user may read.
func (s *server) listDocs(ctx context.Context, identity string) ([]*entity, error) {
	docs, _, err := s.listAllDocs(ctx, identity)
	return docs, err
}

// listAllDocs lists them too, and whether the catalog's answer was
// complete: only then is a doc not listed gone.
func (s *server) listAllDocs(ctx context.Context, identity string) ([]*entity, bool, error) {
	cat := &catalog.Client{Core: s.core, Token: s.coreToken, HTTP: s.client}
	docs := []*entity{}
	var bad error
	complete, err := cat.List(ctx, catalog.Query{Kind: docKind}, identity, func(b json.RawMessage) {
		e := &entity{}
		if err := json.Unmarshal(b, e); err != nil {
			bad = err
			return
		}
		docs = append(docs, e)
	})
	switch {
	case err != nil:
		return nil, false, err
	case bad != nil:
		return nil, false, bad
	}
	return docs, complete, nil
}

// ---- providers ----

// providers is what core says provides docs-source.v1 and catalog.v1.
type providers struct {
	at       time.Time
	byScheme map[string]string // scheme → docs-source.v1 provider
	catalog  string            // the catalog's mount
	diagrams map[string]string // language → diagram.v1 provider
	// asked is what each provider last answered it handles, by capability
	// and name, so one that is down keeps its links and diagrams.
	asked map[string][]string
	// down are the docs sources that never told what they handle.
	down []string
	// partial is set when something could not be asked: asked again soon.
	partial bool
}

type providerCache struct {
	mu  sync.Mutex
	cur *providers
}

// providers answers the current providers, asking core again after a while
// or when fresh is set (a scheme nobody handled).
func (s *server) providers(ctx context.Context, fresh bool) (*providers, error) {
	s.provs.mu.Lock()
	defer s.provs.mu.Unlock()
	last := s.provs.cur
	if last != nil {
		age := time.Since(last.at)
		if age < providersRetry && (last.partial || !fresh) || !last.partial && !fresh && age < providersTTL {
			return last, nil
		}
	}
	p := &providers{at: time.Now(), byScheme: map[string]string{}, asked: map[string][]string{}}
	ps, err := s.calls().Providers(ctx, sourceCapability, "")
	if err != nil {
		return nil, fmt.Errorf("the docs sources couldn't be listed: %w", err)
	}
	for _, it := range ps {
		schemes, ok := s.handles(ctx, p, last, sourceCapability, it, "/info", func(a *core.Answer) ([]string, error) {
			var info struct {
				Schemes []string `json:"schemes"`
			}
			err := a.Decode(&info)
			return info.Schemes, err
		})
		if !ok {
			p.down = append(p.down, it.Label())
		}
		for _, sch := range schemes {
			if _, taken := p.byScheme[sch]; !taken { // the first in kigumi.yml wins
				p.byScheme[sch] = it.Name
			}
		}
	}
	if cs, err := s.calls().Providers(ctx, "catalog.v1", ""); err == nil && len(cs) > 0 {
		p.catalog = cs[0].Mount
	} else if err != nil {
		p.partial = true
		if last != nil {
			p.catalog = last.catalog
		}
	}
	p.diagrams = s.diagramLanguages(ctx, p, last)
	s.provs.cur = p
	return p, nil
}

// handles is what provider it answers at path that it handles, or, when it
// can't be asked now, what it answered last; ok is false when that isn't
// known either.
func (s *server) handles(ctx context.Context, p, last *providers, capability string, it core.Provider, path string, read func(*core.Answer) ([]string, error)) (what []string, ok bool) {
	key := capability + "@" + it.Name
	if it.Ready() {
		a, err := s.calls().Do(ctx, core.Request{Path: core.Path(capability, it.Name, path)})
		if err == nil {
			what, err = read(a)
		}
		if err == nil {
			p.asked[key] = what
			return what, true
		}
		slog.WarnContext(ctx, "cannot ask what a provider handles", "capability", capability, "provider", it.Name, "err", err)
	}
	p.partial = true
	if last != nil {
		what, ok = last.asked[key]
	}
	if ok {
		p.asked[key] = what
	}
	return what, ok
}

// sourceError is a docs source's answer other than 200, for the page.
type sourceError struct {
	code    int
	errCode string
	msg     string
}

func (e *sourceError) Error() string { return e.msg }

// errSourceDown is the code of a source that is down, rather than none
// handling a link.
const errSourceDown = "source_unavailable"

// sourceFor answers the docs-source.v1 provider of source, by its scheme.
func (s *server) sourceFor(ctx context.Context, source string) (string, error) {
	scheme, _, ok := strings.Cut(source, ":")
	if !ok || source == "" {
		return "", &sourceError{http.StatusUnprocessableEntity, "bad_source", "spec.source is missing or has no scheme, such as fs: or git:"}
	}
	var down []string
	for _, fresh := range []bool{false, true} {
		p, err := s.providers(ctx, fresh)
		if err != nil {
			return "", err
		}
		if name := p.byScheme[scheme]; name != "" {
			return name, nil
		}
		down = p.down
	}
	if len(down) > 0 {
		// One of them may be the one that handles it.
		return "", &sourceError{http.StatusServiceUnavailable, errSourceDown, "Documentation source " + strings.Join(down, ", ") + " is unavailable right now"}
	}
	return "", &sourceError{http.StatusUnprocessableEntity, "bad_source", "no docs source handles " + scheme + ": links"}
}

// tree is a source's answer for one spec.source.
type tree struct {
	Revision  string     `json:"revision"`
	Files     []treeFile `json:"files"`
	Truncated bool       `json:"truncated"`
	EditURL   string     `json:"editUrl"` // a pattern with {path}; "" when the source has none
}

// fetchTree reads source's tree; etag is the last answer's, so an unchanged
// tree comes back as nil and the same etag.
func (s *server) fetchTree(ctx context.Context, provider, source, etag string) (t *tree, newETag string, changed bool, err error) {
	start := time.Now()
	defer func() { s.metrics.asked(ctx, provider, "tree", start, err == nil && !changed, err) }()
	hdr := http.Header{}
	if etag != "" {
		hdr.Set("If-None-Match", etag)
	}
	c, err := s.calls().Do(ctx, core.Request{Path: core.Path(sourceCapability, provider, "/tree?source="+url.QueryEscape(source)), Header: hdr, MaxAnswer: maxAnswer})
	if err != nil {
		return nil, "", false, err
	}
	switch c.Status {
	case http.StatusNotModified:
		return nil, etag, false, nil
	case http.StatusOK:
	default:
		return nil, "", false, &sourceError{c.Status, errorCode(c), errorMessage(c)}
	}
	t = &tree{}
	if err := c.Decode(t); err != nil {
		return nil, "", false, err
	}
	return t, c.Header.Get("ETag"), true, nil
}

// fetchFile reads a file of source.
func (s *server) fetchFile(ctx context.Context, provider, source, p string) (c *core.Answer, err error) {
	start := time.Now()
	defer func() { s.metrics.asked(ctx, provider, "file", start, false, err) }()
	c, err = s.calls().Do(ctx, core.Request{Path: core.Path(sourceCapability, provider, "/file?source="+url.QueryEscape(source)+"&path="+url.QueryEscape(p)), MaxAnswer: maxAnswer})
	if err != nil {
		return nil, err
	}
	if c.Status != http.StatusOK {
		return nil, &sourceError{c.Status, errorCode(c), errorMessage(c)}
	}
	return c, nil
}
