package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// marker is every value in every Vault of these tests: it must never be in
// anything the plugin writes.
const marker = "MARKER-s3cr3t-value"

// fakeVault answers as Vault 2.2 does what the plugin asks: TestRealVault
// runs the same tests against a real one. Reading a value fails the test.
type fakeVault struct {
	t   *testing.T
	srv *httptest.Server

	mu       sync.Mutex
	secrets  map[string]map[string]any // by whole path: its metadata's data and its subkeys
	roles    map[string]fakeRole
	tokens   map[string]string // to its role
	n        int
	down     int                 // a status every call gets
	fail     map[string]int      // a status by path
	logins   int                 // how many
	revoked  int                 // how many
	jwt      string              // what logins must bring
	lease    int                 // seconds
	health   int                 // sys/health's status
	requests []string            // method and path of each call
	headers  []http.Header       // of each call
	mounts   map[string][]string // type and version
}

// fakeRole can see metadata under see, and values at or under values.
type fakeRole struct{ see, values, destroy []string }

func newFakeVault(t *testing.T) *fakeVault {
	f := &fakeVault{t: t, secrets: map[string]map[string]any{}, tokens: map[string]string{}, fail: map[string]int{}, jwt: "test-jwt", lease: 3600, health: 200,
		mounts: map[string][]string{"secret": {"kv", "2"}, "old": {"kv", "1"}, "transit": {"transit", ""}},
		roles: map[string]fakeRole{
			"kigumi-payments": {see: []string{"teams/payments"}},
			"kigumi-checkout": {see: []string{"teams/checkout"}},
			"too-strong":      {see: []string{"teams/payments"}, values: []string{"teams/payments"}},
			"one-too-many":    {see: []string{"teams/payments"}, values: []string{"teams/payments/prod/github"}},
			"blind":           {},
			"destroyer":       {see: []string{"teams/payments"}, destroy: []string{"teams/payments"}},
			"deep":            {see: []string{"teams/payments"}, values: []string{"teams/payments/prod"}},
		}}
	f.srv = httptest.NewServer(f)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeVault) set(fn func()) { f.mu.Lock(); defer f.mu.Unlock(); fn() }

func under(p string, in []string) bool {
	return slices.ContainsFunc(in, func(d string) bool { return p == d || strings.HasPrefix(p, d+"/") })
}

func (f *fakeVault) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := strings.TrimPrefix(r.URL.EscapedPath(), "/v1/")
	f.requests = append(f.requests, r.Method+" "+p)
	f.headers = append(f.headers, r.Header.Clone())
	say := func(code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(v)
	}
	refuse := func(code int, msgs ...string) { say(code, map[string]any{"errors": append([]string{}, msgs...)}) }
	body, _ := io.ReadAll(r.Body)
	if p == "sys/health" {
		say(f.health, map[string]any{})
		return
	}
	if f.down != 0 {
		refuse(f.down, marker)
		return
	}
	if strings.HasPrefix(p, "auth/jwt/login") {
		var in struct{ Role, JWT string }
		json.Unmarshal(body, &in)
		f.logins++
		if _, ok := f.roles[in.Role]; !ok || in.JWT != f.jwt {
			refuse(400, "role \""+in.Role+"\" could not be found")
			return
		}
		f.n++
		tok := fmt.Sprintf("hvs.%d", f.n)
		f.tokens[tok] = in.Role
		say(200, map[string]any{"auth": map[string]any{"client_token": tok, "lease_duration": f.lease}})
		return
	}
	tok := r.Header.Get("X-Vault-Token")
	rn, ok := f.tokens[tok]
	if !ok {
		refuse(403, "2 errors occurred:\n\t* permission denied\n\t* invalid token\n\n")
		return
	}
	role := f.roles[rn]
	const denied = "1 error occurred:\n\t* permission denied\n\n"
	switch {
	case p == "auth/token/lookup-self":
		say(200, map[string]any{"data": map[string]any{}})
	case p == "auth/token/revoke-self":
		delete(f.tokens, tok)
		f.revoked++
		w.WriteHeader(204)
	case p == "sys/capabilities-self":
		var in struct{ Paths []string }
		json.Unmarshal(body, &in)
		data := map[string]any{}
		for _, q := range in.Paths {
			caps := []string{"deny"}
			_, rest, _ := strings.Cut(q, "/")
			part, at, _ := strings.Cut(rest, "/")
			at = strings.TrimSuffix(at, "/")
			switch {
			case under(at, role.destroy) && part == "metadata":
				caps = []string{"delete", "list", "read"}
			case under(at, role.destroy) && part == "destroy":
				caps = []string{"update"}
			case part == "metadata" && under(at, role.see):
				caps = []string{"list", "read"}
			case part == "subkeys" && under(at, role.see), part == "data" && under(at, role.values):
				caps = []string{"read"}
			}
			data[q] = caps
		}
		say(200, map[string]any{"data": data})
	case strings.HasPrefix(p, "sys/internal/ui/mounts/"):
		m, _, _ := strings.Cut(strings.TrimPrefix(p, "sys/internal/ui/mounts/"), "/")
		if f.mounts[m] == nil {
			refuse(403, "preflight capability check returned 403")
			return
		}
		say(200, map[string]any{"data": map[string]any{"path": m + "/", "type": f.mounts[m][0], "options": map[string]string{"version": f.mounts[m][1]}}})
	default:
		m, rest, _ := strings.Cut(p, "/")
		part, at, _ := strings.Cut(rest, "/")
		at, _ = url.PathUnescape(strings.TrimSuffix(at, "/"))
		if part == "data" || m != "secret" {
			f.t.Errorf("the plugin asked for a value: %s %s", r.Method, p)
			refuse(403, denied)
			return
		}
		if f.mounts[m] == nil {
			refuse(404, "no handler for route")
			return
		}
		if c := f.fail[at]; c != 0 {
			refuse(c, marker)
			return
		}
		if !under(at, role.see) {
			refuse(403, denied)
			return
		}
		if r.URL.Query().Get("list") == "true" {
			keys := map[string]bool{}
			for s := range f.secrets {
				if in, ok := strings.CutPrefix(s, at+"/"); ok {
					name, _, deeper := strings.Cut(in, "/")
					if deeper {
						name += "/"
					}
					keys[name] = true
				}
			}
			if len(keys) == 0 {
				refuse(404)
				return
			}
			var ks []string
			for k := range keys {
				ks = append(ks, k)
			}
			say(200, map[string]any{"data": map[string]any{"keys": ks}})
			return
		}
		s := f.secrets[at]
		switch {
		case s == nil:
			refuse(404)
		case part == "metadata":
			say(200, map[string]any{"data": s["metadata"]})
		case part == "subkeys" && s["subkeys"] == nil:
			say(404, map[string]any{"data": map[string]any{"subkeys": nil}})
		case part == "subkeys":
			say(200, map[string]any{"data": map[string]any{"subkeys": s["subkeys"]}})
		default:
			refuse(404)
		}
	}
}

// put writes a secret as Vault keeps it. deletion is the current version's.
func (f *fakeVault) put(path string, custom map[string]string, deletion string, props ...string) {
	const at = "2026-12-01T10:00:00.123456789Z"
	sub := map[string]any{}
	for _, p := range props {
		sub[p] = nil
	}
	s := map[string]any{"metadata": map[string]any{"created_time": "2026-11-01T10:00:00.5Z", "current_version": 2, "custom_metadata": custom,
		"versions": map[string]any{"1": map[string]any{"created_time": "2026-11-01T10:00:00.5Z", "deletion_time": "", "destroyed": true},
			"2": map[string]any{"created_time": at, "deletion_time": deletion, "destroyed": false}}}}
	if end, err := time.Parse(time.RFC3339, deletion); deletion == "" || err == nil && end.After(time.Now()) {
		s["subkeys"] = sub
	}
	f.set(func() { f.secrets[path] = s })
}

// fill has the secrets the tests ask about.
func (f *fakeVault) fill() {
	f.put("teams/payments/prod/github", map[string]string{"rotate-by": "2027-01-01", "note": marker}, "", "token", "user")
	f.put("teams/payments/prod/github/app", nil, "", "id")
	f.put("teams/payments/prod/gone", nil, "2026-12-02T00:00:00Z")
	f.put("teams/payments/prod/ending", nil, "2999-01-01T00:00:00Z", "token")
	f.put("teams/payments/prod/odd name?#%", nil, "", "token")
	f.put("teams/payments/dev/db", nil, "", "password")
	f.put("teams/checkout/prod/stripe", nil, "", "key")
	f.put("teams/payments-eu/x", nil, "", "key")
	f.set(func() {
		f.secrets["teams/payments/prod/empty"] = map[string]any{"metadata": map[string]any{"created_time": "2026-11-01T10:00:00Z", "current_version": 0, "versions": map[string]any{}}}
	})
}
