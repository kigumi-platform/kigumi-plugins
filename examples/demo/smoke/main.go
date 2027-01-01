// Command smoke drives the demo the way its users do, as alice, bob, a guest
// and nobody, through every plugin, and fails when an answer is not the one
// expected or core reports a contract violation. Run it against a demo
// started with KIGUMI_CONTRACT_CHECK=enforce (smoke.sh does), so a plugin
// answer that breaks its OpenAPI document reaches it as a 502
// contract_violation and is counted in kigumi_contract_violations_total.
package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

var (
	base        string
	metricsBase string
	failures    []string
	failuresMu  sync.Mutex
)

func main() {
	flag.StringVar(&base, "url", "http://127.0.0.1:8080", "the demo's base URL")
	flag.StringVar(&metricsBase, "metrics", "http://127.0.0.1:9100", "where the demo serves its metrics (telemetry.metrics.listen)")
	flag.Parse()

	anon := newUser("anonymous")
	anonymous(anon)

	alice, bob, guest := newUser("alice"), newUser("bob"), newUser("guest")
	alice.login("alicepass")
	bob.login("bobpass1")
	guest.get("/guest/login?next=/home/", http.StatusSeeOther)

	for _, u := range []*user{alice, bob} {
		browse(u, u == alice)
		pickers(u, u == alice)
	}
	docLinks(alice)
	startRun(bob)
	discoverField(bob)
	pickerFields(bob, alice)
	within(alice, bob)
	validationRules(alice)
	scorecards(alice, bob)
	endOfLife(alice)
	sentSBOM(alice)
	supportNotices(alice)
	silences(bob)
	entityDefaults(alice)
	defaultsCheck(alice)
	repositories(alice, bob)
	guestOnly(guest)
	sessions(alice, bob, guest)
	apiTokens(alice, bob, guest)
	violations()
	entityEvents(alice)
	entityStatus(alice)
	deployments(alice, bob)
	badges(alice, guest)
	entityReads() // before anything is broken on purpose
	// These mostly wait: for kigumi to notice a process broken, each its
	// own (diagram-d2 crashed and hung, Dagu hung), for the CLI's device
	// login to come round, and for triggers' runs. Run together, they wait
	// together, each as its own copy of the user. Triggers start runs in
	// Dagu, so they go once Dagu answers again; and after deployments,
	// whose deploys change what runs where.
	healer, watcher, cli, trigAlice, trigBob, evAlice, evBob, secAlice, secBob, dbAlice := *alice, *alice, *bob, *alice, *bob, *alice, *bob, *alice, *bob, *alice
	together(func() { selfHealing(&healer, bob) }, func() { liveWorkflows(&watcher); triggers(&trigAlice, &trigBob) }, func() { cliLogin(&cli) },
		func() { eventsOut(&evAlice, &evBob) }, func() { secrets(&secAlice, &secBob) }, func() { exportRecords(&dbAlice) })
	restartPlugin(alice, bob)
	reloadConfig(alice, bob)
	auditSinks()
	auditStore(alice, bob)
	pluginIdentity(alice)
	platformHealth(alice)
	useSecret(bob)
	outages(alice, bob) // after platformHealth, which waits for notifications to run a while
	coreVersion(alice, bob, guest, anon)
	runGate(alice, bob)
	ciExchange(bob)
	pluginMetrics()
	breakGlass(alice, bob)
	browserTelemetry(alice, bob, guest, anon) // before metrics: the dashboard reads what it counts
	metrics(anon)
	logFiles()
	secretValues(alice)
	tracing(alice)
	traceAcross(alice)
	logout(alice)

	if len(failures) > 0 {
		fmt.Fprintf(os.Stderr, "smoke: %d failure(s):\n", len(failures))
		for _, f := range failures {
			fmt.Fprintln(os.Stderr, "  "+f)
		}
		os.Exit(1)
	}
	fmt.Println("smoke: ok")
}

type user struct {
	name     string
	c        *http.Client
	n        int
	location string            // the Location of the last answer
	bearer   string            // sent as Authorization: Bearer, like a tool with an API token
	rid      string            // sent as X-Request-Id, to find the request's trace
	headers  map[string]string // sent with every request, as a browser's own
}

func newUser(name string) *user {
	jar, _ := cookiejar.New(nil)
	return &user{name: name, c: &http.Client{
		Jar:     jar,
		Timeout: 30 * time.Second,
		// A redirect is an answer to check, not to follow.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// login signs u in with auth-basic, as a browser does: core starts the
// sign-in, the form hands it back to core, and core starts the session.
func (u *user) login(password string) {
	id := u.startLogin()
	form := url.Values{"username": {u.name}, "password": {password}, "login": {id}}
	u.do(http.MethodPost, "/auth/login", "application/x-www-form-urlencoded", strings.NewReader(form.Encode()), http.StatusSeeOther)
	complete := u.location
	if !strings.HasPrefix(complete, "/_kigumi/login/complete?") {
		fail(u, http.MethodPost, "/auth/login", "not sent to core: "+complete)
		return
	}
	u.get(complete, http.StatusSeeOther)
	if u.location != "/home/" {
		fail(u, http.MethodGet, complete, "sent to "+u.location+", want /home/")
	}
}

// startLogin starts a sign-in at core and returns its login id.
func (u *user) startLogin() string {
	u.get("/_kigumi/login?provider=auth-basic&next=/home/", http.StatusFound)
	loc, err := url.Parse(u.location)
	if err != nil || loc.Path != "/auth/login" || loc.Query().Get("login") == "" {
		fail(u, http.MethodGet, "/_kigumi/login", "not sent to the sign-in page: "+u.location)
		return ""
	}
	u.get(u.location)
	return loc.Query().Get("login")
}

// do sends one request and checks its answer: one of want (200 when none is
// given), and never a contract violation. It returns the body, nil when the
// check failed.
func (u *user) do(method, path, contentType string, body io.Reader, want ...int) []byte {
	u.n++
	if len(want) == 0 {
		want = []int{http.StatusOK}
	}
	var sent []byte
	if body != nil {
		var err error
		if sent, err = io.ReadAll(body); err != nil {
			fail(u, method, path, err.Error())
			return nil
		}
	}
	var resp *http.Response
	// The smoke's steps run together and may outrun a user's rate limit;
	// like any client, wait as long as Retry-After says and ask again,
	// unless the step is about the limit itself.
	for try := 0; ; try++ {
		var rd io.Reader
		if sent != nil {
			rd = bytes.NewReader(sent)
		}
		req, err := http.NewRequest(method, base+path, rd)
		if err != nil {
			fail(u, method, path, err.Error())
			return nil
		}
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		if u.bearer != "" {
			req.Header.Set("Authorization", "Bearer "+u.bearer)
		}
		if u.rid != "" {
			req.Header.Set("X-Request-Id", u.rid)
		}
		for k, v := range u.headers {
			req.Header.Set(k, v)
		}
		if resp, err = u.c.Do(req); err != nil {
			fail(u, method, path, err.Error())
			return nil
		}
		if resp.StatusCode != http.StatusTooManyRequests || slices.Contains(want, http.StatusTooManyRequests) || try == 5 {
			break
		}
		wait, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
		resp.Body.Close()
		time.Sleep(time.Duration(max(wait, 1)) * time.Second)
	}
	defer resp.Body.Close()
	u.location = resp.Header.Get("Location")
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		fail(u, method, path, err.Error())
		return nil
	}
	if resp.StatusCode == http.StatusBadGateway && bytes.Contains(b, []byte(`"contract_violation"`)) {
		fail(u, method, path, "contract violation: "+string(bytes.TrimSpace(b)))
		return nil
	}
	if !slices.Contains(want, resp.StatusCode) {
		fail(u, method, path, fmt.Sprintf("status %d, want %v: %.300s", resp.StatusCode, want, bytes.TrimSpace(b)))
		return nil
	}
	return b
}

func (u *user) get(path string, want ...int) []byte {
	return u.do(http.MethodGet, path, "", nil, want...)
}

func (u *user) getJSON(path string, v any, want ...int) bool {
	b := u.get(path, want...)
	if b == nil {
		return false
	}
	if err := json.Unmarshal(b, v); err != nil {
		fail(u, http.MethodGet, path, "not JSON: "+err.Error())
		return false
	}
	return true
}

func (u *user) postJSON(path string, v any, want ...int) []byte {
	b, _ := json.Marshal(v)
	return u.do(http.MethodPost, path, "application/json", bytes.NewReader(b), want...)
}

// sessions checks the sessions API: each user sees their own, with the one
// they use marked; only alice (an admin, holding core.sessions.manage) sees
// and ends someone else's.
func sessions(alice, bob, guest *user) {
	type item struct {
		ID      string `json:"id"`
		Current bool   `json:"current"`
	}
	type list struct {
		User   string `json:"user"`
		Manage bool   `json:"manage"`
		Items  []item `json:"items"`
	}
	var me struct {
		Sessions string `json:"sessions"`
	}
	if bob.getJSON("/_kigumi/me", &me) && me.Sessions != "/home/sessions" {
		fail(bob, http.MethodGet, "/_kigumi/me", "sessions page "+me.Sessions)
	}
	bob.get("/home/sessions")
	alice.get("/home/user-sessions")
	// The demo keeps sessions across runs, so only this run's are counted on.
	current := func(u *user) string {
		var l list
		if !u.getJSON("/_kigumi/sessions", &l) || l.Manage != (u == alice) || l.User != "user:default/"+u.name {
			fail(u, http.MethodGet, "/_kigumi/sessions", fmt.Sprintf("%+v", l))
			return ""
		}
		for _, it := range l.Items {
			if it.Current {
				return it.ID
			}
		}
		fail(u, http.MethodGet, "/_kigumi/sessions", "the session in use is not listed")
		return ""
	}
	mine := current(bob)
	bob.get("/_kigumi/sessions?user=user:default/alice", http.StatusForbidden)
	guest.get("/_kigumi/sessions", http.StatusUnauthorized)

	// A second sign-in for bob, which alice ends; bob cannot end hers.
	other := newUser("bob")
	other.login("bobpass1")
	theirs := current(other)
	if mine == "" || theirs == "" {
		return
	}
	var l list
	if !alice.getJSON("/_kigumi/sessions?user=user:default/bob", &l) || !l.Manage || !slices.ContainsFunc(l.Items, func(it item) bool { return it.ID == theirs }) {
		fail(alice, http.MethodGet, "/_kigumi/sessions?user=user:default/bob", fmt.Sprintf("%+v", l))
	}
	bob.do(http.MethodDelete, "/_kigumi/sessions/"+current(alice), "", nil, http.StatusNotFound)
	alice.do(http.MethodDelete, "/_kigumi/sessions/"+theirs, "", nil, http.StatusNoContent)
	other.get("/_kigumi/sessions", http.StatusUnauthorized)
	if current(bob) != mine {
		fail(bob, http.MethodGet, "/_kigumi/sessions", "bob's own session changed")
	}
}

// revokeOld revokes the tokens called name that earlier runs of this test
// left with u, or with the service account: the demo keeps its data, and
// nobody may have more than 20.
func revokeOld(u *user, name, account string) {
	const tokens = "/api/tokens/tokens"
	var old struct {
		Items []struct {
			ID    string    `json:"id"`
			Name  string    `json:"name"`
			Ended *struct{} `json:"ended"`
		} `json:"items"`
	}
	query := ""
	if account != "" {
		query = "?account=" + q(account)
	}
	if !u.getJSON(tokens+query, &old) {
		return
	}
	for _, t := range old.Items {
		if t.Name == name && t.Ended == nil {
			u.do(http.MethodDelete, tokens+"/"+t.ID, "", nil, http.StatusNoContent)
		}
	}
}

// logout signs u out at core, which keeps its session.
// apiTokens checks auth-token: Settings links its pages; bob makes a
// token and a tool uses it as bob, with bob's permissions; a token cannot
// make tokens; only alice (an admin, holding auth-token.tokens.manage) sees every
// user's; a revoked token, or one sent with a guest cookie, gets 401.
func apiTokens(alice, bob, guest *user) {
	menu := func(u *user) string {
		var me struct {
			Menu []struct{ Section, Href string } `json:"menu"`
		}
		var out []string
		if u.getJSON("/_kigumi/me", &me) {
			for _, m := range me.Menu {
				out = append(out, m.Section+":"+m.Href)
			}
		}
		return strings.Join(out, ",")
	}
	if want := "account:/notifications/,account:/tokens/,account:/tokens/accounts,help:/api-docs/,help:/home/status"; menu(bob) != want {
		fail(bob, http.MethodGet, "/_kigumi/me", "menu "+menu(bob)+", want "+want)
	}
	if want := "account:/notifications/,account:/tokens/,account:/tokens/accounts,admin:/notifications/admin/deliveries,admin:/tokens/all,admin:/home/user-sessions,admin:/home/events,help:/api-docs/,help:/home/status"; menu(alice) != want {
		fail(alice, http.MethodGet, "/_kigumi/me", "menu "+menu(alice)+", want "+want)
	}
	// The account links are the sections of Settings, the shell's page.
	var mine struct {
		Settings string `json:"settings"`
	}
	if bob.getJSON("/_kigumi/me", &mine) && mine.Settings != "/home/settings" {
		fail(bob, http.MethodGet, "/_kigumi/me", "settings "+mine.Settings+", want /home/settings")
	}
	if page := string(bob.get("/home/settings", http.StatusOK)); !strings.Contains(page, "<h1>General</h1>") {
		fail(bob, http.MethodGet, "/home/settings", "not the settings page")
	}
	// The event hub: alice, an admin, sees every event type and who
	// watches; bob neither.
	var types struct {
		Items []struct{ Type, Visibility string } `json:"items"`
	}
	if alice.getJSON("/_kigumi/event-types", &types) && !slices.ContainsFunc(types.Items, func(t struct{ Type, Visibility string }) bool {
		return t.Type == "notifications.inbox.changed.v1" && t.Visibility == "browser"
	}) {
		fail(alice, http.MethodGet, "/_kigumi/event-types", "no notifications.inbox.changed.v1")
	}
	alice.get("/_kigumi/events/watchers")
	bob.get("/_kigumi/events/watchers", http.StatusForbidden)
	bob.get("/_kigumi/event-types", http.StatusForbidden)
	bob.get("/tokens/")
	bob.get("/tokens/assets/tokens.js")

	var made struct {
		Token string `json:"token"`
		Item  struct {
			ID string `json:"id"`
		} `json:"item"`
	}
	b := bob.postJSON("/api/tokens/tokens", map[string]any{"name": "smoke", "expiresInDays": 1}, http.StatusCreated)
	if b == nil || json.Unmarshal(b, &made) != nil || !strings.HasPrefix(made.Token, "kgm_") {
		fail(bob, http.MethodPost, "/api/tokens/tokens", "no token made")
		return
	}
	tool := newUser("bob's tool")
	tool.bearer = made.Token
	var me struct {
		User *struct{ Sub string } `json:"user"`
	}
	if tool.getJSON("/_kigumi/me", &me) && (me.User == nil || me.User.Sub != "user:default/bob") {
		fail(tool, http.MethodGet, "/_kigumi/me", "the token does not act as bob")
	}
	tool.get("/api/_cap/catalog.v1/entities")
	tool.get("/api/workflows/workflows")
	tool.get("/api/permissions/policies", http.StatusForbidden) // bob may not use permission-rbac
	tool.postJSON("/api/tokens/tokens", map[string]any{}, http.StatusForbidden)
	tool.get("/api/tokens/tokens", http.StatusForbidden)

	// Each token has its own rate limit: one run wild is refused with 429,
	// and its owner's browser is not.
	var hot struct {
		Token string `json:"token"`
		Item  struct {
			ID string `json:"id"`
		} `json:"item"`
	}
	if b := bob.postJSON("/api/tokens/tokens", map[string]any{"name": "smoke rate limit", "expiresInDays": 1}, http.StatusCreated); b != nil && json.Unmarshal(b, &hot) == nil {
		limited := false
		for range 2000 {
			req, _ := http.NewRequest(http.MethodGet, base+"/_kigumi/me", nil)
			req.Header.Set("Authorization", "Bearer "+hot.Token)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				break
			}
			resp.Body.Close()
			if resp.StatusCode == http.StatusTooManyRequests {
				limited = resp.Header.Get("Retry-After") != ""
				break
			}
		}
		if !limited {
			fail(bob, http.MethodGet, "/_kigumi/me", "a token was never rate-limited, or without Retry-After")
		}
		bob.get("/_kigumi/me")
		bob.do(http.MethodDelete, "/api/tokens/tokens/"+hot.Item.ID, "", nil, http.StatusNoContent)
	} else {
		fail(bob, http.MethodPost, "/api/tokens/tokens", "no token made")
	}

	// A read-only token reads, and is refused anything else by core.
	var ro struct {
		Token string `json:"token"`
		Item  struct {
			ID string `json:"id"`
		} `json:"item"`
	}
	if b := bob.postJSON("/api/tokens/tokens", map[string]any{"name": "smoke read-only", "expiresInDays": 1, "scopes": []string{"*:read"}}, http.StatusCreated); b != nil && json.Unmarshal(b, &ro) == nil {
		reader := newUser("bob's read-only tool")
		reader.bearer = ro.Token
		reader.get("/api/_cap/catalog.v1/entities")
		if b := reader.postJSON("/api/workflows/workflows", map[string]any{}, http.StatusForbidden); !strings.Contains(string(b), `"insufficient_scope"`) {
			fail(reader, http.MethodPost, "/api/workflows/workflows", "not refused as read-only: "+string(b))
		}
		// Anyone holding a token may revoke it, without signing in, as a
		// secret scanner does.
		anon := newUser("secret scanner")
		if b := anon.postJSON("/api/tokens/revoke", map[string]any{"tokens": []string{ro.Token}}); !strings.Contains(string(b), `"revoked":1`) {
			fail(anon, http.MethodPost, "/api/tokens/revoke", "not revoked: "+string(b))
		}
		reader.get("/api/_cap/catalog.v1/entities", http.StatusUnauthorized)
	} else {
		fail(bob, http.MethodPost, "/api/tokens/tokens", "no read-only token made")
	}

	// A token limited to one plugin is refused the others; one limited to
	// a permission other than catalog.entity.read sees no entities, though
	// its owner does.
	var opts struct {
		Permissions []struct {
			Name string `json:"name"`
		} `json:"permissions"`
	}
	other := ""
	if bob.getJSON("/api/tokens/tokens/access", &opts) {
		for _, p := range opts.Permissions {
			if p.Name != "catalog.entity.read" {
				other = p.Name
				break
			}
		}
	}
	if other == "" {
		fail(bob, http.MethodGet, "/api/tokens/tokens/access", "no permission to limit a token to")
	}
	var limited struct {
		Token string `json:"token"`
	}
	if b := bob.postJSON("/api/tokens/tokens", map[string]any{"name": "smoke limited", "expiresInDays": 1, "scopes": []string{"catalog:read"}, "permissions": []string{other}}, http.StatusCreated); b != nil && json.Unmarshal(b, &limited) == nil {
		tool := newUser("bob's catalog tool")
		tool.bearer = limited.Token
		if b := tool.get("/api/workflows/workflows", http.StatusForbidden); !strings.Contains(string(b), "workflows:read") {
			fail(tool, http.MethodGet, "/api/workflows/workflows", "not refused for scope: "+string(b))
		}
		var seen struct {
			Items []json.RawMessage `json:"items"`
		}
		if tool.getJSON("/api/_cap/catalog.v1/entities", &seen) && len(seen.Items) != 0 {
			fail(tool, http.MethodGet, "/api/_cap/catalog.v1/entities", "entities seen without catalog.entity.read")
		}
		if bob.getJSON("/api/_cap/catalog.v1/entities", &seen) && len(seen.Items) == 0 {
			fail(bob, http.MethodGet, "/api/_cap/catalog.v1/entities", "bob sees no entities")
		}
		anon := newUser("secret scanner")
		anon.postJSON("/api/tokens/revoke", map[string]any{"tokens": []string{limited.Token}})
	} else {
		fail(bob, http.MethodPost, "/api/tokens/tokens", "no limited token made")
	}

	type token struct {
		ID       string  `json:"id"`
		LastUsed *string `json:"lastUsed"`
	}
	var list struct {
		Items []token `json:"items"`
	}
	if bob.getJSON("/api/tokens/tokens", &list) && !slices.ContainsFunc(list.Items, func(t token) bool { return t.ID == made.Item.ID && t.LastUsed != nil }) {
		fail(bob, http.MethodGet, "/api/tokens/tokens", "the token is not listed as used")
	}
	bob.get("/api/tokens/tokens?all=true", http.StatusForbidden)
	alice.get("/tokens/all")
	if alice.getJSON("/api/tokens/tokens?user="+q("user:default/bob"), &list) && !slices.ContainsFunc(list.Items, func(it token) bool { return it.ID == made.Item.ID }) {
		fail(alice, http.MethodGet, "/api/tokens/tokens?user=", "bob's token is not listed")
	}

	bob.do(http.MethodDelete, "/api/tokens/tokens/"+made.Item.ID, "", nil, http.StatusNoContent)
	tool.get("/api/_cap/catalog.v1/entities", http.StatusUnauthorized)

	// A guest cookie does not make bad credentials good.
	guest.bearer = made.Token
	guest.get("/api/docs/docs", http.StatusUnauthorized)
	guest.bearer = ""
	guest.get("/api/docs/docs")
}

// entityEvents checks the catalog's change events end to end: every
// plugin that reads the catalog watches them, and an entity added to a
// source, then removed, reaches the hub as created, then deleted.
// entityStatus checks that what plugins observe about entities shows on
// their pages, through entity-status.v1, reported by each plugin as it
// reconciles: an OutgoingWebhook's Ready (notify-webhook), a Role's Ready
// (permission-rbac), a NotificationPolicy's Ready (notifications), a
// Schedule's Active and a Workflow's Ready and Labeled (workflow-dagu).
func entityStatus(alice *user) {
	for path, want := range map[string][]string{
		"/catalog/outgoingwebhook.notify.kigumi/default/dev-chat":     {"<strong>notify-webhook</strong>", ">Ready</span> Notifications routed here are sent"},
		"/catalog/role.rbac.kigumi/kigumi-system/payments-maintainer": {"<strong>permission-rbac</strong>", ">Ready</span> In force"},
		"/catalog/notificationpolicy.notify.kigumi/default/dev":       {"<strong>notifications</strong>", ">Ready</span> Routes what group:default/dev is sent", ">Muting"},
		"/catalog/schedule/default/business-hours":                    {"<strong>notifications</strong>", ">Active"},
		"/catalog/workflow/default/new-service":                       {"<strong>workflow-dagu</strong>", ">Ready</span> Dagu has DAG create-service"},
		// Its scheduled runs carry receipts-dev's labels, so they are its
		// deployments.
		"/catalog/workflow/default/receipts-deploy-dev": {"<strong>workflow-dagu</strong>", ">Labeled</span> The runs its schedule starts carry the labels"},
	} {
		// A plugin that started before the ones it depends on reports what
		// it saw then, and again at its next minute.
		deadline := time.Now().Add(90 * time.Second)
		var page string
		for time.Now().Before(deadline) {
			page = string(alice.get(path))
			if !slices.ContainsFunc(want, func(w string) bool { return !strings.Contains(page, w) }) {
				break
			}
			time.Sleep(250 * time.Millisecond)
		}
		for _, w := range want {
			if !strings.Contains(page, w) {
				fail(alice, http.MethodGet, path, "no "+w)
			}
		}
	}
}

func entityEvents(alice *user) {
	const typ = "catalog.entity.changed.v1"
	var ws struct {
		Items []struct {
			Kind, Who string
			Types     []string
		}
	}
	if alice.getJSON("/_kigumi/events/watchers", &ws) {
		for _, p := range []string{"permission-rbac", "notify-webhook", "notifications", "workflow-dagu", "catalog-validation", "docs"} {
			if !slices.ContainsFunc(ws.Items, func(w struct {
				Kind, Who string
				Types     []string
			}) bool {
				return w.Kind == "plugin" && w.Who == p && slices.Contains(w.Types, typ)
			}) {
				fail(alice, http.MethodGet, "/_kigumi/events/watchers", p+" does not watch "+typ)
			}
		}
	}
	dir := filepath.Join("..", "data", "services", "smoke-live")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fail(alice, "", "", err.Error())
		return
	}
	defer os.RemoveAll(dir)
	file := filepath.Join(dir, "catalog-info.yaml")
	os.WriteFile(file, []byte("apiVersion: backstage.io/v1alpha1\nkind: Component\nmetadata:\n  name: smoke-live\nspec:\n  type: service\n  lifecycle: experimental\n  owner: group:default/dev\n"), 0o644)
	subject := "component:default/smoke-live"
	heard := func(change string) bool {
		path := "/_kigumi/events?all=true&types=" + typ + "&subject=" + q(subject) + "&limit=50"
		deadline := time.Now().Add(20 * time.Second)
		for time.Now().Before(deadline) {
			var out struct {
				Items []struct {
					Data struct{ Change string }
				}
			}
			if alice.getJSON(path, &out) && slices.ContainsFunc(out.Items, func(e struct {
				Data struct{ Change string }
			}) bool {
				return e.Data.Change == change
			}) {
				return true
			}
			time.Sleep(500 * time.Millisecond)
		}
		fail(alice, http.MethodGet, path, "no "+change+" event for "+subject)
		return false
	}
	if !heard("created") {
		return
	}
	os.RemoveAll(dir)
	heard("deleted")
}

// eventsOut: kigumi's events leave through notify-webhook's
// EventSubscriptions (git-catalog/notify-routing.yaml), signed CloudEvents
// to hooksink with the OutgoingWebhook's own header, each only when the
// subscription's account may read what it is about: dev's new component
// arrives, the admins' doesn't, and shows not allowed on the Deliveries
// tab. Details (what was sent and answered) is for admins: bob sees the
// list, not the requests. A subscription the smoke adds is sent a start
// resync, and one on resume.
func eventsOut(alice, bob *user) {
	const sink = "http://127.0.0.1:8092/events"
	const sub = "eventsubscription.notify.kigumi:default/dev-components"
	type event struct {
		ID, Type, Source, Subject, Route, Hook string
		Subscription                           string `json:"kigumisubscription"`
		Data                                   struct{ Change, Subscription, Reason string }
	}
	sunk := func() []event {
		resp, err := http.Get(sink)
		if err != nil {
			return nil
		}
		defer resp.Body.Close()
		var out struct{ Items []event }
		json.NewDecoder(resp.Body).Decode(&out)
		return out.Items
	}
	wait := func(what string, ok func(event) bool) (event, bool) {
		deadline := time.Now().Add(30 * time.Second)
		for time.Now().Before(deadline) {
			if i := slices.IndexFunc(sunk(), ok); i >= 0 {
				return sunk()[i], true
			}
			time.Sleep(250 * time.Millisecond)
		}
		failed("events out: hooksink got no " + what)
		return event{}, false
	}
	services := filepath.Join("..", "data", "services")
	write := func(name, yaml string) {
		dir := filepath.Join(services, name)
		os.MkdirAll(dir, 0o755)
		os.WriteFile(filepath.Join(dir, "catalog-info.yaml"), []byte(yaml), 0o644)
	}
	component := func(name, owner string) string {
		return "apiVersion: backstage.io/v1alpha1\nkind: Component\nmetadata:\n  name: " + name + "\nspec:\n  type: service\n  lifecycle: experimental\n  owner: " + owner + "\n"
	}
	defer os.RemoveAll(filepath.Join(services, "smoke-out-admins"))
	defer os.RemoveAll(filepath.Join(services, "smoke-out-dev"))
	defer os.RemoveAll(filepath.Join(services, "smoke-resync"))
	write("smoke-out-admins", component("smoke-out-admins", "group:default/admins"))
	write("smoke-out-dev", component("smoke-out-dev", "group:default/dev"))

	ev, ok := wait("event for dev's new component", func(e event) bool {
		return e.Subject == "component:default/smoke-out-dev" && e.Type == "catalog.entity.changed.v1" && e.Data.Change == "created"
	})
	if ok && (ev.Route != "dev-automation" || ev.Subscription != sub || !strings.HasSuffix(ev.Source, "/plugins/catalog") || ev.Hook != "events") {
		failed(fmt.Sprintf("events out: the event came as %+v", ev))
	}

	// The admins' component is not dev-events' to read: not allowed.
	list := "/api/notify-webhook/deliveries?entity=" + q(sub) + "&limit=100"
	type delivery struct {
		ID, Subject, Result string
		Inspectable         bool
	}
	var deliveries struct{ Items []delivery }
	refused := func(d delivery) bool {
		return d.Subject == "component:default/smoke-out-admins" && d.Result == "not_allowed"
	}
	// Listed once hooksink's answer is there, so after hooksink has the event.
	delivered := func(d delivery) bool { return d.ID == ev.ID && d.Inspectable }
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if alice.getJSON(list, &deliveries) && slices.ContainsFunc(deliveries.Items, refused) && slices.ContainsFunc(deliveries.Items, delivered) {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	if !slices.ContainsFunc(deliveries.Items, refused) {
		fail(alice, http.MethodGet, list, "the admins' component is not shown not allowed")
	}
	if slices.ContainsFunc(sunk(), func(e event) bool { return e.Subject == "component:default/smoke-out-admins" }) {
		failed("events out: an event about an entity dev-events can't read left kigumi")
	}

	// Details: what was sent and answered, for admins; bob sees the list.
	if !slices.ContainsFunc(deliveries.Items, delivered) {
		fail(alice, http.MethodGet, list, "the delivered event has no details")
	} else {
		detail := "/api/notify-webhook/deliveries/" + ev.ID + "?entity=" + q(sub)
		var d struct {
			Exchange struct {
				URL            string
				RequestHeaders map[string][]string
				RequestBody    string
				Status         int
			}
		}
		if alice.getJSON(detail, &d) {
			x := d.Exchange
			if x.Status != 200 || x.URL != "http://127.0.0.1:8092/hooks/events" || x.RequestHeaders["X-Route"][0] != "dev-automation" ||
				x.RequestHeaders["Webhook-Signature"][0] != "…" || !strings.Contains(x.RequestBody, "smoke-out-dev") {
				fail(alice, http.MethodGet, detail, fmt.Sprintf("details: %+v", x))
			}
		}
		bob.get(list)
		bob.get(detail, http.StatusForbidden)
	}

	// A new subscription is sent a start resync; resumed, a resume one.
	resync := func(suspend bool) string {
		return fmt.Sprintf("apiVersion: notify.kigumi/v1\nkind: EventSubscription\nmetadata:\n  name: smoke-resync\nspec:\n  owner: dev\n  webhook: dev-events\n  serviceAccount: dev-events\n  types: [deployment-source.*]\n  suspend: %v\n", suspend)
	}
	const mine = "eventsubscription.notify.kigumi:default/smoke-resync"
	write("smoke-resync", resync(false))
	if _, ok := wait("start resync", func(e event) bool {
		return e.Type == "notify-webhook.resync.v1" && e.Data.Subscription == mine && e.Data.Reason == "start"
	}); !ok {
		return
	}
	write("smoke-resync", resync(true))
	page := "/catalog/eventsubscription.notify.kigumi/default/smoke-resync"
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(250 * time.Millisecond) {
		if strings.Contains(string(alice.get(page)), "Suspended: events are not sent or kept") {
			break
		}
	}
	write("smoke-resync", resync(false))
	wait("resume resync", func(e event) bool {
		return e.Type == "notify-webhook.resync.v1" && e.Data.Subscription == mine && e.Data.Reason == "resume"
	})
}

// liveWorkflows: workflow-dagu published that startRun's runs changed, for
// their Workflow and their entity; a DAG paused in Dagu shows paused on its
// Workflow, told as changed; and Dagu hanging, as
// chaos, shows on a Workflow's page as EngineUnavailable until Dagu
// answers again, when it is Ready once more.
func liveWorkflows(alice *user) {
	heard := func(typ, subject string, wait time.Duration) bool {
		path := "/_kigumi/events?all=true&types=" + typ + "&subject=" + q(subject) + "&limit=50"
		deadline := time.Now().Add(wait)
		for {
			var out struct{ Items []json.RawMessage }
			if alice.getJSON(path, &out) && len(out.Items) > 0 {
				return true
			}
			if time.Now().After(deadline) {
				fail(alice, http.MethodGet, path, "no "+typ+" event for "+subject)
				return false
			}
			time.Sleep(500 * time.Millisecond)
		}
	}
	const runChanged = "workflow-dagu.run.changed.v1"
	heard(runChanged, "workflow:default/restart-service", 20*time.Second)
	heard(runChanged, "instance:default/receipts-dev", 20*time.Second)

	const wf = "/api/workflows/workflows/default/receipts-backup"
	const page = "/catalog/workflow/default/receipts-backup"
	shows := func(what string, wait time.Duration) bool {
		deadline := time.Now().Add(wait)
		for {
			if strings.Contains(string(alice.get(page)), what) {
				return true
			}
			if time.Now().After(deadline) {
				fail(alice, http.MethodGet, page, "no "+what+" in "+wait.String())
				return false
			}
			time.Sleep(250 * time.Millisecond)
		}
	}
	// Paused in Dagu, as its operators do: kigumi only reads it. Reading
	// the Workflow sees the change and has its status reported at once.
	daguSuspend("receipts-backup", true)
	defer func() {
		daguSuspend("receipts-backup", false)
		alice.getJSON(wf, &struct{}{})
	}()
	var d struct {
		Suspended bool
		Triggers  []struct{ Suspended bool }
	}
	if !alice.getJSON(wf, &d) || !d.Suspended || len(d.Triggers) != 1 || !d.Triggers[0].Suspended {
		fail(alice, http.MethodGet, wf, fmt.Sprintf("not paused as Dagu has it: %+v", d))
	}
	shows("Scheduled: Paused</span>", 10*time.Second)
	heard("workflow-dagu.trigger.changed.v1", "workflow:default/receipts-backup", 10*time.Second)

	if runtime.GOOS != "linux" {
		return
	}
	pid := pidOf("dagu")
	if pid == 0 {
		fail(alice, "", "", "no dagu process to hang")
		return
	}
	syscall.Kill(pid, syscall.SIGSTOP)
	// Opened as a user would: that call finds Dagu not answering, and the
	// plugin reports so at once. Its own answer, an error, is not checked.
	opener := *alice // her session, its own count: shows asks as alice meanwhile
	go opener.do(http.MethodGet, wf, "", nil, http.StatusOK, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout)
	hung := shows("Ready: EngineUnavailable</span>", 100*time.Second)
	syscall.Kill(pid, syscall.SIGCONT)
	if hung {
		shows(">Ready</span> Dagu has DAG receipts-backup", 100*time.Second)
	}
}

// runGate checks the workflows plugin's run gate as the demo's DAGs ask it:
// with a token of the workflow-gate service account, which bob's team dev
// owns, saved where Dagu's steps find it (data/gate-token). A run its
// schedule starts goes on, unless its Workflow is suspended
// (receipts-report); another trigger is denied the account; one alice
// starts in kigumi goes on, and the Workflow's Admitted condition says so.
func runGate(alice, bob *user) {
	const tokens = "/api/tokens/tokens"
	var made struct {
		Token string `json:"token"`
	}
	revokeOld(bob, "dagu gate", "serviceaccount:default/workflow-gate")
	b := bob.postJSON(tokens, map[string]any{"name": "dagu gate", "expiresInDays": 1, "account": "serviceaccount:default/workflow-gate",
		"scopes": []string{"workflows:read"}, "permissions": []string{"catalog.entity.read", "workflows.gate.use", "workflow.run.read", "workflow.run.start"}}, http.StatusCreated)
	if b == nil || json.Unmarshal(b, &made) != nil || !strings.HasPrefix(made.Token, "kgm_") {
		fail(bob, http.MethodPost, tokens, "no workflow-gate token made")
		return
	}
	if err := os.WriteFile("../data/gate-token", []byte(made.Token+"\n"), 0o600); err != nil {
		fail(bob, "", "", "cannot save the gate token: "+err.Error())
		return
	}
	gate := newUser("workflow gate")
	gate.bearer = made.Token
	const wf = "/api/workflows/workflows/default/"
	ask := func(u *user, path string, want map[string]string) {
		var ans map[string]any
		if !u.getJSON(wf+path, &ans) {
			return
		}
		for k, v := range want {
			if got, _ := ans[k].(string); !strings.Contains(got, v) {
				fail(u, http.MethodGet, wf+path, fmt.Sprintf("%s %q, want %q", k, got, v))
			}
		}
	}
	ask(gate, "receipts-backup/gate?trigger=schedule", map[string]string{"reason": "Allowed", "rule": "policy/workflow-gate#1"})
	ask(gate, "receipts-report/gate?trigger=schedule", map[string]string{"reason": "Suspended", "message": "INC-2041"})
	ask(gate, "receipts-backup/gate?trigger=api", map[string]string{"reason": "Denied", "rule": "default-deny"})
	bob.get(wf+"receipts-backup/gate?trigger=schedule", http.StatusForbidden) // dev may not ask
	gate.get(wf+"receipts-backup/gate", http.StatusBadRequest)
	var form struct {
		Suspend  struct{ Enabled, Active bool }
		Triggers []struct{ Gated *bool }
	}
	if !alice.getJSON(wf+"receipts-report", &form) || !form.Suspend.Enabled || !form.Suspend.Active {
		fail(alice, http.MethodGet, wf+"receipts-report", "the page does not say it is suspended")
	}
	if len(form.Triggers) != 1 || form.Triggers[0].Gated == nil || !*form.Triggers[0].Gated {
		fail(alice, http.MethodGet, wf+"receipts-report", "its DAG is not seen to ask the gate")
	}

	// Started in kigumi while suspended: its DAG asks the gate, which lets
	// it go on.
	alice.postJSON(wf+"receipts-report/runs", map[string]any{"id": runID(), "values": map[string]string{}}, http.StatusCreated)
	const page = "/catalog/workflow/default/receipts-report"
	deadline := time.Now().Add(90 * time.Second)
	for !strings.Contains(string(alice.get(page)), "went on at") {
		if time.Now().After(deadline) {
			fail(alice, http.MethodGet, page, "no Admitted condition from the run's gate")
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
	if body := string(alice.get(page)); !strings.Contains(body, "Started in kigumi by user:default/alice") {
		fail(alice, http.MethodGet, page, "the gate did not see the run started in kigumi")
	}
}

// ciExchange plays a CI job acting as deploy-bot with no stored secret:
// ciissuer (run.sh) signs the job's ID token, as GitHub Actions would, and
// token-exchange.v1 swaps it for a token of the account when a rule of its
// spec.federation accepts it. A token is exchanged once, and one the rule,
// the issuer's own claims or its times refuse, or from an issuer kigumi
// does not accept, gets nothing but invalid_grant.
func ciExchange(bob *user) {
	const exchange = "/api/_cap/token-exchange.v1/exchange"
	const account = "serviceaccount:default/deploy-bot"
	b, err := os.ReadFile("../data/ci-request-token")
	if err != nil {
		failed("ci exchange: no request token: " + err.Error())
		return
	}
	requestToken := strings.TrimSpace(string(b))
	// idToken asks ciissuer for a job's ID token, extra replacing claims.
	idToken := func(extra string) string {
		req, _ := http.NewRequest(http.MethodGet, "http://127.0.0.1:8093/token?audience="+url.QueryEscape(base)+extra, nil)
		req.Header.Set("Authorization", "Bearer "+requestToken)
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			failed("ci exchange: ciissuer: " + err.Error())
			return ""
		}
		defer r.Body.Close()
		var out struct{ Value string }
		if json.NewDecoder(r.Body).Decode(&out); r.StatusCode != http.StatusOK || out.Value == "" {
			failed(fmt.Sprintf("ci exchange: ciissuer answered %d", r.StatusCode))
		}
		return out.Value
	}
	job := newUser("ci job")
	jwt := idToken("")
	var got struct {
		Token          string               `json:"token"`
		ExpiresIn      int                  `json:"expiresIn"`
		Scopes         []string             `json:"scopes"`
		ServiceAccount struct{ Sub string } `json:"serviceAccount"`
	}
	b = job.postJSON(exchange, map[string]any{"subjectToken": jwt, "serviceAccount": account})
	if b == nil || json.Unmarshal(b, &got) != nil || !strings.HasPrefix(got.Token, "kgm_") {
		fail(job, http.MethodPost, exchange, "no token for the job's ID token")
		return
	}
	if got.ServiceAccount.Sub != account || got.ExpiresIn > 30*60 || got.ExpiresIn < 29*60 || strings.Join(got.Scopes, ",") != "catalog:read,workflows:write" {
		fail(job, http.MethodPost, exchange, fmt.Sprintf("not the rule's token: %s %ds %v", got.ServiceAccount.Sub, got.ExpiresIn, got.Scopes))
	}
	ci := newUser("ci job's token")
	ci.bearer = got.Token
	var me struct {
		User *struct{ Sub string } `json:"user"`
	}
	if ci.getJSON("/_kigumi/me", &me) && (me.User == nil || me.User.Sub != account) {
		fail(ci, http.MethodGet, "/_kigumi/me", "the exchanged token does not act as deploy-bot")
	}
	ci.get("/api/_cap/catalog.v1/entities")
	ci.get("/api/tokens/tokens", http.StatusForbidden) // its scopes leave out tokens

	refused := func(why, jwt string, extra map[string]any) {
		in := map[string]any{"subjectToken": jwt, "serviceAccount": account}
		for k, v := range extra {
			in[k] = v
		}
		if b := job.postJSON(exchange, in, http.StatusBadRequest); !strings.Contains(string(b), "invalid_grant") {
			fail(job, http.MethodPost, exchange, why+": not invalid_grant: "+string(b))
		}
	}
	refused("exchanged twice", jwt, nil)
	refused("another repository", idToken("&repository_id=111"), nil)
	refused("a repository named as the rule's, another one", idToken("&repository_id=111&repository=acme/payments"), nil)
	refused("a branch the rule leaves out", idToken("&ref=refs/heads/feature"), nil)
	refused("another organisation", idToken("&repository_owner_id=999"), nil)
	refused("expired", idToken("&exp=-120&iat=-600&nbf=-600"), nil)
	refused("an issuer not accepted", idToken("&iss=http://127.0.0.1:8094"), nil)
	refused("an account that is not there", idToken(""), map[string]any{"serviceAccount": "serviceaccount:default/nobody"})
	refused("an account with no rule for it", idToken(""), map[string]any{"serviceAccount": "serviceaccount:default/workflow-gate"})
	// More than the rule allows is a plain bad request; the platform's token
	// was good.
	job.postJSON(exchange, map[string]any{"subjectToken": idToken(""), "serviceAccount": account, "scopes": []string{"*:write"}}, http.StatusBadRequest)

	// The account's team sees which pipeline it was.
	var list struct {
		Items []struct {
			Federated *struct {
				Issuer string            `json:"issuer"`
				Rule   string            `json:"rule"`
				Claims map[string]string `json:"claims"`
			} `json:"federated"`
		} `json:"items"`
	}
	path := "/api/tokens/tokens?account=" + url.QueryEscape(account)
	// The account's page: the tokens people made apart, CI jobs' summed up
	// by trust rule.
	var page struct {
		Items      []struct{ Federated any } `json:"items"`
		Federation *struct {
			Rules []struct {
				Rule    string `json:"rule"`
				InForce int    `json:"inForce"`
				Problem string `json:"problem"`
			} `json:"rules"`
		} `json:"federation"`
	}
	if bob.getJSON(path+"&origin=made", &page) {
		for _, it := range page.Items {
			if it.Federated != nil {
				fail(bob, http.MethodGet, path+"&origin=made", "an exchanged token among the made ones")
			}
		}
		if f := page.Federation; f == nil || len(f.Rules) != 1 || f.Rules[0].Rule != "payments-main" || f.Rules[0].InForce < 1 || f.Rules[0].Problem != "" {
			fail(bob, http.MethodGet, path+"&origin=made", fmt.Sprintf("not payments-main's tokens in force: %+v", f))
		}
	}
	if bob.getJSON(path, &list) {
		found := false
		for _, it := range list.Items {
			if f := it.Federated; f != nil && f.Issuer == "demo-ci" && f.Rule == "payments-main" && f.Claims["repository"] == "acme/payments" {
				found = true
			}
		}
		if !found {
			fail(bob, http.MethodGet, path, "no exchanged token of demo-ci's payments-main listed")
		}
	}
	m := scrape()
	for _, want := range []string{`result="ok"`, `result="replay"`, `result="no_rule"`, `result="issuer_claims"`, `result="invalid_token"`, `result="no_account"`} {
		line := `auth_token_exchanges_total{issuer="demo-ci",plugin="auth-token",` + want + `} `
		if !strings.Contains(m, "\n"+line) || strings.Contains(m, "\n"+line+"0\n") {
			failed("metrics: no " + strings.TrimSpace(line) + " above 0")
		}
	}
	if line := `auth_token_exchanges_total{issuer="unknown",plugin="auth-token",result="untrusted_issuer"} `; !strings.Contains(m, "\n"+line) {
		failed("metrics: no " + strings.TrimSpace(line))
	}
	if line := `auth_token_exchanged_tokens_active{issuer="demo-ci",plugin="auth-token"} `; !strings.Contains(m, "\n"+line) || strings.Contains(m, "\n"+line+"0\n") {
		failed("metrics: no " + strings.TrimSpace(line) + " above 0")
	}
}

// pluginMetrics checks that core serves the plugins' own metrics with their
// plugin label: the run gate's answers runGate asked for, and the catalog's
// searches, and that it could read them.
func pluginMetrics() {
	b := scrape()
	for _, want := range []string{`workflows_gate_answers_total{plugin="workflows",reason="Allowed"} `, `workflows_gate_answers_total{plugin="workflows",reason="Suspended"} `,
		`catalog_search_duration_seconds_count{op="query",plugin="catalog"} `} {
		if !strings.Contains(b, "\n"+want) || strings.Contains(b, "\n"+want+"0\n") {
			failed("metrics: no " + strings.TrimSpace(want) + " above 0")
		}
	}
	for line := range strings.Lines(b) {
		if slices.ContainsFunc(slices.Concat([]string{chaosVictim, "permission-rbac"}, outageVictims, secretVictims), func(p string) bool {
			return strings.HasPrefix(line, `kigumi_plugin_scrape_errors_total{plugin="`+p+`"}`)
		}) {
			continue // a scrape while a test hung or killed it failed, as it should
		}
		if (strings.HasPrefix(line, "kigumi_plugin_scrape_errors_total{") || strings.HasPrefix(line, "kigumi_plugin_scrape_dropped_total{")) && !strings.HasSuffix(line, "} 0\n") {
			failed("core counted: " + strings.TrimSpace(line))
		}
	}
}

// freezePolicy freezes two Workflows for all but admins, as a change
// freeze does with its Schedule; smoke cannot wait for the year-end one.
const freezePolicy = `apiVersion: rbac.kigumi/v1
kind: Policy
metadata: {name: smoke-freeze}
spec:
  rules:
    - effect: deny
      subjects: ["*"]
      permissions: [workflow.run.start]
      resources: {types: [catalog-entity], kinds: [workflow]}
      when: >-
        resource.metadata.name in ["receipts-backup", "restart-service"]
        && !("group:default/admins" in user.groups)
`

// breakGlass checks a freeze as one policy on workflow.run.start: while
// data/policies/smoke-freeze.yaml is there, the gate skips the backup's
// scheduled runs, naming the rule, bob may not start a run, and alice, an
// admin, the release managers' break glass, still may. The gate token
// runGate saved asks.
func breakGlass(alice, bob *user) {
	token, err := os.ReadFile("../data/gate-token")
	if err != nil {
		fail(alice, "", "", "no gate token: "+err.Error())
		return
	}
	gate := newUser("workflow gate")
	gate.bearer = strings.TrimSpace(string(token))
	const file = "../data/policies/smoke-freeze.yaml"
	const ask = "/api/workflows/workflows/default/receipts-backup/gate?trigger=schedule"
	answers := func(reason string) bool {
		deadline := time.Now().Add(30 * time.Second)
		for {
			var ans struct{ Reason, Rule string }
			if gate.getJSON(ask, &ans) && ans.Reason == reason {
				return reason != "Denied" || ans.Rule == "policy/smoke-freeze#0"
			}
			if time.Now().After(deadline) {
				fail(gate, http.MethodGet, ask, "the gate does not answer "+reason+": "+ans.Reason+" "+ans.Rule)
				return false
			}
			time.Sleep(500 * time.Millisecond)
		}
	}
	if err := os.WriteFile(file, []byte(freezePolicy), 0o644); err != nil {
		fail(alice, "", "", "cannot write the freeze: "+err.Error())
		return
	}
	defer func() {
		os.Remove(file)
		answers("Allowed") // the freeze over, as later checks expect
	}()
	if !answers("Denied") {
		return
	}
	const path = "/api/workflows/workflows/default/restart-service/runs"
	start := func() map[string]any {
		return map[string]any{"id": runID(), "entity": "instance:default/receipts-dev",
			"values": map[string]string{"SERVICE": "receipts-dev", "REASON": "make smoke: break glass"}}
	}
	bob.postJSON(path, start(), http.StatusForbidden)
	alice.postJSON(path, start(), http.StatusCreated)
}

// docLinks checks that every link of the demo's docs leads somewhere: the
// docs plugin's LinksResolved, once it looked at every doc, which takes the
// demo's docs-source-fs roots and patterns and its Documentation siblings
// as they are, so a broken link in kigumi's or the plugins' docs fails here.
func docLinks(alice *user) {
	deadline := time.Now().Add(60 * time.Second)
	for {
		var out struct {
			Items []struct {
				Name       string
				Conditions []struct{ Type, Status, Reason, Message string }
			}
		}
		if !alice.getJSON("/_kigumi/status", &out) {
			return
		}
		for _, p := range out.Items {
			if p.Name != "docs" {
				continue
			}
			for _, c := range p.Conditions {
				if c.Type != "LinksResolved" {
					continue
				}
				if c.Status != "True" {
					fail(alice, http.MethodGet, "/_kigumi/status", "docs links: "+c.Message)
				}
				return
			}
		}
		if time.Now().After(deadline) {
			fail(alice, http.MethodGet, "/_kigumi/status", "docs never said whether its links lead somewhere")
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// pluginStatus is a plugin's line in core's /_kigumi/status.
type pluginStatus struct {
	Name, Status      string
	Restarts          int
	LivenessRestarts  int
	LastRestartReason string
	Managed           bool
	Since             time.Time
	Breaker           struct{ State string }
	ActsAs            string
	TrustRoot         bool
	Withheld          map[string][]string
}

func statusOf(u *user, name string) (pluginStatus, bool) {
	var out struct{ Items []pluginStatus }
	if !u.getJSON("/_kigumi/status", &out) {
		return pluginStatus{}, false
	}
	for _, p := range out.Items {
		if p.Name == name {
			return p, true
		}
	}
	return pluginStatus{}, false
}

// pluginIdentity checks that core says who each plugin's own calls are made
// as: a plugin as itself, the trust root (the catalog) as nobody, unscoped.
func pluginIdentity(alice *user) {
	if p, ok := statusOf(alice, "workflows"); !ok || p.ActsAs != "plugin:default/workflows" || p.TrustRoot {
		fail(alice, http.MethodGet, "/_kigumi/status", fmt.Sprintf("workflows acts as %q, trust root %v", p.ActsAs, p.TrustRoot))
	}
	if p, ok := statusOf(alice, "catalog"); !ok || p.ActsAs != "" || !p.TrustRoot {
		fail(alice, http.MethodGet, "/_kigumi/status", fmt.Sprintf("catalog acts as %q, trust root %v", p.ActsAs, p.TrustRoot))
	}
	// What a plugin calling for a person does not take of a contract is
	// withheld (manifest delegation): docs only reads the catalog, and
	// workflows takes every run permission.
	if p, ok := statusOf(alice, "docs"); !ok || strings.Join(p.Withheld["catalog.v1"], ",") != "catalog.entity.discover,catalog.problems.read" {
		fail(alice, http.MethodGet, "/_kigumi/status", fmt.Sprintf("docs withholds %v", p.Withheld))
	}
	if p, ok := statusOf(alice, "workflows"); !ok || strings.Join(p.Withheld["catalog.v1"], ",") != "catalog.problems.read" || p.Withheld["workflow.v1"] != nil {
		fail(alice, http.MethodGet, "/_kigumi/status", fmt.Sprintf("workflows withholds %v", p.Withheld))
	}
}

// platformHealth checks that core reports its audit log's conditions as a
// plugin reports its own, and that the notifications hub watches the
// status for the admins the demo routes platform health to.
func platformHealth(alice *user) {
	type cond struct{ Type, Status, Reason, Severity string }
	deadline := time.Now().Add(45 * time.Second)
	for {
		var out struct {
			Items []struct {
				Name       string
				Conditions []cond
			}
			Core struct{ Conditions []cond }
		}
		if !alice.getJSON("/_kigumi/status", &out) {
			return
		}
		core := map[string]cond{}
		for _, c := range out.Core.Conditions {
			core[c.Type] = c
		}
		if core["AuditRecording"].Status != "True" || core["AuditSigned"].Status == "" || core["AuditSinksCurrent"].Status == "" {
			fail(alice, http.MethodGet, "/_kigumi/status", fmt.Sprintf("core's audit conditions: %v", out.Core.Conditions))
			return
		}
		var watching cond
		for _, p := range out.Items {
			for _, c := range p.Conditions {
				if p.Name == "notifications" && c.Type == "PlatformHealth" {
					watching = c
				}
			}
		}
		if watching.Status == "True" && watching.Reason == "Watching" {
			return
		}
		if time.Now().After(deadline) {
			fail(alice, http.MethodGet, "/_kigumi/status", fmt.Sprintf("notifications does not watch platform health: %+v", watching))
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// restartPlugin checks that an admin restarts a plugin core runs, as after
// rebuilding it: it is ready again with its restart counted as Requested,
// at once rather than after a crash's backoff; bob, without
// core.plugins.restart, may not.
func restartPlugin(alice, bob *user) {
	const name = "api-docs"
	path := "/_kigumi/plugins/" + name + "/restart"
	bob.do(http.MethodPost, path, "", nil, http.StatusForbidden)
	before, ok := statusOf(alice, name)
	if !ok {
		fail(alice, http.MethodGet, "/_kigumi/status", "no "+name)
		return
	}
	// The Status page offers the restart as core's answer says.
	var offer struct{ Restart bool }
	if !alice.getJSON("/_kigumi/status", &offer) || !offer.Restart || !before.Managed {
		fail(alice, http.MethodGet, "/_kigumi/status", fmt.Sprintf("restart offered %v, %s managed %v", offer.Restart, name, before.Managed))
	}
	start := time.Now()
	alice.do(http.MethodPost, path, "", nil, http.StatusAccepted)
	for {
		// Since is told once core has recorded the move to ready, on its
		// next tick, which may come just after the status says ready.
		if p, ok := statusOf(alice, name); ok && p.Restarts > before.Restarts && p.Status == "ready" && !p.Since.IsZero() {
			if p.LastRestartReason != "Requested" {
				fail(alice, http.MethodGet, "/_kigumi/status", name+"'s restart counted as "+p.LastRestartReason)
			}
			// It was starting in between, however quick, so it is ready
			// since the restart.
			if !p.Since.After(before.Since) {
				fail(alice, http.MethodGet, "/_kigumi/status", name+" ready since "+p.Since.String()+", before the restart")
			}
			break
		}
		if time.Since(start) > 20*time.Second {
			fail(alice, http.MethodPost, path, name+" not ready again in 20s")
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// smokeConfig is the running demo's kigumi.yml, a copy smoke.sh makes.
const smokeConfig = "../.kigumi.smoke.yml"

// reloadConfig checks that a changed kigumi.yml applies while kigumi runs: a
// plugin taken out is gone with its pages, one put back works again, a file
// with a mistake changes nothing, and the other plugins never restart. Bob,
// without core.config.reload, may not.
func reloadConfig(alice, bob *user) {
	const path, name = "/_kigumi/config/reload", "api-docs"
	full, err := os.ReadFile(smokeConfig)
	if err != nil {
		fmt.Println("not checked: reloading kigumi.yml, which needs the demo started by smoke.sh")
		return
	}
	set := func(b []byte) {
		if err := os.WriteFile(smokeConfig, b, 0o644); err != nil {
			failed(err.Error())
		}
	}
	defer set(full)
	type result struct{ Added, Removed, Restarted, Updated, Warnings []string }
	reload := func() (r result) {
		if err := json.Unmarshal(alice.do(http.MethodPost, path, "", nil), &r); err != nil {
			fail(alice, http.MethodPost, path, err.Error())
		}
		return r
	}
	bob.do(http.MethodPost, path, "", nil, http.StatusForbidden)
	catalog, _ := statusOf(alice, "catalog")

	block := regexp.MustCompile(`(?m)^  - name: ` + name + `\b.*\n(?:    .*\n|\n)*`)
	without := block.ReplaceAll(full, nil)
	if len(without) == len(full) {
		failed("no plugin " + name + " in " + smokeConfig)
		return
	}
	set(without)
	if r := reload(); !slices.Equal(r.Removed, []string{name}) || len(r.Restarted)+len(r.Updated)+len(r.Added) != 0 {
		fail(alice, http.MethodPost, path, fmt.Sprintf("taking %s out did %+v", name, r))
	}
	if _, ok := statusOf(alice, name); ok {
		fail(alice, http.MethodGet, "/_kigumi/status", name+" is still there")
	}
	alice.get("/"+name+"/", http.StatusNotFound)

	set(append(slices.Clone(without), "nope: 1\n"...))
	alice.do(http.MethodPost, path, "", nil, http.StatusUnprocessableEntity)

	set(full)
	if r := reload(); !slices.Equal(r.Added, []string{name}) || len(r.Warnings) != 0 {
		fail(alice, http.MethodPost, path, fmt.Sprintf("putting %s back did %+v", name, r))
	}
	alice.get("/" + name + "/")
	if now, _ := statusOf(alice, "catalog"); now.Restarts != catalog.Restarts {
		fail(alice, http.MethodPost, path, "the catalog restarted, though nothing of it changed")
	}
}

// auditSinks checks that the audit sinks keep core's audit log where
// auditstore stands in for a log service, a syslog server and an S3
// bucket: the restart just recorded reaches each, every event from the
// first with no gap, the S3 objects locked and the checkpoint keys beside
// them. The syslog sink sends OCSF events, each with the event whole; the
// lake sink writes Parquet objects by class and day whose seqs, together,
// leave no gap.
func auditSinks() {
	const store = "../data/auditstore"
	restart := ""
	instance := ""
	restartSeq := 0
	files, _ := filepath.Glob("../data/audit/*/*.jsonl")
	for _, f := range files {
		b, _ := os.ReadFile(f)
		for _, line := range strings.Split(string(b), "\n") {
			var ev auditEvent
			if json.Unmarshal([]byte(line), &ev) == nil && ev.Type == "core.plugin.restart" {
				restart, instance, restartSeq = ev.ID, ev.Emitter.Instance, ev.Emitter.Seq
			}
		}
	}
	if restart == "" {
		failed("audit sinks: no core.plugin.restart in data/audit")
		return
	}
	s3 := func() string {
		var all strings.Builder
		objs, _ := filepath.Glob(filepath.Join(store, "s3", "kigumi-audit", instance, "*", "*", "*", "*.jsonl"))
		for _, o := range objs {
			b, _ := os.ReadFile(o)
			all.Write(b)
		}
		return all.String()
	}
	read := func(name string) string { b, _ := os.ReadFile(filepath.Join(store, name)); return string(b) }
	// The S3 sink waits batchWait (2s in the demo) to make bigger objects.
	deadline := time.Now().Add(40 * time.Second)
	for !(strings.Contains(read("http.jsonl"), restart) && strings.Contains(read("syslog.log"), restart) && strings.Contains(s3(), restart)) {
		if time.Now().After(deadline) {
			failed(fmt.Sprintf("audit sinks: %s not everywhere in 40s: http %v, syslog %v, s3 %v", restart,
				strings.Contains(read("http.jsonl"), restart), strings.Contains(read("syslog.log"), restart), strings.Contains(s3(), restart)))
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
	// Every event from the first, with no gap; one sent again after a
	// failure may come twice.
	gapless := func(name, lines string, event func(string) string) {
		seen := map[int]bool{}
		top := 0
		for _, line := range strings.Split(strings.TrimSpace(lines), "\n") {
			var ev auditEvent
			if err := json.Unmarshal([]byte(event(line)), &ev); err != nil || ev.Hash == "" {
				failed(fmt.Sprintf("audit sinks: %s: not an event: %.120q", name, line))
				return
			}
			if ev.Emitter.Instance == instance {
				seen[ev.Emitter.Seq] = true
				top = max(top, ev.Emitter.Seq)
			}
		}
		for seq := 1; seq <= top; seq++ {
			if !seen[seq] {
				failed(fmt.Sprintf("audit sinks: %s: no event %d of %d", name, seq, top))
				return
			}
		}
	}
	gapless("http.jsonl", read("http.jsonl"), func(l string) string { return l })
	gapless("s3", s3(), func(l string) string { return l })
	gapless("syslog.log", read("syslog.log"), func(l string) string {
		// <PRI>1 TIME HOST APP - MSGID - <OCSF event>
		f := strings.SplitN(l, " ", 8)
		if len(f) != 8 || !strings.HasPrefix(f[0], "<") || !strings.HasSuffix(f[0], ">1") || f[2] != instance || f[3] != "kigumi" {
			return ""
		}
		var o struct {
			ClassUID int `json:"class_uid"`
			TypeUID  int `json:"type_uid"`
			Unmapped struct {
				Kigumi json.RawMessage `json:"kigumi"`
			} `json:"unmapped"`
		}
		if json.Unmarshal([]byte(f[7]), &o) != nil || o.ClassUID == 0 || o.TypeUID/100 != o.ClassUID {
			return ""
		}
		return string(o.Unmapped.Kigumi)
	})
	locks, _ := filepath.Glob(filepath.Join(store, "s3", "kigumi-audit", instance, "*", "*", "*", "*.jsonl.lock"))
	objs, _ := filepath.Glob(filepath.Join(store, "s3", "kigumi-audit", instance, "*", "*", "*", "*.jsonl"))
	if len(locks) == 0 || len(locks) != len(objs) {
		failed(fmt.Sprintf("audit sinks: %d S3 objects, %d locked", len(objs), len(locks)))
	}
	for _, l := range locks {
		if b, _ := os.ReadFile(l); !strings.HasPrefix(string(b), "COMPLIANCE until ") {
			failed(fmt.Sprintf("audit sinks: %s: %q", l, b))
		}
	}
	keys, _ := filepath.Glob("../data/audit/keys/*.pem")
	for _, k := range keys {
		want, _ := os.ReadFile(k)
		got, err := os.ReadFile(filepath.Join(store, "s3", "kigumi-audit", instance, "keys", filepath.Base(k)))
		if err != nil || !bytes.Equal(got, want) {
			failed("audit sinks: checkpoint key " + filepath.Base(k) + " not kept in S3 as core has it")
		}
	}
	// Parquet by class and day: each object Parquet, the seqs of their
	// batches covering the log from the first event to the restart.
	lake := filepath.Join(store, "s3", "kigumi-lake")
	parquetName := regexp.MustCompile(`^(authentication|account_change|api_activity)/eventDay=\d{8}/` + regexp.QuoteMeta(instance) + `-(\d{20})-(\d{20})\.parquet$`)
	covered := func() (int, string) {
		seqs := map[int]bool{}
		objs, _ := filepath.Glob(filepath.Join(lake, "*", "*", "*.parquet"))
		for _, o := range objs {
			rel, _ := filepath.Rel(lake, o)
			m := parquetName.FindStringSubmatch(filepath.ToSlash(rel))
			if m == nil {
				return 0, "an object named " + rel
			}
			if b, _ := os.ReadFile(o); len(b) < 8 || string(b[:4]) != "PAR1" || string(b[len(b)-4:]) != "PAR1" {
				return 0, rel + " is not Parquet"
			}
			first, _ := strconv.Atoi(m[2])
			last, _ := strconv.Atoi(m[3])
			for s := first; s <= last; s++ {
				seqs[s] = true
			}
		}
		n := 0
		for seqs[n+1] {
			n++
		}
		return n, ""
	}
	deadline = time.Now().Add(20 * time.Second)
	for n, problem := covered(); n < restartSeq || problem != ""; n, problem = covered() {
		if problem != "" || time.Now().After(deadline) {
			failed(fmt.Sprintf("audit sinks: lake: events 1 to %d in Parquet, not to %d: %s", n, restartSeq, problem))
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	m := scrape()
	for _, sink := range []string{"audit-sink-http", "audit-sink-syslog", "audit-sink-s3", "audit-sink-lake"} {
		if !regexp.MustCompile(`kigumi_audit_sink_events_total\{[^}]*sink="` + sink + `"[^}]*\} [1-9]`).MatchString(m) {
			failed("audit sinks: no events counted for " + sink)
		}
	}
}

// auditStore checks the audit plugin: it fills from core as a sink with
// every event linked and signed in turn; alice (admins) reads all of it,
// bob only what he did and the Audit tab of what his team owns; an export
// is recorded before it is made; a bundle checks with kigumi audit verify
// and the public key core keeps; and kigumi audit query reads it.
func auditStore(alice, bob *user) {
	const api = "/api/audit"
	type item struct {
		Instance string     `json:"instance"`
		Event    auditEvent `json:"event"`
		Chain    struct {
			OK      bool   `json:"ok"`
			Problem string `json:"problem"`
		} `json:"chain"`
	}
	type page struct {
		Scope string `json:"scope"`
		Items []item `json:"items"`
	}
	var access struct{ ReadAll, Export bool }
	if alice.getJSON(api+"/access", &access); !access.ReadAll || !access.Export {
		fail(alice, http.MethodGet, api+"/access", fmt.Sprintf("alice may not read and export: %+v", access))
	}
	// The restart restartPlugin made reaches the store, as the sinks.
	var p page
	deadline := time.Now().Add(40 * time.Second)
	for alice.getJSON(api+"/events?type=core.plugin.restart&since=1h", &p); len(p.Items) == 0 && time.Now().Before(deadline); {
		time.Sleep(250 * time.Millisecond)
		alice.getJSON(api+"/events?type=core.plugin.restart&since=1h", &p)
	}
	if len(p.Items) == 0 || p.Scope != "all" {
		fail(alice, http.MethodGet, api+"/events", fmt.Sprintf("no core.plugin.restart in the store in 40s (scope %q)", p.Scope))
	}
	alice.getJSON(api+"/events?limit=500", &p)
	for _, it := range p.Items {
		if !it.Chain.OK {
			fail(alice, http.MethodGet, api+"/events", fmt.Sprintf("seq %d broken: %s", it.Event.Emitter.Seq, it.Chain.Problem))
		}
	}
	instance := ""
	if len(p.Items) > 0 {
		instance = p.Items[0].Instance
	}

	// The run startRun began: an execute, tied by its run id to what was
	// done to the run since, which the store finds by it.
	var runs, same page
	alice.getJSON(api+"/events?type=workflow.run.start&since=1h&limit=1", &runs)
	if len(runs.Items) == 0 || runs.Items[0].Event.Activity != "execute" || runs.Items[0].Event.CorrelationID == "" {
		fail(alice, http.MethodGet, api+"/events", fmt.Sprintf("no workflow.run.start with activity execute and a correlationId: %+v", runs.Items))
	} else {
		id := runs.Items[0].Event.CorrelationID
		alice.getJSON(api+"/events?since=1h&correlation="+url.QueryEscape(id), &same)
		if !slices.ContainsFunc(same.Items, func(it item) bool { return it.Event.ID == runs.Items[0].Event.ID }) {
			fail(alice, http.MethodGet, api+"/events?correlation=", "the run's start is not found by its correlationId "+id)
		}
	}

	// bob: his own, whatever he asks for; the tab of what dev owns only.
	var own page
	bob.getJSON(api+"/events?since=1h&limit=500&actor=user:default/alice", &own)
	if own.Scope != "own" || len(own.Items) != 0 {
		fail(bob, http.MethodGet, api+"/events", fmt.Sprintf("bob read alice's events: scope %q, %d", own.Scope, len(own.Items)))
	}
	bob.getJSON(api+"/events?since=1h&limit=500", &own)
	if len(own.Items) == 0 {
		fail(bob, http.MethodGet, api+"/events", "bob sees none of his own events")
	}
	for _, it := range own.Items {
		if it.Event.Actor.Sub != "user:default/bob" {
			fail(bob, http.MethodGet, api+"/events", "bob sees an event of "+it.Event.Actor.Sub)
			break
		}
	}
	var tab page
	if bob.getJSON(api+"/events?entity=component:default/receipts", &tab); tab.Scope != "entity" {
		fail(bob, http.MethodGet, api+"/events?entity=component:default/receipts", "bob cannot read the Audit tab of what dev owns")
	}
	bob.get(api+"/events?entity=workflow:default/restart-team-service", http.StatusForbidden)
	bob.get(api+"/status", http.StatusForbidden)
	bob.get(api+"/bundle?since=1h", http.StatusForbidden)
	// What he did himself he may export (GDPR's right of access), and only that.
	for _, line := range strings.Split(strings.TrimSpace(string(bob.get(api+"/export?since=1h"))), "\n") {
		var e struct{ Actor struct{ Sub string } }
		if json.Unmarshal([]byte(line), &e); e.Actor.Sub != "user:default/bob" {
			fail(bob, http.MethodGet, api+"/export", "bob's own export holds an event of "+e.Actor.Sub)
			break
		}
	}

	// A restriction (GDPR Art. 18): bob shows as a pseudonym in what
	// others read, nothing is deleted, and lifting shows him again.
	var restricted struct{ ID, Pseudonym string }
	json.Unmarshal(alice.postJSON(api+"/restrictions", map[string]string{"subject": "user:default/bob", "confirm": "user:default/bob", "reason": "smoke"}, http.StatusCreated), &restricted)
	if b := string(alice.get(api + "/events?since=1h&limit=500")); strings.Contains(b, "user:default/bob") || !strings.Contains(b, restricted.Pseudonym) {
		fail(alice, http.MethodGet, api+"/events", "bob is not hidden while restricted")
	}
	// OCSF exports are made from what the restriction leaves: bob is in
	// neither the OCSF attributes nor the event kept whole.
	if b := string(alice.get(api + "/export?format=ocsf&since=1h")); strings.Contains(b, "user:default/bob") || !strings.Contains(b, restricted.Pseudonym) || !strings.Contains(b, `"class_uid":`) {
		fail(alice, http.MethodGet, api+"/export?format=ocsf", "bob is not hidden in an OCSF export while restricted")
	}
	alice.postJSON(api+"/restrictions/"+restricted.ID+"/lift", map[string]string{"reason": "smoke done"})
	if b := string(alice.get(api + "/events?since=1h&limit=500")); !strings.Contains(b, "user:default/bob") {
		fail(alice, http.MethodGet, api+"/events", "bob is still hidden once the restriction is lifted")
	}

	// A bundle for auditors: checked with the public key core keeps.
	bundle := alice.get(api + "/bundle?since=1h")
	dir, err := os.MkdirTemp("", "smoke-audit-")
	if err != nil {
		failed("audit store: " + err.Error())
		return
	}
	defer os.RemoveAll(dir)
	if err := untar(bundle, dir); err != nil {
		fail(alice, http.MethodGet, api+"/bundle", "not a tar.gz: "+err.Error())
	} else if keys, _ := filepath.Glob("../data/audit/keys/*.pem"); len(keys) == 0 {
		failed("audit store: core keeps no public key")
	} else {
		args := []string{"audit", "verify"}
		for _, k := range keys {
			args = append(args, "--key", k)
		}
		out, err := exec.Command("../data/bin/kigumi", append(args, filepath.Join(dir, "audit", instance))...).CombinedOutput()
		if err != nil {
			fail(alice, http.MethodGet, api+"/bundle", fmt.Sprintf("kigumi audit verify: %v: %s", err, out))
		}
	}
	// The bundle was recorded before it was made.
	var exports page
	deadline = time.Now().Add(20 * time.Second)
	for alice.getJSON(api+"/events?type=audit.events.export&actor=user:default/alice&since=1h", &exports); len(exports.Items) == 0 && time.Now().Before(deadline); {
		time.Sleep(250 * time.Millisecond)
		alice.getJSON(api+"/events?type=audit.events.export&actor=user:default/alice&since=1h", &exports)
	}
	if len(exports.Items) == 0 {
		fail(alice, http.MethodGet, api+"/events", "the export is not in the audit trail")
	}

	// kigumi audit query, with a read-only token of alice's.
	var made struct {
		Token string `json:"token"`
	}
	revokeOld(alice, "smoke audit", "")
	b := alice.postJSON("/api/tokens/tokens", map[string]any{"name": "smoke audit", "expiresInDays": 1, "scopes": []string{"*:read"}}, http.StatusCreated)
	if b == nil || json.Unmarshal(b, &made) != nil || made.Token == "" {
		fail(alice, http.MethodPost, "/api/tokens/tokens", "no token made")
		return
	}
	cmd := exec.Command("../data/bin/kigumi", "audit", "query", "--server", base, "--type", "core.session.*", "--limit", "3", "--json")
	cmd.Env = append(os.Environ(), "KIGUMI_API_TOKEN="+made.Token, "KIGUMI_CONFIG_DIR="+dir)
	out, err := cmd.Output()
	if lines := strings.Split(strings.TrimSpace(string(out)), "\n"); err != nil || len(lines) != 3 || !strings.Contains(lines[0], `"type":"core.session.`) {
		failed(fmt.Sprintf("kigumi audit query: %v: %.300q", err, out))
	}
}

// exportRecords takes a backup of core's and every plugin's records while they run,
// which core then records.
func exportRecords(alice *user) {
	dir, err := os.MkdirTemp("", "kigumi-smoke")
	if err != nil {
		failed(err.Error())
		return
	}
	defer os.RemoveAll(dir)
	since := time.Now().UTC().Add(-time.Second)
	cmd := exec.Command("../data/bin/kigumi", "db", "export", "-c", "../.kigumi.smoke.yml", "-o", filepath.Join(dir, "records.zip"), "--json")
	cmd.Env = append(os.Environ(), "CATALOG_GIT_URL=unused", "KIGUMI_CONTRACT_CHECK=enforce") // which kigumi.yml reads
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	var a struct {
		Plugins []struct {
			Plugin, Engine, State, Message string
			Records                        int
		}
	}
	if err != nil || json.Unmarshal(out, &a) != nil {
		failed(fmt.Sprintf("kigumi db export: %v: %.500s %.500s", err, stderr.String(), out))
		return
	}
	engine, core := "sqlite", "file"
	if os.Getenv("KIGUMI__DATABASE__URL") != "" {
		engine, core = "postgres", "postgres"
	}
	records := map[string]int{}
	for _, p := range a.Plugins {
		want := engine
		if p.Plugin == "kigumi" { // core itself, first in the list
			want = core
		}
		if p.State != "exported" || p.Engine != want {
			failed(fmt.Sprintf("kigumi db export: %+v, want exported from %s", p, want))
		}
		records[p.Plugin] = p.Records
	}
	if len(a.Plugins) < 10 || records["auth-basic"] < 2 || records["kigumi"] < 1 {
		failed(fmt.Sprintf("kigumi db export: %d plugins, records %v", len(a.Plugins), records))
	}
	path := "/api/audit/events?type=core.database.export&from=" + url.QueryEscape(since.Format(time.RFC3339))
	var got struct{ Items []json.RawMessage }
	for deadline := time.Now().Add(40 * time.Second); len(got.Items) < len(a.Plugins) && time.Now().Before(deadline); time.Sleep(500 * time.Millisecond) {
		alice.getJSON(path, &got)
	}
	if len(got.Items) != len(a.Plugins) {
		fail(alice, http.MethodGet, path, fmt.Sprintf("%d events of the export of %d plugins", len(got.Items), len(a.Plugins)))
	}
}

// untar unpacks a tar.gz into dir.
func untar(b []byte, dir string) error {
	gz, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return err
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		name := filepath.Join(dir, filepath.FromSlash(h.Name))
		if !strings.HasPrefix(name, dir+string(filepath.Separator)) {
			return fmt.Errorf("%s is outside the bundle", h.Name)
		}
		if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
			return err
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			return err
		}
		if err := os.WriteFile(name, data, 0o600); err != nil {
			return err
		}
	}
}

type auditEvent struct {
	ID            string `json:"id"`
	Type          string `json:"type"`
	Activity      string `json:"activity"`
	CorrelationID string `json:"correlationId"`
	Hash          string `json:"hash"`
	Actor         struct {
		Sub string `json:"sub"`
	} `json:"actor"`
	Emitter struct {
		Instance string `json:"instance"`
		Seq      int    `json:"seq"`
	} `json:"emitter"`
}

// coreVersion checks who core tells its version: signed-in users, for the
// shell's sidebar, and admins on the Status page; never guests or anyone
// not signed in.
func coreVersion(alice, bob, guest, anon *user) {
	var me struct {
		Version *string `json:"version"`
	}
	var status struct{ Version string }
	if !alice.getJSON("/_kigumi/status", &status) || status.Version == "" {
		fail(alice, http.MethodGet, "/_kigumi/status", "no version")
	}
	for _, u := range []*user{alice, bob} {
		me.Version = nil
		if u.getJSON("/_kigumi/me", &me) && (me.Version == nil || *me.Version != status.Version) {
			fail(u, http.MethodGet, "/_kigumi/me", fmt.Sprintf("version %v, want %q", me.Version, status.Version))
		}
	}
	for _, u := range []*user{guest, anon} {
		me.Version = nil
		if u.getJSON("/_kigumi/me", &me) && me.Version != nil {
			fail(u, http.MethodGet, "/_kigumi/me", "told the version "+*me.Version)
		}
	}
}

// pidOf finds the pid of the demo's running binary named name. smoke.sh says
// which demo it started (SMOKE_DEMO_PID), so that another kigumi on this
// computer is never the one broken.
func pidOf(name string) int {
	demo, _ := strconv.Atoi(os.Getenv("SMOKE_DEMO_PID"))
	dirs, _ := os.ReadDir("/proc")
	for _, d := range dirs {
		pid, err := strconv.Atoi(d.Name())
		if err != nil {
			continue
		}
		if exe, err := os.Readlink("/proc/" + d.Name() + "/exe"); err == nil && filepath.Base(exe) == name && (demo == 0 || startedBy(pid, demo)) {
			return pid
		}
	}
	return 0
}

// startedBy says whether ancestor started pid, or what started it.
func startedBy(pid, ancestor int) bool {
	for pid > 1 && pid != ancestor {
		b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if err != nil {
			return false
		}
		// <pid> (<name, of any characters>) <state> <parent> ...
		f := strings.Fields(string(b[bytes.LastIndexByte(b, ')')+1:]))
		if len(f) < 2 {
			return false
		}
		pid, _ = strconv.Atoi(f[1])
	}
	return pid == ancestor
}

// chaosVictim is the plugin selfHealing breaks.
const chaosVictim = "diagram-d2"

// selfHealing breaks a plugin twice, as chaos: a crash (SIGKILL), which
// its supervisor restarts, and a hang (SIGSTOP), which core's liveness
// check sees after three polls and ends, so the supervisor restarts it
// too. Each time the plugin comes back ready, with the restart counted.
// Everyone holds core.status.read (policies/status.yaml); only alice may
// restart, so bob sees the status without the offer.
func selfHealing(alice, bob *user) {
	victim := chaosVictim
	var bobs struct{ Restart bool }
	if !bob.getJSON("/_kigumi/status", &bobs) || bobs.Restart {
		fail(bob, http.MethodGet, "/_kigumi/status", fmt.Sprintf("restart offered %v", bobs.Restart))
	}
	before, ok := statusOf(alice, victim)
	if !ok || before.Status != "ready" || before.Breaker.State != "closed" {
		fail(alice, http.MethodGet, "/_kigumi/status", fmt.Sprintf("%s: %+v before", victim, before))
		return
	}
	if runtime.GOOS != "linux" {
		return
	}
	waitFor := func(what string, cond func(pluginStatus) bool) bool {
		deadline := time.Now().Add(40 * time.Second)
		for time.Now().Before(deadline) {
			if p, ok := statusOf(alice, victim); ok && cond(p) {
				return true
			}
			time.Sleep(500 * time.Millisecond)
		}
		p, _ := statusOf(alice, victim)
		fail(alice, http.MethodGet, "/_kigumi/status", fmt.Sprintf("%s: not %s in time: %+v", victim, what, p))
		return false
	}
	pid := pidOf(victim)
	if pid == 0 {
		fail(alice, "", "", "no "+victim+" process to break")
		return
	}
	syscall.Kill(pid, syscall.SIGKILL)
	if !waitFor("restarted after a crash", func(p pluginStatus) bool {
		return p.Status == "ready" && p.Restarts == before.Restarts+1 && p.LivenessRestarts == before.LivenessRestarts
	}) {
		return
	}
	// The restart may be quicker than a poll: let core see the new
	// process ready, so a hang counts against the short liveness limit,
	// not the startup one.
	time.Sleep(3 * time.Second)
	if pid = pidOf(victim); pid == 0 {
		fail(alice, "", "", "no "+victim+" process after its restart")
		return
	}
	syscall.Kill(pid, syscall.SIGSTOP)
	waitFor("restarted after it hung", func(p pluginStatus) bool {
		return p.Status == "ready" && p.Restarts == before.Restarts+2 && p.LivenessRestarts == before.LivenessRestarts+1
	})
}

// outageVictims are the plugins outages stops together: those most others
// need.
var outageVictims = []string{"catalog", "auth-basic", "workflow-dagu", "notifications"}

// outages hangs the plugins the others need, and checks that each of those
// does meanwhile what its manifest's whenDown says, in time, that one can
// start while what it needs is away, and that all of it works again by
// itself, with only the broken ones restarted.
//
// Permissions go first and alone: nothing is shown that can't be checked.
func outages(alice, bob *user) {
	if runtime.GOOS != "linux" {
		return
	}
	const entity = "/api/_cap/catalog.v1/entities/component/default/receipts"
	const docsPage, inbox = "/docs/default/receipts-runbook/restart", "/api/_cap/inbox.v1/inbox"
	const form = "/api/workflows/workflows/default/restart-service"
	down := []int{http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout}
	probe := *bob // its own copy: no Location or request id of others
	restarts := func() map[string]int {
		var out struct{ Items []pluginStatus }
		alice.getJSON("/_kigumi/status", &out)
		n := map[string]int{}
		for _, p := range out.Items {
			n[p.Name] = p.Restarts
		}
		return n
	}
	// status is an answer's, 0 without one; nothing may take longer than
	// core gives a plugin.
	status := func(path string) int {
		start := time.Now()
		req, _ := http.NewRequest(http.MethodGet, base+path, nil)
		resp, err := probe.c.Do(req)
		if err != nil {
			fail(bob, http.MethodGet, path, err.Error())
			return 0
		}
		defer resp.Body.Close()
		io.Copy(io.Discard, resp.Body)
		if took := time.Since(start); took > 15*time.Second {
			fail(bob, http.MethodGet, path, "took "+took.String()+" during an outage")
		}
		return resp.StatusCode
	}
	// refused is a request that needs what hangs: an error, or, when core
	// held it until the plugin was back, its real answer. A quick one would
	// be made up without it, and 404 would say there is no such thing.
	refused := func(path, why string) {
		start := time.Now()
		code := status(path)
		if took := time.Since(start); !slices.Contains(down, code) && (code != http.StatusOK || took < 2*time.Second) {
			fail(bob, http.MethodGet, path, fmt.Sprintf("%d after %s while %s", code, took, why))
		}
	}
	hang := func(names ...string) bool {
		for _, name := range names {
			pid := pidOf(name)
			if pid == 0 {
				failed("outages: no " + name + " process to break")
				return false
			}
			syscall.Kill(pid, syscall.SIGSTOP)
		}
		return true
	}
	back := func(what string, paths ...string) {
		deadline := time.Now().Add(40 * time.Second)
		for _, path := range paths {
			for code := status(path); code != http.StatusOK; code = status(path) {
				if time.Now().After(deadline) {
					fail(bob, http.MethodGet, path, fmt.Sprintf("still %d 40s after %s went away", code, what))
					break
				}
				time.Sleep(300 * time.Millisecond)
			}
		}
	}

	// The restarted ones count anew, so what they counted until now is
	// checked here: docs, as itself, is refused the kinds it isn't granted.
	if !regexp.MustCompile(`(?m)^permission_rbac_plugin_decisions_total\{caller="docs",permission="catalog.entity.read",plugin="permission-rbac",result="deny"\} [1-9]`).MatchString(scrape()) {
		failed("metrics: docs was never refused an entity it isn't granted")
	}
	before := restarts()
	for _, path := range []string{entity, docsPage, inbox, form} {
		if code := status(path); code != http.StatusOK {
			fail(bob, http.MethodGet, path, fmt.Sprintf("%d before anything is broken", code))
			return
		}
	}
	if !hang("permission-rbac") {
		return
	}
	refused(entity, "permissions can't be checked")
	back("permission-rbac", entity, docsPage, inbox, form)

	// Both signed in and here: core lets a session it checked within the
	// last 30s go on while auth-basic can't be asked.
	alice.get("/_kigumi/me")
	status("/_kigumi/me")
	if !hang(outageVictims...) {
		return
	}
	together(
		func() { // docs starts while the catalog it needs is away
			alice.do(http.MethodPost, "/_kigumi/plugins/docs/restart", "", nil, http.StatusAccepted)
		},
		func() { refused(entity, "the catalog is down") },
		func() { refused(form, "the catalog is down") },
		func() { // signed in stays signed in, without the plugin that did it
			if code := status("/_kigumi/me"); code != http.StatusOK {
				fail(bob, http.MethodGet, "/_kigumi/me", fmt.Sprintf("%d while auth-basic is down", code))
			}
		},
		func() { // a page of a plugin that needs none of them
			if code := status("/diagram-d2/"); code >= 500 {
				fail(bob, http.MethodGet, "/diagram-d2/", fmt.Sprintf("%d while others are down", code))
			}
		},
	)
	back("the catalog, sign-in, the workflow engine and notifications", entity, docsPage, inbox, form)
	// The catalog counts anew since; the dashboard reads its searches.
	alice.get("/api/_cap/picker.v1@workflows/pickers/field?workflow=" + q("workflow:default/request-access") + "&field=COMPONENT&q=ledger")
	again := newUser("bob")
	again.login("bobpass1")

	want := map[string]int{"permission-rbac": 1, "docs": 1}
	for _, name := range outageVictims {
		want[name] = 1
	}
	for name, n := range restarts() {
		if n-before[name] != want[name] {
			fail(alice, http.MethodGet, "/_kigumi/status", fmt.Sprintf("outages: %s restarted %d times, want %d", name, n-before[name], want[name]))
		}
	}
}

func logout(u *user) {
	var me struct {
		Logout *string `json:"logout"`
	}
	if u.getJSON("/_kigumi/me", &me) && (me.Logout == nil || *me.Logout != "/_kigumi/logout") {
		fail(u, http.MethodGet, "/_kigumi/me", "logout is not core's")
	}
	u.do(http.MethodPost, "/_kigumi/logout", "", nil, http.StatusSeeOther)
	u.get("/_kigumi/nav", http.StatusUnauthorized)
}

func fail(u *user, method, path, msg string) {
	failed(fmt.Sprintf("%s: %s %s: %s", u.name, method, path, msg))
}

// failed adds failures; steps run together may add theirs at once.
func failed(fs ...string) {
	failuresMu.Lock()
	defer failuresMu.Unlock()
	failures = append(failures, fs...)
}

// together runs steps at the same time and waits for them all.
// deployments: the receipts component's Deployments tab is a grid of its
// instances, production first, each with the version its deploy
// Workflow's runs put there, as deployment-source-workflows reads them from
// workflow-dagu as its bound service account (deployment-source.v1);
// development is ahead of production. An instance's own tab has what is
// live and its deployments, linked to their runs; payments, deployed by
// no tool, has none, and no tab.
func deployments(alice, bob *user) {
	type src struct {
		Plugin, Title string
		Current       *struct{ Version string }
		Items         []struct {
			Version, Status string
			Run             *struct{ Engine, ID string }
		}
	}
	var grid struct {
		Rows []struct {
			Ref         string
			Environment *struct{ Tier string }
			Sources     []src
		}
	}
	const path = "/api/deployments/environments?ref=component%3Adefault%2Freceipts"
	// The deploy runs run.sh starts may still be going.
	live := func(i int) string {
		if i >= len(grid.Rows) || len(grid.Rows[i].Sources) == 0 || grid.Rows[i].Sources[0].Current == nil {
			return ""
		}
		return grid.Rows[i].Sources[0].Current.Version
	}
	for deadline := time.Now().Add(2 * time.Minute); ; time.Sleep(250 * time.Millisecond) {
		if !alice.getJSON(path, &grid) {
			return
		}
		if live(0) == "1.4.2" && live(1) == "1.5.0-rc.1" || time.Now().After(deadline) {
			break
		}
	}
	var refs []string
	for _, r := range grid.Rows {
		refs = append(refs, r.Ref)
	}
	if !slices.Equal(refs, []string{"instance:default/receipts-prod", "instance:default/receipts-dev"}) || grid.Rows[0].Environment == nil || grid.Rows[0].Environment.Tier != "production" {
		fail(alice, http.MethodGet, path, fmt.Sprintf("rows %v, want receipts-prod (production), then receipts-dev", refs))
		return
	}
	if live(0) != "1.4.2" || live(1) != "1.5.0-rc.1" || grid.Rows[0].Sources[0].Title != "Dagu" {
		fail(alice, http.MethodGet, path, fmt.Sprintf("live %q and %q, want 1.4.2 in production and 1.5.0-rc.1 in development", live(0), live(1)))
	}
	var tab struct{ Sources []src }
	p := "/api/deployments/deployments?ref=instance%3Adefault%2Freceipts-dev"
	if bob.getJSON(p, &tab) {
		if len(tab.Sources) != 1 || tab.Sources[0].Plugin != "deployment-source-workflows" || len(tab.Sources[0].Items) == 0 ||
			tab.Sources[0].Items[0].Run == nil || tab.Sources[0].Items[0].Run.Engine != "workflow-dagu" || !strings.HasPrefix(tab.Sources[0].Items[0].Run.ID, "receipts-deploy-dev~") {
			fail(bob, http.MethodGet, p, fmt.Sprintf("sources %+v, want deployment-source-workflows with workflow-dagu's receipts-deploy-dev runs", tab.Sources))
		}
	}
	// A deploy started now shows at once: the answer kept for everyone is
	// dropped when workflow-dagu publishes workflow.run.changed.v1, well
	// before the 15s an answer is kept while changes cannot be heard.
	// The version development already has, so what is live stays as the
	// steps after, and the runs before, expect.
	newest := func() string {
		if len(tab.Sources) != 1 || len(tab.Sources[0].Items) == 0 || tab.Sources[0].Items[0].Run == nil {
			return ""
		}
		return tab.Sources[0].Items[0].Run.ID
	}
	if alice.getJSON(p, &tab) {
		before := newest()
		alice.postJSON("/api/workflows/workflows/default/receipts-deploy-dev/runs", map[string]any{"id": runID(), "entity": "instance:default/receipts-dev",
			"values": map[string]string{"VERSION": "1.5.0-rc.1"}}, http.StatusCreated)
		shown := false
		for deadline := time.Now().Add(10 * time.Second); !shown && time.Now().Before(deadline); time.Sleep(250 * time.Millisecond) {
			shown = alice.getJSON(p, &tab) && newest() != "" && newest() != before
		}
		if !shown {
			fail(alice, http.MethodGet, p, "a deploy started in kigumi is not among receipts-dev's deployments within 10s: the kept answer was not dropped on workflow.run.changed.v1")
		}
		// The tabs showing it were told, the instance's and its
		// component's grid, so an open one asks again.
		for _, subject := range []string{"instance:default/receipts-dev", "component:default/receipts"} {
			path := "/_kigumi/events?all=true&types=deployment-source.deployment.changed.v1&subject=" + url.QueryEscape(subject) + "&limit=50"
			var out struct{ Items []struct{ Source string } }
			told := false
			for deadline := time.Now().Add(5 * time.Second); !told && time.Now().Before(deadline); time.Sleep(250 * time.Millisecond) {
				told = alice.getJSON(path, &out) && slices.ContainsFunc(out.Items, func(e struct{ Source string }) bool { return e.Source == "deployment-source-workflows" })
			}
			if !told {
				fail(alice, http.MethodGet, path, "no deployment-source.deployment.changed.v1 from deployment-source-workflows for "+subject+" after a deploy")
			}
		}
	}
	p = "/api/deployments/deployments?ref=instance%3Adefault%2Fpayments-prod"
	if alice.getJSON(p, &tab) && len(tab.Sources) != 0 {
		fail(alice, http.MethodGet, p, fmt.Sprintf("sources %+v, want none: no tool deploys payments", tab.Sources))
	}
	// The catalog loads the tab's module without a session.
	newUser("anonymous").get("/deployments/assets/tab.js")
	// The catalog shows the tab where the plugin says there is something.
	for page, want := range map[string]bool{"/catalog/instance/default/receipts-prod": true, "/catalog/component/default/receipts": true, "/catalog/instance/default/payments-prod": false} {
		b := alice.get(page)
		if b != nil && strings.Contains(string(b), "/-/deployments/deployments") != want {
			fail(alice, http.MethodGet, page, fmt.Sprintf("Deployments tab shown %v, want %v", !want, want))
		}
		// A deployment links to its run on the Runs tab, which is there.
		if b != nil && want && !strings.Contains(string(b), "/-/workflows/runs") {
			fail(alice, http.MethodGet, page, "no Runs tab, where a deployment's run is shown")
		}
	}
}

func together(steps ...func()) {
	var wg sync.WaitGroup
	for _, step := range steps {
		wg.Go(step)
	}
	wg.Wait()
}

func q(s string) string { return url.QueryEscape(s) }

func anonymous(u *user) {
	u.get("/_kigumi/health")
	u.get("/_kigumi/me") // with the ways to sign in
	u.get("/_kigumi/permissions", http.StatusUnauthorized)
	u.get("/_kigumi/providers/catalog.v1", http.StatusUnauthorized)
	u.get("/_kigumi/nav", http.StatusUnauthorized)
	u.get("/api/_cap/catalog.v1/entities", http.StatusUnauthorized)
	u.get("/api/workflows/workflows", http.StatusUnauthorized)
	u.get("/api/docs/docs", http.StatusUnauthorized)
	u.get("/home/login")
	u.get("/auth/login", http.StatusSeeOther) // sent to core to start the sign-in
	u.get("/catalog/", http.StatusFound)
	// auth-oidc signs in through core too: on to its page, then to Dex.
	u.get("/_kigumi/login?provider=auth-oidc&next=/home/", http.StatusFound)
	if loc, err := url.Parse(u.location); err != nil || loc.Path != "/oidc/login" || loc.Query().Get("login") == "" {
		fail(u, http.MethodGet, "/_kigumi/login?provider=auth-oidc", "not sent to the sign-in page: "+u.location)
	} else {
		u.get(u.location, http.StatusFound)
		if !strings.HasPrefix(u.location, "http://127.0.0.1:5556/dex/auth?") {
			fail(u, http.MethodGet, "/oidc/login", "not sent to Dex: "+u.location)
		}
	}
	u.get("/oidc/backchannel-logout", http.StatusMethodNotAllowed)
	u.do(http.MethodPost, "/oidc/backchannel-logout", "application/x-www-form-urlencoded", strings.NewReader("logout_token=forged"), http.StatusBadRequest)
	form := url.Values{"username": {"alice"}, "password": {"wrong"}, "login": {u.startLogin()}}
	u.do(http.MethodPost, "/auth/login", "application/x-www-form-urlencoded", strings.NewReader(form.Encode()), http.StatusUnauthorized)
	u.get("/_kigumi/login/complete?ticket=forged", http.StatusBadRequest)
}

type entity struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Metadata   struct {
		Namespace string `json:"namespace"`
		Name      string `json:"name"`
	} `json:"metadata"`
}

// ref is the entity's full ref: a kind that is not built in is named with
// its group, the apiVersion's.
func (e entity) ref() string {
	kind := strings.ToLower(e.Kind)
	if group, _, _ := strings.Cut(e.APIVersion, "/"); group != "kigumi" && group != "backstage.io" {
		kind += "." + group
	}
	return kind + ":" + e.Metadata.Namespace + "/" + e.Metadata.Name
}

func (e entity) path() string {
	return strings.ToLower(e.Kind) + "/" + e.Metadata.Namespace + "/" + e.Metadata.Name
}

// browse visits what a signed-in user can: core's own endpoints and API
// documents, the catalog and each entity's page and tabs, the workflows and
// their forms, API summaries and Dagu runs. admin is alice, who may also see
// the Permissions page.
func browse(u *user, admin bool) {
	u.get("/_kigumi/me")
	u.get("/_kigumi/nav")
	u.get("/_kigumi/ui/kit.css")
	var apis struct {
		Items []struct {
			Spec string `json:"spec"`
		} `json:"items"`
	}
	if u.getJSON("/_kigumi/apis", &apis) {
		for _, a := range apis.Items {
			u.get(a.Spec)
		}
	}

	for _, p := range []string{"/home/", "/catalog/", "/catalog/problems", "/workflows/", "/api-docs/", "/docs/"} {
		u.get(p)
	}
	if admin {
		u.get("/permissions/")
		u.get("/api/permissions/policies")
	} else {
		u.get("/permissions/", http.StatusForbidden)
		u.get("/api/permissions/policies", http.StatusForbidden)
	}

	var list struct {
		Items []entity `json:"items"`
	}
	u.get("/api/_cap/catalog.v1/problems")
	u.get("/api/_cap/catalog.v1/entities?limit=2&kind=component")
	if !u.getJSON("/api/_cap/catalog.v1/entities?limit=500", &list) {
		return
	}
	for _, e := range list.Items {
		u.get("/api/_cap/catalog.v1/entities/" + e.path())
		u.get("/catalog/" + e.path())
		u.get("/catalog/" + e.path() + "/relations")
		switch e.Kind {
		case "API": // ledger-api has no definition
			u.get("/api/catalog-api-docs/summary?ref="+q(e.ref()), http.StatusOK, http.StatusUnprocessableEntity)
			u.get("/api/catalog-api-docs/definition?ref="+q(e.ref()), http.StatusOK, http.StatusUnprocessableEntity)
		case "System":
			u.get("/api/catalog-api-docs/apis?ref=" + q(e.ref()))
		case "Component":
			u.get("/api/catalog-api-docs/summary?ref="+q(e.ref()), http.StatusUnprocessableEntity)
			u.get("/api/catalog-api-docs/apis?ref=" + q(e.ref()))
			runs(u, e.ref())
			u.get("/api/workflows/workflows?entity="+q(e.ref()), http.StatusOK, http.StatusNotFound)
			u.get("/api/docs/docs?entity=" + q(e.ref()))
		}
	}
	u.get("/api/_cap/catalog.v1/entities/component/default/nope", http.StatusNotFound)
	u.get("/catalog/component/default/nope", http.StatusNotFound)

	// The git source has an editUrl; the directory source has none.
	const edit = `href="https://git.example.com/acme/catalog/edit/main/docs.yaml"`
	if p := "/catalog/documentation/default/receipts-runbook"; !strings.Contains(string(u.get(p)), edit) {
		fail(u, "GET", p, "no Edit link to the git source's file")
	}
	// A doc's own pages are its Pages tab; Docs is for what docs document.
	if p := "/catalog/documentation/default/receipts-runbook"; !strings.Contains(string(u.get(p)), "/-/docs/pages") || strings.Contains(string(u.get(p)), "/-/docs/docs") {
		fail(u, "GET", p, "want the Pages tab and no Docs tab on a Documentation entity")
	}
	if p := "/catalog/component/default/receipts"; !strings.Contains(string(u.get(p)), "/-/docs/docs") {
		fail(u, "GET", p, "no Docs tab on a documented component")
	}
	// Tabs with nothing for the entity are left out (entityPage.empty),
	// except Workflows, which the demo always shows.
	for p, tabs := range map[string]map[string]bool{
		"/catalog/component/default/payments": {"/-/catalog-api-docs/apis": true, "/-/workflows/workflows": true, "/-/docs/docs": false},
		"/catalog/component/default/receipts": {"/-/catalog-api-docs/apis": false, "/-/workflows/workflows": true, "/-/docs/docs": true},
		"/catalog/system/default/billing":     {"/-/catalog-api-docs/apis": true},
		"/catalog/api/default/payments-api":   {"/-/catalog-api-docs/definition": true},
	} {
		page := string(u.get(p))
		for tab, want := range tabs {
			if strings.Contains(page, tab) != want {
				fail(u, "GET", p, fmt.Sprintf("tab %s shown: %v, want %v", tab, !want, want))
			}
		}
	}
	if p := "/catalog/component/default/payments"; strings.Contains(string(u.get(p)), "i-edit") {
		fail(u, "GET", p, "an Edit link on an entity whose source has no editUrl")
	}

	var wfs struct {
		Items []struct {
			Namespace string `json:"namespace"`
			Name      string `json:"name"`
		} `json:"items"`
	}
	if u.getJSON("/api/workflows/workflows", &wfs) {
		for _, w := range wfs.Items {
			u.get("/api/workflows/workflows/" + w.Namespace + "/" + w.Name)
			u.get("/workflows/" + w.Namespace + "/" + w.Name)
		}
	}
	u.get("/api/workflows/workflows/default/restart-service?entity=" + q("instance:default/receipts-dev"))
	// An entity field's picker (picker.v1, as the browser reaches it): the
	// catalog's Environments, which everyone may read (metadata.access). The
	// field requires workflows.field.use, which admins hold on every one and
	// developers on all but production, so bob is offered production
	// disabled, and alice nothing disabled. The field picker's lookup says
	// the same of a value the form kept. The target is the service the form
	// is for, which the check is told of.
	const field = "/api/_cap/picker.v1@workflows/pickers/field"
	fieldQuery := func(name string) string {
		return "?workflow=" + q("workflow:default/restart-service") + "&field=" + name
	}
	type offered struct {
		Items []struct {
			Value    string `json:"value"`
			Missing  bool   `json:"missing"`
			Disabled string `json:"disabled"`
		} `json:"items"`
	}
	const prod, dev = "environment:kigumi-system/prod", "environment:kigumi-system/dev"
	// disabledOf is what the picker says of each Environment: whether it is
	// listed or named, and its disabled text.
	disabledOf := func(o offered) map[string]string {
		out := map[string]string{}
		for _, it := range o.Items {
			if !it.Missing {
				out[it.Value] = it.Disabled
			}
		}
		return out
	}
	target := "&target=" + q("instance:default/receipts-dev")
	var picked, named offered
	if u.getJSON(field+fieldQuery("ENVIRONMENT")+target+"&limit=50&q=", &picked) {
		got := disabledOf(picked)
		_, hasProd := got[prod]
		_, hasDev := got[dev]
		if !hasProd || !hasDev || got[dev] != "" || (got[prod] != "") != !admin {
			fail(u, http.MethodGet, field, fmt.Sprintf("the Environments are offered as %v, want production disabled for developers only and development never", got))
		}
	}
	if u.getJSON(field+"/values"+fieldQuery("ENVIRONMENT")+target+"&value="+q(prod)+"&value="+q(dev), &named) {
		got := disabledOf(named)
		_, hasProd := got[prod]
		_, hasDev := got[dev]
		if len(named.Items) != 2 || !hasProd || !hasDev || got[dev] != "" || (got[prod] != "") != !admin {
			fail(u, http.MethodGet, field+"/values", fmt.Sprintf("the Environments are named as %v, want production disabled for developers only and development never", got))
		}
	}
	// A field without requires disables nothing, for anyone.
	var team offered
	if u.getJSON(field+fieldQuery("NOTIFY")+"&limit=50&q=", &team) {
		for _, it := range team.Items {
			if it.Disabled != "" {
				fail(u, http.MethodGet, field, it.Value+" of a field with no requires is disabled")
			}
		}
	}
	// SERVICE is an entity field too: the instances of services, so where a
	// service runs, by the type each takes from its component, and no
	// database's.
	var services offered
	if u.getJSON(field+fieldQuery("SERVICE")+"&limit=50&q=", &services) {
		if len(services.Items) == 0 {
			fail(u, http.MethodGet, field, "SERVICE offers no services")
		}
		for _, it := range services.Items {
			if !strings.HasPrefix(it.Value, "instance:") || strings.Contains(it.Value, "-db-") {
				fail(u, http.MethodGet, field, "SERVICE offers "+it.Value+", which is not an instance of a component")
			}
		}
	}
	dependentFields(u, admin)
	u.get(field+"?workflow="+q("workflow:default/nope")+"&field=ENVIRONMENT", http.StatusNotFound)
	// The endpoint the form used before the picker is gone.
	u.get("/api/workflows/workflows/default/restart-service/fields/ENVIRONMENT/options", http.StatusNotFound)
	u.get("/api/workflows/workflows/default/nope", http.StatusNotFound)
	u.get("/api/workflows/workflows?entity=bad", http.StatusBadRequest)

	docs(u)

	u.get("/api/workflows/runs", http.StatusBadRequest)
	u.get("/api/workflows/runs?entity=bad", http.StatusBadRequest)
	u.get("/api/workflows/runs?entity="+q("component:default/nope"), http.StatusOK) // no engine has runs of it
	u.get("/api/workflows/runs/nope/x~y?entity="+q("component:default/receipts"), http.StatusNotFound)
	u.get("/api/workflows/runs/"+engine+"/bad%20id?entity="+q("component:default/receipts"), http.StatusBadRequest)
	u.get("/api/catalog-api-docs/summary?ref=" + q("api:default/payments-api"))
	u.get("/api/catalog-api-docs/summary?ref="+q("api:default/nope"), http.StatusNotFound)
}

// dependentFields checks restart-team-service, whose SERVICE field takes only
// the components its TEAM owns (spec.fields.SERVICE.where): the field picker
// offers nothing, with a notice, until a team is given, then only that team's
// components; lookup names a component of another team, which admins may
// read, disabled as not offered; and starting
// the workflow with one is refused for the field. As the picker and the
// engine fill the same where in, they cannot disagree. The Workflow is owned
// by admins, and for them only: to anyone else it does not exist.
func dependentFields(u *user, admin bool) {
	const (
		field = "/api/_cap/picker.v1@workflows/pickers/field"
		dev   = "group:default/dev"
		other = "component:default/ledger" // owned by admins, not dev
	)
	base := "?workflow=" + q("workflow:default/restart-team-service") + "&field=SERVICE"
	if !admin {
		u.get("/api/workflows/workflows/default/restart-team-service", http.StatusNotFound)
		u.get(field+base+"&values="+q("TEAM="+dev), http.StatusNotFound)
		u.postJSON("/api/workflows/workflows/default/restart-team-service/runs",
			map[string]any{"id": runID(), "values": map[string]string{"TEAM": dev, "SERVICE": "component:default/payments"}}, http.StatusNotFound)
		return
	}
	type offered struct {
		Items []struct {
			Value    string `json:"value"`
			Missing  bool   `json:"missing"`
			Disabled string `json:"disabled"`
			Href     string `json:"href"`
			Detail   []struct {
				Label string `json:"label"`
				Value string `json:"value"`
			} `json:"detail"`
		} `json:"items"`
		Notice string `json:"notice"`
	}
	// Until a team is given nothing is offered, and the notice says why.
	var none offered
	if u.getJSON(field+base+"&limit=50&values="+q("TEAM="), &none) && (len(none.Items) != 0 || none.Notice == "") {
		fail(u, http.MethodGet, field, fmt.Sprintf("with no team, SERVICE offers %d components and the notice %q, want none and a notice", len(none.Items), none.Notice))
	}
	// With a team, only what it owns.
	var mine offered
	if u.getJSON(field+base+"&limit=50&values="+q("TEAM="+dev), &mine) {
		if len(mine.Items) == 0 || mine.Notice != "" {
			fail(u, http.MethodGet, field, fmt.Sprintf("with the team %s, SERVICE offers %d components and the notice %q, want some and no notice", dev, len(mine.Items), mine.Notice))
		}
		for _, it := range mine.Items {
			owner := ""
			for _, d := range it.Detail {
				if d.Label == "Owner" {
					owner = d.Value
				}
			}
			// The row is the catalog's: the owner named as the user sees it,
			// the dev group's title, and the entity's page.
			if owner != "Dev" || !strings.HasPrefix(it.Href, "/catalog/instance/") || strings.Contains(it.Value, "-db-") {
				fail(u, http.MethodGet, field, fmt.Sprintf("with the team %s, SERVICE offers %s, owned by %q, page %q", dev, it.Value, owner, it.Href))
			}
		}
	}
	// A component of another team is not named, as it is not offered.
	var named offered
	if u.getJSON(field+"/values"+base+"&values="+q("TEAM="+dev)+"&value="+q(other), &named) && (len(named.Items) != 1 || named.Items[0].Missing || named.Items[0].Disabled != "Not offered here") { // sdk/go/picker.NotOffered
		fail(u, http.MethodGet, field+"/values", fmt.Sprintf("%s, owned by another team, is named for the team %s: %+v", other, dev, named.Items))
	}
	// A bad pair of values is the caller's mistake.
	u.get(field+base+"&values=TEAM", http.StatusBadRequest)
	// ENVIRONMENT reads the service chosen, one hop: only the Environment it
	// runs in, and nothing, with a notice, until a service is chosen.
	envs := "?workflow=" + q("workflow:default/restart-team-service") + "&field=ENVIRONMENT&limit=50"
	var env offered
	if u.getJSON(field+envs+"&values="+q("SERVICE=instance:default/receipts-dev"), &env) &&
		(len(env.Items) != 1 || env.Items[0].Value != "environment:kigumi-system/dev" || env.Notice != "") {
		fail(u, http.MethodGet, field, fmt.Sprintf("for receipts-dev, ENVIRONMENT offers %+v and the notice %q, want only its development Environment", env.Items, env.Notice))
	}
	var noEnv offered
	if u.getJSON(field+envs, &noEnv) && (len(noEnv.Items) != 0 || noEnv.Notice == "") {
		fail(u, http.MethodGet, field, fmt.Sprintf("with no service, ENVIRONMENT offers %d and the notice %q, want none and a notice", len(noEnv.Items), noEnv.Notice))
	}
	// Starting the workflow fills the same where in: a component the team
	// does not own is refused for SERVICE, and so is one with no team.
	path := "/api/workflows/workflows/default/restart-team-service/runs"
	for _, values := range []map[string]string{{"TEAM": dev, "SERVICE": other}, {"SERVICE": "payments"}} {
		if b := u.postJSON(path, map[string]any{"id": runID(), "values": values}, http.StatusUnprocessableEntity); b != nil && !strings.Contains(string(b), `"SERVICE"`) {
			fail(u, http.MethodPost, path, fmt.Sprintf("%v is not refused for the SERVICE field: %s", values, b))
		}
	}
	// And an Environment the service does not run in is refused for ENVIRONMENT.
	wrongEnv := map[string]string{"TEAM": dev, "SERVICE": "receipts-dev", "ENVIRONMENT": "environment:kigumi-system/prod"}
	if b := u.postJSON(path, map[string]any{"id": runID(), "values": wrongEnv}, http.StatusUnprocessableEntity); b != nil && !strings.Contains(string(b), `"ENVIRONMENT"`) {
		fail(u, http.MethodPost, path, "production is not refused for receipts-dev's ENVIRONMENT: "+string(b))
	}
}

// pickers checks the catalog's entity picker (picker.v1, as the browser
// reaches it) and the named pickers pages ask for by role. Only admins page
// through it, since they read enough of the closed catalog to have a second
// page; and the admins group, which only admins may read, is named to them and
// is missing to everyone else, as one that does not exist.
func pickers(u *user, admin bool) {
	const entity = "/api/_cap/picker.v1@catalog/pickers/entity"
	type item struct {
		Value   string `json:"value"`
		Label   string `json:"label"`
		Missing bool   `json:"missing"`
	}
	type answer struct {
		Items      []item `json:"items"`
		NextCursor string `json:"nextCursor"`
	}

	var named struct {
		Items []struct {
			Name   string              `json:"name"`
			Source string              `json:"source"`
			Params map[string][]string `json:"params"`
		} `json:"items"`
	}
	if u.getJSON("/_kigumi/pickers", &named) {
		for name, kind := range map[string]string{"user": "User", "group": "Group", "serviceaccount": "ServiceAccount"} {
			i := slices.IndexFunc(named.Items, func(p struct {
				Name   string              `json:"name"`
				Source string              `json:"source"`
				Params map[string][]string `json:"params"`
			}) bool {
				return p.Name == name
			})
			if i < 0 {
				fail(u, http.MethodGet, "/_kigumi/pickers", "no named picker "+name)
			} else if p := named.Items[i]; p.Source != "catalog/entity" || !slices.Equal(p.Params["kind"], []string{kind}) {
				fail(u, http.MethodGet, "/_kigumi/pickers", fmt.Sprintf("named picker %s is %s %v", name, p.Source, p.Params))
			}
		}
	}

	if admin {
		var first, second answer
		if u.getJSON(entity+"?limit=1", &first) {
			switch {
			case len(first.Items) != 1 || first.NextCursor == "":
				fail(u, http.MethodGet, entity, fmt.Sprintf("limit=1 gave %d items and nextCursor %q, want 1 and a cursor", len(first.Items), first.NextCursor))
			case u.getJSON(entity+"?limit=1&cursor="+q(first.NextCursor), &second):
				if len(second.Items) != 1 || second.Items[0].Value == first.Items[0].Value {
					fail(u, http.MethodGet, entity, fmt.Sprintf("the cursor's page is %v after %v, want another entity", second.Items, first.Items))
				}
				// A cursor is for the search that gave it.
				u.get(entity+"?limit=1&q=receipts&cursor="+q(first.NextCursor), http.StatusBadRequest)
			}
		}
	}

	// Asked of the admins group alone, so that a closed catalog is the only
	// thing that tells admins from the others: the starter policies keep the
	// admins group to admins. The Environments, shared with everyone, are
	// named to both.
	const admins, shared, gone = "group:default/admins", "environment:kigumi-system/dev", "group:default/no-such-group"
	var got answer
	if u.getJSON(entity+"/values?value="+q(admins)+"&value="+q(gone)+"&value="+q(shared), &got) {
		switch {
		case len(got.Items) != 3:
			fail(u, http.MethodGet, entity+"/values", fmt.Sprintf("%d items for 3 values", len(got.Items)))
		case got.Items[0].Value != admins || got.Items[0].Missing == admin || admin && got.Items[0].Label == "":
			fail(u, http.MethodGet, entity+"/values", fmt.Sprintf("%s is %+v", admins, got.Items[0]))
		case got.Items[1].Value != gone || !got.Items[1].Missing:
			fail(u, http.MethodGet, entity+"/values", fmt.Sprintf("%s is %+v, want missing", gone, got.Items[1]))
		case got.Items[2].Value != shared || got.Items[2].Missing || got.Items[2].Label == "":
			fail(u, http.MethodGet, entity+"/values", fmt.Sprintf("%s is %+v, want it named to everyone", shared, got.Items[2]))
		}
	}
	u.get(entity+"/values", http.StatusBadRequest)
	u.get("/api/_cap/picker.v1@catalog/pickers/nope", http.StatusNotFound)
}

// docs reads every doc's home page, the receipts runbook's other pages, its
// diagram and problems, and the Docs tab of receipts.
func docs(u *user) {
	var list struct {
		Items []struct {
			Namespace string `json:"namespace"`
			Name      string `json:"name"`
			Href      string `json:"href"`
		} `json:"items"`
	}
	if u.getJSON("/api/docs/docs", &list) {
		for _, d := range list.Items {
			u.get(d.Href)
			u.get("/api/docs/docs/" + d.Namespace + "/" + d.Name + "/page?path=")
		}
		if len(list.Items) < 4 {
			fail(u, http.MethodGet, "/api/docs/docs", fmt.Sprintf("%d docs, want the demo's 4", len(list.Items)))
		}
	}
	for _, p := range []string{"restart", "database", "flow.svg", "-/problems"} {
		u.get("/docs/default/receipts-runbook/" + p)
	}
	// A D2 block is drawn by diagram-d2 (diagram.v1), in both themes; a
	// Mermaid one is left to the browser.
	page := string(u.get("/docs/default/receipts-runbook/database"))
	if m := regexp.MustCompile(`<img src="(/docs/-/diagrams/[0-9a-f]{32}\.svg)"`).FindStringSubmatch(page); m == nil {
		fail(u, http.MethodGet, "/docs/default/receipts-runbook/database", "no D2 diagram image")
	} else {
		for _, img := range []string{m[1], m[1] + "?theme=dark"} {
			if b := string(u.get(img)); !strings.Contains(b, "receipts-db") || strings.Contains(b, "Couldn't draw") {
				fail(u, http.MethodGet, img, "the diagram is not drawn: "+b[:min(len(b), 200)])
			}
		}
	}
	if !strings.Contains(string(u.get("/docs/default/receipts-runbook/restart")), `data-diagram="mermaid"`) {
		fail(u, http.MethodGet, "/docs/default/receipts-runbook/restart", "no Mermaid diagram")
	}
	u.get("/docs/default/receipts-runbook/nope", http.StatusNotFound)
	u.get("/docs/default/nope/", http.StatusNotFound)
	u.get("/docs/kigumi-system/kigumi/docs/configuration")
	u.get("/docs/default/payments-api-guide/reference/errors") // from git, over HTTP
	// Both docs sources have an editUrl: fs relative to the root, git at the
	// repository's default branch and under the mkdocs docs_dir.
	for p, want := range map[string]string{
		"/docs/default/receipts-runbook/restart":            `href="https://git.example.com/acme/handbook/edit/main/receipts/restart.md"`,
		"/docs/default/payments-api-guide/reference/errors": `href="https://git.example.com/acme/git-docs/edit/main/payments-guide/docs/reference/errors.md"`,
	} {
		if !strings.Contains(string(u.get(p)), want) {
			fail(u, http.MethodGet, p, "no Edit page link "+want)
		}
	}
	if b := u.get("/api/docs/docs?entity=" + q("documentation:default/receipts-runbook")); !strings.Contains(string(b), `"href":"/docs/default/receipts-runbook/"`) {
		fail(u, http.MethodGet, "/api/docs/docs?entity=documentation:default/receipts-runbook", "a doc's own tab does not list it")
	}
	b := u.get("/api/docs/docs?entity=" + q("component:default/receipts"))
	if !strings.Contains(string(b), "receipts-runbook") {
		fail(u, http.MethodGet, "/api/docs/docs?entity=component:default/receipts", "no receipts runbook")
	}
	// Where receipts runs, its docs are there too.
	if b := u.get("/api/docs/docs?entity=" + q("instance:default/receipts-prod")); !strings.Contains(string(b), "receipts-runbook") {
		fail(u, http.MethodGet, "/api/docs/docs?entity=instance:default/receipts-prod", "no receipts runbook on its instance")
	}
	u.get("/api/docs/docs/default/receipts-runbook/page?path=nope", http.StatusNotFound)
	if hits := searchDocs(u, "restart"); !slices.Contains(hits, "default/receipts-runbook") {
		fail(u, http.MethodGet, "/api/docs/search?q=restart", "no receipts runbook")
	}
	u.get("/docs/?q=restart")
	u.get("/docs/default/receipts-runbook/-/search?q=restart")
	u.get("/api/docs/docs?entity=bad", http.StatusBadRequest)
}

// engine is the plugin name of the workflow engine, which with a run's id
// addresses it in the workflows API.
const engine = "workflow-dagu"

type run struct {
	Engine string            `json:"engine"`
	ID     string            `json:"id"`
	Status string            `json:"status"`
	Labels map[string]string `json:"labels"`
}

// runPath is where the workflows plugin serves a run seen through ref, from
// sub, such as "/log", on.
func runPath(x run, sub, ref string) string {
	return "/api/workflows/runs/" + q(x.Engine) + "/" + q(x.ID) + sub + "?entity=" + q(ref)
}

// runs reads an entity's runs from every engine, a second page, and the
// newest run with its log, log file and first step's outputs.
func runs(u *user, ref string) {
	var page struct {
		Items      []run  `json:"items"`
		NextCursor string `json:"nextCursor"`
	}
	r := "entity=" + q(ref)
	if !u.getJSON("/api/workflows/runs?limit=2&"+r, &page) {
		return
	}
	if page.NextCursor != "" {
		u.get("/api/workflows/runs?limit=2&cursor=" + q(page.NextCursor) + "&" + r)
	}
	if len(page.Items) > 0 {
		runDetail(u, ref, page.Items[0])
	}
}

// runDetail reads a run, its logs, a step's log from a line on, its log file
// and outputs, then a run id the engine has not got and the run through an
// entity it does not belong to, which neither is found.
func runDetail(u *user, ref string, x run) {
	var d struct {
		Steps []struct {
			ID string `json:"id"`
		} `json:"steps"`
		Logs *struct {
			Run   bool `json:"run"`
			Steps bool `json:"steps"`
		} `json:"logs"`
	}
	if !u.getJSON(runPath(x, "", ref), &d) {
		return
	}
	if d.Logs != nil && d.Logs.Run {
		u.get(runPath(x, "/log", ref))
		u.get(runPath(x, "/log/file", ref))
	}
	if d.Logs != nil && d.Logs.Steps && len(d.Steps) > 0 {
		s := "&step=" + q(d.Steps[0].ID)
		u.get(runPath(x, "/log", ref) + s + "&stream=stdout&offset=1")
		u.get(runPath(x, "/log/file", ref) + s + "&stream=stderr")
		u.get(runPath(x, "/steps/"+q(d.Steps[0].ID)+"/outputs", ref))
	}
	dag, _, _ := strings.Cut(x.ID, "~")
	u.get(runPath(run{Engine: x.Engine, ID: dag + "~nope"}, "", ref), http.StatusNotFound)
	u.get(runPath(x, "", "component:default/nope"), http.StatusNotFound)
	// A run is seen only through its own entity: through another one the
	// user may read, it is not found, as a missing one is. Not one of
	// receipts': its component's runs are its instances' too.
	other := "instance:default/payments-prod"
	if ref == other {
		other = "instance:default/payments-dev"
	}
	u.get(runPath(x, "", other), http.StatusNotFound)
}

// within checks a selector's within end to end: what is inside commerce at
// any depth, through a subdomain, a system, a subsystem and a component's
// subcomponentOf, as each user sees it. bob may not read the restricted
// accounting subsystem, so what is inside it is never his to select by it;
// nor the ledger in it, which has no label of its own: the demo's policy
// hides what is within("system:accounting"), as RBAC reads the catalog's
// hierarchy.
func within(alice, bob *user) {
	const path = "/api/_cap/catalog.v1/entities/query"
	names := func(u *user, sel map[string]any) []string {
		var p struct {
			Items []struct{ Metadata struct{ Name string } }
		}
		json.Unmarshal(u.postJSON(path, map[string]any{"selector": sel, "limit": 100}), &p)
		var out []string
		for _, it := range p.Items {
			out = append(out, it.Metadata.Name)
		}
		slices.Sort(out)
		return out
	}
	commerce := map[string]any{"kinds": []string{"component"}, "within": []string{"domain:commerce"}}
	bobs, alices := names(bob, commerce), names(alice, commerce)
	if !slices.Contains(bobs, "payments-worker") || slices.Contains(bobs, "ledger") {
		fail(bob, http.MethodPost, path, fmt.Sprintf("within commerce: %v, want payments-worker, four deep, and not the ledger", bobs))
	}
	if want := slices.Sorted(slices.Values(append(slices.Clone(bobs), "ledger"))); !slices.Equal(alices, want) {
		fail(alice, http.MethodPost, path, fmt.Sprintf("within commerce: %v, want %v", alices, want))
	}
	// An instance is inside its component: hidden with it.
	if got := names(alice, map[string]any{"within": []string{"system:accounting"}}); !slices.Equal(got, []string{"ledger", "ledger-prod"}) {
		fail(alice, http.MethodPost, path, fmt.Sprintf("within accounting: %v, want the ledger and its instance", got))
	}
	instances := map[string]any{"kinds": []string{"instance"}, "within": []string{"domain:commerce"}}
	if got := names(bob, instances); !slices.Equal(got, []string{"payments-dev", "payments-prod", "receipts-db-dev", "receipts-db-prod", "receipts-dev", "receipts-prod"}) {
		fail(bob, http.MethodPost, path, fmt.Sprintf("instances within commerce: %v, want payments' and receipts', not the ledger's", got))
	}
	if got := names(bob, map[string]any{"within": []string{"system:accounting"}}); len(got) != 0 {
		fail(bob, http.MethodPost, path, fmt.Sprintf("within a system bob may not read: %v", got))
	}
}

// validationRules waits for catalog-validation's warning on a service with
// no environment: the rule is catalog code, which the catalog applies
// through entity-validator.v1, and shows with its problems.
func validationRules(u *user) {
	const path = "/api/_cap/catalog.v1/problems"
	// accounting-boundary is a boundary rule: payments depends on the
	// ledger, inside the accounting subsystem, which within tells from the
	// catalog's hierarchy.
	for _, want := range []string{
		`"plugin":"catalog-validation","rule":"validationrule.validation.kigumi:kigumi-system/services-name-environment"`,
		`"entity":"component:default/payments","field":"spec.dependsOn","plugin":"catalog-validation","rule":"validationrule.validation.kigumi:kigumi-system/accounting-boundary"`,
		`"entity":"instance:default/payments-prod","field":"spec.dependsOn","plugin":"catalog-validation","rule":"validationrule.validation.kigumi:kigumi-system/accounting-boundary"`,
	} {
		deadline := time.Now().Add(90 * time.Second)
		for !bytes.Contains(u.get(path), []byte(want)) {
			if time.Now().After(deadline) {
				fail(u, http.MethodGet, path, "no problem with "+want+" in 90 seconds")
				break
			}
			time.Sleep(250 * time.Millisecond)
		}
	}
}

// entityDefaults waits for the platform's team-label DefaultRule
// (git-catalog/defaults.yaml) to fill in receipts' team label, which its
// file leaves out, and for the catalog to say who filled it.
func entityDefaults(u *user) {
	const path = "/api/_cap/catalog.v1/entities/component/default/receipts"
	const rule = "defaultrule.defaults.kigumi:kigumi-system/team-label"
	deadline := time.Now().Add(90 * time.Second)
	type fill struct {
		Path   []string `json:"path"`
		Plugin string   `json:"plugin"`
		Rule   string   `json:"rule"`
	}
	for {
		var e struct {
			Metadata struct {
				Labels map[string]string `json:"labels"`
			} `json:"metadata"`
			Defaults []fill `json:"defaults"`
		}
		if !u.getJSON(path, &e) {
			return
		}
		filled := slices.ContainsFunc(e.Defaults, func(d fill) bool {
			return slices.Equal(d.Path, []string{"metadata", "labels", "team"}) && d.Plugin == "catalog-defaults" && d.Rule == rule
		})
		if e.Metadata.Labels["team"] == "dev" && filled {
			return
		}
		if time.Now().After(deadline) {
			fail(u, http.MethodGet, path, fmt.Sprintf("no team label filled in by %s in 90 seconds: labels %v, defaults %v", rule, e.Metadata.Labels, e.Defaults))
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// scorecards checks that people see the platform's scorecards, their page
// and a service's level, and that a change to one says how the levels of the catalog's services would change,
// with a fact the catalog offers. Nothing may be wrong with the demo's own.
func scorecards(alice, bob *user) {
	const list, check = "/api/_cap/scorecard.v1/scorecards", "/api/_cap/catalog.v1/check"
	const ready = "scorecard.scorecard.kigumi:kigumi-system/production-ready"
	for _, u := range []*user{alice, bob} {
		var got struct {
			Items []struct {
				Ref    string
				Levels []struct{ ID string }
				Checks []struct{ ID string }
			}
			Complete bool
		}
		for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(250 * time.Millisecond) {
			u.getJSON(list, &got)
			if got.Complete && len(got.Items) == 5 && got.Items[3].Ref == ready && len(got.Items[3].Levels) == 3 && len(got.Items[3].Checks) == 7 {
				break
			}
			if time.Now().After(deadline) {
				fail(u, http.MethodGet, list, fmt.Sprintf("not the demo's scorecards: %+v", got))
				return
			}
		}
	}
	// receipts has docs, deployments and runs, so every fact is known.
	const results = "/api/_cap/scorecard.v1/entities/component/default/receipts/results"
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(250 * time.Millisecond) {
		var got struct {
			Items []struct {
				Scorecard, State string
				Checks           []struct{ ID, Status string }
			}
		}
		alice.getJSON(results, &got)
		if len(got.Items) == 5 && got.Items[3].Scorecard == ready && got.Items[3].State == "rated" && len(got.Items[3].Checks) == 7 {
			status := map[string]string{}
			unknown := false
			for _, c := range got.Items[3].Checks {
				status[c.ID] = c.Status
				unknown = unknown || c.Status == "unknown"
			}
			if !unknown && status["documented"] == "pass" {
				break
			}
		}
		if time.Now().After(deadline) {
			fail(alice, http.MethodGet, results, fmt.Sprintf("not the result of receipts: %+v", got))
			return
		}
	}
	// The page counts only what each of them can read, and only an admin can
	// have it checked again.
	for u, admin := range map[*user]bool{alice: true, bob: false} {
		const page = "/api/scorecards/overview"
		var got struct {
			Scorecard struct{ Ref string }
			Entities  int
			CanCheck  bool
			Goals     []struct{ ID string }
			Standings []struct{ Entities int }
			List      struct{ Total int }
		}
		u.getJSON(page, &got)
		sum := 0
		for _, s := range got.Standings {
			sum += s.Entities
		}
		if got.Scorecard.Ref != ready || got.Entities == 0 || sum != got.Entities || got.List.Total != sum || len(got.Goals) != 2 || got.CanCheck != admin {
			fail(u, http.MethodGet, page, fmt.Sprintf("not the Scorecards page of the demo: %+v", got))
		}
	}
	if b := alice.get("/api/scorecards/export"); !bytes.HasPrefix(b, []byte("scorecard,entity,")) || !bytes.Contains(b, []byte("component:default/receipts")) {
		fail(alice, http.MethodGet, "/api/scorecards/export", "receipts is not in the CSV")
	}
	const badges = "/api/_cap/badge.v1@scorecards/badges?entity=component:default/receipts"
	if b := alice.get(badges); !bytes.Contains(b, []byte(` on Production ready`)) {
		fail(alice, http.MethodGet, badges, "no level beside receipts")
	}
	// The command line tells why.
	explainScorecard(alice, results)
	card := func(expression string) string {
		return `apiVersion: scorecard.kigumi/v1
kind: Scorecard
metadata: {name: production-ready, namespace: kigumi-system}
spec:
  owner: admins
  match: {kinds: [component], types: [service]}
  checks:
    - {id: strict, title: Strict, level: bronze, message: Nothing passes this., expression: '` + expression + `'}
    - {id: s, title: S, level: silver, message: S., expression: "true"}
    - {id: g, title: G, level: gold, message: G., expression: "true"}
`
	}
	for expression, want := range map[string]string{
		"facts.catalog.errors < 0":  "merged, this scorecard would change the level of ", // known, or nothing would be down
		"facts.catalog.errrors < 0": "no plugin offers facts.catalog.errrors, so the check is always unknown; there is facts.catalog.errors, facts.catalog.warnings",
	} {
		b := alice.postJSON(check, map[string]any{"files": []map[string]string{{"name": "scorecards.yaml", "content": card(expression)}}})
		if !strings.Contains(string(b), want) {
			fail(alice, http.MethodPost, check, fmt.Sprintf("%s: no %q in %s", expression, want, b))
		}
	}
	if b := alice.get("/api/_cap/catalog.v1/problems"); bytes.Contains(b, []byte(`"plugin":"scorecards"`)) || bytes.Contains(b, []byte("validator scorecards")) {
		fail(alice, http.MethodGet, "/api/_cap/catalog.v1/problems", "a problem with the demo's scorecard")
	}
}

// endOfLife checks that the software in receipts' images reaches its
// scorecard: production runs a Node.js that has ended, which the image's SBOM
// tells and the dates run.sh made. A change to the company's dates says how
// many services it would change.
func endOfLife(alice *user) {
	lastMonths := func() url.Values {
		now := time.Now().UTC()
		return url.Values{"from": {now.AddDate(0, -2, 0).Format(time.RFC3339)}, "to": {now.Format(time.RFC3339)}}
	}
	const results, check = "/api/_cap/scorecard.v1/entities/component/default/receipts/results", "/api/_cap/catalog.v1/check"
	for deadline := time.Now().Add(60 * time.Second); ; time.Sleep(250 * time.Millisecond) {
		var got struct {
			Items []struct {
				Scorecard, State, Level string
				Checks                  []struct {
					ID, Status string
					Facts      []struct {
						Name  string
						Value any
					}
				}
			}
		}
		alice.getJSON(results, &got)
		ended := false
		for _, i := range got.Items {
			if i.Scorecard != "scorecard.scorecard.kigumi:kigumi-system/software-support" || i.State != "rated" || i.Level != "f" || len(i.Checks) != 5 || i.Checks[1].Status != "fail" {
				continue
			}
			// Until the dates run.sh made are read, it has those of an earlier
			// day the demo ran.
			fs := i.Checks[1].Facts
			ended = len(fs) == 1 && fs[0].Name == "endOfLife.daysLeft" && fs[0].Value == -30.0
		}
		if ended {
			break
		}
		if time.Now().After(deadline) {
			fail(alice, http.MethodGet, results, fmt.Sprintf("receipts isn't 30 days out of support: %+v", got))
			return
		}
	}
	// An SBOM someone uploaded while they tried the demo would count.
	alice.do(http.MethodDelete, "/api/scan-upload/sboms?entity=component:default/payments", "", nil, http.StatusNoContent, http.StatusNotFound)
	// Others end soon, have years left, or have no software list.
	for name, level := range map[string]string{"notifications": "c", "invoices": "s", "payments": ""} {
		p := "/api/_cap/scorecard.v1/entities/component/default/" + name + "/results"
		for deadline := time.Now().Add(60 * time.Second); ; time.Sleep(250 * time.Millisecond) {
			var got struct {
				Items []struct{ Scorecard, State, Level string }
			}
			alice.getJSON(p, &got)
			if slices.ContainsFunc(got.Items, func(i struct{ Scorecard, State, Level string }) bool {
				return i.Scorecard == "scorecard.scorecard.kigumi:kigumi-system/software-support" && i.State == "rated" && i.Level == level
			}) {
				break
			}
			if time.Now().After(deadline) {
				fail(alice, http.MethodGet, p, fmt.Sprintf("software support of %s isn't %q: %+v", name, level, got))
				return
			}
		}
	}
	// A database has no image: its metrics tell its version.
	const db = "/api/end-of-life/entity?ref=resource:default/receipts-db"
	for deadline := time.Now().Add(60 * time.Second); ; time.Sleep(250 * time.Millisecond) {
		b := string(alice.get(db))
		if strings.Contains(b, `"version":"14.9"`) && strings.Contains(b, `"state":"endingSoon"`) && strings.Contains(b, `"method":"metrics"`) {
			break
		}
		if time.Now().After(deadline) {
			fail(alice, http.MethodGet, db, "no PostgreSQL 14.9 that ends soon: "+b)
			return
		}
	}
	// The page, the card, the badge and the calendar tell the same.
	const page, card = "/api/end-of-life/overview", "/api/end-of-life/entity?ref=component:default/receipts"
	for path, want := range map[string]string{
		page:                                  `"software":"nodejs"`,
		page + "?show=entities&state=ended":   `"ref":"component:default/receipts"`,
		card:                                  `"canListSoftware":true`,
		"/api/end-of-life/export?state=ended": "component:default/receipts,",
		"/api/end-of-life/teams":              `"ref":"group:default/dev"`,
		"/api/_cap/badge.v1@end-of-life/badges?entity=component:default/receipts": "Out of support",
		"/api/calendar/events?" + lastMonths().Encode():                           "Node.js 20: last day of support",
	} {
		if b := alice.get(path); !strings.Contains(string(b), want) {
			fail(alice, http.MethodGet, path, fmt.Sprintf("no %s: %s", want, b))
		}
	}
	b := alice.postJSON(check, map[string]any{"files": []map[string]string{{"name": "software-support.yaml", "content": `apiVersion: endoflife.kigumi/v1
kind: SoftwareSupport
metadata: {name: nodejs, namespace: kigumi-system}
spec:
  owner: admins
  software: nodejs
  versions: [{version: "20", supportedUntil: "2040-01-31", reason: We buy support for it.}]
`}}})
	if !strings.Contains(string(b), "merged, this would change how 1 component or resource stands: 1 from out of support to supported") {
		fail(alice, http.MethodPost, check, fmt.Sprintf("a date for Node.js 20 changes nothing: %s", b))
	}
}

// sentSBOM plays payments' CI, which sends the SBOM of a service with no
// image: with its own short-lived token, and only for what its team owns.
// Afterwards payments is as before.
func sentSBOM(alice *user) {
	const sboms, card = "/api/scan-upload/sboms", "/api/end-of-life/entity?ref=component:default/payments"
	b, err := os.ReadFile("../data/ci-request-token")
	if err != nil {
		failed("sent SBOM: no request token: " + err.Error())
		return
	}
	req, _ := http.NewRequest(http.MethodGet, "http://127.0.0.1:8093/token?audience="+url.QueryEscape(base), nil)
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(b)))
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		failed("sent SBOM: ciissuer: " + err.Error())
		return
	}
	defer r.Body.Close()
	var id struct{ Value string }
	json.NewDecoder(r.Body).Decode(&id)
	var got struct{ Token string }
	job := newUser("payments' CI job")
	if b := job.postJSON("/api/_cap/token-exchange.v1/exchange", map[string]any{"subjectToken": id.Value, "serviceAccount": "serviceaccount:default/payments-ci"}); json.Unmarshal(b, &got) != nil || got.Token == "" {
		failed("sent SBOM: no token for the job")
		return
	}
	ci := newUser("payments-ci")
	ci.bearer = got.Token
	doc := map[string]any{"bomFormat": "CycloneDX", "specVersion": "1.6", "components": []any{map[string]any{"type": "platform", "name": "node", "version": "22.11.0", "purl": "pkg:generic/node@22.11.0"}}}
	until := func(want string) {
		for deadline := time.Now().Add(60 * time.Second); ; time.Sleep(250 * time.Millisecond) {
			b := string(alice.get(card))
			if strings.Contains(b, want) {
				return
			}
			if time.Now().After(deadline) {
				fail(alice, http.MethodGet, card, "no "+want+": "+b)
				return
			}
		}
	}
	ci.postJSON(sboms+"?entity=component:default/payments", doc, http.StatusCreated)
	until(`"sentBy":"serviceaccount:default/payments-ci"`)
	// People upload one from the entity's menu, and see there who sent it.
	if b := string(alice.get("/catalog/component/default/payments")); !strings.Contains(b, "</svg>Upload scan results</button>") {
		fail(alice, http.MethodGet, "/catalog/component/default/payments", "no Upload scan results in the menu")
	}
	if b := string(alice.get(sboms + "?entity=component:default/payments")); !strings.Contains(b, `"sentBy":"serviceaccount:default/payments-ci"`) {
		fail(alice, http.MethodGet, sboms, "not who sent it: "+b)
	}
	alice.postJSON(sboms+"?entity=component:default/payments", doc, http.StatusCreated)
	until(`"sentBy":"user:default/alice"`)
	ci.postJSON(sboms+"?entity=resource:kigumi-system/none", doc, http.StatusNotFound)
	ci.postJSON(sboms+"?image=ghcr.io/other/app@sha256:"+strings.Repeat("a", 64), doc, http.StatusForbidden)
	ci.postJSON(sboms+"?entity=component:default/payments", map[string]any{"not": "an SBOM"}, http.StatusUnprocessableEntity)
	ci.get("/api/_cap/catalog.v1/entities", http.StatusForbidden) // the token's scopes are for sending only
	ci.do(http.MethodDelete, sboms+"?entity=component:default/payments", "", nil, http.StatusNoContent)
	until(`"reported":[]`)

	// The same job sends what its scanner found.
	const scans = "/api/scan-upload/scans"
	scan := map[string]any{"bomFormat": "CycloneDX", "specVersion": "1.6", "metadata": map[string]any{"tools": []any{map[string]any{"name": "smoke"}}},
		"vulnerabilities": []any{map[string]any{"id": "CVE-2026-0001", "affects": []any{map[string]any{"ref": "pkg:npm/left-pad@1.0.0"}}},
			map[string]any{"id": "CVE-2026-0002", "affects": []any{map[string]any{"ref": "pkg:npm/left-pad@1.0.0"}}}}}
	if b := string(ci.postJSON(scans+"?entity=component:default/payments&category=smoke", scan, http.StatusCreated)); !strings.Contains(b, `"findings":2`) {
		fail(ci, http.MethodPost, scans, "not two problems: "+b)
	}
	if b := string(alice.get(scans + "?entity=component:default/payments")); !strings.Contains(b, `"sentBy":"serviceaccount:default/payments-ci"`) {
		fail(alice, http.MethodGet, scans, "not who sent it: "+b)
	}
	ci.postJSON(scans+"?image=ghcr.io/other/app@sha256:"+strings.Repeat("a", 64), scan, http.StatusForbidden)
	securityProblems("open", 1)    // the security plugin reads it, and works out what it means
	securityProblems("decided", 1) // by the RiskAcceptance payments-left-pad
	securityPages(alice)
	codeQuality(alice)
	licenses(alice)
	securityTold(alice)
	ci.do(http.MethodDelete, scans+"?entity=component:default/payments&tool=smoke&category=smoke", "", nil, http.StatusNoContent)
}

// securityPages asks for what the Security page, the card, the badge and the
// calendar show, once the demo's scanner has sent its scans.
func securityPages(alice *user) {
	const page, receipts = "/api/security/overview", "component:default/receipts"
	for deadline := time.Now().Add(60 * time.Second); !bytes.Contains(alice.get("/api/security/entity?ref="+receipts), []byte("CVE-2026-90001")); time.Sleep(300 * time.Millisecond) {
		if time.Now().After(deadline) {
			fail(alice, http.MethodGet, page, "the demo's scanner has sent no scan of receipts")
			return
		}
	}
	from := time.Now().UTC().Truncate(24 * time.Hour)
	month := url.Values{"from": {from.Format(time.RFC3339)}, "to": {from.AddDate(0, 0, 30).Format(time.RFC3339)}}
	for path, want := range map[string]string{
		page:                                                    `"ref":"` + receipts + `"`,
		page + "?show=problems":                                 `"CVE-2026-90001"`,
		page + "?show=accepted":                                 `"CVE-2026-0002"`,
		page + "?show=notScanned":                               `"component:default/checkout"`,
		"/api/security/teams":                                   `"group:default/dev"`,
		"/api/security/export":                                  receipts + ",",
		"/api/security/images?format=text":                      "@sha256:",
		"/api/security/problem?id=CVE-2026-90001":               `"ref":"` + receipts + `"`,
		"/api/security/entity/problems?ref=" + receipts:         `"CVE-2026-90001"`,
		"/api/_cap/badge.v1@security/badges?entity=" + receipts: `"icon":"shield","label":"2 problems to fix now","subject":"Security","text":"Fix now"`,
		"/api/calendar/events?" + month.Encode():                `"link":"/security/?q=`,
	} {
		if b := alice.get(path); !strings.Contains(string(b), want) {
			fail(alice, http.MethodGet, path, fmt.Sprintf("no %s: %.400s", want, b))
		}
	}
	alice.get("/security/")
}

// securityTold waits until the team that owns receipts is told what to fix
// now, without the name of any problem.
func securityTold(alice *user) {
	const path = "/api/notifications/deliveries?scope=all&limit=200"
	for deadline := time.Now().Add(40 * time.Second); ; time.Sleep(500 * time.Millisecond) {
		b := string(alice.get(path))
		if strings.Contains(b, "to fix now in ") && strings.Contains(b, `/security/?level=fixNow`) {
			if strings.Contains(b, "CVE-") {
				fail(alice, http.MethodGet, path, "a notification names a problem")
			}
			return
		}
		if time.Now().After(deadline) {
			fail(alice, http.MethodGet, path, "nobody was told what to fix now, with a link to the page")
			return
		}
	}
}

// codeQuality asks for what the sonarqube plugin reads from forge, and has a
// project analyzed again, which its webhook tells at once.
func codeQuality(alice *user) {
	const receipts = "component:default/receipts"
	quality, forge := "/api/sonarqube/quality?entity="+receipts, forgeClient()
	if forge == nil {
		return
	}
	until := func(path, want string) {
		for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(200 * time.Millisecond) {
			b := alice.get(path)
			if strings.Contains(string(b), want) {
				return
			}
			if time.Now().After(deadline) {
				fail(alice, http.MethodGet, path, fmt.Sprintf("no %s: %.400s", want, b))
				return
			}
		}
	}
	analyze := func(newCoverage float64) {
		resp, err := forge.Post("https://127.0.0.1:8097/-/analysis", "application/json", strings.NewReader(fmt.Sprintf(`{"project": "dev-receipts", "newCoverage": %v}`, newCoverage)))
		if err != nil {
			failed("forge analysis: " + err.Error())
			return
		}
		defer resp.Body.Close()
		if b, _ := io.ReadAll(resp.Body); !strings.Contains(string(b), `"status":202`) {
			failed("the webhook of an analysis: " + string(b))
		}
	}
	analyze(91.5)
	until(quality, `"gate":{"passed":true`)
	analyze(61.5)
	until(quality, `"gate":{"passed":false`)
	until("/api/security/entity/problems?ref="+receipts, `internal/store/search.go`)
	until("/api/_cap/scorecard.v1/entities/component/default/receipts/results", `kigumi-system/code-quality`)
	alice.postJSON("/api/_cap/security-source.v1@sonarqube/tools/forge/hooks", map[string]any{"project": map[string]any{"key": "dev-receipts"}}, http.StatusUnauthorized)
}

// licenses asks for what the dependencytrack plugin reads from forge, of the
// versions that run, and has an SBOM uploaded, which its webhook tells at once.
func licenses(alice *user) {
	const receipts = "component:default/receipts"
	project, forge := "/api/dependencytrack/project?entity="+receipts, forgeClient()
	if forge == nil {
		return
	}
	var production struct {
		Because string
		RunsIn  []struct{ Entity string }
		Total   struct{ Violations int }
	}
	until := func(violations int) {
		for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(200 * time.Millisecond) {
			var got struct{ Versions []json.RawMessage }
			alice.getJSON(project, &got)
			for _, v := range got.Versions {
				production.RunsIn = nil
				if json.Unmarshal(v, &production) == nil && production.Because == "deployed" && len(production.RunsIn) == 1 &&
					production.RunsIn[0].Entity == "instance:default/receipts-prod" && production.Total.Violations == violations {
					return
				}
			}
			if time.Now().After(deadline) {
				fail(alice, http.MethodGet, project, fmt.Sprintf("production has no version with %d violations: %s", violations, got.Versions))
				return
			}
		}
	}
	upload := func(license string) {
		resp, err := forge.Post("https://127.0.0.1:8097/-/sbom", "application/json", strings.NewReader(fmt.Sprintf(`{"project": "dev-receipts", "version": "1.4.2", "license": %q}`, license)))
		if err != nil {
			failed("forge SBOM: " + err.Error())
			return
		}
		defer resp.Body.Close()
		if b, _ := io.ReadAll(resp.Body); !strings.Contains(string(b), `"status":202`) {
			failed("the webhook of an SBOM: " + string(b))
		}
	}
	upload("MIT")
	until(0)
	upload("AGPL-3.0-only")
	until(1)
	alice.postJSON("/api/_cap/security-source.v1@dependencytrack/tools/forge/hooks", map[string]any{"notification": map[string]any{"group": "BOM_PROCESSED"}}, http.StatusUnauthorized)
}

// securityProblems waits until the security plugin counts at least n problems
// that are open or decided.
func securityProblems(what string, n float64) {
	re := regexp.MustCompile(`(?m)^security_` + what + `_problems\{[^}]*\} ([0-9.e+]+)$`)
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(300 * time.Millisecond) {
		all := 0.0
		for _, m := range re.FindAllStringSubmatch(scrape(), -1) {
			v, _ := strconv.ParseFloat(m[1], 64)
			all += v
		}
		if all >= n {
			return
		}
		if time.Now().After(deadline) {
			failed(fmt.Sprintf("the security plugin counts %v %s problems, want at least %v", all, what, n))
			return
		}
	}
}

// silences makes a silence for bob, extends it, changes what it mutes while
// it is in force, which starts a new one, and ends that; the past ones are
// listed apart. Its topic matches nothing the demo sends.
func silences(bob *user) {
	const path = "/api/notifications/silences"
	type silence struct {
		ID, State, ReplacedBy string
		Revision              int
	}
	body := func(topic string, days int, more map[string]any) map[string]any {
		out := map[string]any{"matchers": []map[string]string{{"name": "topic", "op": "=", "value": topic}},
			"endsAt": time.Now().AddDate(0, 0, days).UTC().Format(time.RFC3339), "comment": "smoke"}
		maps.Copy(out, more)
		return out
	}
	put := func(id string, v any, want ...int) (x silence) {
		b, _ := json.Marshal(v)
		if b = bob.do(http.MethodPut, path+"/"+id, "application/json", bytes.NewReader(b), want...); b != nil {
			json.Unmarshal(b, &x)
		}
		return x
	}
	var made silence
	if b := bob.postJSON(path, body("smoke-one", 1, map[string]any{"scope": "user"}), http.StatusCreated); b == nil {
		return
	} else if err := json.Unmarshal(b, &made); err != nil {
		fail(bob, http.MethodPost, path, err.Error())
		return
	}
	if x := put(made.ID, body("smoke-one", 2, map[string]any{"revision": 0})); x.ID != made.ID || x.Revision != 1 {
		fail(bob, http.MethodPut, path, fmt.Sprintf("extended: %+v, want the same silence at revision 1", x))
	}
	put(made.ID, body("smoke-one", 3, map[string]any{"revision": 0}), http.StatusConflict) // someone else's change is not undone
	next := put(made.ID, body("smoke-two", 2, map[string]any{"revision": 1}))
	if next.ID == "" || next.ID == made.ID || next.State != "active" {
		fail(bob, http.MethodPut, path, fmt.Sprintf("other matchers: %+v, want a new silence in force", next))
		return
	}
	bob.do(http.MethodDelete, path+"/"+next.ID, "", nil)
	var past struct{ Items []silence }
	if bob.getJSON(path+"?state=expired&limit=200", &past) &&
		!slices.ContainsFunc(past.Items, func(x silence) bool { return x.ID == made.ID && x.ReplacedBy == next.ID }) {
		fail(bob, http.MethodGet, path, "the silence that was taken over is not among the past ones")
	}
}

// supportNotices checks that a team was told what it runs without support.
// They are told once, so on a demo that has run for a while it is pages back.
func supportNotices(alice *user) {
	const path = "/api/notifications/deliveries?scope=all&limit=200"
	for deadline := time.Now().Add(100 * time.Second); ; time.Sleep(500 * time.Millisecond) {
		for after := ""; ; {
			var page struct {
				Next  string
				Items []struct{ Notification struct{ Topic string } }
			}
			if !alice.getJSON(path+"&after="+q(after), &page) {
				return
			}
			for _, d := range page.Items {
				if d.Notification.Topic == "support-ended" {
					return
				}
			}
			if after = page.Next; after == "" {
				break
			}
		}
		if time.Now().After(deadline) {
			fail(alice, http.MethodGet, path, "no team was told that its software is out of support")
			return
		}
	}
}

// explainScorecard asks kigumi scorecard explain about receipts, with a
// token that may only read.
func explainScorecard(alice *user, results string) {
	dir, err := os.MkdirTemp("", "kigumi-smoke")
	if err != nil {
		failed(err.Error())
		return
	}
	defer os.RemoveAll(dir)
	var made struct {
		Token string `json:"token"`
	}
	revokeOld(alice, "smoke scorecard", "")
	b := alice.postJSON("/api/tokens/tokens", map[string]any{"name": "smoke scorecard", "expiresInDays": 1, "scopes": []string{"*:read"}}, http.StatusCreated)
	if b == nil || json.Unmarshal(b, &made) != nil || made.Token == "" {
		fail(alice, http.MethodPost, "/api/tokens/tokens", "no token made")
		return
	}
	cmd := exec.Command("../data/bin/kigumi", "scorecard", "explain", "receipts", "--server", base, "--scorecard", "production-ready", "--check", "documented")
	cmd.Env = append(os.Environ(), "KIGUMI_API_TOKEN="+made.Token, "KIGUMI_CONFIG_DIR="+dir)
	out, err := cmd.CombinedOutput()
	if err != nil || !bytes.HasPrefix(out, []byte("Production ready: ")) || !bytes.Contains(out, []byte("PASSES      Has docs (documented, for Silver)")) || !bytes.Contains(out, []byte("docs.count = ")) {
		fail(alice, http.MethodGet, results, fmt.Sprintf("kigumi scorecard explain: %v: %.500s", err, out))
	}
}

// defaultsCheck checks a change to the team-label rule, as a pipeline
// would before merging it: the check says what the rule would change of
// the team labels it fills in on the catalog's entities.
func defaultsCheck(u *user) {
	const path = "/api/_cap/catalog.v1/check"
	const rule = "defaultrule.defaults.kigumi:kigumi-system/team-label"
	changed := `apiVersion: defaults.kigumi/v1
kind: DefaultRule
metadata: {name: team-label, namespace: kigumi-system}
spec:
  owner: admins
  match: {kinds: [component, instance, resource, api]}
  set:
    metadata:
      labels:
        team: 'team-{spec.owner|name}'
`
	b := u.postJSON(path, map[string]any{"files": []map[string]string{{"name": "defaults.yaml", "content": changed}}})
	if b == nil {
		return
	}
	var got struct {
		Defaults []struct {
			Rule, Plugin, File      string
			Line, Entities, Changed int
		} `json:"defaults"`
	}
	if err := json.Unmarshal(b, &got); err != nil {
		fail(u, http.MethodPost, path, "answer: "+err.Error())
		return
	}
	for _, d := range got.Defaults {
		if d.Rule == rule && d.Plugin == "catalog-defaults" && d.File == "defaults.yaml" && d.Line == 1 && d.Entities > 0 && d.Changed == d.Entities {
			return
		}
	}
	fail(u, http.MethodPost, path, fmt.Sprintf("no team-label change in the check's defaults: %s", b))
}

// repositories checks the Repository kind: its page and who is kept in
// it, the deprecated one's warning, kigumi catalog affected with a token
// of bob's over every form of the URL, and that a secret written in an
// entity file stops it loading.
func repositories(alice, bob *user) {
	page := string(bob.get("/catalog/repository/default/acme-platform"))
	for _, want := range []string{`data-k-copy-text="https://127.0.0.1:8097/acme/platform"`, `Dev secrets</a>: <code>repos/acme-platform (token)</code>`, "<code>services/receipts</code>"} {
		if !strings.Contains(page, want) {
			fail(bob, http.MethodGet, "/catalog/repository/default/acme-platform", "no "+want)
		}
	}
	var probs struct {
		Items []struct{ Entity, Message string }
	}
	alice.getJSON("/api/_cap/catalog.v1/problems", &probs)
	if !slices.ContainsFunc(probs.Items, func(p struct{ Entity, Message string }) bool {
		return p.Entity == "component:default/invoices" && strings.Contains(p.Message, "repository:default/invoices-legacy is deprecated")
	}) {
		fail(alice, http.MethodGet, "/api/_cap/catalog.v1/problems", "no warning of the deprecated repository")
	}

	var made struct {
		Token string `json:"token"`
	}
	revokeOld(bob, "smoke affected", "")
	b := bob.postJSON("/api/tokens/tokens", map[string]any{"name": "smoke affected", "expiresInDays": 1, "scopes": []string{"*:read"}}, http.StatusCreated)
	if b == nil || json.Unmarshal(b, &made) != nil || made.Token == "" {
		fail(bob, http.MethodPost, "/api/tokens/tokens", "no token made")
		return
	}
	affected := func(args ...string) (string, int) {
		cmd := exec.Command("../data/bin/kigumi", append([]string{"catalog", "affected", "--server", base}, args...)...)
		cmd.Env = append(os.Environ(), "KIGUMI_API_TOKEN="+made.Token)
		out, err := cmd.Output()
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return string(out) + string(exit.Stderr), exit.ExitCode()
		}
		if err != nil {
			return err.Error(), -1
		}
		return string(out), 0
	}
	if out, code := affected("--repository", "git@127.0.0.1:Acme/platform.git", "--path", "services/receipts/main.go", "--path", "services/invoices/pdf.go", "--names"); code != 0 || out != "invoices\nreceipts\n" {
		failed(fmt.Sprintf("kigumi catalog affected: exit %d: %q", code, out))
	}
	if out, code := affected("--repository", "https://127.0.0.1:8097/acme/platform", "--path", "tools/lint.sh", "--fail-on-unowned"); code != 3 || !strings.Contains(out, "tools/lint.sh") {
		failed(fmt.Sprintf("kigumi catalog affected --fail-on-unowned: exit %d: %q", code, out))
	}

	// A token in a file is never loaded; the check says where, not what.
	const path = "/api/_cap/catalog.v1/check"
	token := "ghp_" + strings.Repeat("a1", 18)
	file := "apiVersion: kigumi/v1\nkind: Component\nmetadata: {name: leaky, annotations: {acme.com/token: " + token + "}}\nspec: {owner: dev}\n"
	b = alice.postJSON(path, map[string]any{"files": []map[string]string{{"name": "leaky.yaml", "content": file}}})
	if !strings.Contains(string(b), "metadata.annotations.acme.com/token holds what looks like a GitHub token") || strings.Contains(string(b), token) {
		fail(alice, http.MethodPost, path, fmt.Sprintf("the secret is not refused, or is repeated: %s", b))
	}
}

// triggers drives forge, the demo's git host and registry: a push to the
// monorepo's main branch builds the service whose folder it changed, a pull
// request gets a check on its commit, a release of receipts' image deploys
// it and a release candidate waits for an admin to approve it. The
// Repository's and the component's Pull requests tabs list forge's pull
// requests, for bob, who may read them.
func triggers(alice, bob *user) {
	forge := forgeClient()
	if forge == nil {
		return
	}
	send := func(path string, body map[string]any) map[string]any {
		b, _ := json.Marshal(body)
		resp, err := forge.Post("https://127.0.0.1:8097/-/"+path, "application/json", bytes.NewReader(b))
		if err != nil {
			failed("forge " + path + ": " + err.Error())
			return nil
		}
		defer resp.Body.Close()
		var out map[string]any
		json.NewDecoder(resp.Body).Decode(&out)
		if st, _ := out["status"].(float64); resp.StatusCode != http.StatusOK || st < 200 || st > 299 {
			failed(fmt.Sprintf("forge %s: %d, the webhook answered %v", path, resp.StatusCode, out))
			return nil
		}
		return out
	}
	type decision struct {
		Trigger, Event, Type, Ref, Sha, Entity, Environment, Result, Reason, Run, Digest, Message string
	}
	// decided waits for the Workflow's decision that ok picks.
	decided := func(workflow string, ok func(decision) bool) *decision {
		path := "/api/workflows/workflows/default/" + workflow + "/triggers/activity?limit=50"
		for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(250 * time.Millisecond) {
			var out struct{ Items []decision }
			alice.getJSON(path, &out)
			for _, d := range out.Items {
				if ok(d) {
					return &d
				}
			}
		}
		return nil
	}

	// The demo's data outlives a smoke run: what this one sends is its own.
	run := strconv.FormatInt(time.Now().Unix(), 10)
	release, candidate, title := "v9.0."+run, "v9.1."+run+"-rc.1", "Retry uploads from smoke "+run

	// A push to main that changes receipts and only a Markdown file of
	// invoices builds receipts, once, as release-bot.
	push := send("push", map[string]any{"branch": "main", "files": []string{"services/receipts/main.go", "services/invoices/README.md"}, "message": "Speed up lookups"})
	if push == nil {
		return
	}
	sha, _ := push["after"].(string)
	if d := decided("build-service", func(d decision) bool { return d.Sha == sha && d.Result == "started" }); d == nil || d.Entity != "component:default/receipts" || !strings.Contains(d.Run, "~") {
		failed(fmt.Sprintf("a push to main: build-service decided %+v, want a run of receipts", d))
	}
	// The push's decisions are written together: invoices' is there now if
	// it is at all.
	var all struct{ Items []decision }
	alice.getJSON("/api/workflows/workflows/default/build-service/triggers/activity?limit=50", &all)
	if slices.ContainsFunc(all.Items, func(d decision) bool { return d.Sha == sha && d.Entity == "component:default/invoices" }) {
		failed("a push changing only invoices' README built it")
	}

	// A deploy dev's CI tells of, by its own webhook, starts a check of the
	// service, once: the CI sending it again starts no other.
	if deploy := "smoke-" + run; ciDeploy(deploy) {
		d := decided("verify-deploy", func(d decision) bool { return d.Trigger == "after-deploy" && strings.Contains(d.Environment, run) })
		if d == nil || d.Result != "started" || d.Type != "service.deployed" || d.Entity != "component:default/receipts" || d.Run == "" {
			failed(fmt.Sprintf("a deploy from dev's CI: %+v, want a check of receipts started", d))
		}
	}

	// A pull request runs the check, which forge gets on its commit.
	pr := send("pull", map[string]any{"source": "smoke-retry-" + run, "title": title, "files": []string{"services/receipts/retry.go"}, "author": "carol"})
	if pr != nil {
		prSHA, _ := pr["sha"].(string)
		if d := decided("build-service", func(d decision) bool { return d.Sha == prSHA && d.Trigger == "check-pull-requests" }); d == nil || d.Result != "started" {
			failed(fmt.Sprintf("a pull request: %+v, want its check started", d))
		}
		// got waits for one of the commits to have the status.
		got := func(status string, shas ...any) bool {
			for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(300 * time.Millisecond) {
				resp, err := forge.Get("https://127.0.0.1:8097/-/statuses")
				if err != nil {
					continue
				}
				var sts []string
				json.NewDecoder(resp.Body).Decode(&sts)
				resp.Body.Close()
				for _, sha := range shas {
					if slices.Contains(sts, fmt.Sprintf("acme/platform@%v kigumi/build: %s", sha, status)) {
						return true
					}
				}
			}
			return false
		}
		if !got("success The run succeeded", prSHA) {
			failed("the pull request's commit got no kigumi/build success from its run")
		}
		// Pushed to again and again, the check of a commit no longer the
		// newest is stopped (concurrency: cancelPrevious).
		var shas []any
		for i := range 3 {
			if out := send("pull", map[string]any{"source": "smoke-retry-" + run, "title": title, "files": []string{fmt.Sprintf("services/receipts/retry%d.go", i)}, "author": "carol"}); out != nil {
				shas = append(shas, out["sha"])
			}
		}
		if len(shas) == 3 {
			if !got("error The run was stopped", shas[:2]...) {
				failed("a newer commit of the pull request didn't stop the older one's check")
			}
			if !got("success The run succeeded", shas[2]) {
				failed("the pull request's newest commit got no kigumi/build success")
			}
		}
	}

	// The Pull requests tabs: the Repository's, and receipts' of its folder,
	// for bob; the new pull request is there at once, its webhook having
	// cleared what scm kept.
	var prs struct {
		Items []struct {
			Number int
			Title  string
		}
	}
	p := "/api/scm/pullrequests?ref=" + q("repository:default/acme-platform") + "&path=services/receipts"
	if bob.getJSON(p, &prs) && !slices.ContainsFunc(prs.Items, func(i struct {
		Number int
		Title  string
	}) bool {
		return i.Title == title
	}) {
		fail(bob, http.MethodGet, p, fmt.Sprintf("no new pull request: %+v", prs.Items))
	}
	bob.get("/api/scm/pullrequests?ref="+q("repository:default/platform-gitops"), http.StatusNotFound)
	// Each pull request with its checks; each branch with its newest commit.
	var open struct {
		Items []struct{ Title, Checks string }
	}
	p = "/api/scm/pullrequests?ref=" + q("repository:default/acme-platform")
	if bob.getJSON(p, &open) && !slices.ContainsFunc(open.Items, func(i struct{ Title, Checks string }) bool {
		return i.Title == "Stricter lint rules" && i.Checks == "failure"
	}) {
		fail(bob, http.MethodGet, p, fmt.Sprintf("no failing checks on Stricter lint rules: %+v", open.Items))
	}
	var branches struct {
		Items []struct {
			Name, Href string
			ChangedAt  time.Time
		}
	}
	p = "/api/scm/branches?ref=" + q("repository:default/acme-platform")
	if bob.getJSON(p, &branches) && (len(branches.Items) == 0 || branches.Items[0].ChangedAt.IsZero() || branches.Items[0].Href != "https://127.0.0.1:8097/acme/platform/tree/main") {
		fail(bob, http.MethodGet, p, fmt.Sprintf("branches %+v, want main first with its commit's time and link", branches.Items))
	}
	newUser("anonymous").get("/scm/assets/tab.js")
	for page, tab := range map[string]string{"/catalog/repository/default/acme-platform": "/-/scm/pull-requests", "/catalog/component/default/receipts": "/-/scm/entity-pull-requests"} {
		if b := bob.get(page); b != nil && !strings.Contains(string(b), tab) {
			fail(bob, http.MethodGet, page, "no "+tab+" tab")
		}
	}

	// A release of receipts' image deploys it to development; a release
	// candidate waits for an admin, and bob may not approve it.
	if img := send("image", map[string]any{"repository": "acme/receipts", "tag": release}); img != nil {
		if d := decided("receipts-deploy-dev", func(d decision) bool { return d.Ref == release && d.Trigger == "deploy-release" }); d == nil || d.Result != "started" || d.Digest != img["digest"] {
			failed(fmt.Sprintf("a release of the image: %+v, want a deploy of its digest", d))
		}
	}
	tags(bob, release)
	if send("image", map[string]any{"repository": "acme/receipts", "tag": candidate}) == nil {
		return
	}
	// A release candidate starts its run, which waits at the DAG's approval
	// gate: Dagu keeps the wait, kigumi shows it and decides it there.
	d := decided("receipts-deploy-dev", func(d decision) bool { return d.Ref == candidate && d.Trigger == "deploy-candidate" })
	if d == nil || d.Result != "started" || d.Run == "" {
		failed(fmt.Sprintf("a release candidate: %+v, want its run started", d))
		return
	}
	approvals(alice, bob, d.Run, candidate)
}

// ciDeploy posts a deploy of receipts to dev's IncomingWebhook, as dev's
// CI does, twice, and once with a token that isn't the CI's; false when it
// was not taken.
func ciDeploy(id string) bool {
	secret, err := os.ReadFile("../data/event-intake-secrets/default/dev/dev-ci-hook")
	if err != nil {
		failed("dev-ci's hook secret: " + err.Error())
		return false
	}
	body, _ := json.Marshal(map[string]string{"kind": "deploy", "id": id, "service": "receipts", "env": "env-" + strings.TrimPrefix(id, "smoke-")})
	const path = "/api/_cap/cdevents.v1/hooks/default/dev-ci"
	for _, try := range []struct {
		what, token string
		want        int
	}{{"another's token", "not-the-token", http.StatusUnauthorized}, {"a deploy", strings.TrimSpace(string(secret)), http.StatusAccepted}, {"the deploy again", strings.TrimSpace(string(secret)), http.StatusOK}} {
		resp, err := http.DefaultClient.Do(mustRequest(http.MethodPost, base+path, string(body), map[string]string{"Content-Type": "application/json", "X-Ci-Token": try.token}))
		if err != nil {
			failed("POST " + path + ": " + err.Error())
			return false
		}
		resp.Body.Close()
		if resp.StatusCode != try.want {
			failed(fmt.Sprintf("POST %s, %s: %d, want %d", path, try.what, resp.StatusCode, try.want))
			return false
		}
	}
	return true
}

// tags checks the Tags and Images tabs for bob: receipts' image with the
// release just pushed (its push dropped what registry kept), its
// multi-platform 1.5.0 signed, and receipts' Helm chart.
func tags(bob *user, release string) {
	type tag struct {
		Name, Kind, Digest string
		Platforms          []string
		Signed             bool
		Chart              *struct{ Version string }
	}
	var ans struct {
		Items []tag
		Image string
	}
	p := "/api/registry/tags?ref=" + q("repository:default/receipts-image") + "&limit=100"
	if !bob.getJSON(p, &ans) {
		return
	}
	has := func(f func(tag) bool) bool { return slices.ContainsFunc(ans.Items, f) }
	switch {
	case ans.Image != "127.0.0.1:8097/acme/receipts":
		fail(bob, http.MethodGet, p, "image "+ans.Image)
	case !has(func(t tag) bool { return t.Name == release && t.Kind == "image" && t.Digest != "" }):
		fail(bob, http.MethodGet, p, fmt.Sprintf("no %s image: %+v", release, ans.Items))
	case !has(func(t tag) bool { return t.Name == "1.5.0" && t.Kind == "index" && len(t.Platforms) == 2 && t.Signed }):
		fail(bob, http.MethodGet, p, fmt.Sprintf("no signed multi-platform 1.5.0: %+v", ans.Items))
	case has(func(t tag) bool { return strings.HasSuffix(t.Name, ".sig") }):
		fail(bob, http.MethodGet, p, "a signature listed as a tag")
	}
	p = "/api/registry/tags?ref=" + q("repository:default/receipts-chart")
	if bob.getJSON(p, &ans) && !slices.ContainsFunc(ans.Items, func(t tag) bool { return t.Kind == "helm" && t.Chart != nil && t.Chart.Version == "1.0.0" }) {
		fail(bob, http.MethodGet, p, fmt.Sprintf("no Helm chart 1.0.0: %+v", ans.Items))
	}
	var images struct{ Items []struct{ Ref string } }
	p = "/api/registry/images?entity=" + q("component:default/receipts")
	if bob.getJSON(p, &images) && len(images.Items) != 2 {
		fail(bob, http.MethodGet, p, fmt.Sprintf("images %+v, want receipts' image and chart", images.Items))
	}
	newUser("anonymous").get("/registry/assets/tab.js")
	for page, tab := range map[string]string{"/catalog/repository/default/receipts-image": "/-/registry/tags", "/catalog/component/default/receipts": "/-/registry/entity-images"} {
		if b := bob.get(page); b != nil && !strings.Contains(string(b), tab) {
			fail(bob, http.MethodGet, page, "no "+tab+" tab")
		}
	}
}

// approvals checks a run waiting at Dagu's approval gate: listed with
// status=waiting and its prompt, plan and input, counted by the Runs tab's
// badge, told to the Workflow's team, and approved by bob with the ticket
// it asks for, after which it goes on in Dagu.
func approvals(alice, bob *user, runID, version string) {
	const wf = "workflow:default/receipts-deploy-dev"
	list := "/api/workflows/runs?entity=" + q(wf) + "&status=waiting"
	type wait struct {
		Step, Prompt string
		CanDecide    bool
		Inputs       []struct{ Name string }
		Review       *struct{ Name, Value string }
	}
	var w *wait
	for deadline := time.Now().Add(20 * time.Second); w == nil && time.Now().Before(deadline); time.Sleep(250 * time.Millisecond) {
		var out struct {
			Items []struct {
				ID, Status string
				Waits      []wait
			}
		}
		alice.getJSON(list, &out)
		for _, r := range out.Items {
			if r.ID == runID && r.Status == "waiting" && len(r.Waits) == 1 {
				w = &r.Waits[0]
			}
		}
	}
	if w == nil {
		fail(alice, http.MethodGet, list, "run "+runID+" isn't waiting at its approval gate")
		return
	}
	if w.Step != "review" || !strings.Contains(w.Prompt, version) || !w.CanDecide || len(w.Inputs) != 1 || w.Inputs[0].Name != "ticket" {
		fail(alice, http.MethodGet, list, fmt.Sprintf("the wait %+v, want review asking about %s for a ticket", *w, version))
	}
	// The plan to review comes with the run itself, for who may read logs.
	detail := "/api/workflows/runs/workflow-dagu/" + url.PathEscape(runID) + "?entity=" + q(wf)
	var full struct{ Waits []wait }
	if alice.getJSON(detail, &full) && (len(full.Waits) != 1 || full.Waits[0].Review == nil || !strings.Contains(full.Waits[0].Review.Value, version)) {
		fail(alice, http.MethodGet, detail, fmt.Sprintf("waits %+v, want the plan to review", full.Waits))
	}
	var badges struct {
		Items map[string]struct {
			Count int
			Tone  string
		}
	}
	path := "/api/_cap/badge.v1@workflows/badges?entity=" + q(wf)
	if alice.getJSON(path, &badges) && (badges.Items["runs"].Count < 1 || badges.Items["runs"].Tone != "warning") {
		fail(alice, http.MethodGet, path, fmt.Sprintf("Runs badge %+v, want the waiting run counted", badges.Items))
	}
	told := false
	for deadline := time.Now().Add(20 * time.Second); !told && time.Now().Before(deadline); time.Sleep(500 * time.Millisecond) {
		told = strings.Contains(string(alice.get("/api/notifications/deliveries?scope=all&limit=50")), "run-waiting")
	}
	if !told {
		failed("approvals: the Workflow's team wasn't told the run waits (run-waiting)")
	}
	decide := "/api/workflows/runs/workflow-dagu/" + url.PathEscape(runID) + "/waits/review"
	body := map[string]any{"entity": wf, "decision": "approve", "inputs": map[string]string{"ticket": "CHG-42"}, "reason": "smoke"}
	bob.postJSON(decide, map[string]any{"entity": wf, "decision": "approve"}, http.StatusBadRequest) // the ticket is asked for
	if bob.postJSON(decide, body) == nil {
		return
	}
	alice.postJSON(decide, body, http.StatusConflict) // decided: it no longer waits
	defer fourEyes(alice, bob)
	run := "/api/workflows/runs/workflow-dagu/" + url.PathEscape(runID) + "?entity=" + q(wf)
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(250 * time.Millisecond) {
		var r struct {
			Status    string
			Approvals []struct {
				Step, Decision string
				Inputs         map[string]string
			}
		}
		if alice.getJSON(run, &r) && r.Status == "succeeded" {
			// The decision as Dagu records it; who decided is the audit's.
			if len(r.Approvals) != 1 || r.Approvals[0].Step != "review" || r.Approvals[0].Decision != "approved" ||
				r.Approvals[0].Inputs["ticket"] != "CHG-42" {
				fail(alice, http.MethodGet, run, fmt.Sprintf("approvals %+v, want review approved with CHG-42", r.Approvals))
			}
			break
		}
		if time.Now().After(deadline) {
			fail(alice, http.MethodGet, run, "the approved run didn't go on to succeed")
			return
		}
	}
	// Development back on the version the demo keeps there, as the next
	// smoke's deployments check expects.
	alice.postJSON("/api/workflows/workflows/default/receipts-deploy-dev/runs", map[string]any{"id": fmt.Sprintf("smoke-%d", time.Now().UnixNano()),
		"entity": "instance:default/receipts-dev", "values": map[string]string{"VERSION": "1.5.0-rc.1"}}, http.StatusCreated)
}

// fourEyes: a run alice started and that waits for approval can't be
// approved by her (demo policy four-eyes): the page doesn't offer it, and
// deciding is refused; bob rejects it.
func fourEyes(alice, bob *user) {
	const wf = "workflow:default/receipts-deploy-dev"
	id := runID()
	if alice.postJSON("/api/workflows/workflows/default/receipts-deploy-dev/runs", map[string]any{"id": id, "entity": "instance:default/receipts-dev",
		"values": map[string]string{"VERSION": "1.5.0-rc.2", "REVIEW": "yes"}}, http.StatusCreated) == nil {
		return
	}
	run := "/api/workflows/runs/workflow-dagu/receipts-deploy-dev~" + id + "?entity=" + q(wf)
	var r struct {
		Status string
		Waits  []struct{ CanDecide bool }
	}
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(250 * time.Millisecond) {
		if alice.getJSON(run, &r) && r.Status == "waiting" && len(r.Waits) == 1 {
			break
		}
		if time.Now().After(deadline) {
			fail(alice, http.MethodGet, run, "alice's run isn't waiting for approval")
			return
		}
	}
	if r.Waits[0].CanDecide {
		fail(alice, http.MethodGet, run, "alice is offered approving her own run")
	}
	decide := "/api/workflows/runs/workflow-dagu/receipts-deploy-dev~" + id + "/waits/review"
	alice.postJSON(decide, map[string]any{"entity": wf, "decision": "approve", "inputs": map[string]string{"ticket": "CHG-1"}}, http.StatusForbidden)
	bob.postJSON(decide, map[string]any{"entity": wf, "decision": "reject", "reason": "smoke"})
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(250 * time.Millisecond) {
		var done struct{ Status, StatusLabel string }
		if alice.getJSON(run, &done) && done.Status == "cancelled" && done.StatusLabel == "rejected" {
			return
		}
		if time.Now().After(deadline) {
			fail(alice, http.MethodGet, run, "bob's rejection didn't end the run as rejected")
			return
		}
	}
}

// forgeClient is a client that trusts forge's own certificate.
func forgeClient() *http.Client {
	pem, err := os.ReadFile("../data/forge/cert.pem")
	if err != nil {
		failed("forge's certificate: " + err.Error())
		return nil
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(pem)
	return &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}}
}

// cliLogin signs a command-line tool in as bob with the device flow, as
// kigumi auth login --device does: the tool starts the login and waits, bob
// enters its code and approves in the browser, and the tool takes a
// read-only token, which acts as bob until the tool signs out.
func cliLogin(bob *user) {
	const base = "/api/_cap/cli-login.v1"
	tool := newUser("kigumi cli")
	verifier := strings.Repeat("smoke-verifier-", 4)
	sum := sha256.Sum256([]byte(verifier))
	var started struct {
		LoginID         string `json:"loginId"`
		Interval        int    `json:"interval"`
		UserCode        string `json:"userCode"`
		VerificationURI string `json:"verificationUri"`
	}
	b := tool.postJSON(base+"/start", map[string]any{
		"flow": "device", "client": map[string]string{"name": "kigumi", "host": "smoke-host"},
		"codeChallenge": base64.RawURLEncoding.EncodeToString(sum[:]), "codeChallengeMethod": "S256", "scopes": []string{"*:read"},
	})
	if b == nil || json.Unmarshal(b, &started) != nil || started.UserCode == "" || started.VerificationURI == "" {
		fail(tool, http.MethodPost, base+"/start", fmt.Sprintf("no device login: %s", b))
		return
	}
	take := map[string]string{"loginId": started.LoginID, "codeVerifier": verifier}
	if b := tool.postJSON(base+"/token", take, http.StatusBadRequest); !strings.Contains(string(b), "authorization_pending") {
		fail(tool, http.MethodPost, base+"/token", fmt.Sprintf("before approval: %s", b))
	}

	bob.get(started.VerificationURI + "?code=" + url.QueryEscape(started.UserCode))
	var login struct {
		ID string `json:"id"`
	}
	b = bob.postJSON("/api/tokens/cli/lookup", map[string]string{"userCode": started.UserCode})
	if b == nil || json.Unmarshal(b, &login) != nil || login.ID == "" {
		fail(bob, http.MethodPost, "/api/tokens/cli/lookup", fmt.Sprintf("no login for the code: %s", b))
		return
	}
	if bob.postJSON("/api/tokens/cli/"+login.ID+"/approve", map[string]any{}) == nil {
		return
	}

	time.Sleep(time.Duration(started.Interval) * time.Second) // as often as the tool may ask
	var got struct {
		Token  string   `json:"token"`
		Name   string   `json:"name"`
		Scopes []string `json:"scopes"`
		User   struct {
			Sub string `json:"sub"`
		} `json:"user"`
	}
	b = tool.postJSON(base+"/token", take)
	if b == nil || json.Unmarshal(b, &got) != nil || got.Token == "" || got.User.Sub != "user:default/bob" ||
		got.Name != "kigumi on smoke-host" || !slices.Equal(got.Scopes, []string{"*:read"}) {
		fail(tool, http.MethodPost, base+"/token", fmt.Sprintf("token answer: name %q, scopes %v, user %q", got.Name, got.Scopes, got.User.Sub))
		return
	}
	if b := tool.postJSON(base+"/token", take, http.StatusBadRequest); !strings.Contains(string(b), "invalid_grant") {
		fail(tool, http.MethodPost, base+"/token", fmt.Sprintf("taken twice: %s", b))
	}

	signedIn := newUser("kigumi cli, signed in")
	signedIn.bearer = got.Token
	var me struct {
		User *struct {
			Sub string `json:"sub"`
		} `json:"user"`
	}
	if signedIn.getJSON("/_kigumi/me", &me) && (me.User == nil || me.User.Sub != "user:default/bob") {
		fail(signedIn, http.MethodGet, "/_kigumi/me", fmt.Sprintf("the token acts as %v, want bob", me.User))
	}
	if b := tool.postJSON(base+"/logout", map[string]string{"token": got.Token}); !strings.Contains(string(b), `"revoked":true`) {
		fail(tool, http.MethodPost, base+"/logout", fmt.Sprintf("logout: %s", b))
	}
	me.User = nil
	if signedIn.getJSON("/_kigumi/me", &me) && me.User != nil {
		fail(signedIn, http.MethodGet, "/_kigumi/me", "the token still acts as "+me.User.Sub+" after signing out")
	}
}

// discoverField asks, as bob, for ledger, which he may only find: Request
// access's COMPONENT says discover, so its picker offers ledger as a limited
// row, with only what finding shows, and the run takes it; Restart a
// service's SERVICE does not, so neither its picker nor its engine does.
func discoverField(u *user) {
	const ledger = "component:default/ledger"
	pickerPath := "/api/_cap/picker.v1@workflows/pickers/field?workflow=" + q("workflow:default/request-access") + "&field=COMPONENT&q=ledger"
	var got struct {
		Items []map[string]any `json:"items"`
	}
	if !u.getJSON(pickerPath, &got) {
		return
	}
	if len(got.Items) != 1 || got.Items[0]["value"] != ledger || got.Items[0]["limited"] != true {
		fail(u, http.MethodGet, pickerPath, fmt.Sprintf("want ledger as a limited row, got %v", got.Items))
	} else if _, ok := got.Items[0]["badges"]; ok || strings.Contains(fmt.Sprint(got.Items[0]), "admins only") {
		fail(u, http.MethodGet, pickerPath, fmt.Sprintf("a limited row shows more than finding: %v", got.Items[0]))
	}
	plain := "/api/_cap/picker.v1@workflows/pickers/field?workflow=" + q("workflow:default/restart-service") + "&field=SERVICE&q=ledger"
	if u.getJSON(plain, &got) && len(got.Items) != 0 {
		fail(u, http.MethodGet, plain, fmt.Sprintf("a field without discover offers %v", got.Items))
	}
	u.postJSON("/api/workflows/workflows/default/request-access/runs", map[string]any{"id": runID(), "values": map[string]string{"COMPONENT": ledger, "REASON": "make smoke"}}, http.StatusCreated)
	if b := u.postJSON("/api/workflows/workflows/default/restart-service/runs", map[string]any{"id": runID(), "values": map[string]string{"SERVICE": ledger}}, http.StatusUnprocessableEntity); b != nil &&
		!strings.Contains(string(b), "no entity "+ledger+", or you don't have permission to read it") {
		fail(u, http.MethodPost, "restart-service", "ledger is not refused as unreadable: "+string(b))
	}
}

// pickerFields starts Add a cache on receipts, whose REGION and SIZE are
// picker fields of picker-static's lists: the form marks them with their
// picker, SIZE's parameter filled in from receipts, and workflow-dagu asks
// the picker about each value as the user, so a value off the list, one
// that can't be picked, or one only admins see is refused for bob and the
// last taken for alice.
func pickerFields(bob, alice *user) {
	const receipts = "component:default/receipts"
	var form struct {
		Pages []struct {
			Fields []struct {
				Name   string         `json:"name"`
				Picker map[string]any `json:"picker"`
			} `json:"fields"`
		} `json:"pages"`
	}
	formPath := "/api/workflows/workflows/default/add-cache?entity=" + q(receipts)
	if !bob.getJSON(formPath, &form) {
		return
	}
	marks := map[string]string{}
	for _, p := range form.Pages {
		for _, f := range p.Fields {
			if f.Picker != nil {
				b, _ := json.Marshal(f.Picker)
				marks[f.Name] = string(b)
			}
		}
	}
	if marks["REGION"] != `{"maxItems":3,"multiple":true,"name":"region"}` ||
		marks["SIZE"] != `{"maxItems":1,"multiple":false,"params":{"lifecycle":"production"},"source":"picker-static/sizes"}` {
		fail(bob, http.MethodGet, formPath, fmt.Sprintf("picker fields marked %v", marks))
	}
	path := "/api/workflows/workflows/default/add-cache/runs"
	start := func(u *user, region, size string, want int) []byte {
		return u.postJSON(path, map[string]any{"id": runID(), "entity": receipts, "values": map[string]string{"REGION": region, "SIZE": size}}, want)
	}
	for _, c := range []struct{ region, size, why string }{
		{"eu-west-1,mars-1", "small", `\"mars-1\" isn't a value you can pick`},
		{"ap-south-2", "small", "can't be picked: Full until March"},
		{"eu-west-1", "large", `\"large\" isn't a value you can pick`},
	} {
		if b := start(bob, c.region, c.size, http.StatusUnprocessableEntity); b != nil && !strings.Contains(string(b), c.why) {
			fail(bob, http.MethodPost, path, fmt.Sprintf("%s %s: refused for another reason: %s", c.region, c.size, b))
		}
	}
	start(bob, "eu-west-1, europe-west1", "medium", http.StatusCreated)
	start(alice, "ap-northeast-1", "large", http.StatusCreated)
}

// startRun starts Restart a service on receipts-dev as bob, which goes
// through workflows to workflow-dagu (workflow.v1), waits for the run to
// finish in the workflows API, then asks to stop it, which Dagu refuses.
func startRun(u *user) {
	const ref = "instance:default/receipts-dev"
	path := "/api/workflows/workflows/default/restart-service/runs"
	u.postJSON(path, map[string]any{"id": runID(), "values": map[string]string{"SERVICE": "receipts-dev", "REASON": strings.Repeat("x", 101)}}, http.StatusUnprocessableEntity)
	// An entity field takes only entities its selector selects.
	u.postJSON(path, map[string]any{"id": runID(), "values": map[string]string{"SERVICE": "receipts-dev", "NOTIFY": "environment:kigumi-system/dev"}}, http.StatusUnprocessableEntity)
	// ENVIRONMENT requires workflows.field.use, which developers hold on every
	// Environment but production: bob is refused, for that field and with no
	// reason, though he may read it. Development, below, is taken (it is what
	// receipts-dev's prefill fills in).
	const prod = "environment:kigumi-system/prod"
	if b := u.postJSON(path, map[string]any{"id": runID(), "values": map[string]string{"SERVICE": "receipts-prod", "ENVIRONMENT": prod}}, http.StatusUnprocessableEntity); b != nil &&
		(!strings.Contains(string(b), `"ENVIRONMENT"`) || !strings.Contains(string(b), "you don't have permission to use "+prod+" for this field")) {
		fail(u, http.MethodPost, path, "production is not refused for the ENVIRONMENT field: "+string(b))
	}
	u.do(http.MethodPost, path, "text/plain", strings.NewReader("{}"), http.StatusUnsupportedMediaType)
	u.postJSON("/api/workflows/workflows/default/nope/runs", map[string]any{"id": runID(), "values": map[string]string{}}, http.StatusNotFound)

	var started struct {
		ID string `json:"id"`
	}
	start := map[string]any{"id": runID(), "entity": ref, "values": map[string]string{
		"SERVICE": "receipts-dev", "REASON": "make smoke", "NOTIFY": "bob, group:default/dev", // ENVIRONMENT is filled from the entity
	}}
	b := u.postJSON(path, start, http.StatusCreated)
	if b == nil || json.Unmarshal(b, &started) != nil || started.ID == "" {
		fail(u, http.MethodPost, path, "no run id")
		return
	}
	u.postJSON(path, start, http.StatusCreated) // a repeated submit

	deadline := time.Now().Add(2 * time.Minute)
	for {
		var page struct {
			Items []run `json:"items"`
		}
		if !u.getJSON("/api/workflows/runs?limit=20&entity="+q(ref), &page) {
			return
		}
		i := slices.IndexFunc(page.Items, func(x run) bool { return strings.HasSuffix(x.ID, "~"+started.ID) })
		if i >= 0 && !slices.Contains([]string{"queued", "waiting", "running"}, page.Items[i].Status) {
			x := page.Items[i]
			// The component label reads SERVICE's entity, an instance
			// (entities.SERVICE.spec.instanceOf).
			if x.Labels["component"] != "receipts" {
				fail(u, http.MethodGet, "/api/workflows/runs", fmt.Sprintf("run %s has the labels %v, want component=receipts from its instance", x.ID, x.Labels))
			}
			// So the component's Runs tab has it too: its instances' runs.
			var comp struct {
				Items []run `json:"items"`
			}
			if u.getJSON("/api/workflows/runs?limit=50&entity="+q("component:default/receipts"), &comp) &&
				!slices.ContainsFunc(comp.Items, func(r run) bool { return r.ID == x.ID }) {
				fail(u, http.MethodGet, "/api/workflows/runs", "run "+x.ID+" of receipts-dev is not among component receipts' runs")
			}
			runDetail(u, ref, x)
			act := func(action string, want ...int) []byte {
				return u.postJSON("/api/workflows/runs/"+q(x.Engine)+"/"+q(x.ID)+"/actions", map[string]string{"entity": ref, "action": action}, want...)
			}
			act("stop", http.StatusConflict)
			act("explode", http.StatusBadRequest, http.StatusUnprocessableEntity)
			act("delete", http.StatusForbidden) // only admins may delete runs
			// A rerun reads the run's entity fields back from its params.
			var again run
			if b := act("rerun", http.StatusOK); b == nil || json.Unmarshal(b, &again) != nil || again.ID == "" || again.ID == x.ID {
				fail(u, http.MethodPost, "/api/workflows/runs/"+x.Engine+"/"+x.ID+"/actions", "no new run from the rerun")
			}
			return
		}
		if i >= 0 {
			runDetail(u, ref, page.Items[i]) // live, as the Runs tab polls it
		}
		if time.Now().After(deadline) {
			fail(u, http.MethodGet, "/api/workflows/runs", "run "+started.ID+" did not finish in 2 minutes")
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
}

func runID() string { return fmt.Sprintf("smoke-%d", time.Now().UnixNano()) }

func guestOnly(u *user) {
	u.get("/_kigumi/me")
	u.get("/_kigumi/nav")
	u.get("/home/")
	u.get("/api/_cap/catalog.v1/entities") // none it may read
	u.get("/catalog/", http.StatusForbidden)
	u.get("/api/workflows/workflows", http.StatusForbidden)
	u.get("/api/workflows/runs?entity="+q("component:default/receipts"), http.StatusForbidden)

	// kigumi's own docs and APIs, and nothing of anyone else's.
	u.get("/api-docs/")
	if b := u.get("/_kigumi/me"); !bytes.Contains(b, []byte(`"href":"/api-docs/"`)) {
		fail(u, http.MethodGet, "/_kigumi/me", "no API reference under help")
	}
	var apis struct {
		Items []struct {
			Plugin string `json:"plugin"`
			Spec   string `json:"spec"`
		} `json:"items"`
	}
	if u.getJSON("/_kigumi/apis", &apis) {
		for _, a := range apis.Items {
			if a.Plugin == "catalog" || a.Plugin == "workflows" {
				fail(u, http.MethodGet, "/_kigumi/apis", "lists "+a.Plugin)
			}
			u.get(a.Spec)
		}
	}
	u.get("/docs/")
	var list struct {
		Items []struct {
			Namespace string `json:"namespace"`
			Name      string `json:"name"`
		} `json:"items"`
	}
	if u.getJSON("/api/docs/docs", &list) {
		for _, d := range list.Items {
			if d.Namespace != "kigumi-system" {
				fail(u, http.MethodGet, "/api/docs/docs", "lists "+d.Namespace+"/"+d.Name)
			}
		}
		if len(list.Items) != 2 {
			fail(u, http.MethodGet, "/api/docs/docs", fmt.Sprintf("%d docs, want kigumi's 2", len(list.Items)))
		}
	}
	u.get("/docs/kigumi-system/kigumi/docs/configuration")
	u.get("/docs/default/receipts-runbook/", http.StatusNotFound)
	for _, q := range []string{"restart", "configuration"} {
		for _, d := range searchDocs(u, q) {
			if !strings.HasPrefix(d, "kigumi-system/") {
				fail(u, http.MethodGet, "/api/docs/search?q="+q, "finds "+d)
			}
		}
	}
	if !slices.Contains(searchDocs(u, "configuration"), "kigumi-system/kigumi") {
		fail(u, http.MethodGet, "/api/docs/search?q=configuration", "does not find kigumi's docs")
	}
	u.get("/api/docs/docs?entity="+q("component:default/receipts"), http.StatusNotFound) // an entity it may not read
}

// violations fails on any contract violation core counted, including in
// traffic this program did not send, such as core's own calls to plugins'
// manifests, health and config, and the catalog's calls to entity UI
// providers.
func violations() {
	for line := range strings.Lines(scrape()) {
		if strings.HasPrefix(line, "kigumi_contract_violations_total{") {
			failed("core counted: " + strings.TrimSpace(line))
		}
	}
}

// traceSpan is a span as tracesink lists it.
type traceSpan struct {
	TraceID string            `json:"traceId"`
	SpanID  string            `json:"spanId"`
	Parent  string            `json:"parentSpanId"`
	Name    string            `json:"name"`
	Kind    string            `json:"kind"`
	Service string            `json:"service"`
	Attrs   map[string]string `json:"attributes"`
}

// tracing checks that one request makes one trace: core's span for it,
// named for the plugin's route, its call to the workflows plugin, the
// plugin's own span of the request (service workflows), and the plugin's
// call back to core for a capability, whose span is the parent of core's,
// continuing that trace through the plugin, on to the provider; and that
// the access log names the trace.
func tracing(alice *user) {
	rid := fmt.Sprintf("smoke-trace-%d", time.Now().UnixNano())
	alice.rid = rid
	alice.get("/api/workflows/workflows/default/receipts-backup")
	alice.rid = ""
	spans := func(q string) []traceSpan {
		var out []traceSpan
		r, err := http.Get("http://127.0.0.1:4318/spans?" + q)
		if err != nil {
			return nil
		}
		defer r.Body.Close()
		json.NewDecoder(r.Body).Decode(&out)
		return out
	}
	var root []traceSpan
	for range 30 { // the exporter sends every few seconds
		if root = spans("attr=" + url.QueryEscape("kigumi.request_id="+rid)); len(root) > 0 {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	if len(root) == 0 {
		failed("tracing: no span of request " + rid + " reached tracesink")
		return
	}
	id := root[0].TraceID
	var all []traceSpan
	byID := map[string]traceSpan{}
	// ancestor reports whether one of s's parents, or theirs, is ok.
	ancestor := func(s traceSpan, ok func(traceSpan) bool) bool {
		for range 16 {
			p, found := byID[s.Parent]
			if !found {
				return false
			}
			if ok(p) {
				return true
			}
			s = p
		}
		return false
	}
	coreToWorkflows := func(s traceSpan) bool {
		return s.Kind == "CLIENT" && s.Service != "workflows" && s.Attrs["kigumi.plugin"] == "workflows"
	}
	checks := map[string]func(traceSpan) bool{
		"core's span named for the plugin's route": func(s traceSpan) bool {
			return s.Kind == "SERVER" && s.Name == "workflows GET /workflows/{namespace}/{name}"
		},
		"core's call to workflows": coreToWorkflows,
		"workflows' own span of the request, a child of core's call to it": func(s traceSpan) bool {
			p, ok := byID[s.Parent]
			return s.Kind == "SERVER" && s.Service == "workflows" && s.Name == "GET /workflows/{namespace}/{name}" && ok && coreToWorkflows(p)
		},
		"workflows' capability call, its client span the parent of core's, continuing the trace through the plugin": func(s traceSpan) bool {
			p, ok := byID[s.Parent]
			return s.Kind == "SERVER" && s.Service != "workflows" && s.Attrs["kigumi.caller"] == "workflows" &&
				ok && p.Kind == "CLIENT" && p.Service == "workflows" && ancestor(p, coreToWorkflows)
		},
		"the call on to the catalog": func(s traceSpan) bool {
			return s.Kind == "CLIENT" && s.Service != "workflows" && s.Attrs["kigumi.plugin"] == "catalog"
		},
	}
	missing := func() []string {
		var out []string
		for what, ok := range checks {
			if !hasSpan(all, ok) {
				out = append(out, what)
			}
		}
		slices.Sort(out)
		return out
	}
	for range 20 { // core's and the plugins' spans come in exports of their own, every few seconds
		all = spans("trace=" + id)
		clear(byID)
		for _, s := range all {
			byID[s.SpanID] = s
		}
		if len(missing()) == 0 {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	for _, what := range missing() {
		failed("tracing: trace " + id + " has no " + what)
	}
	b, _ := readLog("../data/logs/access.log")
	found := false
	for line := range strings.Lines(string(b)) {
		if strings.Contains(line, `"request_id":"`+rid+`"`) {
			found = strings.Contains(line, `"trace_id":"`+id+`"`)
			break
		}
	}
	if !found {
		failed("tracing: the access line of " + rid + " does not name trace " + id)
	}
	otlpExport(rid, id)
}

func hasSpan(spans []traceSpan, ok func(traceSpan) bool) bool { return slices.ContainsFunc(spans, ok) }

// sinkGet reads tracesink's answer at path into out.
func sinkGet(path string, out any) {
	r, err := http.Get("http://127.0.0.1:4318" + path)
	if err != nil {
		return
	}
	defer r.Body.Close()
	json.NewDecoder(r.Body).Decode(out)
}

// traceAcross checks that what a request sets going stays in its trace
// after the request: alice reading a Workflow paused in Dagu goes through
// core and workflows to workflow-dagu, whose span of it, the event it publishes,
// the status reconcile it kicks, its log lines and an exemplar of its
// metrics all name the one trace. And that a notification's delivery
// attempts, made later from a queue, are spans in the trace of the send
// that made the delivery, with the channel's own span under them.
func traceAcross(alice *user) {
	const wf = "/api/workflows/workflows/default/receipts-backup"
	events := "/_kigumi/events?all=true&types=workflow-dagu.trigger.changed.v1&subject=" + q("workflow:default/receipts-backup") + "&limit=50"
	told := func(id string) bool {
		var evs struct {
			Items []struct {
				TraceParent string `json:"traceparent"`
			}
		}
		alice.getJSON(events, &evs)
		for _, e := range evs.Items {
			if strings.Contains(e.TraceParent, id) {
				return true
			}
		}
		return false
	}
	resume := func() {
		daguSuspend("receipts-backup", false)
		alice.getJSON(wf, &struct{}{})
	}
	defer resume()
	// A pause is news only once workflow-dagu has seen the DAG running, and
	// outages restarted it moments ago: pause again until it has.
	var rid, id, exemplars string
	for try := range 6 {
		if try > 0 {
			resume()
			time.Sleep(3 * time.Second)
		}
		rid = fmt.Sprintf("smoke-across-%d", time.Now().UnixNano())
		alice.getJSON(wf, &struct{}{})
		daguSuspend("receipts-backup", true)
		alice.rid = rid
		alice.getJSON(wf, &struct{}{})
		alice.rid = ""
		// At once, before later work takes the histograms' buckets over.
		exemplars = scrapeOpenMetrics()
		var root []traceSpan
		for range 30 {
			if sinkGet("/spans?attr="+url.QueryEscape("kigumi.request_id="+rid), &root); len(root) > 0 {
				break
			}
			time.Sleep(time.Second)
		}
		if len(root) == 0 {
			failed("trace across: no span of request " + rid + " reached tracesink")
			return
		}
		if id = root[0].TraceID; told(id) {
			break
		}
	}
	checks := map[string]func(traceSpan) bool{
		"workflow-dagu's span of the read": func(s traceSpan) bool {
			return s.Service == "workflow-dagu" && s.Kind == "SERVER" && strings.Contains(s.Name, "/workflows/")
		},
		"the status reconcile the read kicked": func(s traceSpan) bool {
			return s.Service == "workflow-dagu" && s.Name == "reconcile workflow status"
		},
	}
	var all []traceSpan
	missing := func() []string {
		var out []string
		for what, ok := range checks {
			if !hasSpan(all, ok) {
				out = append(out, what)
			}
		}
		slices.Sort(out)
		return out
	}
	for range 20 {
		all = nil
		if sinkGet("/spans?trace="+id, &all); len(missing()) == 0 {
			break
		}
		time.Sleep(time.Second)
	}
	for _, what := range missing() {
		failed("trace across: trace " + id + " has no " + what)
	}

	if !told(id) {
		fail(alice, http.MethodGet, events, "no trigger.changed event in trace "+id)
	}

	logged := false
	for range 20 { // lines go every second
		var lines []otlpLine
		sinkGet("/logs?trace="+id, &lines)
		if logged = slices.ContainsFunc(lines, func(l otlpLine) bool {
			return l.Service == "workflow-dagu" && l.Body == "workflow paused or resumed in Dagu"
		}); logged {
			break
		}
		time.Sleep(time.Second)
	}
	if !logged {
		failed("trace across: workflow-dagu's line of the pause it saw is not in trace " + id)
	}

	if !regexp.MustCompile(`(?m)^\w+_bucket\{[^}]*plugin="[a-z-]+"[^}]*\} \S+ # \{trace_id="` + id + `"\}`).MatchString(exemplars) {
		failed("trace across: no plugin's histogram has an exemplar of trace " + id)
	}

	deliveryTrace(alice)
}

// scrapeOpenMetrics reads core's metrics in OpenMetrics, which has the
// exemplars.
func scrapeOpenMetrics() string {
	req, _ := http.NewRequest(http.MethodGet, metricsBase+"/metrics", nil)
	req.Header.Set("Accept", "application/openmetrics-text; version=1.0.0")
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		failed("metrics: " + err.Error())
		return ""
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(r.Body)
	return string(b)
}

// deliveryTrace checks the newest delivery sent to a channel other than
// the inbox: its attempt is a span (kigumi.delivery.id), in the trace of
// the send that made it when the delivery kept one, and the channel's own
// span of it is under that span.
func deliveryTrace(alice *user) {
	var ds struct {
		Items []struct {
			ID          string `json:"id"`
			Channel     string `json:"channel"`
			TraceParent string `json:"traceparent"`
		}
	}
	path := "/api/notifications/deliveries?scope=all&status=sent&limit=50"
	if !alice.getJSON(path, &ds) {
		return
	}
	i := slices.IndexFunc(ds.Items, func(d struct {
		ID          string `json:"id"`
		Channel     string `json:"channel"`
		TraceParent string `json:"traceparent"`
	}) bool {
		return d.Channel != "inbox"
	})
	if i < 0 {
		fail(alice, http.MethodGet, path, "no delivery sent to a channel to check the trace of")
		return
	}
	d := ds.Items[i]
	var attempt []traceSpan
	for range 20 {
		if sinkGet("/spans?attr="+url.QueryEscape("kigumi.delivery.id="+d.ID), &attempt); len(attempt) > 0 {
			break
		}
		time.Sleep(time.Second)
	}
	if len(attempt) == 0 {
		failed("trace across: no span of delivery " + d.ID + "'s attempt reached tracesink")
		return
	}
	a := attempt[0]
	if a.Service != "notifications" || a.Name != "deliver "+d.Channel {
		failed(fmt.Sprintf("trace across: delivery %s's attempt is span %q of %s", d.ID, a.Name, a.Service))
	}
	if d.TraceParent != "" && !strings.Contains(d.TraceParent, a.TraceID) {
		failed("trace across: delivery " + d.ID + "'s attempt is not in the trace of its send, " + d.TraceParent)
	}
	under := false
	for range 20 {
		var all []traceSpan
		sinkGet("/spans?trace="+a.TraceID, &all)
		byID := map[string]traceSpan{}
		for _, s := range all {
			byID[s.SpanID] = s
		}
		if under = hasSpan(all, func(s traceSpan) bool {
			if s.Kind != "SERVER" || !strings.HasPrefix(s.Service, "notify-") {
				return false
			}
			for range 16 {
				p, ok := byID[s.Parent]
				if !ok {
					return false
				}
				if p.SpanID == a.SpanID {
					return true
				}
				s = p
			}
			return false
		}); under {
			break
		}
		time.Sleep(time.Second)
	}
	if !under {
		failed("trace across: the channel's span of delivery " + d.ID + " is not under its attempt's")
	}
}

// otlpLine is a log line as tracesink lists it.
type otlpLine struct {
	Service  string            `json:"service"`
	Severity string            `json:"severity"`
	Body     string            `json:"body"`
	TraceID  string            `json:"traceId"`
	Attrs    map[string]string `json:"attributes"`
}

// otlpExport checks that core sends its log lines and metrics over OTLP
// (telemetry.log.otlp, telemetry.metrics.otlp): the access line of request
// rid, in trace id, as kigumi's; a plugin's own lines as its service; and
// metrics sends with core's and plugins' metrics.
func otlpExport(rid, id string) {
	get := func(path string, out any) {
		r, err := http.Get("http://127.0.0.1:4318" + path)
		if err != nil {
			return
		}
		defer r.Body.Close()
		json.NewDecoder(r.Body).Decode(out)
	}
	access := false
	for range 20 { // lines go every second
		var lines []otlpLine
		get("/logs?trace="+id, &lines)
		access = slices.ContainsFunc(lines, func(l otlpLine) bool {
			return l.Service == "kigumi" && l.Body == "access" && l.Attrs["request_id"] == rid && l.Severity == "INFO"
		})
		if access {
			break
		}
		time.Sleep(time.Second)
	}
	if !access {
		failed("otlp: the access line of " + rid + " did not reach tracesink in trace " + id + " as kigumi's")
	}
	var own []otlpLine
	get("/logs?service=workflows", &own)
	if len(own) == 0 {
		failed("otlp: no line of the workflows plugin reached tracesink as its service")
	}
	if slices.ContainsFunc(own, func(l otlpLine) bool { return l.Attrs["plugin"] != "" }) {
		failed("otlp: a plugin's own line keeps the plugin field; its service names it")
	}
	var sent struct {
		Sends int      `json:"sends"`
		Names []string `json:"names"`
	}
	for range 30 { // metrics go every 10s in the demo
		get("/metrics", &sent)
		if sent.Sends > 0 {
			break
		}
		time.Sleep(time.Second)
	}
	for _, want := range []string{"kigumi_http_requests_total", "kigumi_plugin_up", "tracing_spans_exported_total"} {
		if !slices.ContainsFunc(sent.Names, func(n string) bool { return n == want || n == strings.TrimSuffix(want, "_total") }) {
			failed(fmt.Sprintf("otlp: %d metrics sends, the latest without %s", sent.Sends, want))
		}
	}
}

// readLog reads a log and the file before it: core starts a new one at 10 MB,
// which can be a moment ago.
func readLog(file string) ([]byte, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	old, err := os.ReadFile(file + ".1")
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return append(old, b...), nil
}

// logFiles checks that core writes its log file, with plugins' lines, and
// the access log apart, with who made each request and its route.
func logFiles() {
	for file, want := range map[string][]string{
		"../data/logs/kigumi.log": {`"plugin":"workflows"`},
		"../data/logs/access.log": {`"msg":"access"`, `"user.id":"user:default/alice"`, `"kigumi.plugin":"workflows"`, `"kigumi.route":"GET /workflows/{namespace}/{name}/gate"`, `"request_id":"`},
	} {
		b, err := readLog(file)
		if err != nil {
			failed("log file: " + err.Error())
			continue
		}
		for _, w := range want {
			if !strings.Contains(string(b), w) {
				failed(file + ": no " + w)
			}
		}
	}
	if b, _ := os.ReadFile("../data/logs/kigumi.log"); strings.Contains(string(b), `"msg":"access"`) {
		failed("access lines in the log file, not only the access log")
	}
}

// scrape reads core's metrics where the demo serves them, apart from
// core's own listener.
func scrape() string {
	r, err := http.Get(metricsBase + "/metrics")
	if err != nil {
		failed("metrics: " + err.Error())
		return ""
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(r.Body)
	if r.StatusCode != http.StatusOK {
		failed(fmt.Sprintf("metrics: %d", r.StatusCode))
	}
	return string(b)
}

// entityReads checks that permission-rbac could read every entity a check was
// about. Once the catalog is stopped, some reads rightly fail.
func entityReads() {
	if want := regexp.MustCompile(`(?m)^permission_rbac_entity_reads_total\{plugin="permission-rbac",result="error"\} 0$`); !want.MatchString(scrape()) {
		failed("metrics: permission-rbac couldn't read some entities")
	}
}

// metrics checks that core's listener keeps no metrics, that plugins name
// their routes, and that capability calls count as edges between plugins
// and from browsers.
func metrics(anon *user) {
	anon.get("/_kigumi/metrics", http.StatusNotFound)
	text := scrape()
	// Every permission a plugin checked, through the whole run, is declared:
	// core denies and counts any other.
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "kigumi_permission_undeclared_total{") {
			failed("metrics: a plugin checked an undeclared permission: " + line)
		}
	}
	for _, want := range []string{
		`plugin="workflows",route="GET /workflows/{namespace}/{name}/gate"`,
		`kigumi_cap_requests_total{caller="browser",capability="picker.v1",`,
		`kigumi_cap_requests_total{caller="workflows",capability="catalog.v1",`,
		`kigumi_http_requests_total{code="200",route="GET /_kigumi/me"}`,
		`kigumi_build_info{goversion="go`,
		"kigumi_start_time_seconds ",
		"go_goroutines ",
		"process_open_fds ",
		`kigumi_plugin_cpu_seconds_total{plugin="catalog"}`,
		`kigumi_plugin_resident_memory_bytes{plugin="catalog"}`,
		`kigumi_auth_signins_total{provider="auth-basic",result="success"}`,
		"kigumi_sessions_active ",
		// The SDK's own, the same in every plugin.
		`informer_watching{informer="catalog",plugin="permission-rbac"} 1`,
		`informer_lists_total{informer="catalog",plugin="docs",reason="start",result="success"} `,
		`tracing_spans_exported_total{plugin="workflows"} `,
	} {
		if !strings.Contains(text, want) {
			failed("metrics: no " + want)
		}
	}
	// Calls a plugin made, to core and to Dagu.
	for _, want := range []string{
		`(?m)^http_client_request_duration_seconds_count\{[^}]*http_response_status_code="200",plugin="workflows",server_address="127\.0\.0\.1",server_port="8080"\} [1-9]`,
		`(?m)^http_client_request_duration_seconds_count\{[^}]*plugin="workflow-dagu",[^}]*\} [1-9]`,
		// Each plugin's own, as the demo used them.
		`(?m)^workflow_runs_started_total\{plugin="workflow-dagu",trigger="manual"\} [1-9]`,
		`(?m)^workflow_runs_finished_total\{plugin="workflow-dagu",result="succeeded"\} [1-9]`,
		`(?m)^catalog_entities\{kind="component",plugin="catalog"\} [1-9]`,
		`(?m)^catalog_source_up\{plugin="catalog",source="catalog-source-fs"\} 1$`,
		`(?m)^catalog_complete\{plugin="catalog"\} 1$`,
		`(?m)^auth_basic_password_checks_total\{plugin="auth-basic",result="success"\} [1-9]`,
		`(?m)^permission_rbac_decisions_total\{plugin="permission-rbac",result="allow"\} [1-9]`,
		`(?m)^permission_rbac_policy_problems\{plugin="permission-rbac"\} 0$`,
		// Plugins' own reads are scoped: workflow-dagu reads what it is
		// granted (policies/plugins.yaml), and the entities checks are
		// about are read by permission-rbac, not by the plugins asking.
		// That docs is refused other kinds, outages checks.
		`(?m)^permission_rbac_plugin_decisions_total\{caller="workflow-dagu",permission="catalog.entity.read",plugin="permission-rbac",result="allow"\} [1-9]`,
		`(?m)^permission_rbac_entity_reads_total\{plugin="permission-rbac",result="found"\} [1-9]`,
		`(?m)^notifications_received_total\{plugin="notifications",[^}]*\} [1-9]`,
		`(?m)^notify_channel_deliveries_total\{plugin="notify-email",result="sent"\} [1-9]`,
		`(?m)^catalog_source_git_fetches_total\{plugin="catalog-source-git",result="success"\} [1-9]`,
		`(?m)^docs_index\{plugin="docs",what="docs"\} [1-9]`,
	} {
		if !regexp.MustCompile(want).MatchString(text) {
			failed("metrics: nothing matches " + want)
		}
	}
	// What kigumi's alerts and dashboard read is there, with the labels
	// they match on.
	failed(monitoringReads(text)...)
	// Every plugin serves only its own names and the shared families.
	if m := regexp.MustCompile(`(?m)^kigumi_plugin_scrape_dropped_total\{plugin="[^"]+",reason="(foreign|reserved)"\} [1-9].*$`).FindString(text); m != "" {
		failed("metrics: a plugin serves names not its own: " + m)
	}
}

// searchDocs searches the docs once search has read them all, and lists the
// docs of the pages found.
func searchDocs(u *user, q string) []string {
	var ans struct {
		Items []struct {
			Namespace string `json:"namespace"`
			Name      string `json:"name"`
		} `json:"items"`
		Indexing bool `json:"indexing"`
	}
	for range 60 {
		if !u.getJSON("/api/docs/search?q="+url.QueryEscape(q)+"&limit=50", &ans) || !ans.Indexing {
			break
		}
		time.Sleep(time.Second)
	}
	var out []string
	for _, it := range ans.Items {
		out = append(out, it.Namespace+"/"+it.Name)
	}
	return out
}

// monitoringReads checks each metric core's monitoring/reads.json says
// kigumi's Prometheus rules and Grafana dashboard read against a scrape:
// some series of it is there, and has each label the query matches on.
func monitoringReads(text string) []string {
	cmd := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "kigumi.sadman.xyz/kigumi/spec")
	cmd.Dir = "../../../sdk/go" // a module that requires kigumi/spec, so this finds the core it builds with
	out, err := cmd.Output()
	if err != nil {
		return []string{"monitoring: finding core: " + err.Error()}
	}
	b, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(out)), "..", "monitoring", "reads.json"))
	if os.IsNotExist(err) { // a release takes spec alone, from Go's module cache
		b, err = os.ReadFile("../../../../kigumi/monitoring/reads.json")
	}
	if err != nil {
		return []string{"monitoring: " + err.Error()}
	}
	var reads []struct {
		Metric   string   `json:"metric"`
		Labels   []string `json:"labels"`
		External string   `json:"external"`
		Where    []string `json:"where"`
	}
	if err := json.Unmarshal(b, &reads); err != nil {
		return []string{"monitoring: reads.json: " + err.Error()}
	}
	series := map[string][]string{} // each metric's series, as their label sets
	for _, line := range strings.Split(text, "\n") {
		if line == "" || line[0] == '#' {
			continue
		}
		name, _, _ := strings.Cut(line, " ")
		labels := ""
		if i := strings.IndexByte(name, '{'); i >= 0 {
			name, labels = name[:i], line[i:]
			if j := strings.LastIndexByte(labels, '}'); j >= 0 {
				labels = labels[:j+1]
			}
		}
		series[name] = append(series[name], labels)
	}
	// What the demo cannot show, and why. Everything else is there from
	// the start, at 0 when nothing has happened yet.
	absent := map[string]string{
		"ALERTS":                           "Prometheus's own",
		"controller_reconcile_total":       "no plugin in the demo runs an SDK controller",
		"kigumi_contract_violations_total": "each series starts at its first violation, as its document is known only then; smoke fails on one",
	}
	if os.Getenv("KIGUMI__DATABASE__URL") == "" {
		absent["kigumi_database_up"] = "core has no database; smoke-postgres checks it"
	}
	var failures []string
	for _, r := range reads {
		if _, ok := absent[r.Metric]; ok || r.External != "" {
			continue // or the platform's, such as cAdvisor's, which the demo has none of
		}
		ss, ok := series[r.Metric]
		if !ok {
			failed(fmt.Sprintf("monitoring: %s reads %s, which the demo does not serve", r.Where[0], r.Metric))
			continue
		}
		for _, l := range r.Labels {
			if l == "job" || l == "instance" {
				continue // Prometheus adds them when it scrapes
			}
			if !slices.ContainsFunc(ss, func(set string) bool { return strings.Contains(set, "{"+l+"=") || strings.Contains(set, ","+l+"=") }) {
				failed(fmt.Sprintf("monitoring: %s matches %s on %s, which none of its series has", r.Where[0], r.Metric, l))
			}
		}
	}
	return failures
}

// browserTelemetry checks telemetry.browser as the UI's pages use it: core
// tells signed-in users' pages to send, takes what alice's page sends,
// counts it by the plugin whose page it was, passes on only what may leave
// the browser, continues the trace of her page's calls, and refuses guests,
// strangers, other sites, oversized sends and a page sending too often.
func browserTelemetry(alice, bob, guest, anon *user) {
	const endpoint = "/_kigumi/telemetry/browser/v1"
	var me struct {
		Telemetry *struct {
			Browser *struct {
				Endpoint    string  `json:"endpoint"`
				SampleRatio float64 `json:"sampleRatio"`
			} `json:"browser"`
		} `json:"telemetry"`
	}
	if alice.getJSON("/_kigumi/me", &me) && (me.Telemetry == nil || me.Telemetry.Browser == nil || me.Telemetry.Browser.Endpoint != endpoint) {
		fail(alice, http.MethodGet, "/_kigumi/me", "no telemetry.browser for her pages")
	}
	for _, u := range []*user{guest, anon} {
		me.Telemetry = nil
		if u.getJSON("/_kigumi/me", &me) && me.Telemetry != nil {
			fail(u, http.MethodGet, "/_kigumi/me", "told to send browser telemetry")
		}
	}

	page := map[string]string{"Sec-Fetch-Site": "same-origin", "Referer": base + "/catalog/default/component/receipts?tab=overview"}
	send := func(u *user, signal, body string, want ...int) []byte {
		u.headers = page
		defer func() { u.headers = nil }()
		return u.do(http.MethodPost, endpoint+"/"+signal, "application/json", strings.NewReader(body), want...)
	}
	traceID := fmt.Sprintf("%032x", time.Now().UnixNano())
	logs := `{"resourceLogs":[{"resource":{"attributes":[{"key":"session.id","value":{"stringValue":"0123456789abcdef0123456789abcdef"}},{"key":"enduser.id","value":{"stringValue":"alice"}}]},
"scopeLogs":[{"scope":{"name":"smoke"},"logRecords":[
{"eventName":"browser.page_load"},
{"eventName":"browser.web_vital","attributes":[{"key":"browser.web_vital.name","value":{"stringValue":"LCP"}},{"key":"browser.web_vital.value","value":{"doubleValue":1800}}]},
{"eventName":"browser.web_vital","attributes":[{"key":"browser.web_vital.name","value":{"stringValue":"CLS"}},{"key":"browser.web_vital.value","value":{"doubleValue":0.05}}]},
{"eventName":"browser.error","traceId":"` + traceID + `","spanId":"00f067aa0ba902b7","attributes":[{"key":"browser.error.kind","value":{"stringValue":"error"}}],"body":{"stringValue":"failed to load ` + base + `/catalog/?token=smoke-secret"}}]}]}]}`
	send(alice, "logs", logs)
	spans := `{"resourceSpans":[{"scopeSpans":[{"scope":{"name":"smoke"},"spans":[{"traceId":"` + traceID + `","spanId":"00f067aa0ba902b7","name":"documentLoad","kind":1,
"startTimeUnixNano":"1700000000000000000","endTimeUnixNano":"1700000000500000000",
"attributes":[{"key":"url.full","value":{"stringValue":"` + base + `/catalog/?q=smoke-secret#top"}}]}]}]}]}`
	send(alice, "traces", spans)

	var got []traceSpan
	for range 20 {
		if sinkGet("/spans?trace="+traceID, &got); len(got) > 0 {
			break
		}
		time.Sleep(time.Second)
	}
	switch {
	case len(got) == 0:
		failed("browser telemetry: the page's span did not reach tracesink")
	case got[0].Service != "kigumi-browser" || got[0].Attrs["url.full"] != base+"/catalog/":
		failed(fmt.Sprintf("browser telemetry: span as %q with url.full %q, want kigumi-browser and no query", got[0].Service, got[0].Attrs["url.full"]))
	}
	var lines []otlpLine
	for range 20 {
		if sinkGet("/logs?service=kigumi-browser&trace="+traceID, &lines); len(lines) > 0 {
			break
		}
		time.Sleep(time.Second)
	}
	switch {
	case len(lines) == 0:
		failed("browser telemetry: the page's error did not reach tracesink in its trace")
	case strings.Contains(lines[0].Body, "smoke-secret") || lines[0].Attrs["enduser.id"] != "":
		failed("browser telemetry: what may not leave the browser reached tracesink: " + lines[0].Body)
	}
	b := scrape()
	for _, want := range []string{`kigumi_browser_page_loads_total{plugin="catalog"} `, `kigumi_browser_errors_total{kind="error",plugin="catalog"} `,
		`kigumi_browser_web_vital_seconds_count{plugin="catalog",vital="LCP"} `} {
		if !strings.Contains(b, "\n"+want) || strings.Contains(b, "\n"+want+"0\n") {
			failed("browser telemetry: no " + strings.TrimSpace(want) + " above 0")
		}
	}

	// A page's call carries its trace, which core continues.
	rid := fmt.Sprintf("smoke-page-%d", time.Now().UnixNano())
	pageTrace := fmt.Sprintf("%032x", time.Now().UnixNano()+1)
	alice.rid, alice.headers = rid, map[string]string{"Sec-Fetch-Site": "same-origin", "traceparent": "00-" + pageTrace + "-00f067aa0ba902b7-01"}
	alice.get("/api/workflows/workflows/default/receipts-backup")
	alice.rid, alice.headers = "", nil
	var call []traceSpan
	for range 20 {
		if sinkGet("/spans?attr="+url.QueryEscape("kigumi.request_id="+rid), &call); len(call) > 0 {
			break
		}
		time.Sleep(time.Second)
	}
	if len(call) == 0 || call[0].TraceID != pageTrace {
		failed("browser telemetry: core did not continue the page's trace " + pageTrace)
	}

	anon.headers = page
	anon.do(http.MethodPost, endpoint+"/logs", "application/json", strings.NewReader(logs), http.StatusUnauthorized)
	anon.headers = nil
	send(guest, "logs", logs, http.StatusUnauthorized)
	alice.headers = map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "https://elsewhere.example"}
	alice.do(http.MethodPost, endpoint+"/logs", "application/json", strings.NewReader(logs), http.StatusForbidden)
	alice.headers = nil
	send(alice, "logs", strings.Repeat(" ", 64<<10+1), http.StatusRequestEntityTooLarge)
	limited := false
	for range 40 { // the demo's rate: 30 at once
		r, err := bob.c.Do(mustRequest(http.MethodPost, base+endpoint+"/logs", logs, page))
		if err == nil {
			r.Body.Close()
			if r.StatusCode == http.StatusTooManyRequests {
				limited = true
				break
			}
		}
	}
	if !limited {
		failed("browser telemetry: bob's page was never limited")
	}
}

// mustRequest is a JSON POST with headers, for sends whose answers are
// counted rather than checked one by one.
func mustRequest(method, target, body string, headers map[string]string) *http.Request {
	req, err := http.NewRequest(method, target, strings.NewReader(body))
	if err != nil {
		panic(err)
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return req
}

// badges checks badge.v1 as the shell and the catalog use it: the bell
// shows notifications' unread badge (its manifest), each provider answers
// for the user, and the catalog marks the tabs that show one. Every answer is checked against badge.v1
// by core's contract check.
func badges(u, guest *user) {
	var me struct {
		Header []struct{ Plugin, ID, Badge string }
	}
	if u.getJSON("/_kigumi/me", &me) && !slices.ContainsFunc(me.Header, func(h struct{ Plugin, ID, Badge string }) bool {
		return h.Plugin == "notifications" && h.Badge == "notifications/unread"
	}) {
		fail(u, http.MethodGet, "/_kigumi/me", "the bell has no unread badge")
	}
	u.get("/api/_cap/badge.v1@notifications/badges")
	receipts := q("component:default/receipts")
	u.get("/api/_cap/badge.v1@workflows/badges?entity=" + receipts)
	u.get("/api/_cap/badge.v1@deployments/badges?entity=" + receipts)
	u.get("/api/_cap/badge.v1@deployments/badges?entity="+q("component:default/nope"), http.StatusNotFound)
	if page := string(u.get("/catalog/component/default/receipts")); !strings.Contains(page, `data-badge="workflows/runs"`) || !strings.Contains(page, "/assets/badges.js") {
		fail(u, http.MethodGet, "/catalog/component/default/receipts", "the Runs tab shows no badge")
	}
	u.get("/_kigumi/ui/badges.js")
	// A provider called by name needs access to it: a guest may not use
	// notifications, so Home shows a guest no badge.
	guest.get("/api/_cap/badge.v1@notifications/badges", http.StatusForbidden)
}

// daguSuspend pauses or resumes a DAG in Dagu itself, with the key run.sh
// made for workflow-dagu, as an operator would there.
func daguSuspend(dag string, suspend bool) {
	key, err := os.ReadFile("../data/dagu-actions-token")
	if err != nil {
		failed("dagu: no API key: " + err.Error())
		return
	}
	req, _ := http.NewRequest(http.MethodPost, "http://127.0.0.1:8090/api/v1/dags/"+url.PathEscape(dag)+"/suspend",
		strings.NewReader(fmt.Sprintf(`{"suspend": %t}`, suspend)))
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(key)))
	req.Header.Set("Content-Type", "application/json")
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		failed("dagu suspend: " + err.Error())
		return
	}
	defer r.Body.Close()
	if r.StatusCode/100 != 2 {
		b, _ := io.ReadAll(io.LimitReader(r.Body, 512))
		failed(fmt.Sprintf("dagu suspend %s %t: %d %s", dag, suspend, r.StatusCode, b))
	}
}
