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
	// usedEvery is how precisely last use is kept: a token's last use is
	// written down at most this often, so busy tokens cost no writes.
	usedEvery = time.Minute
)

var (
	errTooMany  = errors.New("too many tokens")
	errNoKey    = errors.New("no token key")
	errNotFound = errors.New("no such token")
	errEnded    = errors.New("the token has ended")
)

// Why a token ended. A token that ended is never in force again; it is
// kept, without where it was last used from, for the history.
const (
	endRevoked = "revoked" // by its owner or an administrator (endedBy)
	endLeaked  = "leaked"  // reported leaked: by whoever held it, or a user (endedBy) who revoked it as leaked
	endExpired = "expired"
	endUnused  = "unused"  // not used for maxIdleDays
	endRemoved = "removed" // its service account left the catalog
	// endReplaced is a command-line tool's token ended by signing the tool
	// in again on the same machine (cli-login.v1), endSignedOut one ended
	// by signing it out; both by its owner.
	endReplaced  = "replaced"
	endSignedOut = "signed-out"
)

// endReasons are every reason a token ends for, as the API and the pages
// name them.
var endReasons = []string{endRevoked, endLeaked, endExpired, endUnused, endRemoved, endReplaced, endSignedOut}

// owner is the user a token acts as. Name and email, as they were when the
// owner last used this plugin's pages, are for lists only: core gives a
// token's requests its owner's groups and profile as it knows them now.
type owner struct {
	Sub   string `json:"sub"`
	Name  string `json:"name,omitempty"`
	Email string `json:"email,omitempty"`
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
	Scopes      []string `json:"scopes,omitempty"`
	Permissions []string `json:"permissions,omitempty"`
	Owner       owner    `json:"owner"`
	// CreatedBy is the user who made the token: its owner, for a token of
	// one's own.
	CreatedBy owner     `json:"createdBy,omitzero"`
	Created   time.Time `json:"created"`
	Expires   time.Time `json:"expires"`
	LastUsed  time.Time `json:"lastUsed,omitzero"`
	LastFrom  client    `json:"lastFrom,omitzero"` // where it was last used from
	// Ended is when the token was ended, why (EndReason) and by whom
	// (EndedBy, a user ref, when a user did). An expired token, or one
	// unused until a sweep notes it, has no Ended: end says.
	Ended     time.Time `json:"ended,omitzero"`
	EndReason string    `json:"endReason,omitempty"`
	EndedBy   string    `json:"endedBy,omitempty"`
	// Client is the command-line tool the token was made for by signing it
	// in, when it was.
	Client *tool `json:"client,omitempty"`
	// Federated is the platform token it was exchanged for
	// (token-exchange.v1), when it was.
	Federated *federated `json:"federated,omitempty"`
	// Warned is the warning day (notify.expiryWarningDays) its owner was
	// last told it stops within; 0 for none.
	Warned int `json:"warned,omitempty"`
}

// tool is a command-line tool a token was made for by signing it in
// (cli-login.v1): its kind (cli), its name, the machine it runs on and how
// the person approved it (loopback or device).
type tool struct {
	Kind string `json:"kind"`
	Name string `json:"name,omitempty"`
	Host string `json:"host"`
	Flow string `json:"flow"`
}

// federated is the platform token a token was exchanged for: the issuer
// (its name here and its iss), the token's subject, the account's trust
// rule that accepted it and the claims that rule matched on.
type federated struct {
	Issuer string            `json:"issuer"`
	Iss    string            `json:"iss"`
	Sub    string            `json:"sub,omitempty"`
	Rule   string            `json:"rule"`
	Claims map[string]string `json:"claims,omitempty"`
}

// client is where a request came from, as core reports it.
type client struct {
	IP        string `json:"ip,omitempty"`
	UserAgent string `json:"userAgent,omitempty"`
}

// ending is when, why and by whom a token ended or will end.
type ending struct {
	At     time.Time
	Reason string
	By     string
}

// end answers how r ended by now, when it has, with tokens stopping when
// unused for maxIdle (0: never).
func (r *record) end(now time.Time, maxIdle time.Duration) (ending, bool) {
	switch {
	case !r.Ended.IsZero():
		return ending{r.Ended, r.EndReason, r.EndedBy}, true
	case maxIdle > 0 && !now.Before(r.idleAt(maxIdle)) && r.idleAt(maxIdle).Before(r.Expires):
		return ending{r.idleAt(maxIdle), endUnused, ""}, true
	case !now.Before(r.Expires):
		return ending{r.Expires, endExpired, ""}, true
	}
	return ending{}, false
}

// idleAt is when r stops unless used again: maxIdle after its last use, or
// after it was made when it never was.
func (r *record) idleAt(maxIdle time.Duration) time.Time {
	last := r.LastUsed
	if last.Before(r.Created) {
		last = r.Created
	}
	return last.Add(maxIdle)
}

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

	// maxIdle is how long a token may go unused (0: for ever), history how
	// long an ended token is kept, from when it ended.
	maxIdle time.Duration
	history time.Duration
	// fedHistory is history for exchanged tokens, which come by the
	// hundred and matter for less long.
	fedHistory time.Duration
	issuers    []string // federation.issuers' names, for exchanged_tokens_active

	mu     sync.Mutex
	keys   []hmacKey // the current key, then previous ones
	byID   map[string]*record
	byHash map[string]*record
	dirty  bool // last use changed since the file was written

	metrics *storeMetrics // see metrics.go
}

// openStore loads dir's tokens.json, if there is one.
func openStore(dir string) (*store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	s := &store{path: filepath.Join(dir, tokensFileName), now: time.Now, byID: map[string]*record{}, byHash: map[string]*record{},
		history: defaultHistoryDays * day, fedHistory: defaultFederationHistory * day}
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

// setLimits sets how long a token may go unused and how long one is kept
// after it ended.
func (s *store) setLimits(maxIdle, history time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.maxIdle, s.history = maxIdle, history
}

// setFederatedHistory sets how long an exchanged token is kept after it
// ended, and the issuers it may come from.
func (s *store) setFederatedHistory(d time.Duration, issuers []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fedHistory, s.issuers = d, issuers
	s.countActive()
}

// ended answers how r ended, when it has; the caller holds mu.
func (s *store) ended(r *record) (ending, bool) { return r.end(s.now(), s.maxIdle) }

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
		if _, ended := s.ended(r); ended {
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

// find answers the record of the token tok, ended or not, without noting
// a use.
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
// its owner has max tokens in force already: exchanged tokens
// (token-exchange.v1) and others are counted apart, so a busy pipeline
// does not stop its team making tokens. The owner's tokens in force
// that replace selects (nil for none) end as replaced, by the owner, in the
// same write, and do not count; create answers them as they were.
func (s *store) create(r *record, tok string, max int, replace func(*record) bool) ([]record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.keys) == 0 {
		return nil, errNoKey
	}
	r.Hash, r.Key = s.keys[0].sum(tok), s.keys[0].id
	now := s.now()
	n := 0
	var old []*record
	for _, o := range s.byID {
		if _, ended := o.end(now, s.maxIdle); o.Owner.Sub != r.Owner.Sub || ended || (o.Federated == nil) != (r.Federated == nil) {
			continue
		}
		if replace != nil && replace(o) {
			old = append(old, o)
			continue
		}
		n++
	}
	if n >= max {
		return nil, errTooMany
	}
	was := make([]record, len(old))
	at := now.UTC().Truncate(time.Second)
	for i, o := range old {
		was[i] = *o
		o.Ended, o.EndReason, o.EndedBy, o.LastFrom = at, endReplaced, r.Owner.Sub, client{}
	}
	s.byID[r.ID], s.byHash[r.Hash] = r, r
	if err := s.save(); err != nil {
		delete(s.byID, r.ID)
		delete(s.byHash, r.Hash)
		for i, o := range old {
			*o = was[i]
		}
		return nil, err
	}
	if s.metrics != nil && r.Federated == nil { // exchanges_total counts the others
		s.metrics.created.WithLabelValues(ownerKind(r)).Inc()
	}
	s.countEnded(endReplaced, len(old))
	s.countActive()
	return was, nil
}

// inForce counts the tokens in force that match selects.
func (s *store) inForce(match func(*record) bool) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, r := range s.byID {
		if _, ended := s.ended(r); !ended && match(r) {
			n++
		}
	}
	return n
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

// rename sets the name of token id, when owner owns it and it has not
// ended, and answers the name it had and the token.
func (s *store) rename(id, owner, name string) (string, record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.byID[id]
	if !ok || r.Owner.Sub != owner {
		return "", record{}, errNotFound
	}
	if _, ended := s.ended(r); ended {
		return "", record{}, errEnded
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

// endTokens ends the tokens in force that match selects, for reason, by
// user by ("" for none), and answers them as they were.
func (s *store) endTokens(match func(*record) bool, reason, by string) ([]record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now().UTC().Truncate(time.Second)
	var ended []*record
	var was []record
	for _, r := range s.byID {
		if _, gone := s.ended(r); !gone && match(r) {
			was = append(was, *r)
			ended = append(ended, r)
			r.Ended, r.EndReason, r.EndedBy, r.LastFrom = now, reason, by, client{}
		}
	}
	if len(ended) == 0 {
		return nil, nil
	}
	if err := s.save(); err != nil {
		for i, r := range ended {
			*r = was[i]
		}
		return nil, err
	}
	s.countEnded(reason, len(ended))
	s.countActive()
	return was, nil
}

// stops answers when r, in force, stops unless revoked: when it expires,
// or sooner when it goes unused for maxIdle (idle).
func (s *store) stops(r *record) (at time.Time, idle bool) {
	s.mu.Lock()
	maxIdle := s.maxIdle
	s.mu.Unlock()
	if maxIdle > 0 && r.idleAt(maxIdle).Before(r.Expires) {
		return r.idleAt(maxIdle), true
	}
	return r.Expires, false
}

// setWarned notes the warning day the owner of token id was told of.
func (s *store) setWarned(id string, days int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.byID[id]
	if !ok {
		return errNotFound
	}
	if r.Warned == days {
		return nil
	}
	was := r.Warned
	r.Warned = days
	if err := s.save(); err != nil {
		r.Warned = was
		return err
	}
	return nil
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

// refresh updates the name and email of o.Sub's tokens, and of the tokens
// o.Sub made, to o's.
func (s *store) refresh(o owner) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	changed := false
	for _, r := range s.byID {
		if r.Owner.Sub == o.Sub && r.Owner != o {
			r.Owner = o
			changed = true
		}
		if r.CreatedBy.Sub == o.Sub && r.CreatedBy != o {
			r.CreatedBy = o
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return s.save()
}

// sweep ends tokens that went unused, so a later maxIdleDays does not
// bring them back, forgets where ended tokens were last used from, deletes
// those that ended more than history ago and writes last use down. It
// answers the tokens it found unused, for the audit log.
func (s *store) sweep() ([]record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	var unused []record
	// Each sweep, so tokens that expired or went unused are not counted.
	defer s.countActive()
	for id, r := range s.byID {
		e, ended := s.ended(r)
		switch {
		case !ended:
			continue
		case now.Sub(e.At) > s.history || r.Federated != nil && now.Sub(e.At) > s.fedHistory:
			delete(s.byID, id)
			delete(s.byHash, r.Hash)
		case r.Ended.IsZero() && e.Reason == endUnused:
			r.Ended, r.EndReason, r.LastFrom = e.At, endUnused, client{}
			unused = append(unused, *r)
		case r.LastFrom != client{}:
			r.LastFrom = client{}
		default:
			continue
		}
		s.dirty = true
	}
	if !s.dirty {
		return unused, nil
	}
	return unused, s.save()
}
