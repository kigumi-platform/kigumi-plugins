package picker

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/core"
)

// Client calls picker.v1 providers through core, for a plugin that checks
// what a form's picker gave as the user who gave it, such as an engine
// checking a Workflow's picker fields. The plugin must declare picker.v1
// in requires or optional.
type Client struct {
	Core  string       // KIGUMI_CORE without a trailing slash
	Token string       // KIGUMI_TOKEN
	HTTP  *http.Client // nil = a client like http.DefaultClient that sends the trace on to core
}

// Named is a named picker of kigumi.yml, as core lists it: the picker
// Source answers it (<plugin>/<id>), called with Params, a list sent
// comma-separated.
type Named struct {
	Name   string              `json:"name"`
	Source string              `json:"source"`
	Params map[string][]string `json:"params"`
}

// ErrNoLookup is a provider without lookup, which cannot check a value.
var ErrNoLookup = errors.New("picker.v1: the provider does not name values (no lookup)")

// ErrNotFound is a picker that is not there: its plugin does not provide
// picker.v1, is not installed, has no such picker, or the user may not use
// it.
var ErrNotFound = errors.New("picker.v1: no such picker")

// maxAnswer bounds what is read of an answer.
const maxAnswer = 4 << 20

// Named lists the named pickers the user whose identity is forwarded may
// use, by name.
func (c *Client) Named(ctx context.Context, identity string) (map[string]Named, error) {
	var out struct {
		Items []Named `json:"items"`
	}
	if err := c.get(ctx, "/_kigumi/pickers", identity, &out); err != nil {
		return nil, err
	}
	m := make(map[string]Named, len(out.Items))
	for _, n := range out.Items {
		m[n.Name] = n
	}
	return m, nil
}

// Listing is the pickers plugin provides, as the user whose identity is
// forwarded may see them; identity "" asks as the plugin.
func (c *Client) Listing(ctx context.Context, identity, plugin string) (Listing, error) {
	var out Listing
	err := c.get(ctx, "/_kigumi/cap/"+Capability+"@"+url.PathEscape(plugin)+"/pickers", identity, &out)
	if errors.Is(err, errNotThere) {
		err = ErrNotFound
	}
	return out, err
}

// Lookup asks the picker source (<plugin>/<id>), with its parameters
// params, to name values as the user whose identity is forwarded sees
// them: one item for each value, in their order, Missing for one that is
// not there or the user may not see. ErrNoLookup for a provider without
// lookup, ErrNotFound for a picker that is not there; anything else that
// is not an answer is an error, which a caller checking values treats as
// every value refused.
func (c *Client) Lookup(ctx context.Context, identity, source string, params url.Values, values []string) ([]LookupItem, error) {
	plugin, id, ok := strings.Cut(source, "/")
	if !ok || plugin == "" || id == "" {
		return nil, fmt.Errorf("picker.v1: %q is not a picker, such as catalog/entity", source)
	}
	if len(values) == 0 || len(values) > MaxValues {
		return nil, fmt.Errorf("picker.v1: lookup names 1 to %d values", MaxValues)
	}
	q := url.Values{}
	for k, v := range params {
		q[k] = v
	}
	q["value"] = values
	var out struct {
		Items []lookupAnswer `json:"items"`
	}
	err := c.get(ctx, "/_kigumi/cap/"+Capability+"@"+url.PathEscape(plugin)+"/pickers/"+url.PathEscape(id)+"/values?"+q.Encode(), identity, &out)
	switch {
	case errors.Is(err, errNoOperation):
		return nil, ErrNoLookup
	case errors.Is(err, errNotThere):
		return nil, ErrNotFound
	case err != nil:
		return nil, err
	case len(out.Items) != len(values):
		return nil, fmt.Errorf("picker.v1: %s answered %d items for %d values", source, len(out.Items), len(values))
	}
	items := make([]LookupItem, len(values))
	for i, a := range out.Items {
		if a.Value != values[i] {
			return nil, fmt.Errorf("picker.v1: %s answered for another value than asked, or out of order", source)
		}
		items[i] = LookupItem{Suggestion: a.Suggestion, Missing: a.Missing}
	}
	return items, nil
}

// lookupAnswer reads a lookup item, a Suggestion or {value, missing}.
type lookupAnswer struct {
	Suggestion
	Missing bool `json:"missing"`
}

var (
	errNotThere    = errors.New("not there")
	errNoOperation = errors.New("no operation")
)

func (c *Client) get(ctx context.Context, path, identity string, v any) error {
	err := (&core.Client{URL: c.Core, Token: c.Token, HTTP: c.HTTP}).JSON(ctx, core.Request{Path: path, Identity: identity, MaxAnswer: maxAnswer}, v)
	e := (*core.Error)(nil)
	switch {
	case !errors.As(err, &e):
		return err
	case errors.Is(err, core.ErrNotInstalled) || e.Code == "picker_not_found",
		e.Status == http.StatusForbidden && e.Code == "forbidden":
		// A provider the user may not access is, to them, not there.
		return errNotThere
	case errors.Is(err, core.ErrNotFound):
		// The contract: a provider without lookup answers 404 without
		// picker_not_found.
		return errNoOperation
	}
	return &Error{Status: e.Status, Code: e.Code, Message: e.Message}
}
