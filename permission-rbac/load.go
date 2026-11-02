package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// maxFileSize is the largest policy file the loader reads.
const maxFileSize = 1 << 20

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

// resolveRoot resolves symlinks of the configured directory itself. The
// operator-configured root is trusted; symlinks inside it are still skipped.
func resolveRoot(dir string) (string, error) {
	st, err := os.Stat(dir)
	if err != nil {
		return "", err
	}
	if !st.IsDir() {
		return "", fmt.Errorf("%s: not a directory", dir)
	}
	return filepath.EvalSymlinks(dir)
}

// scanFiles lists the *.yaml and *.yml regular files under root (already
// resolved), recursively. Symlinks (files or directories) are never followed
// or read. The error is non-nil only when root is unusable.
func scanFiles(root string) (scanResult, error) {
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
		if d.IsDir() || !isPolicyFile(d.Name()) {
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

// beforeRead, when set by tests, runs after a file is scanned and before it is
// read, to exercise the window between scan and read.
var beforeRead func(path string)

// readPolicyFile reads one scanned file, refusing anything that is not a
// regular file (a symlink swapped in after the scan) or that is too large.
func readPolicyFile(path string) ([]byte, string) {
	if beforeRead != nil {
		beforeRead(path)
	}
	st, err := os.Lstat(path)
	if err != nil {
		return nil, "cannot read: " + err.Error()
	}
	if !st.Mode().IsRegular() {
		return nil, "not a regular file"
	}
	if st.Size() > maxFileSize {
		return nil, "file too large"
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, "cannot read: " + err.Error()
	}
	defer f.Close()
	// The limit is enforced on the read too, in case the file grew since Lstat.
	data, err := io.ReadAll(io.LimitReader(f, maxFileSize+1))
	if err != nil {
		return nil, "cannot read: " + err.Error()
	}
	if len(data) > maxFileSize {
		return nil, "file too large"
	}
	return data, ""
}

// source is one scanned directory: its resolved root and the label that
// prefixes its files in problem sources ("" when it is the only directory).
type source struct {
	root   string
	label  string
	result scanResult
}

func (s source) name(rel string) string {
	if s.label == "" {
		return rel
	}
	return s.label + "/" + rel
}

// gather reads and parses every file of the sources into documents. Further
// document sources (such as the catalog) add to the same slice before Build.
func gather(srcs []source) ([]any, []Problem) {
	var docs []any
	var probs []Problem
	for _, s := range srcs {
		for _, p := range s.result.problems {
			p.Source = s.name(p.Source)
			probs = append(probs, p)
		}
		for _, f := range s.result.files {
			name := s.name(f.rel)
			data, msg := readPolicyFile(filepath.Join(s.root, filepath.FromSlash(f.rel)))
			if msg != "" {
				probs = append(probs, Problem{Source: name, Message: msg})
				continue
			}
			d, p := ParseDocuments(name, data)
			docs = append(docs, d...)
			probs = append(probs, p...)
		}
	}
	return docs, probs
}

// snapshot is what readers see: the active set with the problems of the latest
// attempt, published together so they never disagree.
type snapshot struct {
	set      *PolicySet // nil until the first successful load
	problems []Problem
	loadedAt time.Time // of the active set
}

// loader keeps the policy set of one or more directories current, built as one
// set so names are unique across them. A reload that produces any problem is
// rejected: the previous snapshot stays in force and the problems are kept for
// display.
type loader struct {
	dirs    []string
	catalog *catalogFetcher // nil without a catalog source

	mu       sync.Mutex // serializes reloads
	lastScan [][]fileInfo
	scanned  bool
	lastCat  string // hash of the catalog entities of the last attempt

	snap atomic.Pointer[snapshot]
}

func newLoader(dirs ...string) *loader { return &loader{dirs: dirs} }

func (l *loader) load() *snapshot {
	if s := l.snap.Load(); s != nil {
		return s
	}
	return &snapshot{}
}

// Current returns the active set, or nil before the first successful load.
func (l *loader) Current() *PolicySet { return l.load().set }

// Problems returns the problems of the latest load attempt.
func (l *loader) Problems() []Problem {
	return append([]Problem(nil), l.load().problems...)
}

// LoadedAt returns when the active set was loaded; zero before the first
// successful load.
func (l *loader) LoadedAt() time.Time { return l.load().loadedAt }

// View returns the active set, the latest problems and the load time from one
// snapshot, so they always belong together.
func (l *loader) View() snapshot {
	s := l.load()
	return snapshot{set: s.set, problems: append([]Problem(nil), s.problems...), loadedAt: s.loadedAt}
}

// fail publishes problems while keeping the active set, and logs each one so an
// operator can find them without the UI.
func (l *loader) fail(probs []Problem) {
	old := l.load()
	// A problem that persists across polls is logged once, not on every poll.
	if !slices.Equal(probs, old.problems) {
		for _, p := range probs {
			slog.Warn("policy load problem", "source", p.Source, "line", p.Line, "message", p.Message)
		}
	}
	l.snap.Store(&snapshot{set: old.set, problems: probs, loadedAt: old.loadedAt})
}

func sameScans(a, b [][]fileInfo) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !sameFiles(a[i], b[i]) {
			return false
		}
	}
	return true
}

// Reload rescans the directories and, when any file's path, size or mtime
// changed since the last attempt, loads them again. It reports whether a load
// was attempted. ctx bounds the catalog fetches, so a loader that has been
// replaced stops fetching promptly.
func (l *loader) Reload(ctx context.Context) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	var srcs []source
	var catEntities []catalogEntity
	var scans [][]fileInfo
	scanProblems := false
	for _, dir := range l.dirs {
		root, err := resolveRoot(dir)
		var res scanResult
		if err == nil {
			res, err = scanFiles(root)
		}
		if err != nil {
			msg := "cannot read directory: " + err.Error()
			if errors.Is(err, fs.ErrNotExist) {
				msg = "directory not found: " + dir
			}
			l.scanned, l.lastScan = false, nil // retry on the next poll
			l.fail([]Problem{{Message: msg}})
			return true
		}
		s := source{root: root, result: res}
		if len(l.dirs) > 1 {
			s.label = dir
		}
		srcs = append(srcs, s)
		scans = append(scans, res.files)
		scanProblems = scanProblems || len(res.problems) > 0
	}
	changed := !l.scanned || !sameScans(l.lastScan, scans) || scanProblems
	catHash := ""
	if l.catalog != nil {
		// The catalog has no mtime, so it is fetched on every poll and compared.
		var fp []Problem
		var err error
		catEntities, fp, err = l.catalog.fetch(ctx)
		if ctx.Err() != nil {
			return false // superseded; leave the snapshot and problems alone
		}
		if err != nil {
			l.scanned, l.lastScan = false, nil // retry on the next poll
			// No provider, an outage or a bad answer all leave the active set
			// as it is; the problem is shown and health follows the set.
			msg := err.Error()
			if errors.Is(err, errProviderUnavailable) && l.load().set == nil {
				msg = "catalog provider not available yet; if this persists at startup, list requires: [catalog.v1] for this plugin in kigumi.yml"
			}
			l.fail([]Problem{{Source: catalogSource, Message: msg}})
			return true
		}
		if len(fp) > 0 {
			l.scanned, l.lastScan = false, nil // retry on the next poll
			sortProblems(fp)
			l.fail(fp)
			return true
		}
		catHash = catalogHash(catEntities)
		changed = changed || catHash != l.lastCat
	}
	if !changed {
		return false
	}
	l.scanned, l.lastScan, l.lastCat = true, scans, catHash
	docs, probs := gather(srcs)
	if l.catalog != nil {
		cd, cp := catalogDocuments(catEntities)
		docs = append(docs, cd...)
		probs = append(probs, cp...)
	}
	set, bp := Build(docs)
	probs = append(probs, bp...)
	sortProblems(probs)
	if len(probs) > 0 {
		l.fail(probs)
		return true
	}
	l.snap.Store(&snapshot{set: set, loadedAt: time.Now()})
	return true
}

// Run reloads on every tick until ctx ends.
func (l *loader) Run(ctx context.Context, ticks <-chan time.Time) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks:
			l.Reload(ctx)
		}
	}
}
