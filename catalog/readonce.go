package main

import (
	"crypto/sha256"
	"encoding/json"
)

// Reading a document, and checking it against its kind's schema, is most of
// what building the index takes. When a source answers anew, few of its
// documents have changed, so what was read of the others is used again.

// readOnce is what was read of documents, for one config: both depend on
// its kinds and schema.
type readOnce struct {
	decoded recent[decodedOnce]
	filled  recent[filledOnce]
}

// built is called once an index is built, and forgets the documents it did
// not have.
func (r *readOnce) built() {
	r.decoded.turn()
	r.filled.turn()
}

// recent keeps what was made for the last index, by what it was made of.
type recent[T any] struct{ last, next map[[sha256.Size]byte]T }

func (r *recent[T]) get(key [sha256.Size]byte, read func() T) T {
	if v, ok := r.next[key]; ok {
		return v
	}
	v, ok := r.last[key]
	if !ok {
		v = read()
	}
	if r.next == nil {
		r.next = map[[sha256.Size]byte]T{}
	}
	r.next[key] = v
	return v
}

func (r *recent[T]) turn() { r.last, r.next = r.next, nil }

// asRead is an entity as decodeEntity makes it, which nothing changes:
// building an index adds to an Entity, so each has its own (entity), while
// its metadata, spec and links are shared.
type asRead struct {
	apiVersion, kind string
	metadata         Metadata
	spec             map[string]any
	links            []link
}

func newAsRead(e *Entity) *asRead {
	if e == nil {
		return nil
	}
	return &asRead{e.APIVersion, e.Kind, e.Metadata, e.Spec, e.links}
}

func (a *asRead) entity() *Entity {
	if a == nil {
		return nil
	}
	return &Entity{APIVersion: a.apiVersion, Kind: a.kind, Metadata: a.metadata, Spec: a.spec, links: a.links, Relations: []Relation{}}
}

// decodedOnce is what decodeEntity answered for a document.
type decodedOnce struct {
	as   *asRead
	msgs []string
}

// filledOnce is what fillIn answered for a document and its fills, and what
// the schema says of the result.
type filledOnce struct {
	as       *asRead // nil when nothing was filled in
	defaults []Fill
	msgs     []string
	refused  []refusal
	warnings []string
}

// fillKey names a document with fills.
func fillKey(doc [sha256.Size]byte, fills []pendingFill) [sha256.Size]byte {
	if len(fills) == 0 {
		return doc
	}
	b, _ := json.Marshal(fills)
	return sha256.Sum256(append(doc[:], b...))
}
