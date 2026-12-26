package main

import (
	"cmp"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/identity"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

// openapiDoc documents the plugin's own API; the manifest points core at it.
//
//go:embed openapi.yml
var openapiDoc []byte

var prefixRE = regexp.MustCompile(`^(/[A-Za-z0-9._~-]+)+$`)

// mountPrefix reads X-Forwarded-Prefix. Only plain absolute paths are accepted
// (never "//host" or a scheme), so links built from it cannot leave the site.
func mountPrefix(r *http.Request) string {
	p := strings.TrimRight(r.Header.Get("X-Forwarded-Prefix"), "/")
	if prefixRE.MatchString(p) {
		return p
	}
	return defaultMount
}

// serveAPI answers /api<mount>/events, /api<mount>/prefs and the API
// document.
func (s *server) serveAPI(w http.ResponseWriter, r *http.Request) {
	rest, ok := strings.CutPrefix(r.URL.Path, "/api"+mountPrefix(r))
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "not found")
		return
	}
	allow := map[string]string{"/openapi.yml": "GET, HEAD", "/events": "GET, HEAD", "/prefs": "GET, HEAD, PUT"}[rest]
	method := r.Method
	if method == http.MethodHead {
		method = http.MethodGet
	}
	switch {
	case allow == "":
		writeError(w, http.StatusNotFound, "not_found", "not found")
		return
	case !strings.Contains(allow, method):
		w.Header().Set("Allow", allow)
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		return
	case rest == "/openapi.yml":
		w.Header().Set("Content-Type", "application/yaml")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Write(openapiDoc)
		return
	}
	st := s.settings.Load()
	if st == nil {
		writeError(w, http.StatusServiceUnavailable, "not_configured", "the calendar is starting; try again shortly")
		return
	}
	v, ok := s.viewer(w, r)
	if !ok {
		return
	}
	switch {
	case rest == "/events":
		s.handleEvents(w, r, st, v)
	case method == http.MethodGet:
		s.handleGetPrefs(w, r, v)
	default:
		s.handlePutPrefs(w, r, v)
	}
}

// viewer is the person calling.
type viewer struct {
	identity.Identity
	raw string
}

// canChoose reports whether v keeps choices: signed-in people, not
// guests or service accounts.
func (v viewer) canChoose() bool { return !v.Guest && strings.HasPrefix(v.Sub, "user:") }

// viewer answers the person calling, or writes why there is none.
func (s *server) viewer(w http.ResponseWriter, r *http.Request) (viewer, bool) {
	raw := r.Header.Get(identity.Header)
	if raw == "" {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "sign in to see the calendar")
		return viewer{}, false
	}
	id, err := s.verifier.Verify(r.Context(), raw)
	switch {
	case errors.Is(err, identity.ErrUnavailable):
		writeError(w, http.StatusServiceUnavailable, "unavailable", "cannot check who you are now; try again shortly")
		return viewer{}, false
	case err != nil:
		writeError(w, http.StatusUnauthorized, "unauthenticated", "invalid identity")
		return viewer{}, false
	}
	return viewer{Identity: id, raw: raw}, true
}

// shownLayer is a layer as the page gets it.
type shownLayer struct {
	ID          string `json:"id"` // <plugin>/<id>
	Source      string `json:"source"`
	SourceTitle string `json:"sourceTitle"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	Color       string `json:"color"`
	On          bool   `json:"on"`
}

type unavailable struct {
	Source      string `json:"source"`
	SourceTitle string `json:"sourceTitle"`
	Message     string `json:"message"`
}

// handleEvents answers every source's layers and events for the range, the
// layers named <plugin>/<id>, with the admin's settings and the viewer's
// choices.
func (s *server) handleEvents(w http.ResponseWriter, r *http.Request, st *settings, v viewer) {
	q := r.URL.Query()
	win, err := parseWindow(q.Get("from"), q.Get("to"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_range", err.Error())
		return
	}
	entity := q.Get("entity")
	if entity != "" && (len(entity) > maxRef || !entityRefRE.MatchString(entity)) {
		writeError(w, http.StatusBadRequest, "bad_entity", "entity must be an entity ref in full form, such as group:default/platform")
		return
	}
	mine, err := s.viewerPrefs(r.Context(), v)
	if err != nil {
		prefsFailed(w, r, err)
		return
	}
	choices := mine.Layers
	out := struct {
		Layers      []shownLayer  `json:"layers"`
		Events      []event       `json:"events"`
		Complete    bool          `json:"complete"`
		Unavailable []unavailable `json:"unavailable"`
	}{Layers: []shownLayer{}, Events: []event{}, Complete: true, Unavailable: []unavailable{}}
	for _, res := range s.gather(r.Context(), v, win, entity, st.cacheTTL) {
		if res.err != nil {
			out.Complete = false
			out.Unavailable = append(out.Unavailable, unavailable{res.source, res.title, clean(res.err.Error(), 300)})
			continue
		}
		out.Complete = out.Complete && res.ans.Complete
		disabled := map[string]bool{}
		for _, l := range res.ans.Layers {
			name := res.source + "/" + l.ID
			set := st.layers[name]
			if set.Disabled {
				disabled[l.ID] = true
				continue
			}
			// The admin's default, else the provider's.
			def := cmp.Or(set.Default, l.Default)
			sl := shownLayer{ID: name, Source: res.source, SourceTitle: res.title, Title: l.Title, Description: l.Description, Color: l.Color, On: def != "off"}
			if set.Title != "" {
				sl.Title = set.Title
			}
			if set.Color != "" {
				sl.Color = set.Color
			}
			if sl.Color == "" {
				sl.Color = colorFor(name)
			}
			if on, ok := choices[name]; ok {
				sl.On = on
			}
			out.Layers = append(out.Layers, sl)
		}
		for _, e := range res.ans.Events {
			if disabled[e.Layer] {
				continue
			}
			e.Layer = res.source + "/" + e.Layer
			e.ID = res.source + "/" + e.ID
			out.Events = append(out.Events, e)
		}
	}
	sortEvents(out.Events)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}

// colorFor picks a color for a layer that has none, the same each time.
func colorFor(name string) string {
	h := uint32(2166136261) // FNV-1a
	for i := 0; i < len(name); i++ {
		h = (h ^ uint32(name[i])) * 16777619
	}
	return colors[h%uint32(len(colors))]
}

// viewerPrefs answers v's choices; none for those who keep none.
func (s *server) viewerPrefs(ctx context.Context, v viewer) (prefs, error) {
	if !v.canChoose() {
		return prefs{Layers: map[string]bool{}}, nil
	}
	return s.prefs.get(ctx, v.Sub)
}

// handleGetPrefs answers v's choices.
func (s *server) handleGetPrefs(w http.ResponseWriter, r *http.Request, v viewer) {
	p, err := s.viewerPrefs(r.Context(), v)
	if err != nil {
		prefsFailed(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

// prefsFailed answers a call whose choices could not be read or saved. The
// defaults in their place would show, and then save, what nobody chose.
func prefsFailed(w http.ResponseWriter, r *http.Request, err error) {
	if !errors.Is(err, store.ErrUnavailable) {
		slog.ErrorContext(r.Context(), "cannot read or save calendar choices", "err", err)
	}
	w.Header().Set("Retry-After", "10")
	writeError(w, http.StatusServiceUnavailable, "store_unavailable", "your calendar choices can't be reached right now; try again shortly")
}

// handlePutPrefs replaces v's choices.
func (s *server) handlePutPrefs(w http.ResponseWriter, r *http.Request, v viewer) {
	if !sameOrigin(r) {
		writeError(w, http.StatusForbidden, "forbidden", "changes must come from this site's own pages")
		return
	}
	if !v.canChoose() {
		writeError(w, http.StatusForbidden, "forbidden", "only signed-in people keep calendar choices")
		return
	}
	var p prefs
	dec := json.NewDecoder(io.LimitReader(r.Body, maxBodyBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "want {\"layers\":{\"<plugin>/<id>\":true}}")
		return
	}
	if len(p.Layers) > maxPrefLayers {
		writeError(w, http.StatusBadRequest, "bad_request", fmt.Sprintf("at most %d layers", maxPrefLayers))
		return
	}
	names := make([]string, 0, len(p.Layers))
	for n := range p.Layers {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		if !layerNameRE.MatchString(n) {
			writeError(w, http.StatusBadRequest, "bad_request", fmt.Sprintf("%q is not a layer, <plugin>/<id>", n))
			return
		}
	}
	if err := s.prefs.set(r.Context(), v.Sub, p); err != nil {
		prefsFailed(w, r, err)
		return
	}
	s.handleGetPrefs(w, r, v)
}

// sameOrigin reports whether a browser sent r from this site's own pages.
// Requests from outside browsers carry neither header.
func sameOrigin(r *http.Request) bool {
	if v := r.Header.Get("Sec-Fetch-Site"); v != "" {
		return v == "same-origin"
	}
	if o := r.Header.Get("Origin"); o != "" {
		host := r.Header.Get("X-Forwarded-Host")
		if host == "" {
			host = r.Host
		}
		u, err := url.Parse(o)
		return err == nil && u.Host == host
	}
	return true
}
