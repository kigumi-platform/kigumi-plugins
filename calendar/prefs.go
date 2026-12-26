package main

import (
	"context"
	"embed"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

// Each person's layer choices are in the plugin's store, by identity sub.

//go:embed migrations/*.sql
var migrationFiles embed.FS

var migrations = store.MustLoad(migrationFiles, "migrations")

// maxPrefLayers is the most layers one person chooses about.
const maxPrefLayers = 500

// prefs is one person's choices: a layer on or off, by name, in place of
// its default.
type prefs struct {
	Layers map[string]bool `json:"layers"`
}

type prefStore struct{ db *store.DB }

// get answers sub's choices, none when they made none.
func (st *prefStore) get(ctx context.Context, sub string) (prefs, error) {
	p := prefs{Layers: map[string]bool{}}
	err := st.db.Each(ctx, `SELECT layer, shown FROM layer_choices WHERE person = ?`, []any{sub}, func(scan func(...any) error) error {
		var layer string
		var shown int
		err := scan(&layer, &shown)
		p.Layers[layer] = shown == 1
		return err
	})
	return p, err
}

// set replaces sub's choices; none forgets them.
func (st *prefStore) set(ctx context.Context, sub string, p prefs) error {
	return st.db.Tx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`DELETE FROM layer_choices WHERE person = ?`, sub); err != nil {
			return err
		}
		for layer, on := range p.Layers {
			shown := 0
			if on {
				shown = 1
			}
			// Of two changes at once, the last one stays for each layer.
			if _, err := tx.Exec(`INSERT INTO layer_choices (person, layer, shown) VALUES (?, ?, ?) ON CONFLICT (person, layer) DO UPDATE SET shown = excluded.shown`, sub, layer, shown); err != nil {
				return err
			}
		}
		return nil
	})
}
