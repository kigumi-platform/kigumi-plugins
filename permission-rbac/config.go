package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

const (
	defaultPollInterval = 10 * time.Second
	minPollInterval     = time.Second
)

// config is the validated plugin configuration.
type config struct {
	Dirs                    []string // files sources, in order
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
		if s.Files == nil || s.Files.Dir == "" {
			return nil, fmt.Errorf("invalid config: sources[%d] needs files.dir", i)
		}
		c.Dirs = append(c.Dirs, s.Files.Dir)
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
