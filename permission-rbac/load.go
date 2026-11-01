package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// fileInfo identifies a policy file and its state, used to detect changes.
type fileInfo struct {
	rel  string // slash-separated, relative to the root
	size int64
	mod  time.Time
}

type scanResult struct {
	files    []fileInfo // sorted by rel
	problems []Problem
}

func isPolicyFile(name string) bool {
	return strings.HasSuffix(name, ".yaml") || strings.HasSuffix(name, ".yml")
}

// scanFiles lists the *.yaml and *.yml regular files under root, recursively.
// Symlinks (files or directories) are never followed or read, and hidden
// directories are skipped. The error is non-nil only when root is unusable.
func scanFiles(root string) (scanResult, error) {
	st, err := os.Stat(root)
	if err != nil {
		return scanResult{}, err
	}
	if !st.IsDir() {
		return scanResult{}, fmt.Errorf("%s: not a directory", root)
	}
	var res scanResult
	walkErr := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		if err != nil {
			if p == root {
				return err
			}
			res.problems = append(res.problems, Problem{Source: rel, Message: "cannot read: " + err.Error()})
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return nil // never follow symlinks
		}
		if d.IsDir() {
			if p != root && strings.HasPrefix(d.Name(), ".") {
				return fs.SkipDir
			}
			return nil
		}
		if !isPolicyFile(d.Name()) {
			return nil
		}
		info, err := d.Info()
		if err != nil || !info.Mode().IsRegular() {
			return nil
		}
		res.files = append(res.files, fileInfo{rel: rel, size: info.Size(), mod: info.ModTime()})
		return nil
	})
	if walkErr != nil {
		return scanResult{}, walkErr
	}
	sort.Slice(res.files, func(i, j int) bool { return res.files[i].rel < res.files[j].rel })
	return res, nil
}

func sameFiles(a, b []fileInfo) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].rel != b[i].rel || a[i].size != b[i].size || !a[i].mod.Equal(b[i].mod) {
			return false
		}
	}
	return true
}

// loadDir reads and parses every policy file of a scan into one PolicySet. The
// set is nil when there are any problems.
func loadDir(root string, res scanResult) (*PolicySet, []Problem) {
	probs := append([]Problem(nil), res.problems...)
	var docs []any
	for _, f := range res.files {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(f.rel)))
		if err != nil {
			probs = append(probs, Problem{Source: f.rel, Message: "cannot read: " + err.Error()})
			continue
		}
		d, p := ParseDocuments(f.rel, data)
		docs = append(docs, d...)
		probs = append(probs, p...)
	}
	set, bp := Build(docs)
	probs = append(probs, bp...)
	sortProblems(probs)
	if len(probs) > 0 {
		return nil, probs
	}
	return set, nil
}

// loader keeps the policy set of a directory current. A reload that produces
// any problem is rejected: the previous snapshot stays in force and the
// problems are kept for display.
type loader struct {
	dir string

	mu       sync.Mutex // serializes reloads
	lastScan []fileInfo
	scanned  bool

	set   atomic.Pointer[PolicySet] // nil until the first successful load
	probs atomic.Pointer[[]Problem]
}

func newLoader(dir string) *loader { return &loader{dir: dir} }

// Current returns the active snapshot, or nil before the first successful load.
func (l *loader) Current() *PolicySet { return l.set.Load() }

// Problems returns the problems of the latest load attempt.
func (l *loader) Problems() []Problem {
	if p := l.probs.Load(); p != nil {
		return append([]Problem(nil), *p...)
	}
	return nil
}

// Reload rescans the directory and, when any file's path, size or mtime
// changed since the last attempt, loads it again. It reports whether a load
// was attempted.
func (l *loader) Reload() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	res, err := scanFiles(l.dir)
	if err != nil {
		msg := "cannot read directory: " + err.Error()
		if errors.Is(err, fs.ErrNotExist) {
			msg = "directory not found: " + l.dir
		}
		l.scanned, l.lastScan = false, nil // retry on the next poll
		l.probs.Store(&[]Problem{{Message: msg}})
		return true
	}
	if l.scanned && sameFiles(l.lastScan, res.files) && len(res.problems) == 0 {
		return false
	}
	l.scanned, l.lastScan = true, res.files
	set, probs := loadDir(l.dir, res)
	l.probs.Store(&probs)
	if set != nil {
		l.set.Store(set)
	}
	return true
}

// Run reloads on every tick until ctx ends.
func (l *loader) Run(ctx context.Context, ticks <-chan time.Time) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks:
			l.Reload()
		}
	}
}
