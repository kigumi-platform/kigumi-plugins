package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"
)

const (
	defaultPollInterval = 10 * time.Second
	minPollInterval     = time.Second
)

// namespaceName is the form of a catalog namespace: lowercase, as catalog.v1
// stores them.
var namespaceName = regexp.MustCompile(`^[a-z0-9]([a-z0-9._-]{0,62}[a-z0-9])?$`)

// config is the validated plugin configuration.
type config struct {
	Dirs                    []string // files sources, in order
	CatalogNamespaces       []string // catalog source namespaces; nil without a catalog source
	PollInterval            time.Duration
	AllowedGrantPermissions []string // resourceGrants.allowedPermissions
}

// parseConfig validates the JSON configuration pushed by core.
func parseConfig(raw []byte) (*config, error) {
	var in struct {
		Sources []struct {
			Files *struct {
				Dir string `json:"dir"`
			} `json:"files"`
			Catalog *struct {
				Namespaces []string `json:"namespaces"`
			} `json:"catalog"`
		} `json:"sources"`
		PollInterval  *string `json:"pollInterval"`
		ResourceGrant *struct {
			AllowedPermissions []string `json:"allowedPermissions"`
		} `json:"resourceGrants"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}
	if dec.More() {
		return nil, errors.New("invalid config: trailing data")
	}
	c := &config{PollInterval: defaultPollInterval, AllowedGrantPermissions: []string{}}
	if len(in.Sources) == 0 {
		return nil, errors.New("invalid config: sources must have at least one item")
	}
	for i, s := range in.Sources {
		switch {
		case s.Files != nil && s.Catalog != nil:
			return nil, fmt.Errorf("invalid config: sources[%d] must be either files or catalog", i)
		case s.Catalog != nil:
			if c.CatalogNamespaces != nil {
				return nil, errors.New("invalid config: at most one catalog source")
			}
			if len(s.Catalog.Namespaces) == 0 {
				return nil, fmt.Errorf("invalid config: sources[%d] catalog.namespaces must have at least one item", i)
			}
			c.CatalogNamespaces = []string{}
			for _, ns := range s.Catalog.Namespaces {
				if ns == "" {
					return nil, fmt.Errorf("invalid config: sources[%d] catalog.namespaces must not contain an empty name", i)
				}
				if !namespaceName.MatchString(ns) {
					return nil, fmt.Errorf("invalid config: sources[%d] catalog.namespaces: invalid namespace %q (lowercase letters, digits, '.', '_' and '-')", i, ns)
				}
				if !slices.Contains(c.CatalogNamespaces, ns) {
					c.CatalogNamespaces = append(c.CatalogNamespaces, ns)
				}
			}
		case s.Files != nil && s.Files.Dir != "":
			c.Dirs = append(c.Dirs, s.Files.Dir)
		default:
			return nil, fmt.Errorf("invalid config: sources[%d] needs files.dir or catalog.namespaces", i)
		}
	}
	if in.PollInterval != nil {
		d, err := time.ParseDuration(*in.PollInterval)
		if err != nil || d < minPollInterval {
			return nil, fmt.Errorf("invalid pollInterval %q: want a Go duration of at least 1s, such as 10s", *in.PollInterval)
		}
		c.PollInterval = d
	}
	if in.ResourceGrant != nil {
		for _, p := range in.ResourceGrant.AllowedPermissions {
			if !ValidPattern(p) {
				return nil, fmt.Errorf("invalid config: resourceGrants.allowedPermissions: invalid pattern %q", p)
			}
		}
		if in.ResourceGrant.AllowedPermissions != nil {
			c.AllowedGrantPermissions = in.ResourceGrant.AllowedPermissions
		}
	}
	return c, nil
}
