// Package observed keeps the condition of an entity that only one replica
// of a plugin sees change, such as how its last delivery went.
//
// The catalog has one set of the plugin's conditions for an entity, and each
// replica sends all of them, and again every few minutes. Without this, the
// others would take such a condition away, or put back an older one.
// Conditions every replica works out from the catalog need none of it.
package observed

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

//go:embed migrations/*.sql
var files embed.FS

// Migrations are its table, to join with the plugin's own (store.Join).
var Migrations = store.Of("observed", store.MustLoad(files, "migrations"))

// every is how often a replica reads what the others saw. A variable for
// tests.
var every = 5 * time.Second

// Report reports c with st, the condition of ref that this replica saw change,
// and keeps it for the others, one for each
// entity. It does so also when ctx has ended. A nil st reports nothing.
func Report(ctx context.Context, db *store.DB, st *catalog.StatusReporter, ref string, c catalog.Condition) {
	if st == nil {
		return
	}
	st.Report(ref, c)
	b, _ := json.Marshal(c)
	if _, err := db.Exec(context.WithoutCancel(ctx), `INSERT INTO observed (ref, value) VALUES (?, ?)
		ON CONFLICT (ref) DO UPDATE SET value = excluded.value WHERE observed.value <> excluded.value`, ref, store.Text(string(b))); err != nil {
		slog.WarnContext(ctx, "cannot keep an entity's condition; its page can show an older one", "ref", ref, "err", err)
	}
}

// Read reports with st what every replica saw last, once. Run calls it.
func Read(ctx context.Context, db *store.DB, st *catalog.StatusReporter) error {
	return db.Each(ctx, `SELECT ref, value FROM observed`, nil, func(scan func(...any) error) error {
		var ref, v string
		if err := scan(&ref, &v); err != nil {
			return err
		}
		var c catalog.Condition
		if err := json.Unmarshal([]byte(v), &c); err != nil {
			return err
		}
		st.Report(ref, c)
		return nil
	})
}

// Run has this replica report what the others see, until ctx
// ends. With SQLite there are none: it only goes on from before a restart.
func Run(ctx context.Context, db *store.DB, st *catalog.StatusReporter) {
	for {
		err := Read(ctx, db, st)
		if err == nil && db.Engine() == store.SQLite {
			return
		}
		if err != nil && ctx.Err() == nil && !errors.Is(err, store.ErrUnavailable) {
			slog.Error("cannot read entities' conditions; trying again", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}

// Only drops what is kept of the entities of kind that are not
// in live, the full refs of all there are.
func Only(ctx context.Context, db *store.DB, kind string, live map[string]bool) {
	var gone []string
	err := db.Each(ctx, `SELECT ref FROM observed`, nil, func(scan func(...any) error) error {
		var ref string
		err := scan(&ref)
		if strings.HasPrefix(ref, kind+":") && !live[ref] {
			gone = append(gone, ref)
		}
		return err
	})
	for _, ref := range gone {
		if err == nil {
			_, err = db.Exec(ctx, `DELETE FROM observed WHERE ref = ?`, ref)
		}
	}
	if err != nil && !errors.Is(err, store.ErrUnavailable) {
		slog.WarnContext(ctx, "cannot remove removed entities' conditions; trying again", "err", err)
	}
}
