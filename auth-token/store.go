package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/shortlived"
	records "kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

const (
	// usedEvery is how precisely last use is kept, and how often it is
	// written down, so busy tokens cost few writes.
	usedEvery = time.Minute
	// usedAtOnce is how far the last use written may be behind: a use after
	// longer is written before the token is answered.
	usedAtOnce = time.Hour
)

var (
	errTooMany  = errors.New("too many tokens")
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
	Hash string `json:"-"`    // the token's HMAC-SHA256 under Key
	Key  string `json:"-"`    // the id of the key Hash is under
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
	LastUsed  time.Time `json:"-"`
	LastFrom  client    `json:"-"` // where it was last used from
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

//go:embed migrations/*.sql
var migrationFiles embed.FS

var migrations = records.Join(records.MustLoad(migrationFiles, "migrations"), shortlived.Migrations)

// store keeps the tokens, for every replica. Creating and ending one is
// written before it is answered; last use is kept here and written by flush.
type store struct {
	db     *records.DB
	now    func() time.Time
	shared *shortlived.SharedKey // whether the other replicas have keys too

	mu   sync.Mutex
	keys []hmacKey // the current key, then previous ones
	// maxIdle is how long a token may go unused (0: for ever), history how
	// long an ended token is kept, from when it ended.
	maxIdle time.Duration
	history time.Duration
	// fedHistory is history for exchanged tokens, which come by the
	// hundred and matter for less long.
	fedHistory time.Duration
	issuers    []string           // federation.issuers' names, for exchanged_tokens_active
	uses       map[string]lastUse // by token id, not written yet

	metrics *storeMetrics // see metrics.go
}

// lastUse is when a token was last used, and from where when known.
type lastUse struct {
	at   time.Time
	from client
}

func newStore(db *records.DB) *store {
	return &store{db: db, now: time.Now, shared: shortlived.NewSharedKey(db, "token"), uses: map[string]lastUse{}, history: defaultHistoryDays * day, fedHistory: defaultFederationHistory * day}
}

// setKeys makes keys[0] the key new tokens are hashed with, and the rest
// keys that tokens may be under too: those before a rotation, or the one a
// rotation brings. They are compared with the other replicas' first, so
// none is used that those do not have; until they agree, hmacKeys fails.
func (s *store) setKeys(ctx context.Context, keys []hmacKey) {
	var accepted [][]byte
	for _, k := range keys[1:] {
		accepted = append(accepted, k.key)
	}
	if err := s.shared.Set(ctx, keys[0].key, accepted...); err != nil && !errors.Is(err, shortlived.ErrOtherKey) { // which Set logs
		slog.WarnContext(ctx, "cannot compare the token key with other replicas' yet; trying again", "err", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.keys = keys
}

// hmacKeys answers the keys, or why nothing may be told by them: a token
// this replica does not find may be one another replica made.
func (s *store) hmacKeys() ([]hmacKey, error) {
	if err := s.shared.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.keys, nil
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
}

func (s *store) idleLimit() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.maxIdle
}

// ended answers how r ended, when it has.
func (s *store) ended(r *record) (ending, bool) { return r.end(s.now(), s.idleLimit()) }

// selection is which tokens a call is about: those of owner, those with one
// of ids (nil is no limit for either) and those match selects, called
// without the store's locks; inForce leaves out the ended ones.
type selection struct {
	owner   string
	ids     []string
	inForce bool
	match   func(*record) bool
}

const recordColumns = `id, hash, key_id, used, used_from, record`

// scanRecord reads a row of recordColumns, with a later use this replica
// has not written yet.
func (s *store) scanRecord(scan func(...any) error) (*record, error) {
	var r record
	var id, hash, key, from, rec string
	var used int64
	if err := scan(&id, &hash, &key, &used, &from, &rec); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(rec), &r); err != nil {
		return nil, fmt.Errorf("token %s: %w", id, err)
	}
	if from != "" {
		if err := json.Unmarshal([]byte(from), &r.LastFrom); err != nil {
			return nil, fmt.Errorf("token %s: %w", id, err)
		}
	}
	r.ID, r.Hash, r.Key, r.LastUsed = id, hash, key, records.Time(used)
	s.mu.Lock()
	defer s.mu.Unlock()
	if u, ok := s.uses[id]; ok && r.Ended.IsZero() && !u.at.Before(r.LastUsed) {
		r.LastUsed = u.at
		if u.from != (client{}) {
			r.LastFrom = u.from
		}
	}
	return &r, nil
}

type eacher func(q string, args []any, row func(scan func(...any) error) error) error

func (s *store) read(ctx context.Context) eacher {
	return func(q string, args []any, row func(func(...any) error) error) error {
		return s.db.Each(ctx, q, args, row)
	}
}

// query answers the tokens sel selects, in no order.
func (s *store) query(each eacher, sel selection) ([]*record, error) {
	q, args := `SELECT `+recordColumns+` FROM tokens WHERE 1 = 1`, []any{}
	if sel.owner != "" {
		q, args = q+` AND owner = ?`, append(args, sel.owner)
	}
	if sel.ids != nil {
		if len(sel.ids) == 0 {
			return nil, nil
		}
		q += ` AND id IN (?` + strings.Repeat(`, ?`, len(sel.ids)-1) + `)`
		for _, id := range sel.ids {
			args = append(args, records.Text(id))
		}
	}
	if sel.inForce {
		q, args = q+` AND ended = 0 AND expires > ?`, append(args, records.Nanos(s.now()))
	}
	var out []*record
	err := each(q, args, func(scan func(...any) error) error {
		r, err := s.scanRecord(scan)
		if err != nil {
			return err
		}
		if _, ended := s.ended(r); sel.inForce && ended || sel.match != nil && !sel.match(r) {
			return nil
		}
		out = append(out, r)
		return nil
	})
	return out, err
}

// change runs do alone among the changes to tokens, of every replica.
func (s *store) change(ctx context.Context, do func(*records.Tx) error) error {
	return s.db.Tx(ctx, func(tx *records.Tx) error {
		if _, err := tx.Exec(`UPDATE locks SET n = n + 1 WHERE name = 'tokens'`); err != nil {
			return err
		}
		return do(tx)
	})
}

// put writes what changes of a token after it was made: not its last use,
// which goes when the token ends.
func put(tx *records.Tx, r *record) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	q := `UPDATE tokens SET maker = ?, ended = ?, record = ?`
	if !r.Ended.IsZero() {
		q += `, used_from = ''`
	}
	_, err = tx.Exec(q+` WHERE id = ?`, r.CreatedBy.Sub, records.Nanos(r.Ended), string(b), r.ID)
	return err
}

// lookup answers the token tok, ended or not, and the keys it was looked up
// by, the current one first; errNotFound when there is none. One query asks
// for all keys, so a token that another request moves to the current key
// meanwhile is not missed.
func (s *store) lookup(ctx context.Context, tok string) (*record, []hmacKey, error) {
	keys, err := s.hmacKeys()
	if err != nil {
		return nil, nil, err
	}
	var sums []any
	for _, k := range keys {
		sums = append(sums, k.sum(tok))
	}
	var r *record
	err = s.db.Each(ctx, `SELECT `+recordColumns+` FROM tokens WHERE hash IN (?`+strings.Repeat(`, ?`, len(sums)-1)+`)`, sums, func(scan func(...any) error) (err error) {
		r, err = s.scanRecord(scan)
		return err
	})
	if err == nil && r == nil {
		err = errNotFound
	}
	return r, keys, err
}

// use answers the token tok when it is one in force, and notes its use,
// from where when known; else errNotFound or errEnded. A token under
// another key is hashed again under the current one.
func (s *store) use(ctx context.Context, tok string, from client) (record, error) {
	r, keys, err := s.lookup(ctx, tok)
	if err != nil {
		return record{}, err
	}
	if _, ended := s.ended(r); ended {
		return record{}, errEnded
	}
	if cur := keys[0]; r.Key != cur.id {
		if _, err := s.db.Exec(ctx, `UPDATE tokens SET hash = ?, key_id = ? WHERE id = ? AND key_id = ?`, cur.sum(tok), cur.id, r.ID, r.Key); err != nil {
			slog.WarnContext(ctx, "cannot move a token to the current key; its next use tries again", "token", r.ID, "err", err)
		}
	}
	s.mu.Lock()
	u, pending := s.uses[r.ID]
	written := r.LastUsed
	if pending {
		written = time.Time{} // it is in uses, so written or tried already
	}
	at := s.now().UTC().Truncate(usedEvery)
	if at.Before(r.LastUsed) {
		at = r.LastUsed
	}
	if from.IP == "" {
		from = r.LastFrom
	}
	if at != r.LastUsed || from != r.LastFrom {
		u = lastUse{at, from}
		s.uses[r.ID] = u
	}
	s.mu.Unlock()
	r.LastUsed, r.LastFrom = at, from
	if !pending && at.Sub(written) >= usedAtOnce {
		if err := s.writeUse(ctx, r.ID, u); err != nil {
			slog.WarnContext(ctx, "cannot save when a token was last used; trying again within a minute", "token", r.ID, "err", err)
		}
	}
	return *r, nil
}

func (s *store) writeUse(ctx context.Context, id string, u lastUse) error {
	from := ""
	if u.from != (client{}) {
		b, err := json.Marshal(u.from)
		if err != nil {
			return err
		}
		from = string(b)
	}
	if _, err := s.db.Exec(ctx, `UPDATE tokens SET used = ?, used_from = ? WHERE id = ? AND ended = 0 AND used <= ?`, records.Nanos(u.at), from, id, records.Nanos(u.at)); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.uses[id] == u {
		delete(s.uses, id)
	}
	return nil
}

// flush writes the last uses this replica saw.
func (s *store) flush(ctx context.Context) error {
	s.mu.Lock()
	uses := maps.Clone(s.uses)
	s.mu.Unlock()
	for id, u := range uses {
		if err := s.writeUse(ctx, id, u); err != nil {
			return err
		}
	}
	return nil
}

// find answers the record of the token tok, ended or not, without noting
// a use; errNotFound when there is none.
func (s *store) find(ctx context.Context, tok string) (record, error) {
	r, _, err := s.lookup(ctx, tok)
	if err != nil {
		return record{}, err
	}
	return *r, nil
}

// create adds r for the token tok, hashed under the current key, unless
// its owner has max tokens in force already: exchanged tokens
// (token-exchange.v1) and others are counted apart, so a busy pipeline
// does not stop its team making tokens. The owner's tokens in force
// that replace selects (nil for none) end as replaced, by the owner, in the
// same write, and do not count; create answers them as they were.
func (s *store) create(ctx context.Context, r *record, tok string, max int, replace func(*record) bool) ([]record, error) {
	keys, err := s.hmacKeys()
	if err != nil {
		return nil, err
	}
	r.Hash, r.Key = keys[0].sum(tok), keys[0].id
	b, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	issuer := ""
	if r.Federated != nil {
		issuer = r.Federated.Issuer
	}
	var was []record
	err = s.change(ctx, func(tx *records.Tx) error {
		was = nil
		have, err := s.query(tx.Each, selection{owner: r.Owner.Sub, inForce: true, match: func(o *record) bool { return (o.Federated == nil) == (r.Federated == nil) }})
		if err != nil {
			return err
		}
		n, at := 0, s.now().UTC().Truncate(time.Second)
		for _, o := range have {
			if replace == nil || !replace(o) {
				n++
				continue
			}
			was = append(was, *o)
			o.Ended, o.EndReason, o.EndedBy = at, endReplaced, r.Owner.Sub
			if err := put(tx, o); err != nil {
				return err
			}
		}
		if n >= max {
			return errTooMany
		}
		_, err = tx.Exec(`INSERT INTO tokens (id, owner, maker, hash, key_id, issuer, created, expires, ended, used, used_from, record) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0, 0, '', ?)`,
			r.ID, r.Owner.Sub, r.CreatedBy.Sub, r.Hash, r.Key, issuer, records.Nanos(r.Created), records.Nanos(r.Expires), string(b))
		return err
	})
	if err != nil {
		return nil, err
	}
	if s.metrics != nil && r.Federated == nil { // exchanges_total counts the others
		s.metrics.created.WithLabelValues(ownerKind(r.Owner.Sub)).Inc()
	}
	s.countEnded(endReplaced, len(was))
	return was, nil
}

// get answers the token id; errNotFound when there is none.
func (s *store) get(ctx context.Context, id string) (record, error) {
	rs, err := s.query(s.read(ctx), selection{ids: []string{id}})
	if err != nil {
		return record{}, err
	}
	if len(rs) == 0 {
		return record{}, errNotFound
	}
	return *rs[0], nil
}

// rename sets the name of token id, when owner owns it and it has not
// ended, and answers the name it had and the token.
func (s *store) rename(ctx context.Context, id, owner, name string) (old string, r record, err error) {
	err = s.change(ctx, func(tx *records.Tx) error {
		rs, err := s.query(tx.Each, selection{owner: owner, ids: []string{id}})
		if err != nil {
			return err
		}
		if len(rs) == 0 {
			return errNotFound
		}
		if _, ended := s.ended(rs[0]); ended {
			return errEnded
		}
		old = rs[0].Name
		rs[0].Name = name
		r = *rs[0]
		return put(tx, rs[0])
	})
	return old, r, err
}

// endTokens ends the tokens in force that sel selects, for reason, by user
// by ("" for none), and answers them as they were.
func (s *store) endTokens(ctx context.Context, sel selection, reason, by string) ([]record, error) {
	sel.inForce = true
	var was []record
	err := s.change(ctx, func(tx *records.Tx) error {
		was = nil
		rs, err := s.query(tx.Each, sel)
		if err != nil {
			return err
		}
		at := s.now().UTC().Truncate(time.Second)
		for _, r := range rs {
			was = append(was, *r)
			r.Ended, r.EndReason, r.EndedBy = at, reason, by
			if err := put(tx, r); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.countEnded(reason, len(was))
	return was, nil
}

// stops answers when r, in force, stops unless revoked: when it expires,
// or sooner when it goes unused for maxIdle (idle).
func (s *store) stops(r *record) (at time.Time, idle bool) {
	if maxIdle := s.idleLimit(); maxIdle > 0 && r.idleAt(maxIdle).Before(r.Expires) {
		return r.idleAt(maxIdle), true
	}
	return r.Expires, false
}

// setWarned notes the warning day the owner of token id was told of.
func (s *store) setWarned(ctx context.Context, id string, days int) error {
	return s.change(ctx, func(tx *records.Tx) error {
		rs, err := s.query(tx.Each, selection{ids: []string{id}})
		if err != nil {
			return err
		}
		if len(rs) == 0 {
			return errNotFound
		}
		rs[0].Warned = days
		return put(tx, rs[0])
	})
}

// list answers the tokens sel selects, newest first.
func (s *store) list(ctx context.Context, sel selection) ([]record, error) {
	rs, err := s.query(s.read(ctx), sel)
	if err != nil {
		return nil, err
	}
	out := make([]record, len(rs))
	for i, r := range rs {
		out[i] = *r
	}
	slices.SortFunc(out, func(a, b record) int {
		if c := b.Created.Compare(a.Created); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out, nil
}

// refresh updates the name and email of o.Sub's tokens, and of the tokens
// o.Sub made, to o's.
func (s *store) refresh(ctx context.Context, o owner) error {
	stale := func(each eacher) (out []*record, err error) {
		err = each(`SELECT `+recordColumns+` FROM tokens WHERE owner = ? OR maker = ?`, []any{o.Sub, o.Sub}, func(scan func(...any) error) error {
			r, err := s.scanRecord(scan)
			if err != nil {
				return err
			}
			if r.Owner.Sub == o.Sub && r.Owner != o || r.CreatedBy.Sub == o.Sub && r.CreatedBy != o {
				out = append(out, r)
			}
			return nil
		})
		return out, err
	}
	// Called for each look at a list, and seldom with something new.
	if rs, err := stale(s.read(ctx)); err != nil || len(rs) == 0 {
		return err
	}
	return s.change(ctx, func(tx *records.Tx) error {
		rs, err := stale(tx.Each)
		if err != nil {
			return err
		}
		for _, r := range rs {
			if r.Owner.Sub == o.Sub {
				r.Owner = o
			}
			if r.CreatedBy.Sub == o.Sub {
				r.CreatedBy = o
			}
			if err := put(tx, r); err != nil {
				return err
			}
		}
		return nil
	})
}

// sweep ends tokens that went unused, so a later maxIdleDays does not
// bring them back, forgets where ended tokens were last used from and
// deletes those that ended more than history ago. It answers the tokens it
// found unused, for the audit log. One replica does it.
func (s *store) sweep(ctx context.Context) ([]record, error) {
	if err := s.flush(ctx); err != nil {
		return nil, err
	}
	s.mu.Lock()
	maxIdle, history, fedHistory := s.maxIdle, s.history, s.fedHistory
	s.mu.Unlock()
	now := s.now()
	var unused []record
	err := s.change(ctx, func(tx *records.Tx) error {
		unused = nil
		if maxIdle > 0 {
			var idle []*record
			cut := records.Nanos(now.Add(-maxIdle))
			// Those that went unused before they expired, whenever that was.
			err := tx.Each(`SELECT `+recordColumns+` FROM tokens WHERE ended = 0 AND used <= ? AND created <= ? AND used < expires - ? AND created < expires - ?`,
				[]any{cut, cut, int64(maxIdle), int64(maxIdle)}, func(scan func(...any) error) error {
					r, err := s.scanRecord(scan)
					if err == nil {
						idle = append(idle, r)
					}
					return err
				})
			if err != nil {
				return err
			}
			for _, r := range idle {
				e, ended := r.end(now, maxIdle)
				if !ended || e.Reason != endUnused {
					continue // used since, here
				}
				r.Ended, r.EndReason, r.LastFrom = e.At, endUnused, client{}
				if err := put(tx, r); err != nil {
					return err
				}
				unused = append(unused, *r)
			}
		}
		if _, err := tx.Exec(`UPDATE tokens SET used_from = '' WHERE used_from <> '' AND (ended > 0 OR expires <= ?)`, records.Nanos(now)); err != nil {
			return err
		}
		all, fed := records.Nanos(now.Add(-history)), records.Nanos(now.Add(-min(history, fedHistory)))
		const at = `CASE WHEN ended > 0 THEN ended ELSE expires END`
		_, err := tx.Exec(`DELETE FROM tokens WHERE issuer = '' AND `+at+` < ? OR issuer <> '' AND `+at+` < ?`, all, fed)
		return err
	})
	if err != nil {
		return nil, err
	}
	s.countEnded(endUnused, len(unused))
	return unused, nil
}

// lost counts the tokens in force under a key that is not configured, which
// cannot be used.
func (s *store) lost(ctx context.Context) (n int, err error) {
	q, args := `SELECT count(*) FROM tokens WHERE ended = 0 AND expires > ?`, []any{records.Nanos(s.now())}
	s.mu.Lock()
	keys := s.keys
	s.mu.Unlock()
	for _, k := range keys {
		q, args = q+` AND key_id <> ?`, append(args, k.id)
	}
	return n, s.db.Row(ctx, q, args, &n)
}

// writeStoreError answers that the tokens can't be read or changed now:
// core then refuses the request, rather than take its token for no one's.
func writeStoreError(w http.ResponseWriter, r *http.Request, err error) {
	slog.ErrorContext(r.Context(), "the tokens can't be read or changed", "err", err)
	w.Header().Set("Retry-After", "5")
	writeError(w, http.StatusServiceUnavailable, "store_unavailable", "API tokens can't be read or changed now; try again shortly")
}
