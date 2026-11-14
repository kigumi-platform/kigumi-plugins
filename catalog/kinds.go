package main

import (
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

// readKinds reads the schemas of kinds that are not built in (config
// extraKindSchemas): files, or directories of *.yaml, *.yml and *.json
// files, hidden directories skipped, as kigumi catalog validate
// --extra-kind-schemas reads them.
func readKinds(paths []string) ([]catalogspec.Kind, error) {
	var kinds []catalogspec.Kind
	read := func(file string) error {
		b, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		k, err := catalogspec.ParseKind(b)
		if err != nil {
			return fmt.Errorf("%s: %w", file, err)
		}
		kinds = append(kinds, k)
		return nil
	}
	for _, p := range paths {
		fi, err := os.Stat(p)
		if err != nil {
			return nil, err
		}
		if !fi.IsDir() {
			if err := read(p); err != nil {
				return nil, err
			}
			continue
		}
		err = filepath.WalkDir(p, func(path string, d fs.DirEntry, err error) error {
			switch {
			case err != nil:
				return err
			case d.IsDir() && path != p && strings.HasPrefix(d.Name(), "."):
				return filepath.SkipDir
			case d.IsDir():
				return nil
			}
			switch filepath.Ext(path) {
			case ".yaml", ".yml", ".json":
				return read(path)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return kinds, nil
}

type kindView struct {
	Name      string         `json:"name"`
	BuiltIn   bool           `json:"builtIn"`
	Schema    bool           `json:"schema"`
	RefFields []refFieldView `json:"refFields"`
}

type refFieldView struct {
	Name            string   `json:"name"`
	List            bool     `json:"list"`
	DefaultKind     string   `json:"defaultKind"`
	AllowedKinds    []string `json:"allowedKinds,omitempty"`
	Literals        []string `json:"literals,omitempty"`
	Relation        string   `json:"relation"`
	InverseRelation string   `json:"inverseRelation"`
}

// handleKinds lists the built-in kinds and the extra kinds, with their ref
// fields (catalog.v1 listKinds).
func (s *server) handleKinds(w http.ResponseWriter, r *http.Request) {
	x := s.ready(w)
	if x == nil {
		return
	}
	items := []kindView{}
	add := func(name string, builtIn, schema bool) {
		v := kindView{Name: name, BuiltIn: builtIn, Schema: schema, RefFields: []refFieldView{}}
		for _, f := range catalogspec.FieldsOf(name, x.extra) {
			v.RefFields = append(v.RefFields, refFieldView{f.Name, f.List, f.DefaultKind, f.Allowed, f.Literals, f.Relation, f.Inverse})
		}
		items = append(items, v)
	}
	for _, k := range catalogspec.Kinds {
		add(k, true, true)
	}
	for _, k := range x.extra {
		add(k.Name, false, k.HasSchema())
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// handleSchema answers the entity contract with the extra kinds' schemas
// as one JSON Schema, or one kind's (catalog.v1 getSchema).
func (s *server) handleSchema(w http.ResponseWriter, r *http.Request) {
	x := s.ready(w)
	if x == nil {
		return
	}
	kind := r.URL.Query().Get("kind")
	if kind != "" {
		if _, ok := catalogspec.KindOf(kind); !ok && !slices.ContainsFunc(x.extra, func(k catalogspec.Kind) bool { return strings.EqualFold(k.Name, kind) }) {
			writeError(w, http.StatusNotFound, "unknown_kind", "the catalog loads no kind "+strconv.Quote(kind))
			return
		}
	}
	b, err := catalogspec.Bundle(kind, x.extra...)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "cannot make the schema")
		return
	}
	w.Header().Set("Content-Type", "application/schema+json")
	w.Write(b)
}
