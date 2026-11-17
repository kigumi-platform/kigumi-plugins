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
	core    *coreClient     // reads the group hierarchy for inheritDepth; nil = unavailable

	mu         sync.Mutex // serializes reloads
	lastScan   [][]fileInfo
	scanned    bool
	lastCat    string // hash of the catalog entities of the last attempt
	needGroups bool   // the last attempted set uses inheritDepth or ownerDepth
	lastGroups string // hash of the group hierarchy of the last attempt, or its error
	// fullTree is the last group hierarchy from a complete catalog answer,
	// kept while the catalog answers incompletely; nil before one.
	fullTree groupTree
	// needSchedules, lastSchedules and fullSchedules are the same for the
	// catalog's Schedules, which activeDuring reads.
	needSchedules bool
	lastSchedules string
	fullSchedules scheduleSet
	fullSchedKey  string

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
	l.logNew(old, probs)
	l.snap.Store(&snapshot{set: old.set, problems: probs, loadedAt: old.loadedAt})
}

// logNew logs probs unless they are the ones already published: a problem that
// persists across polls is logged once, not on every poll.
func (l *loader) logNew(old *snapshot, probs []Problem) {
	if slices.Equal(probs, old.problems) {
		return
	}
	for _, p := range probs {
		slog.Warn("policy load problem", "source", p.Source, "line", p.Line, "message", p.Message)
	}
}

// groups fetches the group hierarchy. When it is unavailable the tree is nil,
// the problem says what that means, and key names the error so a persisting
// failure does not count as a change. An incomplete catalog answer may lack
// groups and childOf relations, so it never replaces a complete one: the last
// complete hierarchy stays, with a problem saying so, and before one the
// hierarchy is unavailable.
func (l *loader) groups(ctx context.Context) (tree groupTree, probs []Problem, key string) {
	err := errors.New("no catalog.v1 client (KIGUMI_CORE unset)")
	complete := false
	if l.core != nil {
		tree, complete, err = l.core.groupTree(ctx)
	}
	if err == nil && !complete {
		if l.fullTree != nil {
			msg := "the catalog has not read every source again yet; keeping the last complete group hierarchy"
			return l.fullTree, []Problem{{Source: groupsSource, Message: msg}}, "incomplete: " + l.fullTree.hash()
		}
		tree, err = nil, errors.New("the catalog has not read every source yet")
	}
	if err == nil {
		l.fullTree = tree
	}
	if err != nil {
		msg := "group hierarchy unavailable; inheritDepth is ignored, ownerDepth counts only owners that are the caller or their own groups, and deny rules with an inheritDepth match every group member: " + err.Error()
		return nil, []Problem{{Source: groupsSource, Message: msg}}, "error: " + msg
	}
	return tree, nil, tree.hash()
}

// schedules fetches the catalog's Schedules, as groups fetches the
// hierarchy: an incomplete answer keeps the last complete one, and when they
// are unavailable the set is nil, so activeDuring errors and the problem
// says what that means.
func (l *loader) schedules(ctx context.Context) (set scheduleSet, probs []Problem, key string) {
	err := errors.New("no catalog.v1 client (KIGUMI_CORE unset)")
	complete := false
	if l.core != nil {
		set, key, complete, err = l.core.schedules(ctx)
	}
	if err == nil && !complete {
		if l.fullSchedules != nil {
			msg := "the catalog has not read every source again yet; keeping the Schedules last read"
			return l.fullSchedules, []Problem{{Source: schedulesSource, Message: msg}}, "incomplete: " + l.fullSchedKey
		}
		set, err = nil, errors.New("the catalog has not read every source yet")
	}
	if err == nil {
		l.fullSchedules, l.fullSchedKey = set, key
	}
	if err != nil {
		msg := "Schedules unavailable; activeDuring is an error, so deny rules that call it deny and allow rules that call it grant nothing: " + err.Error()
		return nil, []Problem{{Source: schedulesSource, Message: msg}}, "error: " + msg
	}
	return set, nil, key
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
		var complete bool
		var err error
		catEntities, complete, fp, err = l.catalog.fetch(ctx)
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
		if !complete {
			// Policies of a source the catalog has not read yet are missing,
			// deny rules among them: an incomplete answer never replaces the
			// active set, and before a complete one there is none, so
			// decisions answer 503 as before any first load.
			l.scanned, l.lastScan = false, nil // retry on the next poll
			msg := "the catalog has not read every source again yet; keeping the policies last loaded"
			if l.load().set == nil {
				msg = "the catalog has not read every source yet; policies are not loaded until it has"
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
	// The group hierarchy is fetched only while some binding or rule has an
	// inheritDepth or reads ownerDepth. Unlike the documents, an unavailable hierarchy does not
	// reject the reload: the set falls back to direct membership and says so.
	var tree groupTree
	var groupProbs []Problem
	groupKey, fetchedGroups := "", false
	fetchGroups := func() bool {
		fetchedGroups = true
		tree, groupProbs, groupKey = l.groups(ctx)
		return ctx.Err() == nil
	}
	if l.needGroups {
		if !fetchGroups() {
			return false // superseded
		}
		changed = changed || groupKey != l.lastGroups
	}
	var scheds scheduleSet
	var schedProbs []Problem
	schedKey, fetchedScheds := "", false
	fetchScheds := func() bool {
		fetchedScheds = true
		scheds, schedProbs, schedKey = l.schedules(ctx)
		return ctx.Err() == nil
	}
	if l.needSchedules {
		if !fetchScheds() {
			return false // superseded
		}
		changed = changed || schedKey != l.lastSchedules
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
	// While the documents are rejected the active set keeps the hierarchy it
	// was built with, as it keeps everything else.
	l.needGroups = set.needsGroups()
	if l.needGroups && !fetchedGroups && !fetchGroups() {
		return false // superseded
	}
	if !l.needGroups {
		tree, groupProbs, groupKey = nil, nil, "" // fetched for the previous set only
	}
	l.lastGroups = groupKey
	l.needSchedules = set.needsSchedules()
	if l.needSchedules && !fetchedScheds && !fetchScheds() {
		return false // superseded
	}
	if !l.needSchedules {
		scheds, schedProbs, schedKey = nil, nil, ""
	}
	l.lastSchedules = schedKey
	// Problems of what the catalog has now do not reject the documents.
	soft := append(groupProbs, schedProbs...)
	if len(probs) > 0 {
		probs = append(probs, soft...)
		sortProblems(probs)
		l.fail(probs)
		return true
	}
	probs = append(soft, set.useSchedules(scheds)...)
	sortProblems(probs)
	set.expandInherited(tree)
	old := l.load()
	l.logNew(old, probs)
	l.snap.Store(&snapshot{set: set, problems: probs, loadedAt: time.Now()})
	slog.Info("policies loaded", "documents", len(docs))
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
