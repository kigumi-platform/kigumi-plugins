package main

import (
	"bufio"
	"context"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"time"
)

// fileHistory is when a file was created and last changed, and by whom: the
// author of its first and of its latest commit on the branch.
type fileHistory struct {
	createdAt, updatedAt time.Time
	createdBy, updatedBy string
}

// addHistory sets each document's history from the commits of its file,
// reading the log once per commit. Without it, documents have none.
func (r *repo) addHistory(commit string, docs []Document) {
	if r.histOf != commit {
		h, err := r.readHistory(commit)
		if err != nil {
			slog.Warn("cannot read the history of the catalog repository; entities show no created and updated times", "url", redact(r.cfg.URL), "err", err)
			return // tried again with the next answer
		}
		r.histOf, r.hist = commit, h
	}
	for i := range docs {
		h, ok := r.hist[docs[i].Location]
		if !ok {
			continue
		}
		docs[i].CreatedAt, docs[i].CreatedBy = h.createdAt.Format(time.RFC3339), h.createdBy
		docs[i].UpdatedAt, docs[i].UpdatedBy = h.updatedAt.Format(time.RFC3339), h.updatedBy
	}
}

// readHistory reads the log of the branch, newest first, under the
// configured path: the first commit seen of a file is its latest, the last
// seen its first. Renames count as a new file. Authors are names only,
// never email addresses.
func (r *repo) readHistory(commit string) (map[string]fileHistory, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	args := []string{"-c", "core.quotePath=false", "log", "--format=%x00%aI%x09%an", "--name-only", "--no-renames", commit, "--"}
	if r.cfg.Path != "" {
		args = append(args, r.cfg.Path)
	}
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = r.dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	hist := map[string]fileHistory{}
	var at time.Time
	var by string
	sc := bufio.NewScanner(out)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if head, ok := strings.CutPrefix(line, "\x00"); ok {
			when, who, _ := strings.Cut(head, "\t")
			at, _ = time.Parse(time.RFC3339, when)
			by = who
			continue
		}
		if line == "" || at.IsZero() {
			continue
		}
		h, seen := hist[line]
		if !seen {
			h.updatedAt, h.updatedBy = at.UTC(), by
		}
		h.createdAt, h.createdBy = at.UTC(), by
		hist[line] = h
	}
	if err := cmd.Wait(); err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return nil, &gitError{msg}
		}
		return nil, err
	}
	return hist, sc.Err()
}

type gitError struct{ msg string }

func (e *gitError) Error() string { return redact(e.msg) }
