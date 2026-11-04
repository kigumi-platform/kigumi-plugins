package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	catalogTimeout = 5 * time.Second
	maxEntity      = 16 << 20
	maxServers     = 5
)

// refRE is a full entity ref, kind:namespace/name.
var refRE = regexp.MustCompile(`^([a-z][a-z0-9]*):([a-z0-9][a-z0-9._-]*)/([A-Za-z0-9][A-Za-z0-9._-]*)$`)

var methods = []string{"get", "put", "post", "delete", "options", "head", "patch", "trace"}

// summary is what the API summary card shows.
type summary struct {
	Title      string   `json:"title"`
	Version    string   `json:"version"`
	OpenAPI    string   `json:"openapi"`
	Operations int      `json:"operations"`
	Servers    []string `json:"servers"`
}

// handleSummary serves GET /api<mount>/summary?ref=<entity ref>: the
// summary of that API entity's definition. The entity is read from
// catalog.v1 as the signed-in user, so only users who may read it get an
// answer.
func (s *server) handleSummary(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use GET")
		return
	}
	identity := r.Header.Get("X-Kigumi-Identity")
	if identity == "" {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "sign in first")
		return
	}
	m := refRE.FindStringSubmatch(r.URL.Query().Get("ref"))
	if m == nil {
		writeError(w, http.StatusBadRequest, "bad_ref", "ref must be kind:namespace/name")
		return
	}
	def, code, err := s.definition(r.Context(), identity, m[1], m[2], m[3])
	if err != nil {
		writeError(w, code, errorCode(code), err.Error())
		return
	}
	sum, err := summarize(def)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, "invalid_definition", err.Error())
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, sum)
}

// definition reads spec.definition of the entity from catalog.v1 as the user.
// On failure code is the status to answer with.
func (s *server) definition(ctx context.Context, identity, kind, ns, name string) (def string, code int, err error) {
	if s.core == "" {
		return "", http.StatusServiceUnavailable, errors.New("the catalog cannot be reached")
	}
	u := s.core + "/_kigumi/cap/catalog.v1/entities/" + url.PathEscape(kind) + "/" + url.PathEscape(ns) + "/" + url.PathEscape(name)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return "", http.StatusInternalServerError, err
	}
	req.Header.Set("Authorization", "Bearer "+s.coreToken)
	req.Header.Set("X-Kigumi-Identity", identity)
	resp, err := s.client.Do(req)
	if err != nil {
		return "", http.StatusBadGateway, errors.New("the catalog cannot be reached")
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return "", http.StatusNotFound, errors.New("no such entity")
	case resp.StatusCode != http.StatusOK:
		return "", http.StatusBadGateway, errors.New("the catalog answered " + resp.Status)
	}
	var e struct {
		Kind string `json:"kind"`
		Spec struct {
			Type       string `json:"type"`
			Definition any    `json:"definition"`
		} `json:"spec"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxEntity)).Decode(&e); err != nil {
		return "", http.StatusBadGateway, errors.New("malformed entity")
	}
	switch d := e.Spec.Definition.(type) {
	case string:
		if strings.TrimSpace(d) != "" {
			return d, 0, nil
		}
	case map[string]any:
		b, _ := json.Marshal(d)
		return string(b), 0, nil
	}
	return "", http.StatusUnprocessableEntity, errors.New("the entity has no definition")
}

// summarize reads an OpenAPI document, YAML or JSON.
func summarize(def string) (summary, error) {
	var doc struct {
		OpenAPI string `yaml:"openapi"`
		Swagger string `yaml:"swagger"`
		Info    struct {
			Title   string `yaml:"title"`
			Version string `yaml:"version"`
		} `yaml:"info"`
		Servers []struct {
			URL string `yaml:"url"`
		} `yaml:"servers"`
		Paths map[string]map[string]any `yaml:"paths"`
	}
	if err := yaml.Unmarshal([]byte(def), &doc); err != nil {
		return summary{}, errors.New("the definition is not valid YAML or JSON")
	}
	out := summary{Title: doc.Info.Title, Version: doc.Info.Version, OpenAPI: doc.OpenAPI, Servers: []string{}}
	if out.OpenAPI == "" && doc.Swagger != "" {
		out.OpenAPI = "Swagger " + doc.Swagger
	}
	if out.OpenAPI == "" {
		return summary{}, errors.New("the definition is not an OpenAPI document")
	}
	for _, item := range doc.Paths {
		for k := range item {
			if slices.Contains(methods, strings.ToLower(k)) {
				out.Operations++
			}
		}
	}
	for _, sv := range doc.Servers {
		if len(out.Servers) == maxServers {
			break
		}
		if sv.URL != "" {
			out.Servers = append(out.Servers, sv.URL)
		}
	}
	return out, nil
}

func errorCode(status int) string {
	switch status {
	case http.StatusNotFound:
		return "not_found"
	case http.StatusUnprocessableEntity:
		return "no_definition"
	case http.StatusServiceUnavailable:
		return "catalog_unavailable"
	}
	return "catalog_error"
}
