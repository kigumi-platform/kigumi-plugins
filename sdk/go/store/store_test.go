package store_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store/storetest"
)

var v1 = store.Migration{Version: 1, Name: "init", SQL: `
CREATE TABLE things (id TEXT PRIMARY KEY, n BIGINT NOT NULL, body BYTEA);
CREATE INDEX things_n ON things (n);`}
var v2 = store.Migration{Version: 2, Name: "add-owner", SQL: `ALTER TABLE things ADD COLUMN owner TEXT NOT NULL DEFAULT ''`}

func ms(m ...store.Migration) []store.Migration { return m }

func TestCalls(t *testing.T) {
	storetest.Run(t, ms(v1), func(t *testing.T, e *storetest.Env) {
		ctx, db := context.Background(), e.Open(t)
		if db.Engine() != e.Engine {
			t.Errorf("engine %s", db.Engine())
		}
		big := time.Date(2026, 12, 26, 1, 2, 3, 456, time.UTC)
		if n, err := db.Exec(ctx, `INSERT INTO things (id, n, body) VALUES (?, ?, ?)`, "it's?", store.Nanos(big), []byte{0, 1, 255}); err != nil || n != 1 {
			t.Fatal(n, err)
		}
		var n int64
		var body []byte
		// the ? in quotes and in a comment are no parameters
		if err := db.Row(ctx, "SELECT n, body FROM things -- why?\nWHERE id = 'it''s?' AND n > ?", []any{5}, &n, &body); err != nil {
			t.Fatal(err)
		}
		if !store.Time(n).Equal(big) || string(body) != "\x00\x01\xff" {
			t.Error(store.Time(n), body)
		}
		_, err := db.Exec(ctx, `INSERT INTO things (id, n) VALUES (?, 1)`, "it's?")
		if !store.IsConflict(err) || errors.Is(err, store.ErrUnavailable) {
			t.Errorf("same key: %v", err)
		}
		if err := db.Row(ctx, `SELECT n FROM things WHERE id = 'none'`, nil, &n); !errors.Is(err, store.ErrNoRows) {
			t.Error(err)
		}
		_, err = db.Exec(ctx, `SELECT nothing FROM nowhere`)
		if err == nil || errors.Is(err, store.ErrUnavailable) {
			t.Errorf("a wrong statement: %v", err)
		}
		// a transaction that fails leaves nothing
		stop := errors.New("stop")
		if err := db.Tx(ctx, func(tx *store.Tx) error {
			if _, err := tx.Exec(`INSERT INTO things (id, n) VALUES ('x', 1)`); err != nil {
				return err
			}
			return stop
		}); !errors.Is(err, stop) {
			t.Error(err)
		}
		ids := 0
		if err := db.Each(ctx, `SELECT id FROM things`, nil, func(scan func(...any) error) error {
			ids++
			var id string
			return scan(&id)
		}); err != nil || ids != 1 {
			t.Error(ids, err)
		}
	})
}

func TestSize(t *testing.T) {
	storetest.Run(t, ms(v1), func(t *testing.T, e *storetest.Env) {
		if n, err := e.Open(t).Size(t.Context()); n < 4096 || err != nil {
			t.Errorf("%d bytes, %v", n, err)
		}
	})
}

// Many writers of one row lose no change.
func TestConcurrentWrites(t *testing.T) {
	storetest.Run(t, ms(v1), func(t *testing.T, e *storetest.Env) {
		ctx, db := context.Background(), e.Open(t)
		db.Exec(ctx, `INSERT INTO things (id, n) VALUES ('c', 0)`)
		var wg sync.WaitGroup
		errs := make(chan error, 200)
		for range 20 {
			wg.Go(func() {
				for range 10 {
					errs <- db.Tx(ctx, func(tx *store.Tx) error {
						_, err := tx.Exec(`UPDATE things SET n = n + 1 WHERE id = 'c'`)
						return err
					})
				}
			})
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatal(err)
			}
		}
		var n int
		if db.Row(ctx, `SELECT n FROM things`, nil, &n); n != 200 {
			t.Errorf("%d of 200 changes kept", n)
		}
	})
}

func TestUpgrade(t *testing.T) {
	storetest.Run(t, ms(v1, v2), func(t *testing.T, e *storetest.Env) {
		ctx := context.Background()
		e.Opts.Migrations = ms(v1)
		db := e.Open(t)
		db.Exec(ctx, `INSERT INTO things (id, n) VALUES ('a', 1)`)
		db.Close()

		// manual: it waits for kigumi db migrate, and says so
		e.Opts.Migrations, e.Opts.Manual = ms(v1, v2), true
		db, err := store.Open(ctx, e.Opts)
		if err != nil {
			t.Fatal(err)
		}
		_, err = db.Exec(ctx, `UPDATE things SET n = 2`)
		if !errors.Is(err, store.ErrUnavailable) || !strings.Contains(err.Error(), "kigumi db migrate") {
			t.Error(err)
		}
		var c health.Conditions
		db.SetCondition(&c)
		if l := c.List(); l[0].Status != health.False || l[0].Reason != "MigrationPending" {
			t.Errorf("%+v", l)
		}
		db.Close()

		e.Opts.Manual = false
		db = e.Open(t)
		var owner string
		if err := db.Row(ctx, `SELECT owner FROM things WHERE id = 'a'`, nil, &owner); err != nil {
			t.Fatal(err)
		}
		db.Close()

		// the version before works on, as in a rolling upgrade
		e.Opts.Migrations = ms(v1)
		e.Open(t).Close()

		// but not past a breaking change
		v3 := store.Migration{Version: 3, Name: "drop-n", SQL: `DROP INDEX things_n`, Breaking: true}
		e.Opts.Migrations = ms(v1, v2, v3)
		e.Open(t).Close()
		e.Opts.Migrations = ms(v1, v2)
		refused(t, e, "newer version")

		// nor with a released change edited
		edited := v2
		edited.SQL += " "
		e.Opts.Migrations = ms(v1, edited, v3)
		refused(t, e, "add-owner")
	})
}

func refused(t *testing.T, e *storetest.Env, want string) {
	t.Helper()
	db, err := store.Open(context.Background(), e.Opts)
	if err == nil {
		db.Close()
	}
	var s *store.SchemaError
	if !errors.As(err, &s) || !strings.Contains(err.Error(), want) {
		t.Errorf("got %v, want a SchemaError with %q", err, want)
	}
}

// A migration that fails halfway leaves the store as it was.
func TestFailedMigration(t *testing.T) {
	storetest.Run(t, ms(v1), func(t *testing.T, e *storetest.Env) {
		e.Open(t).Close()
		e.Opts.Migrations = ms(v1, store.Migration{Version: 2, Name: "half", SQL: `CREATE TABLE more (a TEXT); INSERT INTO nowhere VALUES (1);`})
		if _, err := store.Open(context.Background(), e.Opts); err == nil || !strings.Contains(err.Error(), "half") {
			t.Fatal(err)
		}
		e.Opts.Migrations = ms(v1)
		db := e.Open(t)
		if _, err := db.Exec(context.Background(), `CREATE TABLE more (a TEXT)`); err != nil {
			t.Errorf("the half that ran stayed: %v", err)
		}
	})
}

// Replicas that start together run each migration once.
func TestReplicasMigrateTogether(t *testing.T) {
	opts := store.Options{URL: storetest.Schema(t), Migrations: ms(v1, v2)}
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Go(func() {
			db, err := store.Open(context.Background(), opts)
			if err == nil {
				err = db.Err()
				db.Close()
			}
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
}

func TestSQLiteFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "with space?#%41")
	opts := store.Options{DataDir: dir, Migrations: ms(v1)}
	db, err := store.Open(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	db.Exec(context.Background(), `INSERT INTO things (id, n) VALUES ('a', 1)`)
	if _, err := store.Open(context.Background(), opts); !errors.Is(err, store.ErrInUse) {
		t.Errorf("a second replica: %v", err)
	}
	opts.Tool = true
	tool, err := store.Open(context.Background(), opts)
	if err != nil {
		t.Fatalf("a command beside the plugin: %v", err)
	}
	var n int
	if err := tool.Row(context.Background(), `SELECT n FROM things`, nil, &n); err != nil || n != 1 {
		t.Error(n, err)
	}
	tool.Close()
	files, _ := os.ReadDir(dir)
	for _, f := range files {
		if i, _ := f.Info(); i.Mode().Perm() != 0o600 {
			t.Errorf("%s has mode %v", f.Name(), i.Mode())
		}
	}
	db.Close()
	opts.Tool = false
	if db, err = store.Open(context.Background(), opts); err != nil {
		t.Fatalf("after the first replica ended: %v", err)
	}
	db.Close()
	if _, err := store.Open(context.Background(), store.Options{DataDir: t.TempDir(), Tool: true, Migrations: ms(v1)}); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a command makes no store: %v", err)
	}
}

// proxy stands between the store and PostgreSQL, so a test can cut it.
type proxy struct {
	addr, to string
	mu       sync.Mutex
	l        net.Listener
	conns    []net.Conn
}

func (p *proxy) up(t *testing.T) {
	t.Helper()
	addr := p.addr
	if addr == "" {
		addr = "127.0.0.1:0"
	}
	l, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	p.l, p.addr = l, l.Addr().String()
	p.mu.Unlock()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			s, err := net.Dial("tcp", p.to)
			if err != nil {
				c.Close()
				continue
			}
			p.mu.Lock()
			p.conns = append(p.conns, c, s)
			p.mu.Unlock()
			go io.Copy(c, s)
			go io.Copy(s, c)
		}
	}()
}

func (p *proxy) down() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.l.Close()
	for _, c := range p.conns {
		c.Close()
	}
	p.conns = nil
}

// PostgreSQL that is away at the start, and goes away later, costs only
// the calls meanwhile.
func TestOutage(t *testing.T) {
	u, _ := url.Parse(storetest.Schema(t))
	p := &proxy{to: u.Host}
	p.up(t)
	p.down()
	password, _ := u.User.Password()
	u.Host = p.addr
	db, err := store.Open(context.Background(), store.Options{URL: u.String(), Migrations: ms(v1)})
	if err != nil {
		t.Fatalf("away at the start: %v", err)
	}
	defer db.Close()
	ctx := context.Background()
	fails := func() {
		t.Helper()
		_, err := db.Exec(ctx, `INSERT INTO things (id, n) VALUES ('a', 1) ON CONFLICT (id) DO UPDATE SET n = things.n + 1`)
		if !errors.Is(err, store.ErrUnavailable) || strings.Contains(fmt.Sprint(err), password) {
			t.Errorf("while away: %v", err)
		}
	}
	comes := func() {
		t.Helper()
		var err error
		for range 100 {
			if _, err = db.Exec(ctx, `INSERT INTO things (id, n) VALUES ('b', 1) ON CONFLICT (id) DO NOTHING`); err == nil {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatalf("still away: %v", err)
	}
	fails()
	p.up(t)
	comes()
	p.down()
	fails()
	p.up(t)
	comes()
	p.down()
}

func TestNotSetUp(t *testing.T) {
	u, _ := url.Parse(storetest.Schema(t))
	u.User = url.UserPassword("kigumi_nobody", "secret-word")
	db, err := store.Open(context.Background(), store.Options{URL: u.String(), Migrations: ms(v1)})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Err(); !errors.Is(err, store.ErrUnavailable) || strings.Contains(err.Error(), "secret-word") || !strings.Contains(err.Error(), "kigumi db setup") {
		t.Error(err)
	}
}

func TestLoad(t *testing.T) {
	f := func(s string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(s)} }
	got, err := store.Load(fstest.MapFS{"m/0001-init.sql": f("a"), "m/0002-drop.breaking.sql": f("b"), "m/0002-drop.breaking.postgres.sql": f("c")}, "m")
	if err != nil || len(got) != 2 || got[1].Name != "drop" || !got[1].Breaking || got[1].Postgres != "c" {
		t.Errorf("%+v %v", got, err)
	}
	for name, fs := range map[string]fstest.MapFS{
		"gap":           {"m/0001-a.sql": f("a"), "m/0003-b.sql": f("b")},
		"twice":         {"m/0001-a.sql": f("a"), "m/0001-b.sql": f("b")},
		"name":          {"m/1_a.sql": f("a")},
		"postgres only": {"m/0001-a.postgres.sql": f("a")},
		"empty":         {"m/0001-a.sql": f(" ")},
	} {
		if _, err := store.Load(fs, "m"); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestFromEnv(t *testing.T) {
	file := filepath.Join(t.TempDir(), "url")
	os.WriteFile(file, []byte("postgres://a\n"), 0o600)
	env := func(kv ...string) func(string) string {
		return func(k string) string {
			for i := 0; i < len(kv); i += 2 {
				if kv[i] == k {
					return kv[i+1]
				}
			}
			return ""
		}
	}
	o, err := store.FromEnv(env("KIGUMI_DATABASE_URL_FILE", file, "KIGUMI_DATABASE_MIGRATE", "manual"))
	if err != nil || o.URL != "postgres://a" || !o.Manual {
		t.Errorf("%+v %v", o, err)
	}
	for _, kv := range [][]string{
		{"KIGUMI_DATABASE_URL_FILE", file, "KIGUMI_DATABASE_URL", "postgres://b"},
		{"KIGUMI_DATABASE_URL_FILE", file + "x"},
		{"KIGUMI_DATABASE_MIGRATE", "never"},
	} {
		if _, err := store.FromEnv(env(kv...)); err == nil {
			t.Errorf("%v: no error", kv)
		}
	}
	for _, u := range []string{"mysql://u:pw-word@h/db", "postgres://u:pw-word@h:x/db"} {
		if _, err := store.Open(context.Background(), store.Options{URL: u, Migrations: ms(v1)}); err == nil || strings.Contains(err.Error(), "pw-word") {
			t.Errorf("%v", err)
		}
	}
}
