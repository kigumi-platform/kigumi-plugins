package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/audit"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/core"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/permissions"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/secretstore"
	speccatalog "kigumi.sadman.xyz/kigumi/spec/catalog"
)

const (
	defaultLimit = 25
	maxLimit     = 100
	maxUsedBy    = 20
	// maxReads bounds the entities one answer reads for the person, to say
	// who uses the secrets.
	maxReads = 200
	parallel = 8
	maxItems = 200 // what an entity's answers hold
)

// The states and warnings secrets.v1 adds to secret-store.v1's.
const (
	notUsable       = "notUsable"
	expiring        = "expiring"
	expired         = "expired"
	rotationOverdue = "rotationOverdue"
)

// secretView is secrets.v1's Secret.
type secretView struct {
	secretstore.Secret
	Warning    string     `json:"warning,omitempty"`
	Message    string     `json:"message,omitempty"`
	CheckedAt  *time.Time `json:"checkedAt,omitempty"`
	Stale      bool       `json:"stale,omitempty"`
	UsedBy     []string   `json:"usedBy,omitempty"`
	UsedByMore bool       `json:"usedByMore,omitempty"`
}

// view adds what a person has to do about a secret.
func (s *server) view(a answered) secretView {
	v := secretView{Secret: a.Secret, Stale: a.stale}
	if !a.at.IsZero() {
		at := a.at
		v.CheckedAt = &at
	}
	now := s.now()
	switch v.State {
	case secretstore.Missing:
		v.Message = "This secret isn't in the store. Add it there, or correct the key."
	case secretstore.Deleted:
		v.Message = "Its latest version was deleted. Restore it, or write a new one in the store."
		if v.ExpiresAt != nil && !v.ExpiresAt.After(now) {
			v.Warning, v.Message = expired, "It has expired. Write a new version in the store."
		}
	case secretstore.PropertyMissing:
		v.Message = "This secret doesn't have the property " + strconv.Quote(v.Property) + "."
	case secretstore.NotAllowed:
		v.Message = "kigumi doesn't have permission to look up this secret. Ask an administrator."
	case secretstore.Unavailable:
		v.Message = "Couldn't look up this secret right now. Try again."
	case secretstore.Found:
		switch {
		case v.ExpiresAt != nil && !v.ExpiresAt.After(now):
			v.Warning, v.Message = expired, "It has expired. Write a new version in the store."
		case v.ExpiresAt != nil && v.ExpiresAt.Sub(now) <= s.cfg.Load().expiryWarning:
			v.Warning, v.Message = expiring, "It expires soon. Write a new version in the store."
		case v.RotateBy != nil && !v.RotateBy.After(now):
			v.Warning, v.Message = rotationOverdue, "It's past the date it should be changed."
		}
	}
	return v
}

func unusable(r named, why string) secretView {
	return secretView{Secret: secretstore.Secret{Key: r.Key, Property: r.Prop, State: notUsable}, Message: why}
}

// person is the identity a call is for; these operations have no answer for
// a plugin itself.
func person(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.Header.Get(core.IdentityHeader)
	if id == "" {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "this is answered for a person; send their X-Kigumi-Identity")
		return "", false
	}
	return id, true
}

// catalogFailed answers a request the catalog could not be asked for.
func catalogFailed(w http.ResponseWriter, r *http.Request, err error) {
	var ce *catalog.Error
	switch {
	case errors.Is(err, catalog.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "there's no such entity, or you don't have access to it")
	case errors.As(err, &ce) && ce.Status == http.StatusUnauthorized:
		writeError(w, http.StatusUnauthorized, "unauthenticated", "sign in again")
	case errors.Is(err, catalog.ErrIncomplete):
		slog.WarnContext(r.Context(), "the plugin needs catalog.entity.read on every entity that names a secret, and on what those refer to", "err", err)
		writeError(w, http.StatusServiceUnavailable, "plugin_not_granted", "The secrets plugin doesn't have access to this entity. Ask an administrator.")
	default:
		slog.WarnContext(r.Context(), "cannot read the catalog", "err", err)
		writeError(w, http.StatusServiceUnavailable, "catalog_unavailable", "the catalog is unavailable right now")
	}
}

func permissionFailed(w http.ResponseWriter, r *http.Request, err error) {
	slog.WarnContext(r.Context(), "cannot check permissions", "err", err)
	writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "permissions can't be checked right now")
}

// canSee answers which of the stores the person has secrets.secret.discover
// on.
func (s *server) canSee(ctx context.Context, id string, stores []string) (map[string]bool, error) {
	return s.allowed(ctx, id, permissions.SecretsSecretDiscover, stores)
}

// allowed answers which of the stores the person has permission on.
func (s *server) allowed(ctx context.Context, id, permission string, stores []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(stores) == 0 {
		return out, nil
	}
	checks := make([]authz.Check, len(stores))
	for i, st := range stores {
		checks[i] = authz.Check{Permission: permission, Resource: &authz.Resource{Type: "catalog-entity", Ref: st}}
	}
	allow, err := s.authz.AllowedBatch(ctx, id, checks)
	if err != nil {
		return nil, err
	}
	for i, st := range stores {
		out[st] = allow[i]
	}
	return out, nil
}

var refRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*:[a-z0-9._-]+/[a-z0-9._-]+$`)

// refParam reads a full ref from the query, in lower case.
func refParam(w http.ResponseWriter, r *http.Request, name, example string) (string, bool) {
	v := strings.ToLower(r.URL.Query().Get(name))
	if len(v) > 300 || !refRE.MatchString(v) {
		writeError(w, http.StatusBadRequest, "bad_request", name+" must be a full ref, such as "+example)
		return "", false
	}
	return v, true
}

func limitParam(w http.ResponseWriter, r *http.Request) (int, bool) {
	v := r.URL.Query().Get("limit")
	if v == "" {
		return defaultLimit, true
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 || n > maxLimit {
		writeError(w, http.StatusBadRequest, "bad_request", "limit is 1 to 100")
		return 0, false
	}
	return n, true
}

// each runs fn for 0 to n-1, a few at a time.
func each(n int, fn func(i int)) {
	var wg sync.WaitGroup
	slots := make(chan struct{}, parallel)
	for i := range n {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			fn(i)
		})
	}
	wg.Wait()
}

// listStores answers the stores the person can see into.
func (s *server) listStores(w http.ResponseWriter, r *http.Request) {
	id, ok := person(w, r)
	if !ok {
		return
	}
	limit, ok := limitParam(w, r)
	if !ok {
		return
	}
	after := ""
	if c := r.URL.Query().Get("cursor"); c != "" {
		b, err := base64.RawURLEncoding.DecodeString(c)
		if after = string(b); err != nil || !refRE.MatchString(after) {
			writeError(w, http.StatusBadRequest, "bad_cursor", "cursor must be the nextCursor of the page before")
			return
		}
	}
	owner := strings.ToLower(r.URL.Query().Get("owner"))
	if owner != "" && !refRE.MatchString(owner) {
		writeError(w, http.StatusBadRequest, "bad_request", "owner must be a full ref, such as group:default/payments")
		return
	}
	x := s.loadIndex(w, r)
	if x == nil {
		return
	}
	// Those the person can read, then those of them they can see into.
	var refs []string
	complete, err := s.catalog.List(r.Context(), catalog.Query{Kind: storeKind}, id, func(raw json.RawMessage) {
		if d, err := readDocument(raw); err == nil {
			if st := x.stores[d.ref()]; st != nil && (owner == "" || st.Owner == owner) && st.Ref > after {
				refs = append(refs, st.Ref)
			}
		}
	})
	if err == nil && !complete {
		err = errors.New("the catalog hasn't read every source yet")
	}
	if err != nil {
		catalogFailed(w, r, err)
		return
	}
	see, err := s.canSee(r.Context(), id, refs)
	if err != nil {
		permissionFailed(w, r, err)
		return
	}
	refs = slices.DeleteFunc(refs, func(st string) bool { return !see[st] })
	slices.Sort(refs)
	refs = slices.Compact(refs)
	ans := map[string]any{}
	if len(refs) > limit {
		refs = refs[:limit]
		ans["nextCursor"] = base64.RawURLEncoding.EncodeToString([]byte(refs[limit-1]))
	}
	items := make([]storeHealth, len(refs))
	each(len(refs), func(i int) { items[i] = s.backends.storeOf(r.Context(), x.stores[refs[i]]) })
	ans["items"] = items
	writeJSON(w, http.StatusOK, ans)
}

// discovered records that the person listed a folder, or was refused.
func (s *server) discovered(r *http.Request, st *store, path, outcome, reason string) {
	s.record(r, st, map[string]any{"path": path}, outcome, reason)
}

// looked records that the person saw the secrets ref names, for each store
// they are in.
func (s *server) looked(r *http.Request, x *index, ref string, ans *entityAnswer) {
	var in []string
	for _, it := range ans.Items {
		in = append(in, it.Store)
	}
	for _, p := range ans.Paths {
		in = append(in, p.Store.Store)
	}
	slices.Sort(in)
	for _, st := range slices.Compact(in) {
		if x.stores[st] != nil {
			s.record(r, x.stores[st], map[string]any{"entity": ref}, audit.Success, "")
		}
	}
}

func (s *server) record(r *http.Request, st *store, data map[string]any, outcome, reason string) {
	_, rest, _ := strings.Cut(st.Ref, ":")
	ns, name, _ := strings.Cut(rest, "/")
	if reason != "" {
		data["reason"] = reason
	}
	s.audit.Report(r.Context(), r, audit.Event{Type: permissions.SecretsSecretDiscover, Outcome: outcome, Reason: reason,
		Resource: &audit.Resource{Type: "entity", Kind: "SecretStore", Namespace: ns, Name: name, Owner: st.Owner}, Data: data})
}

// listSecrets answers a folder of a store.
func (s *server) listSecrets(w http.ResponseWriter, r *http.Request) {
	id, ok := person(w, r)
	if !ok {
		return
	}
	ref, ok := refParam(w, r, "store", "secretstore:default/payments-prod")
	if !ok {
		return
	}
	limit, ok := limitParam(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	path := q.Get("path")
	if msg := speccatalog.CheckSecretPath(path); path != "" && (msg != "" || len(path) > 512) {
		if msg == "" {
			msg = "at most 512 bytes"
		}
		writeError(w, http.StatusBadRequest, "bad_path", "path: "+msg)
		return
	}
	if utf8.RuneCountInString(q.Get("q")) > 128 || len(q.Get("cursor")) > 1024 {
		writeError(w, http.StatusBadRequest, "bad_request", "q is at most 128 characters, and cursor the nextCursor of the page before")
		return
	}
	x, st := s.openStore(w, r, id, ref, path)
	if st == nil {
		return
	}
	root := ""
	if q.Get("entity") != "" {
		if root, ok = s.entityRoot(w, r, id, x, st, path); !ok {
			return
		}
	}
	ask := url.Values{"limit": {strconv.Itoa(limit)}}
	for _, k := range []string{"path", "q", "cursor"} {
		if v := q.Get(k); v != "" {
			ask.Set(k, v)
		}
	}
	l, err := s.backends.list(r.Context(), st, ask)
	if err != nil {
		listFailed(w, r, st, err)
		return
	}
	type item struct {
		Type   string      `json:"type"`
		Name   string      `json:"name"`
		Secret *secretView `json:"secret,omitempty"`
	}
	items := make([]item, len(l.Items))
	var views []*secretView
	for i, it := range l.Items {
		items[i] = item{Type: it.Type, Name: it.Name}
		if it.Secret == nil {
			continue
		}
		// The folder's page has less of each secret than a lookup of it, so
		// only a failed one takes from what is known.
		a := answered{Secret: *it.Secret, at: s.now().UTC()}
		if a.State == secretstore.Unavailable {
			a = s.backends.remember(st, secretstore.Name{Key: a.Key}, a.Secret)
		}
		v := s.view(a)
		items[i].Secret = &v
		views = append(views, &v)
	}
	if err := s.usedBy(r.Context(), id, x, st, views); err != nil {
		catalogFailed(w, r, err)
		return
	}
	s.discovered(r, st, path, audit.Success, "")
	ans := map[string]any{"store": s.backends.storeOf(r.Context(), st), "path": path, "root": root, "items": items}
	if l.URL != "" {
		ans["url"] = l.URL
	}
	if l.NextCursor != "" {
		ans["nextCursor"] = l.NextCursor
	}
	if l.Truncated {
		ans["truncated"] = true
	}
	writeJSON(w, http.StatusOK, ans)
}

// entityRoot answers which of the entity's folders path is in, the topmost,
// or the request.
func (s *server) entityRoot(w http.ResponseWriter, r *http.Request, id string, x *index, st *store, path string) (string, bool) {
	ref, ok := refParam(w, r, "entity", "component:default/payments")
	if !ok {
		return "", false
	}
	if _, err := s.catalog.ReadAs(r.Context(), ref, id); err != nil {
		catalogFailed(w, r, err)
		return "", false
	}
	e := x.entities[ref]
	root := ""
	if e != nil {
		for _, f := range e.Folders {
			if f.Store == st.Ref && path != "" && under(path, f.Path) && (root == "" || len(f.Path) < len(root)) {
				root = f.Path
			}
		}
	}
	switch {
	case root == "":
		s.discovered(r, st, path, audit.Denied, "outside_entity")
		writeError(w, http.StatusBadRequest, "bad_path", "path must be in a folder that the entity's secretPaths name")
		return "", false
	case !st.usable(e.Owner):
		s.discovered(r, st, path, audit.Denied, "not_shared")
		writeError(w, http.StatusConflict, "not_ready", cannotUse(e.Owner))
		return "", false
	}
	return root, true
}

func cannotUse(owner string) string {
	if owner == "" {
		return "The entity has no owner, so it can't use this store. Give it one."
	}
	return "The entity's owner can't use this store. Ask the store's owner to share it."
}

func listFailed(w http.ResponseWriter, r *http.Request, st *store, err error) {
	var nr *notReady
	var le *limited
	var br *badRequest
	switch {
	case errors.As(err, &nr):
		writeError(w, http.StatusConflict, "not_ready", nr.msg)
	case errors.As(err, &le):
		w.Header().Set("Retry-After", strconv.Itoa(le.after))
		writeError(w, http.StatusTooManyRequests, "rate_limited", "The store limits requests right now. Try again soon.")
	case errors.As(err, &br):
		writeError(w, http.StatusBadRequest, br.code, br.msg)
	default:
		slog.WarnContext(r.Context(), "cannot list a SecretStore", "store", st.Ref, "err", err)
		writeError(w, http.StatusServiceUnavailable, "store_unavailable", "The store is unavailable right now. Try again.")
	}
}

// usedBy fills in who uses each secret, of those the person can read. An
// outage is an error, never one they can't read.
func (s *server) usedBy(ctx context.Context, id string, x *index, st *store, views []*secretView) error {
	users := make([][]string, len(views))
	var ask []string
	for i, v := range views {
		users[i] = x.users(st.Ref, v.Key)
		ask = append(ask, users[i]...)
	}
	slices.Sort(ask)
	ask = slices.Compact(ask)
	ask = ask[:min(len(ask), maxReads)]
	can, errs := make([]bool, len(ask)), make([]error, len(ask))
	each(len(ask), func(i int) {
		_, err := s.catalog.ReadAs(ctx, ask[i], id)
		if can[i] = err == nil; !can[i] && !errors.Is(err, catalog.ErrNotFound) {
			errs[i] = err
		}
	})
	if err := errors.Join(errs...); err != nil {
		return err
	}
	for i, v := range views {
		for _, u := range users[i] {
			at, ok := slices.BinarySearch(ask, u)
			if !ok || !can[at] || len(v.UsedBy) == maxUsedBy {
				v.UsedByMore = true
				continue
			}
			v.UsedBy = append(v.UsedBy, u)
		}
	}
	return nil
}

// readEntity reads an entity as the person sees it, nil without one, and in
// full.
func (s *server) readEntity(ctx context.Context, x *index, ref, id string) (asUser, full *entity, err error) {
	read := func(raw json.RawMessage) (*entity, error) {
		d, err := readDocument(raw)
		if err != nil {
			return nil, err
		}
		if e := d.entity(x.kinds); e != nil {
			return e, nil
		}
		return &entity{Ref: ref}, nil // a kind that names no secrets
	}
	if id != "" {
		raw, err := s.catalog.ReadAs(ctx, ref, id)
		if err != nil {
			return nil, nil, err
		}
		if asUser, err = read(raw); err != nil {
			return nil, nil, err
		}
	}
	raw, err := s.catalog.ReadFull(ctx, ref)
	if err != nil {
		return nil, nil, err
	}
	full, err = read(raw)
	return asUser, full, err
}

// storesOf are the stores an entity names, without the ones the catalog
// left out for the person it was read as.
func (e *entity) storesOf() []string {
	var out []string
	for _, r := range e.Refs {
		out = append(out, r.Store)
	}
	for _, f := range e.Folders {
		out = append(out, f.Store)
	}
	slices.Sort(out)
	return slices.DeleteFunc(slices.Compact(out), func(st string) bool { return st == "" })
}

// entityItem is a secret an entity names, and folderView a folder.
type entityItem struct {
	Field  string     `json:"field"`
	Store  string     `json:"store"`
	Secret secretView `json:"secret"`
}

type folderView struct {
	Store storeHealth `json:"store"`
	Path  string      `json:"path"`
}

// entityAnswer is what secrets.v1 answers of an entity's secrets.
type entityAnswer struct {
	Items    []entityItem `json:"items"`
	Paths    []folderView `json:"paths"`
	Withheld bool         `json:"withheld"`
}

// errPermission is that permissions couldn't be checked.
var errPermission = errors.New("cannot check permissions")

// entitySecrets answers the secrets an entity names.
func (s *server) entitySecrets(w http.ResponseWriter, r *http.Request) {
	id, ok := person(w, r)
	if !ok {
		return
	}
	ref, ok := refParam(w, r, "entity", "component:default/payments")
	if !ok {
		return
	}
	x := s.loadIndex(w, r)
	if x == nil {
		return
	}
	ans, err := s.secretsOf(r.Context(), x, ref, id)
	if err != nil {
		entityFailed(w, r, err)
		return
	}
	s.looked(r, x, ref, ans)
	writeJSON(w, http.StatusOK, ans)
}

// entityFailed answers a request secretsOf failed.
func entityFailed(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, errPermission) {
		permissionFailed(w, r, err)
		return
	}
	catalogFailed(w, r, err)
}

// secretsOf reads the secrets the entity ref names, as far as the person can
// see into their stores. Its errors are the catalog's, or errPermission.
func (s *server) secretsOf(ctx context.Context, x *index, ref, id string) (*entityAnswer, error) {
	mine, e, err := s.readEntity(ctx, x, ref, id)
	if err != nil {
		return nil, err
	}
	// The catalog leaves refs to what they can't read out of the person's.
	// A store that isn't there is asked about too, and refused.
	see, err := s.canSee(ctx, id, mine.storesOf())
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errPermission, err)
	}
	items, folders, withheld := []entityItem{}, []folderView{}, false
	by := map[string][]int{} // the items to look up, by store
	for _, f := range e.Refs[:min(len(e.Refs), maxItems)] {
		st := x.stores[f.Store]
		switch {
		case !see[f.Store]:
			withheld = true
			continue
		case st == nil:
			items = append(items, entityItem{f.Field, f.Store, unusable(f, "This SecretStore isn't in the catalog.")})
		case !st.usable(e.Owner):
			items = append(items, entityItem{f.Field, f.Store, unusable(f, cannotUse(e.Owner))})
		default:
			by[f.Store] = append(by[f.Store], len(items))
			items = append(items, entityItem{f.Field, f.Store, secretView{Secret: secretstore.Secret{Key: f.Key, Property: f.Prop}}})
		}
	}
	stores := make([]string, 0, len(by))
	for st := range by {
		stores = append(stores, st)
	}
	each(len(stores), func(i int) {
		st, at := x.stores[stores[i]], by[stores[i]]
		names := make([]secretstore.Name, len(at))
		for j, k := range at {
			names[j] = secretstore.Name{Key: items[k].Secret.Key, Property: items[k].Secret.Property}
		}
		got, err := s.backends.lookup(ctx, st, names, freshFor)
		for j, k := range at {
			if got == nil {
				items[k].Secret.State, items[k].Secret.Message = notUsable, refusal(err)
				continue
			}
			items[k].Secret = s.view(got[j])
		}
	})
	for _, f := range e.Folders {
		st := x.stores[f.Store]
		h := storeHealth{Store: f.Store, State: isNotReady}
		switch {
		case !see[f.Store]:
			withheld = true
			continue
		case st == nil:
			h.Message = "This SecretStore isn't in the catalog."
		case !st.usable(e.Owner):
			h.Title, h.Owner, h.Message = st.Title, st.Owner, cannotUse(e.Owner)
		default:
			h = s.backends.storeOf(ctx, st)
		}
		folders = append(folders, folderView{h, f.Path})
	}
	return &entityAnswer{items, folders, withheld}, nil
}

// openStore is the store ref once the person may see what is in it. On nil
// it has answered. folder is where they look, for the audit trail.
func (s *server) openStore(w http.ResponseWriter, r *http.Request, id, ref, folder string) (*index, *store) {
	x := s.loadIndex(w, r)
	if x == nil {
		return nil, nil
	}
	if _, err := s.catalog.ReadAs(r.Context(), ref, id); err != nil {
		catalogFailed(w, r, err)
		return nil, nil
	}
	st := x.stores[ref]
	if st == nil {
		catalogFailed(w, r, catalog.ErrNotFound)
		return nil, nil
	}
	see, err := s.canSee(r.Context(), id, []string{ref})
	if err != nil {
		permissionFailed(w, r, err)
		return nil, nil
	}
	if !see[ref] {
		s.discovered(r, st, folder, audit.Denied, "forbidden")
		writeError(w, http.StatusForbidden, "forbidden", "You don't have permission to see the secrets in this store. Ask its owner.")
		return nil, nil
	}
	return x, st
}

// folderOf is the folder a secret is in, "" for the store's own.
func folderOf(key string) string {
	return key[:max(strings.LastIndex(key, "/"), 0)]
}

// oneSecret answers a secret of a store by its key, with the names of its
// properties, which a folder's page doesn't have.
func (s *server) oneSecret(w http.ResponseWriter, r *http.Request) {
	id, ok := person(w, r)
	if !ok {
		return
	}
	ref, ok := refParam(w, r, "store", "secretstore:default/payments-prod")
	if !ok {
		return
	}
	key := r.URL.Query().Get("key")
	msg := speccatalog.CheckSecretPath(key)
	if len(key) > 512 {
		msg = "at most 512 bytes"
	}
	if msg != "" {
		writeError(w, http.StatusBadRequest, "bad_path", "key: "+msg)
		return
	}
	folder := folderOf(key)
	_, st := s.openStore(w, r, id, ref, folder)
	if st == nil {
		return
	}
	got, err := s.backends.lookup(r.Context(), st, []secretstore.Name{{Key: key}}, freshFor)
	if len(got) != 1 {
		listFailed(w, r, st, err)
		return
	}
	s.discovered(r, st, folder, audit.Success, "")
	writeJSON(w, http.StatusOK, s.view(got[0]))
}

// refusal is why a store can't be used, for people.
func refusal(err error) string {
	var nr *notReady
	if errors.As(err, &nr) {
		return nr.msg
	}
	return "The store doesn't take this key. Correct it."
}

// locations answers where a tool finds the secrets an entity names.
func (s *server) locations(w http.ResponseWriter, r *http.Request) {
	ref, ok := refParam(w, r, "entity", "workflow:default/deploy-service")
	if !ok {
		return
	}
	x := s.loadIndex(w, r)
	if x == nil {
		return
	}
	mine, e, err := s.readEntity(r.Context(), x, ref, r.Header.Get(core.IdentityHeader))
	if err != nil {
		catalogFailed(w, r, err)
		return
	}
	type item struct {
		Field    string            `json:"field"`
		Name     string            `json:"name,omitempty"`
		Location map[string]string `json:"location,omitempty"`
		Reason   string            `json:"reason,omitempty"`
	}
	items := []item{}
	by := map[string][]int{}
	refs := e.Refs[:min(len(e.Refs), maxItems)]
	for i, f := range refs {
		it, st := item{Field: f.Field, Name: f.Name}, x.stores[f.Store]
		switch {
		case mine != nil && !slices.Contains(mine.storesOf(), f.Store):
			it.Reason = "You don't have access to its SecretStore."
		case st == nil:
			it.Reason = "Its SecretStore isn't in the catalog."
		case !st.usable(e.Owner):
			it.Reason = cannotUse(e.Owner)
		default:
			by[f.Store] = append(by[f.Store], i)
		}
		items = append(items, it)
	}
	for name, at := range by {
		names := make([]secretstore.Name, len(at))
		for j, i := range at {
			names[j] = secretstore.Name{Key: refs[i].Key, Property: refs[i].Prop}
		}
		got, err := s.backends.locate(r.Context(), x.stores[name], names)
		var nr *notReady
		var br *badRequest
		switch {
		case errors.As(err, &nr), errors.As(err, &br):
			for _, i := range at {
				items[i].Reason = refusal(err)
			}
		case err != nil:
			slog.WarnContext(r.Context(), "cannot locate secrets", "store", name, "err", err)
			writeError(w, http.StatusServiceUnavailable, "store_unavailable", "The connection of "+name+" is unavailable right now. Try again.")
			return
		default:
			for j, i := range at {
				items[i].Location = got[j]
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}
