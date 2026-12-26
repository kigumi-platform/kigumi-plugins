package store_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store/storetest"
)

var (
	box1 = store.Migration{Version: 1, Name: "init", SQL: `CREATE TABLE boxes (id TEXT PRIMARY KEY, n BIGINT, body BYTEA);
		CREATE TABLE state (one BIGINT PRIMARY KEY, seq BIGINT NOT NULL); INSERT INTO state (one, seq) VALUES (1, 0)`}
	box2 = store.Migration{Version: 2, Name: "label", SQL: `ALTER TABLE boxes ADD COLUMN label TEXT NOT NULL DEFAULT 'none'`}
)

// moveStore runs a db command on opts' store.
func moveStore(t *testing.T, opts store.Options, stdin string, args ...string) (int, store.Status, string) {
	t.Helper()
	env := map[string]string{"KIGUMI_DATA_DIR": opts.DataDir, "KIGUMI_DATABASE_URL": opts.URL, "KIGUMI_PLUGIN_NAME": "boxes"}
	var out, errs bytes.Buffer
	code := store.CommandFrom(context.Background(), append(args, "--json"), func(k string) string { return env[k] }, opts.Migrations, strings.NewReader(stdin), &out, &errs)
	answer := &out
	if args[0] == "export" {
		answer = &errs
	}
	var st store.Status
	if err := json.Unmarshal(answer.Bytes(), &st); err != nil {
		t.Fatalf("%v: %s %s", args, out.String(), errs.String())
	}
	if (code == 0) == (st.State == store.StateFailed) {
		t.Errorf("%v: exit %d with %+v", args, code, st)
	}
	return code, st, out.String()
}

// boxes answers what the store has.
func boxes(t *testing.T, opts store.Options) map[string]string {
	t.Helper()
	db, err := store.Open(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	out := map[string]string{}
	if err := db.Each(context.Background(), `SELECT id, n, body FROM boxes`, nil, func(scan func(...any) error) error {
		var id string
		var n *int64
		var body []byte
		err := scan(&id, &n, &body)
		out[id] = fmt.Sprint(n == nil, body == nil, body)
		if n != nil {
			out[id] += fmt.Sprint(*n)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var seq int64
	if err := db.Row(context.Background(), `SELECT seq FROM state`, nil, &seq); err != nil {
		t.Fatal(err)
	}
	out["seq"] = fmt.Sprint(seq)
	return out
}

func fillBoxes(t *testing.T, opts store.Options) {
	t.Helper()
	db, err := store.Open(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Tx(context.Background(), func(tx *store.Tx) error {
		for i := range 1234 {
			if _, err := tx.Exec(`INSERT INTO boxes (id, n, body) VALUES (?, ?, ?)`, fmt.Sprint("b", i), int64(i)<<50, []byte{0, byte(i), 255}); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`INSERT INTO boxes (id, n, body) VALUES (?, ?, ?), (?, ?, ?)`, "<é>\u2028 \"\\\n日本", nil, nil, "", int64(-1)<<63, []byte{}); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE state SET seq = 7`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestExportImport(t *testing.T) {
	for _, from := range []string{store.SQLite, store.Postgres} {
		for _, to := range []string{store.SQLite, store.Postgres} {
			t.Run(from+" to "+to, func(t *testing.T) {
				a, b := place(t, from, ms(box1)), place(t, to, ms(box1, box2))
				if _, st, out := moveStore(t, a, "", "export"); st.State != store.StateEmpty || out != "" {
					t.Errorf("of nothing: %+v %q", st, out)
				}
				fillBoxes(t, a)
				want := boxes(t, a)
				_, st, export := moveStore(t, a, "", "export")
				if st.State != store.StateExported || st.Records != 1237 || st.Engine != from {
					t.Fatalf("%+v", st)
				}
				// Into a store never opened, of a version with more schema.
				_, st, _ = moveStore(t, b, export, "import")
				if st.State != store.StateImported || st.Records != 1237 || st.Version != 2 {
					t.Fatalf("%+v", st)
				}
				if got := boxes(t, b); !maps.Equal(got, want) {
					t.Errorf("%d boxes, want %d: %v", len(got), len(want), got)
				}
				if _, st, _ := moveStore(t, b, "", "check"); st.State != store.StateCurrent {
					t.Errorf("%+v", st)
				}

				// It has records now.
				if _, st, _ := moveStore(t, b, export, "import"); !strings.Contains(st.Message, "--replace") {
					t.Errorf("over records: %+v", st)
				}
				cut := export[:strings.LastIndex(export[:len(export)-1], "\n")+1]
				for name, bad := range map[string]string{
					"cut":     cut,
					"half":    export[:len(export)/2],
					"changed": strings.Replace(export, `["b7",`, `["c7",`, 1),
					"gone":    strings.Replace(export, "[1,7]\n", "", 1),
					"empty":   "",
					"other":   "hello\n",
					"table":   strings.Replace(export, `{"table":"state"`, `{"table":"kigumi_leases"`, 1),
					"column":  strings.Replace(export, `{"name":"n",`, `{"name":"m",`, 1),
					"type":    strings.Replace(export, `["b7",`, `[7,`, 1),
				} {
					if bad == export {
						t.Fatal(name, "changes nothing")
					}
					if _, st, _ := moveStore(t, b, bad, "import", "--replace"); st.State != store.StateFailed || st.Message == "" {
						t.Errorf("%s: %+v", name, st)
					}
				}
				if got := boxes(t, b); !maps.Equal(got, want) {
					t.Error("a failed import changed the records")
				}
				if _, st, _ := moveStore(t, b, export, "import", "--replace"); st.State != store.StateImported {
					t.Errorf("%+v", st)
				}
				if got := boxes(t, b); !maps.Equal(got, want) {
					t.Error("not replaced as it was")
				}

				// Another plugin's, and a newer version's.
				_, _, newer := moveStore(t, b, "", "export")
				if _, st, _ := moveStore(t, a, newer, "import", "--replace"); !strings.Contains(st.Message, "newer version") {
					t.Errorf("newer: %+v", st)
				}
				b.Migrations = ms(v1)
				if _, st, _ := moveStore(t, b, export, "import", "--replace"); !strings.Contains(st.Message, "another plugin") {
					t.Errorf("another: %+v", st)
				}
			})
		}
	}
}

func place(t *testing.T, engine string, m []store.Migration) store.Options {
	if engine == store.Postgres {
		return store.Options{URL: storetest.Schema(t), Migrations: m}
	}
	return store.Options{DataDir: t.TempDir(), Migrations: m}
}

func TestMoveBesideRunning(t *testing.T) {
	storetest.Run(t, ms(box1), func(t *testing.T, e *storetest.Env) {
		fillBoxes(t, e.Opts)
		db := e.Open(t)
		_, st, export := moveStore(t, e.Opts, "", "export")
		if st.State != store.StateExported {
			t.Errorf("%+v", st)
		}
		for _, args := range [][]string{{"export", "--stopped"}, {"import", "--replace"}} {
			if _, st, _ := moveStore(t, e.Opts, export, args...); !strings.Contains(st.Message, "is running") {
				t.Errorf("%v: %+v", args, st)
			}
		}
		db.Close()
		if _, st, again := moveStore(t, e.Opts, "", "export", "--stopped"); st.State != store.StateExported || len(again) != len(export) {
			t.Errorf("%+v", st)
		}
	})
}

// A table someone else made is neither moved nor dropped.
func TestMoveForeignTable(t *testing.T) {
	storetest.Run(t, ms(box1), func(t *testing.T, e *storetest.Env) {
		fillBoxes(t, e.Opts)
		_, _, export := moveStore(t, e.Opts, "", "export")
		db := e.Open(t)
		if _, err := db.Exec(context.Background(), `CREATE TABLE theirs (a TEXT)`); err != nil {
			t.Fatal(err)
		}
		db.Close()
		for _, args := range [][]string{{"export"}, {"import", "--replace"}} {
			if _, st, _ := moveStore(t, e.Opts, export, args...); !strings.Contains(st.Message, "theirs") {
				t.Errorf("%v: %+v", args, st)
			}
		}
	})
}

func TestMigrateSaysWhatItDid(t *testing.T) {
	storetest.Run(t, ms(box1), func(t *testing.T, e *storetest.Env) {
		fillBoxes(t, e.Opts)
		e.Opts.Migrations = ms(box1, box2)
		for _, want := range []int{1, 0} {
			if _, st, _ := moveStore(t, e.Opts, "", "migrate"); st.Applied != want || st.State != store.StateCurrent {
				t.Errorf("%+v", st)
			}
		}
	})
}
