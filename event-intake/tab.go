package main

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"path"
	"regexp"
	"strconv"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/audit"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/identity"
	openapiroute "kigumi.sadman.xyz/kigumi-plugins/sdk/go/route/openapi"
)

// The Received tab on an IncomingWebhook's page (catalog-entity-ui.v1):
// what came to it lately, and what became of each. Through the plugin's
// own API, as the signed-in user, who needs <plugin>.delivery.read on the
// incoming webhook to see it, and <plugin>.payload.read to see a request's
// headers and body.

const (
	entityUICapability = "catalog-entity-ui.v1"
	defaultPrefix      = "/event-intake"
	tabReceived        = "received"
	defaultPageSize    = 25
)

var refRE = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*:[a-z0-9][a-z0-9._-]*/[a-z0-9][a-z0-9._-]*$`)

func (s *server) permRead() string { return s.name + ".delivery.read" }

// permPayload lets one see what a tool sent: its body can hold more than
// the event made of it, so it is a grant of its own.
func (s *server) permPayload() string { return s.name + ".payload.read" }

func (s *server) typePayloadRead() string { return s.name + ".payload.read" }

var extensions, extensionsETag = func() ([]byte, string) {
	b, _ := json.Marshal(map[string]any{"items": []any{map[string]any{
		"id": tabReceived, "title": "Received", "placement": "tab", "module": "/assets/received.js",
		"element": "event-intake-received", "match": map[string]any{"kinds": []string{hookKind}}, "kit": true, "presence": true,
	}}})
	sum := sha256.Sum256(b)
	return b, `"` + hex.EncodeToString(sum[:8]) + `"`
}()

func (s *server) handleExtensions(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("ETag", extensionsETag)
	if r.Header.Get("If-None-Match") == extensionsETag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(extensions)
}

// handlePresence says whether the tab has something for the user: they
// hold <plugin>.delivery.read on the incoming webhook.
func (s *server) handlePresence(w http.ResponseWriter, r *http.Request) {
	ref, _, ok := s.hookFor(w, r, s.permRead())
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": map[string]any{tabReceived: map[string]bool{"present": ref != ""}}})
}

// hookFor reads the incoming webhook the entity parameter names, as the
// user, with its owner, and whether they hold perm on it: "" when they
// don't. It writes why not when ok is false.
func (s *server) hookFor(w http.ResponseWriter, r *http.Request, perm string) (ref, owner string, ok bool) {
	who := r.Header.Get(identity.Header)
	if who == "" {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "sign in to see what an incoming webhook received")
		return "", "", false
	}
	ref = strings.ToLower(r.URL.Query().Get("entity"))
	if !refRE.MatchString(ref) || !strings.HasPrefix(ref, hookKind+":") {
		writeError(w, http.StatusBadRequest, "bad_entity", "entity is "+hookKind+":namespace/name")
		return "", "", false
	}
	raw, err := s.catalog.ReadAs(r.Context(), ref, who)
	switch {
	case errors.Is(err, catalog.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "no such incoming webhook")
		return "", "", false
	case err != nil:
		writeError(w, http.StatusServiceUnavailable, "catalog_unavailable", "the catalog is unavailable right now")
		return "", "", false
	}
	allowed, err := s.authz.Allowed(r.Context(), who, authz.Check{Permission: perm, Resource: &authz.Resource{Type: "catalog-entity", Ref: ref}})
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "permissions can't be checked right now")
		return "", "", false
	}
	if !allowed {
		return "", "", true
	}
	// As the plugin reads it, which may read an owner this user can't.
	if hooks, _ := s.hooks.Load(r.Context()); hooks[strings.TrimPrefix(ref, hookKind+":")] != nil {
		return ref, hooks[strings.TrimPrefix(ref, hookKind+":")].Owner, true
	}
	var e hookEntity
	_ = json.Unmarshal(raw, &e)
	return ref, e.owner(), true
}

// handleReceived answers a page of an incoming webhook's records, newest
// first: offset cursors, with the total.
func (s *server) handleReceived(w http.ResponseWriter, r *http.Request) {
	ref, owner, ok := s.hookFor(w, r, s.permRead())
	if !ok {
		return
	}
	if ref == "" {
		writeError(w, http.StatusForbidden, "forbidden", "you don't have permission to see what this incoming webhook received ("+s.permRead()+")")
		return
	}
	limit, offset := defaultPageSize, 0
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 100 {
			writeError(w, http.StatusBadRequest, "bad_request", "limit is 1 to 100")
			return
		}
		limit = n
	}
	if v := r.URL.Query().Get("cursor"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			writeError(w, http.StatusBadRequest, "bad_cursor", "cursor is a nextCursor this API answered")
			return
		}
		offset = n
	}
	// Details shows only to those who may open it.
	payload, err := s.authz.Allowed(r.Context(), r.Header.Get(identity.Header), authz.Check{Permission: s.permPayload(), Resource: &authz.Resource{Type: "catalog-entity", Ref: ref}})
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "permissions can't be checked right now")
		return
	}
	recs, err := s.received.list(r.Context(), ref, owner)
	if err != nil {
		s.notRead(w, r, err)
		return
	}
	page := []map[string]any{}
	refused := 0
	for _, rec := range recs {
		if rec.Result == resultRefused {
			refused++
		}
	}
	for _, rec := range recs[min(offset, len(recs)):min(offset+limit, len(recs))] {
		v := map[string]any{"id": rec.ID, "at": rec.At, "result": rec.Result, "status": rec.Status, "inspectable": payload && rec.Exchange != nil}
		for k, x := range map[string]string{"address": rec.Address, "message": rec.Message, "type": rec.Type, "eventId": rec.EventID, "entity": rec.Entity} {
			if x != "" {
				v[k] = x
			}
		}
		page = append(page, v)
	}
	out := map[string]any{"items": page, "total": len(recs), "refused": refused}
	if offset+limit < len(recs) {
		out["nextCursor"] = strconv.Itoa(offset + limit)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}

// handleRequest answers one record with its request: headers, secrets
// masked, the body, and the CDEvent made of it. Each look is audited
// before it is answered.
func (s *server) handleRequest(w http.ResponseWriter, r *http.Request) {
	ref, owner, ok := s.hookFor(w, r, s.permPayload())
	if !ok {
		return
	}
	if ref == "" {
		writeError(w, http.StatusForbidden, "forbidden", "you don't have permission to see what was sent to this incoming webhook ("+s.permPayload()+")")
		return
	}
	rec, found, err := s.received.get(r.Context(), ref, owner, r.PathValue("id"))
	if err != nil {
		s.notRead(w, r, err)
		return
	}
	if !found || rec.Exchange == nil {
		writeError(w, http.StatusNotFound, "not_found", "no request kept for "+r.PathValue("id")+": only the latest 50 are")
		return
	}
	ns, name, _ := strings.Cut(strings.TrimPrefix(ref, hookKind+":"), "/")
	ev := audit.Event{Type: s.typePayloadRead(), Outcome: audit.Success, Resource: &audit.Resource{Type: "catalog-entity", Kind: hookKind, Namespace: ns, Name: name}, Data: map[string]any{"request": rec.ID}}
	if err := s.audit.Record(r.Context(), r, ev); err != nil {
		w.Header().Set("Retry-After", "10")
		writeError(w, http.StatusServiceUnavailable, "audit_unavailable", "the audit trail can't record this right now; try again")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"id": rec.ID, "at": rec.At, "result": rec.Result, "exchange": rec.Exchange})
}

// notRead answers a call whose records could not be read.
func (s *server) notRead(w http.ResponseWriter, r *http.Request, err error) {
	slog.ErrorContext(r.Context(), "cannot read an incoming webhook's requests", "err", err)
	w.Header().Set("Retry-After", "10")
	writeError(w, http.StatusServiceUnavailable, "store_unavailable", "the requests can't be read right now; try again")
}

func (s *server) auditTypes() []map[string]any {
	return []map[string]any{{
		"type": s.typePayloadRead(), "class": "api_activity", "severity": "low", "activity": "read", "resource": "catalog-entity",
		"schema": map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{
			"request": map[string]any{"type": "string", "description": "The request's id on the Received tab."}}},
		"description": "Someone looked at a request a tool sent to an incoming webhook (Details on its Received tab): its headers, secrets masked, and body.",
	}}
}

// ---- the plugin's own API and assets ----

//go:embed openapi.yml
var openapiDoc []byte

// apiRoutes names the API's requests for core's metrics.
var apiRoutes = openapiroute.MustPaths(openapiDoc)

//go:embed web
var webFS embed.FS

type asset struct {
	body  []byte
	ctype string
	etag  string
}

var assets = func() map[string]asset {
	out := map[string]asset{}
	_ = fs.WalkDir(webFS, "web", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, _ := webFS.ReadFile(p)
		sum := sha256.Sum256(b)
		ctype := mime.TypeByExtension(path.Ext(p))
		if ctype == "" {
			ctype = "text/plain; charset=utf-8"
		}
		out[strings.TrimPrefix(p, "web/")] = asset{b, ctype, `"` + hex.EncodeToString(sum[:8]) + `"`}
		return nil
	})
	return out
}()

var prefixRE = regexp.MustCompile(`^(/[A-Za-z0-9._~-]+)+$`)

// mountPrefix reads X-Forwarded-Prefix: plain absolute paths only.
func mountPrefix(r *http.Request) string {
	p := strings.TrimRight(r.Header.Get("X-Forwarded-Prefix"), "/")
	if prefixRE.MatchString(p) {
		return p
	}
	return defaultPrefix
}

// serveUI answers the plugin's own API, under /api<mount>, and the tab's
// module, under <mount>/assets/.
func (s *server) serveUI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use GET")
		return
	}
	api := "/api" + mountPrefix(r)
	switch r.URL.Path {
	case api + "/openapi.yml":
		w.Header().Set("Content-Type", "application/yaml")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Write(openapiDoc)
		return
	case api + "/received":
		s.handleReceived(w, r)
		return
	}
	if id, ok := strings.CutPrefix(r.URL.Path, api+"/received/"); ok && id != "" && !strings.Contains(id, "/") {
		r.SetPathValue("id", id)
		s.handleRequest(w, r)
		return
	}
	rest, ok := strings.CutPrefix(r.URL.Path, mountPrefix(r)+"/assets/")
	a, found := assets[rest]
	if !ok || !found {
		writeError(w, http.StatusNotFound, "not_found", "no such endpoint")
		return
	}
	h := w.Header()
	h.Set("Content-Type", a.ctype)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-cache")
	h.Set("ETag", a.etag)
	if r.Header.Get("If-None-Match") == a.etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Write(a.body)
}
