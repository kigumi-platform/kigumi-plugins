package store

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"
)

// An export is a store's records as lines of JSON, the same from both
// engines: exportHead, then for each table exportTable and an array for
// each row, then exportEnd. Whole numbers are JSON numbers, bytes base64.

// exportFormat is raised when an older version could not read the export.
const exportFormat = 1

type exportHead struct {
	Format     int               `json:"kigumiStore"`
	Plugin     string            `json:"plugin,omitempty"`
	Engine     string            `json:"engine"`
	Created    time.Time         `json:"created"`
	Migrations []exportMigration `json:"migrations"`
}

type exportMigration struct {
	Part     string `json:"part,omitempty"`
	Version  int    `json:"version"`
	Name     string `json:"name"`
	Checksum string `json:"checksum"`
}

type exportTable struct {
	Table   string         `json:"table"`
	Columns []exportColumn `json:"columns"`
}

type exportColumn struct {
	Name string `json:"name"`
	Type string `json:"type"` // BIGINT, TEXT or BYTEA
}

type exportEnd struct {
	End    bool               `json:"end"`
	Tables map[string]*digest `json:"tables"`
}

// digest is how many rows a table has and a sum of their hashes, which
// does not depend on their order.
type digest struct {
	Rows int64  `json:"rows"`
	Sum  string `json:"sum"`
	sum  [4]uint64
}

func (g *digest) add(line []byte) {
	h := sha256.Sum256(line)
	for i := range g.sum {
		g.sum[i] += binary.BigEndian.Uint64(h[i*8:])
	}
	g.Rows++
}

func (g *digest) done() *digest {
	var b []byte
	for _, n := range g.sum {
		b = binary.BigEndian.AppendUint64(b, n)
	}
	g.Sum = hex.EncodeToString(b)
	return g
}

// ownTable says whether name is one every store has (places): which steps
// ran and who leads belong to a store's place, not to its records.
func ownTable(name string) bool { return strings.HasPrefix(name, "kigumi_") }

func quoted(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }

// jsonLine is v on a line of its own.
func jsonLine(v any) ([]byte, error) {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	err := e.Encode(v)
	return b.Bytes(), err
}

// tablesIn are the store's tables, by name.
func tablesIn(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, engine string) ([]string, error) {
	list := `SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite\_%' ESCAPE '\' ORDER BY name`
	if engine == Postgres {
		list = `SELECT table_name FROM information_schema.tables WHERE table_schema = current_schema() AND table_type = 'BASE TABLE' ORDER BY table_name`
	}
	var out []string
	err := each(q.QueryContext(ctx, list))(func(scan func(...any) error) error {
		var t string
		err := scan(&t)
		out = append(out, t)
		return err
	})
	return out, err
}

// expected runs the plugin's migrations in memory: the tables any version
// of its schema up to this one has, with how many rows a new store has.
func (d *DB) expected(ctx context.Context) (map[string]int64, error) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return nil, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	out := map[string]int64{}
	var now []string
	for _, m := range d.opts.Migrations {
		if _, err := db.ExecContext(ctx, m.SQL); err != nil {
			return nil, fmt.Errorf("migration %s: %w", m.title(), err)
		}
		if now, err = tablesIn(ctx, db, SQLite); err != nil {
			return nil, err
		}
		for _, t := range now {
			out[t] = 0
		}
	}
	for _, t := range now {
		var n int64
		// quoted escapes the name.
		// nosemgrep: go.lang.security.audit.database.string-formatted-query.string-formatted-query
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+quoted(t)).Scan(&n); err != nil {
			return nil, err
		}
		out[t] = n
	}
	return out, nil
}

// theirs answers the store's tables that hold records, and refuses one with
// tables that are not the plugin's: they would be moved, or dropped, too.
func (d *DB) theirs(ctx context.Context, tx *sql.Tx, known map[string]int64) ([]string, error) {
	all, err := tablesIn(ctx, tx, d.engine)
	if err != nil {
		return nil, err
	}
	out := slices.DeleteFunc(all, ownTable)
	for _, t := range out {
		if _, ok := known[t]; !ok {
			return nil, &SchemaError{fmt.Sprintf("the database has a table %s that is not this plugin's: give the plugin a schema of its own", t)}
		}
	}
	return out, nil
}

// columns are table's, each of a type both engines have.
func (d *DB) columns(ctx context.Context, tx *sql.Tx, table string) ([]exportColumn, error) {
	q := `SELECT name, type FROM pragma_table_info(?) ORDER BY cid`
	if d.engine == Postgres {
		q = `SELECT column_name, data_type FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = $1 ORDER BY ordinal_position`
	}
	var out []exportColumn
	err := each(tx.QueryContext(ctx, q, table))(func(scan func(...any) error) error {
		var c exportColumn
		if err := scan(&c.Name, &c.Type); err != nil {
			return err
		}
		if c.Type = strings.ToUpper(c.Type); c.Type != "BIGINT" && c.Type != "TEXT" && c.Type != "BYTEA" {
			return fmt.Errorf("%s.%s is of type %s, which can't be exported: use BIGINT, TEXT or BYTEA", table, c.Name, c.Type)
		}
		out = append(out, c)
		return nil
	})
	return out, err
}

// rows calls line with each row of table as its export has it.
func (d *DB) rows(ctx context.Context, tx *sql.Tx, t exportTable, line func([]byte) error) (*digest, error) {
	names := make([]string, len(t.Columns))
	for i, c := range t.Columns {
		names[i] = quoted(c.Name)
	}
	g := &digest{}
	vals, dest := make([]any, len(names)), make([]any, len(names))
	for i := range vals {
		dest[i] = &vals[i]
	}
	err := each(tx.QueryContext(ctx, `SELECT `+strings.Join(names, ", ")+` FROM `+quoted(t.Table)))(func(scan func(...any) error) error {
		clear(vals)
		if err := scan(dest...); err != nil {
			return err
		}
		for i, c := range t.Columns {
			var ok bool
			if vals[i], ok = exported(vals[i], c.Type); !ok {
				return fmt.Errorf("%s.%s has a value that is not %s", t.Table, c.Name, c.Type)
			}
		}
		b, err := jsonLine(vals)
		if err != nil {
			return err
		}
		g.add(b)
		if line == nil {
			return nil
		}
		return line(b)
	})
	if err != nil {
		return nil, fmt.Errorf("the table %s: %w", t.Table, err)
	}
	return g.done(), nil
}

// exported is v, from a column of type typ, as JSON has it. SQLite does not
// hold a column to its type.
func exported(v any, typ string) (any, bool) {
	switch x := v.(type) {
	case nil:
		return nil, true
	case int64:
		return x, typ == "BIGINT"
	case string:
		if typ == "BYTEA" {
			return base64.StdEncoding.EncodeToString([]byte(x)), true
		}
		return Text(x), typ == "TEXT"
	case []byte:
		if typ == "TEXT" {
			return Text(string(x)), true
		}
		return base64.StdEncoding.EncodeToString(x), typ == "BYTEA"
	}
	return nil, false
}

// imported is the value to store for v of an export.
func imported(v any, typ string) (any, error) {
	switch x := v.(type) {
	case nil:
		return nil, nil
	case json.Number:
		if typ == "BIGINT" {
			return strconv.ParseInt(x.String(), 10, 64)
		}
	case string:
		switch typ {
		case "TEXT":
			return x, nil
		case "BYTEA":
			return base64.StdEncoding.DecodeString(x)
		}
	}
	return nil, fmt.Errorf("a value is not %s", typ)
}

// long lets a transaction take the time it needs: the login's limits are
// for a plugin's queries. Newer servers have limits older ones do not.
func (d *DB) long(ctx context.Context, tx *sql.Tx) error {
	if d.engine != Postgres {
		return nil
	}
	_, err := tx.ExecContext(ctx, `SELECT set_config(name, '0', true) FROM pg_settings
		WHERE name IN ('statement_timeout', 'idle_in_transaction_session_timeout', 'transaction_timeout')`)
	return err
}

// stopped fails while the plugin runs. On SQLite, opening the file for
// itself said so already.
func (d *DB) stopped(ctx context.Context, tx *sql.Tx) error {
	if d.engine != Postgres {
		return nil
	}
	// Every login of the plugin counts, such as one of a key used before; an
	// admin's does not.
	const q = `SELECT COUNT(*) FROM pg_stat_activity a JOIN pg_roles r ON r.rolname = a.usename JOIN pg_namespace s ON s.nspname = current_schema()
		WHERE a.pid <> pg_backend_pid() AND a.datname = current_database() AND (a.usename = session_user
			OR (NOT r.rolsuper AND NOT r.rolcreaterole AND pg_has_role(r.oid, s.nspowner, 'MEMBER')))`
	for try := 0; ; try++ {
		var n int
		// The server's list is kept for a transaction unless told to look again.
		if _, err := tx.ExecContext(ctx, `SELECT pg_stat_clear_snapshot()`); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, q).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return nil
		}
		if try == 10 { // one that just stopped is gone by now
			return errRunning
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

var errRunning = errors.New("the plugin is running: stop kigumi, and every replica of the plugin, first")

// export writes the store's records to w, all as they were at one moment,
// and answers how many.
func (d *DB) export(ctx context.Context, w io.Writer, plugin string, stopped bool) (int64, error) {
	known, err := d.expected(ctx)
	if err != nil {
		return 0, err
	}
	have, err := d.history(ctx)
	if err != nil {
		return 0, err
	}
	if len(have) == 0 {
		return 0, errNoRecords
	}
	if err := d.checkHistory(have); err != nil {
		return 0, err
	}
	if len(have) > len(d.opts.Migrations) {
		return 0, &SchemaError{"a newer version of the plugin changed the schema: export with that version"}
	}
	tx, err := d.db.BeginTx(ctx, &sql.TxOptions{Isolation: isolation(d.engine), ReadOnly: true})
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if err := d.long(ctx, tx); err != nil {
		return 0, err
	}
	if stopped {
		if err := d.stopped(ctx, tx); err != nil {
			return 0, err
		}
	}
	out := bufio.NewWriterSize(w, 1<<20)
	put := func(v any) error {
		b, err := jsonLine(v)
		if err == nil {
			_, err = out.Write(b)
		}
		return err
	}
	head := exportHead{Format: exportFormat, Plugin: plugin, Engine: d.engine, Created: time.Now().UTC().Truncate(time.Second)}
	for _, a := range have {
		head.Migrations = append(head.Migrations, exportMigration{a.part, a.version, a.name, a.checksum})
	}
	if err := put(head); err != nil {
		return 0, err
	}
	tables, err := d.theirs(ctx, tx, known)
	if err != nil {
		return 0, err
	}
	end := exportEnd{End: true, Tables: map[string]*digest{}}
	var n int64
	for _, name := range tables {
		t := exportTable{Table: name}
		if t.Columns, err = d.columns(ctx, tx, name); err != nil {
			return 0, err
		}
		if err := put(t); err != nil {
			return 0, err
		}
		g, err := d.rows(ctx, tx, t, func(b []byte) error { _, err := out.Write(b); return err })
		if err != nil {
			return 0, err
		}
		end.Tables[name] = g
		n += g.Rows
	}
	if err := put(end); err != nil {
		return 0, err
	}
	if err := out.Flush(); err != nil {
		return 0, err
	}
	tx.Rollback() // for its connection
	now, err := d.history(ctx)
	if err == nil && len(now) != len(have) {
		err = errors.New("the schema changed meanwhile: export again")
	}
	return n, err
}

func isolation(engine string) sql.IsolationLevel {
	if engine == Postgres {
		return sql.LevelRepeatableRead // one snapshot for every table
	}
	return sql.LevelDefault
}

// errNoRecords is a store that was never opened.
var errNoRecords = errors.New("it has no records yet")

// errCut is an export that ends early.
var errCut = errors.New("the export is incomplete: it was cut off, or making it failed")

// load puts the records of the export r in the store, in one transaction:
// all of them, or nothing changes. The store must have none, unless replace
// says to drop them. An export of an older version is brought up to date.
func (d *DB) load(ctx context.Context, r io.Reader, replace bool) (int64, error) {
	in := bufio.NewReaderSize(r, 1<<20)
	var head exportHead
	line, err := in.ReadBytes('\n')
	if err != nil && len(line) == 0 {
		if err == io.EOF {
			return 0, errors.New("there is no export to read")
		}
		return 0, err
	}
	if json.Unmarshal(line, &head) != nil || head.Format == 0 {
		return 0, errors.New("this is not an export of a plugin's records")
	}
	if head.Format > exportFormat {
		return 0, errors.New("a newer version of the plugin made the export: import it with that version")
	}
	first, rest, err := d.steps(head)
	if err != nil {
		return 0, err
	}
	known, err := d.expected(ctx)
	if err != nil {
		return 0, err
	}
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if err := d.long(ctx, tx); err != nil {
		return 0, err
	}
	if err := d.stopped(ctx, tx); err != nil {
		return 0, err
	}
	// A plugin that starts meanwhile waits here for its schema.
	if err := d.migrating(ctx, tx); err != nil {
		return 0, err
	}
	if err := d.clear(ctx, tx, known, replace); err != nil {
		return 0, err
	}
	if err := places(ctx, tx); err != nil {
		return 0, err
	}
	for _, m := range first {
		if err := d.apply(ctx, tx, m); err != nil {
			return 0, err
		}
	}
	n, err := d.fill(ctx, tx, in, known)
	if err != nil {
		return 0, err
	}
	for _, m := range rest {
		if err := d.apply(ctx, tx, m); err != nil {
			return 0, err
		}
	}
	return n, tx.Commit()
}

// steps splits the migrations in those the export's store had and those it
// lacks.
func (d *DB) steps(head exportHead) (first, rest []Migration, err error) {
	had := map[string]map[int]string{}
	for _, m := range head.Migrations {
		if had[m.Part] == nil {
			had[m.Part] = map[int]string{}
		}
		had[m.Part][m.Version] = m.Checksum
	}
	for _, m := range d.opts.Migrations {
		sum, ok := had[m.Part][m.Version]
		if !ok {
			rest = append(rest, m)
			continue
		}
		if sum != m.checksum() {
			return nil, nil, &SchemaError{"the export is of another plugin, or of a build of this one with another schema"}
		}
		first = append(first, m)
	}
	switch {
	case len(first) == 0:
		return nil, nil, &SchemaError{"the export is of another plugin"}
	case len(first) < len(head.Migrations):
		return nil, nil, &SchemaError{"a newer version of the plugin made the export: import it with that version"}
	}
	return first, rest, nil
}

// clear drops the store's tables, which must hold no records unless
// replace.
func (d *DB) clear(ctx context.Context, tx *sql.Tx, known map[string]int64, replace bool) error {
	tables, err := d.theirs(ctx, tx, known)
	if err != nil {
		return err
	}
	for _, t := range tables {
		if !replace {
			var n int64
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+quoted(t)).Scan(&n); err != nil {
				return err
			}
			if n > known[t] {
				return errNotEmpty
			}
		}
	}
	for _, t := range append(tables, "kigumi_migrations", "kigumi_leases") {
		if _, err := tx.ExecContext(ctx, `DROP TABLE IF EXISTS `+quoted(t)); err != nil {
			return err
		}
	}
	return nil
}

var errNotEmpty = errors.New("the database already has records of the plugin: --replace deletes them first")

// What one INSERT of an import takes at most.
const (
	loadRows  = 500
	loadArgs  = 30_000 // SQLite takes 32766, PostgreSQL 65535
	loadBytes = 4 << 20
)

// fill reads the export's tables into the store's, then reads those back:
// they must be what was exported.
func (d *DB) fill(ctx context.Context, tx *sql.Tx, in *bufio.Reader, known map[string]int64) (int64, error) {
	tables := map[string]exportTable{}
	var t exportTable
	var into string
	var args []any
	size := 0
	flush := func() error {
		if len(args) == 0 {
			return nil
		}
		row := ", (" + strings.Repeat("?, ", len(t.Columns)-1) + "?)"
		_, err := tx.ExecContext(ctx, d.bind(into+strings.Repeat(row, len(args)/len(t.Columns))[2:]), args...)
		args, size = args[:0], 0
		if err != nil {
			return fmt.Errorf("the table %s: %w", t.Table, err)
		}
		return nil
	}
	for {
		line, err := in.ReadBytes('\n')
		if err == io.EOF {
			return 0, errCut
		}
		if err != nil {
			return 0, err
		}
		if line[0] == '[' {
			dec := json.NewDecoder(bytes.NewReader(line))
			dec.UseNumber()
			var row []any
			if err := dec.Decode(&row); err != nil || len(row) != len(t.Columns) || len(row) == 0 {
				return 0, fmt.Errorf("the export is damaged: a row of the table %s can't be read", t.Table)
			}
			for i, c := range t.Columns {
				if row[i], err = imported(row[i], c.Type); err != nil {
					return 0, fmt.Errorf("the export is damaged: %s.%s: %w", t.Table, c.Name, err)
				}
			}
			args = append(args, row...)
			if size += len(line); len(args)/len(row) >= loadRows || len(args)+len(row) > loadArgs || size > loadBytes {
				if err := flush(); err != nil {
					return 0, err
				}
			}
			continue
		}
		if err := flush(); err != nil {
			return 0, err
		}
		var next struct {
			exportTable
			exportEnd
		}
		if err := json.Unmarshal(line, &next); err != nil {
			return 0, errors.New("the export is damaged: a line can't be read")
		}
		if next.End {
			return d.compare(ctx, tx, tables, next.exportEnd.Tables)
		}
		t = next.exportTable
		if _, ok := known[t.Table]; !ok || ownTable(t.Table) || len(t.Columns) == 0 || tables[t.Table].Table != "" {
			return 0, fmt.Errorf("the export is damaged: %q is not a table of the plugin", t.Table)
		}
		// The columns are the store's own, in whatever order.
		have, err := d.columns(ctx, tx, t.Table)
		if err != nil {
			return 0, err
		}
		names := make([]string, len(t.Columns))
		for i, c := range t.Columns {
			if !slices.Contains(have, c) {
				return 0, fmt.Errorf("the export is damaged: %q is not a column of the table %s", c.Name, t.Table)
			}
			names[i] = quoted(c.Name)
		}
		// What a new store starts with is in the export, as it became.
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+quoted(t.Table)); err != nil {
			return 0, err
		}
		tables[t.Table] = t
		into = `INSERT INTO ` + quoted(t.Table) + ` (` + strings.Join(names, ", ") + `) VALUES `
	}
}

func (d *DB) compare(ctx context.Context, tx *sql.Tx, got map[string]exportTable, want map[string]*digest) (int64, error) {
	if len(got) != len(want) {
		return 0, errCut
	}
	var n int64
	for name, t := range got {
		g, err := d.rows(ctx, tx, t, nil)
		if err != nil {
			return 0, err
		}
		if w := want[name]; w == nil || g.Rows != w.Rows || g.Sum != w.Sum {
			return 0, fmt.Errorf("the export is damaged: the table %s is not as it was exported", name)
		}
		n += g.Rows
	}
	return n, nil
}
