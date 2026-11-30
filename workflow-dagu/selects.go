package main

import (
	"context"
	"log/slog"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
)

// selects says m, a selector of this plugin's config or the runs tab's
// extension (a bad not is the caller's to refuse), takes e as the catalog
// applies it: what only the catalog knows, such as within, is asked of it
// as the plugin (catalog.Client.Selects), so the runs here never depend on
// who looks and agree with the tab the catalog shows. One the catalog
// cannot answer takes nothing.
func (s *server) selects(ctx context.Context, m *entitymatch.Match, e *entity) bool {
	ok, err := s.catalog.Selects(ctx, *m, e.ForMatch())
	if err != nil {
		slog.WarnContext(ctx, "cannot ask the catalog whether match selects an entity", "entity", e.Kind+":"+namespace(e)+"/"+e.Metadata.Name, "err", err)
	}
	return ok
}
