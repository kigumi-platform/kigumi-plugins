package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/imageref"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/permissions"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/software"
)

// registry.v1's resolveImages, and reading images for it and for
// software-source.v1.

const (
	maxResolve = 50
	// resolveFor bounds one resolveImages.
	resolveFor = 8 * time.Second
	// clientFor is how long a registry's client is used, so a token rotated
	// in place soon takes.
	clientFor = time.Minute
	// readFor bounds one request of a registry's client, a large SBOM's
	// download included.
	readFor = time.Minute
	// pauseFor is how long a registry that has had too many requests is
	// left alone when it doesn't tell for how long.
	pauseFor = 5 * time.Minute
)

// registryClients are the registries' clients, each shared by its reads, and
// which registries asked to be left alone.
type registryClients struct {
	mu      sync.Mutex
	clients map[*registry]sharedClient
	pauses  map[string]time.Time // by the registry's id
}

type sharedClient struct {
	c    *ociClient
	made time.Time
}

func (cs *registryClients) get(reg *registry, dir string, now time.Time) (*ociClient, error) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	if s, ok := cs.clients[reg]; ok && now.Sub(s.made) < clientFor {
		return s.c, nil
	}
	c, err := newOCIClient(reg, dir)
	if err != nil {
		return nil, err
	}
	c.hc.Timeout = readFor
	for r, s := range cs.clients {
		if now.Sub(s.made) >= clientFor {
			s.c.hc.CloseIdleConnections()
			delete(cs.clients, r)
		}
	}
	if cs.clients == nil {
		cs.clients = map[*registry]sharedClient{}
	}
	cs.clients[reg] = sharedClient{c, now}
	return c, nil
}

func (cs *registryClients) paused(id string, now time.Time) bool {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	return now.Before(cs.pauses[id])
}

func (cs *registryClients) pause(id string, until time.Time) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	if cs.pauses == nil {
		cs.pauses = map[string]time.Time{}
	}
	cs.pauses[id] = until
}

// registryOf is the configured registry of an image, nil when it is on none.
func (c *config) registryOf(host string) *registry {
	for _, r := range c.Registries {
		if strings.EqualFold(r.Host, host) {
			return r
		}
	}
	return nil
}

// whyNot is why a registry didn't answer a read, and what people read of it.
// A registry that asks to be left alone is.
func (s *server) whyNot(reg *registry, err error) (software.Reason, string) {
	var re *errRegistry
	var ae *errAWS
	switch {
	case errors.As(err, &ae):
		return software.Refused, "AWS refused access to " + reg.Title + "."
	case errors.As(err, &re) && re.status == http.StatusNotFound:
		return software.NotFound, reg.Title + " doesn't have this image."
	case errors.As(err, &re) && (re.status == http.StatusUnauthorized || re.status == http.StatusForbidden):
		return software.Refused, "kigumi doesn't have access to this image in " + reg.Title + "."
	case errors.As(err, &re) && re.status == http.StatusTooManyRequests:
		s.clients.pause(reg.ID, s.now().Add(max(re.after, pauseFor)))
		return software.Unavailable, reg.Title + " has had too many requests. kigumi waits before it asks again."
	}
	return software.Unavailable, reg.Title + " can't be reached right now."
}

// unreadable is why reg's images can't be read at all now, "" when they can.
func (s *server) unreadable(reg *registry) (software.Reason, string) {
	switch {
	case !tagsReadable(reg):
		return software.Refused, "kigumi doesn't have access to " + reg.Title + "."
	case s.clients.paused(reg.ID, s.now()):
		return software.Unavailable, reg.Title + " has had too many requests. kigumi waits before it asks again."
	}
	return "", ""
}

type resolved struct {
	Image  string `json:"image"`
	Digest string `json:"digest"`
}

type unresolved struct {
	Image   string          `json:"image"`
	Reason  software.Reason `json:"reason"`
	Message string          `json:"message"`
}

func (s *server) handleResolve(w http.ResponseWriter, r *http.Request) {
	identity := r.Header.Get("X-Kigumi-Identity")
	if identity == "" {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "X-Kigumi-Identity is required")
		return
	}
	var in struct {
		Images []string `json:"images"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", `want {"images": [...]}`)
		return
	}
	if n := len(in.Images); n < 1 || n > maxResolve {
		writeError(w, http.StatusBadRequest, "bad_request", "images is 1 to 50")
		return
	}
	refs, seen := make([]imageref.Ref, len(in.Images)), map[string]bool{}
	for i, img := range in.Images {
		ref, err := imageref.Parse(img)
		if err != nil || seen[img] {
			writeError(w, http.StatusBadRequest, "bad_request", "images: each once, and an image's name such as ghcr.io/acme/receipts:1.4.2")
			return
		}
		refs[i], seen[img] = ref, true
	}
	allowed, err := s.authz.Allowed(r.Context(), identity, authz.Check{Permission: permissions.RegistryImageRead})
	switch {
	case err != nil:
		writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "permissions can't be checked right now")
		return
	case !allowed:
		writeError(w, http.StatusForbidden, "forbidden", "you don't have permission to look up images ("+permissions.RegistryImageRead+")")
		return
	}
	c := s.config()
	if c == nil {
		writeError(w, http.StatusServiceUnavailable, "not_configured", "registry is starting; try again")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), resolveFor)
	defer cancel()
	digests, fails := make([]string, len(refs)), make([]*unresolved, len(refs))
	var wg sync.WaitGroup
	sem := make(chan struct{}, readers)
	for i, ref := range refs {
		reg := c.registryOf(ref.Host)
		if reg == nil {
			continue
		}
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			d, reason, msg := s.resolve(ctx, c, reg, ref)
			if digests[i] = d; reason != "" {
				fails[i] = &unresolved{in.Images[i], reason, msg}
			}
		})
	}
	wg.Wait()
	ans := struct {
		Items    []resolved   `json:"items"`
		Failures []unresolved `json:"failures,omitempty"`
	}{Items: []resolved{}}
	for i, img := range in.Images {
		switch {
		case fails[i] != nil:
			ans.Failures = append(ans.Failures, *fails[i])
		case digests[i] != "":
			ans.Items = append(ans.Items, resolved{img, digests[i]})
		}
	}
	writeJSON(w, http.StatusOK, ans)
}

func (s *server) resolve(ctx context.Context, c *config, reg *registry, ref imageref.Ref) (digest string, reason software.Reason, msg string) {
	if ref.Digest != "" {
		return ref.Digest, "", ""
	}
	if reason, msg = s.unreadable(reg); reason == "" {
		client, err := s.clients.get(reg, c.SecretsDir, s.now())
		if err == nil {
			tag := ref.Tag
			if tag == "" {
				tag = "latest"
			}
			digest, err = client.resolve(ctx, repoName(reg, ref.Path), tag)
		}
		if err != nil {
			slog.WarnContext(ctx, "can't look up an image's digest", "registry", reg.ID, "image", ref.String(), "err", err)
			reason, msg = s.whyNot(reg, err)
		}
	}
	result := "ok"
	if reason != "" {
		result = string(reason)
	}
	s.m.resolves.WithLabelValues(reg.ID, result).Inc()
	return digest, reason, msg
}
