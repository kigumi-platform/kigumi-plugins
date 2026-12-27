// Package store keeps a plugin's records in a database: a SQLite file in
// the plugin's data directory, or PostgreSQL when the installation has one,
// with the same code for both.
//
//	//go:embed migrations/*.sql
//	var migrations embed.FS
//
//	opts, err := store.FromEnv(os.Getenv)
//	opts.Migrations = store.MustLoad(migrations, "migrations")
//	db, err := store.Open(ctx, opts)
//	defer db.Close()
//
//	err = db.Tx(ctx, func(tx *store.Tx) error {
//		_, err := tx.Exec(`INSERT INTO stars (person, entity) VALUES (?, ?)`, person, entity)
//		return err
//	})
//
// Write SQL both engines take: ? for a parameter, BIGINT for whole numbers
// and times (Time, Nanos), TEXT for text and JSON, BYTEA for bytes, and
// ON CONFLICT for an upsert. storetest runs a plugin's tests on both.
//
// A database that is away is no reason to stop: Open answers, calls fail
// with ErrUnavailable, which a plugin answers as 503, and the store
// connects by itself once it is back. Condition tells admins.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/envfile"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
)

// The engines, as Engine answers.
const (
	SQLite   = "sqlite"
	Postgres = "postgres"
)

const (
	// FileName is the SQLite file in the plugin's data directory.
	FileName = "store.db"

	// queryTimeout bounds a call whose context has no deadline of its own.
	queryTimeout   = 15 * time.Second
	connectTimeout = 5 * time.Second
	// migrateTimeout bounds one migration, the wait for another replica's
	// included.
	migrateTimeout = 10 * time.Minute
	txTries        = 5

	defaultMaxConns = 10
)

var (
	// ErrUnavailable is a database that cannot be used now: it is away, or
	// waits for its schema. Answer 503 with the code store_unavailable.
	ErrUnavailable = errors.New("the database is unavailable")
	// ErrInUse is a SQLite file another running plugin has.
	ErrInUse = errors.New("the SQLite file is in use by another running replica of the plugin; to run several, use PostgreSQL")
	// ErrNoRows is Row finding none.
	ErrNoRows = sql.ErrNoRows
)

// Options are where the records are kept and their schema.
type Options struct {
	// DataDir is the plugin's data directory, which holds the SQLite file.
	DataDir string
	// URL is the PostgreSQL database, postgres://...; "" is SQLite.
	URL string
	// Migrations are the schema, oldest first (Load).
	Migrations []Migration
	// Manual leaves pending migrations to kigumi db migrate: the store is
	// unavailable until they ran.
	Manual bool
	// Ask gets the URL from core, for a plugin that runs elsewhere: called
	// for each new connection, so a changed password is followed. FromEnv
	// sets it for KIGUMI_DATABASE=core.
	Ask func(ctx context.Context) (string, error)
	// MaxConns is the most PostgreSQL connections, 10 by default.
	MaxConns int
	// Tool opens the store for a command run beside the plugin: it does
	// not take the SQLite file for itself, and never migrates.
	Tool bool
}

// FromEnv reads Options from the environment core or a deployment gives a
// plugin: KIGUMI_DATA_DIR, KIGUMI_DATABASE_URL (or KIGUMI_DATABASE_URL_FILE,
// a file holding it), KIGUMI_DATABASE_MIGRATE, auto or manual, and
// KIGUMI_DATABASE_MAX_CONNECTIONS. For a plugin that runs elsewhere,
// KIGUMI_DATABASE=core asks core for its URL, with KIGUMI_CORE and the
// plugin's token.
func FromEnv(getenv func(string) string) (Options, error) {
	o := Options{DataDir: getenv("KIGUMI_DATA_DIR"), URL: getenv("KIGUMI_DATABASE_URL")}
	if f := getenv("KIGUMI_DATABASE_URL_FILE"); f != "" {
		if o.URL != "" {
			return o, errors.New("set KIGUMI_DATABASE_URL or KIGUMI_DATABASE_URL_FILE, not both")
		}
		b, err := os.ReadFile(f)
		if err != nil {
			return o, fmt.Errorf("KIGUMI_DATABASE_URL_FILE: %w", err)
		}
		if o.URL = strings.TrimSpace(string(b)); o.URL == "" {
			return o, fmt.Errorf("KIGUMI_DATABASE_URL_FILE: %s is empty", f)
		}
	}
	switch m := getenv("KIGUMI_DATABASE_MIGRATE"); m {
	case "", "auto":
	case "manual":
		o.Manual = true
	default:
		return o, fmt.Errorf("KIGUMI_DATABASE_MIGRATE is %q, want auto or manual", m)
	}
	if n := getenv("KIGUMI_DATABASE_MAX_CONNECTIONS"); n != "" {
		v, err := strconv.Atoi(n)
		if err != nil || v < 1 {
			return o, fmt.Errorf("KIGUMI_DATABASE_MAX_CONNECTIONS is %q, want a number from 1", n)
		}
		o.MaxConns = v
	}
	switch from := getenv("KIGUMI_DATABASE"); from {
	case "":
	case "core":
		if o.URL != "" {
			return o, errors.New("set KIGUMI_DATABASE=core or a KIGUMI_DATABASE_URL, not both")
		}
		token := envfile.Getenv(getenv)("KIGUMI_TOKEN")
		if getenv("KIGUMI_CORE") == "" || token == "" {
			return o, errors.New("KIGUMI_DATABASE=core needs KIGUMI_CORE and KIGUMI_TOKEN")
		}
		o.Ask = askCore(getenv("KIGUMI_CORE"), token)
	default:
		return o, fmt.Errorf("KIGUMI_DATABASE is %q, want core or nothing", from)
	}
	return o, nil
}

// askCore answers the plugin's URL as core gives it now.
func askCore(base, token string) func(context.Context) (string, error) {
	hc := &http.Client{Timeout: connectTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return func(ctx context.Context) (string, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(base, "/")+"/_kigumi/database", nil)
		if err != nil {
			return "", err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := hc.Do(req)
		if err != nil {
			return "", &unavailable{err: errors.New("core can't be asked where the database is")}
		}
		defer resp.Body.Close()
		var a struct {
			URL string `json:"url"`
		}
		if resp.StatusCode >= 500 {
			return "", &unavailable{err: errors.New("core is not ready to say where the database is")}
		}
		if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&a) != nil || a.URL == "" {
			return "", &unavailable{err: fmt.Errorf("core doesn't say where the database is (%d): it needs the database setting in kigumi.yml", resp.StatusCode)}
		}
		return a.URL, nil
	}
}

// DB is a plugin's store. It is safe for concurrent use.
type DB struct {
	db     *sql.DB
	engine string
	opts   Options
	lock   *os.File

	mu   sync.Mutex
	err  error // why it is unavailable; nil once ready
	stop context.CancelFunc
	done chan struct{}
}

// Open opens the store and brings its schema up to date. It fails on what
// waiting does not fix: bad options, a SQLite file it cannot use, or a
// schema this version of the plugin cannot. PostgreSQL that is away is not
// one: the store is unavailable, and connects once it is back.
func Open(ctx context.Context, opts Options) (*DB, error) {
	if err := checkMigrations(opts.Migrations); err != nil {
		return nil, err
	}
	d := &DB{opts: opts, done: make(chan struct{})}
	var err error
	if opts.URL != "" || opts.Ask != nil {
		err = d.openPostgres(ctx)
	} else {
		err = d.openSQLite()
	}
	if err != nil {
		return nil, err
	}
	first, cancel := context.WithTimeout(ctx, migrateTimeout)
	err = d.prepare(first)
	cancel()
	if err != nil && !errors.Is(err, ErrUnavailable) {
		d.close()
		return nil, err
	}
	d.setErr(err)
	run, stop := context.WithCancel(context.Background())
	d.stop = stop
	go d.reconnect(run)
	return d, nil
}

func (d *DB) openPostgres(context.Context) error {
	d.engine = Postgres
	if d.opts.Ask != nil {
		// Where it is comes with each connection, so core may be away now.
		cfg, err := pgx.ParseConfig("postgres://core.invalid/unknown")
		if err != nil {
			return err
		}
		d.db = stdlib.OpenDB(*cfg, stdlib.OptionBeforeConnect(func(ctx context.Context, c *pgx.ConnConfig) error {
			u, err := d.opts.Ask(ctx)
			if err != nil {
				return err
			}
			now, err := pgx.ParseConfig(u)
			if err != nil {
				return errors.New("core gave a database URL that is not PostgreSQL's")
			}
			if now.ConnectTimeout == 0 {
				now.ConnectTimeout = connectTimeout
			}
			*c = *now
			return nil
		}))
		d.limits()
		return nil
	}
	cfg, err := pgx.ParseConfig(d.opts.URL)
	if err != nil {
		return errors.New("the database URL is not a PostgreSQL URL") // err may show the URL
	}
	if u, err := url.Parse(d.opts.URL); err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		return errors.New("the database URL must start with postgres://")
	}
	if cfg.ConnectTimeout == 0 {
		cfg.ConnectTimeout = connectTimeout
	}
	d.db = stdlib.OpenDB(*cfg)
	d.limits()
	return nil
}

// limits bounds the connections to PostgreSQL.
func (d *DB) limits() {
	n := d.opts.MaxConns
	if n <= 0 {
		n = defaultMaxConns
	}
	d.db.SetMaxOpenConns(n)
	d.db.SetMaxIdleConns(max(1, n/2))
	d.db.SetConnMaxIdleTime(5 * time.Minute)
	d.db.SetConnMaxLifetime(30 * time.Minute) // to follow a failover or a new password
}

func (d *DB) openSQLite() error {
	if d.opts.DataDir == "" {
		return errors.New("no data directory: set KIGUMI_DATA_DIR")
	}
	path := filepath.Join(d.opts.DataDir, FileName)
	if d.opts.Tool {
		if _, err := os.Stat(path); err != nil {
			return err
		}
	} else {
		if err := os.MkdirAll(d.opts.DataDir, 0o700); err != nil {
			return err
		}
		l, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			return err
		}
		if err := syscall.Flock(int(l.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			l.Close()
			if errors.Is(err, syscall.EWOULDBLOCK) {
				return fmt.Errorf("%s: %w", path, ErrInUse)
			}
			return fmt.Errorf("%s.lock: %w", path, err)
		}
		d.lock = l
		// SQLite makes its files as the umask says; this one's mode is
		// what its -wal and -shm get too.
		f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
		if err == nil {
			err = f.Close()
		}
		if err != nil {
			d.close()
			return err
		}
	}
	// Every commit is synced: what a plugin said it kept is kept. A
	// transaction takes the write lock as it begins, so none fails halfway
	// as another wrote.
	q := url.Values{"_pragma": {"journal_mode(WAL)", "synchronous(FULL)", "busy_timeout(5000)", "foreign_keys(ON)"}, "_txlock": {"immediate"}}
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Opaque: (&url.URL{Path: path}).EscapedPath(), RawQuery: q.Encode()}).String())
	if err != nil {
		d.close()
		return err
	}
	d.engine, d.db = SQLite, db
	return nil
}

// prepare connects and brings the schema up to date.
func (d *DB) prepare(ctx context.Context) error {
	pctx, cancel := context.WithTimeout(ctx, connectTimeout)
	err := d.db.PingContext(pctx)
	cancel()
	if err != nil {
		return d.wrap(err)
	}
	return d.wrap(d.migrate(ctx, !d.opts.Manual && !d.opts.Tool))
}

// reconnect makes an unavailable store ready again, and notices one that
// went away while nobody asked.
func (d *DB) reconnect(ctx context.Context) {
	defer close(d.done)
	wait := time.Second
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		var err error
		if d.Err() != nil {
			tctx, cancel := context.WithTimeout(ctx, migrateTimeout)
			err = d.prepare(tctx)
			cancel()
		} else {
			pctx, cancel := context.WithTimeout(ctx, connectTimeout)
			err = d.wrap(d.db.PingContext(pctx))
			cancel()
		}
		if ctx.Err() != nil {
			return
		}
		d.setErr(err)
		if wait = 10 * time.Second; err != nil {
			wait = 2 * time.Second
		}
	}
}

func (d *DB) setErr(err error) {
	d.mu.Lock()
	before := d.err
	d.err = err
	d.mu.Unlock()
	up.Set(b2f(err == nil))
	switch {
	case err != nil && (before == nil || before.Error() != err.Error()):
		slog.Error("the store is unavailable", "engine", d.engine, "error", err)
	case err == nil && before != nil:
		slog.Info("the store is available again", "engine", d.engine)
	}
}

func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

// Err is nil while the store can be used, else why not.
func (d *DB) Err() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.err
}

// Engine is SQLite or Postgres.
func (d *DB) Engine() string { return d.engine }

// Size is how many bytes the store takes.
func (d *DB) Size(ctx context.Context) (n int64, err error) {
	q := `SELECT page_count * page_size FROM pragma_page_count(), pragma_page_size()`
	if d.engine == Postgres {
		q = `SELECT CAST(COALESCE(SUM(pg_total_relation_size(c.oid)), 0) AS BIGINT)
			FROM pg_class c JOIN pg_namespace s ON s.oid = c.relnamespace WHERE s.nspname = current_schema() AND c.relkind = 'r'`
	}
	err = d.Row(ctx, q, nil, &n)
	return n, err
}

// StoreReady is the condition SetCondition sets.
const StoreReady = "StoreReady"

// SetCondition sets StoreReady on c, as the plugin answers its health, and
// whether other replicas see its records: those in SQLite they don't.
func (d *DB) SetCondition(c *health.Conditions) {
	c.SetOwnRecords(d.engine == SQLite)
	err := d.Err()
	var p *PendingError
	switch {
	case err == nil:
		c.Set(StoreReady, true, "Ready", "")
	case errors.As(err, &p):
		c.Set(StoreReady, false, "MigrationPending", p.Error())
	default:
		c.Set(StoreReady, false, "Unavailable", err.Error())
	}
}

// Close closes the store.
func (d *DB) Close() error {
	d.stop()
	<-d.done
	return d.close()
}

func (d *DB) close() error {
	var err error
	if d.db != nil {
		err = d.db.Close()
	}
	if d.lock != nil {
		d.lock.Close() // frees the lock
	}
	return err
}

// Tx is a transaction, in Tx's function.
type Tx struct {
	ctx context.Context
	tx  *sql.Tx
	d   *DB
}

// Tx runs do in a transaction, committed when do returns nil. It runs do
// again when the database could not order it with another transaction, so do
// changes nothing but through tx.
func (d *DB) Tx(ctx context.Context, do func(tx *Tx) error) error {
	return d.run(ctx, "tx", func(ctx context.Context) error {
		var err error
		for try := range txTries {
			if try > 0 {
				select {
				case <-ctx.Done():
					return err
				case <-time.After(time.Duration(try*try) * 10 * time.Millisecond):
				}
			}
			if err = d.once(ctx, do); !again(err) {
				return err
			}
		}
		return err
	})
}

func (d *DB) once(ctx context.Context, do func(*Tx) error) error {
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := do(&Tx{ctx: ctx, tx: tx, d: d}); err != nil {
		return err
	}
	return tx.Commit()
}

// Now is the time every replica goes by: PostgreSQL's, or with SQLite this
// process's.
func (t *Tx) Now() (time.Time, error) {
	if t.d.engine == SQLite {
		return time.Now(), nil
	}
	var n int64
	err := t.Row(`SELECT `+pgNow, nil, &n)
	return Time(n), err
}

// Lock has transactions that lock the same name run one after another, on
// every replica, until each ends. With SQLite all of them do.
func (t *Tx) Lock(name string) error {
	if t.d.engine == SQLite {
		return nil
	}
	_, err := t.Exec(`SELECT pg_advisory_xact_lock(hashtextextended(?, 0))`, name)
	return err
}

// Exec runs a statement and answers how many rows it changed.
func (d *DB) Exec(ctx context.Context, q string, args ...any) (n int64, err error) {
	err = d.run(ctx, "exec", func(ctx context.Context) error {
		n, err = affected(d.db.ExecContext(ctx, d.bind(q), args...))
		return err
	})
	return n, err
}

// Row scans the first row into dest; ErrNoRows when there is none.
func (d *DB) Row(ctx context.Context, q string, args []any, dest ...any) error {
	return d.run(ctx, "query", func(ctx context.Context) error {
		return d.db.QueryRowContext(ctx, d.bind(q), args...).Scan(dest...)
	})
}

// Each calls row for each row, whose scan reads its columns. The rows hold
// a connection meanwhile: row makes no other call to the store.
func (d *DB) Each(ctx context.Context, q string, args []any, row func(scan func(dest ...any) error) error) error {
	return d.run(ctx, "query", func(ctx context.Context) error {
		return each(d.db.QueryContext(ctx, d.bind(q), args...))(row)
	})
}

// Exec is DB.Exec in the transaction.
func (t *Tx) Exec(q string, args ...any) (int64, error) {
	return affected(t.tx.ExecContext(t.ctx, t.d.bind(q), args...))
}

// Row is DB.Row in the transaction.
func (t *Tx) Row(q string, args []any, dest ...any) error {
	return t.tx.QueryRowContext(t.ctx, t.d.bind(q), args...).Scan(dest...)
}

// Each is DB.Each in the transaction.
func (t *Tx) Each(q string, args []any, row func(scan func(dest ...any) error) error) error {
	return each(t.tx.QueryContext(t.ctx, t.d.bind(q), args...))(row)
}

func affected(r sql.Result, err error) (int64, error) {
	if err != nil {
		return 0, err
	}
	return r.RowsAffected()
}

func each(rows *sql.Rows, err error) func(func(func(...any) error) error) error {
	return func(row func(func(...any) error) error) error {
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			if err := row(rows.Scan); err != nil {
				return err
			}
		}
		return rows.Err()
	}
}

// run does one call, within its time, counted, with errors as callers tell
// them apart.
func (d *DB) run(ctx context.Context, op string, do func(context.Context) error) error {
	if err := d.Err(); err != nil {
		return err
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, queryTimeout)
		defer cancel()
	}
	start := time.Now()
	err := d.wrap(do(ctx))
	duration.WithLabelValues(op).Observe(time.Since(start).Seconds())
	if err != nil && !errors.Is(err, sql.ErrNoRows) && (errors.Is(err, ErrUnavailable) || isDriver(err)) {
		failures.WithLabelValues(op).Inc()
	}
	return err
}

// bind writes q's ? as the engine takes parameters. One in quotes or a
// comment is left alone.
func (d *DB) bind(q string) string {
	if d.engine != Postgres {
		return q
	}
	return numbered(q)
}

func numbered(q string) string {
	if !strings.Contains(q, "?") {
		return q
	}
	var b strings.Builder
	n := 0
	for i := 0; i < len(q); i++ {
		c := q[i]
		end := -1
		switch {
		case c == '\'' || c == '"':
			end = strings.IndexByte(q[i+1:], c)
		case c == '-' && strings.HasPrefix(q[i:], "--"):
			end = strings.IndexByte(q[i+1:], '\n')
		case c == '?':
			n++
			fmt.Fprintf(&b, "$%d", n)
			continue
		default:
			b.WriteByte(c)
			continue
		}
		if end < 0 {
			b.WriteString(q[i:])
			break
		}
		b.WriteString(q[i : i+end+2])
		i += end + 1
	}
	return b.String()
}

// wrap makes ErrUnavailable of an error that says the database is away.
func (d *DB) wrap(err error) error {
	if err == nil || errors.Is(err, ErrUnavailable) || !away(err) {
		return err
	}
	return &unavailable{err: err}
}

type unavailable struct{ err error }

func (u *unavailable) Error() string {
	var c *pgconn.ConnectError
	if errors.As(u.err, &c) { // its text names the user and database
		var pg *pgconn.PgError
		if errors.As(u.err, &pg) {
			if pg.Code[:2] == "28" || pg.Code[:2] == "3D" {
				return ErrUnavailable.Error() + ": " + pg.Message + "; if it was never set up, run kigumi db setup"
			}
			return ErrUnavailable.Error() + ": " + pg.Message
		}
		return ErrUnavailable.Error() + ": " + reason(u.err)
	}
	return ErrUnavailable.Error() + ": " + u.err.Error()
}
func (u *unavailable) Is(err error) bool { return err == ErrUnavailable }
func (u *unavailable) Unwrap() error     { return u.err }

func away(err error) bool {
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		// connection exceptions, no room for more, an operator stopping
		// it, and a sign-in or database that is not set up yet
		switch pg.Code[:2] {
		case "08", "53", "28", "3D":
			return true
		}
		switch pg.Code {
		case "57P01", "57P02", "57P03", "25006", // 25006: a replica not yet promoted
			"55P03", "57014": // waited too long, for a lock or to finish
			return true
		}
		return false
	}
	var c *pgconn.ConnectError
	if errors.As(err, &c) || pgconn.SafeToRetry(err) {
		return true
	}
	var l *sqlite.Error
	if errors.As(err, &l) {
		switch l.Code() & 0xff {
		case sqlite3.SQLITE_FULL, sqlite3.SQLITE_IOERR, sqlite3.SQLITE_CANTOPEN, sqlite3.SQLITE_READONLY:
			return true
		}
		return false
	}
	var n interface{ Timeout() bool }
	return errors.Is(err, sql.ErrConnDone) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) ||
		(errors.As(err, &n) && !errors.Is(err, context.Canceled)) || strings.Contains(err.Error(), "unexpected EOF")
}

// again says whether a transaction that failed with err may pass if tried
// again: a deadlock, one that could not be put in order, or a busy file.
func again(err error) bool {
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		return pg.Code == "40001" || pg.Code == "40P01"
	}
	var l *sqlite.Error
	return errors.As(err, &l) && l.Code()&0xff == sqlite3.SQLITE_BUSY
}

func isDriver(err error) bool {
	var pg *pgconn.PgError
	var l *sqlite.Error
	return errors.As(err, &pg) || errors.As(err, &l)
}

// IsConflict says whether err is a row refused as another has its key.
func IsConflict(err error) bool {
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		return pg.Code == "23505"
	}
	var l *sqlite.Error
	return errors.As(err, &l) && (l.Code() == sqlite3.SQLITE_CONSTRAINT_UNIQUE || l.Code() == sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY)
}

// Nanos is t as the store keeps times; 0 for none.
func Nanos(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixNano()
}

// Time is the time Nanos gave n for, in UTC.
func Time(n int64) time.Time {
	if n == 0 {
		return time.Time{}
	}
	return time.Unix(0, n).UTC()
}

// Text is s as both engines keep it: PostgreSQL refuses a NUL and what is
// not UTF-8, which text from outside can hold. Use it for that, or one
// such value fails its transaction each time it is tried.
func Text(s string) string {
	return strings.ToValidUTF8(strings.ReplaceAll(s, "\x00", "\uFFFD"), "\uFFFD")
}
