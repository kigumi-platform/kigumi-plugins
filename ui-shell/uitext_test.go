package main

import (
	"go/scanner"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// uiTextBanned are phrases that read like a machine, not a product: tools
// that "say" or "answer", hedges, and stilted "cannot be shown". AGENTS.md
// names this test; the fix is plain words, such as "Couldn't load X".
var uiTextBanned = regexp.MustCompile(`(?i)as far as (it|any|the)|says anything|cannot be (shown|asked|drawn|told)|could not be (shown|loaded|listed|saved)|\byou may not\b|did not answer|could not answer|the newest are|that did not work|the server answered|there is nothing at|there is no such|is not allowed to view`)

// Every page file, and every string in the plugins' Go code (tests aside),
// keeps clear of uiTextBanned. Comments are left out: they are for us.
func TestUIText(t *testing.T) {
	pages, gos := 0, 0
	err := filepath.WalkDir("..", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel := filepath.ToSlash(strings.TrimPrefix(p, "../"))
		if d.IsDir() {
			switch d.Name() {
			case ".git", ".worktrees", "node_modules", "vendor", "scalar", "data", "bin":
				return filepath.SkipDir
			}
			return nil
		}
		ext := filepath.Ext(p)
		switch {
		case ext == ".go" && !strings.HasSuffix(p, "_test.go"):
			gos++
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			for _, s := range goStrings(b) {
				if m := uiTextBanned.FindString(s); m != "" {
					t.Errorf("%s: %q in %q: write it the way a product would (see AGENTS.md)", rel, m, s)
				}
			}
		case ext == ".js" || ext == ".html":
			dir := filepath.Base(filepath.Dir(p))
			if dir != "web" && dir != "templates" && dir != "assets" && filepath.Base(filepath.Dir(filepath.Dir(p))) != "web" {
				return nil
			}
			pages++
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			for i, line := range strings.Split(string(b), "\n") {
				if trimmed := strings.TrimSpace(line); strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "*") {
					continue
				}
				if m := uiTextBanned.FindString(line); m != "" {
					t.Errorf("%s:%d: %q: write it the way a product would (see AGENTS.md)", rel, i+1, m)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if pages < 40 || gos < 200 {
		t.Errorf("only %d page files and %d Go files read", pages, gos)
	}
}

// goStrings are the string literals in Go source, comments left out.
func goStrings(src []byte) []string {
	var s scanner.Scanner
	fset := token.NewFileSet()
	s.Init(fset.AddFile("", fset.Base(), len(src)), src, nil, 0)
	var out []string
	for {
		_, tok, lit := s.Scan()
		if tok == token.EOF {
			return out
		}
		if tok == token.STRING {
			out = append(out, lit)
		}
	}
}

// The guard bites: each kind of phrase it is for is caught, and plain copy
// is not.
func TestUITextBanned(t *testing.T) {
	for _, s := range []string{"No deploy tool says anything of this entity.", "You may not see it.", "The audit trail cannot be shown (x).", "Dagu did not answer", "That did not work (HTTP 500)", "There is nothing at this address.", "as far as it knows"} {
		if !uiTextBanned.MatchString(s) {
			t.Errorf("%q is not caught", s)
		}
	}
	for _, s := range []string{"No deployments yet.", "Couldn't load runs: timeout. Try again.", "You don't have permission to make API tokens.", "Page not found."} {
		if uiTextBanned.MatchString(s) {
			t.Errorf("%q is caught", s)
		}
	}
	if got := goStrings([]byte("package x\n// \"you may not\" in a comment\nvar a = `raw` + \"b\"\n")); len(got) != 2 {
		t.Errorf("goStrings = %q", got)
	}
}
