package main

import (
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/audit"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/picker"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/secretstore"
	speccatalog "kigumi.sadman.xyz/kigumi/spec/catalog"
)

// The picker "secret" suggests the keys in a SecretStore, one folder at a
// time as the person types its path. The store is a parameter, or what
// another field of the form has.
const secretPicker = "secret"

func (s *server) listPickers(w http.ResponseWriter, r *http.Request) {
	picker.WriteAnswer(w, picker.Listing{Items: []picker.Picker{{
		ID: secretPicker, Label: "Secret", Description: "The secrets in a SecretStore, by key",
		Params: []picker.Param{
			{Name: "store", Description: "The SecretStore, as a ref such as secretstore:default/payments-prod"},
			{Name: "field", Description: "The form's field that has the SecretStore, in place of store; the field must be one the picker depends on"},
			{Name: "values", Description: "What the form has in the fields the picker depends on, as NAME=value pairs; the form sends it"},
		},
	}}})
}

// pickIn is the store a picker call is about, once the person may see into
// it; folders are where in it, for the audit trail. On nil it has answered:
// none is the answer for a store that has none
// to offer.
func (s *server) pickIn(w http.ResponseWriter, r *http.Request, id string, params url.Values, folders []string, none func(notice, waiting string)) *store {
	for name, vs := range params {
		if name != "store" && name != "field" && name != "values" || name != "values" && len(vs) != 1 {
			picker.WriteError(w, http.StatusBadRequest, "bad_param", "the picker takes store, or field and values")
			return nil
		}
	}
	ref, field := params.Get("store"), params.Get("field")
	if (ref == "") == (field == "") {
		picker.WriteError(w, http.StatusBadRequest, "bad_param", "give store, or field")
		return nil
	}
	if field != "" {
		for _, v := range params["values"] {
			if name, val, _ := strings.Cut(v, "="); name == field {
				ref = strings.TrimSpace(val)
			}
		}
		if ref == "" {
			none("Choose the secret store first.", field)
			return nil
		}
	}
	if ref = strings.ToLower(ref); len(ref) > 300 || !refRE.MatchString(ref) || !strings.HasPrefix(ref, storeKind+":") {
		if field != "" {
			none("Choose a secret store first.", field)
			return nil
		}
		picker.WriteError(w, http.StatusBadRequest, "bad_param", "store must be a full ref, such as secretstore:default/payments-prod")
		return nil
	}
	x := s.loadIndex(w, r)
	if x == nil {
		return nil
	}
	if _, err := s.catalog.ReadAs(r.Context(), ref, id); err != nil && !errors.Is(err, catalog.ErrNotFound) {
		catalogFailed(w, r, err)
		return nil
	} else if err != nil || x.stores[ref] == nil {
		none("There's no such secret store, or you don't have access to it.", "")
		return nil
	}
	see, err := s.canSee(r.Context(), id, []string{ref})
	if err != nil {
		permissionFailed(w, r, err)
		return nil
	}
	if !see[ref] {
		for _, f := range folders {
			s.discovered(r, x.stores[ref], f, audit.Denied, "forbidden")
		}
		none("You don't have permission to see the secrets in this store.", "")
		return nil
	}
	return x.stores[ref]
}

func knownPicker(w http.ResponseWriter, r *http.Request) bool {
	if r.PathValue("id") != secretPicker {
		picker.WriteError(w, http.StatusNotFound, "picker_not_found", "no picker "+strconv.Quote(r.PathValue("id")))
		return false
	}
	return true
}

func (s *server) suggest(w http.ResponseWriter, r *http.Request) {
	id, ok := picker.RequireIdentity(w, r)
	if !ok || !knownPicker(w, r) {
		return
	}
	req, err := picker.ParseSuggest(r)
	if err != nil {
		picker.Reject(w, err)
		return
	}
	// What is before the last / is a folder, and the rest a part of a name.
	folder, part := folderOf(req.Q), req.Q[strings.LastIndex(req.Q, "/")+1:]
	if folder != "" && (speccatalog.CheckSecretPath(folder) != "" || len(folder) > 512) || utf8.RuneCountInString(part) > 128 {
		picker.WriteAnswer(w, picker.SuggestPage{})
		return
	}
	st := s.pickIn(w, r, id, req.Params, []string{folder}, func(notice, waiting string) {
		p := picker.SuggestPage{Notice: notice}
		if waiting != "" {
			p.Waiting = []string{waiting}
		}
		picker.WriteAnswer(w, p)
	})
	if st == nil {
		return
	}
	ask := url.Values{"limit": {strconv.Itoa(req.Limit)}}
	for k, v := range map[string]string{"path": folder, "q": part, "cursor": req.Cursor} {
		if v != "" {
			ask.Set(k, v)
		}
	}
	l, err := s.backends.list(r.Context(), st, ask)
	if err != nil {
		var nr *notReady
		var br *badRequest
		switch {
		case errors.As(err, &nr):
			picker.WriteAnswer(w, picker.SuggestPage{Notice: short(nr.msg)})
		case errors.As(err, &br):
			picker.WriteError(w, http.StatusBadRequest, "bad_param", "cursor must be the nextCursor of the page before")
		default:
			slog.WarnContext(r.Context(), "cannot list a SecretStore for a picker", "store", st.Ref, "err", err)
			picker.WriteError(w, http.StatusServiceUnavailable, "unavailable", "The store is unavailable right now. Try again.")
		}
		return
	}
	s.discovered(r, st, folder, audit.Success, "")
	prefix := ""
	if folder != "" {
		prefix = folder + "/"
	}
	page := picker.SuggestPage{NextCursor: l.NextCursor}
	for _, it := range l.Items {
		if len(prefix+it.Name) > picker.MaxValue {
			continue
		}
		if it.Secret == nil {
			page.Items = append(page.Items, picker.Suggestion{Value: prefix + it.Name + "/", Label: prefix + it.Name + "/", Disabled: "This is a folder. Type its name to look in it.", Search: short(prefix + it.Name + "/")})
			continue
		}
		page.Items = append(page.Items, suggestion(s.view(answered{Secret: *it.Secret, at: s.now()})))
	}
	picker.WriteAnswer(w, page)
}

// short is a message as a picker's notice holds it.
func short(msg string) string {
	r := []rune(msg)
	return string(r[:min(len(r), 256)])
}

// suggestion is a secret as the picker shows it.
func suggestion(v secretView) picker.Suggestion {
	out := picker.Suggestion{Value: v.Key, Label: v.Key}
	switch {
	case v.Warning == expired:
		out.Badges = []picker.Badge{{Label: "Expired", Tone: "danger"}}
	case v.Warning == expiring:
		out.Badges = []picker.Badge{{Label: "Expires soon", Tone: "warn"}}
	case v.Warning == rotationOverdue:
		out.Badges = []picker.Badge{{Label: "Rotation overdue", Tone: "warn"}}
	case v.State == secretstore.Deleted:
		out.Badges = []picker.Badge{{Label: "Deleted", Tone: "danger"}}
	}
	return out
}

func (s *server) lookupValues(w http.ResponseWriter, r *http.Request) {
	id, ok := picker.RequireIdentity(w, r)
	if !ok || !knownPicker(w, r) {
		return
	}
	req, err := picker.ParseLookup(r)
	if err != nil {
		picker.Reject(w, err)
		return
	}
	out := picker.LookupPage{Items: make([]picker.LookupItem, len(req.Values))}
	for i, v := range req.Values {
		out.Items[i] = picker.Missing(v)
	}
	var names []secretstore.Name
	var at []int
	var folders []string
	for i, v := range req.Values {
		if speccatalog.CheckSecretPath(v) == "" && len(v) <= 512 {
			names, at, folders = append(names, secretstore.Name{Key: v}), append(at, i), append(folders, folderOf(v))
		}
	}
	slices.Sort(folders)
	folders = slices.Compact(folders)
	st := s.pickIn(w, r, id, req.Params, folders, func(string, string) { picker.WriteAnswer(w, out) })
	if st == nil {
		return
	}
	if len(names) > 0 {
		got, err := s.backends.lookup(r.Context(), st, names, freshFor)
		if nr := (*notReady)(nil); got == nil && errors.As(err, &nr) {
			picker.WriteError(w, http.StatusServiceUnavailable, "unavailable", short(nr.msg))
			return
		}
		if got == nil {
			slog.WarnContext(r.Context(), "cannot look up secrets for a picker", "store", st.Ref, "err", err)
			picker.WriteError(w, http.StatusServiceUnavailable, "unavailable", "The store is unavailable right now. Try again.")
			return
		}
		for j, a := range got {
			switch a.State {
			case secretstore.Unavailable:
				picker.WriteError(w, http.StatusServiceUnavailable, "unavailable", "The store is unavailable right now. Try again.")
				return
			case secretstore.Missing:
			default:
				out.Items[at[j]] = picker.Found(suggestion(s.view(a)))
			}
		}
		for _, f := range folders {
			s.discovered(r, st, f, audit.Success, "")
		}
	}
	picker.WriteAnswer(w, out)
}
