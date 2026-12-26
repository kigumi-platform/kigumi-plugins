package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/audit"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/identity"
)

// token-exchange.v1: see federation.go for who decides what.

const (
	exchangePath = "/_kigumi/cap/token-exchange.v1/exchange"
	tokenTypeJWT = "urn:ietf:params:oauth:token-type:jwt"
	tokenTypeID  = "urn:ietf:params:oauth:token-type:id_token"
	// maxRecordedClaims bounds the claims kept on an exchanged token.
	maxRecordedClaims = 8
)

// invalidGrant is all a caller is told of a refusal of its token.
const invalidGrant = "the token is not valid, not from an issuer accepted here, exchanged before, or no trust rule of the account accepts it"

// handleExchange gives a short-lived token of a service account for a
// platform's token that one of the account's trust rules accepts
// (token-exchange.v1 exchange). Every outcome is counted by issuer and
// result and logged; the caller learns only invalid_grant.
func (s *server) handleExchange(w http.ResponseWriter, r *http.Request) {
	cfg := s.config()
	if cfg == nil {
		writeError(w, http.StatusServiceUnavailable, "not_configured", "the plugin has not received its configuration yet")
		return
	}
	if len(cfg.Federation.Issuers) == 0 {
		writeError(w, http.StatusServiceUnavailable, "not_configured", "token exchange is not set up here: no issuers are accepted (federation.issuers)")
		return
	}
	var in struct {
		SubjectToken     string   `json:"subjectToken"`
		SubjectTokenType string   `json:"subjectTokenType"`
		ServiceAccount   string   `json:"serviceAccount"`
		LifetimeSeconds  *int     `json:"lifetimeSeconds"`
		Scopes           []string `json:"scopes"`
		Permissions      []string `json:"permissions"`
	}
	if !readCapJSON(w, r, &in) {
		return
	}
	from := cleanClient(r.Header.Get("X-Forwarded-For"), r.Header.Get("User-Agent"))
	// verified is the platform's token, once its signature is checked: an
	// event names only a verified token's subject.
	var verified subject
	logRefusal := func(f *refusal, issuer string, claims map[string]any) {
		s.exchanges.WithLabelValues(issuer, f.result).Inc()
		ev := audit.Event{Type: typeExchange, Outcome: audit.Denied, Reason: reasonOf(f.result), Actor: exchangeActor(in.ServiceAccount, verified)}
		if f.fault {
			ev.Outcome = audit.Failure
		}
		if isAccount(in.ServiceAccount) {
			ev.Resource = &audit.Resource{Type: "serviceaccount", ID: in.ServiceAccount}
		}
		s.report(r, ev)
		attrs := []any{"audit", true, "result", f.result, "detail", f.detail, "issuer", issuer, "account", in.ServiceAccount, "from", from.IP}
		if sub, ok := claims["sub"].(string); ok {
			attrs = append(attrs, "subject", sub)
		}
		slog.WarnContext(r.Context(), "token exchange refused", attrs...)
	}
	bad := func(msg string) {
		logRefusal(refuse(exchangeBadRequest, "%s", msg), "unknown", nil)
		writeError(w, http.StatusBadRequest, "bad_request", msg)
	}
	switch {
	case in.SubjectToken == "" || len(in.SubjectToken) > 16384:
		bad("send subjectToken, the platform's token, up to 16384 characters")
		return
	case in.SubjectTokenType != "" && in.SubjectTokenType != tokenTypeJWT && in.SubjectTokenType != tokenTypeID:
		bad("subjectTokenType is " + tokenTypeJWT + " or " + tokenTypeID)
		return
	case !isAccount(in.ServiceAccount) || len(in.ServiceAccount) > 256:
		bad("serviceAccount is the account to act as, serviceaccount:<namespace>/<name>")
		return
	case in.LifetimeSeconds != nil && (*in.LifetimeSeconds < 60 || *in.LifetimeSeconds > maxFederationLifetime*60):
		bad("lifetimeSeconds is 60 to " + strconv.Itoa(maxFederationLifetime*60))
		return
	case len(in.Scopes) > maxScopes || len(in.Permissions) > maxScopes:
		bad("a token takes at most " + strconv.Itoa(maxScopes) + " scopes and " + strconv.Itoa(maxScopes) + " permissions")
		return
	}
	sub, f := s.verifySubject(r.Context(), cfg.Federation, in.SubjectToken)
	if f != nil {
		label := sub.issuer.Name
		if label == "" {
			label = "unknown"
		}
		logRefusal(f, label, sub.claims)
		s.writeRefusal(w, f)
		return
	}
	verified = sub
	issuer := sub.issuer.Name
	// Remembered past the last moment any replica takes it, their clocks
	// being a little apart.
	switch first, err := s.replays.Add(r.Context(), sub.replay, "", sub.exp.Add(2*clockSkew).Sub(s.now())); {
	case err != nil:
		f := &refusal{result: exchangeUnavailable, detail: err.Error(), fault: true}
		logRefusal(f, issuer, sub.claims)
		s.writeRefusal(w, f)
		return
	case !first:
		f := refuse(exchangeReplay, "exchanged before")
		logRefusal(f, issuer, sub.claims)
		s.writeRefusal(w, f)
		return
	}
	// Refused from here on, the token may be tried again, such as for
	// another account.
	keep := false
	defer func() {
		if keep {
			return
		}
		if err := s.replays.Delete(context.WithoutCancel(r.Context()), sub.replay); err != nil {
			slog.WarnContext(r.Context(), "a platform's token that was refused can't be tried again", "issuer", issuer, "err", err)
		}
	}()
	a, rule, ruleName, f := s.trustedBy(r.Context(), sub, in.ServiceAccount)
	if f != nil {
		logRefusal(f, issuer, sub.claims)
		s.writeRefusal(w, f)
		return
	}
	lasts := cfg.Federation.MaxLifetime
	if rule.MaxLifetimeMinutes > 0 {
		lasts = min(lasts, time.Duration(rule.MaxLifetimeMinutes)*time.Minute)
	}
	if in.LifetimeSeconds != nil {
		lasts = min(lasts, time.Duration(*in.LifetimeSeconds)*time.Second)
	}
	// Asking more than the rule or the account allows is answered as for a
	// token made by hand, and counted.
	sw := &statusWriter{ResponseWriter: w}
	refusedHere := func() {
		f := refuse(exchangeBadRequest, "asked for more than the rule or the account allows (%d)", sw.status)
		if sw.status >= 500 {
			f = &refusal{result: exchangeUnavailable, detail: "cannot check the account's access", fault: true}
		}
		logRefusal(f, issuer, sub.claims)
	}
	scopes, ok := narrowTo(sw, tidy(in.Scopes), tidy(rule.Scopes), "scope")
	if !ok {
		refusedHere()
		return
	}
	perms, ok := narrowTo(sw, tidy(in.Permissions), tidy(rule.Permissions), "permission")
	if !ok {
		refusedHere()
		return
	}
	as := caller{identity.Identity{Sub: a.Sub, Groups: a.Groups}, a.raw}
	if scopes, perms, ok = s.checkAccess(sw, r, as, scopes, perms); !ok {
		refusedHere()
		return
	}
	rec := &record{Name: ruleName, Scopes: scopes, Permissions: perms, Owner: owner{Sub: a.Sub, Name: a.Name},
		Federated: &federated{Issuer: issuer, Iss: sub.issuer.Issuer, Rule: ruleName, Claims: recordedClaims(rule.claims, sub.claims)}}
	if v, ok := sub.claims["sub"].(string); ok && len(v) <= 512 {
		rec.Federated.Sub = v
	}
	tok, err := s.mint(r, cfg, rec, lasts, nil, "via", "token-exchange", "issuer", issuer, "subject", rec.Federated.Sub, "rule", ruleName, "from", from.IP)
	switch {
	case errors.Is(err, errTooMany):
		f := refuse(exchangeTooMany, "%d exchanged tokens in force", cfg.Federation.MaxInForce)
		logRefusal(f, issuer, sub.claims)
		writeError(w, http.StatusBadRequest, "too_many_tokens", "the account has "+strconv.Itoa(cfg.Federation.MaxInForce)+" exchanged tokens in force already (federation.maxInForce); try again once some end")
		return
	case err != nil:
		f := &refusal{result: exchangeUnavailable, detail: err.Error(), fault: true}
		logRefusal(f, issuer, sub.claims)
		writeError(w, http.StatusServiceUnavailable, "unavailable", "cannot save the token now; try again")
		return
	}
	exchanged := audit.Event{Type: typeExchange, Outcome: audit.Success, Actor: exchangeActor(a.Sub, sub),
		Resource: &audit.Resource{Type: "serviceaccount", ID: a.Sub}, Data: map[string]any{"rule": ruleName}}
	if !s.recordIssued(w, r, rec, exchanged) {
		return
	}
	keep = true
	s.exchanges.WithLabelValues(issuer, exchangeOK).Inc()
	out := map[string]any{"token": tok, "tokenType": "Bearer", "id": rec.ID, "expires": rec.Expires,
		"expiresIn": int(rec.Expires.Sub(s.now()) / time.Second), "scopes": orEmpty(rec.Scopes),
		"serviceAccount": map[string]string{"sub": rec.Owner.Sub}}
	if len(rec.Permissions) > 0 {
		out["permissions"] = rec.Permissions
	}
	writeJSON(w, http.StatusOK, out)
}

// statusWriter records the status written through it.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

// writeRefusal answers f: invalid_grant for the caller's token, whichever
// check refused it, or unavailable for a fault here or at the issuer.
func (s *server) writeRefusal(w http.ResponseWriter, f *refusal) {
	if f.fault {
		writeError(w, http.StatusServiceUnavailable, "unavailable", "cannot check the token now; try again shortly")
		return
	}
	writeError(w, http.StatusBadRequest, "invalid_grant", invalidGrant)
}

// trustedBy answers the account ref and the first of its trust rules that
// accepts sub, with the rule's label. A rule for another issuer, or one
// that does not pin the claims the issuer requires, accepts nothing.
func (s *server) trustedBy(ctx context.Context, sub subject, ref string) (actor, trustRule, string, *refusal) {
	a, err := s.serviceIdentity(ctx, ref)
	switch {
	case errors.Is(err, errNoAccount) || errors.Is(err, errBadAccount):
		return actor{}, trustRule{}, "", refuse(exchangeNoAccount, "no service account %s", ref)
	case err != nil:
		return actor{}, trustRule{}, "", &refusal{result: exchangeUnavailable, detail: err.Error(), fault: true}
	}
	rules, err := s.trustRules(ctx, ref)
	switch {
	case errors.Is(err, catalog.ErrNotFound):
		return actor{}, trustRule{}, "", refuse(exchangeNoAccount, "no service account %s in the catalog", ref)
	case err != nil:
		return actor{}, trustRule{}, "", &refusal{result: exchangeUnavailable, detail: err.Error(), fault: true}
	}
	for i, rule := range rules {
		if rule.Issuer != sub.issuer.Issuer {
			continue
		}
		if n := rule.unpinned(sub.issuer); n != "" {
			slog.WarnContext(ctx, "trust rule ignored: it does not pin a claim the issuer requires", "account", ref, "rule", rule.label(i), "issuer", sub.issuer.Name, "claim", n)
			continue
		}
		if claimsMatch(rule.claims, sub.claims) {
			return a, rule, rule.label(i), nil
		}
	}
	return actor{}, trustRule{}, "", refuse(exchangeNoRule, "no trust rule of %s accepts it", ref)
}

// trustRules reads the account's spec.federation from the catalog, as this
// plugin: it is in the trust root, so it reads every account.
func (s *server) trustRules(ctx context.Context, ref string) ([]trustRule, error) {
	c := &catalog.Client{Core: s.core, Token: s.authz.Token, HTTP: s.client}
	raw, err := c.ReadAsPlugin(ctx, ref)
	if err != nil {
		return nil, err
	}
	var e struct {
		Kind string `json:"kind"`
		Spec struct {
			Federation []trustRule `json:"federation"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(raw, &e); err != nil || !strings.EqualFold(e.Kind, "ServiceAccount") {
		return nil, catalog.ErrNotFound
	}
	rules := e.Spec.Federation[:0]
	for _, rule := range e.Spec.Federation {
		claims, err := parseClaims(rule.RawClaims)
		if err != nil || len(claims) == 0 {
			continue // the catalog's schema check refuses it; never trust what it would not load
		}
		rule.claims = claims
		rules = append(rules, rule)
	}
	return rules, nil
}

// narrowTo answers asked when the rule allows all of it (any, when it
// lists none), or allowed when nothing is asked; false after answering 400
// for asking what the rule does not allow.
func narrowTo(w http.ResponseWriter, asked, allowed []string, what string) ([]string, bool) {
	switch {
	case len(allowed) == 0:
		return asked, true
	case len(asked) == 0:
		return allowed, true
	}
	for _, x := range asked {
		if !slices.Contains(allowed, x) {
			writeError(w, http.StatusBadRequest, "bad_request", what+" "+strconv.Quote(x)+" is not one the trust rule allows")
			return nil, false
		}
	}
	return asked, true
}

// recordedClaims are the token's claims the rule matched on, kept on the
// exchanged token so its list says which pipeline it was.
func recordedClaims(rule map[string][]string, claims map[string]any) map[string]string {
	out := map[string]string{}
	for n := range rule {
		if v, ok := claimString(claims[n]); ok && len(out) < maxRecordedClaims && len(v) <= 512 {
			out[n] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// federationSummary is a service account's trust rules, as the catalog
// has them, with the tokens exchanged under each, for the account's page:
// which pipelines may act as it, which do, and how many tokens they hold.
// A rule no longer in the catalog still shows while its tokens are kept.
// Nil when the site accepts no issuer and the account has no exchanged
// tokens.
type federationSummary struct {
	Rules      []ruleSummary `json:"rules"`
	RulesKnown bool          `json:"rulesKnown"`
	InForce    int           `json:"inForce"`
	MaxInForce int           `json:"maxInForce"`
	// HistoryDays is how long an ended exchanged token stays listed.
	HistoryDays int `json:"historyDays"`
}

type ruleSummary struct {
	Rule               string              `json:"rule"`
	Issuer             string              `json:"issuer"`
	InCatalog          bool                `json:"inCatalog"`
	Problem            string              `json:"problem,omitempty"`
	Claims             map[string][]string `json:"claims,omitempty"`
	MaxLifetimeMinutes int                 `json:"maxLifetimeMinutes,omitempty"`
	Scopes             []string            `json:"scopes,omitempty"`
	InForce            int                 `json:"inForce"`
	Exchanged          int                 `json:"exchanged"`
	Last               *lastExchange       `json:"last,omitempty"`
}

type lastExchange struct {
	At     time.Time         `json:"at"`
	Claims map[string]string `json:"claims,omitempty"`
	Sub    string            `json:"sub,omitempty"`
}

func (s *server) federationSummary(ctx context.Context, cfg *config, sub string, recs []record) *federationSummary {
	fed := cfg.Federation
	out := &federationSummary{Rules: []ruleSummary{}, MaxInForce: fed.MaxInForce, HistoryDays: fed.HistoryDays}
	byRule := map[string]*ruleSummary{}
	var order []string
	add := func(r ruleSummary) *ruleSummary {
		if got := byRule[r.Rule]; got != nil {
			return got
		}
		byRule[r.Rule] = &r
		order = append(order, r.Rule)
		return byRule[r.Rule]
	}
	if len(fed.Issuers) > 0 {
		rules, err := s.trustRules(ctx, sub)
		switch {
		case err == nil:
			out.RulesKnown = true
		case !errors.Is(err, catalog.ErrNotFound):
			slog.WarnContext(ctx, "cannot read the account's trust rules", "account", sub, "err", err)
		}
		for i, rule := range rules {
			rs := ruleSummary{Rule: rule.label(i), Issuer: rule.Issuer, InCatalog: true, Claims: rule.claims, MaxLifetimeMinutes: rule.MaxLifetimeMinutes, Scopes: rule.Scopes}
			if is, ok := fed.issuerFor(rule.Issuer); !ok {
				rs.Problem = "the issuer is not accepted here, so the rule accepts nothing"
			} else {
				rs.Issuer = is.Name
				if n := rule.unpinned(is); n != "" {
					rs.Problem = "claim " + n + " is not pinned, which this site requires, so the rule accepts nothing"
				}
			}
			add(rs)
		}
	}
	now, idle := s.now(), s.maxIdle()
	for _, rec := range recs {
		f := rec.Federated
		if f == nil {
			continue
		}
		rs := add(ruleSummary{Rule: f.Rule, Issuer: f.Issuer})
		rs.Exchanged++
		if _, ended := rec.end(now, idle); !ended {
			rs.InForce++
			out.InForce++
		}
		if rs.Last == nil || rec.Created.After(rs.Last.At) {
			rs.Last = &lastExchange{At: rec.Created, Claims: f.Claims, Sub: f.Sub}
		}
	}
	if len(order) == 0 && len(fed.Issuers) == 0 {
		return nil
	}
	for _, name := range order {
		out.Rules = append(out.Rules, *byRule[name])
	}
	return out
}
