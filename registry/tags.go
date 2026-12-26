package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/permissions"
)

// registry.v1's listTags: an oci Repository's tags, read from its registry
// when asked, as the Tags tab shows them.

const (
	// answerFor is how long a Repository's tags are answered from what was
	// read, unless a push to it is heard first.
	answerFor = time.Minute
	// readers is how many tags' manifests are read at once.
	readers = 8
)

// tag is registry.v1's Tag.
type tag struct {
	Name         string     `json:"name"`
	Kind         string     `json:"kind"`
	Digest       string     `json:"digest,omitempty"`
	ArtifactType string     `json:"artifactType,omitempty"`
	Platforms    []string   `json:"platforms,omitempty"`
	Created      *time.Time `json:"created,omitempty"`
	Size         int64      `json:"size,omitempty"`
	Chart        *chart     `json:"chart,omitempty"`
	Signed       bool       `json:"signed,omitempty"`
	Attested     bool       `json:"attested,omitempty"`
	SBOM         bool       `json:"sbom,omitempty"`
}

type chart struct {
	Name       string `json:"name,omitempty"`
	Version    string `json:"version,omitempty"`
	AppVersion string `json:"appVersion,omitempty"`
}

// tagsAnswer is registry.v1's Tags.
type tagsAnswer struct {
	Items         []tag     `json:"items"`
	Image         string    `json:"image"`
	NextCursor    string    `json:"nextCursor,omitempty"`
	Total         int       `json:"total"`
	Truncated     bool      `json:"truncated,omitempty"`
	RegistryTitle string    `json:"registryTitle,omitempty"`
	UpdatedAt     time.Time `json:"updatedAt"`
}

// answers keeps what was read, by request, each under its Repository so a
// push to it drops them.
type answers struct {
	mu    sync.Mutex
	items map[string]kept
}

type kept struct {
	ref string
	at  time.Time
	ans tagsAnswer
}

func (a *answers) get(key string, now time.Time) (tagsAnswer, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	k, ok := a.items[key]
	if !ok || now.Sub(k.at) >= answerFor {
		return tagsAnswer{}, false
	}
	return k.ans, true
}

func (a *answers) put(key, ref string, ans tagsAnswer, now time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.items == nil || len(a.items) > 1000 {
		a.items = map[string]kept{}
	}
	a.items[key] = kept{ref, now, ans}
}

// drop forgets what was read of the Repositories refs.
func (a *answers) drop(refs []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for key, k := range a.items {
		if slices.Contains(refs, k.ref) {
			delete(a.items, key)
		}
	}
}

// ociOf answers the configured registry of an oci:// URL and the
// repository's path on it, nil when no registry serves it.
func ociOf(c *config, raw string) (*registry, string) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "oci" || u.Host == "" {
		return nil, ""
	}
	p := strings.Trim(u.Path, "/")
	if !pathRE.MatchString(p) {
		return nil, ""
	}
	for _, r := range c.Registries {
		if strings.EqualFold(r.Host, u.Host) {
			return r, p
		}
	}
	return nil, ""
}

// tagsReadable says whether the registry's tags can be read at all: ECR's
// only with read source aws.
func tagsReadable(r *registry) bool { return r.Type != typeECR || r.ecr != nil }

// repoFor answers, for a request on the Repository the path names, its
// registry and path there, once the caller may read it and holds
// registry.tag.read on it; or answers the request and nil.
func (s *server) repoFor(w http.ResponseWriter, r *http.Request) (*config, *registry, string, string) {
	identity := r.Header.Get("X-Kigumi-Identity")
	if identity == "" {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "X-Kigumi-Identity is required")
		return nil, nil, "", ""
	}
	c := s.config()
	if c == nil {
		writeError(w, http.StatusServiceUnavailable, "not_configured", "registry is starting; try again")
		return nil, nil, "", ""
	}
	ref := "repository:" + strings.ToLower(r.PathValue("namespace")) + "/" + strings.ToLower(r.PathValue("name"))
	raw, err := s.catalog.ReadAs(r.Context(), ref, identity)
	switch {
	case errors.Is(err, catalog.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "no such Repository")
		return nil, nil, "", ""
	case err != nil:
		slog.WarnContext(r.Context(), "cannot read the Repository", "entity", ref, "err", err)
		writeError(w, http.StatusServiceUnavailable, "catalog_unavailable", "the catalog is unavailable right now")
		return nil, nil, "", ""
	}
	allowed, err := s.authz.Allowed(r.Context(), identity, authz.Check{Permission: permissions.RegistryTagRead, Resource: &authz.Resource{Type: "catalog-entity", Ref: ref}})
	switch {
	case err != nil:
		writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "permissions can't be checked right now")
		return nil, nil, "", ""
	case !allowed:
		writeError(w, http.StatusForbidden, "forbidden", "you don't have permission to do this on the Repository ("+permissions.RegistryTagRead+")")
		return nil, nil, "", ""
	}
	reg, p := ociOf(c, specURL(raw))
	if reg == nil || !tagsReadable(reg) {
		writeError(w, http.StatusNotFound, "no_registry", "the Repository is on no registry whose tags registry reads")
		return nil, nil, "", ""
	}
	return c, reg, p, ref
}

func specURL(raw []byte) string {
	var e struct {
		Spec struct {
			URL string `json:"url"`
		} `json:"spec"`
	}
	json.Unmarshal(raw, &e)
	return e.Spec.URL
}

// registryFailed answers a read the registry refused or failed.
func (s *server) registryFailed(w http.ResponseWriter, r *http.Request, reg *registry, err error) {
	slog.WarnContext(r.Context(), "registry read failed", "registry", reg.ID, "err", err)
	var re *errRegistry
	var ae *errAWS
	result := "failed"
	switch {
	case errors.As(err, &ae):
		result = "refused"
		writeError(w, http.StatusServiceUnavailable, "registry_error", "AWS refused ECR's authorization token: check registries."+reg.ID+".read and the plugin's AWS credentials")
	case errors.As(err, &re) && re.status == http.StatusNotFound:
		result = "not_found"
		writeError(w, http.StatusNotFound, "not_found", "the registry has no such repository")
	case errors.As(err, &re) && (re.status == http.StatusUnauthorized || re.status == http.StatusForbidden):
		result = "refused"
		writeError(w, http.StatusServiceUnavailable, "registry_error", "the registry refused the read ("+strconv.Itoa(re.status)+"): check registries."+reg.ID+".read")
	case errors.As(err, &re) && re.status != 0:
		writeError(w, http.StatusServiceUnavailable, "registry_error", "the registry answered "+strconv.Itoa(re.status))
	default:
		result = "unreachable"
		writeError(w, http.StatusServiceUnavailable, "registry_unavailable", "the registry can't be reached right now")
	}
	s.m.tagReads.WithLabelValues(reg.ID, result).Inc()
}

// cosignRE is a tag cosign puts beside a digest it signs or attests.
var cosignRE = regexp.MustCompile(`^sha256-([0-9a-f]{64})\.(sig|att|sbom)$`)

func (s *server) handleTags(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	filter := q.Get("q")
	if len(filter) > 128 {
		writeError(w, http.StatusBadRequest, "bad_request", "q is at most 128 characters")
		return
	}
	limit := 25
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 100 {
			writeError(w, http.StatusBadRequest, "bad_request", "limit is 1 to 100")
			return
		}
		limit = n
	}
	offset := 0
	if v := q.Get("cursor"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || n > maxTags {
			writeError(w, http.StatusBadRequest, "bad_cursor", "cursor is a nextCursor of an answer before")
			return
		}
		offset = n
	}
	c, reg, p, ref := s.repoFor(w, r)
	if reg == nil {
		return
	}
	key := strings.Join([]string{ref, filter, strconv.Itoa(limit), strconv.Itoa(offset)}, "\x00")
	if ans, ok := s.answers.get(key, s.now()); ok {
		s.m.tagReads.WithLabelValues(reg.ID, "cached").Inc()
		writeJSON(w, http.StatusOK, ans)
		return
	}
	client, err := newOCIClient(reg, c.SecretsDir)
	if err != nil {
		slog.ErrorContext(r.Context(), "cannot read the registry's credential", "registry", reg.ID, "err", err)
		writeError(w, http.StatusServiceUnavailable, "registry_unavailable", "the registry's credential can't be read right now")
		return
	}
	name := repoName(reg, p)
	all, truncated, err := client.tags(r.Context(), name)
	if err != nil {
		s.registryFailed(w, r, reg, err)
		return
	}
	marks := map[string]*tag{} // cosign's, by the digest they are for
	var names []string
	for _, t := range all {
		if m := cosignRE.FindStringSubmatch(t); m != nil {
			mk := marks["sha256:"+m[1]]
			if mk == nil {
				mk = &tag{}
				marks["sha256:"+m[1]] = mk
			}
			switch m[2] {
			case "sig":
				mk.Signed = true
			case "att":
				mk.Attested = true
			case "sbom":
				mk.SBOM = true
			}
			continue
		}
		if strings.Contains(strings.ToLower(t), strings.ToLower(filter)) {
			names = append(names, t)
		}
	}
	slices.SortFunc(names, byVersion)
	ans := tagsAnswer{Items: []tag{}, Image: reg.Host + "/" + p, Total: len(names), Truncated: truncated, RegistryTitle: reg.Title, UpdatedAt: s.now().UTC()}
	page := names[min(offset, len(names)):min(offset+limit, len(names))]
	if offset+limit < len(names) {
		ans.NextCursor = strconv.Itoa(offset + limit)
	}
	ans.Items = make([]tag, len(page))
	var wg sync.WaitGroup
	sem := make(chan struct{}, readers)
	for i, n := range page {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			ans.Items[i] = describe(r.Context(), client, name, n)
		}()
	}
	wg.Wait()
	for i := range ans.Items {
		if mk := marks[ans.Items[i].Digest]; mk != nil {
			ans.Items[i].Signed, ans.Items[i].Attested, ans.Items[i].SBOM = mk.Signed, mk.Attested, mk.SBOM
		}
	}
	s.answers.put(key, ref, ans, s.now())
	s.m.tagReads.WithLabelValues(reg.ID, "ok").Inc()
	writeJSON(w, http.StatusOK, ans)
}

// describe reads what tag n is; what can't be read is left out, so one
// unreadable tag still lists.
func describe(ctx context.Context, c *ociClient, name, n string) tag {
	t := tag{Name: n, Kind: "artifact"}
	m, err := c.manifest(ctx, name, n)
	if err != nil {
		slog.DebugContext(ctx, "cannot read a tag's manifest", "repository", name, "tag", n, "err", err)
		return t
	}
	t.Digest = m.digest
	t.Created = annotatedTime(m.Annotations)
	switch m.MediaType {
	case mtOCIIndex, mtDockerList:
		t.Kind = "index"
		var first string
		for _, d := range m.Manifests {
			// Attestation manifests BuildKit adds are platform unknown/unknown.
			if d.Platform == nil || d.Platform.OS == "unknown" || len(t.Platforms) == 50 {
				continue
			}
			pl := d.Platform.OS + "/" + d.Platform.Architecture
			if d.Platform.Variant != "" {
				pl += "/" + d.Platform.Variant
			}
			t.Platforms = append(t.Platforms, pl)
			if first == "" || pl == "linux/amd64" {
				first = d.Digest
			}
		}
		if first != "" {
			if one, err := c.manifest(ctx, name, first); err == nil {
				img := image(ctx, c, name, one)
				t.Size = img.Size
				t.Created = cmp.Or(t.Created, img.Created)
			}
		}
		if t.ArtifactType = m.ArtifactType; t.ArtifactType != "" {
			t.Kind = "artifact"
		}
	default:
		img := image(ctx, c, name, m)
		img.Name, img.Digest, img.Created = n, t.Digest, cmp.Or(t.Created, img.Created)
		return img
	}
	return t
}

// image is what a manifest is: an image, a Helm chart or another
// artifact.
func image(ctx context.Context, c *ociClient, name string, m *manifest) tag {
	t := tag{Kind: "artifact"}
	for _, l := range m.Layers {
		t.Size += l.Size
	}
	switch {
	case m.Config.MediaType == mtHelmConfig:
		t.Kind, t.ArtifactType = "helm", mtHelmConfig
		var ch chart
		if c.blob(ctx, name, m.Config.Digest, &ch) == nil {
			t.Chart = &chart{Name: clip(ch.Name, 256), Version: clip(ch.Version, 128), AppVersion: clip(ch.AppVersion, 128)}
		}
	case m.ArtifactType == "" && (m.Config.MediaType == mtOCIConfig || m.Config.MediaType == mtDockerConfig):
		t.Kind = "image"
		var cfg struct {
			Created      *time.Time `json:"created"`
			OS           string     `json:"os"`
			Architecture string     `json:"architecture"`
			Variant      string     `json:"variant"`
		}
		if c.blob(ctx, name, m.Config.Digest, &cfg) == nil {
			if cfg.OS != "" && cfg.Architecture != "" {
				pl := cfg.OS + "/" + cfg.Architecture
				if cfg.Variant != "" {
					pl += "/" + cfg.Variant
				}
				t.Platforms = []string{clip(pl, 64)}
			}
			// 1970 is what reproducible builds write: no time at all.
			if cfg.Created != nil && cfg.Created.Year() > 1970 {
				u := cfg.Created.UTC()
				t.Created = &u
			}
		}
	default:
		t.ArtifactType = clip(cmp.Or(m.ArtifactType, m.Config.MediaType), 256)
	}
	return t
}

// annotatedTime is org.opencontainers.image.created, when there.
func annotatedTime(a map[string]string) *time.Time {
	v, err := time.Parse(time.RFC3339, a["org.opencontainers.image.created"])
	if err != nil || v.Year() <= 1970 {
		return nil
	}
	v = v.UTC()
	return &v
}

func clip(s string, n int) string { return s[:min(len(s), n)] }

// versionRE is a version tag: v1.2.3, 1.2, 1.2.3-rc.1.
var versionRE = regexp.MustCompile(`^v?(\d+)(?:\.(\d+))?(?:\.(\d+))?(?:-([0-9A-Za-z.-]+))?$`)

// byVersion orders tags as people look for them: versions first, newest
// first, a release before its pre-releases; then the others by name.
func byVersion(a, b string) int {
	ma, mb := versionRE.FindStringSubmatch(a), versionRE.FindStringSubmatch(b)
	switch {
	case ma == nil && mb == nil:
		return strings.Compare(a, b)
	case ma == nil:
		return 1
	case mb == nil:
		return -1
	}
	for i := 1; i <= 3; i++ {
		x, _ := strconv.Atoi(ma[i])
		y, _ := strconv.Atoi(mb[i])
		if x != y {
			return y - x
		}
	}
	switch {
	case ma[4] == mb[4]:
		return strings.Compare(a, b)
	case ma[4] == "":
		return -1
	case mb[4] == "":
		return 1
	}
	return comparePre(mb[4], ma[4])
}

// comparePre compares pre-releases as semver does: numbers as numbers.
func comparePre(a, b string) int {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < min(len(pa), len(pb)); i++ {
		x, ex := strconv.Atoi(pa[i])
		y, ey := strconv.Atoi(pb[i])
		switch {
		case ex == nil && ey == nil && x != y:
			return x - y
		case ex != nil || ey != nil:
			if c := strings.Compare(pa[i], pb[i]); c != 0 {
				return c
			}
		}
	}
	return len(pa) - len(pb)
}
