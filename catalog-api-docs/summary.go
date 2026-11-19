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

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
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
	identity, ok := signedIn(w, r)
	if !ok {
		return
	}
	e, ok := s.userEntity(w, r, identity)
	if !ok {
		return
	}
	def := e.definition()
	if def == "" {
		writeError(w, http.StatusUnprocessableEntity, "no_definition", "the entity has no definition")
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

// catalogEntity is what the plugin reads of a catalog entity.
type catalogEntity struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Metadata   struct {
		Name        string            `json:"name"`
		Namespace   string            `json:"namespace"`
		Title       string            `json:"title"`
		Labels      map[string]string `json:"labels"`
		Annotations map[string]string `json:"annotations"`
		Tags        []string          `json:"tags"`
	} `json:"metadata"`
	Spec struct {
		Type       string `json:"type"`
		Lifecycle  string `json:"lifecycle"`
		Definition any    `json:"definition"`
	} `json:"spec"`
	Relations []struct {
		Type      string `json:"type"`
		TargetRef string `json:"targetRef"`
	} `json:"relations"`
}

// forMatch is e as an entity selector looks at it. Of spec it has the type
// and lifecycle only, so a match on fields sees nothing else.
func (e *catalogEntity) forMatch() entitymatch.Entity {
	m := entitymatch.Entity{
		APIVersion: e.APIVersion, Kind: e.Kind, Namespace: e.Metadata.Namespace, Name: e.Metadata.Name,
		Type: e.Spec.Type, Lifecycle: e.Spec.Lifecycle, Tags: e.Metadata.Tags, Labels: e.Metadata.Labels, Annotations: e.Metadata.Annotations,
		Spec:     map[string]any{"type": e.Spec.Type, "lifecycle": e.Spec.Lifecycle},
		Metadata: map[string]any{"name": e.Metadata.Name, "namespace": e.Metadata.Namespace, "title": e.Metadata.Title},
	}
	for _, r := range e.Relations {
		m.Relations = append(m.Relations, entitymatch.Relation{Type: r.Type, Target: r.TargetRef})
	}
	return m
}

// definition is the entity's spec.definition as text, "" when it has none.
func (e *catalogEntity) definition() string {
	switch d := e.Spec.Definition.(type) {
	case string:
		if strings.TrimSpace(d) != "" {
			return d
		}
	case map[string]any:
		b, _ := json.Marshal(d)
		return string(b)
	}
	return ""
}

// entity reads an entity from catalog.v1 as the user. On failure code is
// the status to answer with.
func (s *server) entity(ctx context.Context, identity, kind, ns, name string) (e *catalogEntity, code int, err error) {
	if s.core == "" {
		return nil, http.StatusServiceUnavailable, errors.New("the catalog cannot be reached")
	}
	u := s.core + "/_kigumi/cap/catalog.v1/entities/" + url.PathEscape(kind) + "/" + url.PathEscape(ns) + "/" + url.PathEscape(name)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	req.Header.Set("Authorization", "Bearer "+s.coreToken)
	req.Header.Set("X-Kigumi-Identity", identity)
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, http.StatusBadGateway, errors.New("the catalog cannot be reached")
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return nil, http.StatusNotFound, errors.New("no such entity")
	case resp.StatusCode != http.StatusOK:
		return nil, http.StatusBadGateway, errors.New("the catalog answered " + resp.Status)
	}
	e = &catalogEntity{}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxEntity)).Decode(e); err != nil {
		return nil, http.StatusBadGateway, errors.New("malformed entity")
	}
	return e, 0, nil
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
