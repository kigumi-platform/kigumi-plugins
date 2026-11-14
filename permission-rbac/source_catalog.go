package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"gopkg.in/yaml.v3"

	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

const (
	catalogPageSize       = 1000
	catalogMaxPages       = 1000 // per kind and namespace, whatever the provider's page size
	catalogRequestTimeout = 2 * time.Second
	maxCatalogResponse    = 16 << 20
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

// fetch returns every policy entity of the configured namespaces, sorted by
// kind, namespace and name as the catalog returns them. An entity of another
// kind or namespace than the one requested is a problem, not silently dropped:
// the reload is rejected.
func (f *catalogFetcher) fetch(ctx context.Context) ([]catalogEntity, []Problem, error) {
	var out []catalogEntity
	var probs []Problem
	for _, ns := range f.namespaces {
		for _, kind := range catalogKinds {
			es, p, err := f.core.list(ctx, kind, ns)
			if err != nil {
				return nil, nil, err
			}
			for _, e := range es {
				e.Relations = nil // not part of the document
				out = append(out, e)
			}
			probs = append(probs, p...)
		}
	}
	return out, probs, nil
}

// list returns every entity of kind in namespace ns ("" = all namespaces). An
// entity of another kind or namespace is a problem and left out. A listing
// whose total changes while paging, or that needs more pages than its first
// total allows, is an error.
func (c *coreClient) list(ctx context.Context, kind, ns string) ([]catalogEntity, []Problem, error) {
	client := c.client
	if client == nil {
		client = &http.Client{}
	}
	in := "all namespaces"
	if ns != "" {
		in = ns
	}
	var out []catalogEntity
	var probs []Problem
	firstTotal, pages, maxPages := 0, 0, 0
	seen := map[string]bool{}
	for offset := 0; ; {
		// The first page's size sets the page count the total needs, plus
		// one for a short page; beyond that the provider is not honouring
		// offset. Providers may page smaller than catalogPageSize.
		if pages > 0 && pages >= maxPages {
			return nil, nil, fmt.Errorf("catalog fetch failed: %s in %s needs more pages than its total of %d allows", kind, in, firstTotal)
		}
		items, total, err := c.page(ctx, client, kind, ns, offset)
		if err != nil {
			return nil, nil, err
		}
		if pages == 0 {
			firstTotal = total
			if n := len(items); n > 0 {
				maxPages = min((total+n-1)/n+1, catalogMaxPages)
			}
		} else if total != firstTotal {
			return nil, nil, fmt.Errorf("catalog fetch failed: total of %s in %s changed while paging (%d, then %d)", kind, in, firstTotal, total)
		}
		pages++
		for _, e := range items {
			switch {
			case ns != "" && e.Metadata.Namespace != ns:
				probs = append(probs, Problem{Source: catalogSource + ":" + e.ref(), Message: "entity outside the configured namespaces"})
			case catalogspec.KindRefOf(e.APIVersion, e.Kind) != kind:
				probs = append(probs, Problem{Source: catalogSource + ":" + e.ref(), Message: fmt.Sprintf("entity kind %q (%s) does not match the requested kind %q", e.Kind, e.APIVersion, kind)})
			case seen[e.ref()]:
				// A ref seen on an earlier page means offset is not honoured.
				return nil, nil, fmt.Errorf("catalog fetch failed: %s in %s repeated %s while paging", kind, in, e.ref())
			default:
				seen[e.ref()] = true
				out = append(out, e)
			}
		}
		offset += len(items)
		if len(items) == 0 || offset >= total {
			break
		}
	}
	return out, probs, nil
}

func (c *coreClient) page(ctx context.Context, client *http.Client, kind, ns string, offset int) ([]catalogEntity, int, error) {
	q := url.Values{"kind": {kind}, "limit": {strconv.Itoa(catalogPageSize)}, "offset": {strconv.Itoa(offset)}}
	if ns != "" {
		q.Set("namespace", ns)
	}
	ctx, cancel := context.WithTimeout(ctx, catalogRequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/_kigumi/cap/catalog.v1/entities?"+q.Encode(), nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("catalog fetch failed: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxCatalogResponse))
	if err != nil {
		return nil, 0, fmt.Errorf("catalog fetch failed: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		json.Unmarshal(body, &e)
		if resp.StatusCode == http.StatusNotFound && e.Error.Code == "capability_not_found" {
			return nil, 0, errNoCatalogProvider
		}
		if resp.StatusCode == http.StatusServiceUnavailable && e.Error.Code == "provider_unavailable" {
			return nil, 0, errProviderUnavailable
		}
		return nil, 0, fmt.Errorf("catalog fetch failed: core answered %d", resp.StatusCode)
	}
	var page struct {
		Items []catalogEntity `json:"items"`
		Total int             `json:"total"`
	}
	if err := json.Unmarshal(body, &page); err != nil {
		return nil, 0, fmt.Errorf("catalog fetch failed: bad response: %w", err)
	}
	return page.Items, page.Total, nil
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
