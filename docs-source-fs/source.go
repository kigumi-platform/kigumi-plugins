package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/editurl"
)

const (
	maxFileBytes = 8 << 20 // files over this are not served
	maxFiles     = 10000   // a tree lists at most this many files
)

var (
	defaultInclude = []string{"**/*.md", "**/*.png", "**/*.jpg", "**/*.jpeg", "**/*.gif", "**/*.svg", "**/*.webp", "**/mkdocs.yml", "**/mkdocs.yaml"}
	defaultExclude = []string{"**/.env*", "**/*.pem", "**/*.key"}
	rootNameRE     = regexp.MustCompile(`^[a-z0-9]([a-z0-9._-]{0,62}[a-z0-9])?$`)
)

// root is a folder the admin names; Documentation entities point into it as
// fs:<name>/<folder>.
type root struct {
	Path    string
	Exclude []string         // added to the config's exclude
	Edit    *editurl.Pattern // where its files are edited; nil when nowhere
}

// srcError is an answer other than 200, as the contract names it.
type srcError struct {
	status    int
	code, msg string
}

func (e *srcError) Error() string { return e.msg }

func badSource(msg string) error { return &srcError{http.StatusBadRequest, "bad_source", msg} }

// folder is a resolved source: the Documentation's folder inside a root.
type folder struct {
	root *root
	sub  string // slash-separated, relative to the root; "" is the root itself
	dir  string // the folder, symlinks resolved
}

// resolve turns a spec.source into its folder, refusing anything outside the
// roots the admin named.
func (c *config) resolve(source string) (*folder, error) {
	rest, ok := strings.CutPrefix(source, "fs:")
	if !ok {
		return nil, badSource("not an fs source: want fs:<root>/<folder>")
	}
	name, sub, _ := strings.Cut(rest, "/")
	if !rootNameRE.MatchString(name) {
		return nil, badSource("want fs:<root>/<folder>, where <root> is a folder name the admin configured")
	}
	if sub != "" && !cleanRel(sub) {
		return nil, badSource("the folder must be a plain relative path, without .., empty or hidden parts")
	}
	r := c.Roots[name]
	if r == nil {
		return nil, &srcError{http.StatusForbidden, "source_not_allowed", "no root named " + name}
	}
	top, err := filepath.EvalSymlinks(r.Path)
	if err != nil {
		return nil, &srcError{http.StatusNotFound, "source_not_found", "root " + name + " cannot be read"}
	}
	dir, err := filepath.EvalSymlinks(filepath.Join(r.Path, filepath.FromSlash(sub)))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, &srcError{http.StatusNotFound, "source_not_found", "no folder " + sub + " in root " + name}
	}
	if err != nil {
		return nil, &srcError{http.StatusNotFound, "source_not_found", "folder " + sub + " in root " + name + " cannot be read"}
	}
	if !within(top, dir) {
		return nil, &srcError{http.StatusForbidden, "source_not_allowed", "folder " + sub + " leaves root " + name}
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return nil, &srcError{http.StatusNotFound, "source_not_found", sub + " in root " + name + " is not a folder"}
	}
	return &folder{root: r, sub: sub, dir: dir}, nil
}

// cleanRel reports whether p is a plain relative path: clean, no "..", no
// empty or hidden segments.
func cleanRel(p string) bool {
	if p == "" || strings.HasPrefix(p, "/") || strings.Contains(p, "\\") || path.Clean(p) != p {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." || strings.HasPrefix(seg, ".") {
			return false
		}
	}
	return true
}

// within reports whether path is dir or under it; both are resolved paths.
func within(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// admits reports whether the patterns let a file through. rel is relative to
// the Documentation's folder; patterns match the path relative to the root,
// as the admin sees it.
func (c *config) admits(f *folder, rel string) bool {
	full := rel
	if f.sub != "" {
		full = f.sub + "/" + rel
	}
	for _, pat := range slices.Concat(c.Exclude, f.root.Exclude) {
		if matchGlob(pat, full) {
			return false
		}
	}
	for _, pat := range c.Include {
		if matchGlob(pat, full) {
			return true
		}
	}
	return false
}

// excludesAll reports whether an exclude pattern such as "data/**" or
// "**/node_modules/**" excludes every path under the folder rel in f, so a
// tree need not walk it: a large one excluded, such as a build's output,
// otherwise costs each tree a walk of all of it.
func (c *config) excludesAll(f *folder, rel string) bool {
	full := rel
	if f.sub != "" {
		full = f.sub + "/" + rel
	}
	for _, pat := range slices.Concat(c.Exclude, f.root.Exclude) {
		// pat is <prefix>/** and its prefix matches the folder or one it
		// is in, so it matches whatever is under the folder too.
		if (pat == "**" || strings.HasSuffix(pat, "/**")) && matchGlob(pat, full) {
			return true
		}
	}
	return false
}

// editURL is where f's files are edited, as the contract's pattern: {path}
// relative to f. Empty when its root has no editUrl.
func (f *folder) editURL() string {
	if f.root.Edit == nil {
		return ""
	}
	prefix := ""
	if f.sub != "" {
		prefix = f.sub + "/"
	}
	return f.root.Edit.Bind(prefix, nil)
}

// file is one file a tree lists.
type file struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
	mod  int64  // modification time, for the revision
}

// tree lists the files the source serves in f, sorted by path, and a
// revision that changes whenever any of them does.
func (c *config) tree(f *folder) (files []file, revision string, truncated bool, err error) {
	err = filepath.WalkDir(f.dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == f.dir {
				return err
			}
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if p == f.dir {
			return nil
		}
		if strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		rel, _ := filepath.Rel(f.dir, p)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if c.excludesAll(f, rel) {
				return fs.SkipDir
			}
			return nil
		}
		if !c.admits(f, rel) {
			return nil
		}
		if st, ok := servable(f.dir, p); ok {
			files = append(files, file{Path: rel, Size: st.Size(), mod: st.ModTime().UnixNano()})
		}
		return nil
	})
	if err != nil {
		return nil, "", false, err
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	if len(files) > maxFiles {
		files, truncated = files[:maxFiles], true
	}
	h := sha256.New()
	for _, fl := range files {
		fmt.Fprintf(h, "%s\x00%d\x00%d\n", fl.Path, fl.Size, fl.mod)
	}
	return files, hex.EncodeToString(h.Sum(nil)[:16]), truncated, nil
}

// servable reports whether p, a file under dir, may be served: a regular
// file of at most maxFileBytes that, through any symlink, stays under dir.
func servable(dir, p string) (fs.FileInfo, bool) {
	real, err := filepath.EvalSymlinks(p)
	if err != nil || !within(dir, real) {
		return nil, false
	}
	st, err := os.Stat(real)
	if err != nil || !st.Mode().IsRegular() || st.Size() > maxFileBytes {
		return nil, false
	}
	return st, true
}

// lookup finds the file at rel in f, if the source serves it: everything a
// tree would list, and nothing else. Folders on the way must be real
// folders, since a tree does not follow folder symlinks.
func (c *config) lookup(f *folder, rel string) (string, fs.FileInfo, error) {
	if !cleanRel(rel) {
		return "", nil, &srcError{http.StatusBadRequest, "bad_path", "the path must be a plain relative path, without .., empty or hidden parts"}
	}
	notFound := &srcError{http.StatusNotFound, "not_found", "no such file"}
	if !c.admits(f, rel) {
		return "", nil, notFound
	}
	segs := strings.Split(rel, "/")
	p := f.dir
	for _, seg := range segs[:len(segs)-1] {
		p = filepath.Join(p, seg)
		if st, err := os.Lstat(p); err != nil || !st.IsDir() {
			return "", nil, notFound
		}
	}
	p = filepath.Join(p, segs[len(segs)-1])
	st, ok := servable(f.dir, p)
	if !ok {
		return "", nil, notFound
	}
	return p, st, nil
}

// fileETag changes whenever the file's content would.
func fileETag(rel string, st fs.FileInfo) string {
	sum := sha256.Sum256([]byte(rel + "\x00" + strconv.FormatInt(st.Size(), 10) + "\x00" + strconv.FormatInt(st.ModTime().UnixNano(), 10)))
	return `"` + hex.EncodeToString(sum[:16]) + `"`
}
