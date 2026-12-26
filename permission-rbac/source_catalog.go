package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"gopkg.in/yaml.v3"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/core"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

const (
	catalogRequestTimeout = 2 * time.Second
	maxErrorBody          = 64 << 10
	catalogSource         = "catalog"
)

// errNoCatalogProvider means core has no catalog.v1 provider installed.
var errNoCatalogProvider = errors.New("catalog source configured but no catalog.v1 provider")

// coreClient reaches core's capability endpoints as the plugin (a system call:
// no identity is forwarded).
type coreClient struct {
	client *http.Client // nil = default
	base   string       // KIGUMI_CORE without a trailing slash
	token  string       // KIGUMI_TOKEN
	hc     hierarchyCache
}

// catalogFetcher reads Role, RoleBinding and Policy entities from catalog.v1,
// only from the configured namespaces.
type catalogFetcher struct {
	core       *coreClient
	namespaces []string
}

// catalogKinds are the kind refs the policy documents are stored as.
var catalogKinds = []string{"role.rbac.kigumi", "rolebinding.rbac.kigumi", "policy.rbac.kigumi"}

// catalogEntity is the part of a catalog entity that becomes a document.
type catalogEntity struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Metadata   struct {
		Name        string `json:"name"`
		Namespace   string `json:"namespace"`
		Description string `json:"description"`
	} `json:"metadata"`
	Spec      any        `json:"spec"`
	Relations []relation `json:"relations,omitempty"`
}

// relation is one catalog relation of an entity.
type relation struct {
	Type      string `json:"type"`
	TargetRef string `json:"targetRef"`
}

func (e *catalogEntity) ref() string {
	return catalogspec.KindRefOf(e.APIVersion, e.Kind) + ":" + e.Metadata.Namespace + "/" + e.Metadata.Name
}

// errProviderUnavailable means core answered 503 provider_unavailable.
var errProviderUnavailable = errors.New("catalog fetch failed: core answered 503 (provider_unavailable)")

// fetch returns every policy entity of the configured namespaces, in the
// order the catalog returns them, and whether the catalog's answer was
// complete: until it is, policies of a source it has not read yet are
// missing. An entity of another kind than the one requested is a problem, not
// silently dropped: the reload is rejected.
func (f *catalogFetcher) fetch(ctx context.Context) ([]catalogEntity, bool, []Problem, error) {
	var out []catalogEntity
	var probs []Problem
	complete := true
	for _, kind := range catalogKinds {
		es, c, p, err := f.core.list(ctx, kind, f.namespaces)
		if err != nil {
			return nil, false, nil, err
		}
		for _, e := range es {
			e.Relations = nil // not part of the document
			out = append(out, e)
		}
		complete = complete && c
		probs = append(probs, p...)
	}
	return out, complete, probs, nil
}

// list returns every entity of kind in namespaces (nil = all namespaces),
// asking for each namespace, and whether every answer was complete.
// Entities of other namespaces, should the catalog send them, are left
// out; one of another kind is a problem and left out. A listing that
// repeats an entity while paging is an error.
func (c *coreClient) list(ctx context.Context, kind string, namespaces []string) ([]catalogEntity, bool, []Problem, error) {
	hc := &http.Client{Timeout: catalogRequestTimeout, Transport: logs.Transport(nil)}
	if c.client != nil {
		hc = c.client
	}
	cc := &catalog.Client{Core: c.base, Token: c.token, HTTP: hc}
	asks := []string{""}
	if namespaces != nil {
		asks = namespaces
	}
	var out []catalogEntity
	var probs []Problem
	complete := true
	for _, ns := range asks {
		es, done, ps, err := c.listIn(ctx, cc, kind, ns, namespaces)
		if err != nil {
			return nil, false, nil, err
		}
		out, probs, complete = append(out, es...), append(probs, ps...), complete && done
	}
	return out, complete, probs, nil
}

// listIn is list for one namespace ("" for all).
func (c *coreClient) listIn(ctx context.Context, cc *catalog.Client, kind, ns string, namespaces []string) ([]catalogEntity, bool, []Problem, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var out []catalogEntity
	var probs []Problem
	var bad error
	seen := map[string]bool{}
	complete, err := cc.List(ctx, catalog.Query{Kind: kind, Namespace: ns}, "", func(raw json.RawMessage) {
		if bad != nil {
			return
		}
		var e catalogEntity
		if err := json.Unmarshal(raw, &e); err != nil {
			bad = fmt.Errorf("catalog fetch failed: bad response: %w", err)
		} else if seen[e.ref()] {
			// A ref seen on an earlier page means offset is not honoured.
			bad = fmt.Errorf("catalog fetch failed: %s repeated %s while paging", kind, e.ref())
		}
		if bad != nil {
			cancel() // stops paging
			return
		}
		seen[e.ref()] = true
		switch {
		case namespaces != nil && !slices.Contains(namespaces, e.Metadata.Namespace):
			// not a namespace policies are read from
		case catalogspec.KindRefOf(e.APIVersion, e.Kind) != kind:
			probs = append(probs, Problem{Source: catalogSource + ":" + e.ref(), Message: fmt.Sprintf("entity kind %q (%s) does not match the requested kind %q", e.Kind, e.APIVersion, kind)})
		default:
			out = append(out, e)
		}
	})
	var ce *catalog.Error
	switch {
	case bad != nil:
		return nil, false, nil, bad
	case errors.Is(err, catalog.ErrNoCatalog):
		// A configured catalog source without a catalog is a
		// misconfiguration, not an empty set.
		return nil, false, nil, errNoCatalogProvider
	case errors.As(err, &ce) && ce.Status == http.StatusServiceUnavailable && ce.Code == "provider_unavailable":
		return nil, false, nil, errProviderUnavailable
	case errors.As(err, &ce):
		return nil, false, nil, fmt.Errorf("catalog fetch failed: core answered %d", ce.Status)
	case err != nil:
		return nil, false, nil, fmt.Errorf("catalog fetch failed: %w", err)
	}
	return out, complete, probs, nil
}

// catalogHash identifies a fetched set of entities, to notice catalog changes.
func catalogHash(es []catalogEntity) string {
	b, _ := json.Marshal(es) // map keys are sorted, so this is stable
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// catalogDocuments converts entities to documents through the same parser as
// files, with source "catalog:<ref>" and line 0.
func catalogDocuments(es []catalogEntity) ([]any, []Problem) {
	var docs []any
	var probs []Problem
	for _, e := range es {
		src := catalogSource + ":" + e.ref()
		meta := map[string]any{"name": e.Metadata.Name}
		if e.Metadata.Description != "" {
			meta["description"] = e.Metadata.Description
		}
		data, err := yaml.Marshal(map[string]any{"apiVersion": apiVersion, "kind": e.Kind, "metadata": meta, "spec": e.Spec})
		if err != nil {
			probs = append(probs, Problem{Source: src, Message: "cannot convert entity: " + err.Error()})
			continue
		}
		d, p := ParseDocuments(src, data)
		for _, doc := range d {
			zeroLines(doc)
		}
		for i := range p {
			p[i].Line = 0
		}
		docs = append(docs, d...)
		probs = append(probs, p...)
	}
	return docs, probs
}

// zeroLines clears the YAML line numbers of a converted document: entities
// have no lines.
func zeroLines(doc any) {
	switch d := doc.(type) {
	case *Role:
		d.Line = 0
	case *RoleBinding:
		d.Line, d.WhenLine = 0, 0
	case *Policy:
		d.Line = 0
		for _, r := range d.Rules {
			r.Line, r.WhenLine = 0, 0
		}
	}
}

// calls is the client of core's own API.
func (c *coreClient) calls() *core.Client {
	return &core.Client{URL: c.base, Token: c.token, HTTP: c.client}
}
