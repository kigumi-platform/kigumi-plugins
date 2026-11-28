package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Sources' answers are kept for a short while, by viewer, source, range
// and entity, so a page that is opened, reloaded or paged back and forth
// asks each source once. Requests that ask the same at once share one
// call. Each person's own answers are theirs: what a source answers
// depends on who asks.

const (
	defaultCacheTTL = 30 * time.Second
	maxCacheTTL     = 5 * time.Minute
	// errorTTL is the longest a failure is kept, so a source that is down
	// is not asked by every page load, and one that is back shows soon.
	errorTTL        = 5 * time.Second
	maxCacheEntries = 10_000
)

type cacheEntry struct {
	done    chan struct{} // closed when the answer is in
	ans     *answer
	err     error
	expires time.Time
}

type answerCache struct {
	now func() time.Time
	max int // the most entries kept

	mu sync.Mutex
	m  map[string]*cacheEntry

	metrics *calendarMetrics // nil counts nothing
}

func newAnswerCache(now func() time.Time) *answerCache {
	return &answerCache{now: now, max: maxCacheEntries, m: map[string]*cacheEntry{}}
}

// get answers what fetch answers for key: the kept answer while it is
// fresh, the one being fetched when another request is fetching it, or a
// new one, kept for ttl, or for the time fetch says when that is shorter
// (maxAge, -1 when it says none). With ttl 0 nothing is kept, but
// requests that ask at once still share the call.
func (c *answerCache) get(key string, ttl time.Duration, fetch func() (*answer, time.Duration, error)) (*answer, error) {
	c.mu.Lock()
	if e, ok := c.m[key]; ok {
		select {
		case <-e.done:
			if c.now().Before(e.expires) {
				c.mu.Unlock()
				c.metrics.looked(lookupHit)
				return e.ans, e.err
			}
			delete(c.m, key)
		default:
			c.mu.Unlock()
			c.metrics.looked(lookupShared)
			<-e.done
			return e.ans, e.err
		}
	}
	if len(c.m) >= c.max {
		c.sweep()
	}
	if len(c.m) >= c.max { // full of fresh answers: ask, but keep nothing
		c.mu.Unlock()
		c.metrics.looked(lookupBypass)
		ans, _, err := fetch()
		return ans, err
	}
	e := &cacheEntry{done: make(chan struct{})}
	c.m[key] = e
	c.mu.Unlock()
	c.metrics.looked(lookupMiss)

	ans, maxAge, err := fetch()
	keep := ttl
	if err != nil {
		keep = min(keep, errorTTL)
	}
	if maxAge >= 0 {
		keep = min(keep, maxAge)
	}
	c.mu.Lock()
	e.ans, e.err, e.expires = ans, err, c.now().Add(keep)
	if keep <= 0 && c.m[key] == e {
		delete(c.m, key)
	}
	c.mu.Unlock()
	close(e.done)
	return ans, err
}

// sweep drops the answers that are no longer fresh. c.mu is held.
func (c *answerCache) sweep() {
	now := c.now()
	for k, e := range c.m {
		select {
		case <-e.done:
			if !now.Before(e.expires) {
				delete(c.m, k)
			}
		default:
		}
	}
}

// viewerKey names what a viewer may see, for the cache: who they are and
// their groups, whatever order the token lists them in.
func viewerKey(v viewer) string {
	groups := slices.Clone(v.Groups)
	slices.Sort(groups)
	b, _ := json.Marshal([]any{v.Sub, groups, v.Guest, v.IdP})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// maxAge reads how long a source says its answer may be kept: max-age, or
// 0 for no-store or no-cache; -1 when it says nothing.
func maxAge(h http.Header) time.Duration {
	age := time.Duration(-1)
	for _, d := range strings.Split(strings.Join(h.Values("Cache-Control"), ","), ",") {
		name, val, _ := strings.Cut(strings.TrimSpace(d), "=")
		switch strings.ToLower(name) {
		case "no-store", "no-cache":
			return 0
		case "max-age":
			if n, err := strconv.Atoi(strings.Trim(val, `"`)); err == nil && n >= 0 {
				age = time.Duration(n) * time.Second
			}
		}
	}
	return age
}
