package main

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/core"
)

// The notification the plugin sends through notify.v1, to a Workflow's
// owners, when a pull request from a fork waits for someone to approve its
// runs. Runs that wait at a step are the engine's to tell of.
const (
	topicForkWaiting = "fork-pull-request-waiting"
	notifyPath       = "/_kigumi/cap/notify.v1/notifications"
)

var notifyTopics = []map[string]any{
	{"id": topicForkWaiting, "title": "Pull request from a fork waits", "description": "A pull request from a fork waits for someone to read it and approve the runs of your team's workflow"},
}

// notifyApproval tells the Workflow's owners that a fork's pull request
// waits for approval, linking to its Triggers tab. Without notify.v1, or
// when it refuses, the tab and its badge still show it.
func (s *server) notifyApproval(ctx context.Context, a approval, title string) {
	if len(a.Owners) == 0 {
		return
	}
	ns, name := refParts(a.Workflow)
	n := map[string]any{"to": a.Owners, "topic": topicForkWaiting, "severity": "info", "dedupeKey": "approval/" + a.ID,
		"title":  cmp.Or(title, name) + ": pull request from a fork waits",
		"body":   "Pull request #" + strconv.Itoa(a.PullRequest) + " comes from a fork: read its change on the git host, then approve or refuse the runs of trigger " + a.Trigger + ".",
		"labels": map[string]string{"workflow": a.Workflow, "trigger": a.Trigger}}
	if page := s.catalogPage(ctx, "", ns, name); page != "" {
		n["link"] = page + "/-/workflows/" + triggersTabID
	}
	err := s.calls().JSON(ctx, core.Request{Method: http.MethodPost, Path: core.Path("notify.v1", "", "/notifications"), Body: n}, nil)
	if err != nil && !errors.Is(err, core.ErrNotInstalled) {
		slog.Warn("cannot send a notification", "topic", n["topic"], "err", err)
	}
}

// catalogMount is where the catalog's pages are; "" without a catalog the
// person may access, or while core can't be asked.
func (s *server) catalogMount(ctx context.Context, identity string) string {
	ps, err := s.calls().Providers(ctx, "catalog.v1", identity)
	if err != nil || len(ps) == 0 {
		return ""
	}
	return strings.TrimRight(ps[0].Mount, "/")
}

// catalogPage is the catalog's page of a Workflow, where the catalog is
// mounted; "" without a catalog.
func (s *server) catalogPage(ctx context.Context, identity, ns, name string) string {
	mount := s.catalogMount(ctx, identity)
	if mount == "" {
		return ""
	}
	return mount + "/workflow/" + url.PathEscape(ns) + "/" + url.PathEscape(name)
}
