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
	// Version is its number, from 1, without gaps.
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

func checkMigrations(ms []Migration) error {
	if len(ms) == 0 {
		return errors.New("the store has no migrations")
	}
	for i, m := range ms {
		if m.Version != i+1 {
			return fmt.Errorf("migration %d has number %d: they count from 1 without gaps", i+1, m.Version)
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
	version  BIGINT PRIMARY KEY,
	name     TEXT NOT NULL,
	checksum TEXT NOT NULL,
	breaking BIGINT NOT NULL,
	applied  BIGINT NOT NULL
)`

// applied is a migration the store had.
type applied struct {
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
		pending := len(d.opts.Migrations) - len(have)
		if pending <= 0 {
			return nil
		}
		if !run {
			return &PendingError{Pending: pending}
		}
		if err := d.step(ctx, len(have)); err != nil {
			return err
		}
	}
}

// step runs the migration after the first n, unless another replica did.
func (d *DB) step(ctx context.Context, n int) error {
	m := d.opts.Migrations[n]
	start := time.Now()
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if d.engine == Postgres {
		// The role's own limits are for queries; a migration may take longer.
		for _, q := range []string{`SET LOCAL statement_timeout = 0`, `SET LOCAL lock_timeout = '30s'`,
			`SELECT pg_advisory_xact_lock(hashtextextended('` + lockKey + `' || current_schema(), 0))`} {
			if _, err := tx.ExecContext(ctx, q); err != nil {
				return fmt.Errorf("migration %d (%s): %w", m.Version, m.Name, err)
			}
		}
	}
	if _, err := tx.ExecContext(ctx, historyTable); err != nil {
		return err
	}
	var last sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT MAX(version) FROM kigumi_migrations`).Scan(&last); err != nil {
		return err
	}
	if last.Int64 != int64(n) {
		return nil // another replica ran it while this one waited
	}
	if _, err := tx.ExecContext(ctx, m.sql(d.engine)); err != nil {
		return fmt.Errorf("migration %d (%s): %w", m.Version, m.Name, err)
	}
	breaking := 0
	if m.Breaking {
		breaking = 1
	}
	if _, err := tx.ExecContext(ctx, d.bind(`INSERT INTO kigumi_migrations (version, name, checksum, breaking, applied) VALUES (?, ?, ?, ?, ?)`),
		m.Version, m.Name, m.checksum(), breaking, time.Now().UnixNano()); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("migration %d (%s): %w", m.Version, m.Name, err)
	}
	slog.Info("changed the store's schema", "version", m.Version, "name", m.Name, "took", time.Since(start).Round(time.Millisecond).String())
	return nil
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
	err := each(d.db.QueryContext(ctx, `SELECT version, name, checksum, breaking, applied FROM kigumi_migrations ORDER BY version`))(func(scan func(...any) error) error {
		var a applied
		var breaking, at int64
		if err := scan(&a.version, &a.name, &a.checksum, &breaking, &at); err != nil {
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
	for i, a := range have {
		if a.version != i+1 {
			return &SchemaError{fmt.Sprintf("the store's list of schema changes has no number %d: restore it from a backup", i+1)}
		}
		if i >= len(d.opts.Migrations) {
			if a.breaking {
				return &SchemaError{fmt.Sprintf("a newer version of the plugin changed the store (%d, %s) in a way this one can't use: run the newer version, or restore a backup from before", a.version, a.name)}
			}
			continue
		}
		if m := d.opts.Migrations[i]; a.checksum != m.checksum() {
			return &SchemaError{fmt.Sprintf("the store's schema change %d (%s) is not the one this plugin has (%s): the data is another plugin's, or a released change was edited", a.version, a.name, m.Name)}
		}
	}
	return nil
}
