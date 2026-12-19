package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/auditsink"
	"kigumi.sadman.xyz/kigumi/spec/plugintest"
)

const testToken = "test-token"

var contracts = plugintest.New(testToken).Provides("audit-sink.v1").Config("README.md")

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.DiscardHandler))
	os.Exit(contracts.Main(m))
}

const pubKey = "-----BEGIN PUBLIC KEY-----\nMCowBQYDK2VwAyEAtest\n-----END PUBLIC KEY-----\n"

func event(seq int) string {
	return fmt.Sprintf(`{"id":"01J%d","time":"2026-03-04T05:06:07Z","type":"core.plugin.restart","outcome":"success","severity":"medium","emitter":{"name":"core","instance":"kigumi-0","seq":%d},"hash":"h%d"}`, seq, seq, seq)
}

func batch(first, n int, keys bool) string {
	var evs []string
	for i := range n {
		evs = append(evs, event(first+i))
	}
	k := ""
	if keys {
		b, _ := json.Marshal(map[string]string{"0123456789abcdef": pubKey})
		k = `,"keys":` + string(b)
	}
	return fmt.Sprintf(`{"instance":"kigumi-0","first":%d,"last":%d,"events":[%s]%s}`, first, first+n-1, strings.Join(evs, ","), k)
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

func keyFiles(t *testing.T) (string, string) {
	dir := t.TempDir()
	id, secret := filepath.Join(dir, "id"), filepath.Join(dir, "secret")
	os.WriteFile(id, []byte("AKIDTEST\n"), 0o600)
	os.WriteFile(secret, []byte("s3cret\n"), 0o600)
	return id, secret
}

func configured(t *testing.T, cfg map[string]any) *auditsink.Server {
	t.Helper()
	s := auditsink.NewServer(plugin, "", testToken)
	b := mustJSON(cfg)
	if rec := do(s, "PUT", "/_kigumi/config", string(b)); rec.Code != http.StatusNoContent {
		t.Fatalf("config: %d %s", rec.Code, rec.Body)
	}
	return s
}

func baseConfig(t *testing.T, f *fakeS3) map[string]any {
	id, secret := keyFiles(t)
	return map[string]any{"endpoint": f.URL, "region": "us-east-1", "bucket": "audit", "pathStyle": true, "accessKeyFile": id, "secretKeyFile": secret}
}

// Each batch is one object of the events as written, named by instance,
// day and seqs, locked; the checkpoint key is kept once beside them.
func TestKeep(t *testing.T) {
	f := newFakeS3(t, "audit", true)
	cfg := baseConfig(t, f)
	cfg["objectLock"] = map[string]any{"mode": "compliance", "retainDays": 2555}
	cfg["encryption"] = "s3"
	s := configured(t, cfg)
	if rec := do(s, "POST", auditsink.EventsPath, batch(1, 3, true)); rec.Code != http.StatusNoContent {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec := do(s, "POST", auditsink.EventsPath, batch(4, 1, true)); rec.Code != http.StatusNoContent {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	name := "kigumi-audit/kigumi-0/2026/03/04/00000000000000000001-00000000000000000003.jsonl"
	o, ok := f.object(name)
	if !ok {
		t.Fatalf("no %s in %v", name, f.puts)
	}
	if o.body != event(1)+"\n"+event(2)+"\n"+event(3)+"\n" {
		t.Errorf("body %q", o.body)
	}
	until, err := time.Parse(time.RFC3339, o.header.Get("X-Amz-Object-Lock-Retain-Until-Date"))
	if o.header.Get("X-Amz-Object-Lock-Mode") != "COMPLIANCE" || err != nil || time.Until(until) < 2554*24*time.Hour {
		t.Errorf("lock %q until %q", o.header.Get("X-Amz-Object-Lock-Mode"), o.header.Get("X-Amz-Object-Lock-Retain-Until-Date"))
	}
	if o.header.Get("X-Amz-Server-Side-Encryption") != "AES256" || o.header.Get("X-Amz-Meta-Kigumi-First") != "1" {
		t.Errorf("headers %v", o.header)
	}
	if h := o.header.Get("X-Amz-Object-Lock-Legal-Hold"); h != "" {
		t.Errorf("legal hold %q unasked", h)
	}

	// With legalHold, each new object is held too.
	cfg["legalHold"] = true
	s = configured(t, cfg)
	if rec := do(s, "POST", auditsink.EventsPath, batch(5, 1, true)); rec.Code != http.StatusNoContent {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if o, ok := f.object("kigumi-audit/kigumi-0/2026/03/04/00000000000000000005-00000000000000000005.jsonl"); !ok || o.header.Get("X-Amz-Object-Lock-Legal-Hold") != "ON" {
		t.Errorf("held object %v %v (%v)", ok, o.header, f.puts)
	}
	if k, ok := f.object("kigumi-audit/kigumi-0/keys/0123456789abcdef.pem"); !ok || k.body != pubKey {
		t.Errorf("key %v %q", ok, k.body)
	}
	keyPuts := 0
	for _, p := range f.puts {
		if strings.Contains(p, "/keys/") {
			keyPuts++
		}
	}
	if keyPuts != 1 {
		t.Errorf("the key put %d times", keyPuts)
	}
}

// What the store does not take, core sends again; Check finds a bucket
// With schema ocsf, objects end in .ocsf.jsonl and hold OCSF events, each
// with the event whole; the keys are kept beside them all the same.
func TestKeepOCSF(t *testing.T) {
	f := newFakeS3(t, "audit", true)
	cfg := baseConfig(t, f)
	cfg["schema"] = "ocsf"
	s := configured(t, cfg)
	if rec := do(s, "POST", auditsink.EventsPath, batch(1, 2, true)); rec.Code != http.StatusNoContent {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	o, ok := f.object("kigumi-audit/kigumi-0/2026/03/04/00000000000000000001-00000000000000000002.ocsf.jsonl")
	if !ok {
		t.Fatalf("no OCSF object in %v", f.puts)
	}
	lines := strings.Split(strings.TrimSuffix(o.body, "\n"), "\n")
	if len(lines) != 2 || !strings.Contains(lines[1], `"class_uid":`) || !strings.Contains(lines[1], `"kigumi":`+event(2)) {
		t.Errorf("body %q", o.body)
	}
	if _, ok := f.object("kigumi-audit/kigumi-0/keys/0123456789abcdef.pem"); !ok {
		t.Error("the checkpoint key is not kept beside OCSF objects")
	}
}

// without Object Lock when objectLock asks for it.
func TestNotKept(t *testing.T) {
	f := newFakeS3(t, "audit", false)
	cfg := baseConfig(t, f)
	cfg["objectLock"] = map[string]any{"mode": "governance", "retainDays": 30}
	s := configured(t, cfg)
	if rec := do(s, "POST", auditsink.EventsPath, batch(1, 1, false)); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("a locked put to a bucket without Object Lock: %d", rec.Code)
	}
	k, _ := configure(mustJSON(cfg))
	if err := k.Check(t.Context()); err == nil || !strings.Contains(err.Error(), "Object Lock") {
		t.Errorf("check: %v", err)
	}
	delete(cfg, "objectLock")
	f.fail = true
	s = configured(t, cfg)
	if rec := do(s, "POST", auditsink.EventsPath, batch(1, 1, false)); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("a store that slows down: %d", rec.Code)
	}
	cfg["bucket"] = "other"
	k, _ = configure(mustJSON(cfg))
	if err := k.Check(t.Context()); err == nil {
		t.Error("a bucket that is not there passed the check")
	}
	if rec := do(s, "GET", "/_kigumi/health", ""); rec.Code != http.StatusOK {
		t.Errorf("health: %d", rec.Code)
	}
	if rec := do(s, "GET", "/_kigumi/manifest", ""); rec.Code != http.StatusOK {
		t.Errorf("manifest: %d", rec.Code)
	}
}

// Keys are read at each request: new ones take effect without a restart.
func TestKeyRotation(t *testing.T) {
	f := newFakeS3(t, "audit", false)
	cfg := baseConfig(t, f)
	s := configured(t, cfg)
	os.WriteFile(cfg["accessKeyFile"].(string), []byte("AKIDOTHER\n"), 0o600)
	if rec := do(s, "POST", auditsink.EventsPath, batch(1, 1, false)); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("with keys the store refuses: %d", rec.Code)
	}
	os.WriteFile(cfg["accessKeyFile"].(string), []byte("AKIDTEST\n"), 0o600)
	if rec := do(s, "POST", auditsink.EventsPath, batch(1, 1, false)); rec.Code != http.StatusNoContent {
		t.Errorf("with the keys back: %d %s", rec.Code, rec.Body)
	}
}

// mustJSON is a config as core sends it: with the defaults of the config
// schema filled in, recursing into objects (internal/manifest in core).
func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	var m map[string]any
	if json.Unmarshal(b, &m) == nil {
		withDefaults(configSchema, m)
		b, _ = json.Marshal(m)
	}
	return b
}

func withDefaults(schema, obj map[string]any) {
	props, _ := schema["properties"].(map[string]any)
	for name, p := range props {
		ps, _ := p.(map[string]any)
		if d, ok := ps["default"]; ok {
			if _, set := obj[name]; !set {
				obj[name] = d
			}
		}
		if sub, ok := obj[name].(map[string]any); ok {
			withDefaults(ps, sub)
		}
	}
}

func TestConfig(t *testing.T) {
	for cfg, want := range map[string]string{
		`{"bucket":"audit","endpoint":"http://s3.example.com"}`:    "must be https",
		`{"bucket":"audit","endpoint":"https://s3.example.com/x"}`: "without a path",
		`{"bucket":"Audit"}`:                                                   "not a bucket name",
		`{"bucket":"audit","prefix":"/x"}`:                                     "prefix",
		`{"bucket":"audit","accessKeyFile":"a"}`:                               "go together",
		`{"bucket":"audit","objectLock":{"mode":"legal","retainDays":1}}`:      "objectLock",
		`{"bucket":"audit","objectLock":{"mode":"compliance","retainDays":0}}`: "objectLock",
		`{"bucket":"audit","encryption":"sse"}`:                                "encryption",
		`{"bucket":"audit","kmsKeyId":"k"}`:                                    "kmsKeyId goes with",
		`{"bucket":"audit","schema":"parquet"}`:                                `schema "parquet"`,
		`{"bucket":"audit","accessKeyFile":"/nope","secretKeyFile":"/nope"}`:   "nope",
	} {
		if _, err := configure([]byte(cfg)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", cfg, err)
		}
	}
	if _, err := configure([]byte(`{"bucket":"audit","encryption":"kms","kmsKeyId":"arn:aws:kms:eu-central-1:1:key/x"}`)); err != nil {
		t.Error(err)
	}
}

func TestManifest(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := auditsink.Main(plugin, []string{"--manifest"}, func(string) string { return "" }, &out, &errOut); code != 0 || !strings.Contains(out.String(), `"audit-sink.v1"`) {
		t.Fatalf("exit %d: %s %s", code, out.String(), errOut.String())
	}
}
