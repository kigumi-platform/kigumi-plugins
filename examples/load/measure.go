package main

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"iter"
	"maps"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// samples are how long requests took.
type samples struct {
	mu     sync.Mutex
	took   []time.Duration
	failed int
	why    map[string]int
}

func (s *samples) add(d time.Duration, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.took = append(s.took, d)
	if err != nil {
		s.failed++
		if s.why == nil {
			s.why = map[string]int{}
		}
		s.why[err.Error()]++
	}
}

// percentile answers how long all but the slowest took: p of 0.95 is 95 of
// 100. took must be sorted.
func percentile(took []time.Duration, p float64) time.Duration {
	if len(took) == 0 {
		return 0
	}
	return took[min(len(took)-1, max(0, int(math.Ceil(p*float64(len(took))))-1))]
}

// scrape reads metrics, summed over the labels that by leaves out: the key is
// the metric's name, and by's value after a space.
func scrape(url string, by map[string]string) (map[string]float64, error) {
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Get(url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return parseMetrics(resp.Body, by)
}

func parseMetrics(r io.Reader, by map[string]string) (map[string]float64, error) {
	out := map[string]float64{}
	sc := bufio.NewScanner(r)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if line == "" || line[0] == '#' {
			continue
		}
		name, labels, rest := line, "", ""
		if i := strings.IndexByte(line, '{'); i >= 0 {
			j := strings.LastIndexByte(line, '}')
			if j < i {
				continue
			}
			name, labels, rest = line[:i], line[i+1:j], line[j+1:]
		} else if i := strings.IndexByte(line, ' '); i >= 0 {
			name, rest = line[:i], line[i:]
		}
		label, wanted := by[name]
		f := strings.Fields(rest)
		if !wanted || len(f) == 0 {
			continue
		}
		v, err := strconv.ParseFloat(f[0], 64)
		if err != nil {
			continue
		}
		if label != "" {
			_, after, _ := strings.Cut(","+labels, ","+label+`="`)
			value, _, _ := strings.Cut(after, `"`)
			name += " " + value
		}
		out[name] += v
	}
	return out, sc.Err()
}

func (s *samples) reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.took, s.failed, s.why = nil, 0, nil
}

func (s *samples) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.took)
}

func (s *samples) failures() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.failed
}

func (s *samples) reasons() map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return maps.Clone(s.why)
}

func (s *samples) at(p float64) time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return percentile(sorted(s.took), p)
}

// memory follows the most each process took.
type memory struct {
	mu        sync.Mutex
	now, most map[string]float64
}

func (m *memory) follow(ctx context.Context, cores []int) {
	for ctx.Err() == nil {
		m.saw(resident(cores))
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
}

func (m *memory) saw(v map[string]float64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.most == nil {
		m.most = map[string]float64{}
	}
	m.now = v
	for k, b := range v {
		m.most[k] = max(m.most[k], b)
	}
}

// read answers each process's memory now and at most.
func (m *memory) read() (now, most map[string]float64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return maps.Clone(m.now), maps.Clone(m.most)
}

// Core and the plugins it started, by name, as Linux counts them: other
// systems have no /proc, and answer nothing. With several replicas, a name
// stands for all of them together.

// resident is the memory each takes, in bytes.
func resident(cores []int) map[string]float64 {
	page := float64(os.Getpagesize())
	return processes(cores, func(stat []string) float64 { return number(stat[21]) * page })
}

// cpu is the CPU time each has used, in seconds.
func cpu(cores []int) map[string]float64 {
	const perSecond = 100 // clock ticks, on every Linux Go runs on
	return processes(cores, func(stat []string) float64 { return (number(stat[11]) + number(stat[12])) / perSecond })
}

func number(s string) float64 {
	v, _ := strconv.ParseFloat(s, 64)
	return v
}

// processes calls f with what /proc/<pid>/stat has after the name: the state
// first, the parent second.
func processes(cores []int, f func(stat []string) float64) map[string]float64 {
	out := map[string]float64{}
	dirs, _ := os.ReadDir("/proc")
	for _, d := range dirs {
		pid, err := strconv.Atoi(d.Name())
		if err != nil {
			continue
		}
		b, err := os.ReadFile("/proc/" + d.Name() + "/stat")
		if err != nil {
			continue
		}
		_, rest, _ := strings.Cut(string(b[bytes.LastIndexByte(b, ')')+1:]), " ")
		stat := strings.Fields(rest)
		if len(stat) < 22 {
			continue
		}
		core := slices.Contains(cores, pid)
		if parent, _ := strconv.Atoi(stat[1]); !core && !slices.Contains(cores, parent) {
			continue
		}
		name := "core"
		if !core {
			line, _ := os.ReadFile("/proc/" + d.Name() + "/cmdline")
			arg, _, _ := strings.Cut(string(line), "\x00")
			if name = filepath.Base(arg); name == "load" {
				name = pluginName
			}
		}
		out[name] += f(stat)
	}
	return out
}

// available is this machine's memory free for programs, in bytes; false when
// it can't be told.
func available() (int64, bool) {
	b, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, false
	}
	for l := range strings.Lines(string(b)) {
		if f := strings.Fields(l); len(f) > 1 && f[0] == "MemAvailable:" {
			n, err := strconv.ParseInt(f[1], 10, 64)
			return n << 10, err == nil
		}
	}
	return 0, false
}

func sorted(d []time.Duration) []time.Duration {
	d = slices.Clone(d)
	slices.Sort(d)
	return d
}

// chunks yields items, at most n at a time.
func chunks[T any](items []T, n int) iter.Seq[[]T] { return slices.Chunk(items, n) }
