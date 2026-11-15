package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Webhooks are catalog entities of the kind Webhook (notify.kigumi), each
// owned by a group, so teams declare their endpoints as code and the
// platform only provides the secrets they name.

const (
	webhookKind  = "webhook.notify.kigumi"
	hooksTTL     = 30 * time.Second
	hooksPerPage = 1000
	maxHookPages = 100
	maxAnswer    = 16 << 20
)

var (
	secretNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	groupRefRE   = regexp.MustCompile(`^group:[^/\s]+/[^/\s]+$`)
)

// webhook is a Webhook entity as this plugin uses it. Name is the
// destination groups route to: "<namespace>/<name>".
type webhook struct {
	Ref           string
	Name          string
	Title         string
	Groups        []string // the owner first, then those it is shared with
	URL           string
	URLSecret     string
	SigningSecret string
	TokenSecret   string
}

// webhookCache holds the catalog's webhooks, asked again after hooksTTL;
// when the catalog cannot be asked, the last ones it gave stay.
type webhookCache struct {
	s *server

	mu      sync.Mutex
	list    []*webhook
	fetched time.Time
}

func (c *webhookCache) forget() {
	c.mu.Lock()
	c.fetched = time.Time{}
	c.mu.Unlock()
}

// all answers the webhooks, sorted by ref. With an error, the list is the
// last good one, nil when there never was one.
func (c *webhookCache) all(ctx context.Context) ([]*webhook, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.list != nil && c.s.now().Sub(c.fetched) < hooksTTL {
		return c.list, nil
	}
	list, err := c.s.fetchWebhooks(ctx)
	if err != nil {
		slog.Warn("cannot read webhooks from the catalog", "err", err)
		return c.list, err
	}
	c.list, c.fetched = list, c.s.now()
	return list, nil
}

// entity is the part of a Webhook entity read here; ref fields come from
// the catalog as full refs.
type entity struct {
	Metadata struct {
		Name      string `json:"name"`
		Namespace string `json:"namespace"`
		Title     string `json:"title"`
	} `json:"metadata"`
	Spec struct {
		Owner         string   `json:"owner"`
		SharedWith    []string `json:"sharedWith"`
		URL           string   `json:"url"`
		URLSecret     string   `json:"urlSecret"`
		SigningSecret string   `json:"signingSecret"`
		TokenSecret   string   `json:"tokenSecret"`
	} `json:"spec"`
}

func (s *server) fetchWebhooks(ctx context.Context) ([]*webhook, error) {
	if s.core == "" {
		return nil, errors.New("core's address is not known (KIGUMI_CORE)")
	}
	list := []*webhook{}
	for page, offset := 0, 0; ; page++ {
		if page == maxHookPages {
			return nil, errors.New("too many webhooks")
		}
		var ans struct {
			Items []entity `json:"items"`
			Total int      `json:"total"`
		}
		q := url.Values{"kind": {webhookKind}, "limit": {strconv.Itoa(hooksPerPage)}, "offset": {strconv.Itoa(offset)}}
		if err := s.coreGet(ctx, "/_kigumi/cap/catalog.v1/entities?"+q.Encode(), &ans); err != nil {
			return nil, err
		}
		for i := range ans.Items {
			h, err := readWebhook(&ans.Items[i])
			if err != nil {
				// A broken entity is its team's to fix; the others work.
				slog.Warn("ignoring a webhook", "ref", webhookKind+":"+ans.Items[i].Metadata.Namespace+"/"+ans.Items[i].Metadata.Name, "err", err)
				continue
			}
			list = append(list, h)
		}
		offset += len(ans.Items)
		if len(ans.Items) == 0 || offset >= ans.Total {
			return list, nil
		}
	}
}

// readWebhook checks e. The catalog only warns about what its schema says
// is wrong, so the rules that keep endpoints safe are checked here too.
func readWebhook(e *entity) (*webhook, error) {
	m, sp := e.Metadata, e.Spec
	h := &webhook{Ref: webhookKind + ":" + m.Namespace + "/" + m.Name, Name: m.Namespace + "/" + m.Name, Title: clean(m.Title),
		URL: sp.URL, URLSecret: sp.URLSecret, SigningSecret: sp.SigningSecret, TokenSecret: sp.TokenSecret}
	if !groupRefRE.MatchString(sp.Owner) {
		return nil, fmt.Errorf("spec.owner %q is not a group", sp.Owner)
	}
	h.Groups = []string{sp.Owner}
	for _, g := range sp.SharedWith {
		if !groupRefRE.MatchString(g) {
			return nil, fmt.Errorf("spec.sharedWith: %q is not a group", g)
		}
		h.Groups = append(h.Groups, g)
	}
	switch {
	case (sp.URL == "") == (sp.URLSecret == ""):
		return nil, errors.New("spec: url or urlSecret, one of them")
	case sp.URL != "":
		if err := checkPlainURL(sp.URL); err != nil {
			return nil, fmt.Errorf("spec.url: %v", err)
		}
	}
	for _, f := range []struct{ key, name string }{{"urlSecret", sp.URLSecret}, {"signingSecret", sp.SigningSecret}, {"tokenSecret", sp.TokenSecret}} {
		if f.name != "" && !secretNameRE.MatchString(f.name) {
			return nil, fmt.Errorf("spec.%s %q: letters, digits, '.', '_' and '-'", f.key, f.name)
		}
	}
	return h, nil
}

// coreGet calls core as the plugin and reads a 200 answer into v.
func (s *server) coreGet(ctx context.Context, path string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.core+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+s.coreToken)
	resp, err := s.coreHTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("the catalog answered %d", resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, maxAnswer)).Decode(v)
}

// secret reads a named secret from the secrets directory.
func (c *config) secret(name string) (string, error) {
	p, err := c.secretPath(name)
	if err != nil {
		return "", err
	}
	return readFile(p)
}

// secretPath is where a named secret is, in the secrets directory.
func (c *config) secretPath(name string) (string, error) {
	if c.SecretsDir == "" {
		return "", errors.New("no secretsDir is configured")
	}
	if !secretNameRE.MatchString(name) || strings.Contains(name, "..") {
		return "", fmt.Errorf("%q is not a secret's name", name)
	}
	return c.SecretsDir + "/" + name, nil
}
