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
	openapiroute "kigumi.sadman.xyz/kigumi-plugins/sdk/go/route/openapi"
)

// The Deliveries tab on an EventSubscription's page (catalog-entity-ui.v1):
// what became of its latest events, and its dead letters, which may be
// tried again. Through the plugin's own API, as the signed-in user, who
// needs <plugin>.delivery.read on the subscription to see it (an event's
// type and subject, and the endpoint's answer) and <plugin>.delivery.manage
// to try one again.

const (
	entityUICapability = "catalog-entity-ui.v1"
	defaultPrefix      = "/notify-webhook"
	tabDeliveries      = "deliveries"
	defaultPageSize    = 25
)

var refRE = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*:[a-z0-9][a-z0-9._-]*/[a-z0-9][a-z0-9._-]*$`)

func (s *server) permRead() string   { return s.name + ".delivery.read" }
func (s *server) permManage() string { return s.name + ".delivery.manage" }

// permPayload lets one see what was sent and answered: the event as the
// subscription's account may read it, which can be more than the viewer
// may, so it is a grant of its own.
func (s *server) permPayload() string { return s.name + ".payload.read" }

// extensions is the catalog-entity-ui.v1 answer: the tab on event
// subscriptions, hidden where the viewer can't see deliveries (presence).
var extensions, extensionsETag = func() ([]byte, string) {
	b, _ := json.Marshal(map[string]any{"items": []any{map[string]any{
		"id": tabDeliveries, "title": "Deliveries", "placement": "tab", "module": "/assets/deliveries.js",
		"element": "notify-webhook-deliveries", "match": map[string]any{"kinds": []string{subscriptionKind}}, "kit": true, "presence": true,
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
// hold <plugin>.delivery.read on the subscription.
func (s *server) handlePresence(w http.ResponseWriter, r *http.Request) {
	ref, ok := s.subscriptionFor(w, r, s.permRead())
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": map[string]any{tabDeliveries: map[string]bool{"present": ref != ""}}})
}

// subscriptionFor reads the subscription the entity parameter names, as
// the user, and whether they hold perm on it: "" when they don't. It
// writes why not when ok is false.
func (s *server) subscriptionFor(w http.ResponseWriter, r *http.Request, perm string) (ref string, ok bool) {
	identity := r.Header.Get("X-Kigumi-Identity")
	if identity == "" {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "sign in to see deliveries")
		return "", false
	}
	ref = strings.ToLower(r.URL.Query().Get("entity"))
	if !refRE.MatchString(ref) || !strings.HasPrefix(ref, subscriptionKind+":") {
		writeError(w, http.StatusBadRequest, "bad_entity", "entity is "+subscriptionKind+":namespace/name")
		return "", false
	}
	_, err := s.catalog.ReadAs(r.Context(), ref, identity)
	switch {
	case errors.Is(err, catalog.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "no such event subscription")
		return "", false
	case err != nil:
		writeError(w, http.StatusServiceUnavailable, "catalog_unavailable", "the catalog is unavailable right now")
		return "", false
	}
	allowed, err := s.authz.Allowed(r.Context(), identity, authz.Check{Permission: perm, Resource: &authz.Resource{Type: "catalog-entity", Ref: ref}})
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "permissions can't be checked right now")
		return "", false
	}
	if !allowed {
		return "", true
	}
	return ref, true
}

// handleDeliveries answers a page of a subscription's records, newest
// first: offset cursors, with the total.
func (s *server) handleDeliveries(w http.ResponseWriter, r *http.Request) {
	ref, ok := s.subscriptionFor(w, r, s.permRead())
	if !ok {
		return
	}
	if ref == "" {
		writeError(w, http.StatusForbidden, "forbidden", "you don't have permission to see this subscription's deliveries ("+s.permRead()+")")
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
	recs, total, dead, err := s.records.list(r.Context(), ref, limit, offset)
	if err != nil {
		s.notKept(w, r, err)
		return
	}
	queued := 0
	if s.exporter != nil {
		if queued, _, err = s.exporter.q.depth(r.Context(), ref); err != nil {
			s.notKept(w, r, err)
			return
		}
	}
	page := []map[string]any{}
	for _, rec := range recs {
		v := map[string]any{"id": rec.ID, "queued": rec.Queued, "at": rec.At, "attempts": rec.Attempts, "result": rec.Result, "retryable": rec.Dead, "inspectable": rec.Exchange != nil}
		for k, x := range map[string]string{"type": rec.Type, "subject": rec.Subject, "resync": rec.Resync, "message": rec.Message} {
			if x != "" {
				v[k] = x
			}
		}
		if rec.Status != 0 {
			v["status"] = rec.Status
		}
		page = append(page, v)
	}
	out := map[string]any{"items": page, "total": total, "deadLetters": dead, "queued": queued}
	if offset+limit < total {
		out["nextCursor"] = strconv.Itoa(offset + limit)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}

// handleDelivery answers one record with its request and answer: the
// headers and bodies sent and answered, secrets masked.
func (s *server) handleDelivery(w http.ResponseWriter, r *http.Request) {
	ref, ok := s.subscriptionFor(w, r, s.permPayload())
	if !ok {
		return
	}
	if ref == "" {
		writeError(w, http.StatusForbidden, "forbidden", "you don't have permission to see what this subscription sent ("+s.permPayload()+")")
		return
	}
	rec, found, err := s.records.get(r.Context(), ref, r.PathValue("id"))
	if err != nil {
		s.notKept(w, r, err)
		return
	}
	if !found || rec.Exchange == nil {
		writeError(w, http.StatusNotFound, "not_found", "no request kept for "+r.PathValue("id")+": only the latest 50 and dead letters are")
		return
	}
	if !s.recorded(w, r, audit.Event{Type: s.typePayloadRead(), Outcome: audit.Success, Resource: subResource(ref), Data: map[string]any{"delivery": rec.ID}}) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"id": rec.ID, "result": rec.Result, "at": rec.At, "attempts": rec.Attempts, "exchange": rec.Exchange})
}

// handleRetry queues a dead letter again, at the end of its queue.
func (s *server) handleRetry(w http.ResponseWriter, r *http.Request) {
	ref, ok := s.subscriptionFor(w, r, s.permManage())
	if !ok {
		return
	}
	if ref == "" {
		writeError(w, http.StatusForbidden, "forbidden", "you don't have permission to try this subscription's deliveries again ("+s.permManage()+")")
		return
	}
	if s.exporter == nil {
		writeError(w, http.StatusServiceUnavailable, "unavailable", "events are not sent: core's address is not known")
		return
	}
	if rec, found, err := s.records.get(r.Context(), ref, r.PathValue("id")); err != nil {
		s.notKept(w, r, err)
		return
	} else if !found || !rec.Dead {
		writeError(w, http.StatusNotFound, "not_found", "no dead letter "+r.PathValue("id")+": it was tried again, or is older than 7 days")
		return
	}
	if !s.recorded(w, r, audit.Event{Type: s.typeRetry(), Outcome: audit.Success, Resource: subResource(ref), Data: map[string]any{"delivery": r.PathValue("id")}}) {
		return
	}
	dropped, err := s.records.retry(r.Context(), ref, r.PathValue("id"), s.now().UTC(), s.config().eventsMaxQueue())
	if err != nil && !errors.Is(err, errNoDeadLetter) {
		s.notKept(w, r, err)
		return
	}
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "no dead letter "+r.PathValue("id")+": it was tried again, or is older than 7 days")
		return
	}
	s.exporter.queued(ref, dropped)
	w.WriteHeader(http.StatusAccepted)
}

// notKept answers a call whose records could not be read or changed.
func (s *server) notKept(w http.ResponseWriter, r *http.Request, err error) {
	slog.ErrorContext(r.Context(), "cannot read or change an event subscription's deliveries", "err", err)
	w.Header().Set("Retry-After", "10")
	writeError(w, http.StatusServiceUnavailable, "store_unavailable", "the deliveries can't be reached right now; try again")
}

// The plugin's own audit types (audit.types), after its name.
func (s *server) typeRetry() string       { return s.name + ".delivery.retry" }
func (s *server) typePayloadRead() string { return s.name + ".payload.read" }

func (s *server) auditTypes() []map[string]any {
	schema := map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{
		"delivery": map[string]any{"type": "string", "description": "The delivery's id: the CloudEvent's id and webhook-id."}}}
	return []map[string]any{
		{"type": s.typeRetry(), "class": "api_activity", "severity": "low", "activity": "execute", "resource": "catalog-entity", "schema": schema,
			"description": "Someone tried an event subscription's dead letter again, on its Deliveries tab: it is sent to the endpoint again."},
		{"type": s.typePayloadRead(), "class": "api_activity", "severity": "low", "activity": "read", "resource": "catalog-entity", "schema": schema,
			"description": "Someone looked at what an event subscription sent and got back (Details on its Deliveries tab): the event as its account reads it."},
	}
}

func subResource(ref string) *audit.Resource {
	ns, name, _ := strings.Cut(strings.TrimPrefix(ref, subscriptionKind+":"), "/")
	return &audit.Resource{Type: "catalog-entity", Kind: subscriptionKind, Namespace: ns, Name: name}
}

// recorded records ev before the request is answered; when the audit trail
// can't take it, it answers 503 and false.
func (s *server) recorded(w http.ResponseWriter, r *http.Request, ev audit.Event) bool {
	if err := s.audit.Record(r.Context(), r, ev); err != nil {
		w.Header().Set("Retry-After", "10")
		writeError(w, http.StatusServiceUnavailable, "audit_unavailable", "the audit trail can't record this right now; try again")
		return false
	}
	return true
}

// ---- the plugin's own API and assets ----

// openapiDoc documents the plugin's own API; the manifest points core at
// it (api.openapi).
//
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
	api := "/api" + mountPrefix(r)
	if rest, ok := strings.CutPrefix(r.URL.Path, api+"/deliveries/"); ok && strings.HasSuffix(rest, "/retry") && r.Method == http.MethodPost {
		r.SetPathValue("id", strings.TrimSuffix(rest, "/retry"))
		s.handleRetry(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use GET")
		return
	}
	switch r.URL.Path {
	case api + "/openapi.yml":
		w.Header().Set("Content-Type", "application/yaml")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Write(openapiDoc)
		return
	case api + "/deliveries":
		s.handleDeliveries(w, r)
		return
	}
	if id, ok := strings.CutPrefix(r.URL.Path, api+"/deliveries/"); ok && id != "" && !strings.Contains(id, "/") {
		r.SetPathValue("id", id)
		s.handleDelivery(w, r)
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
