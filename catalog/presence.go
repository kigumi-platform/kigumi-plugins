package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Presence: an extension that declares presence says, per entity and user,
// whether it has anything to show, and the catalog leaves out those that do
// not where the operator's empty is hide (see pageItems). The page waits for
// the answers at most presenceTimeout. A plugin that is down is not asked,
// and one that does not answer in time, or fails, stands by its last answer
// for the entity and user if it gave one within presenceStale, so an outage
// does not put its tabs and cards, saying it is not available, on entities
// it had nothing for; without one, its extensions show.

const (
	presenceTimeout   = time.Second
	presenceTTL       = 15 * time.Second
	presenceStale     = time.Hour
	maxPresenceCached = 10000
	maxPresenceAnswer = 64 << 10
)

// presenceCache keeps answers by user, entity and plugin: for presenceTTL,
// so moving between an entity's tabs does not ask again, and for
// presenceStale in case the plugin cannot answer.
type presenceCache struct {
	mu  sync.Mutex
	all map[string]presenceEntry
}

type presenceEntry struct {
	absent map[string]bool // extension ids with nothing for the entity
	at     time.Time
}

// get answers the entry for key no older than maxAge.
func (c *presenceCache) get(key string, now time.Time, maxAge time.Duration) (map[string]bool, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.all[key]
	if !ok || now.Sub(e.at) >= maxAge {
		return nil, false
	}
	return e.absent, true
}

func (c *presenceCache) put(key string, absent map[string]bool, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.all == nil || len(c.all) >= maxPresenceCached {
		c.all = map[string]presenceEntry{} // forget everything rather than track age
	}
	c.all[key] = presenceEntry{absent, now}
}

// absentExtensions asks the plugins of exts that declare presence whether
// they have anything for the entity ref, as the user, and answers the
// extensions ("plugin/id") that have not.
func (s *server) absentExtensions(ctx context.Context, identity, ref string, exts []*extension) map[string]bool {
	plugins, declared, down := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, x := range exts {
		if x.Presence {
			plugins[x.Plugin], declared[x.Plugin+"/"+x.ID] = true, true
			down[x.Plugin] = down[x.Plugin] || x.Unavailable
		}
	}
	out := map[string]bool{}
	if len(plugins) == 0 {
		return out
	}
	user := identitySubject(identity)
	now := s.now()
	ctx, cancel := context.WithTimeout(ctx, presenceTimeout)
	defer cancel()
	var mu sync.Mutex
	var wg sync.WaitGroup
	add := func(p string, absent map[string]bool) {
		mu.Lock()
		defer mu.Unlock()
		for id := range absent {
			out[p+"/"+id] = true
		}
	}
	for p := range plugins {
		key := user + "\x00" + ref + "\x00" + p
		if down[p] {
			if absent, ok := s.presence.get(key, now, presenceStale); ok && user != "" {
				add(p, absent)
			}
			continue
		}
		absent, ok := s.presence.get(key, now, presenceTTL)
		if !ok || user == "" {
			wg.Add(1)
			go func() {
				defer wg.Done()
				a, err := s.fetchPresence(ctx, identity, p, ref)
				if err != nil {
					last, ok := s.presence.get(key, now, presenceStale)
					if !ok || user == "" {
						slog.WarnContext(ctx, "entity extension presence unavailable; showing them", "plugin", p, "entity", ref, "err", err)
						return
					}
					slog.WarnContext(ctx, "entity extension presence unavailable; using the last answer", "plugin", p, "entity", ref, "err", err)
					add(p, last)
					return
				}
				if user != "" {
					s.presence.put(key, a, now)
				}
				add(p, a)
			}()
			continue
		}
		add(p, absent)
	}
	wg.Wait()
	// Only what declares presence can be left out.
	maps.DeleteFunc(out, func(ref string, _ bool) bool { return !declared[ref] })
	return out
}

// fetchPresence asks plugin p about the entity ref, as the user, and answers
// the extension ids with nothing for it.
func (s *server) fetchPresence(ctx context.Context, identity, p, ref string) (map[string]bool, error) {
	path := "/_kigumi/cap/" + extensionCapability + "@" + url.PathEscape(p) + "/presence?entity=" + url.QueryEscape(ref)
	resp, err := s.extensionGet(ctx, path, identity, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxPresenceAnswer))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, answerError(resp.StatusCode, raw)
	}
	var ans struct {
		Items map[string]struct {
			Present *bool `json:"present"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &ans); err != nil {
		return nil, err
	}
	absent := map[string]bool{}
	for id, it := range ans.Items {
		if it.Present != nil && !*it.Present {
			absent[id] = true
		}
	}
	return absent, nil
}

// identitySubject is who the identity token core sent is about, for the
// presence cache, or "" when it cannot be read. Core checked the token, so
// it is only read here.
func identitySubject(identity string) string {
	parts := strings.Split(identity, ".")
	if len(parts) != 3 {
		return ""
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var claims struct {
		Sub string `json:"sub"`
	}
	if json.Unmarshal(raw, &claims) != nil {
		return ""
	}
	return claims.Sub
}
