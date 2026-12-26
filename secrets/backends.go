package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/core"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/secretstore"
)

const (
	connectionsFor  = 15 * time.Second // how long the list of connections is used
	connectionsTime = 3 * time.Second  // the most a provider takes to list them
	callTime        = 12 * time.Second // the most a provider takes for anything else
	healthFor       = 15 * time.Second // how long a store's health is used
	freshFor        = 10 * time.Second // how long a secret's state is
	// knownFor is how long a state is kept for when its backend is down.
	knownFor = 24 * time.Hour
	maxNames = 100 // what secret-store.v1 takes at once
)

// The ways a provider refuses; any other error is one that is down.
type (
	// notReady is a store that cannot be used until someone changes it.
	notReady struct {
		msg    string
		reason string // the word for it in a status, if there is one
	}
	limited struct{ after int } // seconds
	// badRequest is a path or cursor the provider refused.
	badRequest struct{ code, msg string }
)

func (e *notReady) Error() string   { return e.msg }
func (e *limited) Error() string    { return "the backend limits calls" }
func (e *badRequest) Error() string { return e.code + ": " + e.msg }

var errDown = errors.New("the store's connection is unavailable")

// connection is one that a secret-store.v1 provider has.
type connection struct {
	Provider      string `json:"-"`
	Name          string `json:"name"`
	Title         string `json:"title"`
	SignInCommand string `json:"signInCommand"`
}

// connections are those of every provider. A provider that is down keeps
// the ones it had.
type connections struct {
	byName map[string][]connection
	// missing names the providers that are down and never said which
	// connections they have, so an unknown name can be one of theirs.
	missing []string
	down    []string // those that are down, missing included
}

// of answers the connection a store names, or why there is none: *notReady,
// or errDown when that is not known.
func (c *connections) of(name string) (connection, error) {
	switch cs := c.byName[name]; {
	case len(cs) == 1:
		return cs[0], nil
	case len(cs) > 1:
		return connection{}, &notReady{fmt.Sprintf("Two plugins have a connection named %q. Ask an administrator to rename one.", name), "noConnection"}
	case len(c.missing) > 0:
		return connection{}, errDown
	}
	return connection{}, &notReady{fmt.Sprintf("There is no connection named %q. Check the name, or ask an administrator to add it.", name), "noConnection"}
}

// problems says what an administrator has to look at, "" when nothing.
func (c *connections) problems() string {
	var out []string
	if len(c.down) > 0 {
		out = append(out, "unavailable: "+strings.Join(c.down, ", "))
	}
	var twice []string
	for name, cs := range c.byName {
		if len(cs) > 1 {
			twice = append(twice, name)
		}
	}
	slices.Sort(twice)
	if len(twice) > 0 {
		out = append(out, "more than one plugin has the connection "+strings.Join(twice, ", "))
	}
	return strings.Join(out, "; ")
}

// backends calls the secret-store.v1 providers and remembers what they
// answered.
type backends struct {
	calls   func() *core.Client
	now     func() time.Time
	metrics *secretsMetrics

	listing sync.Mutex // one asks for the connections, the rest wait
	mu      sync.Mutex
	conns   *connections
	until   time.Time
	last    map[string][]connection // by provider
	health  map[string]*healthSeen  // by a store's place
	known   map[string]known        // by place, key and property
}

type healthSeen struct {
	health storeHealth
	until  time.Time
}

// known is a secret as its backend last answered.
type known struct {
	secret secretstore.Secret
	at     time.Time
}

func (b *backends) reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.until = time.Time{}
	clear(b.health)
}

// connections asks every provider which it has.
func (b *backends) connections(ctx context.Context) *connections {
	b.listing.Lock()
	defer b.listing.Unlock()
	b.mu.Lock()
	if b.conns != nil && b.now().Before(b.until) {
		defer b.mu.Unlock()
		return b.conns
	}
	b.mu.Unlock()
	// Others wait for the answer: it outlives a request that leaves.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), connectionsTime)
	defer cancel()
	ps, err := b.calls().Providers(ctx, secretstore.Capability, "")
	if err != nil {
		slog.WarnContext(ctx, "cannot list the plugins that connect secret backends", "err", err)
		b.mu.Lock()
		defer b.mu.Unlock()
		b.until = b.now().Add(connectionsFor / 5)
		if b.conns == nil {
			return &connections{missing: []string{secretstore.Capability}, down: []string{secretstore.Capability}}
		}
		return b.conns
	}
	got := make([][]connection, len(ps))
	var wg sync.WaitGroup
	for i, p := range ps {
		if !p.Ready() {
			continue
		}
		wg.Go(func() {
			var ans struct {
				Items []connection `json:"items"`
			}
			if err := b.calls().JSON(ctx, core.Request{Path: core.Path(secretstore.Capability, p.Name, "/connections")}, &ans); err != nil {
				slog.WarnContext(ctx, "cannot list a plugin's connections", "plugin", p.Name, "err", err)
				return
			}
			got[i] = []connection{}
			for _, c := range ans.Items {
				c.Provider = p.Name
				got[i] = append(got[i], c)
			}
		})
	}
	wg.Wait()
	b.mu.Lock()
	defer b.mu.Unlock()
	cs, last := &connections{byName: map[string][]connection{}}, map[string][]connection{}
	for i, p := range ps {
		mine := got[i]
		if mine == nil {
			cs.down = append(cs.down, p.Name)
			var ok bool
			if mine, ok = b.last[p.Name]; !ok {
				cs.missing = append(cs.missing, p.Name)
				continue
			}
		}
		last[p.Name] = mine
		for _, c := range mine {
			cs.byName[c.Name] = append(cs.byName[c.Name], c)
		}
	}
	b.conns, b.last, b.until = cs, last, b.now().Add(connectionsFor)
	if len(cs.down) > 0 {
		b.until = b.now().Add(connectionsFor / 5)
	}
	return cs
}

// ask calls the provider of c; op names the call for the metrics.
func (b *backends) ask(ctx context.Context, c connection, op, method, rest string, body, v any) (err error) {
	start := time.Now()
	defer func() {
		if ctx.Err() == nil {
			b.metrics.observe(c.Name, op, err, time.Since(start))
		}
	}()
	call, cancel := context.WithTimeout(ctx, callTime)
	defer cancel()
	a, err := b.calls().Do(call, core.Request{Method: method, Path: core.Path(secretstore.Capability, c.Provider, rest), Body: body, Repeatable: true})
	if err != nil {
		return fmt.Errorf("%w: %w", errDown, err)
	}
	err = a.Decode(v)
	var e *core.Error
	if !errors.As(err, &e) {
		if err != nil {
			return fmt.Errorf("%w: %w", errDown, err)
		}
		return nil
	}
	switch {
	case e.Status == http.StatusConflict:
		return &notReady{msg: e.Message}
	case e.Code == secretstore.NotGranted:
		return &notReady{e.Message, "notGranted"}
	case e.Status == http.StatusTooManyRequests:
		n, _ := strconv.Atoi(a.Header.Get("Retry-After"))
		return &limited{min(max(n, 1), 300)}
	case e.Status == http.StatusBadRequest:
		return &badRequest{e.Code, e.Message}
	case e.Status == http.StatusNotFound:
		// The connection moved, or the provider's catalog is behind.
		b.mu.Lock()
		b.until = time.Time{}
		b.mu.Unlock()
	}
	return fmt.Errorf("%w: %w", errDown, e)
}

// storeHealth is secrets.v1's Store.
type storeHealth struct {
	Store         string     `json:"store"`
	Title         string     `json:"title,omitempty"`
	Owner         string     `json:"owner,omitempty"`
	Backend       string     `json:"backend,omitempty"`
	State         string     `json:"state"`
	Message       string     `json:"message,omitempty"`
	Location      []string   `json:"location,omitempty"`
	URL           string     `json:"url,omitempty"`
	SignInCommand string     `json:"signInCommand,omitempty"`
	CheckedAt     *time.Time `json:"checkedAt,omitempty"`

	reason string // secret-store.v1's
}

const (
	ready       = "ready"
	isNotReady  = "notReady"
	unavailable = "unavailable"
)

// storeOf answers how a store is, as asked at most healthFor ago.
func (b *backends) storeOf(ctx context.Context, st *store) storeHealth {
	b.mu.Lock()
	if h := b.health[st.place]; h != nil && b.now().Before(h.until) {
		defer b.mu.Unlock()
		out := h.health
		out.Title = st.Title
		return out
	}
	b.mu.Unlock()
	h := storeHealth{Store: st.Ref, Title: st.Title, Owner: st.Owner}
	c, err := b.connections(ctx).of(st.Connection)
	if err == nil {
		h.Backend, h.SignInCommand = c.Title, c.SignInCommand
		var ans struct {
			State, Reason, Message, URL string
			Location                    []string
		}
		if err = b.ask(ctx, c, "store", "", "/store?store="+url.QueryEscape(st.Ref), nil, &ans); err == nil {
			h.State, h.reason, h.Message, h.URL, h.Location = ans.State, ans.Reason, ans.Message, ans.URL, ans.Location
			now := b.now().UTC()
			h.CheckedAt = &now
		}
	}
	var nr *notReady
	switch {
	case errors.As(err, &nr):
		h.State, h.Message, h.reason = isNotReady, nr.msg, nr.reason
	case err != nil:
		if ctx.Err() == nil {
			slog.WarnContext(ctx, "cannot check a SecretStore", "store", st.Ref, "err", err)
		}
		h.State, h.Message = unavailable, "The store is unavailable right now."
	}
	if ctx.Err() != nil {
		return h // the caller left: nothing was learned
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.health) > 10000 {
		clear(b.health)
	}
	keep := healthFor
	if h.State != ready {
		keep /= 5
	}
	b.health[st.place] = &healthSeen{h, b.now().Add(keep)}
	return h
}

// answered is a secret with when its backend answered for it.
type answered struct {
	secretstore.Secret
	at    time.Time
	stale bool
}

func knownKey(st *store, n secretstore.Name) string {
	return st.place + "\x00" + n.Key + "\x00" + n.Property
}

// lookup answers how each secret is, in the order of names, as asked at
// most maxAge ago. While the backend is down, that is the last known state,
// stale, or Unavailable; err then says so. *notReady is for all of them.
func (b *backends) lookup(ctx context.Context, st *store, names []secretstore.Name, maxAge time.Duration) ([]answered, error) {
	out := make([]answered, len(names))
	at := map[secretstore.Name][]int{} // where each name goes
	var ask []secretstore.Name
	b.mu.Lock()
	for i, n := range names {
		if k, ok := b.known[knownKey(st, n)]; ok && b.now().Sub(k.at) < maxAge {
			out[i] = answered{k.secret, k.at, false}
			continue
		}
		if at[n] == nil {
			ask = append(ask, n)
		}
		at[n] = append(at[n], i)
	}
	b.mu.Unlock()
	if len(ask) == 0 {
		return out, nil
	}
	c, down := b.connections(ctx).of(st.Connection)
	for part := range slices.Chunk(ask, maxNames) {
		var ans struct {
			Items []secretstore.Secret `json:"items"`
		}
		if down == nil {
			down = b.ask(ctx, c, "lookup", http.MethodPost, "/lookup", map[string]any{"store": st.Ref, "secrets": part}, &ans)
			if down == nil && len(ans.Items) != len(part) {
				down = fmt.Errorf("%w: it answered for other secrets than asked", errDown)
			}
		}
		var nr *notReady
		var br *badRequest
		if errors.As(down, &nr) || errors.As(down, &br) {
			return nil, down
		}
		for i, n := range part {
			got := answered{Secret: secretstore.Secret{Key: n.Key, Property: n.Property, State: secretstore.Unavailable}}
			if down == nil {
				got.Secret = ans.Items[i]
				got.Key, got.Property = n.Key, n.Property
			}
			got = b.remember(st, n, got.Secret)
			for _, j := range at[n] {
				out[j] = got
			}
		}
	}
	if down != nil && ctx.Err() == nil {
		slog.WarnContext(ctx, "cannot look up secrets", "store", st.Ref, "err", down)
	}
	return out, down
}

// remember keeps a secret's state, or answers the one kept when its backend
// failed for it.
func (b *backends) remember(st *store, n secretstore.Name, s secretstore.Secret) answered {
	k, now := knownKey(st, n), b.now().UTC()
	b.mu.Lock()
	defer b.mu.Unlock()
	if s.State == secretstore.Unavailable {
		if old, ok := b.known[k]; ok && now.Sub(old.at) < knownFor {
			return answered{old.secret, old.at, true}
		}
		return answered{Secret: s}
	}
	if len(b.known) > 50000 {
		for k, v := range b.known {
			if now.Sub(v.at) > time.Hour {
				delete(b.known, k)
			}
		}
		if len(b.known) > 50000 {
			clear(b.known)
		}
	}
	b.known[k] = known{s, now}
	return answered{s, now, false}
}

// listing is a page of a folder, as secret-store.v1 answers it.
type listing struct {
	Path  string `json:"path"`
	URL   string `json:"url"`
	Items []struct {
		Type   string              `json:"type"`
		Name   string              `json:"name"`
		Secret *secretstore.Secret `json:"secret"`
	} `json:"items"`
	NextCursor string `json:"nextCursor"`
	Truncated  bool   `json:"truncated"`
}

func (b *backends) list(ctx context.Context, st *store, q url.Values) (*listing, error) {
	c, err := b.connections(ctx).of(st.Connection)
	if err != nil {
		return nil, err
	}
	q.Set("store", st.Ref)
	var l listing
	if err := b.ask(ctx, c, "list", "", "/secrets?"+q.Encode(), nil, &l); err != nil {
		// The rest was checked before, so it is the cursor it refuses.
		if br := (*badRequest)(nil); errors.As(err, &br) && q.Has("cursor") {
			return nil, &badRequest{"bad_cursor", "cursor must be the nextCursor of the page before"}
		}
		return nil, err
	}
	return &l, nil
}

// locate answers where a tool finds each secret. No backend is asked.
func (b *backends) locate(ctx context.Context, st *store, names []secretstore.Name) ([]map[string]string, error) {
	c, err := b.connections(ctx).of(st.Connection)
	if err != nil {
		return nil, err
	}
	var out []map[string]string
	for part := range slices.Chunk(names, maxNames) {
		var ans struct {
			Items []map[string]string `json:"items"`
		}
		if err := b.ask(ctx, c, "locate", http.MethodPost, "/locations", map[string]any{"store": st.Ref, "secrets": part}, &ans); err != nil {
			return nil, err
		}
		if len(ans.Items) != len(part) {
			return nil, fmt.Errorf("%w: it answered for other secrets than asked", errDown)
		}
		out = append(out, ans.Items...)
	}
	return out, nil
}

// check asks the providers what is wrong with proposed stores, by ref.
func (b *backends) check(ctx context.Context, sts []*store) (problems map[string][]problem, down []string) {
	problems = map[string][]problem{}
	conns := b.connections(ctx)
	type proposed struct {
		Ref  string          `json:"ref"`
		Spec json.RawMessage `json:"spec"`
	}
	by, of := map[string][]proposed{}, map[string]connection{}
	for _, st := range sts {
		c, err := conns.of(st.Connection)
		var nr *notReady
		switch {
		case errors.As(err, &nr):
			problems[st.Ref] = []problem{{"error", nr.msg, "spec.connection"}}
		case err != nil:
			down = append(down, st.Ref)
		default:
			by[c.Name] = append(by[c.Name], proposed{st.Ref, st.Spec})
			of[c.Name] = c
		}
	}
	for name, all := range by {
		for part := range slices.Chunk(all, maxNames) {
			var ans struct {
				Items []struct {
					Ref      string `json:"ref"`
					Problems []struct{ Field, Message string }
				} `json:"items"`
			}
			if err := b.ask(ctx, of[name], "check", http.MethodPost, "/check", map[string]any{"stores": part}, &ans); err != nil {
				for _, p := range part {
					down = append(down, p.Ref)
				}
				continue
			}
			for _, it := range ans.Items {
				for _, p := range it.Problems {
					problems[it.Ref] = append(problems[it.Ref], problem{"error", p.Message, p.Field})
				}
			}
		}
	}
	return problems, down
}
