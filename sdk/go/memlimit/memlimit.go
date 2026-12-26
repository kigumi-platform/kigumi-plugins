// Package memlimit has the Go runtime keep to the memory limit of the
// container or service the process runs in (its cgroup). Go does not look
// at it by itself: it lets the heap double between collections, and the
// kernel may end a process whose data would have fit.
package memlimit

import (
	"math"
	"os"
	"path"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
)

// share is the part of the limit Go may take; the rest is for what it does
// not count, such as SQLite's memory and the program itself.
const share = 0.9

// Follow sets Go's memory limit from the cgroup's, unless GOMEMLIMIT is
// set, and answers it; 0 when there is none. The limit is a soft one: near
// it, Go collects more often. It does not refuse memory, so data that does
// not fit still does not.
func Follow() int64 {
	if os.Getenv("GOMEMLIMIT") != "" {
		return 0
	}
	n := limit("/")
	if n == 0 {
		return 0
	}
	n = int64(float64(n) * share)
	debug.SetMemoryLimit(n)
	return n
}

// limit is the lowest memory limit of the process's cgroup and those above
// it, 0 for none. root is / but in tests.
func limit(root string) int64 {
	b, err := os.ReadFile(filepath.Join(root, "proc/self/cgroup"))
	if err != nil {
		return 0
	}
	low := int64(math.MaxInt64)
	look := func(dir, group, file string) {
		// A container may see its group's path on the host but only its own
		// files, at the top: every folder on the way that is there counts.
		for g := path.Clean("/" + group); ; g = path.Dir(g) {
			if v, err := os.ReadFile(filepath.Join(root, dir, g, file)); err == nil {
				if n, err := strconv.ParseInt(strings.TrimSpace(string(v)), 10, 64); err == nil && n > 0 {
					low = min(low, n)
				}
			}
			if g == "/" {
				return
			}
		}
	}
	for line := range strings.Lines(string(b)) {
		f := strings.SplitN(strings.TrimSpace(line), ":", 3)
		if len(f) != 3 {
			continue
		}
		switch {
		case f[0] == "0" && f[1] == "":
			look("sys/fs/cgroup", f[2], "memory.max")
		case strings.Contains(","+f[1]+",", ",memory,"):
			look("sys/fs/cgroup/memory", f[2], "memory.limit_in_bytes")
		}
	}
	if low >= 1<<60 { // cgroup v1 writes no limit as a very high one
		return 0
	}
	return low
}
