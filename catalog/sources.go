package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/core"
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
	raw      json.RawMessage // the document as JSON: kept between loads, so not as the node, which takes ten times the memory
}

// node is the document as decodeEntity reads one, made anew each time.
func (d sourceDoc) node() *yaml.Node {
	n, _ := jsonToNode(d.raw) // parseDocuments read it
	return n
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
	read     readOnce       // what was read of the documents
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
	} else if len(names) == 0 && slices.ContainsFunc(p.sources, func(src *sourceState) bool { return src.answered }) {
		// Every source gone at once is the catalog's to outlive, as while
		// the only one is replaced: what they last had stays.
		listErr = "no catalog source is installed; the entities are those the last ones had"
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
	docs, probs := decodeSources(p.listErr, p.sources, p.cfg.Kinds, &p.read)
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
	idx = buildDecoded(docs, probs, d, p.cfg.Kinds, schema, p.cfg.GlobalNamespaces, &p.read)
	p.read.built()
	idx.schema, idx.global = p.cfg.Schema, p.cfg.GlobalNamespaces
	idx.warnDeep(cmp.Or(p.cfg.WarnDepth, defaultWarnDepth))
	// Consumers that act on an entity being absent wait for every source,
	// and for every defaults provider to have answered: a field it fills,
	// such as an owner, may decide what they do.
	// With no source at all, nothing says what is absent.
	idx.complete = p.listed && len(p.sources) > 0 && !slices.ContainsFunc(p.sources, func(src *sourceState) bool { return !src.answered }) && d.complete
	slog.InfoContext(ctx, "catalog loaded", "sources", len(p.sources), "entities", len(idx.entities))
	if len(idx.problems) > 0 {
		slog.WarnContext(ctx, "catalog has problems", "count", len(idx.problems))
	}
	return idx, p.listed, d.soon
}

// sameProviders reports whether core lists the providers known, in the same
// order, none of them starting.
func sameProviders(provs []core.Provider, known []*defaultsProvider) bool {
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

// sourceCalls is the client of sources, validators and defaults providers,
// asked as the catalog itself.
func (s *server) sourceCalls() *core.Client {
	return &core.Client{URL: s.sourceCore, Token: s.coreToken, HTTP: s.sourceClient}
}

// listSources asks core for the catalog-source.v1 providers, in kigumi.yml order.
func (s *server) listSources(ctx context.Context) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, listTimeout)
	defer cancel()
	ps, err := s.sourceCalls().Providers(ctx, sourceCapability, "")
	if err != nil {
		return nil, answerError(err)
	}
	names := make([]string, len(ps))
	for i, p := range ps {
		names[i] = p.Name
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
	ans, err := s.sourceCalls().Do(ctx, core.Request{Path: core.Path(sourceCapability, name, "/documents"), Header: hdr, MaxAnswer: maxSourceResponse})
	if err != nil {
		return nil, nil, "", tooLarge(err, maxSourceResponse)
	}
	if ans.Status == http.StatusNotModified && etag != "" {
		return nil, nil, "", nil
	}
	if err := ans.Err(); err != nil {
		return nil, nil, "", answerError(err)
	}
	docs, probs, err = parseDocuments(name, ans.Body)
	if err != nil {
		return nil, nil, "", err
	}
	return docs, probs, ans.Header.Get("ETag"), nil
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
		if len(it.Document) == 0 || string(it.Document) == "null" {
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
		docs = append(docs, sourceDoc{it.Location, it.Line, it.EditURL, prec, h, it.Document})
	}
	sort.SliceStable(docs, func(i, j int) bool { return docs[i].location < docs[j].location })
	return docs, probs, nil
}

// answerError is err as problems show it: an error answer by its status,
// code and message.
func answerError(err error) error {
	var e *core.Error
	switch {
	case !errors.As(err, &e):
		return err
	case e.Code == "":
		return fmt.Errorf("answered %d", e.Status)
	case e.Message == "":
		return fmt.Errorf("%d %s", e.Status, e.Code)
	}
	return fmt.Errorf("%d %s: %s", e.Status, e.Code, e.Message)
}

// tooLarge says an answer over max bytes is that, in MiB.
func tooLarge(err error, max int) error {
	if errors.Is(err, core.ErrTooLarge) {
		return fmt.Errorf("answer larger than %d MiB", max>>20)
	}
	return err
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
	return nodeOf(v), nil
}

// nodeOf is v, decoded from JSON, as the node its YAML would give. A number
// is an int when whole and in range, else a float.
func nodeOf(v any) *yaml.Node {
	scalar := func(tag, value string) *yaml.Node {
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: tag, Value: value}
	}
	switch x := v.(type) {
	case map[string]any:
		n := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: make([]*yaml.Node, 0, 2*len(x))}
		for _, k := range slices.Sorted(maps.Keys(x)) {
			n.Content = append(n.Content, scalar("!!str", k), nodeOf(x[k]))
		}
		return n
	case []any:
		n := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Content: make([]*yaml.Node, len(x))}
		for i, e := range x {
			n.Content[i] = nodeOf(e)
		}
		return n
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return scalar("!!int", strconv.FormatInt(i, 10))
		}
		if f, err := x.Float64(); err == nil && !math.IsInf(f, 0) {
			return scalar("!!float", strconv.FormatFloat(f, 'g', -1, 64))
		}
		return scalar("!!str", x.String())
	case string:
		return scalar("!!str", x)
	case bool:
		return scalar("!!bool", strconv.FormatBool(x))
	}
	return scalar("!!null", "null")
}

// buildFromSources decodes every source's documents, in source order then
// location order, and builds the merged index, with nothing filled in by
// entity-defaults providers: only what instances take from what they are
// instances of.
func buildFromSources(listErr string, sources []*sourceState, kinds *catalogspec.KindSet, schema *catalogspec.Schema) *index {
	var read readOnce
	docs, probs := decodeSources(listErr, sources, kinds, &read)
	kept := keptEntities(docs)
	fills, _ := inheritFills(kept, kept, nil, nil, defaultPluginName)
	return buildDecoded(docs, probs, &defaulted{Fills: fills}, kinds, schema, nil, &read)
}

// decodedDoc is one source document decoded as its source has it, before
// entity-defaults providers fill it in.
type decodedDoc struct {
	where string // "<plugin>:<location>"
	doc   sourceDoc
	key   [sha256.Size]byte // names what the document says
	e     *Entity           // nil when it cannot be used
	msgs  []string
	// kept is whether the index keeps this definition of its ref: of
	// several, the one of highest precedence, the first of the same.
	kept bool
}

// decodeSources decodes every source's documents, in source order then
// location order, with the problems of the sources themselves.
func decodeSources(listErr string, sources []*sourceState, kinds *catalogspec.KindSet, read *readOnce) ([]*decodedDoc, []Problem) {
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
			key := sha256.Sum256(d.raw)
			got := read.decoded.get(key, func() decodedOnce {
				e, msgs := decodeEntity(d.node(), kinds)
				return decodedOnce{newAsRead(e), msgs}
			})
			e := got.as.entity()
			dd := &decodedDoc{where: src.name + ":" + d.location, doc: d, key: key, e: e, msgs: got.msgs}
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

// buildDecoded fills in the decoded documents with what the defaults
// providers answered (d; nil for nothing), and builds the merged index. Each
// entity's Source is "<plugin>:<location>". What schema (the entity contract
// with the kinds' schemas; nil for no check) says of an entity the catalog
// could read, as filled in, is a warning about it, as catalog.v1 check and
// kigumi catalog validate say: the entity loads, and its page shows why it
// may not be as meant. A fill the catalog refuses, and what the providers
// say, are problems of the entities they are about.
func buildDecoded(docs []*decodedDoc, probs []Problem, d *defaulted, kinds *catalogspec.KindSet, schema *catalogspec.Schema, global []string, read *readOnce) *index {
	var ents []*Entity
	at := map[string]*Entity{} // ref → the entity kept, for the providers' problems
	for _, dd := range docs {
		e := dd.e
		var fills []pendingFill
		if e != nil && dd.kept && d != nil {
			fills = d.Fills[e.Ref()]
		}
		got := read.filled.get(fillKey(dd.key, fills), func() (out filledOnce) {
			f := filling{node: dd.doc.node(), e: e, msgs: dd.msgs}
			if len(fills) > 0 {
				f = fillIn(f.node, e, dd.msgs, fills, kinds, global)
			}
			if f.e != e {
				out.as, out.defaults = newAsRead(f.e), f.e.Defaults
			}
			out.msgs, out.refused = f.msgs, f.refused
			if len(f.msgs) == 0 {
				out.warnings = schemaWarnings(schema, kinds, f.node)
			}
			return out
		})
		msgs := got.msgs
		if got.as != nil {
			filled := got.as.entity()
			filled.Defaults, filled.authored = got.defaults, e
			e = filled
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
			for _, r := range got.refused {
				probs = append(probs, fillProblem(e, r))
			}
		}
		for _, m := range got.warnings {
			probs = append(probs, loadWarning(dd.where, dd.doc.line, m))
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
	x := buildIndex(ents, probs)
	x.kinds = kinds
	return x
}
