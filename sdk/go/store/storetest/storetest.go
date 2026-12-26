// Package storetest runs a plugin's tests on each engine its store may be
// on: SQLite always, and PostgreSQL when KIGUMI_TEST_POSTGRES_URL names a
// server whose user may make roles and schemas. Each test gets a store of
// its own.
//
//	func TestStars(t *testing.T) {
//		storetest.Run(t, migrations, func(t *testing.T, e *storetest.Env) {
//			db := e.Open(t)
//			...
//		})
//	}
package storetest

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	"io"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"

	_ "github.com/jackc/pgx/v5/stdlib" // the driver pgx

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

// EnvURL names the PostgreSQL server the tests may use.
const EnvURL = "KIGUMI_TEST_POSTGRES_URL"

// Env is a store's place, empty at first; Open opens it, any number of
// times one after another.
type Env struct {
	Engine string
	Opts   store.Options
}

// Open opens the store, closed at the test's end.
func (e *Env) Open(t *testing.T) *store.DB {
	t.Helper()
	db, err := store.Open(context.Background(), e.Opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := db.Err(); err != nil {
		t.Fatal(err)
	}
	return db
}

// Run runs f on each engine.
func Run(t *testing.T, migrations []store.Migration, f func(t *testing.T, e *Env)) {
	t.Helper()
	checkSQL(t, migrations)
	checkMove(t, migrations)
	t.Run(store.SQLite, func(t *testing.T) {
		f(t, &Env{Engine: store.SQLite, Opts: store.Options{DataDir: t.TempDir(), Migrations: migrations}})
	})
	t.Run(store.Postgres, func(t *testing.T) {
		f(t, &Env{Engine: store.Postgres, Opts: store.Options{URL: Schema(t), Migrations: migrations}})
	})
}

// Schema makes a role with a schema of its own, as kigumi db setup does,
// gone at the test's end, and answers its URL. It skips the test without
// EnvURL.
func Schema(t *testing.T) string {
	t.Helper()
	admin := os.Getenv(EnvURL)
	if admin == "" {
		t.Skip(EnvURL + " is not set")
	}
	u, err := url.Parse(admin)
	if err != nil {
		t.Fatal(EnvURL + " is not a URL")
	}
	db, err := sql.Open("pgx", admin)
	if err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 6)
	rand.Read(b)
	name := "kigumi_test_" + hex.EncodeToString(b)
	exec := func(q string) {
		t.Helper()
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`CREATE ROLE ` + name + ` LOGIN PASSWORD '` + name + `'`)
	exec(`CREATE SCHEMA ` + name + ` AUTHORIZATION ` + name)
	exec(`ALTER ROLE ` + name + ` SET search_path = ` + name)
	t.Cleanup(func() {
		db.Exec(`SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE usename = '` + name + `'`)
		exec(`DROP SCHEMA ` + name + ` CASCADE`)
		exec(`DROP ROLE ` + name)
		db.Close()
	})
	u.User = url.UserPassword(name, name)
	return u.String()
}

var narrow = regexp.MustCompile(`(?i)\b(INTEGER|INT|SERIAL|BLOB|DATETIME|AUTOINCREMENT)\b`)

// checkSQL refuses column types that one engine lacks or keeps less in.
func checkSQL(t *testing.T, ms []store.Migration) {
	t.Helper()
	for _, m := range ms {
		if m.Postgres != "" {
			continue
		}
		for _, line := range strings.Split(m.SQL, "\n") {
			line, _, _ = strings.Cut(line, "--")
			if x := narrow.FindString(line); x != "" {
				t.Errorf("migration %d (%s) uses %s: use BIGINT for whole numbers and times, BYTEA for bytes", m.Version, m.Name, x)
			}
		}
	}
}

var moved sync.Map

// checkMove moves a new store with the plugin's own db commands: each table
// must be one that kigumi db export and import take. Once for a schema.
func checkMove(t *testing.T, ms []store.Migration) {
	t.Helper()
	if len(ms) == 0 {
		return
	}
	key := fmt.Sprintf("%d %s", len(ms), ms[len(ms)-1].SQL)
	if _, done := moved.LoadOrStore(key, true); done {
		return
	}
	run := func(dir string, in io.Reader, verb string) *bytes.Buffer {
		var out, errs bytes.Buffer
		env := map[string]string{"KIGUMI_DATA_DIR": dir}
		if store.CommandFrom(context.Background(), []string{verb}, func(k string) string { return env[k] }, ms, in, &out, &errs) != 0 {
			t.Errorf("the store can't be moved to another database: db %s: %s%s", verb, errs.String(), out.String())
		}
		return &out
	}
	dir := t.TempDir()
	db, err := store.Open(context.Background(), store.Options{DataDir: dir, Migrations: ms})
	if err != nil {
		return // the test's own store says why
	}
	db.Close()
	run(t.TempDir(), run(dir, nil, "export"), "import")
}
