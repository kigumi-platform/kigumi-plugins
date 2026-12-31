package main

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/identity"
)

const (
	uiCapability = "catalog-entity-ui.v1"
	uploadID     = "upload"
	uploadAsset  = "/assets/upload.js"
)

// uploadKinds are the kinds from whose page people can upload a file: those
// that run software, and Repositories, for scans of their code.
var uploadKinds = []string{"component", "instance", "resource", "repository"}

//go:embed web/upload.js
var uploadJS []byte

var uploadETag = etagOf(uploadJS)

func etagOf(b []byte) string {
	sum := sha256.Sum256(b)
	return `"` + hex.EncodeToString(sum[:8]) + `"`
}

// tagged answers body, or 304 when r has it already.
func tagged(w http.ResponseWriter, r *http.Request, ctype, etag string, body []byte) {
	h := w.Header()
	h.Set("Content-Type", ctype)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-cache")
	h.Set("ETag", etag)
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Write(body)
}

// handleExtensions answers the item in the entity's menu.
func (s *server) handleExtensions(w http.ResponseWriter, r *http.Request) {
	body, _ := json.Marshal(map[string]any{"items": []any{
		map[string]any{"id": uploadID, "title": "Upload scan results", "placement": "menu", "icon": "upload", "module": uploadAsset, "element": defaultPluginName + "-form",
			"match": map[string]any{"kinds": uploadKinds}, "presence": true, "dialog": map[string]any{"size": "small", "form": true}},
	}})
	tagged(w, r, "application/json", etagOf(body), body)
}

// handlePresence says whether the person may upload an SBOM or a scan, so
// that others don't get the item.
func (s *server) handlePresence(w http.ResponseWriter, r *http.Request) {
	from, sub, no := s.about(r)
	present := false
	if no == nil {
		perms := []string{s.permScan(), s.permSBOM()}
		if sub.repo != nil {
			perms = perms[:1] // code has no list of its own; what is built from it does
		}
		for _, perm := range perms {
			if sub.repo != nil && sub.repo.Type != "git" || present || no != nil {
				break
			}
			present, no = s.may(r.Context(), from, perm, []string{sub.name})
		}
	}
	if no != nil {
		s.answer(w, no)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": map[string]any{uploadID: map[string]bool{"present": present}}})
}

// about answers the entity r asks about, once the sender has perms on it. It
// isn't an upload, so it doesn't count as one.
func (s *server) about(r *http.Request, perms ...string) (sender, *subject, *refusal) {
	from, no := s.sender(r)
	if no != nil {
		return from, nil, no
	}
	q := r.URL.Query()
	if q.Get("entity") == "" || len(q["entity"]) > 1 || q.Has("image") {
		return from, nil, refuse(http.StatusBadRequest, "invalid", "bad_entity", "entity is an entity's ref, such as component:default/receipts, given once")
	}
	sub, no := s.entity(r.Context(), q.Get("entity"), from, perms)
	if no != nil && no.status == http.StatusBadRequest {
		no.code = "bad_entity"
	}
	return from, sub, no
}

// handleSent tells what was sent for an entity, and by whom.
func (s *server) handleSent(w http.ResponseWriter, r *http.Request) {
	_, sub, no := s.about(r, s.permSBOM())
	if no != nil {
		s.answer(w, no)
		return
	}
	have, err := s.sent(r.Context(), []string{sub.name})
	if err != nil {
		s.answer(w, away("SBOMs can't be read right now; try again"))
		return
	}
	out := map[string]any{"subject": sub.name}
	if k := have[sub.name]; k != nil {
		until := s.countsUntil(k)
		out["sent"] = map[string]any{"sentBy": k.by, "sentAt": k.at.UTC(), "software": len(k.contents.Software),
			"observedAt": k.contents.ObservedAt.UTC(), "truncated": k.contents.Truncated, "countsUntil": until, "counts": s.now().Before(until)}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}

// countsUntil is when an entity's SBOM stops counting.
func (s *server) countsUntil(k *kept) time.Time {
	return k.at.AddDate(0, 0, s.cfg.Load().RenewDays).UTC()
}

// sender answers who sends r.
func (s *server) sender(r *http.Request) (sender, *refusal) {
	from := sender{token: r.Header.Get(identity.Header)}
	if s.cfg.Load() == nil {
		return from, away("the plugin is starting; try again")
	}
	if from.token == "" {
		return from, refuse(http.StatusUnauthorized, "forbidden", "unauthenticated", "sign in, or send a token")
	}
	id, err := s.verify(r.Context(), from.token)
	switch {
	case errors.Is(err, identity.ErrUnavailable):
		return from, away("the sender can't be checked right now; try again")
	case err != nil:
		return from, refuse(http.StatusUnauthorized, "forbidden", "unauthenticated", "X-Kigumi-Identity is not valid")
	}
	from.sub = id.Sub
	return from, nil
}
