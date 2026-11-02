package main

import (
	"bytes"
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
)

// Problem is a file or entity that could not be loaded cleanly.
type Problem struct {
	Source  string `json:"source"`
	Line    int    `json:"line"`
	Message string `json:"message"`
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

// scanFiles lists the files under root matching any include pattern, skipping
// hidden directories. The error is non-nil only when root itself is unusable.
func scanFiles(root string, include []string) (scanResult, error) {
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
		if d.IsDir() {
			if p != root && strings.HasPrefix(d.Name(), ".") {
				return fs.SkipDir
			}
			return nil
		}
		for _, pat := range include {
			if matchGlob(pat, rel) {
				info, err := os.Stat(p) // follows symlinks
				if err != nil || !info.Mode().IsRegular() {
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

// parseDocuments decodes every YAML document in data. Documents that cannot be
// used become problems; the others are returned in order.
func parseDocuments(rel string, data []byte, extra []string) ([]*Entity, []Problem) {
	var ents []*Entity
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
		e, msgs := decodeEntity(doc, extra)
		for _, m := range msgs {
			probs = append(probs, Problem{rel, doc.Line, m})
		}
		if e != nil {
			e.Source, e.Line = rel, doc.Line
			ents = append(ents, e)
		}
	}
	return ents, probs
}

// loadAll scans root and builds a complete index from it.
func loadAll(root string, include, extra []string) *index {
	res, err := scanFiles(root, include)
	return loadScanned(root, res, err, extra)
}

// loadScanned builds an index from a scan result.
func loadScanned(root string, res scanResult, scanErr error, extra []string) *index {
	if scanErr != nil {
		msg := "cannot read root: " + scanErr.Error()
		if errors.Is(scanErr, fs.ErrNotExist) {
			msg = "root not found: " + root
		}
		return buildIndex(nil, []Problem{{Source: "", Line: 0, Message: msg}}, true)
	}
	var ents []*Entity
	probs := append([]Problem(nil), res.problems...)
	for _, f := range res.files {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(f.rel)))
		if err != nil {
			probs = append(probs, Problem{Source: f.rel, Message: "cannot read: " + err.Error()})
			continue
		}
		e, p := parseDocuments(f.rel, data, extra)
		ents = append(ents, e...)
		probs = append(probs, p...)
	}
	return buildIndex(ents, probs, false)
}

func itoa(n int) string { return strconv.Itoa(n) }
