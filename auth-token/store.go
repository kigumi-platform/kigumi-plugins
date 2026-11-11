package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	tokensFileName = "tokens.json"
	tokensVersion  = 1
	// keepExpired is how long an expired token stays listed, so its owner
	// sees it expired and what it was for, before it is deleted.
	keepExpired = 30 * 24 * time.Hour
	// usedEvery is how precisely last use is kept: a token's last use is
	// written down at most this often, so busy tokens cost no writes.
	usedEvery = time.Minute
)

var (
	errTooMany  = errors.New("too many tokens")
	errNoKey    = errors.New("no token key")
	errNotFound = errors.New("no such token")
)

// owner is the user a token acts as, as they were when they last used
// this plugin's pages. Core resolves groups again with auth.users: catalog.
type owner struct {
	Sub    string   `json:"sub"`
	Name   string   `json:"name,omitempty"`
	Email  string   `json:"email,omitempty"`
	Groups []string `json:"groups"`
}

// record is one token as kept: never the token itself, only its HMAC.
type record struct {
	ID   string `json:"id"`
	Hash string `json:"hash"` // the token's HMAC-SHA256 under Key
	Key  string `json:"key"`  // the id of the key Hash is under
	Hint string `json:"hint"` // the token's first characters, to tell it apart
	Name string `json:"name,omitempty"`
	// Scopes are the plugins the token may read or write, Permissions the
	// only permissions it may be allowed; empty is no limit.
	Scopes      []string  `json:"scopes,omitempty"`
	Permissions []string  `json:"permissions,omitempty"`
	Owner       owner     `json:"owner"`
	Created     time.Time `json:"created"`
	Expires     time.Time `json:"expires"`
	LastUsed    time.Time `json:"lastUsed,omitzero"`
	LastFrom    client    `json:"lastFrom,omitzero"` // where it was last used from
}

// client is where a request came from, as core reports it.
type client struct {
	IP        string `json:"ip,omitempty"`
	UserAgent string `json:"userAgent,omitempty"`
}

func (r *record) expired(now time.Time) bool { return !now.Before(r.Expires) }

type tokenFile struct {
	Version int       `json:"version"`
	Tokens  []*record `json:"tokens"`
}

// store keeps the tokens in tokens.json in the data directory. Creating
// and revoking write the file before they answer; last use is written by
// sweep.
type store struct {
	path string
	now  func() time.Time

	mu     sync.Mutex
	keys   []hmacKey // the current key, then previous ones
	byID   map[string]*record
	byHash map[string]*record
	dirty  bool // last use changed since the file was written
}

// openStore loads dir's tokens.json, if there is one.
func openStore(dir string) (*store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	s := &store{path: filepath.Join(dir, tokensFileName), now: time.Now, byID: map[string]*record{}, byHash: map[string]*record{}}
	b, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	var f tokenFile
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("%s: %w", s.path, err)
	}
	if f.Version != tokensVersion {
		return nil, fmt.Errorf("%s: version %d, want %d", s.path, f.Version, tokensVersion)
	}
	for _, r := range f.Tokens {
		if r == nil || r.ID == "" || r.Hash == "" || r.Key == "" || r.Owner.Sub == "" {
			return nil, fmt.Errorf("%s: a token without id, hash, key or owner", s.path)
		}
		s.byID[r.ID], s.byHash[r.Hash] = r, r
	}
	return s, nil
}

// save writes the file atomically; the caller holds mu.
func (s *store) save() error {
	f := tokenFile{Version: tokensVersion, Tokens: make([]*record, 0, len(s.byID))}
	for _, r := range s.byID {
		f.Tokens = append(f.Tokens, r)
	}
	slices.SortFunc(f.Tokens, func(a, b *record) int { return strings.Compare(a.ID, b.ID) })
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".tokens-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), s.path); err != nil {
		return err
	}
	s.dirty = false
	return nil
}

// setKeys makes keys[0] the key new tokens are hashed with, and the rest
// keys that tokens made before a rotation may still be under.
func (s *store) setKeys(keys []hmacKey) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.keys = keys
	lost := 0
	for _, r := range s.byID {
		if !slices.ContainsFunc(keys, func(k hmacKey) bool { return k.id == r.Key }) {
			lost++
		}
	}
	if lost > 0 {
		slog.Warn("tokens are under a key that is no longer configured and cannot be used; add it to previousKeyFiles to keep them", "tokens", lost)
	}
}

// use answers the token tok, when it is one in force, and notes its use,
// from where when known. A token under a previous key is hashed again under
// the current one.
func (s *store) use(tok string, from client) (record, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for i, k := range s.keys {
		h := k.sum(tok)
		r, ok := s.byHash[h]
		if !ok || r.Key != k.id {
			continue
		}
		if r.expired(now) {
			return record{}, false
		}
		if i > 0 {
			delete(s.byHash, h)
			r.Hash, r.Key = s.keys[0].sum(tok), s.keys[0].id
			s.byHash[r.Hash] = r
			s.dirty = true
		}
		if at := now.UTC().Truncate(usedEvery); at.After(r.LastUsed) {
			r.LastUsed = at
			s.dirty = true
		}
		if from.IP != "" && from != r.LastFrom {
			r.LastFrom = from
			s.dirty = true
		}
		return *r, true
	}
	return record{}, false
}

// find answers the record of the token tok, expired or not, without
// noting a use.
func (s *store) find(tok string) (record, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, k := range s.keys {
		if r, ok := s.byHash[k.sum(tok)]; ok && r.Key == k.id {
			return *r, true
		}
	}
	return record{}, false
}

// create adds r for the token tok, hashed under the current key, unless
// its owner has max tokens in force already.
func (s *store) create(r *record, tok string, max int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.keys) == 0 {
		return errNoKey
	}
	r.Hash, r.Key = s.keys[0].sum(tok), s.keys[0].id
	now := s.now()
	n := 0
	for _, o := range s.byID {
		if o.Owner.Sub == r.Owner.Sub && !o.expired(now) {
			n++
		}
	}
	if n >= max {
		return errTooMany
	}
	s.byID[r.ID], s.byHash[r.Hash] = r, r
	if err := s.save(); err != nil {
		delete(s.byID, r.ID)
		delete(s.byHash, r.Hash)
		return err
	}
	return nil
}

// get answers the token id.
func (s *store) get(id string) (record, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.byID[id]
	if !ok {
		return record{}, false
	}
	return *r, true
}

// rename sets the name of token id, when owner owns it, and answers the
// name it had and the token.
func (s *store) rename(id, owner, name string) (string, record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.byID[id]
	if !ok || r.Owner.Sub != owner {
		return "", record{}, errNotFound
	}
	old := r.Name
	if old == name {
		return old, *r, nil
	}
	r.Name = name
	if err := s.save(); err != nil {
		r.Name = old
		return "", record{}, err
	}
	return old, *r, nil
}

// revoke deletes the tokens match selects and answers them.
func (s *store) revoke(match func(*record) bool) ([]record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var gone []record
	for id, r := range s.byID {
		if match(r) {
			gone = append(gone, *r)
			delete(s.byID, id)
			delete(s.byHash, r.Hash)
		}
	}
	if len(gone) == 0 {
		return nil, nil
	}
	if err := s.save(); err != nil {
		for i := range gone {
			r := gone[i]
			s.byID[r.ID], s.byHash[r.Hash] = &r, &r
		}
		return nil, err
	}
	return gone, nil
}

// list answers the tokens match selects, newest first.
func (s *store) list(match func(*record) bool) []record {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []record{}
	for _, r := range s.byID {
		if match(r) {
			out = append(out, *r)
		}
	}
	slices.SortFunc(out, func(a, b record) int {
		if c := b.Created.Compare(a.Created); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out
}

// refresh updates the name, email and groups of o.Sub's tokens to o's.
func (s *store) refresh(o owner) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	changed := false
	for _, r := range s.byID {
		if r.Owner.Sub == o.Sub && (r.Owner.Name != o.Name || r.Owner.Email != o.Email || !slices.Equal(r.Owner.Groups, o.Groups)) {
			r.Owner = o
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return s.save()
}

// sweep deletes tokens that expired more than keepExpired ago and writes
// last use down.
func (s *store) sweep() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for id, r := range s.byID {
		if now.Sub(r.Expires) > keepExpired {
			delete(s.byID, id)
			delete(s.byHash, r.Hash)
			s.dirty = true
		}
	}
	if !s.dirty {
		return nil
	}
	return s.save()
}
