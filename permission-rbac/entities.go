package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
)

// trustRootHeader is "true" on a call from core or a plugin in the trust
// root (a provider of auth.v1, permission.v1 or catalog.v1). Core sets it
// and drops any a caller sends.
const trustRootHeader = "X-Kigumi-Trust-Root"

const (
	// entityReads is how many entities a request reads at once.
	entityReads = 8
	// entityReadTimeout bounds the reads of one request.
	entityReadTimeout = 3 * time.Second
)

// errEntities is the catalog not answering for an entity a check is about.
var errEntities = errors.New("the catalog cannot be read")

// resolveEntities puts in checks the catalog entities they are about, as
// the catalog has them, in place of what the caller sent: a resource of type
// catalog-entity, and each entity in a context, anywhere in it to
// contextDepth (such as a run's fields, by name), given as {"ref": ...} or
// as the entity. A caller that is
// not in the trust root does not decide the facts a policy judges, and needs
// no read of what an entity refers to. An entity that is not there is
// judged by its ref alone: a resource without attributes, a context entry
// {"ref": ...}.
func (s *server) resolveEntities(ctx context.Context, checks []Check) error {
	want := map[string]map[string]any{}
	for _, c := range checks {
		if c.Resource != nil && c.Resource.Type == "catalog-entity" {
			want[c.Resource.Ref] = nil
		}
		for _, v := range c.Context {
			walkEntities(v, 1, func(ref string) { want[ref] = nil })
		}
	}
	if len(want) == 0 {
		return nil
	}
	if s.core == nil {
		return errEntities
	}
	asker := ctx
	ctx, cancel := context.WithTimeout(ctx, entityReadTimeout)
	defer cancel()
	cc := &catalog.Client{Core: s.core.base, Token: s.core.token, HTTP: s.core.client}
	var (
		mu     sync.Mutex
		failed error
		wg     sync.WaitGroup
		slots  = make(chan struct{}, entityReads)
	)
	// The reads write want, so the refs are taken from it first: ranging
	// over a map while goroutines assign to it is a race.
	refs := slices.Collect(maps.Keys(want))
	for _, ref := range refs {
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer func() { <-slots; wg.Done() }()
			raw, err := cc.ReadFull(ctx, ref)
			var e map[string]any
			switch {
			case errors.Is(err, catalog.ErrNotFound):
				s.metrics.entityReads.WithLabelValues("missing").Inc()
			case err == nil && json.Unmarshal(raw, &e) == nil:
				s.metrics.entityReads.WithLabelValues("found").Inc()
			default:
				if asker.Err() == nil { // a caller that gave up is no error
					s.metrics.entityReads.WithLabelValues("error").Inc()
				}
				mu.Lock()
				failed = errors.Join(failed, err)
				mu.Unlock()
				return
			}
			mu.Lock()
			want[ref] = e
			mu.Unlock()
		}()
	}
	wg.Wait()
	if failed != nil {
		return errors.Join(errEntities, failed)
	}
	for i, c := range checks {
		if c.Resource != nil && c.Resource.Type == "catalog-entity" {
			checks[i].Resource = &Resource{Type: c.Resource.Type, Ref: c.Resource.Ref, Attributes: want[c.Resource.Ref]}
		}
		if len(c.Context) == 0 {
			continue
		}
		cx := make(map[string]any, len(c.Context))
		for k, v := range c.Context {
			cx[k] = resolved(v, want, 1)
		}
		checks[i].Context = cx
	}
	return nil
}

// contextDepth is how deep in a context entities are looked for: a
// context's value is at 1, an item of it at 2, so a run's fields
// (fields.NAME, or a list of them) are found.
const contextDepth = 4

// walkEntities calls found with the ref of each entity in v, at depth and
// below, to contextDepth. An entity's own fields are not looked into.
func walkEntities(v any, depth int, found func(ref string)) {
	if depth > contextDepth {
		return
	}
	if ref, ok := contextEntity(v); ok {
		found(ref)
		return
	}
	switch x := v.(type) {
	case map[string]any:
		for _, item := range x {
			walkEntities(item, depth+1, found)
		}
	case []any:
		for _, item := range x {
			walkEntities(item, depth+1, found)
		}
	}
}

// checkContext says what is wrong with a context from a caller outside the
// trust root, "" when nothing: what a policy judges of an entity must be
// the catalog's, so anything that could pass for one without being swapped
// for it is refused rather than judged. That is a value nested deeper than
// contextDepth, {"ref": ...} with more beside it, and something with a kind
// and metadata that is not an entity with a name.
func checkContext(cx map[string]any) string {
	for k, v := range cx {
		if p := checkValue(v, 1); p != "" {
			return "context." + k + p
		}
	}
	return ""
}

func checkValue(v any, depth int) string {
	m, isMap := v.(map[string]any)
	l, isList := v.([]any)
	if !isMap && !isList {
		return ""
	}
	if depth > contextDepth {
		return fmt.Sprintf(": nested more than %d deep", contextDepth)
	}
	if _, ok := contextEntity(v); ok {
		return ""
	}
	if ref, ok := m["ref"].(string); ok && isRef(ref) {
		return ": an entity is named by {\"ref\": ...} alone; the permission provider reads the rest"
	}
	_, kind := m["kind"].(string)
	_, meta := m["metadata"].(map[string]any)
	if kind && meta {
		return ": not an entity with a kind and metadata.name"
	}
	for k, item := range m {
		if p := checkValue(item, depth+1); p != "" {
			return "." + k + p
		}
	}
	for i, item := range l {
		if p := checkValue(item, depth+1); p != "" {
			return fmt.Sprintf("[%d]%s", i, p)
		}
	}
	return ""
}

// isRef reports whether s is an entity ref, kind:namespace/name.
func isRef(s string) bool {
	kind, rest, _ := strings.Cut(s, ":")
	ns, name, _ := strings.Cut(rest, "/")
	return kind != "" && ns != "" && name != ""
}

// contextEntity is the ref of v when v names a catalog entity: {"ref": ...}
// alone, or an entity, with kind and metadata.name.
func contextEntity(v any) (string, bool) {
	m, ok := v.(map[string]any)
	if !ok {
		return "", false
	}
	if ref, ok := m["ref"].(string); ok && len(m) == 1 {
		return ref, isRef(ref)
	}
	if _, ok := m["kind"].(string); !ok {
		return "", false
	}
	if _, ok := m["metadata"].(map[string]any); !ok {
		return "", false
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return "", false
	}
	e, err := entitymatch.FromJSON(raw)
	if err != nil || e.Name == "" {
		return "", false
	}
	ns := e.Namespace
	if ns == "" {
		ns = "default"
	}
	return entitymatch.KindRef(e.APIVersion, e.Kind) + ":" + ns + "/" + e.Name, true
}

// resolved is v with each entity in it, as walkEntities finds them, as the
// catalog has it, or as its ref alone when the catalog has none.
func resolved(v any, entities map[string]map[string]any, depth int) any {
	if depth > contextDepth {
		return v
	}
	if ref, ok := contextEntity(v); ok {
		if e := entities[ref]; e != nil {
			return e
		}
		return map[string]any{"ref": ref}
	}
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, item := range x {
			out[k] = resolved(item, entities, depth+1)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = resolved(item, entities, depth+1)
		}
		return out
	}
	return v
}

// trustRoot reports whether r comes from the trust root, which core alone
// says.
func trustRoot(r *http.Request) bool { return r.Header.Get(trustRootHeader) == "true" }
