package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/core"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
)

const storeKind = "secretstore"

// store is a SecretStore of the catalog. Refs are in lower case throughout,
// as the catalog compares them.
type store struct {
	Ref, Title, Owner string
	Shared            []string
	Connection        string
	Spec              json.RawMessage
	// place is where its secrets are: what is remembered of them holds
	// for one place alone, so a store that moves starts anew.
	place string
}

// usable reports whether the entities of owner can use the store: it is
// theirs, or shared with them.
func (s *store) usable(owner string) bool {
	return owner != "" && (owner == s.Owner || slices.Contains(s.Shared, owner))
}

// named is one place where an entity names a secret.
type named struct {
	Field string // spec.credentials.read
	Name  string // its name in a map, such as a Workflow's secrets; else ""
	Store string
	Key   string
	Prop  string
}

// folder is one of an entity's secretPaths.
type folder struct{ Store, Path string }

// entity is one that names secrets.
type entity struct {
	Ref, Owner string
	InstanceOf string // what an instance is one of
	Refs       []named
	Folders    []folder
}

// kindFields say where the documents of one kind and apiVersion name
// secrets.
type kindFields struct {
	kind    string // the kind ref
	refs    []string
	folders bool
}

// index is what the catalog has of secrets, read as the plugin. It decides
// what an owner can use and who uses a secret; what a person can see is
// always asked for that person.
type index struct {
	kinds    map[string]kindFields // by apiVersion and kind, see kindKey
	stores   map[string]*store
	entities map[string]*entity
	uses     map[string][]*entity // by store, those whose owner can use it
}

func kindKey(apiVersion, kind string) string { return apiVersion + " " + strings.ToLower(kind) }

// document is an entity as the catalog answers it.
type document struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Metadata   struct {
		Name      string `json:"name"`
		Namespace string `json:"namespace"`
		Title     string `json:"title"`
	} `json:"metadata"`
	Spec json.RawMessage `json:"spec"`
}

func (d *document) ref() string {
	ns := d.Metadata.Namespace
	if ns == "" {
		ns = "default"
	}
	return strings.ToLower(entitymatch.KindRef(d.APIVersion, d.Kind) + ":" + ns + "/" + d.Metadata.Name)
}

func readDocument(raw json.RawMessage) (*document, error) {
	var d document
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil, err
	}
	if d.Kind == "" || d.Metadata.Name == "" {
		return nil, fmt.Errorf("no kind or name")
	}
	return &d, nil
}

func (d *document) store() *store {
	var sp struct {
		Owner      string            `json:"owner"`
		SharedWith []string          `json:"sharedWith"`
		Connection string            `json:"connection"`
		Path       string            `json:"path"`
		Parameters map[string]string `json:"parameters"`
	}
	json.Unmarshal(d.Spec, &sp) // one that isn't a store's has no owner, so nobody uses it
	st := &store{Ref: d.ref(), Title: d.Metadata.Title, Owner: strings.ToLower(sp.Owner), Connection: sp.Connection, Spec: d.Spec}
	for _, g := range sp.SharedWith {
		st.Shared = append(st.Shared, strings.ToLower(g))
	}
	place, _ := json.Marshal([]any{st.Ref, st.Owner, sp.Connection, sp.Path, sp.Parameters}) // maps in key order
	st.place = string(place)
	return st
}

// entity reads where d names secrets, by its kind's fields.
func (d *document) entity(kinds map[string]kindFields) *entity {
	k, ok := kinds[kindKey(d.APIVersion, d.Kind)]
	if !ok {
		return nil
	}
	var spec map[string]any
	json.Unmarshal(d.Spec, &spec)
	owner, _ := spec["owner"].(string)
	of, _ := spec["instanceOf"].(string)
	e := &entity{Ref: d.ref(), Owner: strings.ToLower(owner), InstanceOf: strings.ToLower(of)}
	for _, path := range k.refs {
		walk(spec, strings.Split(path, "."), "spec", "", func(at, name string, v any) {
			m, _ := v.(map[string]any)
			st, _ := m["store"].(string)
			key, _ := m["key"].(string)
			prop, _ := m["property"].(string)
			if key != "" {
				e.Refs = append(e.Refs, named{at, name, strings.ToLower(st), key, prop})
			}
		})
	}
	if k.folders {
		walk(spec, []string{"secretPaths[]"}, "spec", "", func(_, _ string, v any) {
			m, _ := v.(map[string]any)
			st, _ := m["store"].(string)
			p, _ := m["path"].(string)
			if p != "" {
				e.Folders = append(e.Folders, folder{strings.ToLower(st), p})
			}
		})
	}
	return e
}

// walk calls each with every value at path, steps such as credentials,
// items[] (each item) and secrets{} (each value of a map), and where it is.
func walk(v any, path []string, at, name string, each func(at, name string, v any)) {
	if len(path) == 0 {
		each(at, name, v)
		return
	}
	m, ok := v.(map[string]any)
	if !ok {
		return
	}
	step := path[0]
	if key, ok := strings.CutSuffix(step, "[]"); ok {
		items, _ := m[key].([]any)
		for i, it := range items {
			walk(it, path[1:], at+"."+key+"["+strconv.Itoa(i)+"]", name, each)
		}
		return
	}
	if key, ok := strings.CutSuffix(step, "{}"); ok {
		in, _ := m[key].(map[string]any)
		for _, k := range slices.Sorted(maps.Keys(in)) {
			walk(in[k], path[1:], at+"."+key+"."+k, k, each)
		}
		return
	}
	if in, ok := m[step]; ok {
		walk(in, path[1:], at+"."+step, name, each)
	}
}

// fetchIndex reads every SecretStore, and every entity of a kind that can
// name a secret.
func (s *server) fetchIndex(ctx context.Context) (*index, bool, error) {
	x := &index{kinds: map[string]kindFields{}, stores: map[string]*store{}, entities: map[string]*entity{}, uses: map[string][]*entity{}}
	var ans struct {
		Items []struct {
			Ref      string `json:"ref"`
			Name     string `json:"name"`
			Versions []struct {
				APIVersion string   `json:"apiVersion"`
				SecretRefs []string `json:"secretRefs"`
				RefFields  []struct {
					Name string `json:"name"`
				} `json:"refFields"`
			} `json:"versions"`
		} `json:"items"`
	}
	if err := s.calls().JSON(ctx, core.Request{Path: core.Path("catalog.v1", "", "/kinds")}, &ans); err != nil {
		return nil, false, err
	}
	list := map[string]bool{storeKind: true}
	for _, k := range ans.Items {
		for _, v := range k.Versions {
			f := kindFields{kind: strings.ToLower(k.Ref), refs: v.SecretRefs}
			for _, r := range v.RefFields {
				f.folders = f.folders || r.Name == "secretPaths[].store"
			}
			if len(f.refs) > 0 || f.folders {
				x.kinds[kindKey(v.APIVersion, k.Name)] = f
				list[f.kind] = true
			}
		}
	}
	complete := true
	for _, kind := range slices.Sorted(maps.Keys(list)) {
		ok, err := s.catalog.List(ctx, catalog.Query{Kind: kind}, "", func(raw json.RawMessage) {
			d, err := readDocument(raw)
			if err != nil {
				return
			}
			if kind == storeKind {
				st := d.store()
				x.stores[st.Ref] = st
			} else if e := d.entity(x.kinds); e != nil && len(e.Refs)+len(e.Folders) > 0 {
				x.entities[e.Ref] = e
			}
		})
		if err != nil {
			return nil, false, err
		}
		complete = complete && ok
	}
	for _, name := range slices.Sorted(maps.Keys(x.entities)) {
		e := x.entities[name]
		in := map[string]bool{}
		for _, r := range e.Refs {
			in[r.Store] = true
		}
		for _, f := range e.Folders {
			in[f.Store] = true
		}
		for st := range in {
			if x.stores[st] != nil && x.stores[st].usable(e.Owner) {
				x.uses[st] = append(x.uses[st], e)
			}
		}
	}
	return x, complete, nil
}

// kindRefs are the kinds whose entities can name a secret, sorted.
func (x *index) kindRefs() []string {
	var out []string
	for _, k := range x.kinds {
		out = append(out, k.kind)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// concerns reports whether a change can change the index.
func (x *index) concerns(c catalog.Change) bool {
	if x == nil || c.Of(storeKind) {
		return true
	}
	for _, k := range x.kinds {
		if c.Of(k.kind) {
			return true
		}
	}
	return false
}

// users are the entities that name key of the store, or a folder it is in.
func (x *index) users(st, key string) []string {
	var out []string
	for _, e := range x.uses[st] {
		if slices.ContainsFunc(e.Refs, func(r named) bool { return r.Store == st && r.Key == key }) ||
			slices.ContainsFunc(e.Folders, func(f folder) bool { return f.Store == st && under(key, f.Path) }) {
			out = append(out, e.Ref)
		}
	}
	return out
}

// under reports whether path is root or in it, by whole names.
func under(path, root string) bool {
	return root == "" || path == root || strings.HasPrefix(path, root+"/")
}

// loadIndex answers the index, or the request with 503 while the catalog
// has not read every source: a store missing from it could still come.
func (s *server) loadIndex(w http.ResponseWriter, r *http.Request) *index {
	x, complete := s.index.Load(r.Context())
	if !complete {
		w.Header().Set("Retry-After", "5")
		writeError(w, http.StatusServiceUnavailable, "catalog_unavailable", "the catalog is unavailable right now")
		return nil
	}
	return x
}
