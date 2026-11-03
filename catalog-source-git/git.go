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
}

func newRepo(c *config, dataDir string) *repo {
	sum := sha256.Sum256([]byte(c.URL + "\n" + c.Branch))
	return &repo{cfg: c, dir: filepath.Join(dataDir, hex.EncodeToString(sum[:8]))}
}

func (r *repo) tried() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.try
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
	commit, err := r.update(ctx)
	if ctx.Err() != nil {
		return // stopped: the next config or shutdown takes over
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.try = true
	if err != nil {
		msg := redact(err.Error())
		if msg != r.lastErr {
			slog.Warn("cannot update catalog repository", "url", redact(r.cfg.URL), "err", msg)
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
			slog.Info("catalog repository up to date", "url", redact(r.cfg.URL), "commit", commit)
		}
		r.lastErr = ""
	}
	r.last = r.read(commit)
}

// read builds the answer from the files of the checkout at commit.
func (r *repo) read(commit string) *answer {
	var docs []Document
	var probs []Problem
	res, err := scanFiles(r.dir, r.cfg.Include, r.cfg.Exclude)
	if err != nil {
		probs = append(probs, Problem{Message: "cannot read checkout: " + err.Error()})
	} else {
		docs, probs = readScanned(r.dir, res)
	}
	if r.lastErr != "" {
		probs = append(probs, Problem{Message: "git fetch failed, serving commit " + shortCommit(commit) + ": " + r.lastErr})
	}
	return encodeAnswer(commit, docs, probs)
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
	if _, err := gitOut(ctx, r.dir, "fetch", "--depth", "1", "--no-tags", "--quiet", "origin", ref); err != nil {
		return "", err
	}
	if _, err := gitOut(ctx, r.dir, "reset", "--hard", "--quiet", "FETCH_HEAD"); err != nil {
		return "", err
	}
	if _, err := gitOut(ctx, r.dir, "clean", "-ffdxq"); err != nil {
		return "", err
	}
	return gitOut(ctx, r.dir, "rev-parse", "HEAD")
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
	args := []string{"clone", "--depth", "1", "--no-tags", "--quiet"}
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
