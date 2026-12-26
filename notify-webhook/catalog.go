package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog/observed"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/teamsecret"
)

// Outgoing webhooks are catalog entities of the kind OutgoingWebhook (notify.kigumi), each
// owned by a group, so teams declare their endpoints as code and the
// platform only provides the secrets they name.

const (
	webhookKind = "outgoingwebhook.notify.kigumi"
	hooksTTL    = 30 * time.Second
)

var (
	secretNameRE = teamsecret.NameRE
	groupRefRE   = regexp.MustCompile(`^group:[^/\s]+/[^/\s]+$`)
)

// webhook is an outgoing webhook entity as this plugin uses it. Name is the
// destination groups route to: "<namespace>/<name>".
type webhook struct {
	Ref           string
	Name          string
	Title         string
	Groups        []string // the owner first, then those it is shared with
	URL           string
	URLSecret     string
	SigningSecret string
	Auth          *authSpec
	TLS           *tlsSpec
	Headers       []header
}

// header is an outgoing webhook's own header: its value written in the entity, or
// in the secret ValueSecret names.
type header struct {
	Name        string `json:"name"`
	Value       string `json:"value"`
	ValueSecret string `json:"valueSecret"`
}

const (
	maxHeaders     = 10
	maxHeaderValue = 1024
)

var (
	headerNameRE = regexp.MustCompile("^[A-Za-z0-9!#$%&'*+.^_`|~-]{1,64}$")
	// reservedHeaderRE are the headers kigumi sets, which an outgoing webhook can't.
	reservedHeaderRE = regexp.MustCompile(`^(?i)(content-type|content-length|host|user-agent|authorization|webhook-.*|ce-.*)$`)
)

// newWebhookCache holds the catalog's webhooks, asked again after
// hooksTTL. It keeps the last complete answer: one the catalog gave
// before reading every source does not take webhooks away, and while
// there never was a complete one, a webhook missing may still come.
func newWebhookCache(s *server) *catalog.Cache[[]*webhook] {
	return &catalog.Cache[[]*webhook]{What: "webhooks", TTL: hooksTTL, Now: func() time.Time { return s.now() }, Fetch: s.fetchWebhooks}
}

// entity is the part of an outgoing webhook entity read here; ref fields come from
// the catalog as full refs.
type entity struct {
	Metadata struct {
		Name      string `json:"name"`
		Namespace string `json:"namespace"`
		Title     string `json:"title"`
	} `json:"metadata"`
	Spec struct {
		Owner         string    `json:"owner"`
		SharedWith    []string  `json:"sharedWith"`
		URL           string    `json:"url"`
		URLSecret     string    `json:"urlSecret"`
		SigningSecret string    `json:"signingSecret"`
		Auth          *authSpec `json:"auth"`
		TLS           *tlsSpec  `json:"tls"`
		Headers       []header  `json:"headers"`
	} `json:"spec"`
}

// fetchWebhooks reads every outgoing webhook the catalog has, as the plugin, and
// whether the catalog's answer is complete.
func (s *server) fetchWebhooks(ctx context.Context) ([]*webhook, bool, error) {
	list := []*webhook{}
	live := map[string]bool{}
	complete, err := s.catalog.List(ctx, catalog.Query{Kind: webhookKind}, "", func(b json.RawMessage) {
		var e entity
		if err := json.Unmarshal(b, &e); err != nil {
			slog.Warn("ignoring a webhook", "err", err)
			return
		}
		live[webhookKind+":"+e.Metadata.Namespace+"/"+e.Metadata.Name] = true
		s.reportReady(&e)
		h, err := readWebhook(&e)
		if err != nil {
			// A broken entity is its team's to fix; the others work.
			slog.Warn("ignoring a webhook", "ref", webhookKind+":"+e.Metadata.Namespace+"/"+e.Metadata.Name, "err", err)
			return
		}
		list = append(list, h)
	})
	if err == nil && complete {
		observed.Only(ctx, s.db, webhookKind, live)
	}
	return list, complete, err
}

// readWebhook checks e. The catalog only warns about what its schema says
// is wrong, so the rules that keep endpoints safe are checked here too.
func readWebhook(e *entity) (*webhook, error) {
	m, sp := e.Metadata, e.Spec
	h := &webhook{Ref: webhookKind + ":" + m.Namespace + "/" + m.Name, Name: m.Namespace + "/" + m.Name, Title: clean(m.Title),
		URL: sp.URL, URLSecret: sp.URLSecret, SigningSecret: sp.SigningSecret, Auth: sp.Auth, TLS: sp.TLS, Headers: sp.Headers}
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
	for _, f := range []struct{ key, name string }{{"urlSecret", sp.URLSecret}, {"signingSecret", sp.SigningSecret}} {
		if f.name != "" && !secretNameRE.MatchString(f.name) {
			return nil, fmt.Errorf("spec.%s %q: letters, digits, '.', '_' and '-'", f.key, f.name)
		}
	}
	if sp.Auth != nil {
		if err := sp.Auth.check(); err != nil {
			return nil, err
		}
	}
	if sp.TLS != nil {
		if err := sp.TLS.check(); err != nil {
			return nil, err
		}
	}
	if len(sp.Headers) > maxHeaders {
		return nil, fmt.Errorf("spec.headers: at most %d", maxHeaders)
	}
	for i, hd := range sp.Headers {
		switch {
		case !headerNameRE.MatchString(hd.Name):
			return nil, fmt.Errorf("spec.headers[%d].name %q is not a header name", i, hd.Name)
		case reservedHeaderRE.MatchString(hd.Name):
			return nil, fmt.Errorf("spec.headers[%d].name %s is kigumi's to set", i, hd.Name)
		case (hd.Value == "") == (hd.ValueSecret == ""):
			return nil, fmt.Errorf("spec.headers[%d]: value or valueSecret, one of them", i)
		case strings.ContainsAny(hd.Value, "\r\n") || len(hd.Value) > 1024:
			return nil, fmt.Errorf("spec.headers[%d].value: one line, at most 1024 characters", i)
		case hd.ValueSecret != "" && !secretNameRE.MatchString(hd.ValueSecret):
			return nil, fmt.Errorf("spec.headers[%d].valueSecret %q: letters, digits, '.', '_' and '-'", i, hd.ValueSecret)
		}
	}
	return h, nil
}

// secret reads a secret the outgoing webhook h names, from its owner's folder in
// the secrets directory (teamsecret): an outgoing webhook can name only its owner's
// secrets, also when it is shared.
func (c *config) secret(h *webhook, name string) (string, error) {
	return teamsecret.Read(c.SecretsDir, h.Groups[0], name)
}

// reportReady reports whether e can be sent to as its Ready condition,
// from what the validator says of it: the entity as written, its URL
// allowed, its secrets there. Without a configuration it waits.
func (s *server) reportReady(e *entity) {
	c := s.config()
	if c == nil || s.status == nil {
		return
	}
	ref := webhookKind + ":" + e.Metadata.Namespace + "/" + e.Metadata.Name
	ps := c.validate(e)
	if len(ps) == 0 {
		s.status.Report(ref, catalog.Condition{Type: catalog.ConditionReady, Status: "True", Reason: "Configured", Message: "Notifications routed here are sent"})
		return
	}
	reason := "Invalid"
	switch ps[0].Field {
	case "spec.url":
		reason = "URLNotAllowed"
	case "spec.urlSecret", "spec.signingSecret":
		reason = "SecretMissing"
	default:
		if strings.HasPrefix(ps[0].Field, "spec.auth.") || strings.HasPrefix(ps[0].Field, "spec.tls.") ||
			strings.HasPrefix(ps[0].Field, "spec.headers[") && strings.HasSuffix(ps[0].Field, "valueSecret") {
			reason = "SecretMissing"
		}
	}
	s.status.Report(ref, catalog.Condition{Type: catalog.ConditionReady, Status: "False", Reason: reason, Message: clip(ps[0].Message, 500)})
}

// reconcile reads the outgoing webhooks again at each change the Watcher hears
// and every hooksTTL, so each one's Ready condition follows its entity,
// the configuration and the secrets directory.
func (s *server) reconcile(ctx context.Context, w *catalog.Watcher) {
	kick := make(chan struct{}, 1)
	w.On([]string{webhookKind}, func(catalog.Change) {
		select {
		case kick <- struct{}{}:
		default:
		}
	})
	t := time.NewTicker(hooksTTL)
	defer t.Stop()
	for {
		s.hooks.Load(ctx)
		select {
		case <-ctx.Done():
			return
		case <-kick:
		case <-t.C:
		}
	}
}

// clip is s cut to at most n characters.
func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}
