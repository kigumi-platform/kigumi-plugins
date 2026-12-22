package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/drone/go-scm/scm"
)

// change is scm.v1's ChangeEvent: what changed in a repository, without
// contents, diffs or commit messages.
type change struct {
	Host          string       `json:"host"`
	URL           string       `json:"url"`
	Repositories  []string     `json:"repositories"`
	Ref           string       `json:"ref"`
	Before        string       `json:"before,omitempty"`
	After         string       `json:"after"`
	Created       bool         `json:"created,omitempty"`
	Deleted       bool         `json:"deleted,omitempty"`
	Forced        bool         `json:"forced,omitempty"`
	Actor         *actor       `json:"actor,omitempty"`
	DeliveryID    string       `json:"deliveryId"`
	Files         []fileChange `json:"files,omitempty"`
	FilesComplete bool         `json:"filesComplete"`
	FilesTotal    *int         `json:"filesTotal,omitempty"`
	Skip          *skip        `json:"skip,omitempty"`
	PullRequest   *pullRequest `json:"pullRequest,omitempty"`
}

type actor struct {
	Login string `json:"login,omitempty"`
}

type fileChange struct {
	Path    string `json:"path"`
	OldPath string `json:"oldPath,omitempty"`
	Change  string `json:"change"`
}

type skip struct {
	Markers []string `json:"markers"`
}

type pullRequest struct {
	Number int    `json:"number"`
	Action string `json:"action"`
	Source string `json:"source,omitempty"`
	Fork   bool   `json:"fork,omitempty"`
	Draft  bool   `json:"draft,omitempty"`
	Title  string `json:"title,omitempty"`
	Href   string `json:"href,omitempty"`
	// Labels are its labels after the change, by name.
	Labels []string `json:"labels,omitempty"`
}

// maxLabels is the most labels an event lists.
const maxLabels = 100

func labelNames(ls []scm.Label) []string {
	var out []string
	for _, l := range ls {
		if l.Name != "" && len(out) < maxLabels {
			out = append(out, truncate(l.Name, 256))
		}
	}
	return out
}

// maxFiles is the most files an event lists; past it, filesComplete is
// false and triggers do as their onUnknownPaths says.
const maxFiles = 3000

const zeroSHA = "0000000000000000000000000000000000000000"

// errIgnored is a delivery no trigger uses, such as a ping, an issue or a
// pull request labelled; it is answered and dropped.
var errIgnored = errors.New("ignored")

// parsed is a delivery made sense of: the change, the kind of event it is,
// the repository's path on the host (namespace/name), its default branch
// and the newest commit's message, read for skip markers and never kept.
type parsed struct {
	kind          string
	change        change
	repoPath      string
	defaultBranch string
	message       string
}

// parse makes a change of a delivery, with the files the payload lists,
// using the host's parser.
func parse(h *host, header http.Header, body []byte) (p *parsed, err error) {
	event := h.hostEvent(header, body)
	kind := kindOf(event)
	if kind == "" {
		return nil, fmt.Errorf("%w: %s", errIgnored, event)
	}
	// Azure DevOps' client names an organisation and project, which
	// reading a webhook does not use.
	client, err := h.client("-", "-")
	if err != nil {
		return nil, err
	}
	req, _ := http.NewRequest(http.MethodPost, "/", bytes.NewReader(body))
	req.Header = header.Clone()
	req.Header.Set("Content-Type", "application/json")
	defer func() {
		// A parser that meets a payload it does not expect may panic;
		// the delivery is refused, not the plugin.
		if r := recover(); r != nil {
			p, err = nil, fmt.Errorf("payload cannot be read: %v", r)
		}
	}()
	// The signature is checked already, or the forwarder vouches for it.
	hook, err := client.Webhooks.Parse(req, func(scm.Webhook) (string, error) { return "", nil })
	if err != nil {
		if errors.Is(err, scm.ErrUnknownEvent) {
			return nil, fmt.Errorf("%w: %s", errIgnored, event)
		}
		return nil, fmt.Errorf("payload cannot be read: %v", err)
	}
	p = &parsed{kind: kind}
	c := &p.change
	c.Host = h.ID
	repo := func(r scm.Repository) {
		p.repoPath = strings.Trim(r.Namespace+"/"+r.Name, "/")
		p.defaultBranch = r.Branch
		c.URL = firstOf(r.Link, r.Clone)
		if c.URL == "" && h.Type == typeBitbucketDataCenter && r.Namespace != "" {
			// Bitbucket Data Center's push names the project and
			// repository, not their URL.
			c.URL = h.BaseURL + "/projects/" + r.Namespace + "/repos/" + r.Name
		}
		if h.Type == typeAzureDevOps {
			// Azure DevOps addresses a repository by organisation,
			// project and name; its URL holds them all.
			p.repoPath = azurePath(c.URL)
		}
	}
	switch hk := hook.(type) {
	case *scm.PushHook:
		repo(hk.Repo)
		c.Ref, c.Before, c.After, c.Forced = hk.Ref, hk.Before, hk.After, hk.Forced
		if c.After == "" {
			c.After = hk.Commit.Sha
		}
		c.Created = isZero(c.Before)
		c.Deleted = isZero(c.After)
		if hk.Sender.Login != "" {
			c.Actor = &actor{Login: hk.Sender.Login}
		}
		p.message = hk.Commit.Message
		if strings.HasPrefix(c.Ref, "refs/tags/") {
			p.kind = kindTag
		}
	case *scm.TagHook:
		repo(hk.Repo)
		p.kind = kindTag
		c.Ref, c.After = "refs/tags/"+strings.TrimPrefix(hk.Ref.Name, "refs/tags/"), hk.Ref.Sha
		c.Deleted = hk.Action == scm.ActionDelete
		if hk.Sender.Login != "" {
			c.Actor = &actor{Login: hk.Sender.Login}
		}
	case *scm.PullRequestHook:
		repo(hk.Repo)
		pr := hk.PullRequest
		action := prAction(h.Type, hk.Action, pr)
		if action == "" {
			return nil, fmt.Errorf("%w: pull request %s", errIgnored, hk.Action)
		}
		c.Ref = "refs/heads/" + strings.TrimPrefix(firstOf(pr.Target, pr.Base.Name), "refs/heads/")
		c.Before, c.After = pr.Base.Sha, firstOf(pr.Sha, pr.Head.Sha)
		login := firstOf(hk.Sender.Login, pr.Author.Login)
		if login != "" {
			c.Actor = &actor{Login: login}
		}
		c.PullRequest = &pullRequest{Number: pr.Number, Action: action, Source: strings.TrimPrefix(firstOf(pr.Source, pr.Head.Name), "refs/heads/"),
			Fork: pr.Fork != "" && !strings.EqualFold(pr.Fork, p.repoPath), Draft: pr.Draft, Title: truncate(pr.Title, 256), Href: pr.Link,
			Labels: labelNames(pr.Labels)}
		p.kind = kindPullRequest
	default:
		return nil, fmt.Errorf("%w: %s", errIgnored, event)
	}
	if c.URL == "" || c.After == "" && !c.Deleted {
		return nil, errors.New("payload names no repository or commit")
	}
	if p.kind == kindPush {
		c.Files, c.FilesComplete = payloadFiles(h, body)
	}
	return p, nil
}

// prAction is scm.v1's name of a pull request action, "" for one no
// trigger uses.
func prAction(hostType string, a scm.Action, pr scm.PullRequest) string {
	switch a {
	case scm.ActionOpen, scm.ActionCreate:
		return "opened"
	case scm.ActionUpdate:
		// GitHub's update is an edit of the title or description; its
		// new commits are sync.
		if hostType == typeGitHub {
			return ""
		}
		return "synchronize"
	case scm.ActionSync:
		return "synchronize"
	case scm.ActionReviewReady:
		return "ready_for_review"
	case scm.ActionLabel:
		return "labeled"
	case scm.ActionUnlabel:
		return "unlabeled"
	case scm.ActionReopen:
		return "reopened"
	case scm.ActionMerge:
		return "merged"
	case scm.ActionClose:
		if pr.Merged {
			return "merged"
		}
		return "closed"
	}
	return ""
}

// payloadFiles are the files a push's payload lists, from its commits'
// added, modified and removed lists, as GitHub, GitLab and Gitea send
// them, and whether they are all of them: a payload holds the first 20
// commits only, and other hosts list none, so the rest is asked of the
// host.
func payloadFiles(h *host, body []byte) ([]fileChange, bool) {
	switch h.Type {
	case typeGitHub, typeGitLab, typeGitea:
	default:
		return nil, false
	}
	var p struct {
		Commits []struct {
			Added    []string `json:"added"`
			Modified []string `json:"modified"`
			Removed  []string `json:"removed"`
		} `json:"commits"`
		TotalCommits *int `json:"total_commits_count"` // GitLab
		Gitea        *int `json:"total_commits"`
	}
	if json.Unmarshal(body, &p) != nil || len(p.Commits) == 0 {
		return nil, false
	}
	total := len(p.Commits)
	if p.TotalCommits != nil {
		total = *p.TotalCommits
	} else if p.Gitea != nil {
		total = *p.Gitea
	}
	// GitHub sends at most 20 commits and does not say how many there
	// were: 20 may be all or the first 20.
	if total > len(p.Commits) || h.Type == typeGitHub && len(p.Commits) >= 20 {
		return nil, false
	}
	seen := map[string]int{}
	var out []fileChange
	add := func(path, how string) {
		if i, ok := seen[path]; ok {
			// The last commit's change to a file is what the push did,
			// except that added then changed is still added.
			if !(out[i].Change == "added" && how == "modified") {
				out[i].Change = how
			}
			return
		}
		seen[path] = len(out)
		out = append(out, fileChange{Path: path, Change: how})
	}
	for _, c := range p.Commits {
		for _, f := range c.Added {
			add(f, "added")
		}
		for _, f := range c.Modified {
			add(f, "modified")
		}
		for _, f := range c.Removed {
			add(f, "removed")
		}
	}
	if len(out) > maxFiles {
		return nil, false
	}
	return out, true
}

// fromChanges are the files of the host's changes.
func fromChanges(cs []*scm.Change) []fileChange {
	out := make([]fileChange, 0, len(cs))
	for _, c := range cs {
		f := fileChange{Path: c.Path, Change: "modified"}
		switch {
		case c.Renamed:
			f.Change, f.OldPath = "renamed", c.PrevFilePath
		case c.Added:
			f.Change = "added"
		case c.Deleted:
			f.Change = "removed"
		}
		out = append(out, f)
	}
	return out
}

// skipMarkers are the markers of markers the message holds.
func skipMarkers(message string, markers []string) []string {
	if message == "" {
		return nil
	}
	var out []string
	for _, m := range markers {
		if m != "" && strings.Contains(message, m) && !contains(out, m) && len(out) < 20 {
			out = append(out, m)
		}
	}
	return out
}

// shaRE is a commit id, full or short.
var shaRE = regexp.MustCompile("^[0-9a-f]{7,64}$")

// azurePath is organisation/project/name of an Azure DevOps repository
// URL, https://dev.azure.com/<org>/<project>/_git/<name>; "" when it is
// not one.
func azurePath(u string) string {
	rest, ok := strings.CutPrefix(u, "https://")
	if !ok {
		return ""
	}
	parts := strings.Split(rest, "/")
	// dev.azure.com/org/project/_git/name, or org.visualstudio.com/project/_git/name
	if len(parts) == 5 && parts[3] == "_git" {
		return parts[1] + "/" + parts[2] + "/" + parts[4]
	}
	if len(parts) == 4 && parts[2] == "_git" && strings.HasSuffix(parts[0], ".visualstudio.com") {
		return strings.TrimSuffix(parts[0], ".visualstudio.com") + "/" + parts[1] + "/" + parts[3]
	}
	return ""
}

func isZero(sha string) bool { return sha == "" || strings.Trim(sha, "0") == "" }

func firstOf(vs ...string) string {
	for _, v := range vs {
		if v != "" {
			return v
		}
	}
	return ""
}

func truncate(s string, n int) string {
	if len([]rune(s)) <= n {
		return s
	}
	return string([]rune(s)[:n])
}
