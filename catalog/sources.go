package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

const (
	sourceCapability  = "catalog-source.v1"
	listTimeout       = 5 * time.Second
	sourceTimeout     = 30 * time.Second
	maxListResponse   = 1 << 20
	maxSourceResponse = 64 << 20
)

// sourceDoc is one document a source returned, ready to decode as an entity.
type sourceDoc struct {
	location string
	line     int
	editURL  string // where the source says the document is edited; "" for nowhere
	prec     precedence
	history  *History
	node     *yaml.Node
}

// sourceState is what the catalog knows about one catalog-source.v1 provider:
// its last good answer, and why the last poll failed, if it did.
type sourceState struct {
	name     string
	etag     string
	docs     []sourceDoc // sorted by location, then position
	problems []Problem   // reported by the source, Source already "<plugin>:<location>"
	err      string      // why the last poll failed; "" when it succeeded
	answered bool        // it has answered once, so docs are its own
	lastOK   time.Time   // when it last answered well, for its metrics
}

// poller holds the state of one applied configuration. Its rounds are
// serialised; results are published only while it is still the current one.
type poller struct {
	cfg *config

	mu       sync.Mutex
	built    bool           // a round has built an index
	listed   bool           // discovery has answered once
	listErr  string         // why the last discovery failed; "" when it succeeded
	sources  []*sourceState // in the order core lists them
	defaults defaultsState  // the entity-defaults.v1 providers (see defaults.go)
}

// round lists the sources, asks each one (in parallel) for its documents,
// has the entity-defaults providers fill them in and returns a freshly built
// index when anything changed since the last round, or nil when nothing
// did. listed reports whether every source core listed has now answered at
// least once; soon, that a defaults provider is starting, so the next round
// should come before the next refresh.
func (s *server) round(ctx context.Context, p *poller) (idx *index, listed, soon bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	changed := !p.built

	names, err := s.listSources(ctx)
	listErr := ""
	if err != nil {
		listErr = err.Error()
	} else {
		p.listed = true
		cur := make([]string, len(p.sources))
		known := map[string]*sourceState{}
		for i, src := range p.sources {
			cur[i] = src.name
			known[src.name] = src
		}
		if !slices.Equal(cur, names) {
			changed = true
			next := make([]*sourceState, 0, len(names))
			for _, n := range names {
				src := known[n]
				if src == nil {
					src = &sourceState{name: n}
				}
				next = append(next, src)
			}
			p.sources = next
		}
	}
	if listErr != p.listErr {
		changed = true
		p.listErr = listErr
		if listErr != "" {
			slog.WarnContext(ctx, "cannot list catalog sources", "err", listErr)
		}
	}

	var wg sync.WaitGroup
	updated := make([]bool, len(p.sources))
	for i, src := range p.sources {
		wg.Add(1)
		go func() {
			defer wg.Done()
			updated[i] = s.refreshSource(ctx, src)
		}()
	}
	wg.Wait()
	s.countSources(p.sources)
	for _, u := range updated {
		changed = changed || u
	}
	// The defaults providers are asked again when the documents changed,
	// when one could not be asked last time and when core lists others.
	provs, provErr := s.listProviders(ctx, defaultsCapability)
	if !changed && !p.defaults.pending && provErr == nil && sameProviders(provs, p.defaults.providers) {
		return nil, p.listed, false
	}
	docs, probs := decodeSources(p.listErr, p.sources, p.cfg.Kinds)
	kept := keptEntities(docs)
	var fill []*Entity
	for _, e := range kept {
		if !configKind(e.KindRef()) {
			fill = append(fill, e)
		}
	}
	d := s.loadDefaults(ctx, &p.defaults, provs, provErr, fill, kept, p.cfg.GlobalNamespaces)
	if ctx.Err() != nil {
		return nil, p.listed, false // shutting down or replaced: nothing to publish
	}
	fp := d.fingerprint()
	if !changed && fp == p.defaults.last {
		return nil, p.listed, d.soon
	}
	p.built, p.defaults.last = true, fp
	schema := p.cfg.Schema
	if schema == nil {
		schema, _ = entitySchema()
	}
	idx = buildDecoded(docs, probs, d, p.cfg.Kinds, schema, p.cfg.GlobalNamespaces, s.name)
	idx.schema, idx.global = p.cfg.Schema, p.cfg.GlobalNamespaces
	idx.warnDeep(cmp.Or(p.cfg.WarnDepth, defaultWarnDepth))
	// Consumers that act on an entity being absent wait for every source,
	// and for every defaults provider to have answered: a field it fills,
	// such as an owner, may decide what they do.
	idx.complete = p.listed && !slices.ContainsFunc(p.sources, func(src *sourceState) bool { return !src.answered }) && d.complete
	slog.InfoContext(ctx, "catalog loaded", "sources", len(p.sources), "entities", len(idx.entities))
	if len(idx.problems) > 0 {
		slog.WarnContext(ctx, "catalog has problems", "count", len(idx.problems))
	}
	return idx, p.listed, d.soon
}

// sameProviders reports whether core lists the providers known, in the same
// order, none of them starting.
func sameProviders(provs []validatorInfo, known []*defaultsProvider) bool {
	if len(provs) != len(known) {
		return false
	}
	for i, v := range provs {
		if v.Name != known[i].name || v.Status == "starting" {
			return false
		}
	}
	return true
}

// refreshSource asks one source for its documents, sending the tag of its last
// good answer. It reports whether anything the index is built from changed.
func (s *server) refreshSource(ctx context.Context, src *sourceState) bool {
	start := time.Now()
	docs, probs, etag, err := s.fetchDocuments(ctx, src.name, src.etag)
	if ctx.Err() == nil {
		metrics.Observe(ctx, s.fetchSeconds.WithLabelValues(src.name), time.Since(start).Seconds())
		result := "changed"
		switch {
		case err != nil:
			result = "error"
		case docs == nil && probs == nil:
			result = "unchanged"
		}
		s.fetches.WithLabelValues(src.name, result).Inc()
		if err == nil {
			src.lastOK = time.Now()
		}
	}
	switch {
	case err != nil:
		if ctx.Err() != nil {
			return false // shutting down or replaced: not the source's fault
		}
		msg := err.Error()
		if msg == src.err {
			return false
		}
		slog.WarnContext(ctx, "catalog source unavailable", "source", src.name, "err", msg)
		src.err = msg
		return true
	case docs == nil && probs == nil: // 304: unchanged
		was := src.err
		src.err = ""
		return was != ""
	default:
		src.docs, src.problems, src.etag, src.err, src.answered = docs, probs, etag, "", true
		return true
	}
}

// coreGet sends a system call (no identity) to core.
func (s *server) coreGet(ctx context.Context, path string, hdr http.Header) (*http.Response, error) {
	if s.sourceCore == "" {
		return nil, errors.New("KIGUMI_CORE is not set")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.sourceCore+path, nil)
	if err != nil {
		return nil, err
	}
	for k, v := range hdr {
		req.Header[k] = v
	}
	req.Header.Set("Authorization", "Bearer "+s.coreToken)
	resp, err := s.sourceClient.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) { // drop the URL, which says nothing to people
			err = ue.Err
		}
		return nil, err
	}
	return resp, nil
}

// listSources asks core for the catalog-source.v1 providers, in kigumi.yml order.
func (s *server) listSources(ctx context.Context) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, listTimeout)
	defer cancel()
	resp, err := s.coreGet(ctx, "/_kigumi/providers/"+sourceCapability, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxListResponse))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, answerError(resp.StatusCode, raw)
	}
	var out struct {
		Items []struct {
			Name string `json:"name"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("malformed provider list: %v", err)
	}
	names := []string{}
	for _, it := range out.Items {
		if it.Name != "" && !slices.Contains(names, it.Name) {
			names = append(names, it.Name)
		}
	}
	return names, nil
}

// fetchDocuments calls the documents operation of the source named name.
// With etag set and the answer unchanged it returns all nils.
func (s *server) fetchDocuments(ctx context.Context, name, etag string) (docs []sourceDoc, probs []Problem, newTag string, err error) {
	ctx, cancel := context.WithTimeout(ctx, sourceTimeout)
	defer cancel()
	hdr := http.Header{}
	if etag != "" {
		hdr.Set("If-None-Match", etag)
	}
	resp, err := s.coreGet(ctx, "/_kigumi/cap/"+sourceCapability+"@"+url.PathEscape(name)+"/documents", hdr)
	if err != nil {
		return nil, nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotModified && etag != "" {
		return nil, nil, "", nil
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxSourceResponse+1))
	if err != nil {
		return nil, nil, "", err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, nil, "", answerError(resp.StatusCode, raw)
	}
	if len(raw) > maxSourceResponse {
		return nil, nil, "", fmt.Errorf("answer larger than %d MiB", maxSourceResponse>>20)
	}
	docs, probs, err = parseDocuments(name, raw)
	if err != nil {
		return nil, nil, "", err
	}
	return docs, probs, resp.Header.Get("ETag"), nil
}

// parseDocuments reads a documents answer from the source named name. Problems
// it reports, and documents that cannot be read, become problems at
// "<name>:<location>".
func parseDocuments(name string, raw []byte) ([]sourceDoc, []Problem, error) {
	var out struct {
		Items []struct {
			Location   string          `json:"location"`
			Line       int             `json:"line"`
			EditURL    string          `json:"editUrl"`
			CreatedAt  string          `json:"createdAt"`
			CreatedBy  string          `json:"createdBy"`
			UpdatedAt  string          `json:"updatedAt"`
			UpdatedBy  string          `json:"updatedBy"`
			Precedence string          `json:"precedence"`
			Document   json.RawMessage `json:"document"`
		} `json:"items"`
		Problems []struct {
			Location string `json:"location"`
			Line     int    `json:"line"`
			Message  string `json:"message"`
		} `json:"problems"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, nil, fmt.Errorf("malformed answer: %v", err)
	}
	docs, probs := []sourceDoc{}, []Problem{}
	for _, p := range out.Problems {
		probs = append(probs, loadError(name+":"+p.Location, p.Line, p.Message, ""))
	}
	for _, it := range out.Items {
		n, err := jsonToNode(it.Document)
		if err != nil {
			probs = append(probs, loadError(name+":"+it.Location, it.Line, "unreadable document: "+err.Error(), ""))
			continue
		}
		if n == nil {
			continue
		}
		// The page links to it, so it is held to an entity link's rules.
		if it.EditURL != "" {
			if msg := catalogspec.CheckLinkURL(it.EditURL); msg != "" {
				probs = append(probs, loadWarning(name+":"+it.Location, it.Line, "editUrl "+msg+"; no Edit link"))
				it.EditURL = ""
			}
		}
		prec, ok := precedences[it.Precedence]
		if !ok {
			probs = append(probs, loadWarning(name+":"+it.Location, it.Line, "unknown precedence "+strconv.Quote(it.Precedence)+"; taken as curated"))
		}
		h, msgs := parseHistory(it.CreatedAt, it.CreatedBy, it.UpdatedAt, it.UpdatedBy)
		for _, m := range msgs {
			probs = append(probs, loadWarning(name+":"+it.Location, it.Line, m))
		}
		docs = append(docs, sourceDoc{it.Location, it.Line, it.EditURL, prec, h, n})
	}
	sort.SliceStable(docs, func(i, j int) bool { return docs[i].location < docs[j].location })
	return docs, probs, nil
}

// answerError describes a non-200 answer, using core's error shape when present.
func answerError(code int, raw []byte) error {
	var e struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &e) == nil && e.Error.Code != "" {
		if e.Error.Message != "" {
			return fmt.Errorf("%d %s: %s", code, e.Error.Code, e.Error.Message)
		}
		return fmt.Errorf("%d %s", code, e.Error.Code)
	}
	return fmt.Errorf("answered %d", code)
}

// jsonToNode turns a document as JSON into the YAML node a file would have
// given, so entities are decoded by the same rules whatever the source. A
// null document is nil.
func jsonToNode(raw json.RawMessage) (*yaml.Node, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if v == nil {
		return nil, nil
	}
	var n yaml.Node
	if err := n.Encode(numbers(v)); err != nil {
		return nil, err
	}
	return &n, nil
}

// numbers replaces JSON numbers by int64 when whole and in range, else
// float64, the types YAML decoding gives.
func numbers(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			x[k] = numbers(val)
		}
	case []any:
		for i, val := range x {
			x[i] = numbers(val)
		}
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return i
		}
		if f, err := x.Float64(); err == nil && !math.IsInf(f, 0) {
			return f
		}
		return x.String()
	}
	return v
}

// buildFromSources decodes every source's documents, in source order then
// location order, and builds the merged index, with nothing filled in by
// entity-defaults providers.
func buildFromSources(listErr string, sources []*sourceState, kinds *catalogspec.KindSet, schema *catalogspec.Schema) *index {
	docs, probs := decodeSources(listErr, sources, kinds)
	return buildDecoded(docs, probs, nil, kinds, schema, nil, defaultPluginName)
}

// decodedDoc is one source document decoded as its source has it, before
// entity-defaults providers fill it in.
type decodedDoc struct {
	where string // "<plugin>:<location>"
	doc   sourceDoc
	e     *Entity // nil when it cannot be used
	msgs  []string
	// kept is whether the index keeps this definition of its ref: of
	// several, the one of highest precedence, the first of the same.
	kept bool
}

// decodeSources decodes every source's documents, in source order then
// location order, with the problems of the sources themselves.
func decodeSources(listErr string, sources []*sourceState, kinds *catalogspec.KindSet) ([]*decodedDoc, []Problem) {
	var docs []*decodedDoc
	var probs []Problem
	if listErr != "" {
		probs = append(probs, loadError("", 0, "cannot list catalog sources: "+listErr, ""))
	}
	kept := map[string]*decodedDoc{}
	for _, src := range sources {
		probs = append(probs, src.problems...)
		if src.err != "" {
			probs = append(probs, loadError(src.name, 0, "source "+src.name+" unavailable: "+src.err, ""))
		}
		for _, d := range src.docs {
			e, msgs := decodeEntity(d.node, kinds)
			dd := &decodedDoc{where: src.name + ":" + d.location, doc: d, e: e, msgs: msgs}
			docs = append(docs, dd)
			if e == nil {
				continue
			}
			// As buildIndex picks, so only the definition it keeps is filled in.
			if first := kept[e.Ref()]; first == nil || d.prec > first.doc.prec {
				if first != nil {
					first.kept = false
				}
				dd.kept, kept[e.Ref()] = true, dd
			}
		}
	}
	return docs, probs
}

// keptEntities are the entities the index keeps of docs, as their sources
// have them, in order.
func keptEntities(docs []*decodedDoc) []*Entity {
	var out []*Entity
	for _, d := range docs {
		if d.kept {
			out = append(out, d.e)
		}
	}
	return out
}

// inheritOwners gives each Instance kept (in kept, by ref) that names no
// owner, after defaults, the owner of what it is an instance of, so what
// reads spec.owner, such as a policy or the closed catalog, sees who
// answers for it. The fill says where it came from; the entity as written
// stays its authored one. ents are replaced in place.
func inheritOwners(ents []*Entity, kept map[string]*Entity, name string) {
	for i, e := range ents {
		if !e.is("Instance") || kept[e.Ref()] != e || specString(e, "owner") != "" {
			continue
		}
		of := kept[specString(e, "instanceOf")]
		if of == nil || specString(of, "owner") == "" {
			continue
		}
		c := *e
		c.Spec = maps.Clone(e.Spec)
		c.Spec["owner"] = specString(of, "owner")
		c.links = append(slices.Clone(e.links), link{"owner", "ownedBy", "ownerOf", specString(of, "owner")})
		c.Defaults = append(slices.Clone(e.Defaults), Fill{Path: []string{"spec", "owner"}, Plugin: name, From: of.Ref()})
		if c.authored == nil {
			c.authored = e
		}
		ents[i], kept[e.Ref()] = &c, &c
	}
}

// buildDecoded fills in the decoded documents with what the defaults
// providers answered (d; nil for nothing), and builds the merged index. Each
// entity's Source is "<plugin>:<location>". What schema (the entity contract
// with the kinds' schemas; nil for no check) says of an entity the catalog
// could read, as filled in, is a warning about it, as catalog.v1 check and
// kigumi catalog validate say: the entity loads, and its page shows why it
// may not be as meant. A fill the catalog refuses, and what the providers
// say, are problems of the entities they are about. An Instance's owner
// comes from what it is an instance of when it names none (name, the
// catalog's, is who filled it in).
func buildDecoded(docs []*decodedDoc, probs []Problem, d *defaulted, kinds *catalogspec.KindSet, schema *catalogspec.Schema, global []string, name string) *index {
	var ents []*Entity
	at := map[string]*Entity{} // ref → the entity kept, for the providers' problems
	for _, dd := range docs {
		node, e, msgs := dd.doc.node, dd.e, dd.msgs
		var refused []refusal
		if e != nil && dd.kept && d != nil {
			f := fillIn(node, e, msgs, d.Fills[e.Ref()], kinds, global)
			node, e, msgs, refused = f.node, f.e, f.msgs, f.refused
		}
		for _, m := range msgs {
			// The node came from JSON, so YAML errors know no line of their own.
			probs = append(probs, loadError(dd.where, dd.doc.line, strings.ReplaceAll(m, "line 0: ", ""), ""))
		}
		if e != nil {
			e.Source, e.Line, e.EditURL, e.precedence, e.History = dd.where, dd.doc.line, dd.doc.editURL, dd.doc.prec, dd.doc.history
			if e.authored != nil {
				e.authored.Source, e.authored.Line = e.Source, e.Line
			}
			ents = append(ents, e)
			if dd.kept {
				at[e.Ref()] = e
			}
			for _, r := range refused {
				probs = append(probs, fillProblem(e, r))
			}
		}
		if len(msgs) == 0 {
			for _, m := range schemaWarnings(schema, kinds, node) {
				probs = append(probs, loadWarning(dd.where, dd.doc.line, m))
			}
		}
	}
	if d != nil {
		probs = append(probs, d.Problems...)
		for _, sp := range d.Said {
			p := Problem{Source: sp.Plugin, Severity: sp.Severity, Message: sp.Message, Field: sp.Field, Plugin: sp.Plugin}
			if p.Severity != "warning" {
				p.Severity = "error"
			}
			if e := at[sp.Ref]; e != nil {
				p.Source, p.Line, p.Entity = e.Source, e.Line, e.Ref()
			} else if sp.Ref != "" {
				p.Message = sp.Ref + ": " + p.Message
			}
			probs = append(probs, p)
		}
	}
	inheritOwners(ents, at, name)
	x := buildIndex(ents, probs)
	x.kinds = kinds
	return x
}
