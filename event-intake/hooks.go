package main

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"cel.dev/cel-go/cel"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/audit"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/identity"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/serviceaccount"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/teamsecret"
)

// Incoming webhooks: a team declares an IncomingWebhook for a tool that
// can't send CDEvents. The tool posts its own webhook; the plugin checks it
// is the tool's, makes a CDEvent of it with the mappings, and takes it as
// it takes any, as the team's service account.

const (
	hookKind = "incomingwebhook.events.kigumi"
	hooksTTL = time.Minute
	// standardWindow is how old a Standard Webhooks signature may be.
	standardWindow = 5 * time.Minute
	minSecretBytes = 16
	auditRefuse    = "cdevents.webhook.refuse"
)

// Verify types.
const (
	verifyStandard = "standardWebhooks"
	verifyHMAC     = "hmac"
	verifyToken    = "token"
	verifyBasic    = "basic"
)

// hookEntity is the part of an IncomingWebhook read here.
type hookEntity struct {
	Metadata struct {
		Name      string `json:"name"`
		Namespace string `json:"namespace"`
	} `json:"metadata"`
	Spec struct {
		Owner          string    `json:"owner"`
		ServiceAccount string    `json:"serviceAccount"`
		Verify         verify    `json:"verify"`
		AllowedSources []string  `json:"allowedSources"`
		Mappings       []mapping `json:"mappings"`
	} `json:"spec"`
}

func (e *hookEntity) ref() string {
	return hookKind + ":" + e.Metadata.Namespace + "/" + e.Metadata.Name
}

// owner is whose the incoming webhook is, as records are kept by; "" when
// the catalog keeps it from the reader.
func (e *hookEntity) owner() string { return strings.ToLower(e.Spec.Owner) }

type verify struct {
	Type             string `json:"type"`
	StandardWebhooks *struct {
		Secret string `json:"secret"`
	} `json:"standardWebhooks,omitempty"`
	HMAC *struct {
		Secret    string  `json:"secret"`
		Header    string  `json:"header"`
		Algorithm string  `json:"algorithm"`
		Prefix    *string `json:"prefix"`
		Encoding  string  `json:"encoding"`
	} `json:"hmac,omitempty"`
	Token *struct {
		Secret string  `json:"secret"`
		Header string  `json:"header"`
		Scheme *string `json:"scheme"`
	} `json:"token,omitempty"`
	Basic *struct {
		Secret string `json:"secret"`
	} `json:"basic,omitempty"`
}

// mapping is one of an IncomingWebhook's mappings, as written and
// compiled.
type mapping struct {
	When      string            `json:"when"`
	Type      string            `json:"type"`
	ID        string            `json:"id"`
	Entity    string            `json:"entity"`
	Subject   string            `json:"subject"`
	Timestamp string            `json:"timestamp"`
	Fields    map[string]string `json:"fields"`

	when, id, entity, subject, timestamp cel.Program
	fields                               map[string]cel.Program
}

// fieldNames are the mapping fields a CDEvent subject's content takes, as
// data reads them back.
var fieldNames = map[string]string{
	"outcome": "outcome", "name": "pipelineName", "url": "url", "repository": "repository",
	"artifactId": "artifactId", "environment": "environment", "description": "description",
}

// hookEnv is the mappings' expressions: the request's body and headers.
var hookEnv = mustEnv(cel.Variable("body", cel.DynType), cel.Variable("headers", cel.MapType(cel.StringType, cel.StringType)))

// hook is an IncomingWebhook as the plugin uses it.
type hook struct {
	Ref, Owner, Account string
	Verify              verify
	Sources             []netip.Prefix
	Mappings            []*mapping
}

var (
	groupRefRE   = regexp.MustCompile(`^group:[a-z0-9][a-z0-9._-]*/[a-z0-9][a-z0-9._-]*$`)
	accountRefRE = regexp.MustCompile(`^serviceaccount:[a-z0-9][a-z0-9._-]*/[a-z0-9][a-z0-9._-]*$`)
	headerRE     = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)
	schemeRE     = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]{0,31}$`)
)

// readHook checks e and compiles its expressions. The catalog only warns
// about what its schema says is wrong, so what keeps requests safe is
// checked here too.
func readHook(e *hookEntity) (*hook, error) {
	sp := e.Spec
	h := &hook{Ref: e.ref(), Owner: e.owner(), Account: strings.ToLower(sp.ServiceAccount), Verify: sp.Verify}
	switch {
	case !groupRefRE.MatchString(h.Owner):
		return nil, fmt.Errorf("spec.owner %q is not a group", sp.Owner)
	case !accountRefRE.MatchString(h.Account):
		return nil, fmt.Errorf("spec.serviceAccount %q is not a service account", sp.ServiceAccount)
	case len(sp.AllowedSources) > 100:
		return nil, errors.New("spec.allowedSources: at most 100")
	case len(sp.Mappings) == 0 || len(sp.Mappings) > 20:
		return nil, errors.New("spec.mappings: 1 to 20")
	}
	if err := sp.Verify.check(); err != nil {
		return nil, err
	}
	for i, s := range sp.AllowedSources {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			a, aerr := netip.ParseAddr(s)
			if aerr != nil {
				return nil, fmt.Errorf("spec.allowedSources[%d] %q is not an address or CIDR range", i, s)
			}
			p = netip.PrefixFrom(a, a.BitLen())
		}
		h.Sources = append(h.Sources, p.Masked())
	}
	for i := range sp.Mappings {
		m := sp.Mappings[i]
		if err := m.compile(); err != nil {
			return nil, fmt.Errorf("spec.mappings[%d].%v", i, err)
		}
		h.Mappings = append(h.Mappings, &m)
	}
	return h, nil
}

func (v *verify) check() error {
	blocks := map[string]bool{verifyStandard: v.StandardWebhooks != nil, verifyHMAC: v.HMAC != nil, verifyToken: v.Token != nil, verifyBasic: v.Basic != nil}
	if _, ok := blocks[v.Type]; !ok {
		return fmt.Errorf("spec.verify.type %q: standardWebhooks, hmac, token or basic", v.Type)
	}
	for t, set := range blocks {
		if set != (t == v.Type) {
			return fmt.Errorf("spec.verify: type %s takes the %s block, and no other", v.Type, v.Type)
		}
	}
	secret := ""
	switch v.Type {
	case verifyStandard:
		secret = v.StandardWebhooks.Secret
	case verifyHMAC:
		x := v.HMAC
		secret = x.Secret
		switch {
		case x.Header != "" && !headerRE.MatchString(x.Header):
			return fmt.Errorf("spec.verify.hmac.header %q is not a header name", x.Header)
		case x.Algorithm != "" && x.Algorithm != "sha256" && x.Algorithm != "sha1" && x.Algorithm != "sha512":
			return fmt.Errorf("spec.verify.hmac.algorithm %q: sha256, sha1 or sha512", x.Algorithm)
		case x.Encoding != "" && x.Encoding != "hex" && x.Encoding != "base64":
			return fmt.Errorf("spec.verify.hmac.encoding %q: hex or base64", x.Encoding)
		case x.Prefix != nil && len(*x.Prefix) > 32:
			return errors.New("spec.verify.hmac.prefix: at most 32 characters")
		}
	case verifyToken:
		x := v.Token
		secret = x.Secret
		switch {
		case x.Header != "" && !headerRE.MatchString(x.Header):
			return fmt.Errorf("spec.verify.token.header %q is not a header name", x.Header)
		case x.Scheme != nil && *x.Scheme != "" && !schemeRE.MatchString(*x.Scheme):
			return fmt.Errorf("spec.verify.token.scheme %q is not an auth scheme", *x.Scheme)
		}
	case verifyBasic:
		secret = v.Basic.Secret
	}
	if !teamsecret.NameRE.MatchString(secret) {
		return fmt.Errorf("spec.verify.%s.secret %q: letters, digits, '.', '_' and '-'", v.Type, secret)
	}
	return nil
}

// secretName is the secret v names.
func (v *verify) secretName() string {
	switch {
	case v.StandardWebhooks != nil:
		return v.StandardWebhooks.Secret
	case v.HMAC != nil:
		return v.HMAC.Secret
	case v.Token != nil:
		return v.Token.Secret
	case v.Basic != nil:
		return v.Basic.Secret
	}
	return ""
}

func (m *mapping) compile() error {
	if !contains(eventTypes, m.Type) {
		return fmt.Errorf("type %q: one of %s", m.Type, strings.Join(eventTypes, ", "))
	}
	var err error
	for _, x := range []struct {
		name, src string
		out       *cel.Type
		into      *cel.Program
		required  bool
	}{
		{"when", m.When, cel.BoolType, &m.when, false},
		{"id", m.ID, cel.StringType, &m.id, true},
		{"entity", m.Entity, cel.StringType, &m.entity, false},
		{"subject", m.Subject, cel.StringType, &m.subject, false},
		{"timestamp", m.Timestamp, cel.StringType, &m.timestamp, false},
	} {
		if x.src == "" {
			if x.required {
				return fmt.Errorf("%s is required", x.name)
			}
			continue
		}
		if *x.into, err = compile(hookEnv, x.src, x.out); err != nil {
			return fmt.Errorf("%s: %v", x.name, err)
		}
	}
	m.fields = map[string]cel.Program{}
	for k, src := range m.Fields {
		if _, ok := fieldNames[k]; !ok {
			return fmt.Errorf("fields.%s: not a field; outcome, name, url, repository, artifactId, environment or description", k)
		}
		if m.fields[k], err = compile(hookEnv, src, cel.StringType); err != nil {
			return fmt.Errorf("fields.%s: %v", k, err)
		}
	}
	return nil
}

// newHookCache holds the catalog's incoming webhooks, asked again after
// hooksTTL, and at once when one changes (Watch).
func newHookCache(s *server) *catalog.Cache[map[string]*hook] {
	return &catalog.Cache[map[string]*hook]{What: "incoming webhooks", TTL: hooksTTL, Now: func() time.Time { return s.now() }, Fetch: s.fetchHooks}
}

func (s *server) fetchHooks(ctx context.Context) (map[string]*hook, bool, error) {
	out := map[string]*hook{}
	var all []*hookEntity
	complete, err := s.catalog.List(ctx, catalog.Query{Kind: hookKind}, "", func(b json.RawMessage) {
		var e hookEntity
		if err := json.Unmarshal(b, &e); err != nil {
			slog.Warn("ignoring an incoming webhook", "err", err)
			return
		}
		all = append(all, &e)
		h, err := readHook(&e)
		if err != nil {
			slog.Warn("ignoring an incoming webhook", "ref", e.ref(), "err", err)
			return
		}
		out[e.Metadata.Namespace+"/"+e.Metadata.Name] = h
	})
	if errors.Is(err, catalog.ErrNoCatalog) {
		return out, true, nil
	}
	if err == nil && complete {
		s.reportHooks(ctx, all)
	}
	return out, complete, err
}

// reconcileHooks reads the incoming webhooks at each change of them or of
// a service account, and each minute, so their Ready conditions follow
// without a request.
func (s *server) reconcileHooks(ctx context.Context, w *catalog.Watcher) {
	kick := make(chan struct{}, 1)
	w.On([]string{hookKind, "serviceaccount"}, func(catalog.Change) {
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
			s.hooks.Forget()
		case <-t.C:
		}
	}
}

// errRefused is a request that isn't the tool's; its text is the reason
// counted, never shown to the sender.
type errRefused struct{ reason string }

func (e *errRefused) Error() string { return e.reason }

// handleHook takes a tool's webhook for an incoming webhook.
func (s *server) handleHook(w http.ResponseWriter, r *http.Request) {
	c := s.config()
	if c == nil {
		w.Header().Set("Retry-After", "30")
		writeError(w, http.StatusServiceUnavailable, "unavailable", "event-intake is starting; try again")
		return
	}
	addr := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-For"), ",")[0])
	key := r.PathValue("namespace") + "/" + r.PathValue("name")
	hooks, complete := s.hooks.Load(r.Context())
	h := hooks[key]
	// What came and what it came to, for the Received tab. Until a request
	// is checked as the tool's it is a stranger's, whatever its answer: it
	// counts as refused, and keeps its headers only.
	cw := &capture{ResponseWriter: w}
	w = cw
	rec := request{ID: newRequestID(), At: s.now().UTC(), Address: addr}
	var body []byte
	var ev *cdevent
	checked := false
	if h != nil {
		defer func() {
			rec.outcome(cw)
			x := &exchange{Headers: shownHeaders(r.Header, &h.Verify)}
			if checked {
				x.Body, x.Truncated = shownBody(body)
			}
			if ev != nil {
				rec.Type, rec.EventID = ev.Context.Type, ev.Context.ID
				x.Event, _ = json.Marshal(ev.raw)
			}
			rec.Exchange = x
			s.received.add(h.Ref, h.Owner, rec)
			s.reportReceiving(h.Ref, rec)
		}()
	}
	refuse := func(ref, reason string) {
		s.refused.add(ref, addr, reason)
		s.m.hooks.WithLabelValues("refused").Inc()
		rec.Result, rec.Message = resultRefused, reason
		if !complete {
			w.Header().Set("Retry-After", "30")
			writeError(w, http.StatusServiceUnavailable, "unavailable", "event-intake hasn't read every incoming webhook yet; try again")
			return
		}
		writeError(w, http.StatusUnauthorized, "unauthenticated", "the request isn't from a sender this incoming webhook takes")
	}
	// Until a request is checked, each answer is the same whether the
	// incoming webhook exists or not, so a stranger can't tell which do:
	// the body is read first for any path, and what is wrong with a secret
	// is on the incoming webhook's page, not in the answer.
	var err error
	if body, err = readLimited(w, r, c.MaxBodyBytes); err != nil {
		s.m.hooks.WithLabelValues("refused").Inc()
		rec.Result, rec.Message = resultRefused, "bad_body"
		return
	}
	if h == nil {
		refuse("", "no_webhook")
		return
	}
	if !allowedSource(h.Sources, addr) {
		refuse(h.Ref, "bad_address")
		return
	}
	secret, err := teamsecret.Read(c.SecretsDir, h.Owner, h.Verify.secretName())
	if err == nil {
		err = checkRequest(&h.Verify, secret, r.Header, body, s.now())
	}
	var rf *errRefused
	switch {
	case errors.As(err, &rf):
		refuse(h.Ref, rf.reason)
		return
	case err != nil:
		slog.WarnContext(r.Context(), "an incoming webhook's secret can't be used", "webhook", h.Ref, "err", err)
		refuse(h.Ref, "secret_unavailable")
		return
	}
	checked = true
	ev, err = mapRequest(r.Context(), h, r.Header, body, s.now())
	switch {
	case errors.Is(err, errFiltered):
		s.m.hooks.WithLabelValues("filtered").Inc()
		w.WriteHeader(http.StatusNoContent)
		return
	case err != nil:
		s.m.hooks.WithLabelValues("map_failed").Inc()
		writeError(w, http.StatusUnprocessableEntity, "map_failed", err.Error())
		return
	}
	token, acct, err := s.assume(r.Context(), h.Account, h.Ref)
	switch {
	case errors.Is(err, serviceaccount.ErrNotAssumable) || errors.Is(err, serviceaccount.ErrNoAccount):
		s.m.hooks.WithLabelValues("forbidden").Inc()
		writeError(w, http.StatusForbidden, "forbidden", h.Account+" can't be assumed by "+s.name+": name it in the account's spec.assumableBy")
		return
	case err != nil:
		s.m.hooks.WithLabelValues("unavailable").Inc()
		w.Header().Set("Retry-After", "30")
		writeError(w, http.StatusServiceUnavailable, "unavailable", "the incoming webhook's account can't be used now; try again")
		return
	case acct.Owner != h.Owner:
		s.m.hooks.WithLabelValues("forbidden").Inc()
		writeError(w, http.StatusForbidden, "forbidden", h.Account+" isn't "+h.Owner+"'s: an incoming webhook sends as an account its owner owns")
		return
	}
	s.m.hooks.WithLabelValues("taken").Inc()
	// The account is who sent it, for the audit trail too.
	r.Header.Set(identity.Header, token)
	s.answer(w, r, c, sender{token: token, sub: h.Account, via: h.Ref}, []item{{ev: ev}}, false)
}

// newRequestID is a request's id on the Received tab.
func newRequestID() string {
	b := make([]byte, 9)
	_, _ = rand.Read(b)
	return "req-" + hex.EncodeToString(b)
}

// readLimited reads at most max bytes of the body, or answers why not.
func readLimited(w http.ResponseWriter, r *http.Request, max int64) ([]byte, error) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, max))
	var tooBig *http.MaxBytesError
	switch {
	case errors.As(err, &tooBig):
		writeError(w, http.StatusRequestEntityTooLarge, "too_large", fmt.Sprintf("the body is over %d bytes", max))
	case err != nil:
		writeError(w, http.StatusBadRequest, "bad_request", "the body can't be read")
	}
	return body, err
}

// allowedSource reports whether addr is in sources, or sources is empty.
func allowedSource(sources []netip.Prefix, addr string) bool {
	if len(sources) == 0 {
		return true
	}
	a, err := netip.ParseAddr(addr)
	if err != nil {
		if host, _, err2 := net.SplitHostPort(addr); err2 == nil {
			a, err = netip.ParseAddr(host)
		}
		if err != nil {
			return false
		}
	}
	a = a.Unmap()
	for _, p := range sources {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// checkRequest checks the request is the tool's, with each line of secret
// in turn, so one being rotated works. An *errRefused is a request that
// isn't; another error, a secret that can't be used.
func checkRequest(v *verify, secret string, h http.Header, body []byte, now time.Time) error {
	var lines []string
	for _, l := range strings.Split(secret, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			lines = append(lines, l)
		}
	}
	if len(lines) == 0 {
		return errors.New("the secret is empty")
	}
	// Core passes the sender's Authorization on as this header.
	header := func(name string) string {
		if strings.EqualFold(name, "Authorization") {
			return h.Get("X-Kigumi-Webhook-Authorization")
		}
		return h.Get(name)
	}
	switch v.Type {
	case verifyStandard:
		id, ts, sigs := h.Get("Webhook-Id"), h.Get("Webhook-Timestamp"), h.Get("Webhook-Signature")
		sec, err := strconv.ParseInt(ts, 10, 64)
		if id == "" || sigs == "" || err != nil {
			return &errRefused{"no_signature"}
		}
		if d := now.Sub(time.Unix(sec, 0)); d > standardWindow || d < -standardWindow {
			return &errRefused{"too_old"}
		}
		for _, l := range lines {
			key := []byte(l)
			if b, ok := strings.CutPrefix(l, "whsec_"); ok {
				if key, err = base64.StdEncoding.DecodeString(b); err != nil {
					return errors.New("a secret's line is whsec_ and not base64")
				}
			}
			if len(key) < minSecretBytes {
				return fmt.Errorf("a secret's line has fewer than %d bytes", minSecretBytes)
			}
			m := hmac.New(sha256.New, key)
			fmt.Fprintf(m, "%s.%s.", id, ts)
			m.Write(body)
			want := "v1," + base64.StdEncoding.EncodeToString(m.Sum(nil))
			for _, got := range strings.Fields(sigs) {
				if subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1 {
					return nil
				}
			}
		}
		return &errRefused{"bad_signature"}
	case verifyHMAC:
		x := v.HMAC
		alg := cmpOr(x.Algorithm, "sha256")
		prefix := alg + "="
		if x.Prefix != nil {
			prefix = *x.Prefix
		}
		got, ok := strings.CutPrefix(header(cmpOr(x.Header, "X-Hub-Signature-256")), prefix)
		if !ok || got == "" {
			return &errRefused{"no_signature"}
		}
		var hf func() hash.Hash
		switch alg {
		case "sha1":
			hf = sha1.New
		case "sha512":
			hf = sha512.New
		default:
			hf = sha256.New
		}
		for _, l := range lines {
			m := hmac.New(hf, []byte(l))
			m.Write(body)
			sum := m.Sum(nil)
			want := hex.EncodeToString(sum)
			if x.Encoding == "base64" {
				want = base64.StdEncoding.EncodeToString(sum)
			} else {
				got = strings.ToLower(got)
			}
			if subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1 {
				return nil
			}
		}
		return &errRefused{"bad_signature"}
	case verifyToken:
		x := v.Token
		name := cmpOr(x.Header, "Authorization")
		scheme := ""
		if strings.EqualFold(name, "Authorization") {
			scheme = "Bearer"
		}
		if x.Scheme != nil {
			scheme = *x.Scheme
		}
		got := header(name)
		if scheme != "" {
			s, rest, ok := strings.Cut(got, " ")
			if !ok || !strings.EqualFold(s, scheme) {
				return &errRefused{"no_token"}
			}
			got = strings.TrimSpace(rest)
		}
		if got == "" {
			return &errRefused{"no_token"}
		}
		for _, l := range lines {
			if subtle.ConstantTimeCompare([]byte(got), []byte(l)) == 1 {
				return nil
			}
		}
		return &errRefused{"bad_token"}
	case verifyBasic:
		s, rest, ok := strings.Cut(header("Authorization"), " ")
		if !ok || !strings.EqualFold(s, "Basic") {
			return &errRefused{"no_token"}
		}
		raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(rest))
		if err != nil {
			return &errRefused{"bad_token"}
		}
		for _, l := range lines {
			if !strings.Contains(l, ":") {
				return errors.New("a secret's line isn't user:password")
			}
			if subtle.ConstantTimeCompare(raw, []byte(l)) == 1 {
				return nil
			}
		}
		return &errRefused{"bad_token"}
	}
	return errors.New("no verify type")
}

// errFiltered is a request no mapping takes.
var errFiltered = errors.New("filtered")

// mapRequest makes a CDEvent of a request, with the first of h's mappings
// whose when is true; errFiltered when none is.
func mapRequest(ctx context.Context, h *hook, header http.Header, raw []byte, now time.Time) (*cdevent, error) {
	body, err := requestBody(header, raw)
	if err != nil {
		return nil, err
	}
	headers := map[string]string{}
	for k, v := range header {
		k = strings.ToLower(k)
		if len(v) == 0 || k == "authorization" || k == "x-kigumi-webhook-authorization" || k == "cookie" {
			continue
		}
		headers[k] = v[0]
	}
	vars := map[string]any{"body": body, "headers": headers}
	str := func(p cel.Program, what string) (string, error) {
		if p == nil {
			return "", nil
		}
		out, _, err := p.ContextEval(ctx, vars)
		if err != nil {
			return "", fmt.Errorf("%s: %v", what, err)
		}
		s, _ := out.Value().(string)
		return s, nil
	}
	// optional is str for what may be left out: a field the request
	// hasn't gives nothing, as tools leave fields out.
	optional := func(p cel.Program, what string) (string, error) {
		s, err := str(p, what)
		if err != nil && (strings.Contains(err.Error(), "no such key") || strings.Contains(err.Error(), "no such attribute")) {
			return "", nil
		}
		return s, err
	}
	for i, m := range h.Mappings {
		if m.when != nil {
			out, _, err := m.when.ContextEval(ctx, vars)
			if err != nil {
				continue // a field this request hasn't: the mapping doesn't take it
			}
			if ok, _ := out.Value().(bool); !ok {
				continue
			}
		}
		at := fmt.Sprintf("mappings[%d].", i)
		id, err := str(m.id, at+"id")
		if err != nil {
			return nil, err
		}
		if id == "" {
			return nil, errors.New(at + "id gave nothing")
		}
		e := &cdevent{}
		e.Context.SpecVersion = "0.4.1"
		e.Context.ID = clip(id, 256)
		e.Context.Source = "/kigumi/" + h.Ref
		e.Context.Type = "dev.cdevents." + m.Type + ".0.2.0"
		e.Context.Timestamp = now.UTC().Format(time.RFC3339Nano)
		if ts, err := optional(m.timestamp, at+"timestamp"); err != nil {
			return nil, err
		} else if ts != "" {
			if _, err := time.Parse(time.RFC3339Nano, ts); err != nil {
				return nil, errors.New(at + "timestamp gave no RFC 3339 time")
			}
			e.Context.Timestamp = ts
		}
		sub, err := optional(m.subject, at+"subject")
		if err != nil {
			return nil, err
		}
		e.Subject.ID = clip(cmpOr(sub, id), 512)
		e.Subject.Type = subjectType(m.Type)
		content := map[string]any{}
		for k, p := range m.fields {
			v, err := optional(p, at+"fields."+k)
			if err != nil {
				return nil, err
			}
			if v != "" {
				content[fieldNames[k]] = v
			}
		}
		e.Subject.Content, _ = json.Marshal(content)
		ent, err := str(m.entity, at+"entity")
		if err != nil {
			return nil, err
		}
		if ent != "" {
			e.CustomData, _ = json.Marshal(map[string]string{"kigumiEntity": ent})
			e.entityFrom = at + "entity"
		}
		e.raw = map[string]any{"context": map[string]any{"specversion": e.Context.SpecVersion, "id": e.Context.ID, "source": e.Context.Source, "type": e.Context.Type, "timestamp": e.Context.Timestamp},
			"subject": map[string]any{"id": e.Subject.ID, "type": e.Subject.Type, "content": content}}
		return e, nil
	}
	return nil, errFiltered
}

// requestBody is the request's JSON: the body, or the payload field of a
// form, as GitHub may send.
func requestBody(h http.Header, raw []byte) (any, error) {
	mt, _, _ := mime.ParseMediaType(h.Get("Content-Type"))
	if mt == "application/x-www-form-urlencoded" {
		q, err := url.ParseQuery(string(raw))
		if err != nil || q.Get("payload") == "" {
			return nil, errors.New("a form without a payload field")
		}
		raw = []byte(q.Get("payload"))
	}
	var body any
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, errors.New("the body isn't JSON")
	}
	return body, nil
}

// subjectType is the CDEvents subject type of one of eventTypes.
func subjectType(t string) string {
	return map[string]string{
		"pipelinerun": "pipelineRun", "taskrun": "taskRun", "change": "change", "artifact": "artifact",
		"service": "service", "testsuiterun": "testSuiteRun", "incident": "incident",
	}[strings.SplitN(t, ".", 2)[0]]
}

// refusals counts requests refused, by incoming webhook and address, and
// records them each minute as one audit event each, so a flood of them is
// one event a minute. The reason kept is the first of the minute.
type refusals struct {
	mu     sync.Mutex
	counts map[refusalKey]*refusal
}

type refusalKey struct{ webhook, address string }

type refusal struct {
	count  int
	reason string
}

func (f *refusals) add(webhook, address, reason string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	k := refusalKey{webhook, address}
	if r := f.counts[k]; r != nil {
		r.count++
	} else if len(f.counts) < 10000 {
		f.counts[k] = &refusal{1, reason}
	}
}

func (f *refusals) run(ctx context.Context, s *server) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		f.flush(ctx, s)
	}
}

func (f *refusals) flush(ctx context.Context, s *server) {
	f.mu.Lock()
	counts := f.counts
	f.counts = map[refusalKey]*refusal{}
	f.mu.Unlock()
	for k, r := range counts {
		data := map[string]any{"address": k.address, "count": r.count, "reason": r.reason}
		if k.webhook != "" {
			data["webhook"] = k.webhook
		}
		s.audit.Report(ctx, nil, audit.Event{Type: auditRefuse, Outcome: audit.Denied, Reason: r.reason, Data: data})
	}
}
