package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
)

// payload reads a recorded webhook (testdata/payloads, from go-scm) and
// the headers its host sends with it.
func payload(t *testing.T, file string, header ...string) (http.Header, []byte) {
	t.Helper()
	body, err := os.ReadFile("testdata/payloads/" + file)
	if err != nil {
		t.Fatal(err)
	}
	h := http.Header{}
	for i := 0; i+1 < len(header); i += 2 {
		h.Set(header[i], header[i+1])
	}
	return h, body
}

// Each host's recorded webhooks make the same change: the repository's
// URL, the ref, the commit and, for a push whose payload lists them all,
// the files.
func TestParse(t *testing.T) {
	for _, c := range []struct {
		hostType, file string
		header         []string
		kind, ref      string
		files          bool // the payload lists every file
		pr             int
		action         string
		urlHas         string
	}{
		{typeGitHub, "github-push.json", []string{"X-GitHub-Event", "push"}, kindPush, "refs/heads/master", true, 0, "", "github.com/"},
		{typeGitHub, "github-pr_opened.json", []string{"X-GitHub-Event", "pull_request"}, kindPullRequest, "refs/heads/jane-example-patch-1", false, 1, "opened", "github.com/"},
		{typeGitHub, "github-pr_sync.json", []string{"X-GitHub-Event", "pull_request"}, kindPullRequest, "refs/heads/jane-example-patch-1", false, 1, "synchronize", "github.com/"},
		{typeGitLab, "gitlab-push.json", []string{"X-Gitlab-Event", "Push Hook"}, kindPush, "refs/heads/master", true, 0, "", "gitlab"},
		{typeGitLab, "gitlab-tag_create.json", []string{"X-Gitlab-Event", "Tag Push Hook"}, kindTag, "refs/tags/v1.0.0", false, 0, "", "gitlab"},
		{typeGitLab, "gitlab-pull_request_create.json", []string{"X-Gitlab-Event", "Merge Request Hook"}, kindPullRequest, "", false, 1, "opened", "gitlab"},
		{typeGitea, "gitea-push.json", []string{"X-Gitea-Event", "push"}, kindPush, "refs/heads/master", true, 0, "", "/"},
		{typeBitbucketDataCenter, "stash-push.json", []string{"X-Event-Key", "repo:refs_changed"}, kindPush, "refs/heads/master", false, 0, "", "https://git.example.com/projects/PRJ/repos/my-repo"},
		{typeBitbucketDataCenter, "stash-pr_from_ref_updated.json", []string{"X-Event-Key", "pr:from_ref_updated"}, kindPullRequest, "", false, 0, "synchronize", "/"},
		{typeBitbucketCloud, "bitbucket-push.json", []string{"X-Event-Key", "repo:push"}, kindPush, "refs/heads/master", false, 0, "", "bitbucket.org/"},
		{typeBitbucketCloud, "bitbucket-pr_created.json", []string{"X-Event-Key", "pullrequest:created"}, kindPullRequest, "", false, 0, "opened", "bitbucket.org/"},
		{typeAzureDevOps, "azure-push.json", nil, kindPush, "refs/heads/master", false, 0, "", "/"},
		{typeAzureDevOps, "azure-pr_created.json", nil, kindPullRequest, "", false, 0, "opened", "/"},
	} {
		t.Run(c.file, func(t *testing.T) {
			h, err := newHost(hostConfig{ID: "h", Type: c.hostType, BaseURL: "https://git.example.com"})
			if err != nil {
				t.Fatal(err)
			}
			header, body := payload(t, c.file, c.header...)
			p, err := parse(h, header, body)
			if err != nil {
				t.Fatal(err)
			}
			ch := p.change
			if p.kind != c.kind || c.ref != "" && ch.Ref != c.ref || ch.After == "" || !strings.Contains(ch.URL, c.urlHas) || ch.Host != "h" {
				t.Errorf("%s %+v (path %s)", p.kind, ch, p.repoPath)
			}
			if ch.FilesComplete != c.files || c.files && len(ch.Files) == 0 {
				t.Errorf("files %v complete %v", ch.Files, ch.FilesComplete)
			}
			if c.kind == kindPullRequest {
				if ch.PullRequest == nil || ch.PullRequest.Action != c.action || c.pr != 0 && ch.PullRequest.Number != c.pr || !strings.HasPrefix(ch.Ref, "refs/heads/") {
					t.Errorf("pull request %+v ref %s", ch.PullRequest, ch.Ref)
				}
			} else if ch.PullRequest != nil {
				t.Errorf("a %s with a pull request", p.kind)
			}
			if p.repoPath == "" || strings.Count(p.repoPath, "/") < 1 {
				t.Errorf("repository path %q", p.repoPath)
			}
		})
	}
}

func TestParseIgnores(t *testing.T) {
	h, _ := newHost(hostConfig{ID: "h", Type: typeGitHub})
	for _, event := range []string{"ping", "issues", "create", ""} {
		if _, err := parse(h, http.Header{"X-Github-Event": {event}}, []byte(`{}`)); !errors.Is(err, errIgnored) {
			t.Errorf("%q: %v", event, err)
		}
	}
	// A pull request assigned starts nothing.
	header, body := payload(t, "github-pr_opened.json", "X-GitHub-Event", "pull_request")
	body = []byte(strings.Replace(string(body), `"action": "opened"`, `"action": "assigned"`, 1))
	if _, err := parse(h, header, body); !errors.Is(err, errIgnored) {
		t.Errorf("assigned: %v", err)
	}
	// A payload the parser cannot read is refused, not a panic.
	if _, err := parse(h, http.Header{"X-Github-Event": {"push"}}, []byte(`{"ref": 5}`)); err == nil || errors.Is(err, errIgnored) {
		t.Errorf("bad payload: %v", err)
	}
}

func TestPayloadFiles(t *testing.T) {
	h, _ := newHost(hostConfig{ID: "h", Type: typeGitLab})
	body := `{"total_commits_count": 3, "commits": [
		{"added": ["a.go"], "modified": ["b.go"]},
		{"modified": ["a.go"], "removed": ["c.go"]},
		{"added": ["c.go"], "modified": ["b.go"]}]}`
	files, complete := payloadFiles(h, []byte(body))
	want := []fileChange{{Path: "a.go", Change: "added"}, {Path: "b.go", Change: "modified"}, {Path: "c.go", Change: "added"}}
	if !complete || !slices.Equal(files, want) {
		t.Errorf("%v %v", files, complete)
	}
	// More commits than the payload holds: asked of the host.
	if _, complete := payloadFiles(h, []byte(`{"total_commits_count": 25, "commits": [{"added": ["a"]}]}`)); complete {
		t.Error("25 commits, 1 listed: complete")
	}
	gh, _ := newHost(hostConfig{ID: "g", Type: typeGitHub})
	twenty := `{"commits": [` + strings.Repeat(`{"added": ["a"]},`, 19) + `{"added": ["a"]}]}`
	if _, complete := payloadFiles(gh, []byte(twenty)); complete {
		t.Error("GitHub's 20 commits may be the first 20")
	}
	bb, _ := newHost(hostConfig{ID: "b", Type: typeBitbucketCloud})
	if _, complete := payloadFiles(bb, []byte(`{"commits": [{"added": ["a"]}]}`)); complete {
		t.Error("Bitbucket lists no files")
	}
}

func TestSkipMarkers(t *testing.T) {
	markers := []string{"[skip ci]", "[ci skip]", "***NO_CI***", "[no build]"}
	if got := skipMarkers("Fix typo [skip ci]\n\n[no build]", markers); !slices.Equal(got, []string{"[skip ci]", "[no build]"}) {
		t.Errorf("%v", got)
	}
	if got := skipMarkers("Fix [Skip CI]", markers); got != nil {
		t.Errorf("markers are exact: %v", got)
	}
}

// GitHub's labeled, unlabeled and ready_for_review are actions of their
// own, with the pull request's labels; an edit of its title is none.
func TestParsePullRequestActions(t *testing.T) {
	h, err := newHost(hostConfig{ID: "h", Type: typeGitHub, BaseURL: "https://github.com"})
	if err != nil {
		t.Fatal(err)
	}
	header, body := payload(t, "github-pr_opened.json", "X-GitHub-Event", "pull_request")
	for _, c := range []struct{ action, want string }{
		{"labeled", "labeled"}, {"unlabeled", "unlabeled"}, {"ready_for_review", "ready_for_review"}, {"edited", ""},
	} {
		var m map[string]any
		json.Unmarshal(body, &m)
		m["action"] = c.action
		m["pull_request"].(map[string]any)["labels"] = []any{map[string]any{"name": "ci:full"}, map[string]any{"name": "bug"}}
		b, _ := json.Marshal(m)
		p, err := parse(h, header, b)
		if c.want == "" {
			if !errors.Is(err, errIgnored) {
				t.Errorf("%s: %v", c.action, err)
			}
			continue
		}
		if err != nil || p.change.PullRequest.Action != c.want || !slices.Equal(p.change.PullRequest.Labels, []string{"ci:full", "bug"}) {
			t.Errorf("%s: %+v %v", c.action, p, err)
		}
	}
}
