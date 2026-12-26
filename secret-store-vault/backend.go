package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/secretstore"
)

const (
	// maxFolder is the most names listed of a folder.
	maxFolder = 10000
	// rotateBy is the custom metadata key that says when a secret should be
	// changed: Vault's key-value engine has no setting of its own for it.
	rotateBy = "rotate-by"
	// probe stands for any secret of a store when its policy is checked.
	probe = "kigumi-access-check"
)

// backend is a connection's secretstore.Backend.
type backend struct {
	*vault
	conf *connectionConfig
}

func mount(st secretstore.Store) string { return st.Parameters["mount"] }
func role(st secretstore.Store) string  { return st.Parameters["role"] }

// api is the path of a key-value engine's own part (data, metadata or
// subkeys) for p, a whole path in it.
func api(st secretstore.Store, part, p string) string {
	if p == "" {
		return mount(st) + "/" + part
	}
	return mount(st) + "/" + part + "/" + p
}

var errCanRead = secretstore.NotReady(secretstore.CanReadValues,
	"kigumi's role in Vault can read or change the values here, so kigumi doesn't use it. Ask an administrator to limit it to metadata and subkeys.")

// Ready checks, in order: the mount is a key-value engine of version 2, the
// role gets names and dates, and it does not get values.
func (b *backend) Ready(ctx context.Context, st secretstore.Store) error {
	// The policy first: Vault answers about a mount only to a role that can
	// use something in it, so a refusal there would say less.
	under := st.Join(probe)
	names, one, keys := api(st, "metadata", st.Path)+"/", api(st, "metadata", under), api(st, "subkeys", under)
	caps, err := b.harmless(ctx, st, []string{st.Path, under}, names)
	if err != nil {
		return err
	}

	var m struct {
		Data struct {
			Path    string            `json:"path"`
			Type    string            `json:"type"`
			Options map[string]string `json:"options"`
		} `json:"data"`
	}
	noAccess := secretstore.NotReady(secretstore.NoAccess, "kigumi's role in Vault can't see the names and dates of the secrets here. Ask an administrator to allow list and read on %s/metadata, and read on %s/subkeys, for this path.", mount(st), mount(st))
	err = b.call(ctx, role(st), "mount", http.MethodGet, "sys/internal/ui/mounts/"+escape(mount(st)), nil, &m)
	switch s := status(err); {
	case s == http.StatusForbidden || s == http.StatusNotFound:
		return noAccess // or no such mount: Vault doesn't tell them apart
	case err != nil:
		return err
	case strings.Trim(m.Data.Path, "/") != mount(st):
		// Vault answers with the mount that a longer path is in.
		return secretstore.NotReady(secretstore.BadParameter, "%s isn't a mount in Vault.", mount(st))
	case m.Data.Type != "kv" || m.Data.Options["version"] != "2":
		return secretstore.NotReady(secretstore.Unsupported, "%s isn't a key-value engine of version 2, the only one kigumi works with.", mount(st))
	}
	if !slices.Contains(caps[names], "list") || !slices.Contains(caps[one], "read") || !slices.Contains(caps[keys], "read") {
		return noAccess
	}
	return nil
}

// version is what the metadata says of one version of a secret.
type version struct {
	Created   string `json:"created_time"`
	Deletion  string `json:"deletion_time"`
	Destroyed bool   `json:"destroyed"`
}

// harmless has Vault say what the role can do with the secrets at paths,
// whole paths in the engine, and at more, paths of its API; and fails with
// CanReadValues when that is more than seeing names and dates. Vault answers
// for these paths alone, so whatever is asked for is checked again.
func (b *backend) harmless(ctx context.Context, st secretstore.Store, paths []string, more ...string) (map[string][]string, error) {
	fine := map[string][]string{"metadata": {"deny", "read", "list", "scan"}, "subkeys": {"deny", "read", "list"},
		"data": {"deny", "list"}, "delete": {"deny"}, "undelete": {"deny"}, "destroy": {"deny"}}
	ask := slices.Clone(more)
	for _, p := range paths {
		for part := range fine {
			ask = append(ask, api(st, part, p))
		}
	}
	slices.Sort(ask)
	ask = slices.Compact(ask)
	caps, err := b.capabilities(ctx, role(st), ask)
	if status(err) == http.StatusForbidden {
		return nil, secretstore.NotReady(secretstore.NoAccess, "kigumi's role in Vault can't check its own access. Ask an administrator to allow update on sys/capabilities-self.")
	}
	if err != nil {
		return nil, err
	}
	for p, cs := range caps {
		part, _, _ := strings.Cut(strings.TrimPrefix(p, mount(st)+"/"), "/")
		for _, c := range cs {
			if !slices.Contains(fine[part], c) {
				return nil, errCanRead
			}
		}
	}
	return caps, nil
}

func (b *backend) Lookup(ctx context.Context, st secretstore.Store, names []secretstore.Name, detail bool) ([]secretstore.Secret, error) {
	// A policy can open a single secret's value, which Ready's check of any
	// name does not see.
	paths := make([]string, 0, len(names))
	for _, n := range names {
		paths = append(paths, st.Join(n.Key))
	}
	if _, err := b.harmless(ctx, st, paths); err != nil {
		return nil, err
	}

	out := make([]secretstore.Secret, len(names))
	errs := make([]error, len(names))
	var wg sync.WaitGroup
	for i, n := range names {
		wg.Go(func() { out[i], errs[i] = b.secret(ctx, st, n, detail) })
	}
	wg.Wait()
	// One that failed is unavailable; when all did, Vault is.
	failed := 0
	for i, err := range errs {
		if err != nil {
			failed++
			out[i] = b.named(st, names[i], secretstore.Unavailable)
		}
	}
	if failed == len(names) {
		return nil, errs[0]
	}
	return out, nil
}

// named is a secret of which only its name and state are known.
func (b *backend) named(st secretstore.Store, n secretstore.Name, state string) secretstore.Secret {
	return secretstore.Secret{Key: n.Key, Property: n.Property, State: state}
}

func (b *backend) secret(ctx context.Context, st secretstore.Store, n secretstore.Name, detail bool) (secretstore.Secret, error) {
	var m struct {
		Data struct {
			Created  string             `json:"created_time"`
			Current  int                `json:"current_version"`
			Versions map[string]version `json:"versions"`
			Custom   map[string]string  `json:"custom_metadata"`
		} `json:"data"`
	}
	full := st.Join(n.Key)
	err := b.call(ctx, role(st), "metadata", http.MethodGet, escape(api(st, "metadata", full)), nil, &m)
	switch status(err) {
	case http.StatusNotFound:
		return b.named(st, n, secretstore.Missing), nil
	case http.StatusForbidden:
		return b.named(st, n, secretstore.NotAllowed), nil
	}
	if err != nil {
		return secretstore.Secret{}, err
	}
	cur, ok := m.Data.Versions[strconv.Itoa(m.Data.Current)]
	if m.Data.Current == 0 || !ok { // only metadata was written, never a value
		return b.named(st, n, secretstore.Missing), nil
	}
	s := b.named(st, n, secretstore.Found)
	s.Version = strconv.Itoa(m.Data.Current)
	s.CreatedAt, s.ChangedAt = date(m.Data.Created), date(cur.Created)
	s.RotateBy = date(m.Data.Custom[rotateBy])
	s.URL = b.secretURL(st, full)
	if cur.Deletion != "" {
		end := date(cur.Deletion)
		if end == nil {
			return secretstore.Secret{}, errors.New("vault's deletion_time isn't a time")
		}
		if end.After(b.now()) { // a time ahead is when it will end
			s.ExpiresAt = end
		} else {
			s.State = secretstore.Deleted
		}
	}
	if cur.Destroyed {
		s.State = secretstore.Deleted
	}
	if s.State == secretstore.Deleted {
		return s, nil
	}
	s.ReadCommand = b.readCommand(st, full, n.Property)
	if !detail {
		return s, nil
	}

	// The names of its properties: Vault answers this with null for every
	// value.
	var k struct {
		Data struct {
			Subkeys map[string]json.RawMessage `json:"subkeys"`
		} `json:"data"`
	}
	err = b.call(ctx, role(st), "subkeys", http.MethodGet, escape(api(st, "subkeys", full))+"?depth=1", nil, &k)
	switch status(err) {
	case http.StatusNotFound: // deleted between the two calls
		s.State, s.ReadCommand = secretstore.Deleted, ""
		return s, nil
	case http.StatusForbidden:
		return b.named(st, n, secretstore.NotAllowed), nil
	}
	if err != nil {
		return secretstore.Secret{}, err
	}
	for p := range k.Data.Subkeys {
		if len(p) <= 256 {
			s.Properties = append(s.Properties, p)
		}
	}
	slices.Sort(s.Properties)
	s.Properties = s.Properties[:min(len(s.Properties), 100)]
	if n.Property != "" {
		if _, ok := k.Data.Subkeys[n.Property]; !ok {
			s.State, s.ReadCommand = secretstore.PropertyMissing, b.readCommand(st, full, "")
		}
	}
	return s, nil
}

// date is a time Vault or a person wrote, nil when it is none. A day alone
// is its start, in UTC.
func date(s string) *time.Time {
	for _, layout := range []string{time.RFC3339Nano, time.DateOnly} {
		if t, err := time.Parse(layout, strings.TrimSpace(s)); err == nil && !t.IsZero() {
			t = t.UTC().Truncate(time.Second)
			return &t
		}
	}
	return nil
}

func (b *backend) List(ctx context.Context, st secretstore.Store, folder string) (secretstore.Listing, error) {
	var l secretstore.Listing
	var out struct {
		Data struct {
			Keys []string `json:"keys"`
		} `json:"data"`
	}
	// The policy can open values in this folder alone.
	if _, err := b.harmless(ctx, st, []string{st.Join(folder), st.Join(strings.TrimPrefix(folder+"/"+probe, "/"))}); err != nil {
		return l, err
	}
	err := b.call(ctx, role(st), "list", http.MethodGet, escape(api(st, "metadata", st.Join(folder)))+"/?list=true", nil, &out)
	switch status(err) {
	case http.StatusNotFound:
		return l, nil
	case http.StatusForbidden:
		return l, secretstore.NotReady(secretstore.NoAccess, "kigumi's role in Vault can't list this folder. Ask an administrator to allow list on it.")
	}
	if err != nil {
		return l, err
	}
	if len(out.Data.Keys) > maxFolder {
		out.Data.Keys, l.Truncated = out.Data.Keys[:maxFolder], true
	}
	for _, k := range out.Data.Keys {
		if name, ok := strings.CutSuffix(k, "/"); ok {
			l.Folders = append(l.Folders, name)
		} else {
			l.Secrets = append(l.Secrets, k)
		}
	}
	return l, nil
}

func (b *backend) Location(st secretstore.Store, n secretstore.Name) map[string]string {
	l := map[string]string{"type": b.conf.Type, "address": b.address, "mount": mount(st), "path": st.Join(n.Key)}
	if b.namespace != "" {
		l["namespace"] = b.namespace
	}
	if n.Property != "" {
		l["property"] = n.Property
	}
	return l
}

func (b *backend) Place(st secretstore.Store) []string {
	parts := []string{mount(st)}
	if st.Path != "" {
		parts = append(parts, strings.Split(st.Path, "/")...)
	}
	if len(parts) > 40 {
		parts = append(parts[:39], strings.Join(parts[39:], "/"))
	}
	return parts
}

// page is an address in Vault's own pages: rest, escaped, in the mount's,
// which is one part also when it has a / in it.
func (b *backend) page(st secretstore.Store, rest string) string {
	u := b.conf.url() + "/ui/vault/secrets/" + onePart(mount(st)) + "/" + rest
	if b.namespace != "" {
		u += "?namespace=" + escape(b.namespace)
	}
	if len(u) > 2048 {
		return ""
	}
	return u
}

func (b *backend) FolderURL(st secretstore.Store, folder string) string {
	p := st.Join(folder)
	list := "kv/list"
	if b.conf.Type == typeOpenBao {
		list = "list"
	}
	if p != "" {
		list += "/" + escape(p) + "/"
	}
	return b.page(st, list)
}

func onePart(p string) string { return strings.ReplaceAll(escape(p), "/", "%2F") }

func (b *backend) secretURL(st secretstore.Store, full string) string {
	if b.conf.Type == typeOpenBao {
		return b.page(st, "show/"+escape(full))
	}
	return b.page(st, "kv/"+onePart(full)+"/details")
}

// cli is the backend's own command.
func (c *connectionConfig) cli() string {
	if c.Type == typeOpenBao {
		return "bao"
	}
	return "vault"
}

func (b *backend) readCommand(st secretstore.Store, full, property string) string {
	// Shells differ on \ in quotes (fish takes it as an escape), and a
	// terminal acts on control characters: no command is better than one that
	// does something else when it is pasted.
	if strings.ContainsFunc(mount(st)+property+full, func(r rune) bool { return r == '\\' || unicode.IsControl(r) }) {
		return ""
	}
	cmd := b.conf.cli() + " kv get -mount=" + quote(mount(st))
	if property != "" {
		cmd += " -field=" + quote(property)
	}
	cmd += " -- " + quote(full)
	if len(cmd) > 2000 {
		return ""
	}
	return cmd
}

// signInCommand is what a person runs once, before a readCommand.
func (c *connectionConfig) signInCommand() string {
	env := map[string]string{"vault": "VAULT", "bao": "BAO"}[c.cli()]
	cmd := "export " + env + "_ADDR=" + quote(c.url())
	if c.Namespace != "" {
		cmd += " " + env + "_NAMESPACE=" + quote(c.Namespace)
	}
	if c.UserLogin == nil {
		return cmd
	}
	cmd += " && " + c.cli() + " login -method=" + quote(c.UserLogin.Method)
	if c.UserLogin.Path != "" {
		cmd += " -path=" + quote(c.UserLogin.Path)
	}
	if c.UserLogin.Role != "" {
		cmd += " role=" + quote(c.UserLogin.Role)
	}
	return cmd
}

// quote is s as one word of a shell, whatever it holds.
func quote(s string) string {
	if s != "" && !strings.ContainsFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("/._-:", r))
	}) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
