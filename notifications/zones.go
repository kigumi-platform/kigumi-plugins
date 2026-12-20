package main

import (
	"context"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/timezone"
)

// zoneTTL is how long a person's chosen zone is kept: a change shows in
// what they read within it.
const zoneTTL = time.Minute

// zoneCache holds the zones people chose for themselves, from core.
type zoneCache struct {
	s *server

	mu sync.Mutex
	m  map[string]cachedZone
}

type cachedZone struct {
	zone string // "" for none chosen
	at   time.Time
}

// chosen answers the zone user chose for themselves, "" for none or when
// core cannot say now.
func (c *zoneCache) chosen(ctx context.Context, user string) string {
	c.mu.Lock()
	if z, ok := c.m[user]; ok && c.s.now().Sub(z.at) < zoneTTL {
		c.mu.Unlock()
		return z.zone
	}
	c.mu.Unlock()
	var out struct {
		Items []struct {
			User        string `json:"user"`
			Preferences struct {
				Timezone string `json:"timezone"`
			} `json:"preferences"`
		} `json:"items"`
	}
	if _, err := c.s.coreGet(ctx, "/_kigumi/users/preferences?user="+url.QueryEscape(user), &out); err != nil {
		slog.WarnContext(ctx, "cannot read a person's time zone; using their profile's or kigumi.yml's", "user", user, "err", err)
		return ""
	}
	zone := ""
	for _, it := range out.Items {
		if it.User == user {
			zone = it.Preferences.Timezone
		}
	}
	c.mu.Lock()
	if c.m == nil {
		c.m = map[string]cachedZone{}
	}
	c.m[user] = cachedZone{zone, c.s.now()}
	c.mu.Unlock()
	return zone
}

// userZone is the zone user reads times in: the one they chose, else their
// User's profile.timezone, else kigumi.yml's. Never a group's.
func (s *server) userZone(ctx context.Context, user string) *time.Location {
	org := timezone.Org()
	if z := s.zones.chosen(ctx, user); z != "" {
		return timezone.Load(z, org)
	}
	if p, err := s.people.get(ctx, user); err == nil && p.Timezone != "" {
		return timezone.Load(p.Timezone, org)
	}
	return org
}

// zoneFor is the zone a delivery to ref is written in: a person's own, or a
// group's as a whole (groups names the sender's groups, with their zones).
func (s *server) zoneFor(ctx context.Context, ref string, groups []group) *time.Location {
	if strings.HasPrefix(ref, "user:") {
		return s.userZone(ctx, ref)
	}
	for _, g := range groups {
		if g.Ref == ref && g.Zone != nil {
			return g.Zone
		}
	}
	return timezone.Org()
}
