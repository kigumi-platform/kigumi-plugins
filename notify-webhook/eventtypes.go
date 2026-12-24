package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

// The event types that may leave kigumi, as core lists them
// (GET /_kigumi/event-types): each one's export says where its entities
// and other refs are, and what whoever gets one needs on its entities.

const typesTTL = 30 * time.Second

// export is an event type's export, as core answers it.
type export struct {
	Entities   string   `json:"entities"`
	Refs       []string `json:"refs"`
	Permission string   `json:"permission"`
}

// perm is the permission whoever gets an event needs on its entities.
func (x *export) perm() string { return cmpOr(x.Permission, "catalog.entity.read") }

// eventTypes are the exportable types, by type.
type eventTypes map[string]*export

// exportable lists the types that may leave kigumi.
func (t eventTypes) exportable() []string {
	out := make([]string, 0, len(t))
	for k := range t {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// typeCache keeps core's list for typesTTL.
type typeCache struct {
	core, token string
	client      *http.Client
	now         func() time.Time

	mu    sync.Mutex
	types eventTypes
	at    time.Time
}

// load answers the exportable types, asking core again after typesTTL.
func (c *typeCache) load(ctx context.Context) (eventTypes, error) {
	c.mu.Lock()
	if c.types != nil && c.now().Sub(c.at) < typesTTL {
		defer c.mu.Unlock()
		return c.types, nil
	}
	c.mu.Unlock()
	types, err := c.fetch(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		if c.types != nil {
			return c.types, nil // the last answer, until core answers again
		}
		return nil, err
	}
	c.types, c.at = types, c.now()
	return types, nil
}

// lookup is t's export, asking core again when it is not known: a plugin
// that declares it may have started since.
func (c *typeCache) lookup(ctx context.Context, t string) (*export, error) {
	types, err := c.load(ctx)
	if err != nil {
		return nil, err
	}
	if x, ok := types[t]; ok {
		return x, nil
	}
	c.mu.Lock()
	stale := c.now().Sub(c.at) > time.Second
	if stale {
		c.at = time.Time{}
	}
	c.mu.Unlock()
	if stale {
		if types, err = c.load(ctx); err != nil {
			return nil, err
		}
	}
	return types[t], nil
}

func (c *typeCache) fetch(ctx context.Context) (eventTypes, error) {
	if c.core == "" {
		return nil, errors.New("core's address is not known")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(c.core, "/")+"/_kigumi/event-types", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("core answered %d listing event types", resp.StatusCode)
	}
	var out struct {
		Items []struct {
			Type   string  `json:"type"`
			Export *export `json:"export"`
		} `json:"items"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&out); err != nil {
		return nil, fmt.Errorf("core's event types: %w", err)
	}
	types := eventTypes{}
	for _, it := range out.Items {
		if it.Export != nil {
			types[it.Type] = it.Export
		}
	}
	return types, nil
}
