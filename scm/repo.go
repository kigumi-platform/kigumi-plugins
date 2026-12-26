package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/drone/go-scm/scm"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/permissions"
)

// answerFor is how long a Repository's pull requests or branches are
// answered from what was read, unless a webhook of a change comes first.
const answerFor = time.Minute

// maxScanned is the most pull requests looked through for those that
// change a folder.
const maxScanned = 100

// hostOf answers the configured host of a repository URL and the
// repository's path on it, nil when no host serves it.
func hostOf(c *config, raw string) (*host, string) {
	u, err := url.Parse(strings.TrimSuffix(raw, ".git"))
	if err != nil || u.Host == "" {
		return nil, ""
	}
	for _, h := range c.Hosts {
		b, err := url.Parse(h.BaseURL)
		if err != nil || !strings.EqualFold(b.Host, u.Host) && !(h.Type == typeAzureDevOps && strings.HasSuffix(u.Host, ".visualstudio.com")) {
			continue
		}
		p := strings.Trim(strings.TrimPrefix(u.Path, b.Path), "/")
		switch h.Type {
		case typeAzureDevOps:
			p = azurePath("https://" + u.Host + u.Path)
		case typeBitbucketDataCenter:
			// /projects/P/repos/r, or the clone URL /scm/p/r
			parts := strings.Split(p, "/")
			switch {
			case len(parts) == 4 && parts[0] == "projects" && parts[2] == "repos":
				p = parts[1] + "/" + parts[3]
			case len(parts) == 3 && parts[0] == "scm":
				p = parts[1] + "/" + parts[2]
			default:
				p = ""
			}
		}
		if strings.Count(p, "/") >= 1 {
			return h, p
		}
	}
	return nil, ""
}

// readClient is the host's API client for reading, with its read
// credential where the host has one, else anonymous, as a public repository can be read.
func (h *host) readClient(dir, repoPath string) (*scm.Client, string, error) {
	if h.Read.Set() {
		return h.apiClient(dir, h.Read.TokenFile(), repoPath)
	}
	owner, project, repo := "", "", repoPath
	if h.Type == typeAzureDevOps {
		parts := strings.Split(repoPath, "/")
		if len(parts) != 3 {
			return nil, "", errors.New("not an Azure DevOps repository")
		}
		owner, project, repo = parts[0], parts[1], parts[2]
	}
	c, err := h.client(owner, project)
	if err != nil {
		return nil, "", err
	}
	c.Client = &http.Client{Timeout: apiTimeout, Transport: logs.Transport(h.transport)}
	return c, repo, nil
}

// repoFor answers, for a request on the Repository the path names, its
// host and path there, once the caller may read it and holds perm on it;
// or answers the request and nil.
func (s *server) repoFor(w http.ResponseWriter, r *http.Request, perm string) (*config, *host, string, string) {
	identity := r.Header.Get("X-Kigumi-Identity")
	if identity == "" {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "X-Kigumi-Identity is required")
		return nil, nil, "", ""
	}
	c := s.config()
	if c == nil {
		writeError(w, http.StatusServiceUnavailable, "not_configured", "scm is starting; try again")
		return nil, nil, "", ""
	}
	ref := "repository:" + r.PathValue("namespace") + "/" + r.PathValue("name")
	raw, err := s.catalog.ReadAs(r.Context(), ref, identity)
	switch {
	case errors.Is(err, catalog.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "no such Repository")
		return nil, nil, "", ""
	case err != nil:
		slog.WarnContext(r.Context(), "cannot read the Repository", "entity", ref, "err", err)
		writeError(w, http.StatusServiceUnavailable, "catalog_unavailable", "the catalog is unavailable right now")
		return nil, nil, "", ""
	}
	allowed, err := s.authz.Allowed(r.Context(), identity, authz.Check{Permission: perm, Resource: &authz.Resource{Type: "catalog-entity", Ref: ref}})
	switch {
	case err != nil:
		writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "permissions can't be checked right now")
		return nil, nil, "", ""
	case !allowed:
		writeError(w, http.StatusForbidden, "forbidden", "you don't have permission to do this on the Repository ("+perm+")")
		return nil, nil, "", ""
	}
	var e struct {
		Spec struct {
			URL string `json:"url"`
		} `json:"spec"`
	}
	json.Unmarshal(raw, &e)
	h, p := hostOf(c, e.Spec.URL)
	if h == nil {
		writeError(w, http.StatusNotFound, "no_host", "the Repository is on no git host scm is configured for")
		return nil, nil, "", ""
	}
	return c, h, p, ref
}

// hostFailed answers a call to the host that failed: host_error for an
// answer it should not have given, host_unavailable for none. Both are 503:
// core takes a 502 for scm failing, and would cut off the other hosts.
func hostFailed(w http.ResponseWriter, r *http.Request, h *host, res *scm.Response, err error) {
	slog.WarnContext(r.Context(), "git host call failed", "host", h.ID, "err", err)
	if res != nil && res.Status == http.StatusNotFound {
		writeError(w, http.StatusNotFound, "not_found", "the git host has no such repository")
		return
	}
	if res != nil {
		writeError(w, http.StatusServiceUnavailable, "host_error", "the git host answered "+strconv.Itoa(res.Status))
		return
	}
	writeError(w, http.StatusServiceUnavailable, "host_unavailable", "the git host can't be reached right now")
}

// pageOf reads limit and cursor, a page number; or answers 400.
func pageOf(w http.ResponseWriter, r *http.Request) (int, int, bool) {
	limit, page := 20, 1
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 100 {
			writeError(w, http.StatusBadRequest, "bad_request", "limit is 1 to 100")
			return 0, 0, false
		}
		limit = n
	}
	if v := r.URL.Query().Get("cursor"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 10000 {
			writeError(w, http.StatusBadRequest, "bad_cursor", "cursor is not one this gave")
			return 0, 0, false
		}
		page = n
	}
	return limit, page, true
}

type prItem struct {
	Number    int        `json:"number"`
	Title     string     `json:"title"`
	State     string     `json:"state"`
	Draft     bool       `json:"draft,omitempty"`
	Author    string     `json:"author,omitempty"`
	Source    string     `json:"source,omitempty"`
	Target    string     `json:"target,omitempty"`
	UpdatedAt *time.Time `json:"updatedAt,omitempty"`
	Href      string     `json:"href"`
	// Checks are its head commit's statuses, all together: what CI and
	// kigumi's own runs reported on it.
	Checks string `json:"checks,omitempty"`
	sha    string
}

type prAnswer struct {
	Items      []prItem  `json:"items"`
	NextCursor string    `json:"nextCursor,omitempty"`
	Scanned    *int      `json:"scanned,omitempty"`
	UpdatedAt  time.Time `json:"updatedAt"`
	// HostTitle names the git host the links go to, such as GitHub.
	HostTitle string `json:"hostTitle,omitempty"`
}

func (s *server) handlePullRequests(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	state := q.Get("state")
	if state == "" {
		state = "open"
	}
	if state != "open" && state != "closed" && state != "all" {
		writeError(w, http.StatusBadRequest, "bad_request", "state is open, closed or all")
		return
	}
	folder := strings.Trim(path.Clean("/"+q.Get("path")), "/")
	if len(q.Get("path")) > 1024 {
		writeError(w, http.StatusBadRequest, "bad_request", "path is at most 1024 characters")
		return
	}
	limit, page, ok := pageOf(w, r)
	if !ok {
		return
	}
	c, h, repoPath, ref := s.repoFor(w, r, permissions.ScmPullRequestRead)
	if h == nil {
		return
	}
	key := strings.Join([]string{"pr", ref, state, folder, strconv.Itoa(limit), strconv.Itoa(page)}, "\x00")
	if ans, ok := s.answers.get(key, s.now()); ok {
		writeJSON(w, http.StatusOK, ans)
		return
	}
	client, repo, err := h.readClient(c.SecretsDir, repoPath)
	if err != nil {
		hostFailed(w, r, h, nil, err)
		return
	}
	opts := scm.PullRequestListOptions{Page: page, Size: limit, Open: state != "closed", Closed: state != "open"}
	ans := prAnswer{Items: []prItem{}, UpdatedAt: s.now().UTC(), HostTitle: h.Title}
	if folder == "" {
		prs, res, err := client.PullRequests.List(r.Context(), repo, opts)
		if err != nil {
			hostFailed(w, r, h, res, err)
			return
		}
		for _, pr := range prs {
			ans.Items = append(ans.Items, toPRItem(pr))
		}
		if res != nil && res.Page.Next > page {
			ans.NextCursor = strconv.Itoa(res.Page.Next)
		}
	} else {
		// Those of the newest that change a file in the folder.
		opts.Page, opts.Size = 1, maxScanned
		prs, res, err := client.PullRequests.List(r.Context(), repo, opts)
		if err != nil {
			hostFailed(w, r, h, res, err)
			return
		}
		scanned := len(prs)
		ans.Scanned = &scanned
		var match []prItem
		for _, pr := range prs {
			files, res, err := client.PullRequests.ListChanges(r.Context(), repo, pr.Number, scm.ListOptions{Page: 1, Size: 100})
			if err != nil {
				hostFailed(w, r, h, res, err)
				return
			}
			for _, f := range files {
				if f.Path == folder || strings.HasPrefix(f.Path, folder+"/") || strings.HasPrefix(f.PrevFilePath, folder+"/") {
					match = append(match, toPRItem(pr))
					break
				}
			}
		}
		from := min((page-1)*limit, len(match))
		ans.Items = append(ans.Items, match[from:min(from+limit, len(match))]...)
		if from+limit < len(match) {
			ans.NextCursor = strconv.Itoa(page + 1)
		}
	}
	for i := range ans.Items {
		ans.Items[i].Checks = checksOf(r.Context(), client, repo, ans.Items[i].sha)
	}
	s.answers.put(key, ref, ans, s.now())
	writeJSON(w, http.StatusOK, ans)
}

// checksOf is a commit's statuses all together: failure when the newest of
// some context failed or erred, pending while one is, success when all
// passed, none without any. "" when the host can't say, so the page shows
// nothing rather than a guess.
func checksOf(ctx context.Context, client *scm.Client, repo, sha string) string {
	if sha == "" {
		return ""
	}
	sts, _, err := client.Repositories.ListStatus(ctx, repo, sha, scm.ListOptions{Page: 1, Size: 100})
	if err != nil {
		return ""
	}
	return rollup(sts)
}

// rollup is statuses, newest first, all together.
func rollup(sts []*scm.Status) string {
	newest := map[string]scm.State{} // by context; the host lists newest first
	for _, st := range sts {
		if _, seen := newest[st.Label]; !seen {
			newest[st.Label] = st.State
		}
	}
	if len(newest) == 0 {
		return "none"
	}
	ans := "success"
	for _, state := range newest {
		switch state {
		case scm.StateFailure, scm.StateError, scm.StateCanceled:
			return "failure"
		case scm.StatePending, scm.StateRunning:
			ans = "pending"
		}
	}
	return ans
}

func toPRItem(pr *scm.PullRequest) prItem {
	it := prItem{Number: pr.Number, Title: truncate(pr.Title, 256), State: "open", Draft: pr.Draft, Author: truncate(pr.Author.Login, 256),
		Source: truncate(firstOf(pr.Source, pr.Head.Name), 512), Target: truncate(firstOf(pr.Target, pr.Base.Name), 512), Href: truncate(pr.Link, 2048),
		sha: firstOf(pr.Sha, pr.Head.Sha)}
	switch {
	case pr.Merged:
		it.State = "merged"
	case pr.Closed:
		it.State = "closed"
	}
	if !pr.Updated.IsZero() {
		t := pr.Updated.UTC()
		it.UpdatedAt = &t
	}
	return it
}

type branchItem struct {
	Name      string     `json:"name"`
	Default   bool       `json:"default,omitempty"`
	ChangedAt *time.Time `json:"changedAt,omitempty"`
	Href      string     `json:"href,omitempty"`
	sha       string
}

// branchHref is where the host shows a branch, by its web address and
// type; "" for a host whose address for it isn't known.
func branchHref(typ, link, name string) string {
	if link == "" {
		return ""
	}
	link = strings.TrimRight(link, "/")
	b := url.PathEscape(name)
	switch typ {
	case typeGitHub:
		return link + "/tree/" + b
	case typeGitLab:
		return link + "/-/tree/" + b
	case typeGitea:
		return link + "/src/branch/" + b
	case typeBitbucketCloud:
		return link + "/src/" + b
	case typeBitbucketDataCenter:
		return link + "/browse?at=" + url.QueryEscape("refs/heads/"+name)
	case typeAzureDevOps:
		return link + "?version=GB" + url.QueryEscape(name)
	}
	return ""
}

func (s *server) handleBranches(w http.ResponseWriter, r *http.Request) {
	limit, page, ok := pageOf(w, r)
	if !ok {
		return
	}
	c, h, repoPath, ref := s.repoFor(w, r, permissions.ScmPullRequestRead)
	if h == nil {
		return
	}
	key := strings.Join([]string{"branches", ref, strconv.Itoa(limit), strconv.Itoa(page)}, "\x00")
	if ans, ok := s.answers.get(key, s.now()); ok {
		writeJSON(w, http.StatusOK, ans)
		return
	}
	client, repo, err := h.readClient(c.SecretsDir, repoPath)
	if err != nil {
		hostFailed(w, r, h, nil, err)
		return
	}
	info, res, err := client.Repositories.Find(r.Context(), repo)
	if err != nil {
		hostFailed(w, r, h, res, err)
		return
	}
	refs, res, err := client.Git.ListBranches(r.Context(), repo, scm.ListOptions{Page: page, Size: limit})
	if err != nil {
		hostFailed(w, r, h, res, err)
		return
	}
	items := []branchItem{}
	var head string // the default branch's, when listed
	for _, b := range refs {
		if name := strings.TrimPrefix(b.Name, "refs/heads/"); name != info.Branch {
			items = append(items, branchItem{Name: truncate(name, 512), sha: b.Sha})
		} else {
			head = b.Sha
		}
	}
	if page == 1 && info.Branch != "" {
		items = append([]branchItem{{Name: info.Branch, Default: true, sha: head}}, items...)
	}
	for i := range items {
		items[i].Href = truncate(branchHref(h.Type, info.Link, items[i].Name), 2048)
		if items[i].sha == "" {
			continue
		}
		// When its newest commit was made; left out when the host can't say.
		if c, _, err := client.Git.FindCommit(r.Context(), repo, items[i].sha); err == nil && c.Committer.Date.Year() > 1970 {
			t := c.Committer.Date.UTC()
			items[i].ChangedAt = &t
		}
	}
	ans := map[string]any{"items": items, "hostTitle": h.Title}
	if res != nil && res.Page.Next > page {
		ans["nextCursor"] = strconv.Itoa(res.Page.Next)
	}
	s.answers.put(key, ref, ans, s.now())
	writeJSON(w, http.StatusOK, ans)
}

var statusStates = map[string]scm.State{"pending": scm.StatePending, "success": scm.StateSuccess, "failure": scm.StateFailure, "error": scm.StateError}

func (s *server) handleStatus(w http.ResponseWriter, r *http.Request) {
	var in struct {
		SHA         string `json:"sha"`
		State       string `json:"state"`
		Context     string `json:"context"`
		Description string `json:"description"`
		URL         string `json:"url"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "the body is not a status: "+err.Error())
		return
	}
	state, ok := statusStates[in.State]
	switch {
	case !shaRE.MatchString(in.SHA):
		writeError(w, http.StatusBadRequest, "bad_request", "sha is 7 to 64 hex digits")
		return
	case !ok:
		writeError(w, http.StatusBadRequest, "bad_request", "state is pending, success, failure or error")
		return
	case in.Context == "" || len(in.Context) > 100:
		writeError(w, http.StatusBadRequest, "bad_request", "context is 1 to 100 characters")
		return
	case len(in.Description) > 140:
		writeError(w, http.StatusBadRequest, "bad_request", "description is at most 140 characters")
		return
	case in.URL != "" && (len(in.URL) > 2048 || !strings.HasPrefix(in.URL, "https://") && !strings.HasPrefix(in.URL, "http://")):
		writeError(w, http.StatusBadRequest, "bad_request", "url is an http or https address of at most 2048 characters")
		return
	}
	c, h, repoPath, ref := s.repoFor(w, r, permissions.ScmStatusCreate)
	if h == nil {
		return
	}
	if !h.Status.Set() {
		writeError(w, http.StatusConflict, "no_status_credential", "scm has no status credential for "+h.ID+"; set status")
		return
	}
	client, repo, err := h.apiClient(c.SecretsDir, h.Status.TokenFile(), repoPath)
	if err != nil {
		hostFailed(w, r, h, nil, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), apiTimeout)
	defer cancel()
	_, res, err := client.Repositories.CreateStatus(ctx, repo, in.SHA, &scm.StatusInput{State: state, Label: in.Context, Desc: in.Description, Target: in.URL})
	if err != nil {
		hostFailed(w, r, h, res, err)
		return
	}
	s.answers.drop([]string{ref}) // the pull requests' checks change
	w.WriteHeader(http.StatusCreated)
}

// answers keeps what pages were answered for a while, by key, each for a
// Repository, so a webhook of a change to it drops them.
type answers struct {
	mu   sync.Mutex
	byID map[string]cachedAnswer
}

type cachedAnswer struct {
	repo string
	at   time.Time
	v    any
}

func (a *answers) get(key string, now time.Time) (any, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	c, ok := a.byID[key]
	if !ok || now.Sub(c.at) > answerFor {
		return nil, false
	}
	return c.v, true
}

func (a *answers) put(key, repo string, v any, now time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.byID == nil || len(a.byID) > 10000 {
		a.byID = map[string]cachedAnswer{}
	}
	a.byID[key] = cachedAnswer{repo, now, v}
}

// drop forgets the answers for these Repositories.
func (a *answers) drop(repos []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for k, c := range a.byID {
		if contains(repos, c.repo) {
			delete(a.byID, k)
		}
	}
}
