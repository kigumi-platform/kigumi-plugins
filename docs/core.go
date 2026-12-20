package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
)

const (
	maxAnswer    = 10 << 20 // a source's files are at most 8 MiB
	providersTTL = 30 * time.Second
)

// call is an answer from core.
type call struct {
	code   int
	header http.Header
	body   []byte
}

// coreCall calls core, for the user when identity is set and as the plugin
// itself otherwise.
func (s *server) coreCall(ctx context.Context, identity, path string, hdr ...string) (*call, error) {
	if s.core == "" {
		return nil, errors.New("core's address is not known")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.core+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+s.coreToken)
	if identity != "" {
		req.Header.Set("X-Kigumi-Identity", identity)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
	if err != nil {
		return nil, err
	}
	return &call{resp.StatusCode, resp.Header, body}, nil
}

// errorMessage is the message of an error answer, or its status.
func (c *call) errorMessage() string {
	var e struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(c.body, &e) == nil && e.Error.Message != "" {
		return e.Error.Message
	}
	return fmt.Sprintf("HTTP %d", c.code)
}

func (c *call) errorCode() string {
	var e struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	json.Unmarshal(c.body, &e)
	return e.Error.Code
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
	c, err := s.coreCall(ctx, identity, "/_kigumi/cap/catalog.v1/entities/"+url.PathEscape(strings.ToLower(kind))+"/"+url.PathEscape(ns)+"/"+url.PathEscape(name))
	if err != nil {
		return nil, err
	}
	switch c.code {
	case http.StatusOK:
	case http.StatusNotFound, http.StatusForbidden:
		return nil, errNotFound
	default:
		return nil, fmt.Errorf("the catalog answered %s", c.errorMessage())
	}
	var e entity
	if err := json.Unmarshal(c.body, &e); err != nil {
		return nil, err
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
}

type providerList struct {
	Items []struct {
		Name   string `json:"name"`
		Status string `json:"status"`
		Mount  string `json:"mount"`
	} `json:"items"`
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
	if p := s.provs.cur; p != nil && !fresh && time.Since(p.at) < providersTTL {
		return p, nil
	}
	p := &providers{at: time.Now(), byScheme: map[string]string{}}
	var sources providerList
	c, err := s.coreCall(ctx, "", "/_kigumi/providers/docs-source.v1")
	if err == nil && c.code != http.StatusOK {
		err = fmt.Errorf("core answered %s", c.errorMessage())
	}
	if err == nil {
		err = json.Unmarshal(c.body, &sources)
	}
	if err != nil {
		return nil, fmt.Errorf("the docs sources couldn't be listed: %w", err)
	}
	for _, it := range sources.Items {
		if it.Status != "ready" {
			continue
		}
		c, err := s.coreCall(ctx, "", "/_kigumi/cap/docs-source.v1@"+url.PathEscape(it.Name)+"/info")
		if err != nil || c.code != http.StatusOK {
			continue
		}
		var info struct {
			Schemes []string `json:"schemes"`
		}
		if json.Unmarshal(c.body, &info) != nil {
			continue
		}
		for _, sch := range info.Schemes {
			if _, taken := p.byScheme[sch]; !taken { // the first in kigumi.yml wins
				p.byScheme[sch] = it.Name
			}
		}
	}
	var catalogs providerList
	if c, err := s.coreCall(ctx, "", "/_kigumi/providers/catalog.v1"); err == nil && c.code == http.StatusOK && json.Unmarshal(c.body, &catalogs) == nil && len(catalogs.Items) > 0 {
		p.catalog = catalogs.Items[0].Mount
	}
	p.diagrams = s.diagramLanguages(ctx)
	s.provs.cur = p
	return p, nil
}

// sourceError is a docs source's answer other than 200, for the page.
type sourceError struct {
	code    int
	errCode string
	msg     string
}

func (e *sourceError) Error() string { return e.msg }

// sourceFor answers the docs-source.v1 provider of source, by its scheme.
func (s *server) sourceFor(ctx context.Context, source string) (string, error) {
	scheme, _, ok := strings.Cut(source, ":")
	if !ok || source == "" {
		return "", &sourceError{http.StatusUnprocessableEntity, "bad_source", "spec.source is missing or has no scheme, such as fs: or git:"}
	}
	for _, fresh := range []bool{false, true} {
		p, err := s.providers(ctx, fresh)
		if err != nil {
			return "", err
		}
		if name := p.byScheme[scheme]; name != "" {
			return name, nil
		}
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
	var hdr []string
	if etag != "" {
		hdr = []string{"If-None-Match", etag}
	}
	c, err := s.coreCall(ctx, "", "/_kigumi/cap/docs-source.v1@"+url.PathEscape(provider)+"/tree?source="+url.QueryEscape(source), hdr...)
	if err != nil {
		return nil, "", false, err
	}
	switch c.code {
	case http.StatusNotModified:
		return nil, etag, false, nil
	case http.StatusOK:
	default:
		return nil, "", false, &sourceError{c.code, c.errorCode(), c.errorMessage()}
	}
	t = &tree{}
	if err := json.Unmarshal(c.body, t); err != nil {
		return nil, "", false, err
	}
	return t, c.header.Get("ETag"), true, nil
}

// fetchFile reads a file of source.
func (s *server) fetchFile(ctx context.Context, provider, source, p string) (c *call, err error) {
	start := time.Now()
	defer func() { s.metrics.asked(ctx, provider, "file", start, false, err) }()
	c, err = s.coreCall(ctx, "", "/_kigumi/cap/docs-source.v1@"+url.PathEscape(provider)+"/file?source="+url.QueryEscape(source)+"&path="+url.QueryEscape(p))
	if err != nil {
		return nil, err
	}
	if c.code != http.StatusOK {
		return nil, &sourceError{c.code, c.errorCode(), c.errorMessage()}
	}
	return c, nil
}
