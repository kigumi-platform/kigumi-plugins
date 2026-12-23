package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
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
	b, _ := json.Marshal(n)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.core+notifyPath, bytes.NewReader(b))
	if err != nil {
		return
	}
	req.Header.Set("Authorization", "Bearer "+s.coreToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		slog.Warn("cannot send a notification", "topic", n["topic"], "err", err)
		return
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted && resp.StatusCode != http.StatusNotFound {
		slog.Warn("notify.v1 refused a notification", "status", resp.StatusCode, "topic", n["topic"])
	}
}

// catalogPage is the catalog's page of a Workflow, where the catalog is
// mounted; "" without a catalog.
func (s *server) catalogPage(ctx context.Context, identity, ns, name string) string {
	code, body, err := s.coreCall(ctx, http.MethodGet, identity, "/_kigumi/providers/catalog.v1", nil)
	if err != nil || code != http.StatusOK {
		return ""
	}
	var ans struct {
		Items []struct {
			Mount string `json:"mount"`
		} `json:"items"`
	}
	if json.Unmarshal(body, &ans) != nil || len(ans.Items) == 0 || ans.Items[0].Mount == "" {
		return ""
	}
	return strings.TrimRight(ans.Items[0].Mount, "/") + "/workflow/" + url.PathEscape(ns) + "/" + url.PathEscape(name)
}
