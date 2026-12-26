package main

import (
	"embed"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// migrations are the tables of what the triggers keep.
var migrations = store.MustLoad(migrationFiles, "migrations")
