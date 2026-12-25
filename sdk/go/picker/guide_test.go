package picker_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/internal/guide"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/picker"
	"kigumi.sadman.xyz/kigumi/spec"
	"kigumi.sadman.xyz/kigumi/spec/openapitest"
)

const (
	guides = "../../../guides"
	dir    = "sdk/go/picker"
	base   = "/_kigumi/cap/picker.v1/pickers"
)

func contractDoc(t *testing.T, file string) *openapitest.Doc {
	t.Helper()
	b, err := spec.FS.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return openapitest.MustParse(b)
}

func guideBlocks(t *testing.T) []guide.Block {
	t.Helper()
	blocks, err := guide.ReadAll(guides)
	if err != nil {
		t.Fatal(err)
	}
	return blocks
}

// Every yaml, json, html, js and go block of the pickers guide is read by
// the tests of the directory its marker names, so an example cannot be
// added without one that runs it.
func TestGuideBlocksAreAllMarked(t *testing.T) {
	blocks := guideBlocks(t)
	for _, u := range guide.Unmarked(blocks) {
		t.Errorf("%s has no <!-- test: <directory> --> marker before it", u)
	}
	known := []string{dir, "sdk/go/workflowfields", "ui-shell"}
	for _, b := range blocks {
		if b.Dir != "" && !slices.Contains(known, b.Dir) {
			t.Errorf("%s:%d: no tests in %s read the guide", b.File, b.Line, b.Dir)
		}
	}
	if len(blocks) < 10 {
		t.Errorf("%d blocks: the guide's examples are not being found", len(blocks))
	}
}

// The guide gives the texts of a row a permission check disables, as the
// package has them, so the guide and the pickers never say two things.
func TestGuideDisabledTexts(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(guides, "pickers.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{picker.NotPermitted, picker.PermissionsUnavailable} {
		if !strings.Contains(string(b), `"`+text+`"`) {
			t.Errorf("the guide does not give %q", text)
		}
	}
}

// What the guide shows as example_test.go is that file, whole.
func TestGuideGoExampleIsTheFile(t *testing.T) {
	src, err := os.ReadFile("example_test.go")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, b := range guide.For(guideBlocks(t), dir) {
		if b.Lang == "go" {
			n++
			if b.Arg != "example_test.go" || b.Text != string(src) {
				t.Errorf("%s:%d: the go block is not example_test.go: change the guide with the file", b.File, b.Line)
			}
		}
	}
	if n != 1 {
		t.Errorf("%d go blocks, want the one", n)
	}
}

// The answers the guide shows are ones the contract has, and the guide's
// other examples have the shape the rest of it says.
func TestGuideExamples(t *testing.T) {
	doc := contractDoc(t, "capabilities/picker.v1/openapi.yml")
	plugin := contractDoc(t, "plugin/openapi.yml")
	var listing struct {
		Items []struct{ ID string }
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", base, nil)
	regionsProvider().ServeHTTP(rec, req)
	if err := json.Unmarshal(rec.Body.Bytes(), &listing); err != nil || len(listing.Items) != 1 {
		t.Fatalf("%v %s", err, rec.Body)
	}
	pickerID := listing.Items[0].ID
	seen := map[string]bool{}
	var manifestName string
	var config []byte
	for _, b := range guide.For(guideBlocks(t), dir) {
		seen[b.Arg] = true
		switch b.Arg {
		case "suggest", "notice", "lookup", "error":
			// The path is the operation's, as the contract writes it.
			path, status := base+"/{id}", 200
			switch b.Arg {
			case "notice":
				path = base + "/{id}"
			case "lookup":
				path += "/values"
			case "error":
				status = 400
			}
			if err := doc.CheckResponse("GET", path, status, "application/json", []byte(b.Text)); err != nil {
				t.Errorf("%s:%d: the %s example: %v", b.File, b.Line, b.Arg, err)
			}
		case "manifest":
			var m map[string]any
			if err := yaml.Unmarshal([]byte(b.Text), &m); err != nil {
				t.Fatal(err)
			}
			js, _ := json.Marshal(m)
			if err := plugin.CheckResponse("GET", "/_kigumi/manifest", 200, "application/json", js); err != nil {
				t.Errorf("%s:%d: the manifest: %v", b.File, b.Line, err)
			}
			if p, _ := m["provides"].([]any); len(p) != 1 || p[0] != picker.Capability {
				t.Errorf("the manifest provides %v, not %s", m["provides"], picker.Capability)
			}
			manifestName, _ = m["name"].(string)
		case "config":
			config = []byte(b.Text)
		case "node", "example_test.go":
		default:
			t.Errorf("%s:%d: no test knows what %q is", b.File, b.Line, b.Arg)
		}
	}
	for _, want := range []string{"suggest", "notice", "lookup", "error", "manifest", "config", "node", "example_test.go"} {
		if !seen[want] {
			t.Errorf("the guide has no %s example", want)
		}
	}

	// The named pickers are the shape kigumi.yml takes, and the one the guide
	// adds is the provider the guide wrote.
	var cfg struct {
		Pickers map[string]struct {
			Source string
			Params map[string]any
		}
	}
	if err := yaml.Unmarshal(config, &cfg); err != nil {
		t.Fatal(err)
	}
	nameRE := regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	sourceRE := regexp.MustCompile(`^[a-z0-9][a-z0-9-]*/[a-z0-9][a-z0-9-]{0,62}$`)
	if len(cfg.Pickers) != 2 {
		t.Errorf("%d named pickers", len(cfg.Pickers))
	}
	for name, p := range cfg.Pickers {
		if !nameRE.MatchString(name) || !sourceRE.MatchString(p.Source) {
			t.Errorf("picker %q, source %q", name, p.Source)
		}
		for k, v := range p.Params {
			vs, ok := v.([]any)
			if !ok {
				vs = []any{v}
			}
			for _, x := range vs {
				if s, ok := x.(string); !ok || strings.Contains(s, ",") {
					t.Errorf("%s.params.%s: %v is not a string without a comma", name, k, x)
				}
			}
		}
	}
	if got := cfg.Pickers["region"].Source; got != manifestName+"/"+pickerID {
		t.Errorf("the region picker's source is %q, the example provider's is %s/%s", got, manifestName, pickerID)
	}
	if cfg.Pickers["user"].Source != "catalog/entity" {
		t.Errorf("the user picker's source is %q", cfg.Pickers["user"].Source)
	}
}

// The Node provider of the guide runs, and its answers are the contract's.
func TestGuideNodeProvider(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	var code string
	for _, b := range guide.For(guideBlocks(t), dir) {
		if b.Arg == "node" {
			code = b.Text
		}
	}
	if code == "" {
		t.Fatal("the guide has no node example")
	}
	file := filepath.Join(t.TempDir(), "regions.js")
	if err := os.WriteFile(file, []byte(code), 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	cmd := exec.Command(node, file)
	cmd.Env = append(os.Environ(), fmt.Sprintf("PORT=%d", port))
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	root := fmt.Sprintf("http://127.0.0.1:%d", port)

	get := func(path string, user bool) (int, string, []byte) {
		req, _ := http.NewRequest("GET", root+path, nil)
		if user {
			req.Header.Set(identityHeader, "token")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0, "", nil
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header.Get("Content-Type"), b
	}
	for i := 0; ; i++ {
		if code, _, _ := get(base, true); code == 200 {
			break
		}
		if i == 100 {
			t.Fatal("the provider never answered")
		}
		time.Sleep(50 * time.Millisecond)
	}

	doc := contractDoc(t, "capabilities/picker.v1/openapi.yml")
	for _, c := range []struct {
		path   string
		status int
		user   bool
		first  string // the value of the first item
	}{
		{base, 200, true, ""},
		{base + "/regions", 200, true, "aws/eu-west-1"},
		{base + "/regions?q=e&limit=3", 200, true, "aws/eu-west-1"},
		{base + "/regions?q=us", 200, true, "aws/us-east-1"},
		{base + "/regions?q=sou", 200, true, "gcp/us-east1"},
		{base + "/regions?q=nothing-is-called-this", 200, true, ""},
		{base + "/regions?limit=51", 400, true, ""},
		{base + "/regions?region=eu", 400, true, ""},
		{base + "/regions", 401, false, ""},
		{base + "/zones", 404, true, ""},
		{base + "/regions/values?value=gcp/us-east1&value=aws/mars-1", 200, true, "gcp/us-east1"},
		{base + "/regions/values", 400, true, ""},
		{base + "/regions/values?value=aws/eu-west-1", 401, false, ""},
		{base + "/zones/values?value=x", 404, true, ""},
	} {
		status, ct, body := get(c.path, c.user)
		if status != c.status {
			t.Errorf("%s: %d, want %d: %s", c.path, status, c.status, body)
			continue
		}
		path, _, _ := strings.Cut(c.path, "?")
		if err := doc.CheckResponse("GET", path, status, ct, body); err != nil {
			t.Errorf("%s: %v", c.path, err)
		}
		var out struct{ Items []struct{ Value string } }
		json.Unmarshal(body, &out)
		if c.first != "" && (len(out.Items) == 0 || out.Items[0].Value != c.first) {
			t.Errorf("%s: first item of %s, want %s", c.path, body, c.first)
		}
	}
	// Words that start with what was typed come before the others.
	_, _, body := get(base+"/regions?q=e&limit=5", true)
	var out struct{ Items []struct{ Value string } }
	json.Unmarshal(body, &out)
	var got []string
	for _, it := range out.Items {
		got = append(got, it.Value)
	}
	if want := []string{"aws/eu-west-1", "aws/eu-central-1", "gcp/europe-west1", "aws/us-east-1", "gcp/us-east1"}; !slices.Equal(got, want) {
		t.Errorf("q=e: %v, want %v", got, want)
	}
}

const identityHeader = "X-Kigumi-Identity"
