package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/core"
)

// entity-defaults.v1: plugins fill in the fields an entity's file left out,
// such as an env label taken from its namespace, so every source gets the
// same defaults. The catalog asks them while it loads, before the index is
// built, so validation, relations, permission checks and queries all see
// the filled-in entity; the entity's Source view shows it as written. A
// fill only ever goes where the entity has no value, and never into a
// configuration kind (a group ending in .kigumi), so rules and policies
// stay as written.

const (
	defaultsCapability = "entity-defaults.v1"
	defaultsTimeout    = 15 * time.Second // each call: the inputs, a batch
	defaultsBatch      = 1000
	maxFills           = 100  // of one entity, as the contract allows
	maxFillProblems    = 1000 // of one answer, as the contract allows
)

// defaultsSoon is when to load again after a defaults provider was still
// starting, so its defaults arrive without waiting for a source to change;
// a variable for tests.
var defaultsSoon = 5 * time.Second

// Fill is a field of an entity an entity-defaults.v1 provider filled in
// because its file left it out (catalog.v1 Fill): where, who, the rule that
// says so and whether it is the provider's last answer, kept while it could
// not be asked.
type Fill struct {
	Path   []string `json:"path"`
	Plugin string   `json:"plugin"`
	Rule   string   `json:"rule,omitempty"`
	// From is the entity the value was taken from, when the catalog took
	// it from another, such as an Instance's owner from its component's.
	From  string `json:"from,omitempty"`
	Stale bool   `json:"stale,omitempty"`
}

// Who is who filled it in, as the entity page says: "Filled in by
// catalog-defaults, rule …".
func (f Fill) Who() string {
	s := "Filled in by " + f.Plugin
	if f.Rule != "" {
		s += ", rule " + f.Rule
	}
	if f.From != "" {
		s += ", from " + f.From
	}
	return s
}

// Text is Who, and that it is the last known answer when the provider
// could not be asked; the mark's tooltip.
func (f Fill) Text() string {
	if f.Stale {
		return f.Who() + " (last known)"
	}
	return f.Who()
}

// configKind reports whether a kind ref is a configuration kind's, in a
// group ending in .kigumi such as policy.rbac.kigumi: never sent to a
// defaults provider and never filled in.
func configKind(kref string) bool {
	_, group, ok := strings.Cut(kref, ".")
	return ok && strings.HasSuffix(group, ".kigumi")
}

// sentEntity is an entity as a defaults provider gets it: as its source has
// it, with refs full and no relations.
type sentEntity struct {
	APIVersion string         `json:"apiVersion"`
	Kind       string         `json:"kind"`
	Metadata   Metadata       `json:"metadata"`
	Spec       map[string]any `json:"spec"`
}

func sendable(e *Entity) sentEntity {
	spec := e.Spec
	if spec == nil {
		spec = map[string]any{}
	}
	return sentEntity{e.APIVersion, e.Kind, e.Metadata, spec}
}

// sentRef is the full ref of an entity as sent.
func sentRef(e sentEntity) string {
	return catalogspec.KindRefOf(e.APIVersion, e.Kind) + ":" + e.Metadata.Namespace + "/" + e.Metadata.Name
}

// hashOf is the hash of v as JSON, which sorts map keys, so equal entities
// hash the same.
func hashOf(v any) string {
	b, _ := json.Marshal(v)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// providerFill is one fill as a provider answers it.
type providerFill struct {
	Path  []string        `json:"path"`
	Value json.RawMessage `json:"value"`
	Rule  string          `json:"rule,omitempty"`
}

// defaultsProblem is one problem as a provider answers it.
type defaultsProblem struct {
	Ref      string `json:"ref"`
	Severity string `json:"severity"`
	Message  string `json:"message"`
	Field    string `json:"field,omitempty"`
}

// cachedAnswer is what a provider answered for one entity: its fills and
// the problems about it.
type cachedAnswer struct {
	set      []providerFill
	problems []defaultsProblem
}

// defaultsProvider is what the catalog keeps of one provider between loads.
type defaultsProvider struct {
	name     string
	kinds    []string // its inputs, as it last answered them; nil before
	answered bool     // it has answered once since the catalog started
	// cache is its answer by inputs hash and entity hash, of the entities
	// of the last load only; problems are those of its answers about
	// entities not sent, such as a rule that does not parse, for the
	// inputs of inputsHash.
	cache      map[string]cachedAnswer
	prev       map[string]cachedAnswer // cache as the load before left it, while one loads
	inputsHash string
	problems   []defaultsProblem
}

// defaultsState is what one poller keeps of the defaults providers.
type defaultsState struct {
	listed    bool                // core has listed them once
	providers []*defaultsProvider // as core last listed them, in its order
	pending   bool                // one could not be asked or was starting, or the list failed: load again
	last      string              // the fingerprint of the answers the index was last built with
}

// pendingFill is one fill for an entity, from a provider, before the
// catalog checks and applies it.
type pendingFill struct {
	Path   []string        `json:"path"`
	Value  json.RawMessage `json:"value"`
	Rule   string          `json:"rule,omitempty"`
	Plugin string          `json:"plugin"`
	// From is the entity the catalog took the value from (inheritFills);
	// "" for a provider's.
	From  string `json:"from,omitempty"`
	Stale bool   `json:"stale,omitempty"`
}

// saidProblem is a provider's problem, with the provider.
type saidProblem struct {
	Plugin string `json:"plugin"`
	defaultsProblem
}

// defaulted is what the providers answered for one load or check: each
// entity's fills by ref, in the order core lists the providers, and their
// problems.
type defaulted struct {
	Fills    map[string][]pendingFill `json:"fills"`
	Said     []saidProblem            `json:"said"`
	Problems []Problem                `json:"problems"` // the catalog's own: a provider that cannot be listed or asked
	complete bool                     // every provider listed has answered once since start
	soon     bool                     // one is starting: load again soon
	// A check's only: the fills for the catalog's entities the files do
	// not hold, by ref, when the files hold a provider's input kinds (nil
	// otherwise), and whether a provider could not be asked.
	others map[string][]pendingFill
	failed bool
}

// fingerprint tells two answers apart, so a load whose answers are the same
// as the last builds no new index. It counts complete too: a provider's
// first answer completes the index even when it fills nothing.
func (d *defaulted) fingerprint() string { return hashOf([]any{d, d.complete}) }

// loadDefaults asks the providers core lists (provs, or listErr why it
// could not list them) for the fills of ents, the entities to fill in as
// their sources have them, with pool every entity for the providers'
// inputs and global the catalog's global namespaces. An answer is kept by
// provider, inputs and entity, and only the entities without one are sent.
// A provider that cannot be asked, or is starting, gives its last answer
// for an unchanged entity and unchanged inputs, marked stale, so fields
// permission checks may rely on stay.
func (s *server) loadDefaults(ctx context.Context, st *defaultsState, provs []core.Provider, listErr error, ents, pool []*Entity, global []string) *defaulted {
	d := &defaulted{Fills: map[string][]pendingFill{}}
	st.pending = false
	if listErr != nil {
		slog.WarnContext(ctx, "cannot list entity-defaults providers", "err", listErr)
		d.Problems = append(d.Problems, loadError("", 0, "cannot list entity-defaults providers: "+listErr.Error(), ""))
		st.pending = true
	} else {
		st.listed = true
		next := make([]*defaultsProvider, 0, len(provs))
		for _, v := range provs {
			i := slices.IndexFunc(st.providers, func(p *defaultsProvider) bool { return p.name == v.Name })
			if i >= 0 {
				next = append(next, st.providers[i])
			} else {
				next = append(next, &defaultsProvider{name: v.Name})
			}
		}
		st.providers = next
	}
	d.complete = st.listed
	// A provider core lists as starting, or every one while the list
	// fails, gives its last answers without being asked.
	type round struct {
		ask   bool
		n     int // entities asked about
		got   int // of them answered, now or before
		stale int
		err   error
	}
	rounds := make([]round, len(st.providers))
	for i, p := range st.providers {
		rounds[i].ask = listErr == nil
		for _, v := range provs {
			if rounds[i].ask && v.Name == p.name && v.Status == "starting" {
				rounds[i].ask, d.soon = false, true
			}
		}
		p.prev, p.cache = p.cache, map[string]cachedAnswer{}
	}
	// Each provider in turn, about ents, its fills in its order.
	asked := func(ents []*Entity) {
		for i, p := range st.providers {
			r := &rounds[i]
			answers, stale, err := s.askProvider(ctx, p, ents, pool, global, r.ask && r.err == nil)
			r.n, r.got, r.stale = r.n+len(ents), r.got+len(answers), r.stale+len(stale)
			if r.err == nil {
				r.err = err
			}
			for _, e := range ents {
				a, ok := answers[e.Ref()]
				if !ok {
					continue
				}
				for _, f := range a.set {
					d.Fills[e.Ref()] = append(d.Fills[e.Ref()], pendingFill{Path: f.Path, Value: f.Value, Rule: f.Rule, Plugin: p.name, Stale: stale[e.Ref()]})
				}
				for _, pr := range a.problems {
					d.Said = append(d.Said, saidProblem{p.name, pr})
				}
			}
		}
	}
	// Instances are asked about after the rest, with the fields they take
	// from what they are instances of filled in as that one is
	// (inheritFills), so a rule sees them as they will be; those fills come
	// before the providers'.
	var rest, instances []*Entity
	for _, e := range ents {
		if e.is("Instance") {
			instances = append(instances, e)
		} else {
			rest = append(rest, e)
		}
	}
	asked(rest)
	inherit, as := inheritFills(instances, pool, d.Fills, global, s.name)
	for i, e := range instances {
		if a := as[e.Ref()]; a != nil {
			instances[i] = a
		}
	}
	asked(instances)
	for ref, fs := range inherit {
		d.Fills[ref] = append(fs, d.Fills[ref]...)
	}
	for i, p := range st.providers {
		r := rounds[i]
		if !r.ask || r.err != nil {
			st.pending = true
		}
		if r.err != nil {
			slog.WarnContext(ctx, "entity-defaults provider unavailable", "provider", p.name, "err", r.err)
			d.Problems = append(d.Problems, loadError("", 0, "entity-defaults provider "+p.name+" unavailable: "+r.err.Error()+
				"; "+entities(r.stale)+" use its last answer, "+strconv.Itoa(r.n-r.got)+" have none of its defaults", ""))
		}
		d.complete = d.complete && p.answered
		for _, pr := range p.problems {
			d.Said = append(d.Said, saidProblem{p.name, pr})
		}
	}
	d.Said = dedupe(d.Said)
	return d
}

// dedupe drops repeats of a problem, keeping the first: a provider may say
// the same in every batch of a load, and the catalog shows it once.
func dedupe(ps []saidProblem) []saidProblem {
	seen := map[saidProblem]bool{}
	return slices.DeleteFunc(ps, func(p saidProblem) bool {
		if seen[p] {
			return true
		}
		seen[p] = true
		return false
	})
}

// askProvider answers p's fills for ents by ref, from its cache or, with
// ask, by asking it for those it has no answer for; stale are the refs
// answered from the cache because p could not be asked. err is why it
// could not, nil when it was not to be asked.
func (s *server) askProvider(ctx context.Context, p *defaultsProvider, ents, pool []*Entity, global []string, ask bool) (answers map[string]cachedAnswer, stale map[string]bool, err error) {
	kinds := p.kinds
	if ask {
		var k []string
		if k, err = s.defaultsInputs(ctx, p.name); err == nil {
			kinds, p.kinds = k, k
		}
	}
	inputs := inputsOf(pool, kinds)
	// The global namespaces are part of what the answer depends on.
	ih := hashOf([]any{inputs, global})
	if ih != p.inputsHash {
		p.inputsHash, p.problems = ih, nil
	}
	answers, stale = map[string]cachedAnswer{}, map[string]bool{}
	next := p.cache             // this load's: loadDefaults starts it, each call adds
	keys := map[string]string{} // ref → cache key
	var todo []sentEntity
	for _, e := range ents {
		key := ih + "/" + hashOf(sendable(e))
		keys[e.Ref()] = key
		if a, ok := p.prev[key]; ok {
			next[key], answers[e.Ref()], stale[e.Ref()] = a, a, true
			continue
		}
		todo = append(todo, sendable(e))
	}
	for ask && err == nil && len(todo) > 0 {
		batch := todo[:min(len(todo), defaultsBatch)]
		var got map[string]cachedAnswer
		var others []defaultsProblem
		if got, others, err = s.defaultsBatch(ctx, p.name, "load", batch, inputs, global); err != nil {
			break
		}
		todo = todo[len(batch):]
		for _, e := range batch {
			ref := sentRef(e)
			a := got[ref] // an entity it answers nothing for has nothing to fill
			next[keys[ref]], answers[ref] = a, a
		}
		for _, pr := range others {
			if !slices.Contains(p.problems, pr) {
				p.problems = append(p.problems, pr)
			}
		}
	}
	// Kept answers are stale only when it could not be asked: it may have
	// answered otherwise now.
	if ask && err == nil {
		clear(stale)
	}
	if ask && err == nil {
		p.answered = true
	}
	return answers, stale, err
}

// entities is "1 entity" or "n entities".
func entities(n int) string {
	if n == 1 {
		return "1 entity"
	}
	return strconv.Itoa(n) + " entities"
}

// inputsOf is every entity of pool of kinds, as sent, sorted by ref so the
// same inputs hash the same.
func inputsOf(pool []*Entity, kinds []string) []sentEntity {
	var in []*Entity
	for _, e := range pool {
		if slices.Contains(kinds, e.KindRef()) {
			in = append(in, e)
		}
	}
	sort.Slice(in, func(i, j int) bool { return in[i].Ref() < in[j].Ref() })
	out := make([]sentEntity, 0, len(in))
	for _, e := range in {
		out = append(out, sendable(e))
	}
	return out
}

// defaultsInputs asks provider name for the kinds of its inputs.
func (s *server) defaultsInputs(ctx context.Context, name string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, defaultsTimeout)
	defer cancel()
	var out struct {
		Items []string `json:"items"`
	}
	if err := s.askJSON(ctx, core.Path(defaultsCapability, name, "/inputs"), "", nil, &out); err != nil {
		return nil, err
	}
	if out.Items == nil {
		out.Items = []string{}
	}
	return out.Items, nil
}

// defaultsBatch sends provider name one batch of entities with the inputs
// and the global namespaces, and answers its fills and problems by the ref
// of the entity sent they are about, and its problems about anything else.
func (s *server) defaultsBatch(ctx context.Context, name, mode string, batch, inputs []sentEntity, global []string) (map[string]cachedAnswer, []defaultsProblem, error) {
	ctx, cancel := context.WithTimeout(ctx, defaultsTimeout)
	defer cancel()
	if inputs == nil {
		inputs = []sentEntity{}
	}
	if global == nil {
		global = []string{}
	}
	var ans struct {
		Items []struct {
			Ref string         `json:"ref"`
			Set []providerFill `json:"set"`
		} `json:"items"`
		Problems []defaultsProblem `json:"problems"`
	}
	body := map[string]any{"mode": mode, "entities": batch, "inputs": inputs, "globalNamespaces": global}
	if err := s.askJSON(ctx, core.Path(defaultsCapability, name, "/defaults"), "", body, &ans); err != nil {
		return nil, nil, err
	}
	sent := map[string]bool{}
	for _, e := range batch {
		sent[sentRef(e)] = true
	}
	got := map[string]cachedAnswer{}
	for _, it := range ans.Items {
		if !sent[it.Ref] { // not one it was asked about
			continue
		}
		a := got[it.Ref]
		a.set = append(a.set, it.Set[:min(len(it.Set), maxFills-len(a.set))]...)
		got[it.Ref] = a
	}
	var others []defaultsProblem
	for _, pr := range ans.Problems[:min(len(ans.Problems), maxFillProblems)] {
		if pr.Message == "" {
			continue
		}
		if sent[pr.Ref] {
			a := got[pr.Ref]
			a.problems = append(a.problems, pr)
			got[pr.Ref] = a
			continue
		}
		others = append(others, pr)
	}
	return got, others, nil
}

// checkDefaults asks every defaults provider, in mode check, what it would
// fill in of written, the entities of the files catalog.v1 check reads, as
// written, with its inputs the catalog's merged with the files' (a file's in
// place of the catalog's of the same ref), so a pipeline sees what a new or
// changed rule does before it merges. When the files hold entities of any
// provider's input kinds, such as its rules, the catalog's other entities
// go to every provider too: a provider can say what is wrong with those
// rules even when no file holds an entity they fill, and what all of them
// answer for the others, as which provider fills a field first decides,
// tells what the files change of them (others). Only the files' entities
// are filled in. Nothing is kept, and a provider that cannot be asked,
// starting or not, is an error: what it would fill in is unknown.
func (s *server) checkDefaults(ctx context.Context, x *index, written []*Entity) *defaulted {
	d := &defaulted{Fills: map[string][]pendingFill{}}
	if len(written) == 0 {
		return d
	}
	provs, err := s.listProviders(ctx, defaultsCapability)
	if err != nil {
		d.Problems = append(d.Problems, loadError("", 0, "cannot list entity-defaults providers: "+err.Error(), ""))
		d.failed = true
		return d
	}
	byRef := map[string]*Entity{}
	for _, e := range x.entities {
		byRef[e.Ref()] = e.asAuthored()
	}
	inFiles := map[string]bool{}
	var ents []sentEntity
	for _, e := range written {
		byRef[e.Ref()], inFiles[e.Ref()] = e, true
		if !configKind(e.KindRef()) {
			ents = append(ents, sendable(e))
		}
	}
	pool := make([]*Entity, 0, len(byRef))
	var others []sentEntity // the catalog's entities the files do not hold
	for _, e := range x.entities {
		if !inFiles[e.Ref()] && !configKind(e.KindRef()) {
			others = append(others, sendable(e.asAuthored()))
		}
	}
	for _, e := range byRef {
		pool = append(pool, e)
	}
	kinds := make([][]string, len(provs))
	for i, v := range provs {
		k, err := s.defaultsInputs(ctx, v.Name)
		if err != nil {
			d.Problems = append(d.Problems, loadError("", 0, "entity-defaults provider "+v.Name+" unavailable: "+err.Error(), ""))
			d.failed = true
			continue
		}
		kinds[i] = k
		if slices.ContainsFunc(written, func(e *Entity) bool { return slices.Contains(k, e.KindRef()) }) {
			d.others = map[string][]pendingFill{}
		}
	}
	send := ents
	if d.others != nil {
		send = append(slices.Clip(ents), others...)
		for _, e := range others {
			d.others[sentRef(e)] = nil
		}
	}
	asked := func(send []sentEntity) {
		for i, v := range provs {
			if kinds[i] == nil || len(send) == 0 {
				continue
			}
			got, said, err := s.checkProvider(ctx, v.Name, kinds[i], send, pool, x.global)
			if err != nil {
				d.Problems = append(d.Problems, loadError("", 0, "entity-defaults provider "+v.Name+" unavailable: "+err.Error(), ""))
				d.failed, kinds[i] = true, nil
				continue
			}
			for _, e := range send {
				ref := sentRef(e)
				to := d.Fills
				if !inFiles[ref] {
					to = d.others
				}
				for _, f := range got[ref].set {
					to[ref] = append(to[ref], pendingFill{Path: f.Path, Value: f.Value, Rule: f.Rule, Plugin: v.Name})
				}
			}
			for _, pr := range said {
				d.Said = append(d.Said, saidProblem{v.Name, pr})
			}
		}
	}
	// Instances after the rest, with what they take from what they are
	// instances of, as on load (loadDefaults): that one as the files or
	// the providers fill it in, else as the catalog has it.
	var rest, instances []sentEntity
	var sentInstances []*Entity
	for _, e := range send {
		if catalogspec.KindRefOf(e.APIVersion, e.Kind) == "instance" {
			instances = append(instances, e)
			sentInstances = append(sentInstances, byRef[sentRef(e)])
		} else {
			rest = append(rest, e)
		}
	}
	asked(rest)
	of := make([]*Entity, 0, len(byRef))
	fills := maps.Clone(d.Fills)
	for ref, e := range byRef {
		if c := x.get(ref); c != nil && !inFiles[ref] && d.others == nil {
			e = c // not sent: as the catalog filled it in
		}
		of = append(of, e)
		if fs, ok := d.others[ref]; ok {
			fills[ref] = fs
		}
	}
	inherit, as := inheritFills(sentInstances, of, fills, x.global, s.name)
	for i, e := range sentInstances {
		if a := as[e.Ref()]; a != nil {
			instances[i] = sendable(a)
		}
	}
	asked(instances)
	for ref, fs := range inherit {
		to := d.Fills
		if !inFiles[ref] {
			to = d.others
		}
		to[ref] = append(fs, to[ref]...)
	}
	d.Said = dedupe(d.Said)
	return d
}

// checkProvider asks provider name, whose inputs are kinds, in mode check,
// for the fills of send, with its inputs taken from pool. It answers the
// fills by ref and every problem it says.
func (s *server) checkProvider(ctx context.Context, name string, kinds []string, send []sentEntity, pool []*Entity, global []string) (map[string]cachedAnswer, []defaultsProblem, error) {
	inputs := inputsOf(pool, kinds)
	got := map[string]cachedAnswer{}
	var said []defaultsProblem
	for len(send) > 0 {
		batch := send[:min(len(send), defaultsBatch)]
		send = send[len(batch):]
		g, o, err := s.defaultsBatch(ctx, name, "check", batch, inputs, global)
		if err != nil {
			return nil, nil, err
		}
		maps.Copy(got, g)
		for _, a := range g {
			said = append(said, a.problems...)
		}
		said = append(said, o...)
	}
	return got, said, nil
}

// checkEffect is what the files of a check would change, for one rule (or
// a provider's own configuration, without rule), of the fields filled in
// on the catalog's entities the files do not hold (catalog.v1 CheckResult
// defaults): on how many entities, how many fields it would fill that are
// not now, fill with another value, and no longer fill, and some of the
// entities.
type checkEffect struct {
	Rule     string   `json:"rule,omitempty"`
	Plugin   string   `json:"plugin"`
	File     string   `json:"file,omitempty"`
	Line     int      `json:"line,omitempty"`
	Entities int      `json:"entities"`
	Filled   int      `json:"filled"`
	Changed  int      `json:"changed"`
	Unfilled int      `json:"unfilled"`
	Examples []string `json:"examples,omitempty"`
}

// maxEffectExamples is how many entities a checkEffect names at most.
const maxEffectExamples = 10

// defaultsEffects compares, for each of the catalog's entities in others
// with the fills the providers would answer with a check's files, the
// fields filled in now with those the fills would fill in, applied as a
// load applies them, and answers what changes by rule and plugin, in that
// order. Only entities show allows are counted, so a caller learns nothing
// of entities it may not read.
func defaultsEffects(x *index, others map[string][]pendingFill, show func(*Entity) bool) []checkEffect {
	type who = fillWho
	byWho := map[who]*checkEffect{}
	refs := slices.Sorted(maps.Keys(others))
	for _, ref := range refs {
		e := x.get(ref)
		if e == nil || !show(e) {
			continue
		}
		now := filledFields(e)
		a := e.asAuthored()
		after := map[string]filledField{}
		if node := entityNode(a); node != nil {
			f := fillIn(node, a, nil, others[ref], x.kinds, x.global)
			if f.e != a {
				after = filledFields(f.e)
			}
		}
		touched := map[who]bool{}
		at := func(w who) *checkEffect {
			if byWho[w] == nil {
				byWho[w] = &checkEffect{Rule: w.rule, Plugin: w.plugin}
			}
			touched[w] = true
			return byWho[w]
		}
		for _, k := range slices.Sorted(maps.Keys(now)) {
			n := now[k]
			p, ok := after[k]
			switch {
			case !ok || p.who != n.who:
				at(n.who).Unfilled++
			case p.value != n.value:
				at(n.who).Changed++
			}
		}
		for _, k := range slices.Sorted(maps.Keys(after)) {
			if p, n := after[k], now[k]; n.who != p.who {
				at(p.who).Filled++
			}
		}
		for w := range touched {
			c := byWho[w]
			c.Entities++
			if len(c.Examples) < maxEffectExamples {
				c.Examples = append(c.Examples, ref)
			}
		}
	}
	out := []checkEffect{}
	for _, c := range byWho {
		out = append(out, *c)
	}
	slices.SortFunc(out, func(a, b checkEffect) int {
		return cmp.Or(strings.Compare(a.Rule, b.Rule), strings.Compare(a.Plugin, b.Plugin))
	})
	return out
}

// fillWho is who filled a field in: the rule, when one says so, and the
// plugin.
type fillWho struct{ rule, plugin string }

// filledField is a field filled in: who filled it and the hash of its value.
type filledField struct {
	who   fillWho
	value string
}

// filledFields are the fields filled in on e, by path.
func filledFields(e *Entity) map[string]filledField {
	out := map[string]filledField{}
	if len(e.Defaults) == 0 {
		return out
	}
	var doc map[string]any
	b, _ := json.Marshal(sendable(e))
	_ = json.Unmarshal(b, &doc)
	for _, f := range e.Defaults {
		var v any = doc
		for _, k := range f.Path {
			m, _ := v.(map[string]any)
			v = m[k]
		}
		out[strings.Join(f.Path, "\x00")] = filledField{fillWho{f.Rule, f.Plugin}, hashOf(v)}
	}
	return out
}

// entityNode is e's document as a node, as a load reads one from JSON.
func entityNode(e *Entity) *yaml.Node {
	b, err := json.Marshal(sendable(e))
	if err != nil {
		return nil
	}
	var n yaml.Node
	if yaml.Unmarshal(b, &n) != nil || len(n.Content) == 0 {
		return nil
	}
	return n.Content[0]
}

// filling is what of the entity-defaults providers' answers went into one
// entity: the entity and its document as filled in, and why each fill
// refused was.
type filling struct {
	node    *yaml.Node
	e       *Entity
	msgs    []string // what decoding the filled-in document says
	refused []refusal
}

type refusal struct {
	fill pendingFill
	msg  string
}

// fillIn applies fills, in order, to the document node of e, decoded as its
// source has it with msgs, where the document has no value, a map's keys one
// by one, so a path a fill before set is not set again. A fill is refused
// outside the fields the contract allows, with a value of the wrong type
// and, into spec.owner or metadata.access, which decide who may see the
// entity, from a rule outside global, the namespaces whose rules apply to
// every namespace. The filled-in document is decoded again, so short refs
// in fills are made full as the entity's own are. With nothing filled the
// node and e are those given; else copies, e remembering itself as
// authored.
func fillIn(node *yaml.Node, e *Entity, msgs []string, fills []pendingFill, kinds *catalogspec.KindSet, global []string) filling {
	out := filling{node: node, e: e, msgs: msgs}
	if len(fills) == 0 || configKind(e.KindRef()) {
		return out
	}
	filled := cloneNode(node)
	guarded := guardedFields(kinds, e)
	var done []Fill
	var applied []pendingFill
	for _, f := range fills {
		value, msg := checkFill(f, global, guarded)
		if msg != "" {
			out.refused = append(out.refused, refusal{f, msg})
			continue
		}
		for _, p := range setIfAbsent(filled, f.Path, value) {
			done = append(done, Fill{Path: p, Plugin: f.Plugin, Rule: f.Rule, From: f.From, Stale: f.Stale})
		}
		applied = append(applied, f)
	}
	if len(done) == 0 {
		return out
	}
	fe, fmsgs := decodeEntity(filled, kinds)
	if fe == nil {
		for _, f := range applied {
			out.refused = append(out.refused, refusal{f, "the entity cannot be read with it: " + strings.Join(fmsgs, "; ")})
		}
		return out
	}
	fe.Defaults, fe.authored = done, e
	out.node, out.e, out.msgs = filled, fe, fmsgs
	return out
}

// grantRelations are the relation types permission checks follow across
// authors: an entity's owner, a group's members, and the system,
// environment and component an entity is in, which policies select by
// (within reads the hierarchy) and its tier (the change freeze, tier())
// and an Instance's owner come from; and the groups an entity is shared
// with, which may use it as its owner does. A ref field making one, either way,
// is filled in only by the platform's rules.
var grantRelations = []string{"ownedBy", "ownerOf", "memberOf", "hasMember", "childOf", "parentOf",
	"partOf", "hasPart", "inEnvironment", "environmentOf", "instanceOf", "hasInstance", "sharedWith"}

// guardedFields are the paths under spec of e's kind's ref fields that make
// a grantRelations relation, from the kind's schema (the built-in kinds'
// and extraKindSchemas'), so no list of fields is kept by hand. A field of
// each item of a list, or value of a map, is guarded as the whole list or
// map.
func guardedFields(kinds *catalogspec.KindSet, e *Entity) [][]string {
	var out [][]string
	for _, f := range kinds.Fields(e.APIVersion, e.Kind) {
		if !slices.Contains(grantRelations, f.Relation) && !slices.Contains(grantRelations, f.Inverse) {
			continue
		}
		var path []string
		for _, seg := range strings.Split(f.Name, ".") {
			name, list := strings.CutSuffix(seg, "[]")
			name, values := strings.CutSuffix(name, "{}")
			path = append(path, name)
			if list || values {
				break
			}
		}
		out = append(out, path)
	}
	return out
}

// guards reports whether a fill of path, under spec, sets any of guarded:
// it is one of them, under one, or a map holding one.
func guards(guarded [][]string, path []string) bool {
	for _, g := range guarded {
		n := min(len(g), len(path))
		if slices.Equal(g[:n], path[:n]) {
			return true
		}
	}
	return false
}

// fillRoots are the metadata fields a provider may fill; any field of spec
// may be filled too.
var fillRoots = []string{"labels", "annotations", "title", "description", "tags", "links", "access"}

// checkFill answers f's value as a node, or why the catalog refuses it;
// guarded are the paths under spec that grant ownership or membership (see
// guardedFields).
func checkFill(f pendingFill, global []string, guarded [][]string) (*yaml.Node, string) {
	if len(f.Path) < 2 || len(f.Path) > 10 {
		return nil, "a path has 2 to 10 keys"
	}
	for _, k := range f.Path {
		if k == "" || len(k) > 253 {
			return nil, "a path's keys have 1 to 253 characters"
		}
	}
	root, field := f.Path[0], f.Path[1]
	if !(root == "spec" || root == "metadata" && slices.Contains(fillRoots, field)) {
		return nil, "only metadata.labels, annotations, title, description, tags, links, access and spec may be filled in"
	}
	value, err := jsonToNode(f.Value)
	if err != nil || value == nil {
		return nil, "a value is any JSON but null"
	}
	str := func(n *yaml.Node) bool { return n.Kind == yaml.ScalarNode && n.Tag == "!!str" }
	if root == "metadata" {
		switch field {
		case "labels", "annotations":
			ok := len(f.Path) == 3 && str(value)
			if len(f.Path) == 2 && value.Kind == yaml.MappingNode {
				ok = true
				for i := 1; i < len(value.Content); i += 2 {
					ok = ok && str(value.Content[i])
				}
			}
			if !ok {
				what := "a label"
				if field == "annotations" {
					what = "an annotation"
				}
				return nil, what + "'s value is a string"
			}
		case "title", "description":
			if len(f.Path) != 2 || !str(value) {
				return nil, "metadata." + field + " is a string"
			}
		}
	}
	// Who may see or own what: only the platform's rules decide that. A
	// team's rule fills its own namespace, where the team could write any
	// other field, such as a label a policy reads, itself; an owner, a
	// membership or a grant reaches entities and people of other authors.
	if f.Rule != "" && (root == "spec" && (field == "owner" || guards(guarded, f.Path[1:])) || root == "metadata" && field == "access") {
		// A full ref, kindref:namespace/name, as the contract has it.
		_, nsName, _ := strings.Cut(f.Rule, ":")
		ns, name, _ := strings.Cut(nsName, "/")
		if name == "" || !slices.Contains(global, ns) {
			what := root + "." + field + " decides who may see the entity"
			if root == "spec" && field != "owner" {
				what = strings.Join(f.Path, ".") + " grants ownership or membership"
			}
			return nil, what + ", so it is filled in only by a rule in one of the catalog's globalNamespaces or by a provider's own configuration"
		}
	}
	return value, ""
}

// setIfAbsent sets value at path under m, a mapping node, where m has no
// value (none, or null), and a map value's keys one by one where a map is.
// It answers the paths of the values it set, from m.
func setIfAbsent(m *yaml.Node, path []string, value *yaml.Node) [][]string {
	key := path[0]
	i := -1
	for j := 0; j+1 < len(m.Content); j += 2 {
		if m.Content[j].Value == key {
			i = j + 1
		}
	}
	null := i >= 0 && m.Content[i].Kind == yaml.ScalarNode && m.Content[i].Tag == "!!null"
	under := func(sub [][]string) [][]string {
		for j := range sub {
			sub[j] = append([]string{key}, sub[j]...)
		}
		return sub
	}
	if len(path) == 1 {
		switch {
		case i < 0:
			m.Content = append(m.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, value)
			return under(leaves(value))
		case null:
			m.Content[i] = value
			return under(leaves(value))
		case m.Content[i].Kind == yaml.MappingNode && value.Kind == yaml.MappingNode:
			var out [][]string
			for j := 0; j+1 < len(value.Content); j += 2 {
				out = append(out, setIfAbsent(m.Content[i], []string{value.Content[j].Value}, value.Content[j+1])...)
			}
			return under(out)
		}
		return nil // the entity's own value wins
	}
	switch {
	case i < 0:
		m.Content = append(m.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"})
		i = len(m.Content) - 1
	case null:
		m.Content[i] = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	case m.Content[i].Kind != yaml.MappingNode:
		return nil // a value of its own where the path goes on
	}
	return under(setIfAbsent(m.Content[i], path[1:], value))
}

// leaves are the paths of the values in n, a map's keys one by one so each
// label filled in is marked on its own; one empty path for anything else.
func leaves(n *yaml.Node) [][]string {
	if n.Kind != yaml.MappingNode || len(n.Content) == 0 {
		return [][]string{{}}
	}
	var out [][]string
	for j := 0; j+1 < len(n.Content); j += 2 {
		for _, p := range leaves(n.Content[j+1]) {
			out = append(out, append([]string{n.Content[j].Value}, p...))
		}
	}
	return out
}

// cloneNode copies n and everything under it, so filling in never changes
// a source's document, which the next load reads again.
func cloneNode(n *yaml.Node) *yaml.Node {
	if n == nil {
		return nil
	}
	c := *n
	if n.Content != nil {
		c.Content = make([]*yaml.Node, len(n.Content))
		for i, k := range n.Content {
			c.Content[i] = cloneNode(k)
		}
	}
	return &c
}

// asAuthored is e as its source has it: without what defaults providers
// filled in, but with what the catalog computes, such as its relations.
func (e *Entity) asAuthored() *Entity {
	if e.authored == nil {
		return e
	}
	c := *e
	c.Metadata, c.Spec, c.Defaults, c.authored = e.authored.Metadata, e.authored.Spec, nil, nil
	return &c
}

// fillText is a refused fill of the entity ref in one line, as a check
// reports it.
func fillText(ref string, r refusal) string {
	return validatorProblem{Message: "not filled in: " + r.msg, Field: strings.Join(r.fill.Path, "."), Rule: r.fill.Rule}.text(ref, r.fill.Plugin)
}

// fillProblem is a refused fill as a problem of e.
func fillProblem(e *Entity, r refusal) Problem {
	return Problem{Source: e.Source, Line: e.Line, Severity: "error", Message: "not filled in: " + r.msg,
		Entity: e.Ref(), Field: strings.Join(r.fill.Path, "."), Plugin: r.fill.Plugin, Rule: r.fill.Rule}
}
