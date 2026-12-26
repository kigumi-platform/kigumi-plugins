package secretstore

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	speccatalog "kigumi.sadman.xyz/kigumi/spec/catalog"
)

const (
	maxBody      = 1 << 20
	maxNames     = 100
	maxKey       = 512
	defaultLimit = 25
	// A store found ready is asked about again after readyFor, and one that
	// is not sooner, so a policy that was fixed shows at once.
	readyFor    = 30 * time.Second
	notReadyFor = 3 * time.Second
	// tooStrongFor is how long a store stays not ready once its sign-in was
	// seen to open values, which Ready alone may not see again.
	tooStrongFor = time.Minute
	// askTime is the most a call to the backend takes.
	askTime = 10 * time.Second
)

// Provider serves secret-store.v1. Set gives it its connections; without
// them it answers 503.
type Provider struct {
	catalog *catalog.Client
	conns   atomic.Pointer[map[string]*conn]
	now     func() time.Time
}

// conn is a connection with what was last seen of its stores.
type conn struct {
	Connection
	mu     sync.Mutex
	checks map[string]*check
}

// check is what Backend.Ready last answered for a place, one asking for all.
type check struct {
	mu    sync.Mutex
	until time.Time
	err   error
}

// NewProvider makes a Provider that reads SecretStores from core's catalog
// with the plugin's token.
func NewProvider(core, token string, client *http.Client) *Provider {
	return &Provider{catalog: &catalog.Client{Core: core, Token: token, HTTP: client}, now: time.Now}
}

// Set replaces the connections, which Connection.Check has checked. What
// was seen of their stores is forgotten.
func (p *Provider) Set(cs []Connection) {
	m := make(map[string]*conn, len(cs))
	for _, c := range cs {
		m[c.Name] = &conn{Connection: c, checks: map[string]*check{}}
	}
	p.conns.Store(&m)
}

// Routes serves the capability on mux, behind the plugin's token check.
func (p *Provider) Routes(mux *http.ServeMux) {
	base := "/_kigumi/cap/" + Capability
	mux.HandleFunc("GET "+base+"/connections", p.guard(p.listConnections))
	mux.HandleFunc("GET "+base+"/store", p.guard(p.getStore))
	mux.HandleFunc("POST "+base+"/check", p.guard(p.checkStores))
	mux.HandleFunc("POST "+base+"/lookup", p.guard(p.lookup))
	mux.HandleFunc("GET "+base+"/secrets", p.guard(p.list))
	mux.HandleFunc("POST "+base+"/locations", p.guard(p.locate))
}

type handler func(w http.ResponseWriter, r *http.Request, conns map[string]*conn)

// guard refuses a call made for a person: what they can see is checked by
// the secrets.v1 provider, which calls as itself.
func (p *Provider) guard(h handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if len(r.Header.Values("X-Kigumi-Identity")) > 0 {
			writeError(w, http.StatusForbidden, "forbidden", "only the secrets.v1 provider can call this, as itself")
			return
		}
		cs := p.conns.Load()
		if cs == nil {
			writeError(w, http.StatusServiceUnavailable, "not_configured", "the plugin is starting; try again")
			return
		}
		h(w, r, *cs)
	}
}

func (p *Provider) listConnections(w http.ResponseWriter, r *http.Request, conns map[string]*conn) {
	type item struct {
		Name             string         `json:"name"`
		Type             string         `json:"type"`
		Title            string         `json:"title"`
		URL              string         `json:"url,omitempty"`
		SignInCommand    string         `json:"signInCommand,omitempty"`
		ChecksProperties bool           `json:"checksProperties"`
		Parameters       map[string]any `json:"parameters"`
	}
	items := make([]item, 0, len(conns))
	for _, c := range conns {
		props, required := map[string]any{}, []string{}
		for _, prm := range c.Parameters {
			s := map[string]any{"type": "string", "description": prm.Description}
			if prm.Pattern != nil {
				s["pattern"] = prm.Pattern.String()
			}
			if d := c.Defaults[prm.Name]; d != "" {
				s["default"] = d
			} else if prm.Required {
				required = append(required, prm.Name)
			}
			props[prm.Name] = s
		}
		items = append(items, item{c.Name, c.Type, c.Title, c.URL, c.SignInCommand, c.ChecksProperties,
			map[string]any{"type": "object", "additionalProperties": false, "properties": props, "required": required}})
	}
	slices.SortFunc(items, func(a, b item) int { return strings.Compare(a.Name, b.Name) })
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// NotGranted is the code of the 503 for a store whose owner the plugin may
// not read: unlike other 503s it lasts until someone grants it.
const NotGranted = "plugin_not_granted"

// find reads the store ref names from the catalog and holds it to its
// connection's limits, or answers the request. bad is a store outside them.
func (p *Provider) find(w http.ResponseWriter, r *http.Request, conns map[string]*conn, ref string) (c *conn, st Store, bad *NotReadyError, ok bool) {
	full, err := speccatalog.ParseRef(ref, "secretstore")
	if err != nil || !strings.HasPrefix(full, "secretstore:") {
		writeError(w, http.StatusBadRequest, "bad_request", "store must be a SecretStore's ref, such as secretstore:default/payments-prod")
		return nil, st, nil, false
	}
	raw, err := p.catalog.ReadAsPlugin(r.Context(), full)
	switch {
	case errors.Is(err, catalog.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "no such SecretStore")
		return nil, st, nil, false
	case err != nil:
		slog.WarnContext(r.Context(), "cannot read a SecretStore from the catalog", "store", full, "err", err)
		writeError(w, http.StatusServiceUnavailable, "catalog_unavailable", "the catalog is unavailable right now")
		return nil, st, nil, false
	}
	var e struct {
		Spec storeSpec `json:"spec"`
	}
	if err := json.Unmarshal(raw, &e); err != nil {
		slog.WarnContext(r.Context(), "cannot read a SecretStore's spec", "store", full)
		writeError(w, http.StatusServiceUnavailable, "catalog_unavailable", "the SecretStore can't be read right now")
		return nil, st, nil, false
	}
	if e.Spec.Owner == "" {
		// A store has an owner, so the catalog left out one the plugin may
		// not read. The limits go by it: without it the store isn't used.
		slog.WarnContext(r.Context(), "the plugin needs catalog.entity.read on the group that owns a SecretStore", "store", full)
		writeError(w, http.StatusServiceUnavailable, NotGranted, "The plugin that connects this store doesn't have access to the store's owner in the catalog. Ask an administrator.")
		return nil, st, nil, false
	}
	if c = conns[e.Spec.Connection]; c == nil {
		writeError(w, http.StatusNotFound, "no_connection", "the SecretStore's connection isn't one of this plugin's")
		return nil, st, nil, false
	}
	st, bad = c.resolve(full, e.Spec)
	st.Ref = full
	return c, st, bad, true
}

// ready is find for a request the backend answers: a store that is not
// ready is answered 409.
func (p *Provider) ready(w http.ResponseWriter, r *http.Request, conns map[string]*conn, ref string) (*conn, Store, bool) {
	c, st, bad, ok := p.find(w, r, conns, ref)
	if !ok {
		return nil, st, false
	}
	if bad != nil {
		writeError(w, http.StatusConflict, "not_ready", bad.Message)
		return nil, st, false
	}
	if err := p.check(r.Context(), c, st); err != nil {
		p.failed(w, r, c, st, err)
		return nil, st, false
	}
	return c, st, true
}

// checkOf is the kept check of the store's place. Two stores of one place
// share it: whether the backend lets the plugin in is the same for both.
func (c *conn) checkOf(st Store) *check {
	b, _ := json.Marshal([]any{st.Path, st.Parameters}) // maps in key order
	c.mu.Lock()
	defer c.mu.Unlock()
	k := c.checks[string(b)]
	if k == nil {
		if len(c.checks) > 5000 {
			clear(c.checks)
		}
		k = &check{}
		c.checks[string(b)] = k
	}
	return k
}

// check asks Backend.Ready, or answers what it did a moment ago.
func (p *Provider) check(ctx context.Context, c *conn, st Store) error {
	k := c.checkOf(st)
	k.mu.Lock()
	defer k.mu.Unlock()
	if p.now().Before(k.until) {
		return k.err
	}
	ask, cancel := context.WithTimeout(ctx, askTime)
	defer cancel()
	err := c.Backend.Ready(ask, st)
	if ctx.Err() != nil {
		return ctx.Err() // the caller went away: nothing was learned
	}
	k.keep(p.now(), err)
	return err
}

func (k *check) keep(now time.Time, err error) {
	k.err, k.until = err, now.Add(readyFor)
	var nr *NotReadyError
	switch {
	case errors.As(err, &nr) && nr.Reason == CanReadValues:
		k.until = now.Add(tooStrongFor)
	case err != nil:
		k.until = now.Add(notReadyFor)
	}
}

// learn takes what a call after Ready showed of the whole store: values
// that are open close it, and a backend that failed is asked anew. A folder
// that is refused says nothing of the others.
func (p *Provider) learn(c *conn, st Store, err error) {
	var nr *NotReadyError
	var le *LimitedError
	k := c.checkOf(st)
	k.mu.Lock()
	defer k.mu.Unlock()
	switch {
	case errors.As(err, &nr):
		if nr.Reason == CanReadValues {
			k.keep(p.now(), err)
		}
	case !errors.As(err, &le) && k.err == nil:
		k.until = time.Time{}
	}
}

// failed answers a backend that refused or failed.
func (p *Provider) failed(w http.ResponseWriter, r *http.Request, c *conn, st Store, err error) {
	var nr *NotReadyError
	var le *LimitedError
	switch {
	case errors.As(err, &nr):
		writeError(w, http.StatusConflict, "not_ready", nr.Message)
	case errors.As(err, &le):
		w.Header().Set("Retry-After", strconv.Itoa(max(1, int(math.Ceil(le.After.Seconds())))))
		writeError(w, http.StatusTooManyRequests, "rate_limited", c.Title+" limits calls right now; try again soon")
	default:
		slog.WarnContext(r.Context(), "secret backend failed", "connection", c.Name, "store", st.Ref, "err", err)
		// Not a 502, which core counts as this plugin failing: after a few it
		// would stop calling it for the stores of other connections too.
		writeError(w, http.StatusServiceUnavailable, "store_unavailable", c.Title+" is unavailable right now")
	}
}

func (p *Provider) getStore(w http.ResponseWriter, r *http.Request, conns map[string]*conn) {
	c, st, bad, ok := p.find(w, r, conns, r.URL.Query().Get("store"))
	if !ok {
		return
	}
	ans := map[string]any{"store": st.Ref, "connection": c.Name, "state": "ready"}
	var err error
	if bad != nil {
		err = bad
	} else {
		ans["location"] = c.Backend.Place(st)
		if u := c.Backend.FolderURL(st, ""); u != "" {
			ans["url"] = u
		}
		err = p.check(r.Context(), c, st)
	}
	var nr *NotReadyError
	switch {
	case err == nil:
	case errors.As(err, &nr):
		ans["state"], ans["reason"], ans["message"] = "notReady", nr.Reason, cut(nr.Message, 500)
	default:
		slog.WarnContext(r.Context(), "secret backend failed", "connection", c.Name, "store", st.Ref, "err", err)
		ans["state"], ans["reason"], ans["message"] = "unavailable", Unreachable, c.Title+" is unavailable right now."
	}
	writeJSON(w, http.StatusOK, ans)
}

func (p *Provider) checkStores(w http.ResponseWriter, r *http.Request, conns map[string]*conn) {
	var in struct {
		Stores []struct {
			Ref  string          `json:"ref"`
			Spec json.RawMessage `json:"spec"`
		} `json:"stores"`
	}
	if !decode(w, r, &in) {
		return
	}
	if len(in.Stores) == 0 || len(in.Stores) > maxNames {
		writeError(w, http.StatusBadRequest, "bad_request", "stores has 1 to 100 items")
		return
	}
	type problem struct {
		Field   string `json:"field,omitempty"`
		Message string `json:"message"`
	}
	type item struct {
		Ref      string    `json:"ref"`
		Problems []problem `json:"problems"`
	}
	items := []item{}
	for _, s := range in.Stores {
		var sp storeSpec
		if err := json.Unmarshal(s.Spec, &sp); err != nil {
			items = append(items, item{s.Ref, []problem{{"spec", "The spec isn't a SecretStore's."}}})
			continue
		}
		c := conns[sp.Connection]
		if c == nil {
			// Another provider's, or nobody's, which the caller knows.
			continue
		}
		if _, bad := c.resolve(s.Ref, sp); bad != nil {
			items = append(items, item{s.Ref, []problem{{bad.Field, cut(bad.Message, 500)}}})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// names decodes a request's secrets and checks that each stays under the
// store.
func names(w http.ResponseWriter, r *http.Request) (store string, ns []Name, ok bool) {
	var in struct {
		Store   string `json:"store"`
		Secrets []Name `json:"secrets"`
	}
	if !decode(w, r, &in) {
		return "", nil, false
	}
	if len(in.Secrets) == 0 || len(in.Secrets) > maxNames {
		writeError(w, http.StatusBadRequest, "bad_request", "secrets has 1 to 100 items")
		return "", nil, false
	}
	for i, n := range in.Secrets {
		msg := speccatalog.CheckSecretPath(n.Key)
		if len(n.Key) > maxKey {
			msg = "at most 512 bytes"
		}
		if msg != "" {
			writeError(w, http.StatusBadRequest, "bad_path", "secrets["+strconv.Itoa(i)+"].key: "+msg)
			return "", nil, false
		}
		if len(n.Property) > 256 {
			writeError(w, http.StatusBadRequest, "bad_request", "secrets["+strconv.Itoa(i)+"].property is at most 256 characters")
			return "", nil, false
		}
	}
	return in.Store, in.Secrets, true
}

func (p *Provider) lookup(w http.ResponseWriter, r *http.Request, conns map[string]*conn) {
	ref, ns, ok := names(w, r)
	if !ok {
		return
	}
	c, st, ok := p.ready(w, r, conns, ref)
	if !ok {
		return
	}
	items, err := c.ask(r.Context(), st, ns, true)
	if err != nil {
		p.learn(c, st, err)
		p.failed(w, r, c, st, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// ask is Backend.Lookup in the time it has, answering for each name.
func (c *conn) ask(ctx context.Context, st Store, ns []Name, detail bool) ([]Secret, error) {
	ctx, cancel := context.WithTimeout(ctx, askTime)
	defer cancel()
	items, err := c.Backend.Lookup(ctx, st, ns, detail)
	if err != nil {
		return nil, err
	}
	if len(items) != len(ns) {
		return nil, errors.New("the backend answered for other secrets than asked")
	}
	return items, nil
}

func (p *Provider) locate(w http.ResponseWriter, r *http.Request, conns map[string]*conn) {
	ref, ns, ok := names(w, r)
	if !ok {
		return
	}
	c, st, bad, ok := p.find(w, r, conns, ref)
	if !ok {
		return
	}
	if bad != nil {
		writeError(w, http.StatusConflict, "not_ready", bad.Message)
		return
	}
	items := make([]map[string]string, len(ns))
	for i, n := range ns {
		items[i] = c.Backend.Location(st, n)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// entry is an item of a folder. Folders sort first, then by name.
type entry struct {
	Type   string  `json:"type"`
	Name   string  `json:"name"`
	Secret *Secret `json:"secret,omitempty"`
}

func (e entry) compare(o entry) int {
	if c := strings.Compare(e.Type, o.Type); c != 0 { // folder before secret
		return c
	}
	return strings.Compare(e.Name, o.Name)
}

func (p *Provider) list(w http.ResponseWriter, r *http.Request, conns map[string]*conn) {
	q := r.URL.Query()
	folder, find := q.Get("path"), strings.ToLower(q.Get("q"))
	if folder != "" {
		msg := speccatalog.CheckSecretPath(folder)
		if len(folder) > maxKey {
			msg = "at most 512 bytes"
		}
		if msg != "" {
			writeError(w, http.StatusBadRequest, "bad_path", "path: "+msg)
			return
		}
	}
	limit := defaultLimit
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 100 {
			writeError(w, http.StatusBadRequest, "bad_request", "limit is 1 to 100")
			return
		}
		limit = n
	}
	var after *entry
	if v := q.Get("cursor"); v != "" {
		b, err := base64.RawURLEncoding.DecodeString(v)
		typ, name, ok := strings.Cut(string(b), "/")
		if err != nil || !ok || name == "" || typ != "folder" && typ != "secret" {
			writeError(w, http.StatusBadRequest, "bad_request", "cursor isn't one this list gave")
			return
		}
		after = &entry{Type: typ, Name: name}
	}
	c, st, ok := p.ready(w, r, conns, q.Get("store"))
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), askTime)
	defer cancel()
	l, err := c.Backend.List(ctx, st, folder)
	if err != nil {
		p.learn(c, st, err)
		p.failed(w, r, c, st, err)
		return
	}
	in := func(name string) string {
		if folder == "" {
			return name
		}
		return folder + "/" + name
	}
	var all []entry
	add := func(typ string, names []string) {
		for _, n := range names {
			if len(in(n)) > maxKey || strings.Contains(n, "/") || speccatalog.CheckSecretPath(n) != "" {
				l.Truncated = true // one that cannot be asked for by its path
				continue
			}
			if !strings.Contains(strings.ToLower(n), find) {
				continue
			}
			all = append(all, entry{Type: typ, Name: n})
		}
	}
	add("folder", l.Folders)
	add("secret", l.Secrets)
	slices.SortFunc(all, entry.compare)
	all = slices.CompactFunc(all, func(a, b entry) bool { return a.compare(b) == 0 })
	if after != nil {
		all = slices.DeleteFunc(all, func(e entry) bool { return e.compare(*after) <= 0 })
	}
	ans := map[string]any{"path": folder}
	if u := c.Backend.FolderURL(st, folder); u != "" {
		ans["url"] = u
	}
	if l.Truncated {
		ans["truncated"] = true
	}
	if len(all) > limit {
		all = all[:limit]
		last := all[limit-1]
		ans["nextCursor"] = base64.RawURLEncoding.EncodeToString([]byte(last.Type + "/" + last.Name))
	}
	var ns []Name
	for _, e := range all {
		if e.Type == "secret" {
			ns = append(ns, Name{Key: in(e.Name)})
		}
	}
	if len(ns) > 0 {
		secrets, err := c.ask(ctx, st, ns, false)
		if err != nil {
			p.learn(c, st, err)
			p.failed(w, r, c, st, err)
			return
		}
		for i := range all {
			if all[i].Type == "secret" {
				all[i].Secret, secrets = &secrets[0], secrets[1:]
			}
		}
	}
	if all == nil {
		all = []entry{}
	}
	ans["items"] = all
	writeJSON(w, http.StatusOK, ans)
}

func cut(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	b, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if err == nil && len(b) > maxBody {
		err = errors.New("too large")
	}
	if err == nil {
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.DisallowUnknownFields()
		if err = dec.Decode(v); err == nil && dec.More() {
			err = errors.New("trailing data")
		}
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "the body isn't valid JSON for this request")
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, code int, errCode, msg string) {
	writeJSON(w, code, map[string]any{"error": map[string]string{"code": errCode, "message": msg}})
}
