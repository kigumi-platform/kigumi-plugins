// Package subjects is what the contracts that tell about images and entities
// have in common (software-source.v1, security-source.v1): the question, the
// permissions it needs, and small helpers for the answer.
package subjects

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"unicode/utf8"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	speccatalog "kigumi.sadman.xyz/kigumi/spec/catalog"
)

// Max is how many images, and entities, one question can name.
const Max = 10

const maxBody = 64 << 10

// ImageRE is an image as the contracts take it.
var ImageRE = regexp.MustCompile(`^[^/@\s]+/[^@\s]+@sha256:[a-f0-9]{64}$`)

// Query is a question: what is known of these.
type Query struct {
	Images   []string `json:"images"`
	Entities []string `json:"entities"`
}

func (q Query) check() error {
	if len(q.Images)+len(q.Entities) == 0 {
		return errors.New("images or entities is required")
	}
	if len(q.Images)+len(q.Entities) > Max {
		return fmt.Errorf("images and entities are at most %d together", Max)
	}
	seen := map[string]bool{}
	for _, i := range q.Images {
		if len(i) > 600 || !ImageRE.MatchString(i) {
			return fmt.Errorf("images: %.80q is not an image by its digest, such as ghcr.io/acme/receipts@sha256:...", i)
		}
		if seen[i] {
			return errors.New("images: each once")
		}
		seen[i] = true
	}
	for _, e := range q.Entities {
		if full, err := speccatalog.ParseRef(e, ""); err != nil || full != e || len(e) > 512 {
			return fmt.Errorf("entities: %.80q is not a full entity ref, kind:namespace/name", e)
		}
		if seen[e] {
			return errors.New("entities: each once")
		}
		seen[e] = true
	}
	return nil
}

// Guard says who may ask.
type Guard struct {
	Authz   *authz.Client
	Catalog *catalog.Client // reads the entities as the caller; nil to not
	// Image is the permission for images, on everything, and Entity the one
	// on each entity.
	Image, Entity string
	What          string // what is asked for, such as software
}

// Read reads the question in r and checks who asks it. The entities it
// answers are those the caller can read. When ok is false, the answer is
// written.
func (g Guard) Read(w http.ResponseWriter, r *http.Request) (q Query, ok bool) {
	who := r.Header.Get("X-Kigumi-Identity")
	if who == "" {
		WriteError(w, http.StatusUnauthorized, "unauthenticated", "X-Kigumi-Identity is required")
		return q, false
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&q); err != nil {
		WriteError(w, http.StatusBadRequest, "bad_request", `want {"images": [...], "entities": [...]}`)
		return q, false
	}
	if err := q.check(); err != nil {
		WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return q, false
	}
	if len(q.Entities) > 0 && g.Catalog != nil {
		var refs []string
		for _, ref := range q.Entities {
			switch _, err := g.Catalog.ReadAs(r.Context(), ref, who); {
			case errors.Is(err, catalog.ErrNotFound):
			case err != nil:
				slog.WarnContext(r.Context(), "can't read the entity", "entity", ref, "err", err)
				WriteError(w, http.StatusServiceUnavailable, "catalog_unavailable", "the catalog is unavailable right now")
				return q, false
			default:
				refs = append(refs, ref)
			}
		}
		q.Entities = refs
	}
	var checks []authz.Check
	if len(q.Images) > 0 {
		checks = append(checks, authz.Check{Permission: g.Image})
	}
	for _, ref := range q.Entities {
		checks = append(checks, authz.Check{Permission: g.Entity, Resource: &authz.Resource{Type: "catalog-entity", Ref: ref}})
	}
	for _, c := range checks {
		may, err := g.Authz.Allowed(r.Context(), who, c)
		switch {
		case err != nil:
			slog.WarnContext(r.Context(), "can't check a permission", "permission", c.Permission, "err", err)
			WriteError(w, http.StatusServiceUnavailable, "permission_unavailable", "permissions can't be checked right now")
			return q, false
		case !may:
			WriteError(w, http.StatusForbidden, "forbidden", "you don't have permission to see "+g.What+" ("+c.Permission+")")
			return q, false
		}
	}
	return q, true
}

// Clip is s as valid UTF-8 without space around it, cut to at most n bytes
// between characters.
func Clip(s string, n int) string {
	s = strings.ToValidUTF8(strings.TrimSpace(s), "")
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// Link is s when it is an address of a web page, else "".
func Link(s string) string {
	if !strings.HasPrefix(s, "https://") && !strings.HasPrefix(s, "http://") || len(s) > 2048 {
		return ""
	}
	return s
}

// WriteJSON answers v.
func WriteJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

// WriteError answers an error as every contract has it.
func WriteError(w http.ResponseWriter, code int, errCode, msg string) {
	WriteJSON(w, code, map[string]any{"error": map[string]string{"code": errCode, "message": msg}})
}
