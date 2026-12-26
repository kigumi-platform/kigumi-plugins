package main

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/audit"
)

// Signing a command-line tool in (cli-login.v1): the tool starts a login,
// the person approves it on this plugin's pages, where they are signed in,
// and the tool takes the token the approval made, proving with PKCE that
// the login is its own. Logins are kept in memory only: a restart drops
// those waiting, and their tools start again.

const (
	loginTTL         = 10 * time.Minute // how long the person has to approve
	loginInterval    = 5 * time.Second  // between a device login's token requests
	maxLogins        = 1000             // waiting, in all
	maxLoginsPerAddr = 10               // waiting, from one address
	// A person may enter maxLookupFails wrong user codes per lookupWindow.
	maxLookupFails = 10
	lookupWindow   = 10 * time.Minute

	// userCodeLetters are the letters of user codes: consonants without
	// vowels, so no code spells a word, and none that read alike.
	userCodeLetters = "BCDFGHJKLMNPQRSTVWXZ"
	userCodeLen     = 8

	flowLoopback = "loopback"
	flowDevice   = "device"
	toolCLI      = "cli"

	maxClientLen = 64
)

// A login waits for its person, who approves or denies it.
const (
	loginPending  = "pending"
	loginApproved = "approved"
	loginDenied   = "denied"
)

var (
	errBusy        = errors.New("too many logins waiting")
	errLoginGone   = errors.New("no such login")
	errLoginEnded  = errors.New("the login has expired")
	errAnswered    = errors.New("the login was answered")
	errLookupLimit = errors.New("too many wrong user codes")
)

var (
	challengeRE  = regexp.MustCompile(`^[A-Za-z0-9_-]{43,128}$`)
	verifierRE   = regexp.MustCompile(`^[A-Za-z0-9._~-]{43,128}$`)
	permissionRE = regexp.MustCompile(`^[^\s\x00-\x1f\x7f]{1,128}$`)
)

// loginClient is the tool that started a login, as it names itself.
type loginClient struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
	Host    string `json:"host"`
}

// login is a command-line sign-in waiting for its person, or approved and
// waiting for its tool to take the token.
type login struct {
	id, flow    string
	client      loginClient
	redirectURI string // loopback
	state       string // loopback
	challenge   string // BASE64URL(SHA256(codeVerifier))
	scopes      []string
	perms       []string
	days        int
	from        client // the address and User-Agent that started it
	created     time.Time
	expires     time.Time
	interval    time.Duration
	lastPoll    time.Time
	status      string
	approver    owner  // who approved it, once approved
	code        string // a loopback login's one-time code, once approved
	userCode    string // a device login's, as 8 letters
}

// logins are the command-line sign-ins in progress.
type logins struct {
	now func() time.Time

	mu     sync.Mutex
	byID   map[string]*login
	byCode map[string]*login
	fails  map[string][]time.Time // wrong user codes, by who entered them
}

func newLogins(now func() time.Time) *logins {
	return &logins{now: now, byID: map[string]*login{}, byCode: map[string]*login{}, fails: map[string][]time.Time{}}
}

// sweep forgets logins that expired a loginTTL ago, kept till then so a
// tool asking late hears expired_token, and wrong codes older than
// lookupWindow; the caller holds mu.
func (ls *logins) sweep(now time.Time) {
	for id, l := range ls.byID {
		if now.Sub(l.expires) > loginTTL {
			ls.forget(id)
		}
	}
	for sub, at := range ls.fails {
		if keep := recentFails(at, now); len(keep) == 0 {
			delete(ls.fails, sub)
		} else {
			ls.fails[sub] = keep
		}
	}
}

// forget drops login id; the caller holds mu.
func (ls *logins) forget(id string) {
	if l, ok := ls.byID[id]; ok {
		delete(ls.byCode, l.userCode)
		delete(ls.byID, id)
	}
}

// add keeps l, giving it an id, and for a device login a user code unused
// by any other, unless too many logins are waiting from its address or in
// all.
func (ls *logins) add(l *login) error {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	now := ls.now()
	ls.sweep(now)
	all, fromAddr := 0, 0
	for _, o := range ls.byID {
		if now.Before(o.expires) {
			all++
			if addressKey(o.from.IP) == addressKey(l.from.IP) {
				fromAddr++
			}
		}
	}
	if all >= maxLogins || fromAddr >= maxLoginsPerAddr {
		return errBusy
	}
	id, err := randomString(16)
	if err != nil {
		return err
	}
	l.id = id
	if l.flow == flowDevice {
		for {
			if l.userCode, err = newUserCode(); err != nil {
				return err
			}
			if ls.byCode[l.userCode] == nil {
				break
			}
		}
		ls.byCode[l.userCode] = l
	}
	ls.byID[l.id] = l
	return nil
}

// addressKey is what the per-address cap counts logins by: an IPv4
// address, or an IPv6 address's /64, since one host commonly holds a whole
// /64 and could otherwise spread its logins over it.
func addressKey(ip string) string {
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return ""
	}
	if addr = addr.Unmap(); addr.Is4() {
		return addr.String()
	}
	return netip.PrefixFrom(addr, 64).Masked().String()
}

// get answers login id, or why there is none waiting: errLoginGone,
// errLoginEnded or errAnswered.
func (ls *logins) get(id string) (login, error) {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	return ls.waiting(ls.byID[id])
}

// waiting answers l when it waits for its person; the caller holds mu.
func (ls *logins) waiting(l *login) (login, error) {
	switch {
	case l == nil:
		return login{}, errLoginGone
	case !ls.now().Before(l.expires):
		return login{}, errLoginEnded
	case l.status != loginPending:
		return login{}, errAnswered
	}
	return *l, nil
}

// lookup answers the device login whose user code is code, for the person
// sub, counting a code that is none against them, or errLookupLimit once
// they have entered too many wrong codes lately.
func (ls *logins) lookup(sub, code string) (login, error) {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	now := ls.now()
	fails := recentFails(ls.fails[sub], now)
	if len(fails) >= maxLookupFails {
		return login{}, errLookupLimit
	}
	found := ls.byCode[normaliseUserCode(code)]
	if found == nil {
		ls.fails[sub] = append(fails, now)
	}
	return ls.waiting(found)
}

// recentFails answers the times in at within lookupWindow of now.
func recentFails(at []time.Time, now time.Time) []time.Time {
	var keep []time.Time
	for _, t := range at {
		if now.Sub(t) < lookupWindow {
			keep = append(keep, t)
		}
	}
	return keep
}

// answer approves login id for by, with the scopes and permissions checked
// for them, or denies it, and answers it as it is then.
func (ls *logins) answer(id string, approve bool, by owner, scopes, perms []string, days int) (login, error) {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	l := ls.byID[id]
	if _, err := ls.waiting(l); err != nil {
		return login{}, err
	}
	if !approve {
		l.status = loginDenied
		return *l, nil
	}
	if l.flow == flowLoopback {
		code, err := randomString(32)
		if err != nil {
			return login{}, err
		}
		l.code = code
	}
	l.status, l.approver, l.scopes, l.perms, l.days = loginApproved, by, scopes, perms, days
	return *l, nil
}

// take answers an approved login to the tool that proves it is its own,
// forgetting it, or the error code of why not: authorization_pending,
// slow_down, access_denied, expired_token or invalid_grant. A wrong
// verifier or code ends the login, and so does every answer but waiting.
func (ls *logins) take(id, verifier, code string) (login, string) {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	now := ls.now()
	l := ls.byID[id]
	if l == nil {
		return login{}, "invalid_grant"
	}
	sum := sha256.Sum256([]byte(verifier))
	want := base64.RawURLEncoding.EncodeToString(sum[:])
	if subtle.ConstantTimeCompare([]byte(want), []byte(l.challenge)) != 1 {
		ls.forget(id)
		return login{}, "invalid_grant"
	}
	if !now.Before(l.expires) {
		ls.forget(id)
		return login{}, "expired_token"
	}
	switch l.status {
	case loginPending:
		last := l.lastPoll
		l.lastPoll = now
		if !last.IsZero() && now.Sub(last) < l.interval {
			l.interval += loginInterval
			return login{}, "slow_down"
		}
		return login{}, "authorization_pending"
	case loginDenied:
		ls.forget(id)
		return login{}, "access_denied"
	}
	ls.forget(id)
	if l.flow == flowLoopback && (l.code == "" || subtle.ConstantTimeCompare([]byte(code), []byte(l.code)) != 1) {
		return login{}, "invalid_grant"
	}
	return *l, ""
}

// randomString answers n random bytes, base64url without padding.
func randomString(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// newUserCode answers userCodeLen random letters of userCodeLetters, each
// equally likely.
func newUserCode() (string, error) {
	out := make([]byte, 0, userCodeLen)
	limit := byte(256 - 256%len(userCodeLetters))
	b := make([]byte, 1)
	for len(out) < userCodeLen {
		if _, err := rand.Read(b); err != nil {
			return "", err
		}
		if b[0] < limit {
			out = append(out, userCodeLetters[int(b[0])%len(userCodeLetters)])
		}
	}
	return string(out), nil
}

// showUserCode writes a user code as people type it: XXXX-XXXX.
func showUserCode(code string) string { return code[:4] + "-" + code[4:] }

// normaliseUserCode reads a user code as typed: any case, with dashes and
// spaces or without.
func normaliseUserCode(code string) string {
	return strings.Map(func(r rune) rune {
		if r == '-' || unicode.IsSpace(r) {
			return -1
		}
		return unicode.ToUpper(r)
	}, code)
}

// cliResults are the outcomes a loopback tool may send the browser back
// to /tokens/cli with, as ?result=, once it is done (cli-login.v1
// authorizeUrl); the page says each in words.
var cliResults = []string{"signed-in", "denied", "failed"}

// cliResult is r when it is one of cliResults, else empty.
func cliResult(r string) string {
	if slices.Contains(cliResults, r) {
		return r
	}
	return ""
}

// loopbackRedirect reports whether raw is where a loopback login may send
// the browser: an http URL on 127.0.0.1, [::1] or localhost with a port.
func loopbackRedirect(raw string) (*url.URL, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.Opaque != "" || u.User != nil || u.Fragment != "" {
		return nil, false
	}
	switch u.Hostname() {
	case "127.0.0.1", "::1", "localhost":
	default:
		return nil, false
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil || port < 1 || port > 65535 || u.Host != u.Hostname()+":"+u.Port() && u.Host != "["+u.Hostname()+"]:"+u.Port() {
		return nil, false
	}
	return u, true
}

// withQuery answers u with the query parameters kv added.
func withQuery(u *url.URL, kv ...string) string {
	c := *u
	q := c.Query()
	for i := 0; i+1 < len(kv); i += 2 {
		q.Set(kv[i], kv[i+1])
	}
	c.RawQuery = q.Encode()
	return c.String()
}

// cleanClientName answers a tool's name or host without surrounding space,
// or "" when it is empty, too long or holds control characters.
func cleanClientName(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || utf8.RuneCountInString(s) > maxClientLen || strings.ContainsFunc(s, unicode.IsControl) {
		return ""
	}
	return s
}

// toolName is the name of a tool's token, such as "kigumi on laptop-7", at
// most maxNameLen characters.
func toolName(c loginClient) string {
	name := c.Name + " on " + c.Host
	if r := []rune(name); len(r) > maxNameLen {
		name = strings.TrimSpace(string(r[:maxNameLen]))
	}
	return name
}

// sameTool selects the tokens in force of sub that the tool c, by its name,
// was signed in with on c's host: signing it in again replaces them, and
// leaves those of other tools there.
func sameTool(sub string, c loginClient) func(*record) bool {
	return func(r *record) bool {
		return r.Owner.Sub == sub && r.Client != nil && r.Client.Kind == toolCLI &&
			strings.EqualFold(r.Client.Name, c.Name) && strings.EqualFold(r.Client.Host, c.Host)
	}
}

// readCapJSON decodes a capability request's body into v, or writes why it
// cannot. Unknown fields are left alone, so newer tools still work.
func readCapJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(io.LimitReader(r.Body, maxBodyBytes)).Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return false
	}
	return true
}

// handleLoginStart starts a login (cli-login.v1 start). Scopes and
// permissions are checked for form here; whether the person may have them
// is checked as they approve.
func (s *server) handleLoginStart(w http.ResponseWriter, r *http.Request) {
	cfg := s.config()
	if cfg == nil {
		writeError(w, http.StatusServiceUnavailable, "not_configured", "the plugin has not received its configuration yet")
		return
	}
	var in struct {
		Flow                string      `json:"flow"`
		Client              loginClient `json:"client"`
		RedirectURI         string      `json:"redirectUri"`
		State               string      `json:"state"`
		CodeChallenge       string      `json:"codeChallenge"`
		CodeChallengeMethod string      `json:"codeChallengeMethod"`
		Scopes              []string    `json:"scopes"`
		Permissions         []string    `json:"permissions"`
		ExpiresInDays       *int        `json:"expiresInDays"`
	}
	if !readCapJSON(w, r, &in) {
		return
	}
	bad := func(msg string) { writeError(w, http.StatusBadRequest, "bad_request", msg) }
	l := &login{flow: in.Flow, challenge: in.CodeChallenge, days: min(cfg.DefaultLifetimeDays, cfg.CLILogin.MaxLifetimeDays), status: loginPending, interval: loginInterval,
		client: loginClient{Name: cleanClientName(in.Client.Name), Host: cleanClientName(in.Client.Host)}}
	if v := strings.TrimSpace(in.Client.Version); utf8.RuneCountInString(v) <= maxClientLen && !strings.ContainsFunc(v, unicode.IsControl) {
		l.client.Version = v
	}
	switch in.Flow {
	case flowLoopback:
		if _, ok := loopbackRedirect(in.RedirectURI); !ok || len(in.RedirectURI) > 512 {
			bad("redirectUri must be an http URL on 127.0.0.1, [::1] or localhost with a port")
			return
		}
		if len(in.State) < 16 || len(in.State) > 256 {
			bad("a loopback login needs a state of 16 to 256 characters")
			return
		}
		l.redirectURI, l.state = in.RedirectURI, in.State
	case flowDevice:
		if !cfg.CLILogin.Device {
			bad("device sign-in is turned off here; sign in with the browser flow on a machine with a browser")
			return
		}
		if in.RedirectURI != "" || in.State != "" {
			bad("a device login takes no redirectUri or state")
			return
		}
	default:
		bad("flow is loopback or device")
		return
	}
	switch {
	case l.client.Name == "" || l.client.Host == "":
		bad("client needs a name and a host of 1 to 64 characters, none of them control characters")
		return
	case in.CodeChallengeMethod != "S256" || !challengeRE.MatchString(in.CodeChallenge):
		bad("send codeChallenge, BASE64URL(SHA256(codeVerifier)), with codeChallengeMethod S256")
		return
	case len(in.Scopes) > maxScopes || len(in.Permissions) > maxScopes:
		bad("a token takes at most " + strconv.Itoa(maxScopes) + " scopes and " + strconv.Itoa(maxScopes) + " permissions")
		return
	}
	for _, sc := range in.Scopes {
		if !scopeRE.MatchString(sc) {
			bad("scope " + strconv.Quote(sc) + " must be a plugin name, *, or core, then :read or :write")
			return
		}
	}
	for _, p := range in.Permissions {
		if !permissionRE.MatchString(p) {
			bad("permission " + strconv.Quote(p) + " is not a permission name")
			return
		}
	}
	if in.ExpiresInDays != nil {
		l.days = *in.ExpiresInDays
	}
	if l.days < 1 || l.days > cfg.CLILogin.MaxLifetimeDays {
		bad("a command-line sign-in's token lasts 1 to " + strconv.Itoa(cfg.CLILogin.MaxLifetimeDays) + " days here (cliLogin.maxLifetimeDays)")
		return
	}
	now := s.now()
	l.scopes, l.perms = tidy(in.Scopes), tidy(in.Permissions)
	l.from = cleanClient(r.Header.Get("X-Forwarded-For"), r.Header.Get("User-Agent"))
	l.created, l.expires = now, now.Add(loginTTL)
	switch err := s.logins.add(l); {
	case errors.Is(err, errBusy):
		writeError(w, http.StatusTooManyRequests, "rate_limited", "too many sign-ins are waiting; try again in a few minutes")
		return
	case err != nil:
		writeError(w, http.StatusServiceUnavailable, "unavailable", "cannot start a sign-in now; try again")
		return
	}
	prefix := mountPrefix(r)
	out := map[string]any{"loginId": l.id, "expiresIn": int(loginTTL / time.Second), "interval": int(loginInterval / time.Second)}
	if l.flow == flowLoopback {
		out["authorizeUrl"] = prefix + "/cli?login=" + url.QueryEscape(l.id)
	} else {
		code := showUserCode(l.userCode)
		out["userCode"] = code
		out["verificationUri"] = prefix + "/device"
		out["verificationUriComplete"] = prefix + "/device?code=" + code
	}
	slog.InfoContext(r.Context(), "command-line sign-in started", "flow", l.flow, "client", l.client.Name, "host", l.client.Host, "from", l.from.IP)
	writeJSON(w, http.StatusOK, out)
}

// loginErrors are the token operation's answers before a token, by code.
var loginErrors = map[string]string{
	"authorization_pending": "waiting for the person to approve the sign-in",
	"slow_down":             "asking too often: wait interval seconds more between requests",
	"access_denied":         "the person denied the sign-in",
	"expired_token":         "the sign-in expired before it was approved; start again",
	"invalid_grant":         "no such sign-in waiting, or the codeVerifier or code is wrong; start again",
}

// handleLoginToken gives an approved login's token to its tool
// (cli-login.v1 token). The token acts as the person who approved, with
// what they approved, and replaces the tokens they signed the same tool in
// with on the same machine before.
func (s *server) handleLoginToken(w http.ResponseWriter, r *http.Request) {
	cfg := s.config()
	if cfg == nil {
		writeError(w, http.StatusServiceUnavailable, "not_configured", "the plugin has not received its configuration yet")
		return
	}
	var in struct {
		LoginID      string `json:"loginId"`
		CodeVerifier string `json:"codeVerifier"`
		Code         string `json:"code"`
	}
	if !readCapJSON(w, r, &in) {
		return
	}
	if in.LoginID == "" || len(in.LoginID) > 128 || !verifierRE.MatchString(in.CodeVerifier) || len(in.Code) > 256 {
		writeError(w, http.StatusBadRequest, "bad_request", "send loginId and a codeVerifier of 43 to 128 characters")
		return
	}
	l, code := s.logins.take(in.LoginID, in.CodeVerifier, in.Code)
	if code == "invalid_grant" {
		// A wrong verifier or code, maybe someone else's attempt: who asked
		// is not known. Waiting and polling too fast are a tool's normal
		// asking, and a denial is recorded when the person answers.
		s.report(r, audit.Event{Type: typeCLIIssue, Outcome: audit.Denied, Reason: code, Actor: &audit.Actor{Type: "anonymous", Credential: &audit.Credential{Type: "cli"}}})
	}
	if code != "" {
		writeError(w, http.StatusBadRequest, code, loginErrors[code])
		return
	}
	rec := &record{Name: toolName(l.client), Scopes: l.scopes, Permissions: l.perms, Owner: l.approver, CreatedBy: l.approver,
		Client: &tool{Kind: toolCLI, Name: l.client.Name, Host: l.client.Host, Flow: l.flow}}
	tok, err := s.mint(r, cfg, rec, time.Duration(l.days)*day, sameTool(l.approver.Sub, l.client), "via", "cli-login", "flow", l.flow, "from", l.from.IP)
	switch {
	case errors.Is(err, errTooMany):
		writeError(w, http.StatusBadRequest, "too_many_tokens", "you have "+strconv.Itoa(cfg.MaxPerUser)+" API tokens already; revoke one on your API tokens page, then sign in again")
		return
	case err != nil:
		slog.ErrorContext(r.Context(), "cannot make a token", "err", err)
		writeError(w, http.StatusServiceUnavailable, "unavailable", "cannot save the token now; sign in again")
		return
	}
	issued := audit.Event{Type: typeCLIIssue, Outcome: audit.Success, Resource: tokenResource(rec.ID),
		Actor: &audit.Actor{Type: "user", Sub: l.approver.Sub, Credential: &audit.Credential{Type: "cli"}},
		Data:  map[string]any{"client": clientName(l.client), "scopes": orEmpty(rec.Scopes)}}
	if !s.recordIssued(w, r, rec, issued) {
		return
	}
	s.notifyCLISignIn(cfg, *rec, l.from)
	out := map[string]any{"token": tok, "id": rec.ID, "name": rec.Name, "expires": rec.Expires, "scopes": orEmpty(rec.Scopes),
		"user": map[string]string{"sub": rec.Owner.Sub, "name": rec.Owner.Name}}
	if len(rec.Permissions) > 0 {
		out["permissions"] = rec.Permissions
	}
	writeJSON(w, http.StatusOK, out)
}

// handleLogout ends the token sent, for whoever holds it, as signing its
// tool out (cli-login.v1 logout).
func (s *server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if s.config() == nil {
		writeError(w, http.StatusServiceUnavailable, "not_configured", "the plugin has not received its configuration yet")
		return
	}
	var in struct {
		Token string `json:"token"`
	}
	if !readCapJSON(w, r, &in) {
		return
	}
	if in.Token == "" || len(in.Token) > 256 {
		writeError(w, http.StatusBadRequest, "bad_request", "send the token")
		return
	}
	tok := strings.TrimSpace(in.Token)
	rec, err := record{}, errNotFound
	if wellFormed(tok) {
		rec, err = s.store.find(r.Context(), tok)
	}
	if errors.Is(err, errNotFound) {
		s.report(r, audit.Event{Type: typeCLIRevoke, Outcome: audit.Failure, Reason: "not_found", Actor: &audit.Actor{Type: "anonymous", Credential: &audit.Credential{Type: "token"}}})
		writeJSON(w, http.StatusOK, map[string]bool{"revoked": false})
		return
	}
	var gone []record
	if err == nil {
		gone, err = s.store.endTokens(r.Context(), selection{ids: []string{rec.ID}}, endSignedOut, rec.Owner.Sub)
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "cannot save tokens", "err", err)
		writeError(w, http.StatusServiceUnavailable, "unavailable", "cannot sign out now; try again")
		return
	}
	holder := &audit.Actor{Type: "user", Sub: rec.Owner.Sub, Credential: &audit.Credential{Type: "token", ID: rec.ID}}
	if isAccount(rec.Owner.Sub) {
		holder.Type = "serviceaccount"
	}
	ended := audit.Event{Type: typeCLIRevoke, Outcome: audit.Success, Resource: tokenResource(rec.ID), Actor: holder}
	if len(gone) > 0 {
		slog.InfoContext(r.Context(), "API token revoked", "audit", true, "token", rec.ID, "name", rec.Name, "owner", rec.Owner.Sub, "by", rec.Owner.Sub, "reason", endSignedOut)
	} else {
		ended.Outcome, ended.Reason = audit.Failure, "token_ended"
	}
	s.report(r, ended)
	writeJSON(w, http.StatusOK, map[string]bool{"revoked": len(gone) > 0})
}

// loginItem is a login as its approval page shows it.
type loginItem struct {
	ID     string      `json:"id"`
	Flow   string      `json:"flow"`
	Client loginClient `json:"client"`
	From   *client     `json:"from,omitempty"`
	// YourIP is the address the person asking about the login comes from,
	// and SameAddress whether the login came from it too: a hint, since a
	// device login from another machine is from another address.
	YourIP      string    `json:"yourIp,omitempty"`
	SameAddress bool      `json:"sameAddress"`
	Created     time.Time `json:"created"`
	Expires     time.Time `json:"expires"`
	Scopes      []string  `json:"scopes"`
	Permissions []string  `json:"permissions"`
	Days        int       `json:"expiresInDays"`
	// MaxDays is the longest the person may approve: what the tool asked,
	// or less when cliLogin.maxLifetimeDays has since been lowered.
	MaxDays int `json:"maxLifetimeDays"`
	// Replaces is the caller's token in force that approving ends: the one
	// they signed the same tool in with on the same host before.
	Replaces *loginReplaces `json:"replaces,omitempty"`
}

// loginReplaces is a token a login would replace.
type loginReplaces struct {
	ID      string    `json:"id"`
	Name    string    `json:"name"`
	Created time.Time `json:"created"`
}

// itemOfLogin answers l as c, asking from r, sees it.
func (s *server) itemOfLogin(r *http.Request, c caller, l login) (loginItem, error) {
	it := loginItem{ID: l.id, Flow: l.flow, Client: l.client, Created: l.created, Expires: l.expires,
		Scopes: orEmpty(l.scopes), Permissions: orEmpty(l.perms), Days: l.days, MaxDays: l.days}
	if cfg := s.config(); cfg != nil {
		it.MaxDays = min(l.days, cfg.CLILogin.MaxLifetimeDays)
	}
	it.YourIP = cleanClient(r.Header.Get("X-Forwarded-For"), "").IP
	it.SameAddress = it.YourIP != "" && it.YourIP == l.from.IP
	if l.from.IP != "" {
		from := l.from
		it.From = &from
	}
	same := sameTool(c.id.Sub, l.client)
	// list is newest first: the latest is the one shown.
	old, err := s.store.list(r.Context(), selection{owner: c.id.Sub, inForce: true, match: same})
	if err != nil {
		return it, err
	}
	if len(old) > 0 {
		it.Replaces = &loginReplaces{ID: old[0].ID, Name: old[0].Name, Created: old[0].Created}
	}
	return it, nil
}

// writeLogin answers l as c sees it.
func (s *server) writeLogin(w http.ResponseWriter, r *http.Request, c caller, l login) {
	it, err := s.itemOfLogin(r, c, l)
	if err != nil {
		writeStoreError(w, r, err) // approving could end a token it does not name
		return
	}
	writeJSON(w, http.StatusOK, it)
}

// serveCLIAPI answers /api<mount>/cli/...: rest is what follows /cli. The
// approval pages call it, as people signed in some other way, never with
// a token: a token cannot sign a tool in, so a leaked one cannot make more.
func (s *server) serveCLIAPI(w http.ResponseWriter, r *http.Request, rest string) {
	cfg := s.config()
	if cfg == nil {
		writeError(w, http.StatusServiceUnavailable, "not_configured", "the plugin has not received its configuration yet")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead && !sameOrigin(r) {
		writeError(w, http.StatusForbidden, "cross_origin", "requests from other sites are refused")
		return
	}
	c, ok := s.caller(w, r)
	if !ok {
		return
	}
	id, action, _ := strings.Cut(strings.TrimPrefix(rest, "/"), "/")
	switch {
	case !strings.HasPrefix(rest, "/") || id == "" || strings.Contains(action, "/"):
		writeError(w, http.StatusNotFound, "not_found", "not found")
	case id == "lookup" && action == "" && r.Method == http.MethodPost:
		s.lookupLogin(w, r, c)
	case id == "lookup" && action == "" && r.Method != http.MethodGet:
		w.Header().Set("Allow", "POST")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
	case action == "" && r.Method == http.MethodGet:
		s.getLogin(w, r, c, id)
	case action == "":
		w.Header().Set("Allow", "GET")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
	case (action == "approve" || action == "deny") && r.Method == http.MethodPost:
		s.answerLogin(w, r, c, cfg, id, action == "approve")
	case action == "approve" || action == "deny":
		w.Header().Set("Allow", "POST")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
	default:
		writeError(w, http.StatusNotFound, "not_found", "not found")
	}
}

// writeLoginError answers why a login is not waiting for its person.
func writeLoginError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errLoginEnded):
		writeError(w, http.StatusGone, "expired", "this sign-in request has expired; run the command again")
	case errors.Is(err, errAnswered):
		writeError(w, http.StatusConflict, "answered", "this sign-in request was answered already")
	default:
		writeError(w, http.StatusNotFound, "not_found", "no such sign-in request: it is unknown, or expired a while ago")
	}
}

// getLogin answers a loopback login waiting for its person. A device login
// is found by its user code instead, which the person must enter.
func (s *server) getLogin(w http.ResponseWriter, r *http.Request, c caller, id string) {
	l, err := s.logins.get(id)
	if err == nil && l.flow != flowLoopback {
		err = errLoginGone
	}
	if err != nil {
		writeLoginError(w, err)
		return
	}
	s.writeLogin(w, r, c, l)
}

// lookupLogin answers the device login of the user code the caller
// entered. Codes are short, so each person may enter only a few wrong ones.
func (s *server) lookupLogin(w http.ResponseWriter, r *http.Request, c caller) {
	var in struct {
		UserCode string `json:"userCode"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	l, err := s.logins.lookup(c.id.Sub, in.UserCode)
	switch {
	case errors.Is(err, errLookupLimit):
		writeError(w, http.StatusTooManyRequests, "rate_limited", "too many wrong codes; wait a few minutes and try again")
		return
	case errors.Is(err, errLoginGone):
		writeError(w, http.StatusNotFound, "not_found", "No sign-in waiting with that code")
		return
	case err != nil:
		writeLoginError(w, err)
		return
	}
	s.writeLogin(w, r, c, l)
}

// scopeCovers reports whether a token with scope req may do all that one
// with scope a may, as core reads scopes: * names every plugin, core's own
// API included, and write includes read.
func scopeCovers(req, a string) bool {
	rp, rl, _ := strings.Cut(req, ":")
	ap, al, _ := strings.Cut(a, ":")
	return (rp == ap || rp == "*") && (rl == "write" || rl == al)
}

// narrowed checks that the scopes, permissions and lifetime the person
// approves are what the tool asked for or less, never more, and answers
// why not. A list left out (nil) is approved as asked. An empty list is no
// limit, so it cannot stand for a narrower one.
func narrowed(asked login, scopes, perms *[]string, days int) string {
	if scopes != nil && len(asked.scopes) > 0 {
		if len(*scopes) == 0 {
			return "an empty scope list is full access, more than the tool asked for; leave scopes out to approve them as asked"
		}
		for _, a := range *scopes {
			if !slices.ContainsFunc(asked.scopes, func(req string) bool { return scopeCovers(req, a) }) {
				return "scope " + strconv.Quote(a) + " is more than the tool asked for; you may only narrow what it asked"
			}
		}
	}
	if perms != nil && len(asked.perms) > 0 {
		if len(*perms) == 0 {
			return "an empty permission list is no limit, more than the tool asked for; leave permissions out to approve them as asked"
		}
		for _, p := range *perms {
			if !slices.Contains(asked.perms, p) {
				return "permission " + strconv.Quote(p) + " is not one the tool asked for; you may only untick some"
			}
		}
	}
	if days < 1 || days > asked.days {
		return "the token may last 1 to " + strconv.Itoa(asked.days) + " days, as the tool asked or shorter"
	}
	return ""
}

// readApproval reads what the person approves: a body that narrows what
// the tool asked for, or none to approve it as asked.
func readApproval(w http.ResponseWriter, r *http.Request, l login) (scopes, perms []string, days int, ok bool) {
	var in struct {
		Scopes        *[]string `json:"scopes"`
		Permissions   *[]string `json:"permissions"`
		ExpiresInDays *int      `json:"expiresInDays"`
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return nil, nil, 0, false
	}
	if len(bytes.TrimSpace(raw)) > 0 {
		r.Body = io.NopCloser(bytes.NewReader(raw))
		if !readJSON(w, r, &in) {
			return nil, nil, 0, false
		}
	}
	scopes, perms, days = l.scopes, l.perms, l.days
	if in.ExpiresInDays != nil {
		days = *in.ExpiresInDays
	}
	if msg := narrowed(l, in.Scopes, in.Permissions, days); msg != "" {
		writeError(w, http.StatusBadRequest, "bad_request", msg)
		return nil, nil, 0, false
	}
	if in.Scopes != nil {
		scopes = *in.Scopes
	}
	if in.Permissions != nil {
		perms = *in.Permissions
	}
	return scopes, perms, days, true
}

// answerLogin approves or denies a login as the caller. Approving makes a
// token acting as them, so it asks what making one on the page asks: the
// permission to, a recent sign-in, and the access approved being theirs.
// The person may narrow what the tool asked for, never widen it.
func (s *server) answerLogin(w http.ResponseWriter, r *http.Request, c caller, cfg *config, id string, approve bool) {
	l, err := s.logins.get(id)
	if err != nil {
		writeLoginError(w, err)
		return
	}
	var scopes, perms []string
	days := l.days
	if approve {
		switch ok, err := s.canSignIn(r, c); {
		case err != nil:
			slog.WarnContext(r.Context(), "permission check failed", "err", err)
			writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "cannot check your permissions now; try again shortly")
			return
		case !ok:
			s.reportDenied(r, s.typeAnswer(), "forbidden", &audit.Resource{Type: "login", ID: id})
			writeError(w, http.StatusForbidden, "forbidden", "you don't have permission to sign in tools from the command line; ask an administrator")
			return
		case !recent(w, c, "sign a command-line tool in"):
			return
		}
		var ok bool
		if scopes, perms, days, ok = readApproval(w, r, l); !ok {
			return
		}
		if days > cfg.CLILogin.MaxLifetimeDays {
			writeError(w, http.StatusBadRequest, "bad_request", "a command-line sign-in's token lasts 1 to "+strconv.Itoa(cfg.CLILogin.MaxLifetimeDays)+" days here; choose fewer")
			return
		}
		if scopes, perms, ok = s.checkAccess(w, r, c, scopes, perms); !ok {
			return
		}
		same := sameTool(c.id.Sub, l.client)
		others, err := s.store.list(r.Context(), selection{owner: c.id.Sub, inForce: true, match: func(r *record) bool { return r.Federated == nil && !same(r) }})
		if err != nil {
			writeStoreError(w, r, err)
			return
		}
		if len(others) >= cfg.MaxPerUser {
			writeError(w, http.StatusConflict, "too_many_tokens", "you have "+strconv.Itoa(cfg.MaxPerUser)+" tokens already; revoke one first")
			return
		}
	}
	l, err = s.logins.answer(id, approve, ownerOf(c.id), scopes, perms, days)
	if err != nil {
		writeLoginError(w, err)
		return
	}
	verb := "denied"
	if approve {
		verb = "approved"
	}
	slog.InfoContext(r.Context(), "command-line sign-in "+verb, "audit", true, "flow", l.flow, "client", l.client.Name, "host", l.client.Host, "from", l.from.IP, "by", c.id.Sub)
	s.report(r, audit.Event{Type: s.typeAnswer(), Outcome: audit.Success, Resource: &audit.Resource{Type: "login", ID: id},
		Data: map[string]any{"answer": verb, "flow": l.flow, "client": clientName(l.client)}})
	out := map[string]string{}
	switch {
	case l.flow != flowLoopback:
	case approve:
		u, _ := loopbackRedirect(l.redirectURI)
		out["redirect"] = withQuery(u, "code", l.code, "state", l.state)
	default:
		u, _ := loopbackRedirect(l.redirectURI)
		out["redirect"] = withQuery(u, "error", "access_denied", "state", l.state)
	}
	writeJSON(w, http.StatusOK, out)
}
