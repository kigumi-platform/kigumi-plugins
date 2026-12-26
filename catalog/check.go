package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"

	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

// catalog.v1 checkFiles: what entity files would load as against the live
// catalog, read as from a curated source. Nothing is stored.

const (
	maxCheckBody  = 1 << 20
	maxCheckFiles = 100
	maxCheckName  = 1024
)

type checkFile struct {
	Name    string `json:"name"`
	Content string `json:"content"`
}

type checkEntity struct {
	Ref      string         `json:"ref"`
	File     string         `json:"file"`
	Line     int            `json:"line"`
	Existing *checkExisting `json:"existing,omitempty"`
}

// checkExisting is the catalog's entity by a checked ref; Source and Line
// only for a caller who may read it.
type checkExisting struct {
	Source string `json:"source,omitempty"`
	Line   int    `json:"line,omitempty"`
}

type checkProblem struct {
	File     string `json:"file"`
	Line     int    `json:"line"`
	Severity string `json:"severity"`
	Message  string `json:"message"`
}

// schemaWarnings is what schema says of the document node, and the kinds
// its entity selectors name that kinds does not load, one message a
// problem; none for a nil schema. The catalog's index and its check both ask
// it, so an entity's page says what a check of its file says.
func schemaWarnings(schema *catalogspec.Schema, kinds *catalogspec.KindSet, node *yaml.Node) []string {
	if schema == nil {
		return nil
	}
	var v any
	if node.Decode(&v) != nil {
		return nil
	}
	var out []string
	for _, p := range append(schema.Validate(v), kinds.SelectorProblems(v)...) {
		out = append(out, p.String())
	}
	return out
}

// entitySchema checks documents against the entity contract.
var entitySchema = sync.OnceValues(func() (*catalogspec.Schema, error) { return (*catalogspec.KindSet)(nil).Compile() })

func (s *server) handleCheck(w http.ResponseWriter, r *http.Request) {
	x := s.ready(w)
	if x == nil {
		return
	}
	var in struct {
		Files []checkFile `json:"files"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxCheckBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeError(w, http.StatusBadRequest, "bad_request", "the files are larger than 1 MiB together")
			return
		}
		writeError(w, http.StatusBadRequest, "bad_request", "want {\"files\": [{\"name\", \"content\"}]}: "+err.Error())
		return
	}
	if len(in.Files) == 0 || len(in.Files) > maxCheckFiles {
		writeError(w, http.StatusBadRequest, "bad_request", "want 1 to 100 files")
		return
	}
	for _, f := range in.Files {
		if f.Name == "" || len(f.Name) > maxCheckName {
			writeError(w, http.StatusBadRequest, "bad_request", "every file needs a name of at most 1024 bytes")
			return
		}
	}
	schema, err := x.schema, error(nil)
	if schema == nil {
		schema, err = entitySchema()
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "cannot compile the entity contract")
		return
	}

	type doc struct {
		file string
		line int
		e    *Entity
	}
	var docs []doc
	problems := []checkProblem{}
	add := func(file string, line int, severity, msg string) {
		problems = append(problems, checkProblem{file, line, severity, msg})
	}
	// Each file's documents, decoded as written, or what is wrong with the
	// file, in order; what the documents say comes once defaults are known.
	type part struct {
		file  string
		line  int
		node  *yaml.Node
		e     *Entity
		msgs  []string
		yaml  string // the file's YAML error, in place of a document
		first bool   // the first document of its ref, which defaults fill in
	}
	var parts []part
	seen := map[string]bool{}
	for _, f := range in.Files {
		dec := yaml.NewDecoder(strings.NewReader(f.Content))
		for {
			var n yaml.Node
			err := dec.Decode(&n)
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				parts = append(parts, part{file: f.Name, yaml: strings.TrimPrefix(err.Error(), "yaml: ")})
				break
			}
			if len(n.Content) == 0 {
				continue
			}
			node := n.Content[0]
			if node.Kind == yaml.ScalarNode && node.Tag == "!!null" {
				continue // only comments, as catalog sources skip it
			}
			e, msgs := decodeEntity(node, x.kinds)
			pt := part{file: f.Name, line: node.Line, node: node, e: e, msgs: msgs}
			if e != nil && !seen[e.Ref()] {
				seen[e.Ref()], pt.first = true, true
			}
			parts = append(parts, pt)
		}
	}
	// What the entity-defaults providers would fill in, as the catalog does
	// before its own checks and the validators'.
	var written []*Entity
	for _, pt := range parts {
		if pt.first {
			written = append(written, pt.e)
		}
	}
	d := s.checkDefaults(r.Context(), x, written)
	for _, pt := range parts {
		if pt.yaml != "" {
			add(pt.file, 0, "error", pt.yaml)
			continue
		}
		node, e, msgs := pt.node, pt.e, pt.msgs
		var refused []refusal
		if pt.first {
			f := fillIn(node, e, msgs, d.Fills[e.Ref()], x.kinds, x.global)
			node, e, msgs, refused = f.node, f.e, f.msgs, f.refused
		}
		for _, m := range msgs {
			add(pt.file, pt.line, "error", m)
		}
		for _, rf := range refused {
			add(pt.file, pt.line, "error", fillText(e.Ref(), rf))
		}
		if e != nil {
			docs = append(docs, doc{pt.file, pt.line, e})
		}
		if len(msgs) > 0 {
			continue // the catalog's problems first, as kigumi catalog validate
		}
		for _, m := range schemaWarnings(schema, x.kinds, node) {
			add(pt.file, pt.line, "warning", m)
		}
	}
	for _, p := range d.Problems {
		add("", 0, "error", p.Message)
	}
	for _, sp := range d.Said {
		for _, pt := range parts {
			if pt.first && pt.e.Ref() == sp.Ref {
				severity := sp.Severity
				if severity != "warning" {
					severity = "error"
				}
				add(pt.file, pt.line, severity, validatorProblem{Message: sp.Message, Field: sp.Field}.text(sp.Ref, sp.Plugin))
			}
		}
	}

	// Names given twice among the files; refs to entities neither in the
	// files nor in the catalog.
	out := []checkEntity{}
	at := map[string]doc{}
	var existing []*Entity
	for _, d := range docs {
		ref := d.e.Ref()
		if first, dup := at[ref]; dup {
			add(d.file, d.line, "error", "duplicate entity "+ref+", already defined in "+first.file+":"+itoa(first.line))
			continue
		}
		at[ref] = d
		ce := checkEntity{Ref: ref, File: d.file, Line: d.line}
		// A curated file wins over a synced or observed definition, so
		// only a curated one clashes.
		if old := x.get(ref); old != nil && old.precedence == curated {
			ce.Existing = &checkExisting{Source: old.Source, Line: old.Line}
			existing = append(existing, old)
		}
		out = append(out, ce)
	}
	for _, d := range docs {
		for _, l := range d.e.links {
			if _, ok := at[l.target]; !ok && x.get(l.target) == nil {
				add(d.file, d.line, "error", "spec."+l.field+" of "+d.e.Ref()+" refers to missing entity "+l.target)
			}
		}
	}
	// The rules of the plugins that own the kinds. A validator that cannot
	// be asked fails the check: what it would have said is unknown.
	var proposed []*Entity
	for _, d := range docs {
		if at[d.e.Ref()].e == d.e {
			proposed = append(proposed, d.e)
		}
	}
	// What a proposed entity is inside is through the proposal first,
	// which may move it or what holds it, then the catalog.
	ancestors := func(e *Entity) []string {
		a, _ := ancestorsOf(e, func(ref string) *Entity {
			if d, ok := at[ref]; ok {
				return d.e
			}
			return x.get(ref)
		})
		return a
	}
	if len(proposed) > 0 {
		vs, err := s.listValidators(r.Context())
		if err != nil {
			add("", 0, "error", "cannot list entity validators: "+err.Error())
		}
		for _, v := range vs {
			name := v.Name
			got, err := s.runValidator(r.Context(), name, "check", callerIdentity(r), proposed, ancestors)
			if err != nil {
				add("", 0, "error", "entity validator "+name+" unavailable: "+err.Error())
				continue
			}
			for _, e := range proposed {
				d := at[e.Ref()]
				for _, p := range got[e.Ref()] {
					add(d.file, d.line, cmp.Or(p.Severity, "error"), p.text(e.Ref(), name))
				}
			}
		}
	}
	// Of an entity the caller may not read, only that it exists.
	if id := callerIdentity(r); id != "" && len(existing) > 0 {
		rs, err := s.readable(r.Context(), id, x, existing, "")
		if err != nil {
			permissionUnavailable(w)
			return
		}
		for i := range out {
			if e := out[i].Existing; e != nil && !rs.can(x.get(out[i].Ref)) {
				*e = checkExisting{}
			}
		}
	}
	answer := map[string]any{"entities": out, "problems": problems}
	// What the files change of the fields filled in on the catalog's other
	// entities, such as a changed rule's, when the files hold a provider's
	// inputs and every provider answered: of a provider not asked, what
	// would change is unknown. Only entities the caller may read count.
	if d.others != nil && !d.failed {
		show := func(*Entity) bool { return true }
		if id := callerIdentity(r); id != "" {
			var ents []*Entity
			for ref := range d.others {
				if e := x.get(ref); e != nil {
					ents = append(ents, e)
				}
			}
			rs, err := s.readable(r.Context(), id, x, ents, "")
			if err != nil {
				permissionUnavailable(w)
				return
			}
			show = rs.can
		}
		effects := defaultsEffects(x, d.others, show)
		for i, c := range effects {
			if d, ok := at[c.Rule]; ok && c.Rule != "" {
				effects[i].File, effects[i].Line = d.file, d.line
			}
		}
		answer["defaults"] = effects
	}
	writeJSON(w, http.StatusOK, answer)
}
