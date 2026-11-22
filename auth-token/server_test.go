package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestManifest(t *testing.T) {
	g := newRig(t)
	rec := g.do("GET", "/_kigumi/manifest", "", nil, nil)
	var m struct {
		Name string `json:"name"`
		Auth struct {
			Login           *bool `json:"login"`
			ServiceAccounts bool  `json:"serviceAccounts"`
		} `json:"auth"`
		UI struct {
			Menu []struct {
				Section, Permission string
			} `json:"menu"`
		} `json:"ui"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil || rec.Code != 200 {
		t.Fatalf("%d %v", rec.Code, err)
	}
	if m.Name != defaultPluginName || m.Auth.Login == nil || *m.Auth.Login || !m.Auth.ServiceAccounts || len(m.UI.Menu) != 3 ||
		m.UI.Menu[1].Permission != "" || m.UI.Menu[2].Permission != "auth-token.tokens.manage" {
		t.Errorf("manifest %s", rec.Body)
	}
}

func TestPrintManifest(t *testing.T) {
	var out, errOut bytes.Buffer
	env := map[string]string{"KIGUMI_PLUGIN_NAME": "tokens"}
	if code := realMain([]string{"-manifest"}, func(k string) string { return env[k] }, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if !strings.Contains(out.String(), `"name": "tokens"`) || !strings.Contains(out.String(), `"tokens.tokens.manage"`) {
		t.Errorf("manifest %s", out.String())
	}
}

func TestConfig(t *testing.T) {
	tests := []struct {
		raw, wantErr string
		want         config
	}{
		{raw: `{}`, want: config{MaxLifetimeDays: 90, DefaultLifetimeDays: 30, MaxPerUser: 20}},
		{raw: `{"maxLifetimeDays":7}`, want: config{MaxLifetimeDays: 7, DefaultLifetimeDays: 7, MaxPerUser: 20}},
		{raw: `{"maxLifetimeDays":365,"defaultLifetimeDays":60,"maxPerUser":5}`, want: config{MaxLifetimeDays: 365, DefaultLifetimeDays: 60, MaxPerUser: 5}},
		{raw: `{"maxLifetimeDays":0}`, wantErr: "maxLifetimeDays"},
		{raw: `{"maxLifetimeDays":400}`, wantErr: "maxLifetimeDays"},
		{raw: `{"maxLifetimeDays":30,"defaultLifetimeDays":60}`, wantErr: "defaultLifetimeDays"},
		{raw: `{"maxPerUser":0}`, wantErr: "maxPerUser"},
		{raw: `{"maxIdleDays":-1}`, wantErr: "maxIdleDays"},
		{raw: `{"maxIdleDays":367}`, wantErr: "maxIdleDays"},
		{raw: `{"historyDays":0}`, wantErr: "historyDays"},
		{raw: `{"historyDays":367}`, wantErr: "historyDays"},
		{raw: `{"bogus":1}`, wantErr: "unknown field"},
	}
	for _, tt := range tests {
		c, err := parseConfig([]byte(tt.raw))
		if tt.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("%s: err %v, want %q", tt.raw, err, tt.wantErr)
			}
			continue
		}
		if err != nil || c.MaxLifetimeDays != tt.want.MaxLifetimeDays || c.DefaultLifetimeDays != tt.want.DefaultLifetimeDays || c.MaxPerUser != tt.want.MaxPerUser {
			t.Errorf("%s: %+v %v", tt.raw, c, err)
		}
	}
}

func TestConfigEndpoint(t *testing.T) {
	g := newRig(t)
	if rec := g.do("PUT", "/_kigumi/config", `{"maxPerUser":3}`, nil, nil); rec.Code != http.StatusNoContent || g.s.config().MaxPerUser != 3 {
		t.Errorf("put: %d %s", rec.Code, rec.Body)
	}
	if rec := g.do("PUT", "/_kigumi/config", `{"maxPerUser":-1}`, nil, nil); rec.Code != http.StatusBadRequest {
		t.Errorf("bad put: %d", rec.Code)
	}
	if rec := g.do("PUT", "/_kigumi/config", `{"keyFile":"/nonexistent/key"}`, nil, nil); rec.Code != http.StatusBadRequest || g.s.config().MaxPerUser != 3 {
		t.Errorf("missing key file: %d %s", rec.Code, rec.Body)
	}
	if rec := g.do("GET", "/_kigumi/health", "", nil, nil); rec.Code != 200 {
		t.Errorf("health: %d", rec.Code)
	}
}

func TestUnconfigured(t *testing.T) {
	g := newRig(t)
	g.s.cfg = nil
	if rec := g.do("GET", "/_kigumi/health", "", nil, nil); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("health: %d", rec.Code)
	}
	rec := g.do("POST", "/_kigumi/cap/auth.v1/authenticate", `{"method":"GET","path":"/","host":"h","headers":{}}`, nil, nil)
	if rec.Code != http.StatusServiceUnavailable || errCode(t, rec) != "not_configured" {
		t.Errorf("authenticate: %d %s", rec.Code, rec.Body)
	}
	if rec := g.do("GET", "/api/tokens/tokens", "", &alice, nil); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("api: %d", rec.Code)
	}
}

func TestPluginToken(t *testing.T) {
	g := newRig(t)
	req, _ := http.NewRequest("GET", "/_kigumi/health", nil)
	req.Header.Set("Authorization", "Bearer wrong")
	rec := &recorder{header: http.Header{}}
	g.s.ServeHTTP(rec, req)
	if rec.code != http.StatusUnauthorized {
		t.Errorf("status %d", rec.code)
	}
}

type recorder struct {
	header http.Header
	code   int
}

func (r *recorder) Header() http.Header         { return r.header }
func (r *recorder) Write(b []byte) (int, error) { return len(b), nil }
func (r *recorder) WriteHeader(code int)        { r.code = code }

func TestAuthenticate(t *testing.T) {
	g := newRig(t)
	tok, _ := g.create(alice, `{"name":"ci","expiresInDays":1}`)
	if got := g.authenticate("Bearer " + tok); got != alice.sub {
		t.Errorf("token: %q", got)
	}
	if got := g.authenticate("bearer  " + tok + " "); got != alice.sub {
		t.Errorf("scheme in any case, spaces around: %q", got)
	}
	if got := g.authenticate("Basic abc", "Bearer "+tok); got != alice.sub {
		t.Errorf("second header: %q", got)
	}
	for _, h := range []string{"Bearer " + badChecksum(tok), "Bearer kgm_nope", "Basic " + tok, "Bearer other-token", tok} {
		if got := g.authenticate(h); got != "" {
			t.Errorf("%q recognised as %q", h, got)
		}
	}
	if got := g.authenticate(); got != "" {
		t.Errorf("no header: %q", got)
	}

	// The identity is the owner, delegated: core gives it their groups and
	// profile as it knows them now.
	body, _ := json.Marshal(map[string]any{"method": "GET", "path": "/", "host": "h", "headers": map[string]any{"Authorization": []string{"Bearer " + tok}}})
	rec := g.do("POST", "/_kigumi/cap/auth.v1/authenticate", string(body), nil, nil)
	if !strings.Contains(rec.Body.String(), `"delegated":true`) || strings.Contains(rec.Body.String(), "groups") || strings.Contains(rec.Body.String(), "email") {
		t.Errorf("identity %s", rec.Body)
	}

	if rec := g.do("POST", "/_kigumi/cap/auth.v1/authenticate", `{`, nil, nil); rec.Code != http.StatusBadRequest {
		t.Errorf("bad body: %d", rec.Code)
	}

	g.now = g.now.Add(24 * 60 * 60 * 1e9) // a day: expired
	if got := g.authenticate("Bearer " + tok); got != "" {
		t.Errorf("expired token recognised as %q", got)
	}
}

// badChecksum is tok with its last character changed, so its checksum fails.
func badChecksum(tok string) string {
	if strings.HasSuffix(tok, "x") {
		return tok[:len(tok)-1] + "y"
	}
	return tok[:len(tok)-1] + "x"
}

func TestConfigCLILifetime(t *testing.T) {
	for raw, want := range map[string]int{`{}`: 90, `{"maxLifetimeDays":30}`: 30, `{"cliLogin":{"maxLifetimeDays":7}}`: 7, `{"maxLifetimeDays":30,"cliLogin":{"maxLifetimeDays":30}}`: 30} {
		if c, err := parseConfig([]byte(raw)); err != nil || c.CLILogin.MaxLifetimeDays != want {
			t.Errorf("%s: %+v %v, want %d", raw, c, err, want)
		}
	}
	for _, raw := range []string{`{"maxLifetimeDays":30,"cliLogin":{"maxLifetimeDays":31}}`, `{"cliLogin":{"maxLifetimeDays":0}}`} {
		if _, err := parseConfig([]byte(raw)); err == nil || !strings.Contains(err.Error(), "cliLogin.maxLifetimeDays") {
			t.Errorf("%s: %v", raw, err)
		}
	}
}
