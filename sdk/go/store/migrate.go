package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Migration is one step of the schema. Once released it never changes: a
// store remembers what ran, and refuses one that differs.
type Migration struct {
	// Part is the SDK package whose tables the step makes, such as spool;
	// "" is the plugin's own. Each part has its own numbers.
	Part string
	// Version is its number in its part, from 1, without gaps.
	Version int
	// Name says what it does, such as add-owner.
	Name string
	// SQL is its statements.
	SQL string
	// Postgres replaces SQL on PostgreSQL, for the rare step the engines
	// write differently.
	Postgres string
	// Breaking is a step older versions of the plugin cannot work with,
	// which then refuse the store. Without it they go on while a rolling
	// upgrade replaces them, so split a change in two releases: add first,
	// remove once nothing uses it.
	Breaking bool
}

func (m *Migration) sql(engine string) string {
	if engine == Postgres && m.Postgres != "" {
		return m.Postgres
	}
	return m.SQL
}

// checksum is of the step for every engine, so stores of both tell a
// changed one.
func (m *Migration) checksum() string {
	h := sha256.Sum256([]byte(m.SQL + "\x00" + m.Postgres))
	return hex.EncodeToString(h[:])
}

var fileRE = regexp.MustCompile(`^([0-9]{4})-([a-z0-9-]+?)(\.breaking)?(\.postgres)?\.sql$`)

// Load reads the migrations in dir of fsys: 0001-init.sql, 0002-add-owner.sql.
// 0003-search.postgres.sql replaces 0003-search.sql on PostgreSQL, and
// 0004-drop-old.breaking.sql is Breaking.
func Load(fsys fs.FS, dir string) ([]Migration, error) {
	files, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return nil, err
	}
	by := map[int]*Migration{}
	pg := map[int]string{}
	for _, f := range files {
		m := fileRE.FindStringSubmatch(f.Name())
		if m == nil {
			return nil, fmt.Errorf("%s: a migration is named as 0001-init.sql", f.Name())
		}
		b, err := fs.ReadFile(fsys, path.Join(dir, f.Name()))
		if err != nil {
			return nil, err
		}
		v, _ := strconv.Atoi(m[1])
		if m[4] != "" {
			pg[v] = string(b)
			continue
		}
		if by[v] != nil {
			return nil, fmt.Errorf("%s: two migrations have number %d", f.Name(), v)
		}
		by[v] = &Migration{Version: v, Name: m[2], SQL: string(b), Breaking: m[3] != ""}
	}
	for v, s := range pg {
		if by[v] == nil {
			return nil, fmt.Errorf("migration %d has a file for PostgreSQL only", v)
		}
		by[v].Postgres = s
	}
	var out []Migration
	for _, m := range by {
		out = append(out, *m)
	}
	slices.SortFunc(out, func(a, b Migration) int { return a.Version - b.Version })
	return out, checkMigrations(out)
}

// MustLoad is Load for migrations built into the plugin.
func MustLoad(fsys fs.FS, dir string) []Migration {
	ms, err := Load(fsys, dir)
	if err != nil {
		panic("store: " + err.Error())
	}
	return ms
}

// Of is ms as the steps of an SDK package's part.
func Of(part string, ms []Migration) []Migration {
	out := slices.Clone(ms)
	for i := range out {
		out[i].Part = part
	}
	return out
}

// Join is the schema of a plugin that uses SDK packages with tables of
// their own beside, or instead of, its own:
//
//	var migrations = store.Join(own, spool.Migrations, eventlog.Migrations)
func Join(parts ...[]Migration) []Migration { return slices.Concat(parts...) }

// title names the step in messages and logs.
func (m *Migration) title() string {
	if m.Part != "" {
		return fmt.Sprintf("%s %d (%s)", m.Part, m.Version, m.Name)
	}
	return fmt.Sprintf("%d (%s)", m.Version, m.Name)
}

func checkMigrations(ms []Migration) error {
	if len(ms) == 0 {
		return errors.New("the store has no migrations")
	}
	last := map[string]int{}
	for _, m := range ms {
		last[m.Part]++
		if n := last[m.Part]; m.Version != n {
			return fmt.Errorf("migration %d has number %d: they count from 1 without gaps", n, m.Version)
		}
		if m.Name == "" || strings.TrimSpace(m.SQL) == "" {
			return fmt.Errorf("migration %d has no name or no SQL", m.Version)
		}
	}
	return nil
}

// PendingError is a store that waits for kigumi db migrate.
type PendingError struct{ Pending int }

func (e *PendingError) Error() string {
	return fmt.Sprintf("the database needs %d schema change(s): run kigumi db migrate", e.Pending)
}
func (e *PendingError) Is(err error) bool { return err == ErrUnavailable }

// SchemaError is a store this version of the plugin cannot use.
type SchemaError struct{ msg string }

func (e *SchemaError) Error() string { return e.msg }

// lockKey is the advisory lock a migration holds, in its schema's database;
// the schema's name is added, so plugins do not wait for each other.
const lockKey = "kigumi-store-migrate:"

const historyTable = `CREATE TABLE IF NOT EXISTS kigumi_migrations (
	part     TEXT NOT NULL,
	version  BIGINT NOT NULL,
	name     TEXT NOT NULL,
	checksum TEXT NOT NULL,
	breaking BIGINT NOT NULL,
	applied  BIGINT NOT NULL,
	PRIMARY KEY (part, version)
)`

// applied is a migration the store had.
type applied struct {
	part           string
	version        int
	name, checksum string
	breaking       bool
	at             time.Time
}

// migrate runs the pending migrations, each in a transaction of its own
// that also waits for any other replica's; with run false, pending ones are
// a PendingError.
func (d *DB) migrate(ctx context.Context, run bool) error {
	for {
		have, err := d.history(ctx)
		if err != nil {
			return err
		}
		if err := d.checkHistory(have); err != nil {
			return err
		}
		schemaVersion.Set(float64(len(have)))
		pending := d.pending(have)
		if len(pending) == 0 {
			return nil
		}
		if !run {
			return &PendingError{Pending: len(pending)}
		}
		if err := d.step(ctx, pending[0]); err != nil {
			return err
		}
	}
}

// pending is the migrations that did not run yet.
func (d *DB) pending(have []applied) []Migration {
	ran := map[string]int{}
	for _, a := range have {
		ran[a.part]++
	}
	return slices.DeleteFunc(slices.Clone(d.opts.Migrations), func(m Migration) bool { return m.Version <= ran[m.Part] })
}

// step runs m, unless another replica did.
func (d *DB) step(ctx context.Context, m Migration) error {
	start := time.Now()
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := d.migrating(ctx, tx); err != nil {
		return fmt.Errorf("migration %s: %w", m.title(), err)
	}
	if err := places(ctx, tx); err != nil {
		return err
	}
	var last sql.NullInt64
	if err := tx.QueryRowContext(ctx, d.bind(`SELECT MAX(version) FROM kigumi_migrations WHERE part = ?`), m.Part).Scan(&last); err != nil {
		return err
	}
	if last.Int64 != int64(m.Version-1) {
		return nil // another replica ran it while this one waited
	}
	if err := d.apply(ctx, tx, m); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("migration %s: %w", m.title(), err)
	}
	slog.Info("changed the store's schema", "part", m.Part, "version", m.Version, "name", m.Name, "took", time.Since(start).Round(time.Millisecond).String())
	return nil
}

// migrating waits for whoever else changes the schema, and keeps them out
// until tx ends.
func (d *DB) migrating(ctx context.Context, tx *sql.Tx) error {
	if d.engine != Postgres {
		return nil
	}
	// The role's own limits are for queries; a migration may take longer.
	for _, q := range []string{`SET LOCAL statement_timeout = 0`, `SET LOCAL lock_timeout = '30s'`,
		`SELECT pg_advisory_xact_lock(hashtextextended('` + lockKey + `' || current_schema(), 0))`} {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	return nil
}

// places makes the tables every store has.
func places(ctx context.Context, tx *sql.Tx) error {
	for _, q := range []string{historyTable, leaseTable} {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	return nil
}

// apply runs m in tx and records that it ran.
func (d *DB) apply(ctx context.Context, tx *sql.Tx, m Migration) error {
	if _, err := tx.ExecContext(ctx, m.sql(d.engine)); err != nil {
		return fmt.Errorf("migration %s: %w", m.title(), err)
	}
	breaking := 0
	if m.Breaking {
		breaking = 1
	}
	_, err := tx.ExecContext(ctx, d.bind(`INSERT INTO kigumi_migrations (part, version, name, checksum, breaking, applied) VALUES (?, ?, ?, ?, ?, ?)`),
		m.Part, m.Version, m.Name, m.checksum(), breaking, time.Now().UnixNano())
	return err
}

// history is what ran in the store; nil for a new one.
func (d *DB) history(ctx context.Context) ([]applied, error) {
	q := `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'kigumi_migrations'`
	if d.engine == Postgres {
		q = `SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = current_schema() AND table_name = 'kigumi_migrations'`
		var schema sql.NullString
		if err := d.db.QueryRowContext(ctx, `SELECT current_schema()`).Scan(&schema); err != nil {
			return nil, err
		}
		if !schema.Valid {
			return nil, &unavailable{err: errors.New("the plugin has no schema in it: run kigumi db setup")}
		}
	}
	var n int
	if err := d.db.QueryRowContext(ctx, q).Scan(&n); err != nil || n == 0 {
		return nil, err
	}
	var out []applied
	err := each(d.db.QueryContext(ctx, `SELECT part, version, name, checksum, breaking, applied FROM kigumi_migrations ORDER BY part, version`))(func(scan func(...any) error) error {
		var a applied
		var breaking, at int64
		if err := scan(&a.part, &a.version, &a.name, &a.checksum, &breaking, &at); err != nil {
			return err
		}
		a.breaking, a.at = breaking != 0, Time(at)
		out = append(out, a)
		return nil
	})
	return out, err
}

// checkHistory refuses a store whose schema is not this plugin's, or is one
// it cannot use.
func (d *DB) checkHistory(have []applied) error {
	known := map[string][]Migration{}
	for _, m := range d.opts.Migrations {
		known[m.Part] = append(known[m.Part], m)
	}
	ran := map[string]int{}
	for _, a := range have {
		ran[a.part]++
		n := ran[a.part]
		title := (&Migration{Part: a.part, Version: a.version, Name: a.name}).title()
		if a.version != n {
			return &SchemaError{fmt.Sprintf("the store's list of schema changes has no number %d: restore it from a backup", n)}
		}
		ms := known[a.part]
		if n > len(ms) {
			if a.breaking {
				return &SchemaError{fmt.Sprintf("a newer version of the plugin changed the store, %s, in a way this one can't use: run the newer version, or restore a backup from before", title)}
			}
			continue
		}
		if m := ms[n-1]; a.checksum != m.checksum() {
			return &SchemaError{fmt.Sprintf("the store's schema change %s is not the one this plugin has (%s): the data is another plugin's, or a released change was edited", title, m.Name)}
		}
	}
	return nil
}
