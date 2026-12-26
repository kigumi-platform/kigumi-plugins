package main

import (
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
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
		k.Source = file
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
	Ref      string        `json:"ref"`
	Name     string        `json:"name"`
	Group    string        `json:"group"`
	BuiltIn  bool          `json:"builtIn"`
	Versions []versionView `json:"versions"`
}

type versionView struct {
	APIVersion string         `json:"apiVersion"`
	RefFields  []refFieldView `json:"refFields"`
	SecretRefs []string       `json:"secretRefs,omitempty"`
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
	version := func(apiVersion, kind string) versionView {
		v := versionView{APIVersion: apiVersion, RefFields: []refFieldView{}, SecretRefs: x.kinds.SecretRefs(apiVersion, kind)}
		for _, f := range x.kinds.Fields(apiVersion, kind) {
			v.RefFields = append(v.RefFields, refFieldView{f.Name, f.List, f.DefaultKind, f.Allowed, f.Literals, f.Relation, f.Inverse})
		}
		return v
	}
	items := []kindView{}
	for _, k := range catalogspec.Kinds {
		v := kindView{Ref: catalogspec.KindRef(catalogspec.CoreGroup, k), Name: k, Group: catalogspec.CoreGroup, BuiltIn: true}
		for _, av := range catalogspec.CoreAPIVersions() {
			v.Versions = append(v.Versions, version(av, k))
		}
		items = append(items, v)
	}
	at := map[string]int{} // kind ref → index in items
	for _, k := range x.kinds.Extra() {
		i, ok := at[k.Ref()]
		if !ok {
			i, at[k.Ref()] = len(items), len(items)
			items = append(items, kindView{Ref: k.Ref(), Name: k.Name, Group: k.Group})
		}
		items[i].Versions = append(items[i].Versions, version(k.APIVersion(), k.Name))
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
		k, err := x.kindRef(kind)
		if err != nil {
			writeError(w, http.StatusNotFound, "unknown_kind", err.Error())
			return
		}
		kind = k
	}
	b, err := x.kinds.Bundle(kind)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "cannot make the schema")
		return
	}
	w.Header().Set("Content-Type", "application/schema+json")
	w.Write(b)
}
