package store

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
)

// The states a store may be in, as db status answers.
const (
	StateCurrent = "current" // its schema is this version's
	StatePending = "pending" // it waits for a migration
	StateNewer   = "newer"   // a newer version of the plugin changed it, and this one can use it
	StateEmpty   = "empty"   // it was never opened
	StateFailed  = "failed"  // it cannot be read or used

	StateExported = "exported" // db export wrote its records
	StateImported = "imported" // db import read them in
)

// Status is what a store holds, as the plugin's db commands print it.
type Status struct {
	Engine  string `json:"engine"`
	Version int    `json:"version"`
	Latest  int    `json:"latest"`
	State   string `json:"state"`
	Applied int    `json:"applied,omitempty"` // schema changes db migrate made
	Records int64  `json:"records,omitempty"` // moved by db export or import
	Message string `json:"message,omitempty"`
}

const commandUsage = `usage: %s db status|migrate|check [--json]
       %[1]s db export [--stopped] [--json] >FILE
       %[1]s db import [--replace] [--json] <FILE

The plugin's records, in KIGUMI_DATA_DIR or at KIGUMI_DATABASE_URL.

  status    where they are, and their schema's version
  migrate   bring the schema up to date
  check     check that they can be read and the schema is as expected
  export    write them to stdout, as they are at one moment, while the
            plugin runs or not; with --stopped, only when it does not run.
            The export has password hashes and keys: keep it as a secret
  import    read an export from stdin, from either kind of database, with
            the plugin stopped. The database must have no records yet;
            --replace deletes those it has. All is read in, or nothing
`

// Command runs a plugin's db command, which kigumi db runs, and answers
// the exit code. args are those after db:
//
//	if len(args) > 0 && args[0] == "db" {
//		return store.Command(ctx, args[1:], os.Getenv, migrations, os.Stdout, os.Stderr)
//	}
//
// db import reads os.Stdin. db export writes the records to stdout, so what
// it answers goes to stderr.
func Command(ctx context.Context, args []string, getenv func(string) string, ms []Migration, stdout, stderr io.Writer) int {
	return CommandFrom(ctx, args, getenv, ms, os.Stdin, stdout, stderr)
}

// CommandFrom is Command with another stdin.
func CommandFrom(ctx context.Context, args []string, getenv func(string) string, ms []Migration, stdin io.Reader, stdout, stderr io.Writer) int {
	usage := fmt.Sprintf(commandUsage, "<plugin>")
	if n := getenv("KIGUMI_PLUGIN_NAME"); n != "" {
		usage = fmt.Sprintf(commandUsage, n)
	}
	verb := ""
	if len(args) > 0 {
		verb, args = args[0], args[1:]
	}
	switch verb {
	case "status", "migrate", "check", "export", "import":
	case "-h", "--help", "help":
		fmt.Fprint(stdout, usage)
		return 0
	default:
		fmt.Fprint(stderr, usage)
		return 2
	}
	fs := flag.NewFlagSet("db "+verb, flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "print JSON")
	var stopped, replace bool
	switch verb {
	case "export":
		fs.BoolVar(&stopped, "stopped", false, "fail when the plugin runs")
	case "import":
		fs.BoolVar(&replace, "replace", false, "delete the records the database has")
	}
	fs.Usage = func() { fmt.Fprint(stderr, usage) }
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	opts, err := FromEnv(getenv)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	opts.Migrations = ms
	var st Status
	answer := stdout
	switch verb {
	case "export":
		answer = stderr
		st = move(ctx, opts, !stopped, func(d *DB) (int64, error) { return d.export(ctx, stdout, getenv("KIGUMI_PLUGIN_NAME"), stopped) })
		if st.State == StateCurrent {
			st.State = StateExported
		}
	case "import":
		st = move(ctx, opts, false, func(d *DB) (int64, error) { return d.load(ctx, stdin, replace) })
		if st.State == StateCurrent {
			st.State = StateImported
		}
	default:
		st = command(ctx, verb, opts)
	}
	code := 0
	if st.State == StateFailed || verb == "check" && st.State == StatePending {
		code = 1
	}
	if *asJSON {
		b, _ := json.Marshal(st)
		fmt.Fprintf(answer, "%s\n", b)
		return code
	}
	fmt.Fprintf(answer, "%s: %s, schema %d of %d\n", st.Engine, st.State, st.Version, st.Latest)
	if st.State == StateExported || st.State == StateImported {
		fmt.Fprintf(answer, "%d records\n", st.Records)
	}
	if st.Message != "" {
		fmt.Fprintln(answer, st.Message)
	}
	return code
}

func command(ctx context.Context, verb string, opts Options) (st Status) {
	st = Status{Engine: SQLite, Latest: len(opts.Migrations), State: StateFailed}
	if opts.URL != "" || opts.Ask != nil {
		st.Engine = Postgres
	}
	failed := func(err error) Status { st.State, st.Message = StateFailed, err.Error(); return st }
	ctx, cancel := context.WithTimeout(ctx, migrateTimeout)
	defer cancel()
	d := &DB{opts: opts}
	d.opts.Tool = true
	if err := checkMigrations(opts.Migrations); err != nil {
		return failed(err)
	}
	var err error
	if opts.URL != "" || opts.Ask != nil {
		err = d.openPostgres(ctx)
	} else {
		err = d.openSQLite()
	}
	if errors.Is(err, os.ErrNotExist) {
		st.State = StateEmpty
		st.Message = "the plugin makes its records when it first starts"
		return st
	}
	if err != nil {
		return failed(err)
	}
	defer d.close()
	pctx, stop := context.WithTimeout(ctx, connectTimeout)
	err = d.wrap(d.db.PingContext(pctx))
	stop()
	if err != nil {
		return failed(err)
	}
	if verb == "migrate" {
		had, err := d.history(ctx)
		if err != nil {
			return failed(d.wrap(err))
		}
		defer func() { st.Applied = max(0, st.Version-len(had)) }()
		if err := d.wrap(d.migrate(ctx, true)); err != nil {
			return failed(err)
		}
	}
	have, err := d.history(ctx)
	if err != nil {
		return failed(d.wrap(err))
	}
	st.Version = len(have)
	if err := d.checkHistory(have); err != nil {
		return failed(err)
	}
	if verb == "check" {
		if err := d.integrity(ctx); err != nil {
			return failed(err)
		}
	}
	switch {
	case len(have) == 0:
		st.State = StateEmpty
	case len(d.pending(have)) > 0:
		st.State, st.Message = StatePending, (&PendingError{Pending: len(d.pending(have))}).Error()
	case len(have) > st.Latest:
		st.State, st.Message = StateNewer, "a newer version of the plugin changed the schema; this one can still use it"
	default:
		st.State = StateCurrent
	}
	return st
}

// move runs do, an export or import, on the store: current when it went
// well, empty when there is nothing to export. beside opens it next to the
// running plugin.
func move(ctx context.Context, opts Options, beside bool, do func(*DB) (int64, error)) Status {
	st := Status{Engine: SQLite, Latest: len(opts.Migrations), State: StateFailed}
	d := &DB{opts: opts}
	d.opts.Tool = beside
	d.opts.MaxConns = 1
	err := checkMigrations(opts.Migrations)
	if err == nil {
		if opts.URL != "" || opts.Ask != nil {
			st.Engine = Postgres
			err = d.openPostgres(ctx)
		} else {
			err = d.openSQLite()
		}
	}
	if errors.Is(err, os.ErrNotExist) {
		st.State, st.Message = StateEmpty, errNoRecords.Error()
		return st
	}
	if errors.Is(err, ErrInUse) {
		err = errRunning
	}
	if err == nil {
		defer d.close()
		pctx, stop := context.WithTimeout(ctx, connectTimeout)
		err = d.db.PingContext(pctx)
		stop()
	}
	if err == nil {
		st.Records, err = do(d)
	}
	if errors.Is(err, errNoRecords) {
		st.State, st.Message = StateEmpty, err.Error()
		return st
	}
	var have []applied
	if err == nil {
		have, err = d.history(ctx)
	}
	if err != nil {
		st.Records, st.Message = 0, d.wrap(err).Error()
		return st
	}
	st.State, st.Version = StateCurrent, len(have)
	return st
}

// integrity reads every table; SQLite checks its file's structure too.
func (d *DB) integrity(ctx context.Context) error {
	q := `SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`
	if d.engine == Postgres {
		q = `SELECT table_name FROM information_schema.tables WHERE table_schema = current_schema() AND table_type = 'BASE TABLE'`
	} else {
		var found string
		if err := d.db.QueryRowContext(ctx, `PRAGMA integrity_check(1)`).Scan(&found); err != nil {
			return err
		}
		if found != "ok" {
			return fmt.Errorf("the SQLite file is damaged (%s): restore it from a backup", found)
		}
	}
	var tables []string
	if err := each(d.db.QueryContext(ctx, q))(func(scan func(...any) error) error {
		var t string
		err := scan(&t)
		tables = append(tables, t)
		return err
	}); err != nil {
		return err
	}
	for _, t := range tables {
		// t is a table the database listed.
		// nosemgrep: go.lang.security.audit.database.string-formatted-query.string-formatted-query
		if err := each(d.db.QueryContext(ctx, `SELECT * FROM "`+t+`"`))(func(func(...any) error) error { return nil }); err != nil {
			return fmt.Errorf("the table %s cannot be read: %w", t, err)
		}
	}
	return nil
}
