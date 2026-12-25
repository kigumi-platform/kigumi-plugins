// Package guide reads the fenced examples of the pickers guide (Pages) for the
// tests that run them. Each yaml, json, html, js or go block follows a marker
// line, <!-- test: <directory> [<what>] -->, naming the directory whose tests
// read it and, as that directory's tests say, what for. Each of those tests
// reads every block with its directory, so a block no test reads has no
// marker, and Unmarked says so. ui-shell, another module, has its own copy of
// the few lines that read the blocks.
package guide

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Pages are the pages of the pickers guide, in guides/.
var Pages = []string{"pickers.md", "workflow-fields.md", "writing-pickers.md"}

// Block is a fenced example.
type Block struct {
	File string // the page it is in
	Dir  string // the directory whose tests read it, such as sdk/go/picker
	Arg  string // what the marker says it is, "" when it says nothing
	Lang string // yaml, json, html, js or go
	Text string // the code, without its fences
	Line int    // where its opening fence is, from 1
}

var (
	markerRE = regexp.MustCompile(`^<!-- test: (\S+)(?: (.+?))? -->$`)
	// langs are the fenced languages every test must read.
	langs = map[string]bool{"yaml": true, "json": true, "html": true, "js": true, "go": true}
)

// ReadAll gives the blocks of every page of the guide, whose folder is dir.
func ReadAll(dir string) ([]Block, error) {
	var out []Block
	for _, p := range Pages {
		bs, err := Read(filepath.Join(dir, p))
		if err != nil {
			return nil, err
		}
		out = append(out, bs...)
	}
	return out, nil
}

// Read gives the blocks of the markdown file at path in order, those of the
// languages tests must read. A block without a marker has no Dir.
func Read(path string) ([]Block, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out []Block
	lines := strings.Split(string(b), "\n")
	for i := 0; i < len(lines); i++ {
		lang, ok := strings.CutPrefix(lines[i], "```")
		if !ok {
			continue
		}
		start := i
		var code []string
		for i++; i < len(lines) && lines[i] != "```"; i++ {
			code = append(code, lines[i])
		}
		if i == len(lines) {
			return nil, fmt.Errorf("%s:%d: a fence is never closed", path, start+1)
		}
		if !langs[lang] {
			continue
		}
		blk := Block{File: filepath.Base(path), Lang: lang, Text: strings.Join(code, "\n") + "\n", Line: start + 1}
		if start > 0 {
			if m := markerRE.FindStringSubmatch(lines[start-1]); m != nil {
				blk.Dir, blk.Arg = m[1], m[2]
			}
		}
		out = append(out, blk)
	}
	return out, nil
}

// For gives the blocks marked for dir.
func For(blocks []Block, dir string) []Block {
	var out []Block
	for _, b := range blocks {
		if b.Dir == dir {
			out = append(out, b)
		}
	}
	return out
}

// Unmarked lists the blocks that have no marker, as file:line.
func Unmarked(blocks []Block) []string {
	var out []string
	for _, b := range blocks {
		if b.Dir == "" {
			out = append(out, fmt.Sprintf("%s:%d (%s)", b.File, b.Line, b.Lang))
		}
	}
	return out
}
