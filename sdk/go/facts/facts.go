// Package facts lets a plugin offer what it knows about catalog entities
// (fact-source.v1), such as when a service was last deployed. Scorecards
// measure entities with it:
//
//	src := &facts.Source{
//		Facts: func() []facts.Fact {
//			return []facts.Fact{{
//				Name: "vulnerabilities.critical", Title: "Critical vulnerabilities",
//				Description: "Critical vulnerabilities the last scan found.",
//				Type:        facts.Number, Kinds: []string{"component"}, MaxAge: 48 * time.Hour,
//			}}
//		},
//		Read: func(ctx context.Context, q facts.Query) (*facts.Answer, error) { ... },
//	}
//	src.Routes(mux)
//
// The manifest lists Capability in provides, and Changed in events.provides
// when the plugin publishes changes.
//
// Source checks the requests and that each value has its fact's type, so
// Read only looks things up. A fact that is not known is left out of the
// answer; nil as the value says that the plugin looked and there is none.
package facts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"regexp"
	"slices"
	"time"

	speccatalog "kigumi.sadman.xyz/kigumi/spec/catalog"
)

// Capability is the contract, and Changed its event: a fact about its
// subject, an entity, changed.
const (
	Capability = "fact-source.v1"
	Changed    = "fact-source.facts.changed.v1"
)

// The contract's limits: entities and facts of one query, facts of one
// provider, and what a value can hold.
const (
	MaxEntities   = 100
	MaxFacts      = 200
	MaxText       = 1024
	MaxItems      = 100
	MaxItemText   = 256
	maxFailure    = 300
	maxBody       = 1 << 20
	minAge        = time.Minute
	maxAge        = 365 * 24 * time.Hour
	maxEntityText = 512
)

// Type is the type of a fact's values.
type Type string

// The types. A Time is a time.Time in Go, and Strings a []string.
const (
	Boolean Type = "boolean"
	Number  Type = "number"
	String  Type = "string"
	Time    Type = "time"
	Strings Type = "strings"
)

// Types are all of them.
var Types = []Type{Boolean, Number, String, Time, Strings}

// NameRE is a fact's name: what it is about and its name, as in
// vulnerabilities.critical.
var NameRE = regexp.MustCompile(`^[a-z][A-Za-z0-9]{0,31}\.[a-z][A-Za-z0-9]{0,63}$`)

// Fact is a fact a plugin offers. Its name says what it is about, never the
// tool, so that another plugin can offer the same one.
type Fact struct {
	Name        string
	Title       string
	Description string
	Type        Type
	Unit        string   // what a Number counts or measures
	Kinds       []string // the kind refs of the entities it is about
	// MaxAge is how long after Value.ObservedAt a value still counts.
	MaxAge time.Duration
	// Sensitive says that not everyone who can read the entity can see the
	// value.
	Sensitive bool
	// SelfReported says that the value is what the entity's owner says.
	SelfReported bool
}

// Check says why f is not a fact the contract takes.
func (f Fact) Check() error {
	switch {
	case !NameRE.MatchString(f.Name):
		return fmt.Errorf("%q is not a fact's name, such as vulnerabilities.critical", f.Name)
	case f.Title == "" || f.Description == "":
		return fmt.Errorf("%s: a title and a description are required", f.Name)
	case !slices.Contains(Types, f.Type):
		return fmt.Errorf("%s: type %q is not one of %v", f.Name, f.Type, Types)
	case len(f.Kinds) == 0:
		return fmt.Errorf("%s: the kinds it is about are required", f.Name)
	case f.MaxAge < minAge || f.MaxAge > maxAge:
		return fmt.Errorf("%s: maxAge is a minute to a year", f.Name)
	}
	return nil
}

type factJSON struct {
	Name          string   `json:"name"`
	Title         string   `json:"title"`
	Description   string   `json:"description"`
	Type          Type     `json:"type"`
	Unit          string   `json:"unit,omitempty"`
	Kinds         []string `json:"kinds"`
	MaxAgeSeconds int64    `json:"maxAgeSeconds"`
	Sensitive     bool     `json:"sensitive,omitempty"`
	SelfReported  bool     `json:"selfReported,omitempty"`
}

// MarshalJSON writes f as the contract has it.
func (f Fact) MarshalJSON() ([]byte, error) {
	return json.Marshal(factJSON{f.Name, f.Title, f.Description, f.Type, f.Unit, f.Kinds, int64(f.MaxAge / time.Second), f.Sensitive, f.SelfReported})
}

// UnmarshalJSON reads what MarshalJSON writes.
func (f *Fact) UnmarshalJSON(b []byte) error {
	var j factJSON
	if err := json.Unmarshal(b, &j); err != nil {
		return err
	}
	*f = Fact{j.Name, j.Title, j.Description, j.Type, j.Unit, j.Kinds, time.Duration(min(j.MaxAgeSeconds, int64(maxAge/time.Second)+1)) * time.Second, j.Sensitive, j.SelfReported}
	return nil
}

// Query is what is asked: these facts of these entities.
type Query struct {
	Entities []string `json:"entities"` // full refs, kindref:namespace/name
	Facts    []string `json:"facts"`    // only ones the plugin offers
}

// Value is a fact of one entity.
type Value struct {
	Name string `json:"name"`
	// Value is a bool, a number, a string, a time.Time or a []string, as
	// the fact's type, or nil when there is none.
	Value any `json:"value"`
	// ObservedAt is when the plugin last knew it to be so.
	ObservedAt time.Time `json:"observedAt"`
	URL        string    `json:"url,omitempty"` // where people can see it
}

// EntityFacts are what is known about one entity.
type EntityFacts struct {
	Entity string  `json:"entity"`
	Facts  []Value `json:"facts"`
}

// Failure is an entity whose facts could not be read now. People see
// Message: no secrets, addresses or errors as they came.
type Failure struct {
	Entity  string `json:"entity"`
	Message string `json:"message"`
}

// Answer is what the plugin knows. An entity it knows nothing about is in
// neither list.
type Answer struct {
	Items    []EntityFacts `json:"items"`
	Failures []Failure     `json:"failures,omitempty"`
}

// Source serves fact-source.v1.
type Source struct {
	// Facts are the facts the plugin offers, whether or not its tool can be
	// reached.
	Facts func() []Fact
	// Read looks up values. An error says that nothing can be answered now.
	Read func(ctx context.Context, q Query) (*Answer, error)
}

// Routes serves the capability on mux, behind the plugin's token check.
func (s *Source) Routes(mux *http.ServeMux) {
	base := "/_kigumi/cap/" + Capability
	mux.HandleFunc("GET "+base+"/facts", guard(s.list))
	mux.HandleFunc("POST "+base+"/facts/query", guard(s.query))
}

// guard refuses a call made for a person: what they can see is checked by
// the scorecard.v1 provider, which calls as itself.
func guard(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if len(r.Header.Values("X-Kigumi-Identity")) > 0 {
			writeError(w, http.StatusForbidden, "forbidden", "only the scorecard.v1 provider can call this, as itself")
			return
		}
		h(w, r)
	}
}

func (s *Source) list(w http.ResponseWriter, r *http.Request) {
	items := []Fact{}
	for _, f := range s.Facts() {
		if err := f.Check(); err != nil {
			slog.ErrorContext(r.Context(), "leaving out a fact that the contract does not take", "err", err)
			continue
		}
		items = append(items, f)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Source) query(w http.ResponseWriter, r *http.Request) {
	var q Query
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&q); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", `want {"entities": [...], "facts": [...]}`)
		return
	}
	if err := q.check(); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	offered := map[string]Fact{}
	for _, f := range s.Facts() {
		if f.Check() == nil {
			offered[f.Name] = f
		}
	}
	q.Facts = slices.DeleteFunc(q.Facts, func(n string) bool { _, ok := offered[n]; return !ok })
	out := &Answer{Items: []EntityFacts{}}
	if len(q.Facts) > 0 {
		ans, err := s.Read(r.Context(), Query{slices.Clone(q.Entities), slices.Clone(q.Facts)})
		if err != nil {
			slog.WarnContext(r.Context(), "cannot read facts", "err", err)
			writeError(w, http.StatusServiceUnavailable, "source_unavailable", "the facts can't be read right now")
			return
		}
		if ans != nil {
			out = tidy(r.Context(), ans, q, offered)
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (q Query) check() error {
	if n := len(q.Entities); n < 1 || n > MaxEntities {
		return fmt.Errorf("entities is 1 to %d", MaxEntities)
	}
	if n := len(q.Facts); n < 1 || n > MaxFacts {
		return fmt.Errorf("facts is 1 to %d", MaxFacts)
	}
	seen := map[string]bool{}
	for _, e := range q.Entities {
		if full, err := speccatalog.ParseRef(e, ""); err != nil || full != e || len(e) > maxEntityText {
			return fmt.Errorf("entities: %.80q is not a full entity ref, kind:namespace/name", e)
		}
		if seen[e] {
			return errors.New("entities: each once")
		}
		seen[e] = true
	}
	for _, f := range q.Facts {
		if !NameRE.MatchString(f) {
			return fmt.Errorf("facts: %.80q is not a fact's name, such as vulnerabilities.critical", f)
		}
		if seen[f] {
			return errors.New("facts: each once")
		}
		seen[f] = true
	}
	return nil
}

// tidy is ans as the contract takes it: only what was asked, once, with
// values of their facts' types. What is wrong is a bug of the plugin, so it
// is logged and left out, which makes it unknown.
func tidy(ctx context.Context, ans *Answer, q Query, offered map[string]Fact) *Answer {
	asked := map[string]bool{}
	for _, e := range q.Entities {
		asked[e] = true
	}
	out := &Answer{Items: []EntityFacts{}}
	for _, it := range ans.Items {
		if !asked[it.Entity] {
			continue
		}
		delete(asked, it.Entity)
		vs, seen := []Value{}, map[string]bool{}
		for _, v := range it.Facts {
			if seen[v.Name] || !slices.Contains(q.Facts, v.Name) {
				continue
			}
			seen[v.Name] = true
			if err := v.check(offered[v.Name].Type); err != nil {
				slog.ErrorContext(ctx, "leaving out a fact's value that the contract does not take", "fact", v.Name, "entity", it.Entity, "err", err)
				continue
			}
			v.ObservedAt = v.ObservedAt.UTC()
			vs = append(vs, v)
		}
		out.Items = append(out.Items, EntityFacts{it.Entity, vs})
	}
	for _, e := range q.Entities {
		asked[e] = true
	}
	for _, f := range ans.Failures {
		if !asked[f.Entity] {
			continue
		}
		delete(asked, f.Entity)
		if r := []rune(f.Message); len(r) > maxFailure {
			f.Message = string(r[:maxFailure-1]) + "…"
		} else if len(r) == 0 {
			f.Message = "The facts can't be read right now."
		}
		out.Failures = append(out.Failures, f)
	}
	return out
}

func (v Value) check(t Type) error {
	if v.ObservedAt.IsZero() {
		return errors.New("no observedAt")
	}
	if v.Value == nil {
		return nil
	}
	b, err := json.Marshal(v.Value)
	if err != nil {
		return err
	}
	_, err = Decode(t, b)
	return err
}

// Decode reads a value of type t from its JSON: a bool, a float64, a string,
// a time.Time or a []string, or nil for null.
func Decode(t Type, b []byte) (any, error) {
	var raw any
	if err := json.Unmarshal(b, &raw); err != nil {
		return nil, err
	}
	switch x := raw.(type) {
	case nil:
		return nil, nil
	case bool:
		if t == Boolean {
			return x, nil
		}
	case float64:
		if t == Number && !math.IsInf(x, 0) && !math.IsNaN(x) {
			return x, nil
		}
	case string:
		switch t {
		case String:
			if len([]rune(x)) > MaxText {
				return nil, fmt.Errorf("longer than %d characters", MaxText)
			}
			return x, nil
		case Time:
			at, err := time.Parse(time.RFC3339, x)
			if err != nil {
				return nil, errors.New("not an RFC 3339 time")
			}
			return at, nil
		}
	case []any:
		if t != Strings {
			break
		}
		if len(x) > MaxItems {
			return nil, fmt.Errorf("more than %d items", MaxItems)
		}
		out := make([]string, 0, len(x))
		for _, i := range x {
			s, ok := i.(string)
			if !ok || len([]rune(s)) > MaxItemText {
				return nil, fmt.Errorf("an item is not a string of at most %d characters", MaxItemText)
			}
			out = append(out, s)
		}
		return out, nil
	}
	return nil, fmt.Errorf("not of type %s", t)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, code int, errCode, msg string) {
	writeJSON(w, code, map[string]any{"error": map[string]string{"code": errCode, "message": msg}})
}
