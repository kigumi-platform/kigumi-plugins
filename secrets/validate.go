package main

import (
	"context"
	"encoding/json"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/permissions"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/core"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/secretstore"
)

const (
	maxValidateBody = 32 << 20
	maxProblems     = 50
	validateTime    = 8 * time.Second // for the backends, of the time the catalog gives
)

// problem is entity-validator.v1's.
type problem struct {
	Severity string `json:"severity"`
	Message  string `json:"message"`
	Field    string `json:"field,omitempty"`
}

func (s *server) validatedKinds(w http.ResponseWriter, r *http.Request) {
	x := s.loadIndex(w, r)
	if x == nil {
		return
	}
	kinds := []string{storeKind}
	for _, k := range x.kinds {
		if !slices.Contains(kinds, k.kind) {
			kinds = append(kinds, k.kind)
		}
	}
	slices.Sort(kinds)
	writeJSON(w, http.StatusOK, map[string]any{"items": kinds[:min(len(kinds), 50)], "needsCaller": true})
}

// validate checks that stores are within their connections' limits and that
// entities use only stores their owner can. Whether a secret is there is
// said to a person who can see into the store alone, and so never for the
// catalog's own entities, whose problems every reader sees.
func (s *server) validate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Mode     string            `json:"mode"`
		Entities []json.RawMessage `json:"entities"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxValidateBody)).Decode(&in); err != nil || (in.Mode != "load" && in.Mode != "check") {
		writeError(w, http.StatusBadRequest, "bad_request", `want {"mode": "load" or "check", "entities": [...]}`)
		return
	}
	docs := make([]*document, len(in.Entities))
	for i, raw := range in.Entities {
		d, err := readDocument(raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "entities["+strconv.Itoa(i)+"] isn't an entity")
			return
		}
		docs[i] = d
	}
	x := s.loadIndex(w, r)
	if x == nil {
		return
	}
	check := in.Mode == "check"
	ctx, cancel := context.WithTimeout(r.Context(), validateTime)
	defer cancel()

	found := map[string][]problem{}
	add := func(ref, severity, field, msg string) {
		if len(found[ref]) < maxProblems {
			found[ref] = append(found[ref], problem{severity, msg, field})
		}
	}
	// The proposal's stores stand for the catalog's.
	proposed := map[string]*store{}
	var stores []*store
	for _, d := range docs {
		if d.ref()[:min(len(d.ref()), len(storeKind)+1)] == storeKind+":" {
			st := d.store()
			proposed[st.Ref] = st
			stores = append(stores, st)
		}
	}
	bad, down := s.backends.check(ctx, stores)
	for ref, ps := range bad {
		for _, p := range ps {
			add(ref, p.Severity, p.Field, p.Message)
		}
	}
	if check {
		for _, ref := range down {
			add(ref, "warning", "spec.connection", "Couldn't check this store: its connection is unavailable right now.")
		}
	}
	type wanted struct {
		entity string
		ref    named
	}
	look := map[string][]wanted{} // by store, the secrets to look up
	for _, d := range docs {
		e := d.entity(x.kinds)
		if e == nil {
			continue
		}
		use := func(field, name string) bool {
			st := proposed[name]
			if st == nil {
				st = x.stores[name]
			}
			switch {
			case st == nil:
				// The catalog reports it: a ref to what is not there.
				return false
			case !st.usable(e.Owner):
				add(e.Ref, "error", field+".store", cannotUse(e.Owner))
				return false
			}
			// One that the proposal moves holds other secrets than now.
			return x.stores[name] != nil && st.place == x.stores[name].place
		}
		for _, f := range e.Refs {
			if use(f.Field, f.Store) {
				look[f.Store] = append(look[f.Store], wanted{e.Ref, f})
			}
		}
		for i, f := range e.Folders {
			use("spec.secretPaths["+strconv.Itoa(i)+"]", f.Store)
		}
	}
	if id := r.Header.Get(core.IdentityHeader); check && id != "" && len(look) > 0 {
		var names []string
		for st := range look {
			names = append(names, st)
		}
		slices.Sort(names)
		// The catalog is what asks here, so it can't be asked for the person:
		// core refuses that as a loop. Permissions tell the same.
		read, err := s.allowed(ctx, id, permissions.CatalogEntityRead, names)
		var see map[string]bool
		if err == nil {
			see, err = s.canSee(ctx, id, names)
		}
		if err != nil {
			slog.WarnContext(ctx, "cannot check permissions for proposed entities", "err", err)
			for _, name := range names {
				for _, it := range look[name] {
					add(it.entity, "warning", it.ref.Field, "Couldn't check this secret: permissions can't be checked right now.")
				}
			}
			names = nil
		}
		for _, name := range names {
			if !read[name] || !see[name] {
				continue
			}
			want := look[name]
			ns := make([]secretstore.Name, len(want))
			for j, it := range want {
				ns[j] = secretstore.Name{Key: it.ref.Key, Property: it.ref.Prop}
			}
			got, err := s.backends.lookup(ctx, x.stores[name], ns, freshFor)
			for j, it := range want {
				if got == nil {
					add(it.entity, "warning", it.ref.Field, "Couldn't check this secret: "+refusal(err))
					continue
				}
				v := s.view(got[j])
				switch {
				case v.State == secretstore.Unavailable || v.Stale:
					add(it.entity, "warning", it.ref.Field, "Couldn't check this secret: its store is unavailable right now.")
				case v.State == secretstore.Missing, v.State == secretstore.Deleted, v.State == secretstore.PropertyMissing:
					severity := "warning"
					if s.cfg.Load().missingIsError {
						severity = "error"
					}
					add(it.entity, severity, it.ref.Field, v.Message)
				case v.Message != "":
					add(it.entity, "warning", it.ref.Field, v.Message)
				}
			}
		}
	}
	items := []map[string]any{}
	for _, d := range docs {
		if ps := found[d.ref()]; len(ps) > 0 {
			items = append(items, map[string]any{"ref": d.ref(), "problems": ps})
			delete(found, d.ref())
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}
