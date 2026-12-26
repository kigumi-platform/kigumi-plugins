package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	gitTimeout = 2 * time.Minute  // a clone or fetch that takes longer fails
	waitFetch  = 20 * time.Second // how long a request waits for a fetch before answering 503
	maxClones  = 100              // clones kept; the least used go first
)

// clones keeps a shallow, bare clone of each repository and ref in use, up
// to date within the configured interval. Files are read from git's objects,
// never checked out, and blobs over the file limit are never downloaded.
type clones struct {
	dir string // <data dir>/repos

	mu  sync.Mutex
	all map[string]*clone

	metrics *gitMetrics // nil counts nothing
}

// clone is one repository at one ref.
type clone struct {
	dir string

	mu        sync.Mutex
	commit    string    // "" until the first fetch worked
	branch    string    // the branch HEAD is on, "" when unknown, such as at a tag
	fetchedAt time.Time // of the last fetch that worked
	err       error     // of the last fetch, nil when it worked
	running   chan struct{}
	used      time.Time
	metrics   *gitMetrics
}

// failing is how many of the clones in use could not reach their
// repository at the last fetch, of how many, with the first one's error. A
// repository or ref that is not there is its document's to fix, and its
// readers see that, so it is not counted.
func (cs *clones) failing() (failed, total int, first error) {
	cs.mu.Lock()
	all := make([]*clone, 0, len(cs.all))
	for _, c := range cs.all {
		all = append(all, c)
	}
	cs.mu.Unlock()
	for _, c := range all {
		c.mu.Lock()
		var se *srcError
		if err := c.err; err != nil && !(errors.As(err, &se) && se.code == "source_not_found") {
			if failed++; first == nil {
				first = err
			}
		}
		c.mu.Unlock()
	}
	return failed, len(all), first
}

func (cs *clones) get(r *repo) *clone {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	key := r.key()
	c := cs.all[key]
	if c == nil {
		if len(cs.all) >= maxClones {
			cs.evict()
		}
		sum := sha256.Sum256([]byte(key))
		c = &clone{dir: filepath.Join(cs.dir, hex.EncodeToString(sum[:12])), metrics: cs.metrics}
		cs.all[key] = c
		if cs.metrics != nil {
			cs.metrics.clones.Set(float64(len(cs.all)))
		}
	}
	c.mu.Lock()
	c.used = time.Now()
	c.mu.Unlock()
	return c
}

// evict drops the least used clone that is not being fetched.
func (cs *clones) evict() {
	var oldest string
	var at time.Time
	for k, c := range cs.all {
		c.mu.Lock()
		idle, used := c.running == nil, c.used
		c.mu.Unlock()
		if idle && (oldest == "" || used.Before(at)) {
			oldest, at = k, used
		}
	}
	if oldest != "" {
		os.RemoveAll(cs.all[oldest].dir)
		delete(cs.all, oldest)
	}
}

// current answers the clone's commit and branch, fetching first when the
// last fetch is older than interval. A request waits for the fetch a while;
// after that, or when the fetch fails, it gets the commit it had, if any.
func (c *clone) current(ctx context.Context, r *repo, g *gitEnv, interval time.Duration) (string, string, error) {
	c.mu.Lock()
	if c.commit != "" && time.Since(c.fetchedAt) < interval {
		commit, branch := c.commit, c.branch
		c.mu.Unlock()
		return commit, branch, nil
	}
	done := c.running
	if done == nil {
		done = make(chan struct{})
		c.running = done
		go c.fetch(r, g, done)
	}
	c.mu.Unlock()

	timer := time.NewTimer(waitFetch)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
	case <-ctx.Done():
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case c.commit != "":
		return c.commit, c.branch, nil // fresh, or what it had while git is slow or failing
	case c.err != nil:
		return "", "", c.err
	default:
		return "", "", &srcError{http.StatusServiceUnavailable, "source_unavailable", "the repository is being fetched; try again in a moment"}
	}
}

// fetch clones or updates the repository, on its own: a request that gives
// up waiting does not stop it.
func (c *clone) fetch(r *repo, g *gitEnv, done chan struct{}) {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	start := time.Now()
	commit, branch, err := c.update(ctx, r, g)
	c.metrics.fetched(start, err)
	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		if c.err == nil || c.err.Error() != err.Error() {
			slog.Warn("cannot fetch docs repository", "url", r.url, "ref", r.ref, "err", err)
		}
	} else {
		if c.commit != commit {
			slog.Info("docs repository fetched", "url", r.url, "ref", r.ref, "commit", commit)
		}
		c.commit, c.branch, c.fetchedAt = commit, branch, time.Now()
	}
	c.err = err
	c.running = nil
	close(done)
}

// update answers the commit fetched and the branch HEAD is on: the clone
// checks out the remote's default branch, or the ref asked for, and keeps
// HEAD on it.
func (c *clone) update(ctx context.Context, r *repo, g *gitEnv) (string, string, error) {
	pin, err := r.addresses(ctx)
	if err != nil {
		return "", "", err
	}
	args := g.args(r, pin)
	branch, err := g.run(ctx, c.dir, r, "symbolic-ref", "--quiet", "--short", "HEAD")
	if err != nil && r.ref == "" {
		// HEAD is detached in a clone made before the branch was kept, and
		// the default branch can only be learned by cloning again.
		os.RemoveAll(c.dir)
	}
	if _, err := os.Stat(filepath.Join(c.dir, "HEAD")); err != nil {
		tmp := c.dir + ".tmp"
		os.RemoveAll(tmp)
		clone := append(args, "clone", "--bare", "--depth", "1", "--no-tags", "--single-branch", "--filter=blob:limit="+strconv.Itoa(maxFileBytes+1), "--quiet")
		if r.ref != "" {
			clone = append(clone, "--branch", r.ref)
		}
		if _, err := g.run(ctx, "", r, append(clone, "--", r.url, tmp)...); err != nil {
			os.RemoveAll(tmp)
			return "", "", classify(err)
		}
		os.RemoveAll(c.dir)
		if err := os.Rename(tmp, c.dir); err != nil {
			return "", "", err
		}
		branch, _ := g.run(ctx, c.dir, r, "symbolic-ref", "--quiet", "--short", "HEAD")
		commit, err := g.run(ctx, c.dir, r, "rev-parse", "HEAD")
		return commit, branch, err
	}
	ref := r.ref
	if ref == "" {
		ref = "HEAD"
	}
	before, _ := g.run(ctx, c.dir, r, "rev-parse", "HEAD")
	if _, err := g.run(ctx, c.dir, r, append(args, "fetch", "--depth", "1", "--no-tags", "--quiet", "origin", "+"+ref)...); err != nil {
		return "", "", classify(err)
	}
	after, err := g.run(ctx, c.dir, r, "rev-parse", "FETCH_HEAD")
	if err != nil {
		return "", "", err
	}
	if after != before {
		// Point HEAD, through the branch it is on, at the new commit and
		// drop the old one's objects.
		if _, err := g.run(ctx, c.dir, r, "update-ref", "HEAD", after); err != nil {
			return "", "", err
		}
		for _, a := range [][]string{{"reflog", "expire", "--expire=now", "--all"}, {"gc", "--prune=now", "--quiet"}} {
			if _, err := g.run(ctx, c.dir, r, a...); err != nil {
				slog.WarnContext(ctx, "cannot compact docs clone", "dir", c.dir, "err", err)
				break
			}
		}
	}
	return after, branch, nil
}

// classify turns a failed clone or fetch into the contract's errors: a
// repository that is not there (or not readable with the credentials) is
// not found; anything else, such as the network, is unreachable.
func classify(err error) error {
	msg := err.Error()
	for _, s := range []string{"not found", "Repository not found", "does not appear to be a git repository", "Authentication failed",
		"could not read Username", "Remote branch", "couldn't find remote ref", "returned error: 404", "returned error: 401", "returned error: 403"} {
		if strings.Contains(msg, s) {
			return &srcError{http.StatusNotFound, "source_not_found", "the repository or its ref cannot be read: " + msg}
		}
	}
	return &srcError{http.StatusServiceUnavailable, "source_unreachable", "the repository cannot be fetched: " + msg}
}

// gitEnv runs git cut off from the host's git setup: no system or user
// config, credential helpers, .netrc, SSH keys or prompts. Credentials come
// only from the rule a repository matches, for that repository.
type gitEnv struct {
	home string // an empty home directory
	env  []string
}

func newGitEnv(home string) (*gitEnv, error) {
	if err := os.MkdirAll(home, 0o700); err != nil {
		return nil, err
	}
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(k, "GIT_") || k == "HOME" || k == "XDG_CONFIG_HOME" || k == "SSH_ASKPASS" || k == "SSH_AUTH_SOCK" {
			continue
		}
		env = append(env, kv)
	}
	env = append(env, "HOME="+home, "XDG_CONFIG_HOME="+filepath.Join(home, ".config"),
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=", "LC_ALL=C")
	return &gitEnv{home: home, env: env}, nil
}

// credentialHelper prints the rule's username and the token from its file;
// the token never appears in git's arguments.
const credentialHelper = `!f() { test "$1" = get || exit 0; printf 'username=%s\npassword=' "$KIGUMI_GIT_USERNAME"; head -n 1 "$KIGUMI_GIT_TOKEN_FILE"; echo; }; f`

// args are the options for a command that talks to the repository's host.
func (g *gitEnv) args(r *repo, pin []netip.Addr) []string {
	a := []string{
		"-c", "protocol.allow=never", "-c", "protocol." + r.scheme + ".allow=always",
		"-c", "http.followRedirects=false",
		"-c", "credential.helper=",
		"-c", "core.hooksPath=/dev/null",
	}
	if r.rule.Credentials != nil {
		a = append(a, "-c", "credential.helper="+credentialHelper)
	}
	if len(pin) > 0 {
		name, _, _ := strings.Cut(r.host, ":")
		var ips []string
		for _, ip := range pin {
			s := ip.Unmap().String()
			if ip.Is6() && !ip.Is4In6() {
				s = "[" + s + "]"
			}
			ips = append(ips, s)
		}
		a = append(a, "-c", "http.curloptResolve="+name+":"+r.port()+":"+strings.Join(ips, ","))
	}
	return a
}

// run runs git in dir and returns its trimmed output; git's message is in
// the error.
func (g *gitEnv) run(ctx context.Context, dir string, r *repo, args ...string) (string, error) {
	out, err := g.output(ctx, dir, r, nil, args...)
	return strings.TrimSpace(string(out)), err
}

func (g *gitEnv) output(ctx context.Context, dir string, r *repo, stdin []byte, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"--no-lazy-fetch"}, args...)...)
	cmd.Dir = dir
	cmd.Env = g.env
	if r != nil && r.rule.Credentials != nil {
		cmd.Env = append(append([]string{}, g.env...), "KIGUMI_GIT_USERNAME="+r.rule.Credentials.Username, "KIGUMI_GIT_TOKEN_FILE="+r.rule.Credentials.TokenFile)
	}
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			msg = "timed out after " + gitTimeout.String()
		} else if msg == "" {
			msg = err.Error()
		}
		if i := strings.LastIndex(msg, "\n"); i >= 0 && strings.HasPrefix(msg[i+1:], "fatal:") {
			msg = msg[i+1:]
		}
		return nil, fmt.Errorf("git %s: %s", gitVerb(args), redact(msg))
	}
	return stdout.Bytes(), nil
}

// gitVerb is the command of args, after the -c options.
func gitVerb(args []string) string {
	for i := 0; i < len(args); i++ {
		if args[i] == "-c" {
			i++
			continue
		}
		return args[i]
	}
	return ""
}

var userinfoRE = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)[^/@\s]+@`)

// redact hides credentials in URLs so they never reach logs or answers.
func redact(s string) string { return userinfoRE.ReplaceAllString(s, "${1}***@") }

// entry is a file of a commit's tree.
type entry struct {
	path string // in the repository
	oid  string
	size int64
}

// files lists the regular files under sub at commit with their sizes. Blobs
// the clone left out (over the file limit) are left out here too: listing
// them never downloads them.
func (g *gitEnv) files(ctx context.Context, dir, commit, sub string) ([]entry, error) {
	args := []string{"ls-tree", "-r", "-z", "--full-tree", commit}
	if sub != "" {
		args = append(args, "--", sub+"/")
	}
	out, err := g.output(ctx, dir, nil, nil, args...)
	if err != nil {
		return nil, err
	}
	var es []entry
	var oids bytes.Buffer
	for _, rec := range bytes.Split(out, []byte{0}) {
		meta, p, ok := bytes.Cut(rec, []byte{'\t'})
		if !ok {
			continue
		}
		f := strings.Fields(string(meta)) // mode type oid
		if len(f) != 3 || f[1] != "blob" || (f[0] != "100644" && f[0] != "100755") {
			continue // symlinks, submodules
		}
		es = append(es, entry{path: string(p), oid: f[2]})
		oids.WriteString(f[2] + "\n")
	}
	if len(es) == 0 {
		return nil, nil
	}
	out, err = g.output(ctx, dir, nil, oids.Bytes(), "cat-file", "--batch-check=%(objectname) %(objectsize)")
	if err != nil {
		return nil, err
	}
	sizes := map[string]int64{}
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		oid, size, _ := strings.Cut(sc.Text(), " ")
		if n, err := strconv.ParseInt(size, 10, 64); err == nil {
			sizes[oid] = n
		}
	}
	kept := es[:0]
	for _, e := range es {
		if n, ok := sizes[e.oid]; ok && n <= int64(maxFileBytes) {
			e.size = n
			kept = append(kept, e)
		}
	}
	return kept, nil
}

// blob reads a file's content.
func (g *gitEnv) blob(ctx context.Context, dir, oid string) ([]byte, error) {
	return g.output(ctx, dir, nil, nil, "cat-file", "blob", oid)
}

// dirExists reports whether sub is a folder at commit.
func (g *gitEnv) dirExists(ctx context.Context, dir, commit, sub string) bool {
	t, err := g.run(ctx, dir, nil, "cat-file", "-t", commit+":"+sub)
	return err == nil && t == "tree"
}
