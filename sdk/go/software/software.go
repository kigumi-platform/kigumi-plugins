// Package software lets a plugin tell what software an image or a running
// service contains (software-source.v1), such as from an SBOM:
//
//	src := &software.Source{
//		Authz:  authzClient,
//		Images: func(ctx context.Context, images []string) (*software.Answer, error) { ... },
//	}
//	src.Routes(mux)
//
// The manifest lists Capability in provides, and Changed in events.provides.
//
// Source checks the requests and the permission, and holds answers to the
// contract, so Images and Entities only look things up. sbom reads SBOMs
// into Contents.
package software

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/permissions"
	speccatalog "kigumi.sadman.xyz/kigumi/spec/catalog"
)

// Capability is the contract, and Changed its event: the software known of
// its subject, an image or entity, changed.
const (
	Capability = "software-source.v1"
	Changed    = "software-source.software.changed.v1"
)

// The contract's limits.
const (
	MaxSubjects  = 10    // images, and entities, of one query
	MaxParts     = 20000 // of one image or entity
	MaxLocations = 20    // of one part
	// MaxAnswer is about how large an answer is; what doesn't fit is
	// AskAlone.
	MaxAnswer = 8 << 20

	maxName     = 512
	maxVersion  = 256
	maxPurl     = 2048
	maxCPE      = 1024
	maxLocation = 1024
	maxTool     = 200
	maxMessage  = 300
	maxBody     = 64 << 10
)

// How software is known.
const (
	SBOM    = "sbom"    // from a software bill of materials
	Metrics = "metrics" // the running software tells it
)

// Reason is why an image's or entity's software can't be told.
type Reason string

// The reasons.
const (
	NoSoftware  Reason = "no_software" // looked, and nothing tells
	Pending     Reason = "pending"     // still looking; Changed follows
	NotFound    Reason = "not_found"   // the image is gone
	Refused     Reason = "refused"     // the tool doesn't let the plugin read it
	Unreadable  Reason = "unreadable"  // too large, or in a format it doesn't take
	Unavailable Reason = "unavailable" // the tool is away
	AskAlone    Reason = "ask_alone"   // no room in this answer
)

// Reasons are all of them, with what people read when a plugin gives no
// message of its own.
var Reasons = map[Reason]string{
	NoSoftware:  "Nothing tells what software it contains.",
	Pending:     "Its software is being looked up.",
	NotFound:    "The image doesn't exist any more.",
	Refused:     "kigumi doesn't have access to it.",
	Unreadable:  "Its SBOM can't be read.",
	Unavailable: "Its software can't be looked up right now.",
	AskAlone:    "It has too much software to answer together with others.",
}

// Part is one piece of software.
type Part struct {
	Name      string   `json:"name"`
	Version   string   `json:"version,omitempty"`
	Purl      string   `json:"purl,omitempty"`
	CPE       string   `json:"cpe,omitempty"`
	Locations []string `json:"locations,omitempty"` // paths in the image
}

// OS is an operating system, by its os-release ID.
type OS struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
}

// Contents are what one image or entity contains.
type Contents struct {
	Image      string    `json:"image,omitempty"`  // as asked, else
	Entity     string    `json:"entity,omitempty"` // this
	Platform   string    `json:"platform,omitempty"`
	OS         *OS       `json:"os,omitempty"`
	Software   []Part    `json:"software"`
	Truncated  bool      `json:"truncated,omitempty"`
	Method     string    `json:"method"`
	Tool       string    `json:"tool,omitempty"`
	ObservedAt time.Time `json:"observedAt"`
	URL        string    `json:"url,omitempty"`
	// SentBy is who sent it to the provider, a full ref; "" when the
	// provider read it itself, which counts more for an image.
	SentBy string `json:"sentBy,omitempty"`
}

// Failure is an image or entity whose software can't be told now. People
// see Message: no secrets, addresses or errors as they came.
type Failure struct {
	Image   string `json:"image,omitempty"`
	Entity  string `json:"entity,omitempty"`
	Reason  Reason `json:"reason"`
	Message string `json:"message"`
}

// Answer is what a provider knows. What isn't its own, such as an image of
// another registry, is in neither list.
type Answer struct {
	Items    []Contents `json:"items"`
	Failures []Failure  `json:"failures,omitempty"`
}

// Source serves software-source.v1.
type Source struct {
	Authz *authz.Client
	// Images looks up images, each by its digest. Nil when the plugin knows
	// none. An error says that nothing can be answered now.
	Images func(ctx context.Context, images []string) (*Answer, error)
	// Entities looks up entities, and Catalog reads them as the caller. Nil
	// when the plugin knows none.
	Entities func(ctx context.Context, refs []string) (*Answer, error)
	Catalog  *catalog.Client
}

// Routes serves the capability on mux, behind the plugin's token check.
func (s *Source) Routes(mux *http.ServeMux) {
	mux.HandleFunc("POST /_kigumi/cap/"+Capability+"/software/query", s.query)
}

// ImageRE is an image as the contract takes it.
var ImageRE = regexp.MustCompile(`^[^/@\s]+/[^@\s]+@sha256:[a-f0-9]{64}$`)

type request struct {
	Images   []string `json:"images"`
	Entities []string `json:"entities"`
}

func (q request) check() error {
	if len(q.Images)+len(q.Entities) == 0 {
		return errors.New("images or entities is required")
	}
	if len(q.Images)+len(q.Entities) > MaxSubjects {
		return fmt.Errorf("images and entities are at most %d together", MaxSubjects)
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

func (s *Source) query(w http.ResponseWriter, r *http.Request) {
	who := r.Header.Get("X-Kigumi-Identity")
	if who == "" {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "X-Kigumi-Identity is required")
		return
	}
	var q request
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&q); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", `want {"images": [...], "entities": [...]}`)
		return
	}
	if err := q.check(); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	refs, ok := s.allowed(w, r, who, q)
	if !ok {
		return
	}
	out := &Answer{Items: []Contents{}}
	for _, part := range []struct {
		asked []string
		read  func(context.Context, []string) (*Answer, error)
		of    func(*Contents, *Failure) string
	}{
		{q.Images, s.Images, func(c *Contents, f *Failure) string {
			if c != nil {
				c.Entity = ""
				return c.Image
			}
			f.Entity = ""
			return f.Image
		}},
		{refs, s.Entities, func(c *Contents, f *Failure) string {
			if c != nil {
				c.Image = ""
				return c.Entity
			}
			f.Image = ""
			return f.Entity
		}},
	} {
		if len(part.asked) == 0 || part.read == nil {
			continue
		}
		ans, err := part.read(r.Context(), slices.Clone(part.asked))
		if err != nil {
			slog.WarnContext(r.Context(), "can't look up software", "err", err)
			writeError(w, http.StatusServiceUnavailable, "source_unavailable", "software can't be looked up right now")
			return
		}
		if ans != nil {
			out.add(r.Context(), ans, part.asked, part.of)
		}
	}
	write(w, out)
}

// allowed checks the caller's permission, and answers the entities to look
// up: those the caller can read.
func (s *Source) allowed(w http.ResponseWriter, r *http.Request, who string, q request) ([]string, bool) {
	refs := q.Entities
	if len(refs) > 0 && s.Catalog != nil {
		refs = nil
		for _, ref := range q.Entities {
			switch _, err := s.Catalog.ReadAs(r.Context(), ref, who); {
			case errors.Is(err, catalog.ErrNotFound):
			case err != nil:
				slog.WarnContext(r.Context(), "can't read the entity", "entity", ref, "err", err)
				writeError(w, http.StatusServiceUnavailable, "catalog_unavailable", "the catalog is unavailable right now")
				return nil, false
			default:
				refs = append(refs, ref)
			}
		}
	}
	var checks []authz.Check
	if len(q.Images) > 0 {
		checks = append(checks, authz.Check{Permission: permissions.SoftwareSourceImageRead})
	}
	for _, ref := range refs {
		checks = append(checks, authz.Check{Permission: permissions.SoftwareSourceSoftwareRead, Resource: &authz.Resource{Type: "catalog-entity", Ref: ref}})
	}
	for _, c := range checks {
		ok, err := s.Authz.Allowed(r.Context(), who, c)
		switch {
		case err != nil:
			slog.WarnContext(r.Context(), "can't check a permission", "permission", c.Permission, "err", err)
			writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "permissions can't be checked right now")
			return nil, false
		case !ok:
			writeError(w, http.StatusForbidden, "forbidden", "you don't have permission to see this software ("+c.Permission+")")
			return nil, false
		}
	}
	return refs, true
}

// add adds what of ans was asked, each once, as the contract takes it.
func (out *Answer) add(ctx context.Context, ans *Answer, asked []string, of func(*Contents, *Failure) string) {
	left := map[string]bool{}
	for _, a := range asked {
		left[a] = true
	}
	for _, c := range ans.Items {
		k := of(&c, nil)
		if !left[k] {
			continue
		}
		if c.ObservedAt.IsZero() || c.Method != SBOM && c.Method != Metrics {
			slog.ErrorContext(ctx, "leaving out software that the contract does not take", "of", k)
			continue
		}
		delete(left, k)
		c.Tidy()
		out.Items = append(out.Items, c)
	}
	for _, f := range ans.Failures {
		k := of(nil, &f)
		if !left[k] {
			continue
		}
		delete(left, k)
		if _, ok := Reasons[f.Reason]; !ok {
			f.Reason = Unavailable
		}
		f.Message = clip(cmp.Or(f.Message, Reasons[f.Reason]), maxMessage)
		out.Failures = append(out.Failures, f)
	}
}

// Tidy makes c what the contract takes: each part once, with all the places
// it is in, no longer than allowed. Parts are sorted by name and version.
func (c *Contents) Tidy() {
	c.ObservedAt = c.ObservedAt.UTC()
	c.Tool, c.Platform, c.SentBy = clip(c.Tool, maxTool), clip(c.Platform, 64), clip(c.SentBy, 512)
	if c.OS != nil {
		if c.OS.Name = clip(c.OS.Name, 128); c.OS.Name == "" {
			c.OS = nil
		} else {
			c.OS.Version = clip(c.OS.Version, 128)
		}
	}
	if c.URL != "" && !strings.HasPrefix(c.URL, "https://") && !strings.HasPrefix(c.URL, "http://") || len(c.URL) > 2048 {
		c.URL = ""
	}
	type key struct{ name, version, purl string }
	at := make(map[key]int, len(c.Software))
	out := make([]Part, 0, len(c.Software))
	for _, p := range c.Software {
		p.Name, p.Version = clip(p.Name, maxName), clip(p.Version, maxVersion)
		if p.Name == "" {
			continue
		}
		// Half of one would name something else.
		if len(p.Purl) > maxPurl || !strings.HasPrefix(p.Purl, "pkg:") {
			p.Purl = ""
		}
		if len(p.CPE) > maxCPE || !strings.HasPrefix(p.CPE, "cpe:2.3:") {
			p.CPE = ""
		}
		p.Locations = slices.DeleteFunc(slices.Clone(p.Locations), func(l string) bool { return l == "" || len(l) > maxLocation })
		k := key{p.Name, p.Version, p.Purl}
		i, seen := at[k]
		if !seen {
			at[k] = len(out)
			out = append(out, p)
			continue
		}
		out[i].CPE = cmp.Or(out[i].CPE, p.CPE)
		out[i].Locations = append(out[i].Locations, p.Locations...)
	}
	for i := range out {
		l := out[i].Locations
		slices.Sort(l)
		l = slices.Compact(l)
		if out[i].Locations = l[:min(len(l), MaxLocations)]; len(l) == 0 {
			out[i].Locations = nil
		}
	}
	slices.SortFunc(out, func(a, b Part) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.Version, b.Version), cmp.Compare(a.Purl, b.Purl))
	})
	if len(out) > MaxParts {
		out, c.Truncated = out[:MaxParts], true
	}
	c.Software = out
}

// write answers out, moving what it has no room for to failures.
func write(w http.ResponseWriter, out *Answer) {
	items, size := []json.RawMessage{}, 0
	for _, c := range out.Items {
		b, err := json.Marshal(c)
		if err != nil || len(items) > 0 && size+len(b) > MaxAnswer {
			out.Failures = append(out.Failures, Failure{Image: c.Image, Entity: c.Entity, Reason: AskAlone, Message: Reasons[AskAlone]})
			continue
		}
		items, size = append(items, b), size+len(b)
	}
	ans := map[string]any{"items": items}
	if len(out.Failures) > 0 {
		ans["failures"] = out.Failures
	}
	writeJSON(w, http.StatusOK, ans)
}

// clip cuts s to at most n bytes, between characters.
func clip(s string, n int) string {
	s = strings.ToValidUTF8(strings.TrimSpace(s), "")
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, code int, errCode, msg string) {
	writeJSON(w, code, map[string]any{"error": map[string]string{"code": errCode, "message": msg}})
}
