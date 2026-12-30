package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"flag"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/sbom"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/software"
)

var update = flag.Bool("update", false, "write testdata/want.json")

// today is the day the test's dates are from.
const today = "2026-12-30"

func unzipped(t testing.TB, file string) []byte {
	t.Helper()
	f, err := os.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(z)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The dates are only read, so the tests can share them.
var sharedDates *dates
var readOnce sync.Once

func testDates(t testing.TB) *dates {
	t.Helper()
	readOnce.Do(func() {
		d, err := readDates(bytes.NewReader(unzipped(t, "testdata/dates.json.gz")))
		if err != nil {
			t.Fatal(err)
		}
		sharedDates = d
	})
	return sharedDates
}

func testMatcher(t testing.TB, rs *rules) *matcher {
	if rs == nil {
		rs = &rules{}
	}
	return newMatcher(testDates(t), rs, countConfig{Categories: defaultCounts})
}

const sboms = "../sdk/go/sbom/testdata/"

func contents(t testing.TB, name string) *software.Contents {
	t.Helper()
	doc, err := sbom.Read(unzipped(t, sboms+name+".json.gz"))
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	c := &software.Contents{OS: doc.OS, Software: doc.Software}
	c.Tidy()
	return c
}

// line is found software in a line, with how it stands on the test's day.
func (m *matcher) line(f found) string {
	p := m.product(f.Software)
	var rel *release
	if f.Release != "" {
		rel = releaseOf(p, f.Release)
	}
	s := supportOf(p, rel, f.Version, m.rules.by[f.Software], today, 90)
	out := f.Software + " " + f.Version + " (" + f.Release + "), " + f.Category + " from " + f.From + ": " + s.State + " " + s.Until
	if s.MoveTo != "" {
		out += ", move to " + s.MoveTo
	}
	if f.LeftOut != "" {
		out += "; left out: " + f.LeftOut
	}
	return out
}

// The files are called <image>-<tag>, then maybe the tool that read it.
var fixtureRE = regexp.MustCompile(`^([a-z-]+)-(v?[0-9].*?|community)(\.(syft|trivy)\..*)?\.json\.gz$`)

// What is found in real images, SBOM by SBOM, is what a person who looked
// would say. Look at each line before accepting a change to it.
func TestRealImages(t *testing.T) {
	m := testMatcher(t, nil)
	files, _ := filepath.Glob(sboms + "*.json.gz")
	if len(files) < 30 {
		t.Fatalf("%d SBOMs", len(files))
	}
	got := map[string][]string{}
	for _, f := range files {
		n := fixtureRE.FindStringSubmatch(filepath.Base(f))
		if n == nil {
			t.Fatalf("%s is no <image>-<tag>.json.gz", f)
		}
		name := strings.TrimSuffix(filepath.Base(f), ".json.gz")
		lines := []string{}
		for _, f := range m.judge(m.identify(contents(t, name)), "docker.io/library/"+n[1]+":"+n[2]) {
			lines = append(lines, m.line(f))
		}
		got[name] = lines
	}
	b, _ := json.MarshalIndent(got, "", "  ")
	b = append(b, '\n')
	if *update {
		if err := os.WriteFile("testdata/want.json", b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if want, err := os.ReadFile("testdata/want.json"); err != nil || !bytes.Equal(b, want) {
		t.Errorf("not as testdata/want.json has it (%v):\n%s", err, b)
	}
}

// Each of the plugin's own rules finds its example, and names software the
// public dates have.
func TestKnownRules(t *testing.T) {
	m := testMatcher(t, nil)
	find := func(what, want string, e example) {
		t.Helper()
		part := software.Part{Name: "x", Purl: e.Purl, Version: e.Version}
		if e.Path != "" {
			part.Locations = []string{e.Path}
		}
		got := m.judge(m.identify(&software.Contents{Software: []software.Part{part}}), "")
		if len(got) != 1 || got[0].Software != want || got[0].Release != e.Release || got[0].LeftOut != "" {
			t.Errorf("%s: found %+v, want %s %s", what, got, want, e.Release)
		}
	}
	for _, r := range known.Packages {
		find(r.Name, r.Software, r.Example)
		if r.Version != "" { // the distribution's own package follows its dates
			part := software.Part{Name: "x", Purl: r.Example.Purl, Version: "1.28.3-1ubuntu2"}
			if got := m.judge(m.identify(&software.Contents{Software: []software.Part{part}}), ""); len(got) != 0 {
				t.Errorf("%s: the distribution's own package is %+v", r.Name, got)
			}
		}
	}
	for _, r := range known.Programs {
		find(r.Package, r.Software, r.Example)
	}
	names := slices.Concat(known.Libraries, known.JDKs)
	for _, n := range known.OS {
		names = append(names, n)
	}
	for n := range known.Categories {
		names = append(names, n)
	}
	for _, n := range known.Images {
		names = append(names, n)
	}
	for _, n := range names {
		if p := m.d.byName[n]; p == nil || p.Name != n {
			t.Errorf("rules.yaml names %s, which has no public dates", n)
		}
	}
	for _, c := range known.Categories {
		if !slices.Contains(categories, c) {
			t.Errorf("rules.yaml has the category %s", c)
		}
	}
}
