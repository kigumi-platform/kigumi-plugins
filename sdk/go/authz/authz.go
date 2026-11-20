// Package authz asks the permission.v1 provider, through core, whether a
// user may do something. It batches checks, fails closed and treats a
// missing provider as permissions being off.
package authz

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"
)

const (
	chunkSize   = 1000 // most checks core accepts in one call
	timeout     = 2 * time.Second
	maxResponse = 4 << 20

	// noProviderTTL is how long "nobody provides permission.v1" is believed;
	// a provider may be installed later without the plugin hearing of it.
	noProviderTTL = 10 * time.Second
)

// ErrUnavailable means the provider could not answer. Callers must treat it
// as a denial.
var ErrUnavailable = errors.New("permission check unavailable")

// Resource is what a check is about. Attributes are the resource itself (for
// a catalog entity, the entity), so the provider can decide on its fields.
type Resource struct {
	Type       string `json:"type"`
	Ref        string `json:"ref"`
	Attributes any    `json:"attributes,omitempty"`
}

// Check is one question: may the user have Permission on Resource (nil for
// a global permission)? Context holds facts about the action rather than
// the resource, such as the labels of a run being started; the plugin that
// owns Permission names its keys.
type Check struct {
	Permission string         `json:"permission"`
	Resource   *Resource      `json:"resource,omitempty"`
	Context    map[string]any `json:"context,omitempty"`
}

// Client calls permission.v1 at Core with the plugin's Token.
type Client struct {
	Core  string       // KIGUMI_CORE without a trailing slash
	Token string       // KIGUMI_TOKEN
	HTTP  *http.Client // nil = http.DefaultClient
	// Now is replaceable for tests; nil = time.Now.
	Now func() time.Time

	mu    sync.Mutex
	until time.Time // "no provider" is believed until then
	gen   uint64
}

// Authorize asks about checks for the user whose X-Kigumi-Identity token is
// identity, sent on unchanged. enforced is false when nobody provides
// permission.v1: permissions are off and allow is nil. Every other failure
// is an error wrapping ErrUnavailable, to be treated as a denial.
func (c *Client) Authorize(ctx context.Context, identity string, checks []Check) (allow []bool, enforced bool, err error) {
	off, gen := c.noProvider()
	if off {
		return nil, false, nil
	}
	if c.Core == "" {
		return nil, true, fmt.Errorf("%w: core's address is not known", ErrUnavailable)
	}
	allow = make([]bool, 0, len(checks))
	for start := 0; start < len(checks); start += chunkSize {
		chunk := checks[start:min(start+chunkSize, len(checks))]
		res, provided, err := c.chunk(ctx, identity, chunk)
		if err != nil {
			return nil, true, err
		}
		if !provided {
			if start > 0 {
				return nil, true, fmt.Errorf("%w: provider disappeared mid-request", ErrUnavailable)
			}
			c.setNoProvider(gen)
			return nil, false, nil
		}
		allow = append(allow, res...)
	}
	return allow, true, nil
}

// Allowed asks one check. It is true when permissions are off or the check
// is allowed; err (wrapping ErrUnavailable) means denied.
func (c *Client) Allowed(ctx context.Context, identity string, check Check) (bool, error) {
	allow, enforced, err := c.Authorize(ctx, identity, []Check{check})
	if err != nil {
		return false, err
	}
	return !enforced || allow[0], nil
}

// AllowedBatch asks every check at once, as Allowed asks one: each answer is
// true when permissions are off or its check is allowed. err (wrapping
// ErrUnavailable) means every check is denied.
func (c *Client) AllowedBatch(ctx context.Context, identity string, checks []Check) ([]bool, error) {
	allow, enforced, err := c.Authorize(ctx, identity, checks)
	if err != nil {
		return nil, err
	}
	if !enforced {
		allow = make([]bool, len(checks))
		for i := range allow {
			allow[i] = true
		}
	}
	return allow, nil
}

// Reset forgets that nobody provides permission.v1, for example after a
// config push, and ignores answers to calls already under way.
func (c *Client) Reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gen++
	c.until = time.Time{}
}

func (c *Client) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Client) noProvider() (bool, uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now().Before(c.until), c.gen
}

func (c *Client) setNoProvider(gen uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.gen == gen {
		c.until = c.now().Add(noProviderTTL)
	}
}

func (c *Client) chunk(ctx context.Context, identity string, chunk []Check) ([]bool, bool, error) {
	body, err := json.Marshal(map[string]any{"checks": chunk})
	if err != nil {
		return nil, true, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Core+"/_kigumi/cap/permission.v1/authorize", bytes.NewReader(body))
	if err != nil {
		return nil, true, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Content-Type", "application/json")
	if identity != "" {
		req.Header.Set("X-Kigumi-Identity", identity)
	}
	client := c.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, true, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if err != nil {
		return nil, true, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	if resp.StatusCode == http.StatusNotFound {
		var e struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		if json.Unmarshal(raw, &e) == nil && e.Error.Code == "capability_not_found" {
			return nil, false, nil
		}
	}
	if resp.StatusCode != http.StatusOK {
		return nil, true, fmt.Errorf("%w: core answered %d", ErrUnavailable, resp.StatusCode)
	}
	var out struct {
		Results []struct {
			Allow *bool `json:"allow"`
		} `json:"results"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || len(out.Results) != len(chunk) {
		return nil, true, fmt.Errorf("%w: malformed response", ErrUnavailable)
	}
	allow := make([]bool, len(chunk))
	for i, r := range out.Results {
		if r.Allow == nil {
			return nil, true, fmt.Errorf("%w: malformed response", ErrUnavailable)
		}
		allow[i] = *r.Allow
	}
	return allow, true, nil
}
