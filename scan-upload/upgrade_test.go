package main

import (
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/shortlived"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/software"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store/storetest"
)

// The records of software-source-upload, as the plugin was named before it
// took scans, are still there with this version.
func TestUpgrade(t *testing.T) {
	all := store.MustLoad(migrationFiles, "migrations")
	old := store.Join(all[:1], shortlived.Migrations)
	storetest.Run(t, old, func(t *testing.T, env *storetest.Env) {
		open := func(ms []store.Migration) *store.DB {
			opts := env.Opts
			opts.Migrations = ms
			db, err := store.Open(t.Context(), opts)
			if err != nil {
				t.Fatal(err)
			}
			return db
		}
		db := open(old)
		g := newRig(t, db)
		b, err := zip(&software.Contents{Method: software.SBOM, ObservedAt: g.now, Software: []software.Part{{Name: "php", Version: "7.4.33"}}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(t.Context(), `INSERT INTO sboms (subject, place, contents, size, sent_by, sent_at, asked_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			receipts, receipts, b, len(b), "user:default/alice", store.Nanos(g.now), store.Nanos(g.now)); err != nil {
			t.Fatal(err)
		}
		db.Close()
		db = open(migrations)
		defer db.Close()
		g = newRig(t, db)
		if got := g.told("entities", receipts); got != "php 7.4.33, by user:default/alice" {
			t.Errorf("after the upgrade: %q", got)
		}
		g.scan("ci", of("entity", receipts), cdx("trivy", today, "CVE-2026-0001"), 201, "")
	})
}
