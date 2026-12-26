package store_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store/storetest"
)

func TestCommand(t *testing.T) {
	storetest.Run(t, ms(v1), func(t *testing.T, e *storetest.Env) {
		env := map[string]string{"KIGUMI_DATA_DIR": e.Opts.DataDir, "KIGUMI_DATABASE_URL": e.Opts.URL}
		run := func(want int, state string, m []store.Migration, args ...string) store.Status {
			t.Helper()
			var out, errs bytes.Buffer
			code := store.Command(context.Background(), append(args, "--json"), func(k string) string { return env[k] }, m, &out, &errs)
			var st store.Status
			if err := json.Unmarshal(out.Bytes(), &st); err != nil {
				t.Fatalf("%s %s", out.String(), errs.String())
			}
			if code != want || st.State != state || st.Engine != e.Engine {
				t.Errorf("%v: exit %d, %+v; want %d %s", args, code, st, want, state)
			}
			return st
		}
		run(0, store.StateEmpty, ms(v1), "status")
		db := e.Open(t)
		db.Exec(context.Background(), `INSERT INTO things (id, n) VALUES ('a', 1)`)
		// beside the running plugin
		run(0, store.StateCurrent, ms(v1), "status")
		if st := run(0, store.StatePending, ms(v1, v2), "status"); st.Version != 1 || st.Latest != 2 {
			t.Errorf("%+v", st)
		}
		run(1, store.StatePending, ms(v1, v2), "check")
		run(0, store.StateCurrent, ms(v1, v2), "migrate")
		run(0, store.StateCurrent, ms(v1, v2), "check")
		run(0, store.StateNewer, ms(v1), "status")
		edited := v1
		edited.SQL += " "
		run(1, store.StateFailed, ms(edited, v2), "check")
	})
}

func TestCheckFindsDamage(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(context.Background(), store.Options{DataDir: dir, Migrations: ms(v1)})
	if err != nil {
		t.Fatal(err)
	}
	for i := range 200 {
		db.Exec(context.Background(), `INSERT INTO things (id, n, body) VALUES (?, ?, ?)`, string(rune('a'+i%26))+time.Now().String(), i, make([]byte, 500))
	}
	db.Close()
	f, _ := os.OpenFile(filepath.Join(dir, store.FileName), os.O_RDWR, 0)
	f.WriteAt(bytes.Repeat([]byte{0xff}, 8192), 16384)
	f.Close()
	var out bytes.Buffer
	if code := store.Command(context.Background(), []string{"check"}, func(k string) string { return map[string]string{"KIGUMI_DATA_DIR": dir}[k] }, ms(v1), &out, &out); code != 1 {
		t.Errorf("exit %d: %s", code, out.String())
	}
}

// A plugin that runs elsewhere asks core where its records are, again for
// each connection, and waits while core is away.
func TestAsksCore(t *testing.T) {
	first, second := storetest.Schema(t), storetest.Schema(t)
	var now atomic.Value
	now.Store("")
	core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/_kigumi/database" || r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("%s %s", r.URL.Path, r.Header.Get("Authorization"))
		}
		if now.Load() == "" {
			http.Error(w, "{}", http.StatusNotFound)
			return
		}
		json.NewEncoder(w).Encode(map[string]string{"url": now.Load().(string)})
	}))
	defer core.Close()
	env := map[string]string{"KIGUMI_DATABASE": "core", "KIGUMI_CORE": core.URL, "KIGUMI_TOKEN": "tok"}
	opts, err := store.FromEnv(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	opts.Migrations = ms(v1)
	db, err := store.Open(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if db.Err() == nil || db.Engine() != store.Postgres {
		t.Fatal(db.Err())
	}
	now.Store(first)
	for range 100 {
		if db.Err() == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if _, err := db.Exec(context.Background(), `INSERT INTO things (id, n) VALUES ('a', 1)`); err != nil {
		t.Fatal(err)
	}
	now.Store(second)
	other, err := store.Open(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	var n int
	if err := other.Row(context.Background(), `SELECT COUNT(*) FROM things`, nil, &n); err != nil || n != 0 {
		t.Errorf("a new connection did not follow core: %d %v", n, err)
	}
	delete(env, "KIGUMI_CORE")
	if _, err := store.FromEnv(func(k string) string { return env[k] }); err == nil {
		t.Error("no error without KIGUMI_CORE")
	}
}
