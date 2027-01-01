package toolprojects

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/health"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/metrics"
)

var tool = Tool{Name: "Some-Tool", Key: "name", Project: regexp.MustCompile(`^[a-z-]{1,40}$`), Limit: regexp.MustCompile(`^[a-z*-]{1,40}$`), Invalid: "This is no name."}

type data struct {
	For []string
	N   int
}

// world is a catalog and a tool, as Projects sees them.
type world struct {
	p        *Projects[data]
	dir      string
	mu       sync.Mutex
	entities map[string]string
	later    time.Duration
	reads    map[string]int
	told     []string
	fail     error
	n        int
}

func (wd *world) lock(f func()) {
	wd.mu.Lock()
	defer wd.mu.Unlock()
	f()
}

func entity(kind, name, owner, more string) string {
	return `{"apiVersion": "kigumi/v1", "kind": "` + kind + `", "metadata": {"name": "` + name + `", "namespace": "default"}, "spec": {"owner": "group:default/` + owner + `"}` + more + `}`
}

func newWorld(t *testing.T, change func(*Options[data])) *world {
	wd := &world{dir: t.TempDir(), reads: map[string]int{}, entities: map[string]string{
		"component:default/web":      entity("Component", "web", "payments", ""),
		"component:default/evil":     strings.Replace(entity("Component", "evil", "payments", ""), `"namespace"`, `"annotations": {"kigumi/project.sometool": "orders-api"}, "namespace"`, 1),
		"component:default/other":    strings.Replace(entity("Component", "other", "payments", ""), `"namespace"`, `"annotations": {"kigumi/project.sometool": "payments-web"}, "namespace"`, 1),
		"instance:default/web-prod":  entity("Instance", "web-prod", "payments", `, "relations": [{"type": "instanceOf", "targetRef": "component:default/web"}]`),
		"instance:default/lost-prod": entity("Instance", "lost-prod", "payments", `, "relations": [{"type": "instanceOf", "targetRef": "component:default/lost"}]`),
	}}
	core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		wd.mu.Lock()
		defer wd.mu.Unlock()
		const entities = "/_kigumi/cap/catalog.v1/entities/"
		switch p := r.URL.Path; {
		case p == entities+"query":
			var items []string
			for _, e := range wd.entities {
				items = append(items, e)
			}
			fmt.Fprintf(w, `{"items": [%s], "total": %d, "complete": true}`, strings.Join(items, ","), len(items))
		case wd.entities[strings.Replace(strings.TrimPrefix(p, entities), "/", ":", 1)] != "":
			w.Write([]byte(wd.entities[strings.Replace(strings.TrimPrefix(p, entities), "/", ":", 1)]))
		default:
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"error": {"code": "not_found", "message": "none"}}`))
		}
	}))
	t.Cleanup(core.Close)
	o := Options[data]{Plugin: "sometool", Tool: tool, Health: &health.Conditions{}, Metrics: metrics.New("sometool"), About: "data",
		Catalog: func() *catalog.Client { return &catalog.Client{Core: core.URL, Token: "t", HTTP: core.Client()} },
		Hook: Hook{Signature: "X-Sign", Token: "X-Token", Project: func(b []byte) (string, error) {
			if string(b) == "nothing" {
				return "", ErrIgnore
			}
			p, _, _ := strings.Cut(string(b), " ")
			return p, nil
		}},
		Events: func(refs []string) []events.Event {
			wd.lock(func() { wd.told = append(wd.told, refs...) })
			return nil
		},
		Now: func() time.Time {
			wd.mu.Lock()
			defer wd.mu.Unlock()
			return time.Now().Add(wd.later)
		},
		Timing: Timing{ReadEvery: time.Hour, RetryMin: 5 * time.Millisecond, RetryMax: 20 * time.Millisecond, NoteEvery: 10 * time.Millisecond}}
	if change != nil {
		change(&o)
	}
	wd.p = New(o)
	wd.p.Connect(core.URL, "t")
	wd.p.Configure(wd.config(t))
	t.Cleanup(wd.p.Stop)
	return wd
}

func (wd *world) config(t *testing.T) Config[data] {
	rules, err := ParseRules([]RuleConfig{{Match: &entitymatch.Match{Kinds: []string{"component", "instance"}}, Project: "{spec.owner|name}-{name}", Limits: []string{"{spec.owner|name}-*"}}}, []string{"main"}, tool)
	if err != nil {
		t.Fatal(err)
	}
	return Config[data]{Servers: []Server{{ID: "main", Title: "Main", Secret: "hook"}}, Rules: rules, SecretsDir: wd.dir,
		Read: func(_ context.Context, server, project string, entities []string) (*data, error) {
			wd.mu.Lock()
			defer wd.mu.Unlock()
			wd.reads[project]++
			if wd.fail != nil {
				return nil, wd.fail
			}
			if project != "payments-web" {
				return nil, nil
			}
			return &data{For: entities, N: wd.n}, nil
		}}
}

func (wd *world) read(project string) (n int) {
	wd.lock(func() { n = wd.reads[project] })
	return n
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal("never: " + what)
}

// state is what is known of ref's project once it was tried.
func (wd *world) state(t *testing.T, ref string) (*Target, State[data]) {
	t.Helper()
	f, err := wd.p.Resolve(t.Context(), ref)
	if err != nil || f.Target == nil {
		t.Fatal(ref, err, f)
	}
	var s State[data]
	eventually(t, "the project of "+ref, func() bool { s = wd.p.Look(f.Target); return s.Tried })
	return f.Target, s
}

// A project of somebody else is never asked for, and is told of as one that
// isn't there.
func TestLimits(t *testing.T) {
	wd := newWorld(t, nil)
	if _, s := wd.state(t, "component:default/web"); s.Data == nil {
		t.Errorf("%+v", s)
	}
	target, s := wd.state(t, "component:default/evil")
	if !s.Missing || wd.read("orders-api") != 0 || !strings.Contains(target.NotFound(), "Main has no project orders-api") {
		t.Errorf("%+v %+v", target, s)
	}
	if f, err := wd.p.Resolve(t.Context(), "component:default/gone"); err != nil || f.Selected {
		t.Error(f, err)
	}
}

// An instance has the project of what it is one of, and none of its own.
func TestInstances(t *testing.T) {
	wd := newWorld(t, func(o *Options[data]) { o.Instances = true })
	go wd.p.Run(t.Context())
	target, s := wd.state(t, "instance:default/web-prod")
	if target.Project != "payments-web" || s.Data == nil {
		t.Errorf("%+v %+v", target, s)
	}
	if f, err := wd.p.Resolve(t.Context(), "instance:default/lost-prod"); err != nil || f.Selected {
		t.Error(f, err)
	}
	eventually(t, "ready", wd.p.Ready)
	if wd.p.get("instance:default/web-prod") != nil || wd.read("payments-web-prod") != 0 {
		t.Error("the instance has a project of its own")
	}
	before := wd.read("payments-web")
	wd.p.entities.Enqueue("instance:default/web-prod") // it changed, such as its deployment
	eventually(t, "its project read again", func() bool { return wd.read("payments-web") > before })
}

// With ByEntity, a project is read again for an entity it wasn't read for.
func TestByEntity(t *testing.T) {
	wd := newWorld(t, func(o *Options[data]) { o.ByEntity = true })
	if _, s := wd.state(t, "component:default/web"); !slices.Equal(s.Data.For, []string{"component:default/web"}) {
		t.Errorf("%+v", s.Data)
	}
	if _, s := wd.state(t, "component:default/other"); !slices.Equal(s.Data.For, []string{"component:default/other", "component:default/web"}) {
		t.Errorf("%+v", s.Data)
	}
	if n := wd.read("payments-web"); n != 2 {
		t.Errorf("read %d times", n)
	}
}

// What was read still counts while the tool is away, for a day.
func TestAway(t *testing.T) {
	wd := newWorld(t, nil)
	wd.state(t, "component:default/web")
	wd.lock(func() { wd.fail = &Error{Status: 401} })
	v := wd.p.config.Load().servers["main"]
	v.again("payments-web")
	eventually(t, "a failure", func() bool {
		_, s := wd.state(t, "component:default/web")
		return Status(s.Err) == 401 && s.Data != nil
	})
	wd.lock(func() { wd.later = StaleAfter + time.Minute })
	if _, s := wd.state(t, "component:default/web"); s.Data != nil || s.Missing {
		t.Errorf("%+v", s)
	}
	wd.lock(func() { wd.fail = nil })
	eventually(t, "it is back", func() bool { _, s := wd.state(t, "component:default/web"); return s.Data != nil && s.Err == nil })
}

// Projects that no entity uses any more are read no more, and a change isn't
// read twice as often ever after.
func TestReadsNoMoreThanNeeded(t *testing.T) {
	wd := newWorld(t, nil)
	wd.state(t, "component:default/web")
	v := wd.p.config.Load().servers["main"]
	for range 5 {
		v.loop.Enqueue("payments-web")
	}
	time.Sleep(50 * time.Millisecond)
	if n := wd.read("payments-web"); n != 1 {
		t.Errorf("read %d times before it was due", n)
	}
	wd.lock(func() { wd.later = 2 * keepAsked })
	v.loop.Enqueue("payments-web")
	eventually(t, "it is forgotten", func() bool {
		v.mu.Lock()
		defer v.mu.Unlock()
		return v.projects["payments-web"] == nil
	})
}

// Whoever asked before a project was read is told once it is, and everybody
// when it changes.
func TestTold(t *testing.T) {
	wd := newWorld(t, func(o *Options[data]) {
		o.Also = func(*data) []string { return []string{"instance:default/web-prod"} }
	})
	f, _ := wd.p.Resolve(t.Context(), "component:default/web")
	wd.p.Tell("component:default/web", f.Target)
	wd.state(t, "component:default/web")
	told := func(ref string) bool {
		wd.mu.Lock()
		defer wd.mu.Unlock()
		return slices.Contains(wd.told, ref)
	}
	eventually(t, "who asked", func() bool { return told("component:default/web") })
	if told("instance:default/web-prod") {
		t.Error("told of no change")
	}
	wd.lock(func() { wd.n++ })
	wd.p.config.Load().servers["main"].again("payments-web")
	eventually(t, "the change", func() bool { return told("instance:default/web-prod") })
}

func TestWebhook(t *testing.T) {
	wd := newWorld(t, nil)
	wd.state(t, "component:default/web")
	os.WriteFile(filepath.Join(wd.dir, "hook"), []byte("new-secret\nold-secret\n"), 0o600)
	sign := func(key, body string) string {
		m := hmac.New(sha256.New, []byte(key))
		m.Write([]byte(body))
		return hex.EncodeToString(m.Sum(nil))
	}
	large := "payments-web " + strings.Repeat("x", 2<<20)
	for _, c := range []struct {
		name, server, header, value, body string
		want                              int
	}{
		{"signed", "main", "X-Sign", sign("new-secret", "payments-web"), "payments-web", 202},
		{"signed with its method", "main", "X-Sign", "sha256=" + sign("old-secret", "payments-web"), "payments-web", 202},
		{"signed for another body", "main", "X-Sign", sign("new-secret", "payments-web"), "payments-api", 401},
		{"with the secret", "main", "X-Token", "old-secret", "payments-web", 202},
		{"with the secret, and large", "main", "X-Token", "new-secret", large, 202},
		{"with another secret, and large", "main", "X-Token", "no-secret", large, 413},
		{"with another secret", "main", "X-Token", "no-secret", "payments-web", 401},
		{"with an empty one", "main", "X-Token", "", "payments-web", 401},
		{"of no interest", "main", "X-Token", "new-secret", "nothing", 202},
		{"without a project", "main", "X-Token", "new-secret", "NOT A PROJECT", 400},
		{"of an unknown server", "other", "X-Token", "new-secret", "payments-web", 401},
	} {
		r := httptest.NewRequest("POST", "/", strings.NewReader(c.body))
		r.SetPathValue("tool", c.server)
		r.Header.Set(c.header, c.value)
		w := httptest.NewRecorder()
		before := wd.read("payments-web")
		if wd.p.Webhook(w, r); w.Code != c.want {
			t.Errorf("%s: %d %s", c.name, w.Code, w.Body)
		}
		if c.want == 202 && c.body != "nothing" {
			eventually(t, c.name+" has it read", func() bool { return wd.read("payments-web") > before })
		}
	}
}

func TestServerConfig(t *testing.T) {
	good := `{"id": "a", "url": "https://tool.example.com/", "read": {"source": "token", "token": {"file": "a"}}}`
	check := func(raw string, several bool) (ServerConfig, error) {
		var c ServerConfig
		if err := json.Unmarshal([]byte(raw), &c); err != nil {
			t.Fatal(err)
		}
		return c, c.Check(tool, several)
	}
	if c, err := check(good, true); err != nil || c.Title != "Some-Tool (a)" || c.PublicURL != "https://tool.example.com" {
		t.Errorf("%+v %v", c, err)
	}
	for _, c := range []struct{ old, new, want string }{
		{`"a", "url"`, `"A", "url"`, "lowercase"},
		{`https://`, `ftp://`, "http or https"},
		{`tool.example.com`, `me:pass@tool.example.com`, "http or https"},
		{`"file": "a"`, `"file": "../a"`, "file name in secretsDir"},
		{`"read"`, `"webhookSecret": ".a", "read"`, "webhookSecret"},
		{`"read"`, `"title": "` + strings.Repeat("x", 65) + `", "read"`, "64 characters"},
	} {
		if _, err := check(strings.Replace(good, c.old, c.new, 1), false); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", c.new, err)
		}
	}
}

// A tool's answer to an error is for the plugin to read, and its address is
// in no error.
func TestClient(t *testing.T) {
	code := http.StatusOK
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Key") != "secret" {
			t.Error("no token")
		}
		w.Header().Set("Location", "/elsewhere")
		w.WriteHeader(code)
		w.Write([]byte(r.URL.RequestURI()))
	}))
	file := filepath.Join(t.TempDir(), "token")
	os.WriteFile(file, []byte("secret\n"), 0o600)
	c, err := NewClient(s.URL+"/", file, "")
	if err != nil {
		t.Fatal(err)
	}
	get := func() (string, error) {
		b, _, err := c.Get(t.Context(), "/p", map[string][]string{"a": {"b c"}}, func(h http.Header, token string) { h.Set("X-Key", token) })
		return string(b), err
	}
	if b, err := get(); err != nil || b != "/p?a=b+c" {
		t.Error(b, err)
	}
	for _, code = range []int{302, 401, 500} {
		if b, err := get(); Status(err) != code || b != "/p?a=b+c" {
			t.Error(code, b, err)
		}
	}
	s.Close()
	if _, err := get(); Status(err) != 0 || strings.Contains(err.Error(), "127.0.0.1:"+strings.Split(s.URL, ":")[2]+"/") {
		t.Error(err)
	}
	os.WriteFile(file, nil, 0o600)
	if _, err := get(); err == nil || Status(err) != -1 || !strings.Contains(err.Error(), "token is empty") {
		t.Error(err)
	}
	if Status(errors.New("x")) != -1 {
		t.Error("another error has a status")
	}
}
