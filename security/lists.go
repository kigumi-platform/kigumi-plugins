package main

import (
	"bufio"
	"bytes"
	"cmp"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The two public lists: which vulnerabilities are attacked (CISA's Known
// Exploited Vulnerabilities), and how likely each is to be (FIRST's EPSS).

const (
	listKEV  = "kev"
	listEPSS = "epss"

	publicKEV  = "https://www.cisa.gov/sites/default/files/feeds/known_exploited_vulnerabilities.json"
	publicEPSS = "https://epss.empiricalsecurity.com/epss_scores-current.csv.gz"

	// maxList is how large a list may be, unpacked.
	maxList = 32 << 20
)

var listNames = []string{listKEV, listEPSS}

// attacked is a vulnerability that is known to be attacked.
type attacked struct {
	Since string `json:"since"`         // the day it was added
	Due   string `json:"due,omitempty"` // the day US agencies must have fixed it
}

// scores are the EPSS scores, by CVE.
type scores struct {
	day   string
	ids   []uint64 // sorted
	score []float32
}

// cveNumber is a CVE as a number that sorts, 0 for what is none.
func cveNumber(id string) uint64 {
	year, n, ok := strings.Cut(strings.TrimPrefix(id, "CVE-"), "-")
	if !ok || len(id) < 13 || len(year) != 4 || len(n) > 10 || id[:4] != "CVE-" {
		return 0
	}
	y, err1 := strconv.ParseUint(year, 10, 16)
	v, err2 := strconv.ParseUint(n, 10, 40)
	if err1 != nil || err2 != nil {
		return 0
	}
	return y<<40 | v
}

func (s *scores) of(id string) (float32, bool) {
	n := cveNumber(id)
	if s == nil || n == 0 {
		return 0, false
	}
	i, ok := slices.BinarySearch(s.ids, n)
	if !ok {
		return 0, false
	}
	return s.score[i], true
}

// capped reads at most maxList, and fails on more instead of leaving out the
// rest.
type capped struct {
	r    io.Reader
	left int64
}

func (c *capped) Read(p []byte) (int, error) {
	if c.left <= 0 {
		return 0, fmt.Errorf("larger than %d MB", maxList>>20)
	}
	n, err := c.r.Read(p[:min(int64(len(p)), c.left)])
	c.left -= int64(n)
	return n, err
}

// unpacked is r, gunzipped when it is gzipped.
func unpacked(r io.Reader) (io.Reader, error) {
	b := bufio.NewReader(r)
	if head, err := b.Peek(2); err == nil && head[0] == 0x1f && head[1] == 0x8b {
		z, err := gzip.NewReader(b)
		if err != nil {
			return nil, err
		}
		return &capped{z, maxList}, nil
	}
	return &capped{b, maxList}, nil
}

func isDay(s string) bool {
	_, err := time.Parse(time.DateOnly, s)
	return err == nil
}

// readKEV reads the list as CISA publishes it.
func readKEV(r io.Reader) (map[string]attacked, error) {
	r, err := unpacked(r)
	if err != nil {
		return nil, err
	}
	var doc struct {
		Vulnerabilities []struct {
			ID    string `json:"cveID"`
			Added string `json:"dateAdded"`
			Due   string `json:"dueDate"`
		} `json:"vulnerabilities"`
	}
	if err := json.NewDecoder(r).Decode(&doc); err != nil {
		return nil, fmt.Errorf("not the list of known exploited vulnerabilities: %w", err)
	}
	out := make(map[string]attacked, len(doc.Vulnerabilities))
	for _, v := range doc.Vulnerabilities {
		if cveNumber(v.ID) == 0 || !isDay(v.Added) {
			continue
		}
		a := attacked{Since: v.Added}
		if isDay(v.Due) {
			a.Due = v.Due
		}
		out[v.ID] = a
	}
	if len(out) == 0 {
		return nil, errors.New("not the list of known exploited vulnerabilities: it has none")
	}
	return out, nil
}

// readEPSS reads the scores as FIRST publishes them: CSV with a comment that
// has the day, then cve,epss,percentile.
func readEPSS(r io.Reader) (*scores, error) {
	r, err := unpacked(r)
	if err != nil {
		return nil, err
	}
	type row struct {
		id    uint64
		score float32
	}
	var rows []row
	s := &scores{}
	in := bufio.NewScanner(r)
	in.Buffer(nil, 4096)
	for in.Scan() {
		line := in.Text()
		if strings.HasPrefix(line, "#") {
			if _, d, ok := strings.Cut(line, "score_date:"); ok && len(d) >= 10 && isDay(d[:10]) {
				s.day = d[:10]
			}
			continue
		}
		id, rest, _ := strings.Cut(line, ",")
		score, _, _ := strings.Cut(rest, ",")
		n := cveNumber(id)
		v, err := strconv.ParseFloat(score, 32)
		if n == 0 || err != nil || !(v >= 0 && v <= 1) {
			continue
		}
		rows = append(rows, row{n, float32(v)})
	}
	if err := in.Err(); err != nil {
		return nil, fmt.Errorf("not the list of EPSS scores: %w", err)
	}
	if len(rows) == 0 {
		return nil, errors.New("not the list of EPSS scores: it has none")
	}
	slices.SortFunc(rows, func(a, b row) int { return cmp.Compare(a.id, b.id) })
	rows = slices.CompactFunc(rows, func(a, b row) bool { return a.id == b.id })
	s.ids, s.score = make([]uint64, len(rows)), make([]float32, len(rows))
	for i, r := range rows {
		s.ids[i], s.score[i] = r.id, r.score
	}
	return s, nil
}

// lists are both, as they are used. One that is off or was never read is
// nil.
type lists struct {
	kev  map[string]attacked
	epss *scores
}

// attack is what the list has of the first of ids it knows.
func (l *lists) attack(ids ...string) (attacked, bool) {
	for _, id := range ids {
		if a, ok := l.kev[id]; ok {
			return a, true
		}
	}
	return attacked{}, false
}

// likely is the highest score of ids, -1 when none has one.
func (l *lists) likely(ids ...string) float32 {
	most := float32(-1)
	for _, id := range ids {
		if v, ok := l.epss.of(id); ok {
			most = max(most, v)
		}
	}
	return most
}

// takeList reads the list name from its source, and answers it as the database
// keeps it, and how many entries it has.
func takeList(name string, r io.Reader) (body []byte, entries int, err error) {
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	switch name {
	case listKEV:
		m, err := readKEV(r)
		if err != nil {
			return nil, 0, err
		}
		entries = len(m)
		err = json.NewEncoder(z).Encode(m) // sorted, so the same list is the same bytes
		if err != nil {
			return nil, 0, err
		}
	default:
		s, err := readEPSS(r)
		if err != nil {
			return nil, 0, err
		}
		entries = len(s.ids)
		w := bufio.NewWriter(z)
		fmt.Fprintf(w, "#score_date:%s\n", s.day)
		for i, id := range s.ids {
			fmt.Fprintf(w, "CVE-%04d-%04d,%s\n", id>>40, id&(1<<40-1), strconv.FormatFloat(float64(s.score[i]), 'g', -1, 32))
		}
		if err := w.Flush(); err != nil {
			return nil, 0, err
		}
	}
	if err := z.Close(); err != nil {
		return nil, 0, err
	}
	return b.Bytes(), entries, nil
}

// with puts the list name, as the database keeps it, in a copy of l.
func (l *lists) with(name string, body []byte) (*lists, error) {
	n := *l
	var err error
	switch {
	case name == listKEV && body == nil:
		n.kev = nil
	case name == listKEV:
		var z *gzip.Reader
		if z, err = gzip.NewReader(bytes.NewReader(body)); err == nil {
			n.kev = nil
			err = json.NewDecoder(io.LimitReader(z, maxList)).Decode(&n.kev)
		}
	case body == nil:
		n.epss = nil
	default:
		n.epss, err = readEPSS(bytes.NewReader(body))
	}
	return &n, err
}
