package main

import (
	"crypto/sha256"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// A company has about the size asked for, and is the same each time.
func TestCompany(t *testing.T) {
	sum := func(size int) ([32]byte, *company) {
		dir := t.TempDir()
		c, err := makeCompany(dir, size)
		if err != nil {
			t.Fatal(err)
		}
		h := sha256.New()
		filepath.WalkDir(dir, func(path string, d fs.DirEntry, _ error) error {
			if !d.IsDir() {
				b, _ := os.ReadFile(path)
				h.Write([]byte(path[len(dir):]))
				h.Write(b)
			}
			return nil
		})
		return [32]byte(h.Sum(nil)), c
	}
	for _, size := range []int{1000, 10000} {
		a, c := sum(size)
		b, _ := sum(size)
		if a != b {
			t.Errorf("%d: another company the second time", size)
		}
		if n := int(c.entries); n < size*9/10 || n > size*12/10 {
			t.Errorf("%d: %d entities", size, n)
		}
		for _, tm := range c.teams {
			if len(tm.members) == 0 || len(tm.owns) == 0 {
				t.Errorf("%d: %s has %d members and owns %d", size, tm.name, len(tm.members), len(tm.owns))
			}
		}
		t.Logf("%d: %d entities in %d files, %d KB: %v", size, c.entries, c.files, c.bytes>>10, c.counts)
	}
}
