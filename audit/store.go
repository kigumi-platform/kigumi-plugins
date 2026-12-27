package main

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/auditsink"
	records "kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
	"kigumi.sadman.xyz/kigumi/spec/audit"
)

// The store keeps the recent events, each with its columns for filtering and
// the line as core wrote it. The chain of each instance is checked as events
// arrive: each event's hash, its link to the one before, and the
// checkpoints' signatures, so a page can say how far it is signed.

//go:embed migrations/*.sql
var migrationFiles embed.FS

var migrations = records.MustLoad(migrationFiles, "migrations")

// store is the events, on the database of the plugin. Replicas share it:
// what must have an order locks the row of state.
type store struct {
	db   *records.DB
	keys *records.Keys
}

func newStore(db *records.DB) *store {
	return &store{db: db, keys: records.NewKeys(db, "keys")}
}

func (s *store) Close() error { return s.db.Close() }

// lock takes the writers' lock until tx ends, and answers the newest n.
func lock(tx *records.Tx) (n int64, err error) {
	if _, err := tx.Exec(`UPDATE state SET n = n WHERE one = 1`); err != nil {
		return 0, err
	}
	err = tx.Row(`SELECT n FROM state WHERE one = 1`, nil, &n)
	return n, err
}

// row is an event as the store keeps it.
type row struct {
	N        int64
	Instance string
	Seq      uint64
	Raw      string
	Chain    string // what is wrong with its place in the chain; "" for nothing
	Signed   bool   // a checkpoint after it is signed
}

// chainState is how far an instance's chain is read.
type chainState struct {
	lastSeq  uint64
	lastHash string
	signed   uint64
	problems int64
	known    bool
}

// ingestResult says what a batch did.
type ingestResult struct {
	added, skipped int
	problems       []string
}

// ingest keeps b's events the store does not have, checking each against
// the chain, all or none. Events at or before the last one kept are skipped:
// core sends a batch again when it did not hear it was taken.
func (s *store) ingest(ctx context.Context, b auditsink.Batch) (ingestResult, error) {
	var res ingestResult
	err := s.db.Tx(ctx, func(tx *records.Tx) (err error) {
		res, err = ingest(tx, b)
		return err
	})
	if err != nil {
		return ingestResult{}, err
	}
	return res, nil
}

func ingest(tx *records.Tx, b auditsink.Batch) (ingestResult, error) {
	var res ingestResult
	n, err := lock(tx)
	if err != nil {
		return res, err
	}
	st := chainState{}
	err = tx.Row(`SELECT last_seq, last_hash, signed, problems FROM chains WHERE instance = ?`, []any{b.Instance},
		&st.lastSeq, &st.lastHash, &st.signed, &st.problems)
	switch {
	case err == nil:
		st.known = true
	case !errors.Is(err, records.ErrNoRows):
		return res, err
	}
	if b.Log != nil {
		if err := setHolds(tx, b.Log.Holds, b.Log.HoldsAt); err != nil {
			return res, err
		}
	}
	for kid, pem := range b.Keys {
		pub, err := audit.ParsePublicKey([]byte(pem))
		if err != nil || audit.KeyID(pub) != kid {
			return res, fmt.Errorf("key %s is not a public key with that id", kid)
		}
		if _, err := tx.Exec(`INSERT INTO public_keys (kid, pem) VALUES (?, ?) ON CONFLICT (kid) DO NOTHING`, kid, pem); err != nil {
			return res, err
		}
	}
	cutoffs, err := restricted(tx)
	if err != nil {
		return res, err
	}
	had := map[uint64]string{} // the hashes of the batch's events the store has
	if st.known && b.First <= st.lastSeq {
		if err := tx.Each(`SELECT seq, hash FROM events WHERE instance = ? AND seq >= ? AND seq <= ?`, []any{b.Instance, b.First, b.Last},
			func(scan func(...any) error) error {
				var seq uint64
				var hash string
				err := scan(&seq, &hash)
				had[seq] = hash
				return err
			}); err != nil {
			return res, err
		}
	}
	insert, sets := inserter{tx: tx}, groupSets{}
	conflicts, unmasked := false, false
	for i, raw := range b.Events {
		seq := b.First + uint64(i)
		if st.known && seq <= st.lastSeq {
			// The same event again, as after a crash, is skipped; a
			// different one with its seq is a second chain under the
			// instance's name, such as core's log restored from an older
			// backup, and would be lost here unnoticed.
			if hash, ok := had[seq]; ok && !sameEvent(raw, hash) {
				st.problems++
				conflicts = true
				res.problems = append(res.problems, fmt.Sprintf("%s seq %d: %s", b.Instance, seq, replacedLog))
			}
			res.skipped++
			continue
		}
		var e audit.Event
		if err := json.Unmarshal(raw, &e); err != nil {
			return res, fmt.Errorf("event %d: %w", seq, err)
		}
		problem, err := link(tx, &st, &e, raw)
		if err != nil {
			return res, err
		}
		if problem != "" {
			st.problems++
			res.problems = append(res.problems, fmt.Sprintf("%s seq %d: %s", b.Instance, seq, problem))
		}
		c := columnsOf(&e)
		if cutoff, ok := cutoffs[c.actor]; ok && e.Time.UnixNano() <= cutoff {
			unmasked = true
		}
		set, err := sets.id(tx, e.Actor.Groups)
		if err != nil {
			return res, err
		}
		n++
		if err := insert.add(n, b.Instance, seq, e.ID, e.Time.UnixNano(), e.Type, e.Class, e.Activity, e.Outcome, e.Severity,
			c.actor, set, c.plugin, c.resource, c.owner, c.requestID, c.traceID, e.CorrelationID,
			c.session, c.credential, c.ip, c.userAgent, e.Hash, problem, []byte(raw)); err != nil {
			return res, err
		}
		st.lastSeq, st.lastHash, st.known = seq, e.Hash, true
		res.added++
	}
	if err := insert.flush(); err != nil {
		return res, err
	}
	if res.added > 0 || conflicts {
		if _, err := tx.Exec(`INSERT INTO chains (instance, last_seq, last_hash, signed, problems, events) VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT (instance) DO UPDATE SET last_seq = excluded.last_seq, last_hash = excluded.last_hash, signed = excluded.signed,
				problems = excluded.problems, events = chains.events + excluded.events`,
			b.Instance, st.lastSeq, st.lastHash, st.signed, st.problems, res.added); err != nil {
			return res, err
		}
	}
	if res.added > 0 {
		if _, err := tx.Exec(`UPDATE state SET n = ? WHERE one = 1`, n); err != nil {
			return res, err
		}
	}
	if unmasked { // values of a restricted person came in, to hide too
		if err := masksChanged(tx); err != nil {
			return res, err
		}
	}
	return res, nil
}

const (
	insertColumns = `n, instance, seq, id, time, type, class, activity, outcome, severity, actor, group_set, plugin, resource, owner,
		request_id, trace_id, correlation, session, credential, ip, user_agent, hash, chain, raw`
	// insertRows is how many events one statement writes, so a batch does
	// not wait for the database once for each.
	insertRows = 100
)

// inserter writes events several at a time.
type inserter struct {
	tx   *records.Tx
	rows int
	args []any
}

func (i *inserter) add(cols ...any) error {
	for _, c := range cols {
		if s, ok := c.(string); ok {
			c = records.Text(s)
		}
		i.args = append(i.args, c)
	}
	if i.rows++; i.rows < insertRows {
		return nil
	}
	return i.flush()
}

func (i *inserter) flush() error {
	if i.rows == 0 {
		return nil
	}
	one := "(?" + strings.Repeat(", ?", len(i.args)/i.rows-1) + ")"
	_, err := i.tx.Exec(`INSERT INTO events (`+insertColumns+`) VALUES `+one+strings.Repeat(", "+one, i.rows-1), i.args...)
	i.rows, i.args = 0, nil
	return err
}

// groupSets are the group sets known to be in the store, in a transaction
// with the writers' lock.
type groupSets map[string]bool

// id is the id of the set of groups, kept if it is new.
func (k groupSets) id(tx *records.Tx, groups []string) (string, error) {
	if len(groups) == 0 {
		return "", nil
	}
	names := make([]string, len(groups))
	for i, g := range groups {
		names[i] = records.Text(g)
	}
	slices.Sort(names)
	names = slices.Compact(names)
	sum := sha256.Sum256([]byte(strings.Join(names, "\n")))
	id := hex.EncodeToString(sum[:16])
	if k[id] {
		return id, nil
	}
	var n int64
	if err := tx.Row(`SELECT COUNT(*) FROM group_sets WHERE group_set = ?`, []any{id}, &n); err != nil {
		return "", err
	}
	if n == 0 {
		for _, name := range names {
			if _, err := tx.Exec(`INSERT INTO group_sets (group_set, name) VALUES (?, ?)`, id, name); err != nil {
				return "", err
			}
		}
	}
	k[id] = true
	return id, nil
}

// replacedLog is what is wrong with an event whose seq the store has for
// another.
const replacedLog = "a different event with this seq was received before: core's audit log was replaced, such as restored from an older backup; " +
	"start core under a new audit.instance (see docs/operations/backup.md in kigumi)"

// sameEvent says whether raw is the event with hash.
func sameEvent(raw []byte, hash string) bool {
	var e struct {
		Hash string `json:"hash"`
	}
	return json.Unmarshal(raw, &e) == nil && e.Hash == hash
}

// link checks e, the next event of st's chain, and moves st.signed past a
// checkpoint whose signature holds. It returns what is wrong, "" for
// nothing.
func link(tx *records.Tx, st *chainState, e *audit.Event, raw []byte) (string, error) {
	var problems []string
	if h, err := audit.Hash(raw); err != nil || h != e.Hash {
		problems = append(problems, "its hash does not match its content: it was changed")
	}
	seq := e.Emitter.Seq
	switch {
	case !st.known && seq == 1 && e.PrevHash != "":
		problems = append(problems, "the first event holds a previous hash")
	case !st.known && seq > 1:
		problems = append(problems, fmt.Sprintf("the events before seq %d were not received", seq))
	case st.known && seq != st.lastSeq+1:
		problems = append(problems, fmt.Sprintf("events %d to %d were not received", st.lastSeq+1, seq-1))
	case st.known && e.PrevHash != st.lastHash:
		problems = append(problems, "its previous hash is not the hash of the event before it")
	}
	if e.Type == audit.CheckpointType {
		p, err := checkpoint(tx, st, e)
		if err != nil {
			return "", err
		}
		if p != "" {
			problems = append(problems, p)
		}
	}
	return strings.Join(problems, "; "), nil
}

func checkpoint(tx *records.Tx, st *chainState, e *audit.Event) (string, error) {
	c, err := audit.ReadCheckpoint(e)
	if err != nil {
		return err.Error(), nil
	}
	if st.known && (c.Seq != st.lastSeq || c.Hash != st.lastHash) {
		return "the checkpoint signs another chain than the one before it", nil
	}
	var pem string
	err = tx.Row(`SELECT pem FROM public_keys WHERE kid = ?`, []any{c.KeyID}, &pem)
	if errors.Is(err, records.ErrNoRows) {
		return "the checkpoint's key " + c.KeyID + " was not received", nil
	}
	if err != nil {
		return "", err
	}
	pub, err := audit.ParsePublicKey([]byte(pem))
	if err != nil || !c.Verify(e, ed25519.PublicKey(pub)) {
		return "the checkpoint's signature does not match: the events before it were changed, or it was", nil
	}
	if st.known && c.Seq == st.lastSeq {
		st.signed = c.Seq
	}
	return "", nil
}

// columns are what the store filters an event by.
type columns struct {
	actor, plugin, resource, requestID, traceID, owner string
	session, credential, ip, userAgent                 string
}

func columnsOf(e *audit.Event) columns {
	c := columns{actor: e.Actor.Sub, session: e.Actor.Session}
	if e.Actor.Credential != nil {
		c.credential = e.Actor.Credential.ID
	}
	if e.Source != nil {
		c.ip, c.userAgent = e.Source.IP, e.Source.UserAgent
	}
	if len(e.Actor.Via) > 0 {
		c.plugin = e.Actor.Via[0].Plugin
	}
	c.resource = resourceRef(e.Resource)
	if e.Resource != nil {
		c.owner = e.Resource.Owner
	}
	if e.Request != nil {
		c.requestID, c.traceID = e.Request.ID, e.Request.TraceID
	}
	return c
}

// resourceRef names a resource as a catalog ref when it is an entity
// (kind:namespace/name, the kind in lower case as refs have it), else by
// its id.
func resourceRef(r *audit.Resource) string {
	switch {
	case r == nil:
		return ""
	case r.Kind != "" && r.Name != "":
		ns := r.Namespace
		if ns == "" {
			ns = "default"
		}
		return strings.ToLower(r.Kind) + ":" + ns + "/" + r.Name
	case r.ID != "":
		return r.ID
	}
	return r.Type
}

// filter picks events. Empty fields take every event.
type filter struct {
	Types       []string // exact, or a prefix ending in *
	Activity    string
	Owner       string // the resource's owner when the event was written
	Correlation string
	Actor       string
	Group       string
	Outcome     string
	Severity    string
	Resource    string
	Plugin      string
	Trace       string
	Request     string
	From, To    time.Time
	Entity      string // events about the entity, by it, by its members (a group), or on what it owned
	Instance    string
	SeqFrom     uint64 // with Instance, seqs from SeqFrom to SeqTo
	SeqTo       uint64
	Before      *cursor // newest first, older than this
	After       int64   // with Tail: stored after n
	Tail        bool    // oldest first, stored after After
	Limit       int
	Offset      int    // newest first, skip this many (a page of the pager)
	onlyActor   string // forced: events of this actor only
	// after and upTo keep events later than, or up to, each time: what
	// restrictions leave a search for a person, or their pseudonym.
	after, upTo []int64
}

// cursor is where a page of events newest first ends.
type cursor struct {
	time int64
	n    int64
}

func (c cursor) String() string {
	return strconv.FormatInt(c.time, 10) + "." + strconv.FormatInt(c.n, 10)
}

func parseCursor(s string) (*cursor, error) {
	t, n, ok := strings.Cut(s, ".")
	ti, err1 := strconv.ParseInt(t, 10, 64)
	ni, err2 := strconv.ParseInt(n, 10, 64)
	if !ok || err1 != nil || err2 != nil {
		return nil, errors.New("not a cursor")
	}
	return &cursor{ti, ni}, nil
}

// inGroup is SQL true when the group is among the actor's.
const inGroup = "group_set IN (SELECT group_set FROM group_sets WHERE name = ?)"

func (f filter) where() (string, []any) {
	var conds []string
	var args []any
	eq := func(col, v string) {
		if v != "" {
			conds = append(conds, col+" = ?")
			args = append(args, v)
			switch col {
			case "owner", "trace_id", "request_id", "correlation":
				conds = append(conds, col+" <> ''") // their indexes hold only those
			}
		}
	}
	if len(f.Types) > 0 {
		var or []string
		for _, t := range f.Types {
			if p, ok := strings.CutSuffix(t, "*"); ok {
				or = append(or, "type LIKE ? ESCAPE '\\'")
				args = append(args, escapeLike(p)+"%")
			} else {
				or = append(or, "type = ?")
				args = append(args, t)
			}
		}
		conds = append(conds, "("+strings.Join(or, " OR ")+")")
	}
	eq("actor", f.Actor)
	eq("actor", f.onlyActor)
	eq("outcome", f.Outcome)
	eq("severity", f.Severity)
	eq("resource", f.Resource)
	eq("plugin", f.Plugin)
	eq("trace_id", f.Trace)
	eq("request_id", f.Request)
	eq("instance", f.Instance)
	eq("activity", f.Activity)
	eq("owner", f.Owner)
	eq("correlation", f.Correlation)
	if f.SeqTo > 0 {
		conds = append(conds, "seq >= ? AND seq <= ?")
		args = append(args, f.SeqFrom, f.SeqTo)
	}
	if f.Group != "" {
		conds = append(conds, "n IN (SELECT n FROM events WHERE "+inGroup+")")
		args = append(args, f.Group)
	}
	if f.Entity != "" {
		// Each part has its index. As one OR, PostgreSQL may walk all
		// events by time instead, looking for the few that match.
		conds = append(conds, "n IN (SELECT n FROM events WHERE resource = ? UNION ALL SELECT n FROM events WHERE owner = ? AND owner <> ''"+
			" UNION ALL SELECT n FROM events WHERE actor = ? UNION ALL SELECT n FROM events WHERE "+inGroup+")")
		args = append(args, f.Entity, f.Entity, f.Entity, f.Entity)
	}
	if !f.From.IsZero() {
		conds = append(conds, "time >= ?")
		args = append(args, f.From.UnixNano())
	}
	if !f.To.IsZero() {
		conds = append(conds, "time < ?")
		args = append(args, f.To.UnixNano())
	}
	for _, t := range f.after {
		conds = append(conds, "time > ?")
		args = append(args, t)
	}
	for _, t := range f.upTo {
		conds = append(conds, "time <= ?")
		args = append(args, t)
	}
	if f.Before != nil {
		conds = append(conds, "(time < ? OR (time = ? AND n < ?))")
		args = append(args, f.Before.time, f.Before.time, f.Before.n)
	}
	if f.Tail {
		conds = append(conds, "n > ?")
		args = append(args, f.After)
	}
	if len(conds) == 0 {
		return "", nil
	}
	return " WHERE " + strings.Join(conds, " AND "), args
}

// countCap is the most events count counts: past it a page says "10,000+"
// rather than make the store read every match.
const countCap = 10000

// count is how many events f picks, from its newest on, whatever page f is
// at; capped says there are more than countCap.
func (s *store) count(ctx context.Context, f filter) (n int64, capped bool, err error) {
	f.Before, f.Tail, f.Offset = nil, false, 0
	where, args := f.where()
	err = s.db.Row(ctx, `SELECT COUNT(*) FROM (SELECT 1 FROM events`+where+` LIMIT ?) AS found`, append(args, countCap+1), &n)
	if n > countCap {
		return countCap, true, err
	}
	return n, false, err
}

func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// query returns a page of f's events, newest first, or with Tail oldest
// first; next is the cursor of the page after, nil at the end. last is
// where a tail goes on from: the newest event of a tail's page, else the
// newest in the store, matched or not, read before the page so nothing
// stored meanwhile is missed.
func (s *store) query(ctx context.Context, f filter) (rows []row, next *cursor, last int64, err error) {
	where, args := f.where()
	order := " ORDER BY time DESC, n DESC"
	if f.Tail {
		order = " ORDER BY n ASC"
		last = f.After
	} else if err := s.db.Row(ctx, `SELECT n FROM state WHERE one = 1`, nil, &last); err != nil {
		return nil, nil, 0, err
	}
	limit := f.Limit
	var times []int64
	err = s.db.Each(ctx, `SELECT e.n, e.time, e.instance, e.seq, e.raw, e.chain, COALESCE(c.signed, 0)
		FROM (SELECT n, time, instance, seq, raw, chain FROM events`+where+order+` LIMIT ? OFFSET ?) e
		LEFT JOIN chains c ON c.instance = e.instance`+order, append(args, limit+1, f.Offset), func(scan func(...any) error) error {
		var r row
		var t int64
		var signed uint64
		if err := scan(&r.N, &t, &r.Instance, &r.Seq, &r.Raw, &r.Chain, &signed); err != nil {
			return err
		}
		r.Signed = r.Seq <= signed
		rows = append(rows, r)
		times = append(times, t)
		return nil
	})
	if err != nil {
		return nil, nil, 0, err
	}
	if len(rows) > limit {
		rows, times = rows[:limit], times[:limit]
		if !f.Tail {
			next = &cursor{times[limit-1], rows[limit-1].N}
		}
	}
	if f.Tail {
		for _, r := range rows {
			last = max(last, r.N)
		}
	}
	return rows, next, last, nil
}

// exportPage is how many events pages reads at a time. A variable for tests.
var exportPage = 1000

// pages calls fn with f's events in the order core wrote them, instance by
// instance, a page at a time: a slow reader of an export then holds no
// connection, and no statement runs for as long as the export.
func (s *store) pages(ctx context.Context, f filter, fn func(rows []row) error) error {
	instances := []string{f.Instance}
	if f.Instance == "" {
		instances = nil
		if err := s.db.Each(ctx, `SELECT instance FROM chains ORDER BY instance`, nil, func(scan func(...any) error) error {
			var i string
			err := scan(&i)
			instances = append(instances, i)
			return err
		}); err != nil {
			return err
		}
	}
	for _, instance := range instances {
		f.Instance = instance
		where, args := f.where() // never empty, as it names the instance
		for after := uint64(0); ; {
			var rows []row
			if err := s.db.Each(ctx, `SELECT n, instance, seq, raw, chain FROM events`+where+` AND seq > ? ORDER BY seq LIMIT ?`,
				append(slices.Clone(args), after, exportPage), func(scan func(...any) error) error {
					var r row
					err := scan(&r.N, &r.Instance, &r.Seq, &r.Raw, &r.Chain)
					rows = append(rows, r)
					return err
				}); err != nil {
				return err
			}
			if len(rows) == 0 {
				break
			}
			if err := fn(rows); err != nil {
				return err
			}
			if len(rows) < exportPage {
				break
			}
			after = rows[len(rows)-1].Seq
		}
	}
	return nil
}

// span is a run of one instance's events, by seq.
type span struct {
	Instance    string
	First, Last uint64
}

// spans are, per instance, the seqs of the events between from and to, then
// on to the first checkpoint after, so a bundle of them is signed.
func (s *store) spans(ctx context.Context, from, to time.Time) ([]span, error) {
	var out []span
	if err := s.db.Each(ctx, `SELECT instance, MIN(seq), MAX(seq) FROM events WHERE time >= ? AND time < ? GROUP BY instance ORDER BY instance`,
		[]any{from.UnixNano(), to.UnixNano()}, func(scan func(...any) error) error {
			var sp span
			err := scan(&sp.Instance, &sp.First, &sp.Last)
			out = append(out, sp)
			return err
		}); err != nil {
		return nil, err
	}
	for i := range out {
		var cp uint64
		if err := s.db.Row(ctx, `SELECT COALESCE(MIN(seq), 0) FROM events WHERE instance = ? AND seq >= ? AND type = ?`,
			[]any{out[i].Instance, out[i].Last, audit.CheckpointType}, &cp); err != nil {
			return nil, err
		}
		out[i].Last = max(out[i].Last, cp)
	}
	return out, nil
}

// publicKeys are core's public keys received, by key id.
func (s *store) publicKeys(ctx context.Context) (map[string]string, error) {
	out := map[string]string{}
	err := s.db.Each(ctx, `SELECT kid, pem FROM public_keys`, nil, func(scan func(...any) error) error {
		var k, p string
		err := scan(&k, &p)
		out[k] = p
		return err
	})
	return out, err
}

// instanceStatus is how far the store has one instance's chain.
type instanceStatus struct {
	Instance string `json:"instance"`
	Events   int64  `json:"events"`
	First    uint64 `json:"first"`
	Last     uint64 `json:"last"`
	Signed   uint64 `json:"signedThrough"`
	Problems int64  `json:"problems"`
	Oldest   string `json:"oldest,omitempty"`
	Newest   string `json:"newest,omitempty"`
}

func (s *store) status(ctx context.Context) ([]instanceStatus, error) {
	var out []instanceStatus
	err := s.db.Each(ctx, `SELECT c.instance, c.last_seq, c.signed, c.problems, c.events,
			COALESCE((SELECT MIN(seq) FROM events e WHERE e.instance = c.instance), 0),
			COALESCE((SELECT time FROM events e WHERE e.instance = c.instance ORDER BY seq LIMIT 1), 0),
			COALESCE((SELECT time FROM events e WHERE e.instance = c.instance ORDER BY seq DESC LIMIT 1), 0)
		FROM chains c ORDER BY c.instance`, nil, func(scan func(...any) error) error {
		var st instanceStatus
		var oldest, newest int64
		if err := scan(&st.Instance, &st.Last, &st.Signed, &st.Problems, &st.Events, &st.First, &oldest, &newest); err != nil {
			return err
		}
		if st.Events > 0 {
			st.Oldest = records.Time(oldest).Format(time.RFC3339)
			st.Newest = records.Time(newest).Format(time.RFC3339)
		}
		out = append(out, st)
		return nil
	})
	return out, err
}

// problems is how many the chains had, ever.
func (s *store) problems(ctx context.Context) (n int64, err error) {
	err = s.db.Row(ctx, `SELECT CAST(COALESCE(SUM(problems), 0) AS BIGINT) FROM chains`, nil, &n)
	return n, err
}

// types are the event types the store holds, for the page's filter. It
// steps from one to the next in the index: there are few, of many events.
func (s *store) types(ctx context.Context) ([]string, error) {
	out := []string{}
	err := s.db.Each(ctx, `WITH RECURSIVE t (type) AS (
			SELECT MIN(type) FROM events
			UNION ALL SELECT (SELECT MIN(type) FROM events WHERE type > t.type) FROM t WHERE t.type IS NOT NULL)
		SELECT type FROM t WHERE type IS NOT NULL`, nil, func(scan func(...any) error) error {
		var t string
		err := scan(&t)
		out = append(out, t)
		return err
	})
	slices.Sort(out)
	return out, err
}

// pruneBatch is how many events prune deletes at a time. A variable for
// tests.
var pruneBatch = 5000

// prune deletes the events past their retention, a batch at a time so
// writes are never held up long, but none a legal hold covers. The chain
// state stays: what comes next still links.
func (s *store) prune(ctx context.Context, now time.Time, r retention) (int64, error) {
	past, args := r.past(now)
	args = append(args, pruneBatch)
	var total int64
	for {
		var n int64
		err := s.db.Tx(ctx, func(tx *records.Tx) error {
			n = 0
			gone := map[string]int64{}
			if err := tx.Each(`DELETE FROM events WHERE n IN (SELECT n FROM events e WHERE `+past+` AND NOT `+heldSQL+` ORDER BY n LIMIT ?) RETURNING instance`,
				args, func(scan func(...any) error) error {
					var i string
					err := scan(&i)
					gone[i]++
					n++
					return err
				}); err != nil {
				return err
			}
			for _, i := range slices.Sorted(maps.Keys(gone)) {
				if _, err := tx.Exec(`UPDATE chains SET events = events - ? WHERE instance = ?`, gone[i], i); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return total, err
		}
		total += n
		if n < int64(pruneBatch) {
			break
		}
	}
	if total == 0 {
		return 0, nil
	}
	return total, s.pruneGroupSets(ctx)
}

// pruneGroupSets deletes the group sets no event has.
func (s *store) pruneGroupSets(ctx context.Context) error {
	return s.db.Tx(ctx, func(tx *records.Tx) error {
		if _, err := lock(tx); err != nil { // or ingest could be about to use one
			return err
		}
		_, err := tx.Exec(`DELETE FROM group_sets WHERE NOT EXISTS (SELECT 1 FROM events e WHERE e.group_set = group_sets.group_set)`)
		return err
	})
}

// heldSQL is true for an event (e) an active legal hold covers.
const heldSQL = `EXISTS (SELECT 1 FROM holds h WHERE ` + holdMatch + `)`

// held counts the events past their retention that holds keep.
func (s *store) held(ctx context.Context, now time.Time, r retention) (int64, error) {
	past, args := r.past(now)
	var n int64
	err := s.db.Row(ctx, `SELECT COUNT(*) FROM events e WHERE `+past+` AND `+heldSQL, args, &n)
	return n, err
}

// size is the number of events and the database's size in bytes.
func (s *store) size(ctx context.Context) (events, bytes int64, err error) {
	if err = s.db.Row(ctx, `SELECT CAST(COALESCE(SUM(events), 0) AS BIGINT) FROM chains`, nil, &events); err != nil {
		return
	}
	bytes, err = s.db.Size(ctx)
	return events, bytes, err
}
