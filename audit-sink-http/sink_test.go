package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/auditsink"
	"kigumi.sadman.xyz/kigumi/spec/plugintest"
)

const testToken = "test-token"

var contracts = plugintest.New(testToken).Provides("audit-sink.v1").Config("README.md")

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.DiscardHandler))
	os.Exit(contracts.Main(m))
}

// service is a log service that keeps what it is posted and answers with
// answer.
type service struct {
	*httptest.Server
	mu     sync.Mutex
	bodies [][]byte
	hdrs   []http.Header
	answer func(w http.ResponseWriter, body []byte)
}

func newService(t *testing.T) *service {
	s := &service{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.bodies = append(s.bodies, body)
		s.hdrs = append(s.hdrs, r.Header.Clone())
		answer := s.answer
		s.mu.Unlock()
		if answer != nil {
			answer(w, body)
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func event(seq int) string {
	return fmt.Sprintf(`{"id":"01J%d","time":"2026-01-01T00:00:00Z","type":"core.plugin.restart","outcome":"success","severity":"medium","emitter":{"name":"core","instance":"kigumi-0","seq":%d},"hash":"h%d"}`, seq, seq, seq)
}

func batch(first, n int) string {
	var evs []string
	for i := range n {
		evs = append(evs, event(first+i))
	}
	return fmt.Sprintf(`{"instance":"kigumi-0","first":%d,"last":%d,"events":[%s]}`, first, first+n-1, strings.Join(evs, ","))
}

// newPlugin configures the plugin with cfg, through core's config push.
func newPlugin(t *testing.T, cfg map[string]any) *auditsink.Server {
	t.Helper()
	s := auditsink.NewServer(plugin, "", testToken)
	b, _ := json.Marshal(cfg)
	if rec := do(s, "PUT", "/_kigumi/config", string(b)); rec.Code != http.StatusNoContent {
		t.Fatalf("config: %d %s", rec.Code, rec.Body)
	}
	return s
}

func do(s *auditsink.Server, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("X-Kigumi-Caller", "kigumi")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	contracts.Handler(s).ServeHTTP(rec, req)
	return rec
}

func tokenFile(t *testing.T, v string) string {
	p := filepath.Join(t.TempDir(), "token")
	os.WriteFile(p, []byte(v+"\n"), 0o600)
	return p
}

func TestFormats(t *testing.T) {
	for _, tc := range []struct {
		format, auth string
		check        func(t *testing.T, body []byte)
	}{
		{formatJSONLines, "Bearer s3cret", func(t *testing.T, body []byte) {
			lines := strings.Split(strings.TrimSuffix(string(body), "\n"), "\n")
			if len(lines) != 2 || lines[1] != event(2) {
				t.Errorf("lines %q", lines)
			}
		}},
		{formatSplunk, "Splunk s3cret", func(t *testing.T, body []byte) {
			dec := json.NewDecoder(bytes.NewReader(body))
			var e struct {
				Host, Source, Sourcetype string
				Index                    string
				Time                     float64
				Event                    json.RawMessage
			}
			if err := dec.Decode(&e); err != nil || e.Host != "kigumi-0" || e.Sourcetype != "kigumi:audit" || e.Index != "audit" || e.Time != 1767225600 || string(e.Event) != event(1) {
				t.Errorf("%+v %v", e, err)
			}
		}},
		{formatElastic, "ApiKey s3cret", func(t *testing.T, body []byte) {
			lines := strings.Split(strings.TrimSuffix(string(body), "\n"), "\n")
			if len(lines) != 4 || lines[0] != `{"create":{"_id":"01J1","_index":"audit"}}` || lines[1] != event(1) {
				t.Errorf("lines %q", lines)
			}
		}},
		{formatDatadog, "", func(t *testing.T, body []byte) {
			var entries []map[string]string
			if err := json.Unmarshal(body, &entries); err != nil || len(entries) != 2 || entries[0]["message"] != event(1) ||
				entries[0]["ddsource"] != "kigumi" || !strings.Contains(entries[0]["ddtags"], "audit_type:core.plugin.restart") {
				t.Errorf("%v %v", entries, err)
			}
		}},
	} {
		t.Run(tc.format, func(t *testing.T) {
			svc := newService(t)
			if tc.format == formatElastic {
				svc.answer = func(w http.ResponseWriter, _ []byte) { io.WriteString(w, `{"errors":false,"items":[]}`) }
			}
			s := newPlugin(t, map[string]any{"url": svc.URL, "format": tc.format, "tokenFile": tokenFile(t, "s3cret"), "index": "audit"})
			if rec := do(s, "POST", auditsink.EventsPath, batch(1, 2)); rec.Code != http.StatusNoContent {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
			h := svc.hdrs[0]
			if tc.auth != "" && h.Get("Authorization") != tc.auth || tc.format == formatDatadog && h.Get("DD-API-KEY") != "s3cret" {
				t.Errorf("credential: %v", h)
			}
			tc.check(t, svc.bodies[0])
		})
	}
}

// With schema ocsf, each format carries OCSF events, the event whole in
// each; Splunk files them under a sourcetype of their own.
func TestSchemaOCSF(t *testing.T) {
	for _, format := range formats {
		t.Run(format, func(t *testing.T) {
			svc := newService(t)
			if format == formatElastic {
				svc.answer = func(w http.ResponseWriter, _ []byte) { io.WriteString(w, `{"errors":false,"items":[]}`) }
			}
			s := newPlugin(t, map[string]any{"url": svc.URL, "format": format, "schema": "ocsf"})
			if rec := do(s, "POST", auditsink.EventsPath, batch(1, 2)); rec.Code != http.StatusNoContent {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
			body := string(svc.bodies[0])
			if format == formatDatadog { // each event a string in message
				var entries []struct{ Message string }
				json.Unmarshal(svc.bodies[0], &entries)
				body = ""
				for _, e := range entries {
					body += e.Message + "\n"
				}
			}
			if strings.Count(body, `"class_uid":6003`) != 2 || !strings.Contains(body, `"kigumi":`+event(2)) {
				t.Errorf("not OCSF with the event whole: %s", body)
			}
			if format == formatSplunk && !strings.Contains(body, `"sourcetype":"kigumi:audit:ocsf"`) {
				t.Errorf("sourcetype: %s", body)
			}
			if format == formatElastic && !strings.HasPrefix(body, `{"create":{"_id":"01J1"`) {
				t.Errorf("_id is not the event's: %s", body)
			}
		})
	}
}

// What the service does not take, core sends again: an error answer, a
// _bulk with failed items (one created before is taken), a collector code.
func TestNotTaken(t *testing.T) {
	svc := newService(t)
	s := newPlugin(t, map[string]any{"url": svc.URL, "format": formatElastic})
	for _, tc := range []struct {
		answer string
		code   int
		want   int
	}{
		{`{"error":"index read-only"}`, 403, http.StatusServiceUnavailable},
		{`{"errors":true,"items":[{"create":{"_id":"01J1","status":409}},{"create":{"_id":"01J2","status":201}}]}`, 200, http.StatusNoContent},
		{`{"errors":true,"items":[{"create":{"_id":"01J1","status":201}},{"create":{"_id":"01J2","status":400,"error":{"type":"mapper_parsing_exception"}}}]}`, 200, http.StatusServiceUnavailable},
	} {
		svc.mu.Lock()
		svc.answer = func(w http.ResponseWriter, _ []byte) { w.WriteHeader(tc.code); io.WriteString(w, tc.answer) }
		svc.mu.Unlock()
		if rec := do(s, "POST", auditsink.EventsPath, batch(1, 2)); rec.Code != tc.want {
			t.Errorf("%s: %d %s", tc.answer, rec.Code, rec.Body)
		}
	}
	hec := newService(t)
	hec.answer = func(w http.ResponseWriter, _ []byte) { io.WriteString(w, `{"text":"Incorrect index","code":7}`) }
	s = newPlugin(t, map[string]any{"url": hec.URL, "format": formatSplunk})
	if rec := do(s, "POST", auditsink.EventsPath, batch(1, 1)); rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "code 7") {
		t.Errorf("hec: %d %s", rec.Code, rec.Body)
	}
}

// A redirect is not followed: it would carry the credential elsewhere.
func TestNoRedirect(t *testing.T) {
	other := newService(t)
	svc := newService(t)
	svc.answer = func(w http.ResponseWriter, _ []byte) {
		w.Header().Set("Location", other.URL)
		w.WriteHeader(http.StatusTemporaryRedirect)
	}
	s := newPlugin(t, map[string]any{"url": svc.URL, "tokenFile": tokenFile(t, "s3cret")})
	if rec := do(s, "POST", auditsink.EventsPath, batch(1, 1)); rec.Code != http.StatusServiceUnavailable || len(other.bodies) != 0 {
		t.Errorf("%d, %d posts elsewhere", rec.Code, len(other.bodies))
	}
}

// The credential is read for each send: a new one takes effect at once.
func TestTokenRotation(t *testing.T) {
	svc := newService(t)
	f := tokenFile(t, "one")
	s := newPlugin(t, map[string]any{"url": svc.URL, "tokenFile": f})
	do(s, "POST", auditsink.EventsPath, batch(1, 1))
	os.WriteFile(f, []byte("two\n"), 0o600)
	do(s, "POST", auditsink.EventsPath, batch(2, 1))
	if a, b := svc.hdrs[0].Get("Authorization"), svc.hdrs[1].Get("Authorization"); a != "Bearer one" || b != "Bearer two" {
		t.Errorf("%q then %q", a, b)
	}
}

func TestConfig(t *testing.T) {
	for cfg, want := range map[string]string{
		`{"url":"http://logs.example.com/in"}`:                   "must be https",
		`{"url":"https://u:p@logs.example.com/in"}`:              "must not hold credentials",
		`{"url":"https://logs.example.com","format":"gelf"}`:     "is not one of",
		`{"url":"https://logs.example.com","tokenFile":"/nope"}`: "tokenFile",
		`{"url":"https://logs.example.com","timeoutSeconds":0}`:  "timeoutSeconds",
		`{"url":"https://logs.example.com","extra":1}`:           "unknown field",
		`{"url":"https://logs.example.com","schema":"cef"}`:      `schema "cef"`,
		`{}`: "is not an http(s) URL",
	} {
		if _, err := configure([]byte(cfg)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", cfg, err)
		}
	}
	for _, ok := range []string{`{"url":"http://127.0.0.1:9/in"}`, `{"url":"http://localhost/in"}`, `{"url":"https://logs.example.com/in"}`} {
		if _, err := configure([]byte(ok)); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
}

func TestManifest(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := auditsink.Main(plugin, []string{"--manifest"}, func(k string) string { return map[string]string{"KIGUMI_PLUGIN_NAME": "renamed"}[k] }, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if !strings.Contains(out.String(), `"name": "renamed"`) || !strings.Contains(out.String(), `"audit-sink.v1"`) {
		t.Errorf("%s", out.String())
	}
	s := auditsink.NewServer(plugin, "", testToken)
	if rec := do(s, "GET", "/_kigumi/manifest", ""); rec.Code != 200 {
		t.Errorf("manifest: %d", rec.Code)
	}
	if rec := do(s, "GET", "/_kigumi/health", ""); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("health before config: %d", rec.Code)
	}
}
