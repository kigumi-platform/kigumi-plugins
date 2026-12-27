package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"log/slog"
	"sort"
	"strings"
	"sync"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
)

// The catalog tells core's event hub which entities changed each time it
// swaps in a new index, as catalog.entity.changed.v1 events (the type
// starts with the plugin's name): a hint, for consumers to read the
// entity, or list the kind, again; never the entity itself, which they
// may not be allowed to read in full. A swap that changes more than
// maxChangeEvents entities says so once per kind, change "many": list the
// kind again. The first index after a start tells nothing: consumers list
// then watch, so they have read it.
const (
	entityChangedSuffix = ".entity.changed.v1"
	maxChangeEvents     = 500

	changeCreated = "created"
	changeUpdated = "updated"
	changeDeleted = "deleted"
	changeMany    = "many"
)

func (s *server) entityChanged() string { return s.name + entityChangedSuffix }

// entityChange is an event's data.
type entityChange struct {
	// Kind is the kind ref, such as component or policy.rbac.kigumi;
	// KindName the kind as entities spell it, such as Component or Policy.
	Kind      string `json:"kind"`
	KindName  string `json:"kindName"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name,omitempty"`
	Change    string `json:"change"`
}

// fingerprints are the hashes of the index's entities as catalog.v1
// serves them, by ref, made once per index.
type fingerprints struct {
	once sync.Once
	m    map[string][sha256.Size]byte
}

func (x *index) prints() map[string][sha256.Size]byte {
	x.fp.once.Do(func() {
		x.fp.m = make(map[string][sha256.Size]byte, len(x.entities))
		for _, e := range x.entities {
			b, _ := json.Marshal(e)
			x.fp.m[e.key()] = sha256.Sum256(b)
		}
	})
	return x.fp.m
}

// served is what an index serves, for telling what changed since.
type served struct {
	prints map[string][sha256.Size]byte // by ref
	names  map[string]string            // kind refs with the kind as entities spell it
}

func (x *index) served() served {
	s := served{prints: x.prints(), names: map[string]string{}}
	for _, e := range x.entities {
		s.names[e.KindRef()] = e.Kind
	}
	return s
}

// entityChanges are the changes from old to cur.
func entityChanges(old, cur *index) []entityChange {
	if old == nil || cur == nil {
		return nil
	}
	return changesSince(old.served(), cur)
}

// changesSince are the changes from was to cur, created and updated in
// cur's order then deleted by ref, or, past maxChangeEvents, one change
// "many" for each kind with a change.
func changesSince(was served, cur *index) []entityChange {
	now := cur.prints()
	var out []entityChange
	for _, e := range cur.entities {
		p, ok := was.prints[e.key()]
		if ok && p == now[e.key()] {
			continue
		}
		c := entityChange{Kind: e.KindRef(), KindName: e.Kind, Namespace: e.Metadata.Namespace, Name: e.Metadata.Name, Change: changeUpdated}
		if !ok {
			c.Change = changeCreated
		}
		out = append(out, c)
	}
	var gone []string
	for ref := range was.prints {
		if _, ok := now[ref]; !ok {
			gone = append(gone, ref)
		}
	}
	sort.Strings(gone)
	for _, ref := range gone {
		kind, rest, _ := strings.Cut(ref, ":")
		namespace, name, _ := strings.Cut(rest, "/")
		out = append(out, entityChange{Kind: kind, KindName: was.names[kind], Namespace: namespace, Name: name, Change: changeDeleted})
	}
	return fewer(out)
}

// fewer is changes, or past maxChangeEvents one "many" for each kind.
func fewer(changes []entityChange) []entityChange {
	if len(changes) <= maxChangeEvents {
		return changes
	}
	names := map[string]string{}
	for _, c := range changes {
		names[c.Kind] = c.KindName
	}
	return manyOf(names)
}

// manyOf is a change "many" for each kind of names, kind refs with the kind
// as entities spell it.
func manyOf(names map[string]string) []entityChange {
	refs := make([]string, 0, len(names))
	for k := range names {
		refs = append(refs, k)
	}
	sort.Strings(refs)
	out := make([]entityChange, 0, len(refs))
	for _, k := range refs {
		out = append(out, entityChange{Kind: k, KindName: names[k], Change: changeMany})
	}
	return out
}

// publishChanges tells the hub what changed from old to cur, with several
// replicas once all of them have it (see teller.go).
func (s *server) publishChanges(old, cur *index) {
	if s.teller != nil {
		s.teller.swapped(cur)
		return
	}
	if changes := entityChanges(old, cur); s.events != nil {
		s.events.Publish(s.changeEvents(changes)...)
	}
}

func (s *server) changeEvents(changes []entityChange) []events.Event {
	evs := make([]events.Event, len(changes))
	for i, c := range changes {
		evs[i] = events.Event{Type: s.entityChanged(), Subject: c.ref(), Data: c}
	}
	return evs
}

// ref is the entity that changed, "" for change many.
func (c entityChange) ref() string {
	if c.Change == changeMany {
		return ""
	}
	return c.Kind + ":" + c.Namespace + "/" + c.Name
}

// sendChanges is publishChanges for the teller: it answers once core has
// them, each under its id.
func (s *server) sendChanges(ctx context.Context, changes []entityChange, ids []string) error {
	if s.events == nil {
		return nil
	}
	evs := s.changeEvents(changes)
	for i := range evs {
		evs[i].ID = ids[i]
	}
	err := s.events.Send(ctx, evs...)
	var refused *events.RefusedError
	if errors.As(err, &refused) { // again won't help
		slog.Error("core refused events; dropping them", "err", err, "events", len(evs))
		return nil
	}
	return err
}

// entityChangedType is the manifest's declaration of the event.
func (s *server) entityChangedType() map[string]any {
	return map[string]any{
		"type":       s.entityChanged(),
		"visibility": "plugins",
		// May leave kigumi, to whoever may read the entity; change many is
		// about no entity, so subscribers get a resync instead.
		"export":      map[string]any{"entities": "subject"},
		"description": "Catalog entities were created, updated or deleted: subject is the entity's ref; change many (no subject) means more than 500 changed at once, so list the kind again",
		"schema": map[string]any{
			"type":                 "object",
			"required":             []any{"kind", "kindName", "change"},
			"additionalProperties": false,
			"properties": map[string]any{
				"kind":      map[string]any{"type": "string", "description": "The kind ref, such as component or policy.rbac.kigumi"},
				"kindName":  map[string]any{"type": "string", "description": "The kind as entities spell it, such as Component"},
				"namespace": map[string]any{"type": "string"},
				"name":      map[string]any{"type": "string"},
				"change":    map[string]any{"type": "string", "enum": []any{changeCreated, changeUpdated, changeDeleted, changeMany}},
			},
		},
	}
}
