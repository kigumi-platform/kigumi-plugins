package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
)

const lookupPath = "/_kigumi/cap/catalog.v1/repositories/lookup"

// RepositoryLookup is catalog.v1's answer to lookupRepository: the
// Repositories a URL names and the folders of the entities kept in them.
type RepositoryLookup struct {
	Identity     string            `json:"identity"`
	Repositories []json.RawMessage `json:"repositories"`
	Entities     []LookupFolder    `json:"entities"`
	Unowned      []string          `json:"unowned,omitempty"`
	Complete     bool              `json:"complete"`
}

// LookupFolder is a folder of an entity kept in one of the Repositories.
type LookupFolder struct {
	Entity     json.RawMessage `json:"entity"`
	Repository string          `json:"repository"`
	Path       string          `json:"path,omitempty"`
	Paths      []string        `json:"paths,omitempty"`
}

// LookupRepository asks the catalog for the Repositories of url, in any
// form its host writes it, and, with paths, which entities' folders hold
// them: for the person identity is, or the plugin itself when it is "".
func (c *Client) LookupRepository(ctx context.Context, url string, paths []string, identity string) (*RepositoryLookup, error) {
	if c.Core == "" {
		return nil, errors.New("catalog.v1: core's address is not known")
	}
	body := map[string]any{"url": url}
	if paths != nil {
		body["paths"] = paths
	}
	var out RepositoryLookup
	if err := c.do(ctx, http.MethodPost, lookupPath, identity, body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
