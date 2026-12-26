package main

import (
	"context"
	"embed"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/shortlived"
	records "kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

var migrations = records.Join(records.MustLoad(migrationFiles, "migrations"), shortlived.Migrations)

// grantsReadable is the condition of refresh tokens under a key this replica
// of the plugin does not have.
const grantsReadable = "GrantsReadable"

// tendEvery is how often expired sign-ins are dropped and grants checked.
const tendEvery = time.Minute

// tend keeps the records in order until ctx ends. Every replica may do it.
func (s *server) tend(ctx context.Context) {
	t := time.NewTicker(tendEvery)
	defer t.Stop()
	for {
		if err := s.signins.expire(ctx); err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "cannot drop expired sign-ins", "err", err)
		}
		s.checkGrants(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// checkGrants says in the plugin's health when it keeps refresh tokens it
// can't open, as when a key was lost. Until the replicas' keys were compared
// nothing can be said of them.
func (s *server) checkGrants(ctx context.Context) {
	cfg, _ := s.current()
	if cfg == nil || !cfg.Lookup {
		s.health.Remove(grantsReadable)
		return
	}
	n, err := s.grants.unreadable(ctx)
	switch {
	case s.keyErr(cfg) != nil: // KeyShared says so
		s.health.Remove(grantsReadable)
	case err != nil: // StoreReady says so
	case n == 0:
		s.health.Set(grantsReadable, true, "KeysPresent", "")
	default:
		s.health.Set(grantsReadable, false, "KeyMissing", "Some refresh tokens were encrypted with a key that is not configured, so those people can't be looked up until they sign in again. Give every replica the same keyFile, and keep the key before it in previousKeyFiles.")
	}
}

// writeStoreError answers that the records can't be read or changed now:
// core then keeps what it knew for a while, rather than take the person for
// signed out.
func writeStoreError(w http.ResponseWriter, r *http.Request, err error) {
	slog.WarnContext(r.Context(), "the sign-ins can't be read or changed", "err", err)
	w.Header().Set("Retry-After", "5")
	writeAPIError(w, http.StatusServiceUnavailable, "store_unavailable", "sign-ins can't be read or changed now; try again shortly")
}

func toJSON(v any) string {
	b, _ := json.Marshal(v) // strings and times only
	return string(b)
}
