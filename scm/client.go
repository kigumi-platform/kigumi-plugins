package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/drone/go-scm/scm"
	"github.com/drone/go-scm/scm/driver/azure"
	"github.com/drone/go-scm/scm/driver/bitbucket"
	"github.com/drone/go-scm/scm/driver/gitea"
	"github.com/drone/go-scm/scm/driver/github"
	"github.com/drone/go-scm/scm/driver/gitlab"
	"github.com/drone/go-scm/scm/driver/stash"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
)

// apiTimeout bounds one call to a host's API.
const apiTimeout = 15 * time.Second

// errNoCredential is a host the plugin has no credential for the call.
var errNoCredential = errors.New("no credential for the host")

// client is go-scm's client of the host's API, without a credential:
// enough to read webhooks. owner and project are Azure DevOps', which
// addresses repositories in them.
func (h *host) client(owner, project string) (*scm.Client, error) {
	base := h.BaseURL
	if h.api != "" {
		return github.New(h.api)
	}
	switch h.Type {
	case typeGitHub:
		if base == defaultBaseURL[typeGitHub] {
			return github.New("https://api.github.com")
		}
		return github.New(base + "/api/v3")
	case typeGitLab:
		return gitlab.New(base)
	case typeGitea:
		return gitea.New(base)
	case typeBitbucketCloud:
		if base == defaultBaseURL[typeBitbucketCloud] {
			return bitbucket.New("https://api.bitbucket.org")
		}
		return bitbucket.New(base)
	case typeBitbucketDataCenter:
		return stash.New(base)
	case typeAzureDevOps:
		return azure.New(base, owner, project)
	}
	return nil, fmt.Errorf("no client for %s", h.Type)
}

// apiClient is the host's API client for the repository at path
// (namespace/name; Azure DevOps' organisation/project/name), with the
// credential in the secrets file name: read on every call, so a
// credential rotated in place, such as a mounted Secret, takes at once.
func (h *host) apiClient(dir, name, path string) (*scm.Client, string, error) {
	if name == "" {
		return nil, "", errNoCredential
	}
	repo := path
	owner, project := "", ""
	if h.Type == typeAzureDevOps {
		parts := strings.Split(path, "/")
		if len(parts) != 3 {
			return nil, "", fmt.Errorf("an Azure DevOps repository is organisation/project/name, not %q", path)
		}
		owner, project, repo = parts[0], parts[1], parts[2]
	}
	c, err := h.client(owner, project)
	if err != nil {
		return nil, "", err
	}
	c.Client = &http.Client{Timeout: apiTimeout, Transport: &credentialTransport{host: h, dir: dir, name: name, base: logs.Transport(h.transport)}}
	return c, repo, nil
}

// credentialTransport sets the host's credential on each request, read then.
type credentialTransport struct {
	host      *host
	dir, name string
	base      http.RoundTripper
}

func (t *credentialTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	vals, err := secrets(t.dir, t.name)
	if err != nil {
		return nil, err
	}
	r = r.Clone(r.Context())
	if t.host.Type == typeAzureDevOps {
		// A personal access token goes as basic auth with no user.
		r.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(":"+vals[0])))
	} else {
		r.Header.Set("Authorization", "Bearer "+vals[0])
	}
	return t.base.RoundTrip(r)
}

// enrich fills in the files a change touched where the payload did not
// list them all, from the host: a pull request's files, or the push's
// compared with the commit before it, or with the default branch for a
// new branch. A change it cannot list stays filesComplete false: triggers
// then do as their onUnknownPaths says.
func (h *host) enrich(ctx context.Context, dir string, p *parsed) error {
	c := &p.change
	if c.FilesComplete || c.Deleted || p.kind == kindTag {
		return nil
	}
	client, repo, err := h.apiClient(dir, h.Read.TokenFile(), p.repoPath)
	if err != nil {
		return err
	}
	var all []*scm.Change
	collect := func(list func(opts scm.ListOptions) ([]*scm.Change, *scm.Response, error)) error {
		opts := scm.ListOptions{Page: 1, Size: 100}
		for {
			cs, res, err := list(opts)
			if err != nil {
				return err
			}
			all = append(all, cs...)
			if len(all) > maxFiles || res == nil || res.Page.Next == 0 || res.Page.Next <= opts.Page {
				return nil
			}
			opts.Page = res.Page.Next
		}
	}
	switch {
	case p.kind == kindPullRequest:
		err = collect(func(o scm.ListOptions) ([]*scm.Change, *scm.Response, error) {
			return client.PullRequests.ListChanges(ctx, repo, c.PullRequest.Number, o)
		})
	case c.Created:
		base := p.defaultBranch
		if base == "" || "refs/heads/"+base == c.Ref {
			// A new default branch, or one of unknown base: every file
			// is new, which is not a change anyone can list usefully.
			return nil
		}
		err = collect(func(o scm.ListOptions) ([]*scm.Change, *scm.Response, error) {
			return client.Git.CompareChanges(ctx, repo, base, c.After, o)
		})
	default:
		err = collect(func(o scm.ListOptions) ([]*scm.Change, *scm.Response, error) {
			return client.Git.CompareChanges(ctx, repo, c.Before, c.After, o)
		})
	}
	if err != nil {
		return err
	}
	total := len(all)
	c.FilesTotal = &total
	if total > maxFiles {
		c.Files = nil
		return nil
	}
	c.Files, c.FilesComplete = fromChanges(all), true
	return nil
}

// errNotConfirmed is a forwarded change the host does not confirm.
var errNotConfirmed = errors.New("not_confirmed")

// confirm checks a forwarded change with the host: the commit is there
// and, for a push, is its branch's newest, so an old commit cannot be
// passed off as pushed again. A pull request's head must be the commit.
func (h *host) confirm(ctx context.Context, dir string, p *parsed) error {
	c := &p.change
	client, repo, err := h.apiClient(dir, h.Read.TokenFile(), p.repoPath)
	if err != nil {
		return err
	}
	if c.Deleted {
		// A deleted branch or tag starts nothing; its commit is gone from it.
		return nil
	}
	switch p.kind {
	case kindPullRequest:
		pr, res, err := client.PullRequests.Find(ctx, repo, c.PullRequest.Number)
		if err != nil {
			return hostError(res, err)
		}
		if head := firstOf(pr.Sha, pr.Head.Sha); head != c.After && c.PullRequest.Action != "merged" && c.PullRequest.Action != "closed" {
			return errNotConfirmed
		}
	case kindTag:
		ref, res, err := client.Git.FindTag(ctx, repo, strings.TrimPrefix(c.Ref, "refs/tags/"))
		if err != nil {
			return hostError(res, err)
		}
		if ref.Sha != c.After {
			return errNotConfirmed
		}
	default:
		ref, res, err := client.Git.FindBranch(ctx, repo, strings.TrimPrefix(c.Ref, "refs/heads/"))
		if err != nil {
			return hostError(res, err)
		}
		if ref.Sha != c.After {
			return errNotConfirmed
		}
	}
	return nil
}

// hostError tells a host that does not have what was asked, which does
// not confirm the change, from one that cannot be reached.
func hostError(res *scm.Response, err error) error {
	if res != nil && (res.Status == http.StatusNotFound || res.Status == http.StatusUnprocessableEntity) || errors.Is(err, scm.ErrNotFound) {
		return errNotConfirmed
	}
	return err
}
