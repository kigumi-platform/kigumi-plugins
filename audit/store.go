package main

import (
	"context"
	"crypto/ed25519"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/auditsink"
	"kigumi.sadman.xyz/kigumi/spec/audit"
)

// The store keeps the recent events in SQLite, each with its columns for
// filtering and the line as core wrote it. The chain of each instance is
// checked as events arrive: each event's hash, its link to the one before,
// and the checkpoints' signatures, so a page can say how far it is signed.

const schema = `
CREATE TABLE IF NOT EXISTS events (
	n          INTEGER PRIMARY KEY AUTOINCREMENT,
	instance   TEXT NOT NULL,
	seq        INTEGER NOT NULL,
	id         TEXT NOT NULL,
	time       INTEGER NOT NULL,
	type       TEXT NOT NULL,
	outcome    TEXT NOT NULL,
	severity   TEXT NOT NULL,
	actor      TEXT NOT NULL,
	groups     TEXT NOT NULL,
	plugin     TEXT NOT NULL,
	resource   TEXT NOT NULL,
	request_id TEXT NOT NULL,
	trace_id   TEXT NOT NULL,
	activity   TEXT NOT NULL DEFAULT '',
	owner      TEXT NOT NULL DEFAULT '',
	correlation TEXT NOT NULL DEFAULT '',
	chain      TEXT NOT NULL,
	raw        TEXT NOT NULL,
	UNIQUE (instance, seq)
);
CREATE INDEX IF NOT EXISTS events_time ON events (time, n);
CREATE INDEX IF NOT EXISTS events_actor ON events (actor, time);
CREATE INDEX IF NOT EXISTS events_type ON events (type, time);
CREATE INDEX IF NOT EXISTS events_resource ON events (resource, time);
CREATE INDEX IF NOT EXISTS events_trace ON events (trace_id) WHERE trace_id != '';
CREATE INDEX IF NOT EXISTS events_request ON events (request_id) WHERE request_id != '';
CREATE TABLE IF NOT EXISTS chains (
	instance  TEXT PRIMARY KEY,
	last_seq  INTEGER NOT NULL,
	last_hash TEXT NOT NULL,
	signed    INTEGER NOT NULL DEFAULT 0,
	problems  INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS keys (
	kid TEXT PRIMARY KEY,
	pem TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS holds (
	id             TEXT PRIMARY KEY,
	created        INTEGER NOT NULL,
	created_by     TEXT NOT NULL,
	reason         TEXT NOT NULL,
	actor          TEXT NOT NULL DEFAULT '',
	resource       TEXT NOT NULL DEFAULT '',
	type           TEXT NOT NULL DEFAULT '',
	correlation    TEXT NOT NULL DEFAULT '',
	from_time      INTEGER NOT NULL DEFAULT 0,
	to_time        INTEGER NOT NULL DEFAULT 0,
	review_by      INTEGER NOT NULL DEFAULT 0,
	released       INTEGER NOT NULL DEFAULT 0,
	released_by    TEXT NOT NULL DEFAULT '',
	release_reason TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS restrictions (
	id          TEXT PRIMARY KEY,
	subject     TEXT NOT NULL,
	pseudonym   TEXT NOT NULL,
	cutoff      INTEGER NOT NULL,
	reason      TEXT NOT NULL,
	created     INTEGER NOT NULL,
	created_by  TEXT NOT NULL,
	lifted      INTEGER NOT NULL DEFAULT 0,
	lifted_by   TEXT NOT NULL DEFAULT '',
	lift_reason TEXT NOT NULL DEFAULT '',
	replaces    TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS meta (
	key   TEXT PRIMARY KEY,
	value BLOB NOT NULL
);
`

// added are the columns of events added since the store was first made,
// which a store made before gets, empty for the events it holds (they were
// written before events had them); indexes are made once they are there.
var added = []string{"activity", "owner", "correlation", "class"}

// backfill fills an added column from the events' lines, for the events
// stored before it was there, when what it holds is in every line.
var backfill = map[string]string{
	"class": `UPDATE events SET class = COALESCE(json_extract(raw, '$.class'), '')`,
}

const addedIndexes = `
CREATE INDEX IF NOT EXISTS events_owner ON events (owner, time) WHERE owner != '';
CREATE INDEX IF NOT EXISTS events_correlation ON events (correlation) WHERE correlation != '';
`

// migrate adds the columns a store made before lacks.
func migrate(db *sql.DB) error {
	have, err := columnNames(db, "events")
	if err != nil {
		return err
	}
	for _, c := range added {
		if !have[c] {
			if _, err := db.Exec(`ALTER TABLE events ADD COLUMN ` + c + ` TEXT NOT NULL DEFAULT ''`); err != nil {
				return err
			}
			if q, ok := backfill[c]; ok {
				if _, err := db.Exec(q); err != nil {
					return err
				}
			}
		}
	}
	if _, err := db.Exec(addedIndexes); err != nil {
		return err
	}
	if have, err = columnNames(db, "restrictions"); err != nil || have["replaces"] {
		return err
	}
	_, err = db.Exec(`ALTER TABLE restrictions ADD COLUMN replaces TEXT NOT NULL DEFAULT ''`)
	return err
}

func columnNames(db *sql.DB, table string) (map[string]bool, error) {
	rows, err := db.Query(`SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	have := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		have[name] = true
	}
	return have, rows.Err()
}

type store struct {
	db *sql.DB
	mu sync.Mutex // one batch written at a time
}

// openStore opens or makes the database at path. Every commit is synced:
// core moves past a batch once the plugin took it, so a batch lost after
// would be lost from the store for good.
func openStore(path string) (*store, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)")
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if err := migrate(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &store{db: db}, nil
}

func (s *store) Close() error { return s.db.Close() }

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
	s.mu.Lock()
	defer s.mu.Unlock()
	var res ingestResult
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return res, err
	}
	defer tx.Rollback()
	st := chainState{}
	err = tx.QueryRowContext(ctx, `SELECT last_seq, last_hash, signed, problems FROM chains WHERE instance = ?`, b.Instance).
		Scan(&st.lastSeq, &st.lastHash, &st.signed, &st.problems)
	switch {
	case err == nil:
		st.known = true
	case !errors.Is(err, sql.ErrNoRows):
		return res, err
	}
	if b.Log != nil {
		if err := setHolds(ctx, tx, b.Log.Holds); err != nil {
			return res, err
		}
	}
	for kid, pem := range b.Keys {
		pub, err := audit.ParsePublicKey([]byte(pem))
		if err != nil || audit.KeyID(pub) != kid {
			return res, fmt.Errorf("key %s is not a public key with that id", kid)
		}
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO keys (kid, pem) VALUES (?, ?)`, kid, pem); err != nil {
			return res, err
		}
	}
	insert, err := tx.PrepareContext(ctx, `INSERT OR IGNORE INTO events
		(instance, seq, id, time, type, outcome, severity, actor, groups, plugin, resource, request_id, trace_id,
		activity, owner, correlation, class, chain, raw)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return res, err
	}
	defer insert.Close()
	conflicts := false
	for i, raw := range b.Events {
		seq := b.First + uint64(i)
		if st.known && seq <= st.lastSeq {
			// The same event again, as after a crash, is skipped; a
			// different one with its seq is a second chain under the
			// instance's name, such as core's log restored from an older
			// backup, and would be lost here unnoticed.
			if problem, err := conflict(ctx, tx, b.Instance, seq, raw); err != nil {
				return res, err
			} else if problem != "" {
				st.problems++
				conflicts = true
				res.problems = append(res.problems, fmt.Sprintf("%s seq %d: %s", b.Instance, seq, problem))
			}
			res.skipped++
			continue
		}
		var e audit.Event
		if err := json.Unmarshal(raw, &e); err != nil {
			return res, fmt.Errorf("event %d: %w", seq, err)
		}
		problem := s.link(ctx, tx, &st, &e, raw)
		if problem != "" {
			st.problems++
			res.problems = append(res.problems, fmt.Sprintf("%s seq %d: %s", b.Instance, seq, problem))
		}
		c := columnsOf(&e)
		if _, err := insert.ExecContext(ctx, b.Instance, seq, e.ID, e.Time.UnixNano(), e.Type, e.Outcome, e.Severity,
			c.actor, c.groups, c.plugin, c.resource, c.requestID, c.traceID, e.Activity, c.owner, e.CorrelationID, e.Class, problem, string(raw)); err != nil {
			return res, err
		}
		st.lastSeq, st.lastHash, st.known = seq, e.Hash, true
		res.added++
	}
	if res.added > 0 || conflicts {
		if _, err := tx.ExecContext(ctx, `INSERT INTO chains (instance, last_seq, last_hash, signed, problems) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT (instance) DO UPDATE SET last_seq = excluded.last_seq, last_hash = excluded.last_hash, signed = excluded.signed, problems = excluded.problems`,
			b.Instance, st.lastSeq, st.lastHash, st.signed, st.problems); err != nil {
			return res, err
		}
	}
	return res, tx.Commit()
}

// conflict says what is wrong when raw, an event at seq of instance the
// store has had, is not the one it has: "" when it is, or when the one it
// had is gone (pruned).
func conflict(ctx context.Context, tx *sql.Tx, instance string, seq uint64, raw []byte) (string, error) {
	var had string
	err := tx.QueryRowContext(ctx, `SELECT json_extract(raw, '$.hash') FROM events WHERE instance = ? AND seq = ?`, instance, seq).Scan(&had)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var e struct {
		Hash string `json:"hash"`
	}
	if json.Unmarshal(raw, &e) != nil || e.Hash != had {
		return "a different event with this seq was received before: core's audit log was replaced, such as restored from an older backup; " +
			"start core under a new audit.instance (see docs/operations/backup.md in kigumi)", nil
	}
	return "", nil
}

// link checks e, the next event of st's chain, and moves st.signed past a
// checkpoint whose signature holds. It returns what is wrong, "" for
// nothing.
func (s *store) link(ctx context.Context, tx *sql.Tx, st *chainState, e *audit.Event, raw []byte) string {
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
		if p := s.checkpoint(ctx, tx, st, e); p != "" {
			problems = append(problems, p)
		}
	}
	return strings.Join(problems, "; ")
}

func (s *store) checkpoint(ctx context.Context, tx *sql.Tx, st *chainState, e *audit.Event) string {
	c, err := audit.ReadCheckpoint(e)
	if err != nil {
		return err.Error()
	}
	if st.known && (c.Seq != st.lastSeq || c.Hash != st.lastHash) {
		return "the checkpoint signs another chain than the one before it"
	}
	var pem string
	if err := tx.QueryRowContext(ctx, `SELECT pem FROM keys WHERE kid = ?`, c.KeyID).Scan(&pem); err != nil {
		return "the checkpoint's key " + c.KeyID + " was not received"
	}
	pub, err := audit.ParsePublicKey([]byte(pem))
	if err != nil || !c.Verify(e, ed25519.PublicKey(pub)) {
		return "the checkpoint's signature does not match: the events before it were changed, or it was"
	}
	if st.known && c.Seq == st.lastSeq {
		st.signed = c.Seq
	}
	return ""
}

// columns are what the store filters an event by.
type columns struct {
	actor, groups, plugin, resource, requestID, traceID, owner string
}

func columnsOf(e *audit.Event) columns {
	c := columns{actor: e.Actor.Sub, groups: "|"}
	for _, g := range e.Actor.Groups {
		c.groups += g + "|"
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

func (f filter) where() (string, []any) {
	var conds []string
	var args []any
	eq := func(col, v string) {
		if v != "" {
			conds = append(conds, col+" = ?")
			args = append(args, v)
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
		conds = append(conds, "groups LIKE ? ESCAPE '\\'")
		args = append(args, "%|"+escapeLike(f.Group)+"|%")
	}
	if f.Entity != "" {
		conds = append(conds, "(resource = ? OR actor = ? OR owner = ? OR groups LIKE ? ESCAPE '\\')")
		args = append(args, f.Entity, f.Entity, f.Entity, "%|"+escapeLike(f.Entity)+"|%")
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
	err = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM (SELECT 1 FROM events`+where+` LIMIT ?)`, append(args, countCap+1)...).Scan(&n)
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
	} else if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(n), 0) FROM events`).Scan(&last); err != nil {
		return nil, nil, 0, err
	}
	limit := f.Limit
	q := `SELECT e.n, e.time, e.instance, e.seq, e.raw, e.chain, COALESCE(c.signed, 0)
		FROM (SELECT n, time, instance, seq, raw, chain FROM events` + where + order + ` LIMIT ? OFFSET ?) e
		LEFT JOIN chains c ON c.instance = e.instance` + order
	rs, err := s.db.QueryContext(ctx, q, append(args, limit+1, f.Offset)...)
	if err != nil {
		return nil, nil, 0, err
	}
	defer rs.Close()
	var times []int64
	for rs.Next() {
		var r row
		var t int64
		var signed uint64
		if err := rs.Scan(&r.N, &t, &r.Instance, &r.Seq, &r.Raw, &r.Chain, &signed); err != nil {
			return nil, nil, 0, err
		}
		r.Signed = r.Seq <= signed
		rows = append(rows, r)
		times = append(times, t)
	}
	if err := rs.Err(); err != nil {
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

// event returns one event, nil when the store does not have it.
func (s *store) event(ctx context.Context, instance string, seq uint64) (*row, error) {
	var r row
	var signed uint64
	err := s.db.QueryRowContext(ctx, `SELECT e.n, e.instance, e.seq, e.raw, e.chain, COALESCE(c.signed, 0) FROM events e
		LEFT JOIN chains c ON c.instance = e.instance WHERE e.instance = ? AND e.seq = ?`, instance, seq).
		Scan(&r.N, &r.Instance, &r.Seq, &r.Raw, &r.Chain, &signed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	r.Signed = r.Seq <= signed
	return &r, err
}

// each calls fn with f's events in the order core wrote them, instance by
// instance, for exports.
func (s *store) each(ctx context.Context, f filter, fn func(r row) error) error {
	where, args := f.where()
	rs, err := s.db.QueryContext(ctx, `SELECT n, instance, seq, raw, chain FROM events`+where+` ORDER BY instance, seq`, args...)
	if err != nil {
		return err
	}
	defer rs.Close()
	for rs.Next() {
		var r row
		if err := rs.Scan(&r.N, &r.Instance, &r.Seq, &r.Raw, &r.Chain); err != nil {
			return err
		}
		if err := fn(r); err != nil {
			return err
		}
	}
	return rs.Err()
}

// span is a run of one instance's events, by seq.
type span struct {
	Instance    string
	First, Last uint64
}

// spans are, per instance, the seqs of the events between from and to, then
// on to the first checkpoint after, so a bundle of them is signed.
func (s *store) spans(ctx context.Context, from, to time.Time) ([]span, error) {
	rs, err := s.db.QueryContext(ctx, `SELECT instance, MIN(seq), MAX(seq) FROM events WHERE time >= ? AND time < ? GROUP BY instance ORDER BY instance`,
		from.UnixNano(), to.UnixNano())
	if err != nil {
		return nil, err
	}
	var out []span
	for rs.Next() {
		var sp span
		if err := rs.Scan(&sp.Instance, &sp.First, &sp.Last); err != nil {
			rs.Close()
			return nil, err
		}
		out = append(out, sp)
	}
	rs.Close()
	for i := range out {
		var cp sql.NullInt64
		if err := s.db.QueryRowContext(ctx, `SELECT MIN(seq) FROM events WHERE instance = ? AND seq >= ? AND type = ?`,
			out[i].Instance, out[i].Last, audit.CheckpointType).Scan(&cp); err != nil {
			return nil, err
		}
		if cp.Valid {
			out[i].Last = uint64(cp.Int64)
		}
	}
	return out, nil
}

// keys are the public keys received, by key id.
func (s *store) keys(ctx context.Context) (map[string]string, error) {
	rs, err := s.db.QueryContext(ctx, `SELECT kid, pem FROM keys ORDER BY kid`)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	out := map[string]string{}
	for rs.Next() {
		var k, p string
		if err := rs.Scan(&k, &p); err != nil {
			return nil, err
		}
		out[k] = p
	}
	return out, rs.Err()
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
	rs, err := s.db.QueryContext(ctx, `SELECT c.instance, c.last_seq, c.signed, c.problems, COUNT(e.n), COALESCE(MIN(e.seq), 0), COALESCE(MIN(e.time), 0), COALESCE(MAX(e.time), 0)
		FROM chains c LEFT JOIN events e ON e.instance = c.instance GROUP BY c.instance ORDER BY c.instance`)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	var out []instanceStatus
	for rs.Next() {
		var st instanceStatus
		var oldest, newest int64
		if err := rs.Scan(&st.Instance, &st.Last, &st.Signed, &st.Problems, &st.Events, &st.First, &oldest, &newest); err != nil {
			return nil, err
		}
		if st.Events > 0 {
			st.Oldest = time.Unix(0, oldest).UTC().Format(time.RFC3339)
			st.Newest = time.Unix(0, newest).UTC().Format(time.RFC3339)
		}
		out = append(out, st)
	}
	return out, rs.Err()
}

// types are the event types the store holds, for the page's filter.
func (s *store) types(ctx context.Context) ([]string, error) {
	rs, err := s.db.QueryContext(ctx, `SELECT DISTINCT type FROM events ORDER BY type`)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	var out []string
	for rs.Next() {
		var t string
		if err := rs.Scan(&t); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rs.Err()
}

// prune deletes the events past their retention, a batch at a time so
// writes are never held up long, but none a legal hold covers. The chain
// state stays: what comes next still links.
func (s *store) prune(ctx context.Context, now time.Time, r retention) (int64, error) {
	past, args := r.past(now)
	var total int64
	for {
		s.mu.Lock()
		res, err := s.db.ExecContext(ctx, `DELETE FROM events WHERE n IN (SELECT n FROM events e WHERE `+past+` AND NOT `+heldSQL+` ORDER BY n LIMIT 5000)`, args...)
		s.mu.Unlock()
		if err != nil {
			return total, err
		}
		n, _ := res.RowsAffected()
		total += n
		if n < 5000 {
			return total, nil
		}
	}
}

// heldSQL is true for an event (e) an active legal hold covers.
const heldSQL = `EXISTS (SELECT 1 FROM holds h WHERE ` + holdMatch + `)`

// held counts the events past their retention that holds keep.
func (s *store) held(ctx context.Context, now time.Time, r retention) (int64, error) {
	past, args := r.past(now)
	var n int64
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM events e WHERE `+past+` AND `+heldSQL, args...).Scan(&n)
	return n, err
}

// size is the number of events and the database's size in bytes.
func (s *store) size(ctx context.Context) (events, bytes int64, err error) {
	if err = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM events`).Scan(&events); err != nil {
		return
	}
	var pages, pageSize int64
	if err = s.db.QueryRowContext(ctx, `PRAGMA page_count`).Scan(&pages); err != nil {
		return
	}
	err = s.db.QueryRowContext(ctx, `PRAGMA page_size`).Scan(&pageSize)
	return events, pages * pageSize, err
}
