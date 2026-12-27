package main

import (
	"crypto/sha256"
	"encoding/json"
	"sort"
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

// entityChanges are the changes from old to cur, created and updated in
// cur's order then deleted by ref, or, past maxChangeEvents, one change
// "many" for each kind with a change.
func entityChanges(old, cur *index) []entityChange {
	if old == nil || cur == nil {
		return nil
	}
	was, now := old.prints(), cur.prints()
	var out []entityChange
	kinds := map[string]string{}
	add := func(e *Entity, change string) {
		out = append(out, entityChange{Kind: e.KindRef(), KindName: e.Kind, Namespace: e.Metadata.Namespace, Name: e.Metadata.Name, Change: change})
		kinds[e.KindRef()] = e.Kind
	}
	for _, e := range cur.entities {
		p, ok := was[e.key()]
		switch {
		case !ok:
			add(e, changeCreated)
		case p != now[e.key()]:
			add(e, changeUpdated)
		}
	}
	var gone []*Entity
	for _, e := range old.entities {
		if _, ok := now[e.key()]; !ok {
			gone = append(gone, e)
		}
	}
	sort.Slice(gone, func(i, j int) bool { return gone[i].key() < gone[j].key() })
	for _, e := range gone {
		add(e, changeDeleted)
	}
	if len(out) <= maxChangeEvents {
		return out
	}
	return manyOf(kinds)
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
	changes := entityChanges(old, cur)
	if s.teller != nil {
		s.teller.swapped(cur, changes)
		return
	}
	s.publish(changes)
}

func (s *server) publish(changes []entityChange) {
	if len(changes) == 0 || s.events == nil {
		return
	}
	evs := make([]events.Event, len(changes))
	for i, c := range changes {
		subject := ""
		if c.Change != changeMany {
			subject = c.Kind + ":" + c.Namespace + "/" + c.Name
		}
		evs[i] = events.Event{Type: s.entityChanged(), Subject: subject, Data: c}
	}
	s.events.Publish(evs...)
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
