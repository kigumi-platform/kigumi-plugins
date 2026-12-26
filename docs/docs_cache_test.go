package main

import (
	"testing"
	"time"
)

// Rendered docs are kept by their size, and those not opened for longest go
// first.
func TestSiteCacheSize(t *testing.T) {
	c := &siteCache{entries: map[string]*siteEntry{}}
	open := func(key string, size int64) *siteEntry {
		e := c.entry(key)
		if e.size == 0 {
			c.built(key, e, size, 100)
		}
		time.Sleep(time.Millisecond) // so used tells them apart
		return e
	}
	has := func(want ...string) {
		t.Helper()
		var sum int64
		for _, k := range want {
			if c.entries[k] == nil {
				t.Errorf("%s was dropped", k)
				continue
			}
			sum += c.entries[k].size
		}
		if len(c.entries) != len(want) || c.size != sum {
			t.Errorf("%d docs of %d bytes, want %v of %d", len(c.entries), c.size, want, sum)
		}
	}
	open("a", 40)
	b := open("b", 40)
	open("a", 0)
	open("c", 40) // b is the one not opened for longest
	has("a", "c")
	c.built("b", b, 90, 100) // dropped while it was rendered: it isn't counted
	has("a", "c")
	open("big", 500) // it stays alone: someone is reading it
	has("big")
	open("d", 10)
	has("d")
	open("e", 80)
	c.setMax(80)
	has("e")
	c.built("e", c.entries["e"], 20, 100) // rendered again, smaller
	has("e")
}

func TestIndexMax(t *testing.T) {
	x := &searchIndex{max: 100}
	x.put("a", &docIndex{size: 40})
	x.put("b", &docIndex{size: 40})
	x.put("c", &docIndex{size: 40})
	if x.docs["c"] != nil || !x.full["c"] {
		t.Error("c is indexed past the limit")
	}
	x.setMax(50)
	if len(x.docs) != 1 || x.size != 40 || len(x.full) != 2 {
		t.Errorf("after a lower limit: %d docs, %d bytes, %d left out", len(x.docs), x.size, len(x.full))
	}
	x.setMax(200)
	x.put("c", &docIndex{size: 40})
	if len(x.docs) != 2 || x.full["c"] {
		t.Error("c is still left out with a higher limit")
	}
}

func TestSizeConfig(t *testing.T) {
	s := newServer("t")
	if err := s.applyConfig([]byte(`{"index": {"maxSize": "64MB"}, "pages": {"maxSize": "1GiB"}}`)); err != nil || s.index.max != 64<<20 || s.settings.Load().pagesMax != 1<<30 {
		t.Errorf("sizes: %v, %d", err, s.index.max)
	}
	if err := s.applyConfig([]byte(`{}`)); err != nil || s.index.max != defaultIndexMax || s.settings.Load().pagesMax != defaultPagesMax {
		t.Errorf("defaults: %v, %d", err, s.index.max)
	}
	for _, bad := range []string{"0MB", "10", "5KB", "-1GB", "lots"} {
		if s.applyConfig([]byte(`{"pages": {"maxSize": "`+bad+`"}}`)) == nil || s.applyConfig([]byte(`{"index": {"maxSize": "`+bad+`"}}`)) == nil {
			t.Errorf("%q is accepted", bad)
		}
	}
}
