package main

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"strings"
	"testing"
)

const someKEV = `{"title": "x", "count": 2, "vulnerabilities": [
	{"cveID": "CVE-2026-111497", "dateAdded": "2026-10-23", "dueDate": "2026-11-13", "vendorProject": "x"},
	{"cveID": "CVE-2027-0001", "dateAdded": "2026-12-01"}, {"cveID": "nonsense", "dateAdded": "2026-12-01"}]}`

const someEPSS = "#model_version:v2025.03.14,score_date:2026-12-30T12:55:00Z\ncve,epss,percentile\nCVE-2026-111497,0.99999,1\nCVE-2024-21538,0.00231,0.4\nCVE-2027-0002,0.1,0.9\nCVE-2027-0003,7,1\n"

func TestLists(t *testing.T) {
	l := &lists{}
	for name, raw := range map[string]string{listKEV: someKEV, listEPSS: someEPSS} {
		for range 2 { // as it comes, and as the database keeps it
			body, n, err := takeList(name, strings.NewReader(raw))
			if err != nil {
				t.Fatal(err)
			}
			if want := map[string]int{listKEV: 2, listEPSS: 3}[name]; n != want {
				t.Errorf("%s has %d, want %d", name, n, want)
			}
			if l, err = l.with(name, body); err != nil {
				t.Fatal(err)
			}
		}
	}
	if a, ok := l.attack("GHSA-x", "CVE-2026-111497"); !ok || a.Since != "2026-10-23" || a.Due != "2026-11-13" {
		t.Errorf("attacked: %+v %v", a, ok)
	}
	if _, ok := l.attack("CVE-2024-21538"); ok {
		t.Error("another one is attacked")
	}
	if v := l.likely("CVE-2027-0002"); float64(v) < defLikely {
		t.Errorf("0.1 is read as %v, less than 0.1", float64(v))
	}
	if v := l.likely("CVE-2027-0003", "GHSA-x"); v != -1 {
		t.Errorf("a score of 7 is %v", v)
	}
	if l.epss.day != "2026-12-30" {
		t.Errorf("the scores are of %q", l.epss.day)
	}
}

func TestBadLists(t *testing.T) {
	var bomb bytes.Buffer
	z := gzip.NewWriter(&bomb)
	for i := range maxList/1000 + 100 {
		fmt.Fprintf(z, "CVE-2026-%06d,0.1,%s\n", i, strings.Repeat("0", 980))
	}
	z.Close()
	for name, raw := range map[string]string{"empty": "", "a page": "<html>Sign in</html>", "no entries": `{"vulnerabilities": []}`, "too large": bomb.String()} {
		for _, list := range listNames {
			if _, _, err := takeList(list, strings.NewReader(raw)); err == nil {
				t.Errorf("%s is taken as %s", name, list)
			}
		}
	}
}

func FuzzLists(f *testing.F) {
	f.Add(someKEV)
	f.Add(someEPSS)
	f.Fuzz(func(t *testing.T, raw string) {
		for _, name := range listNames {
			body, n, err := takeList(name, strings.NewReader(raw))
			if err != nil {
				continue
			}
			if _, again, err := takeList(name, bytes.NewReader(body)); name == listEPSS && (err != nil || again != n) {
				t.Errorf("%s: %d entries, read back %d, %v", name, n, again, err)
			}
			if _, err := (&lists{}).with(name, body); err != nil {
				t.Error(err)
			}
		}
	})
}
