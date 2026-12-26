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
)

// Status is what a store holds, as the plugin's db commands print it.
type Status struct {
	Engine  string `json:"engine"`
	Version int    `json:"version"`
	Latest  int    `json:"latest"`
	State   string `json:"state"`
	Message string `json:"message,omitempty"`
}

const commandUsage = `usage: %s db status|migrate|check [--json]

The plugin's records, in KIGUMI_DATA_DIR or at KIGUMI_DATABASE_URL.

  status    where they are, and their schema's version
  migrate   bring the schema up to date
  check     check that they can be read and the schema is as expected
`

// Command runs a plugin's db command, which kigumi db runs, and answers
// the exit code. args are those after db:
//
//	if len(args) > 0 && args[0] == "db" {
//		return store.Command(ctx, args[1:], os.Getenv, migrations, os.Stdout, os.Stderr)
//	}
func Command(ctx context.Context, args []string, getenv func(string) string, ms []Migration, stdout, stderr io.Writer) int {
	usage := fmt.Sprintf(commandUsage, "<plugin>")
	if n := getenv("KIGUMI_PLUGIN_NAME"); n != "" {
		usage = fmt.Sprintf(commandUsage, n)
	}
	verb := ""
	if len(args) > 0 {
		verb, args = args[0], args[1:]
	}
	switch verb {
	case "status", "migrate", "check":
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
	st := command(ctx, verb, opts)
	code := 0
	if st.State == StateFailed || verb == "check" && st.State == StatePending {
		code = 1
	}
	if *asJSON {
		b, _ := json.Marshal(st)
		fmt.Fprintf(stdout, "%s\n", b)
		return code
	}
	fmt.Fprintf(stdout, "%s: %s, schema %d of %d\n", st.Engine, st.State, st.Version, st.Latest)
	if st.Message != "" {
		fmt.Fprintln(stdout, st.Message)
	}
	return code
}

func command(ctx context.Context, verb string, opts Options) Status {
	st := Status{Engine: SQLite, Latest: len(opts.Migrations), State: StateFailed}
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
		if err := each(d.db.QueryContext(ctx, `SELECT * FROM "`+t+`"`))(func(func(...any) error) error { return nil }); err != nil {
			return fmt.Errorf("the table %s cannot be read: %w", t, err)
		}
	}
	return nil
}
