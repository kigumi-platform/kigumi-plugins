// Package authz asks the permission.v1 provider, through core, whether a
// user may do something. It batches checks, fails closed and treats a
// missing provider as permissions being off, unless they are Required.
package authz

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/core"
)

const (
	chunkSize = 1000 // most checks core accepts in one call
	// chunkBytes is the most checks sent in one call, unless one alone is
	// larger: a provider reads at least 8 MB, and takes the time for it.
	chunkBytes  = 1 << 20
	timeout     = 2 * time.Second
	maxResponse = 4 << 20
	// atOnce is how many calls are under way for one question about more
	// than fit in one: a list of many thousands doesn't wait for each in
	// turn, and doesn't keep the provider from everybody else.
	atOnce = 4

	// noProviderTTL is how long "nobody provides permission.v1" is believed;
	// a provider may be installed later without the plugin hearing of it.
	noProviderTTL = time.Second
)

// Entity is the catalog entity ref names (kind:namespace/name, a full ref)
// in a Check's Context, which the provider reads in full itself: the plugin
// needs no read of it, nor of what it refers to.
func Entity(ref string) map[string]any { return map[string]any{"ref": ref} }

// ErrUnavailable means the provider could not answer. Callers must treat it
// as a denial.
var ErrUnavailable = errors.New("permission check unavailable")

// Resource is what a check is about. Attributes are the resource itself, so
// the provider can decide on its fields; leave them out for a catalog entity
// (type catalog-entity), which the provider reads by Ref itself, in full.
type Resource struct {
	Type       string `json:"type"`
	Ref        string `json:"ref"`
	Attributes any    `json:"attributes,omitempty"`
}

// Check is one question: may the user have Permission on Resource (nil for
// a global permission)? Context holds facts about the action rather than
// the resource, such as the labels of a run being started; the plugin that
// owns Permission names its keys. An entity in it is Entity(ref), anywhere
// in it to four levels: the provider reads it as it reads a resource.
type Check struct {
	Permission string         `json:"permission"`
	Resource   *Resource      `json:"resource,omitempty"`
	Context    map[string]any `json:"context,omitempty"`
}

// Client calls permission.v1 at Core with the plugin's Token.
type Client struct {
	Core  string       // KIGUMI_CORE without a trailing slash
	Token string       // KIGUMI_TOKEN
	HTTP  *http.Client // nil = a client like http.DefaultClient that sends the trace on to core
	// Required is for a plugin whose manifest requires permission.v1: with no
	// provider nothing is allowed (ErrUnavailable), rather than everything.
	Required bool
	// Now is replaceable for tests; nil = time.Now.
	Now func() time.Time

	mu    sync.Mutex
	until time.Time // "no provider" is believed until then
	gen   uint64
}

// Authorize asks about checks for the user whose X-Kigumi-Identity token is
// identity, sent on unchanged. enforced is false when nobody provides
// permission.v1 and it isn't Required: permissions are off and allow is nil.
// Every other failure
// is an error wrapping ErrUnavailable, to be treated as a denial.
func (c *Client) Authorize(ctx context.Context, identity string, checks []Check) (allow []bool, enforced bool, err error) {
	a, err := c.Ask(ctx, identity, checks)
	return a.Allow, a.Enforced, err
}

// Answer is what Ask answers: Authorize's, with how long it holds and what
// the provider looked at.
type Answer struct {
	Allow    []bool
	Enforced bool
	// Revision names the rules the answers were made by: while another call
	// for the same identity answers the same one, they still hold for what
	// has not changed itself. "" when they are not to be kept.
	Revision string
	// Reads are the attributes, as paths such as spec.owner, that the rules
	// read of a resource, so the rest need not be sent; nil for all of them.
	Reads []string
	// ReadsRef are the parts of a resource's ref (kind, namespace, name) the
	// rules read: resources of one type with the same in these and in Reads
	// get the same answer, but for those NamedRefs names. nil for all of them.
	ReadsRef  []string
	NamedRefs []string
}

// Ask is Authorize for a caller in the trust root that asks about many
// resources, and wants to ask less: the provider tells only the trust root
// a Revision and Reads.
func (c *Client) Ask(ctx context.Context, identity string, checks []Check) (Answer, error) {
	ds, about, enforced, err := c.decide(ctx, identity, checks)
	if err != nil || !enforced {
		return Answer{Enforced: enforced}, err
	}
	a := Answer{Allow: make([]bool, len(ds)), Enforced: true, Revision: about.Revision, Reads: about.Reads, ReadsRef: about.ReadsRef, NamedRefs: about.NamedRefs}
	for i, d := range ds {
		a.Allow[i] = d.Allow
	}
	return a, nil
}

// about is what an answer says besides its results.
type about struct {
	Revision  string   `json:"revision"`
	Reads     []string `json:"reads"`
	ReadsRef  []string `json:"readsRef"`
	NamedRefs []string `json:"namedRefs"`
}

// and is what two calls' answers say together: rules that changed between
// them make no one revision.
func (a about) and(b about) about {
	if a.Revision != b.Revision {
		a.Revision = ""
	}
	a.Reads, a.ReadsRef = either(a.Reads, b.Reads), either(a.ReadsRef, b.ReadsRef)
	a.NamedRefs = append(slices.Clone(a.NamedRefs), b.NamedRefs...)
	slices.Sort(a.NamedRefs)
	a.NamedRefs = slices.Compact(a.NamedRefs)
	return a
}

// either is what is in a or b, in order; nil, which is everything, when one
// of them is.
func either(a, b []string) []string {
	if a == nil || b == nil {
		return nil
	}
	out := append(append([]string{}, a...), b...)
	slices.Sort(out)
	return slices.Compact(out)
}

// Decision is the answer to one check: whether it is allowed, and the
// provider's name for the rule that decided, such as
// policy/change-freeze#0, in a format the provider defines.
type Decision struct {
	Allow  bool
	Reason string
}

// Decide asks one check as Allowed does, and also answers the rule that
// decided: Reason is "" when permissions are off, which allows it; err
// (wrapping ErrUnavailable) means denied.
func (c *Client) Decide(ctx context.Context, identity string, check Check) (Decision, error) {
	ds, _, enforced, err := c.decide(ctx, identity, []Check{check})
	switch {
	case err != nil:
		return Decision{}, err
	case !enforced:
		return Decision{Allow: true}, nil
	}
	return ds[0], nil
}

// decide is Authorize with each check's deciding rule.
func (c *Client) decide(ctx context.Context, identity string, checks []Check) (out []Decision, says about, enforced bool, err error) {
	off, gen := c.noProvider()
	if off {
		return nil, says, false, nil
	}
	if c.Core == "" {
		return nil, says, true, fmt.Errorf("%w: core's address is not known", ErrUnavailable)
	}
	calls, err := chunks(checks)
	if err != nil {
		return nil, says, true, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	type answer struct {
		res      []Decision
		says     about
		provided bool
		err      error
	}
	answers := make([]answer, len(calls))
	// Without one of the answers there is none, so the first that fails ends
	// the others.
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	ask := func(i int) {
		a := &answers[i]
		if a.res, a.says, a.provided, a.err = c.chunk(ctx, identity, calls[i]); a.err != nil {
			stop(a.err)
		}
	}
	// The first tells whether there is a provider at all.
	if ask(0); answers[0].err == nil && answers[0].provided {
		var wg sync.WaitGroup
		turns := make(chan struct{}, atOnce)
		for i := 1; i < len(calls); i++ {
			turns <- struct{}{}
			wg.Go(func() {
				defer func() { <-turns }()
				ask(i)
			})
		}
		wg.Wait()
	}
	if err := context.Cause(ctx); err != nil {
		if !errors.Is(err, ErrUnavailable) {
			err = fmt.Errorf("%w: %w", ErrUnavailable, err)
		}
		return nil, says, true, err
	}
	out = make([]Decision, 0, len(checks))
	for i, a := range answers {
		res, more, provided, err := a.res, a.says, a.provided, a.err
		if err != nil {
			return nil, says, true, err
		}
		if !provided && c.Required {
			return nil, says, true, fmt.Errorf("%w: no permission plugin is installed", ErrUnavailable)
		}
		if !provided {
			if i > 0 {
				return nil, says, true, fmt.Errorf("%w: provider disappeared mid-request", ErrUnavailable)
			}
			c.setNoProvider(gen)
			return nil, says, false, nil
		}
		if i == 0 {
			says = more
		} else {
			says = says.and(more)
		}
		out = append(out, res...)
	}
	return out, says, true, nil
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

// Off reports whether permissions were off a moment ago: nobody provides
// permission.v1. A caller can then skip work that only checks need.
func (c *Client) Off() bool {
	off, _ := c.noProvider()
	return off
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

// chunks splits checks, as JSON, into calls a provider takes: by their
// number, and by their size, since each may hold a whole resource.
func chunks(checks []Check) (calls [][]json.RawMessage, err error) {
	var call []json.RawMessage
	size := 0
	for _, check := range checks {
		b, err := json.Marshal(check)
		if err != nil {
			return nil, err
		}
		if len(call) == chunkSize || len(call) > 0 && size+len(b) > chunkBytes {
			calls, call, size = append(calls, call), nil, 0
		}
		call, size = append(call, b), size+len(b)
	}
	return append(calls, call), nil
}

func (c *Client) chunk(ctx context.Context, identity string, chunk []json.RawMessage) (ds []Decision, says about, provided bool, err error) {
	body, err := json.Marshal(map[string]any{"checks": chunk})
	if err != nil {
		return nil, says, true, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	// A check changes nothing, so it may be asked twice.
	resp, err := (&core.Client{URL: c.Core, Token: c.Token, HTTP: c.HTTP}).Do(ctx, core.Request{Method: http.MethodPost,
		Path: core.Path("permission.v1", "", "/authorize"), Identity: identity, Body: body, MaxAnswer: maxResponse, Repeatable: true})
	if err != nil {
		return nil, says, true, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	if errors.Is(resp.Err(), core.ErrNotInstalled) {
		return nil, says, false, nil
	}
	if resp.Status != http.StatusOK {
		return nil, says, true, fmt.Errorf("%w: core answered %d", ErrUnavailable, resp.Status)
	}
	var out struct {
		Results []struct {
			Allow  *bool  `json:"allow"`
			Reason string `json:"reason"`
		} `json:"results"`
		about
	}
	if err := json.Unmarshal(resp.Body, &out); err != nil || len(out.Results) != len(chunk) {
		return nil, says, true, fmt.Errorf("%w: malformed response", ErrUnavailable)
	}
	ds = make([]Decision, len(chunk))
	for i, r := range out.Results {
		if r.Allow == nil {
			return nil, says, true, fmt.Errorf("%w: malformed response", ErrUnavailable)
		}
		ds[i] = Decision{Allow: *r.Allow, Reason: r.Reason}
	}
	return ds, out.about, true, nil
}
