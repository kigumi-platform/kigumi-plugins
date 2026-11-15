// The file walking and YAML reading here are a copy of catalog-source-fs/load.go
// (plugins share no code); keep the two in step.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

// Problem is something under root that could not be read.
type Problem struct {
	Location string `json:"location"`
	Line     int    `json:"line"`
	Message  string `json:"message"`
}

// Document is one YAML document, parsed to a JSON-compatible value.
type Document struct {
	Location string `json:"location"`
	Line     int    `json:"line"`
	EditURL  string `json:"editUrl,omitempty"`
	// When the file was created and last changed, and by whom, from its
	// commits; left out without history.
	CreatedAt string          `json:"createdAt,omitempty"`
	CreatedBy string          `json:"createdBy,omitempty"`
	UpdatedAt string          `json:"updatedAt,omitempty"`
	UpdatedBy string          `json:"updatedBy,omitempty"`
	Document  json.RawMessage `json:"document"`
}

// fileInfo identifies a matched file and its state, used to detect changes.
type fileInfo struct {
	rel  string // slash-separated, relative to root
	size int64
	mod  time.Time
}

type scanResult struct {
	files    []fileInfo // sorted by rel
	problems []Problem
}

// matchGlob matches a slash-separated name against pattern. "**" as a whole
// segment matches zero or more directories; other segments follow path.Match.
func matchGlob(pattern, name string) bool {
	return matchSegs(strings.Split(pattern, "/"), strings.Split(name, "/"))
}

func matchSegs(pat, name []string) bool {
	if len(pat) == 0 {
		return len(name) == 0
	}
	if pat[0] == "**" {
		for i := 0; i <= len(name); i++ {
			if matchSegs(pat[1:], name[i:]) {
				return true
			}
		}
		return false
	}
	if len(name) == 0 {
		return false
	}
	if ok, _ := path.Match(pat[0], name[0]); !ok {
		return false
	}
	return matchSegs(pat[1:], name[1:])
}

// validateGlob reports a malformed pattern.
func validateGlob(pattern string) error {
	for _, seg := range strings.Split(pattern, "/") {
		if seg == "**" {
			continue
		}
		if _, err := path.Match(seg, ""); err != nil {
			return fmt.Errorf("invalid glob %q: %w", pattern, err)
		}
	}
	return nil
}

// scanFiles lists the files under root matching any include pattern and no
// exclude pattern, skipping hidden directories. The error is non-nil only when
// root itself is unusable.
func scanFiles(root string, include, exclude []string) (scanResult, error) {
	st, err := os.Stat(root)
	if err != nil {
		return scanResult{}, err
	}
	if !st.IsDir() {
		return scanResult{}, fmt.Errorf("%s: not a directory", root)
	}
	// Files are read through symlinks only when they stay under root: the
	// repository's contents are not the admin's to trust.
	top, err := filepath.EvalSymlinks(root)
	if err != nil {
		return scanResult{}, err
	}
	var res scanResult
	// Walk the resolved folder: WalkDir does not descend into a root that is
	// itself a symlink.
	walkErr := filepath.WalkDir(top, func(p string, d fs.DirEntry, err error) error {
		rel, _ := filepath.Rel(top, p)
		rel = filepath.ToSlash(rel)
		if err != nil {
			if p == top {
				return err
			}
			res.problems = append(res.problems, Problem{Location: rel, Message: "cannot read: " + err.Error()})
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			if p != top && strings.HasPrefix(d.Name(), ".") {
				return fs.SkipDir
			}
			return nil
		}
		for _, pat := range exclude {
			if matchGlob(pat, rel) {
				return nil
			}
		}
		for _, pat := range include {
			if matchGlob(pat, rel) {
				info, err := os.Stat(p) // follows symlinks
				if err != nil || !info.Mode().IsRegular() {
					return nil
				}
				if real, err := filepath.EvalSymlinks(p); err != nil || !within(top, real) {
					res.problems = append(res.problems, Problem{Location: rel, Message: "skipped: a symlink to a file outside the folder read"})
					return nil
				}
				res.files = append(res.files, fileInfo{rel: rel, size: info.Size(), mod: info.ModTime()})
				break
			}
		}
		return nil
	})
	if walkErr != nil {
		return scanResult{}, walkErr
	}
	sort.Slice(res.files, func(i, j int) bool { return res.files[i].rel < res.files[j].rel })
	return res, nil
}

var yamlLineRE = regexp.MustCompile(`line (\d+)`)

// parseDocuments decodes every YAML document in data, in order. Empty
// documents are skipped; what cannot be read becomes a problem.
func parseDocuments(rel string, data []byte) ([]Document, []Problem) {
	var docs []Document
	var probs []Problem
	dec := yaml.NewDecoder(bytes.NewReader(data))
	for {
		var n yaml.Node
		err := dec.Decode(&n)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			line := 0
			if m := yamlLineRE.FindStringSubmatch(err.Error()); m != nil {
				line, _ = strconv.Atoi(m[1])
			}
			probs = append(probs, Problem{rel, line, "invalid YAML: " + strings.TrimPrefix(err.Error(), "yaml: ")})
			break // the decoder cannot resync after a syntax error
		}
		if n.Kind != yaml.DocumentNode || len(n.Content) == 0 {
			continue
		}
		doc := n.Content[0]
		if doc.Kind == yaml.ScalarNode && doc.Tag == "!!null" {
			continue // empty document
		}
		catalogspec.KeepTimestamps(doc) // a date stays the text written
		var v any
		if err := doc.Decode(&v); err != nil {
			probs = append(probs, Problem{rel, doc.Line, "invalid YAML: " + strings.TrimPrefix(err.Error(), "yaml: ")})
			continue
		}
		raw, err := json.Marshal(sanitize(v))
		if err != nil {
			probs = append(probs, Problem{rel, doc.Line, "cannot convert to JSON: " + err.Error()})
			continue
		}
		docs = append(docs, Document{Location: rel, Line: doc.Line, Document: raw})
	}
	return docs, probs
}

// readScanned reads the files of a scan, in path order.
func readScanned(root string, res scanResult) ([]Document, []Problem) {
	docs := []Document{}
	probs := append([]Problem{}, res.problems...)
	for _, f := range res.files {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(f.rel)))
		if err != nil {
			probs = append(probs, Problem{Location: f.rel, Message: "cannot read: " + err.Error()})
			continue
		}
		d, p := parseDocuments(f.rel, data)
		docs = append(docs, d...)
		probs = append(probs, p...)
	}
	return docs, probs
}

// rootError describes an unusable root for people.
func rootError(root string, err error) string {
	if errors.Is(err, fs.ErrNotExist) {
		return "root not found: " + root
	}
	return "cannot read root: " + err.Error()
}

// sanitize converts YAML-decoded values into JSON-encodable ones (maps with non-string keys).
func sanitize(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			x[k] = sanitize(val)
		}
		return x
	case map[any]any:
		m := make(map[string]any, len(x))
		for k, val := range x {
			m[fmt.Sprint(k)] = sanitize(val)
		}
		return m
	case []any:
		for i, val := range x {
			x[i] = sanitize(val)
		}
		return x
	}
	return v
}

// within reports whether path is dir or under it; both are resolved paths.
func within(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
