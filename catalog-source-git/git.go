package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// gitTimeout bounds every git command; a clone or fetch that takes longer
// is a failure, retried at the next interval.
const gitTimeout = 2 * time.Minute

// repo is the checkout of one applied configuration and what it answers.
type repo struct {
	cfg *config
	dir string // the checkout, <data dir>/<hash of url and branch>

	mu      sync.Mutex
	try     bool    // the first clone has been tried
	last    *answer // nil until the first clone worked
	lastErr string  // why the last clone or fetch failed; "" when it worked

	histOf string                 // the commit hist is of
	hist   map[string]fileHistory // by path in the repository

	metrics *gitMetrics // nil counts nothing
}

func newRepo(c *config, dataDir string) *repo {
	// A checkout with history and one without are kept apart, so turning
	// history on clones again rather than deepening a shallow clone.
	key := c.URL + "\n" + c.Branch
	if c.History {
		key += "\nhistory"
	}
	sum := sha256.Sum256([]byte(key))
	return &repo{cfg: c, dir: filepath.Join(dataDir, hex.EncodeToString(sum[:8]))}
}

func (r *repo) tried() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.try
}

// synced is how the last clone or fetch went: whether one was tried, and
// why it failed, "" when it worked.
func (r *repo) synced() (tried bool, lastErr string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.try, r.lastErr
}

// answer returns the current answer, or nil and why there is none yet.
func (r *repo) answer() (*answer, string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.last == nil {
		msg := r.lastErr
		if msg == "" {
			msg = "repository not cloned yet"
		}
		return nil, msg
	}
	return r.last, ""
}

// sync brings the checkout up to date (cloning it the first time) and
// rebuilds the answer from its files. A failed fetch keeps the checkout and
// its documents and adds a problem.
func (r *repo) sync(ctx context.Context) {
	start := time.Now()
	commit, err := r.update(ctx)
	if ctx.Err() != nil {
		return // stopped: the next config or shutdown takes over
	}
	r.metrics.fetched(ctx, start, err)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.try = true
	if err != nil {
		msg := redact(err.Error())
		if msg != r.lastErr {
			slog.WarnContext(ctx, "cannot update catalog repository", "url", redact(r.cfg.URL), "err", msg)
		}
		r.lastErr = msg
		if r.last == nil {
			return
		}
		if commit, err = gitOut(ctx, r.dir, "rev-parse", "HEAD"); err != nil {
			return // the checkout is gone: keep the answer as it was
		}
	} else {
		if r.lastErr != "" || r.last == nil {
			slog.InfoContext(ctx, "catalog repository up to date", "url", redact(r.cfg.URL), "commit", commit)
		}
		r.lastErr = ""
	}
	r.last = r.read(commit)
}

// read builds the answer from the files of the checkout at commit, under
// the configured path. Locations stay relative to the repository, so they
// name the file as it is in the repository.
func (r *repo) read(commit string) *answer {
	var docs []Document
	var probs []Problem
	dir, msg := r.folder(commit)
	if msg != "" {
		probs = append(probs, Problem{Message: msg})
	} else if res, err := scanFiles(dir, r.cfg.Include, r.cfg.Exclude); err != nil {
		probs = append(probs, Problem{Message: "cannot read checkout: " + err.Error()})
	} else {
		docs, probs = readScanned(dir, res)
	}
	if p := r.cfg.Path; p != "" {
		for i := range docs {
			docs[i].Location = p + "/" + docs[i].Location
		}
		for i := range probs {
			if probs[i].Location != "" {
				probs[i].Location = p + "/" + probs[i].Location
			}
		}
	}
	if r.cfg.History {
		r.addHistory(commit, docs)
	}
	if p := r.cfg.EditURL; p != nil {
		for i := range docs {
			docs[i].EditURL = p.Expand(docs[i].Location, map[string]string{"branch": r.cfg.Branch, "line": strconv.Itoa(docs[i].Line)})
		}
	}
	if r.lastErr != "" {
		probs = append(probs, Problem{Message: "git fetch failed, serving commit " + shortCommit(commit) + ": " + r.lastErr})
	}
	return encodeAnswer(commit, docs, probs)
}

// folder is the directory to read: the checkout, or its configured path,
// which must be a directory that stays inside the checkout once symlinks are
// resolved. Otherwise it says why not.
func (r *repo) folder(commit string) (string, string) {
	if r.cfg.Path == "" {
		return r.dir, ""
	}
	dir := filepath.Join(r.dir, filepath.FromSlash(r.cfg.Path))
	real, err := filepath.EvalSymlinks(dir)
	if errors.Is(err, os.ErrNotExist) {
		return "", "path " + r.cfg.Path + " not found at commit " + shortCommit(commit)
	}
	if err != nil {
		return "", "cannot read path " + r.cfg.Path + ": " + err.Error()
	}
	top, err := filepath.EvalSymlinks(r.dir)
	if err != nil {
		return "", "cannot read checkout: " + err.Error()
	}
	if !within(top, real) {
		return "", "path " + r.cfg.Path + " leaves the repository"
	}
	if st, err := os.Stat(real); err != nil || !st.IsDir() {
		return "", "path " + r.cfg.Path + " is not a folder at commit " + shortCommit(commit)
	}
	return real, ""
}

func shortCommit(c string) string { return c[:min(len(c), 12)] }

// update clones the repository, or reuses the checkout from an earlier run,
// and fetches the branch. It returns the commit checked out.
func (r *repo) update(ctx context.Context) (string, error) {
	if !r.reusable(ctx) {
		if err := r.clone(ctx); err != nil {
			return "", err
		}
		return gitOut(ctx, r.dir, "rev-parse", "HEAD")
	}
	ref := r.cfg.Branch
	if ref == "" {
		ref = "HEAD" // the remote's default branch
	}
	before, _ := gitOut(ctx, r.dir, "rev-parse", "HEAD")
	fetch := []string{"fetch", "--no-tags", "--quiet", "origin", ref}
	if !r.cfg.History {
		fetch = []string{"fetch", "--depth", "1", "--no-tags", "--quiet", "origin", ref}
	}
	if _, err := gitOut(ctx, r.dir, fetch...); err != nil {
		return "", err
	}
	if _, err := gitOut(ctx, r.dir, "reset", "--hard", "--quiet", "FETCH_HEAD"); err != nil {
		return "", err
	}
	if _, err := gitOut(ctx, r.dir, "clean", "-ffdxq"); err != nil {
		return "", err
	}
	after, err := gitOut(ctx, r.dir, "rev-parse", "HEAD")
	if err == nil && after != before {
		r.compact(ctx)
	}
	return after, err
}

// compact drops the commits a fetch moved away from. Each fetch adds the new
// commit's objects, and the reflog and the remote-tracking refs left by the
// clone (fetches only update FETCH_HEAD) keep the old ones reachable, so
// without this a checkout of a busy repository grows with every change. A
// failure only costs disk space: it is logged and retried after the next
// change.
func (r *repo) compact(ctx context.Context) {
	refs, err := gitOut(ctx, r.dir, "for-each-ref", "--format=%(refname)", "refs/remotes")
	if err != nil {
		slog.WarnContext(ctx, "cannot compact catalog checkout", "dir", r.dir, "err", err.Error())
		return
	}
	for _, ref := range strings.Fields(refs) {
		if _, err := gitOut(ctx, r.dir, "update-ref", "--no-deref", "-d", ref); err != nil {
			slog.WarnContext(ctx, "cannot compact catalog checkout", "dir", r.dir, "err", err.Error())
			return
		}
	}
	for _, args := range [][]string{
		{"reflog", "expire", "--expire=now", "--all"},
		{"gc", "--prune=now", "--quiet"},
	} {
		if _, err := gitOut(ctx, r.dir, args...); err != nil {
			slog.WarnContext(ctx, "cannot compact catalog checkout", "dir", r.dir, "err", err.Error())
			return
		}
	}
}

// reusable reports whether dir holds a checkout of the configured URL.
func (r *repo) reusable(ctx context.Context) bool {
	if _, err := os.Stat(filepath.Join(r.dir, ".git")); err != nil {
		return false
	}
	u, err := gitOut(ctx, r.dir, "config", "--get", "remote.origin.url")
	return err == nil && u == r.cfg.URL
}

// clone makes a fresh shallow clone. It clones next to the checkout and
// renames, so a failed clone never leaves a half-made one behind.
func (r *repo) clone(ctx context.Context) error {
	if err := os.MkdirAll(filepath.Dir(r.dir), 0o700); err != nil {
		return err
	}
	tmp := r.dir + ".tmp"
	os.RemoveAll(tmp)
	// With history, every commit of the branch but only the files of the
	// latest: a blobless clone, whose log names the files each commit changed.
	args := []string{"clone", "--depth", "1", "--no-tags", "--quiet"}
	if r.cfg.History {
		args = []string{"clone", "--filter=blob:none", "--single-branch", "--no-tags", "--quiet"}
	}
	if r.cfg.Branch != "" {
		args = append(args, "--branch", r.cfg.Branch)
	}
	args = append(args, "--", r.cfg.URL, tmp)
	if _, err := gitOut(ctx, "", args...); err != nil {
		os.RemoveAll(tmp)
		return err
	}
	if err := os.RemoveAll(r.dir); err != nil {
		return err
	}
	return os.Rename(tmp, r.dir)
}

// gitOut runs git in dir and returns its trimmed output. The error carries
// git's own message, with credentials in URLs redacted.
func gitOut(ctx context.Context, dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	// Never wait for a password prompt; credentials come from git's setup.
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			msg = "timed out after " + gitTimeout.String()
		} else if msg == "" {
			msg = err.Error()
		}
		if i := strings.LastIndex(msg, "\n"); i >= 0 && strings.HasPrefix(msg[i+1:], "fatal:") {
			msg = msg[i+1:] // the fatal line says what went wrong; hints before it do not
		}
		return "", fmt.Errorf("git %s: %s", args[0], redact(msg))
	}
	return strings.TrimSpace(stdout.String()), nil
}

// userinfoRE matches the user[:password]@ part of a URL.
var userinfoRE = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)[^/@\s]+@`)

// redact hides credentials in URLs (https://user:token@host becomes
// https://***@host) so they never reach logs, problems or errors.
func redact(s string) string {
	return userinfoRE.ReplaceAllString(s, "${1}***@")
}
