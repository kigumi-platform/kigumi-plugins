// Package openapitest checks HTTP responses against an OpenAPI 3.1 document,
// so tests catch a handler and its documentation drifting apart: an
// undocumented path, method, status or content type, or a JSON body that does
// not match its schema.
package openapitest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"gopkg.in/yaml.v3"
)

const docURL = "openapi.json"

// Doc is a parsed OpenAPI document.
type Doc struct {
	doc map[string]any
	ops []Op

	mu      sync.Mutex
	c       *jsonschema.Compiler
	schemas map[string]*jsonschema.Schema
	hit     map[string]bool
}

// Op is one documented operation.
type Op struct {
	Method string // upper case
	Path   string // as documented, with {templates}
	re     *regexp.Regexp
}

var methods = []string{"get", "put", "post", "delete", "options", "head", "patch", "trace"}

// Parse reads a YAML or JSON OpenAPI document.
func Parse(data []byte) (*Doc, error) {
	var raw any
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return nil, err
	}
	// Through JSON so numbers and keys are what the schema library expects.
	js, err := json.Marshal(normalize(raw))
	if err != nil {
		return nil, err
	}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(js))
	if err != nil {
		return nil, err
	}
	doc, ok := inst.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("not an object")
	}
	c := jsonschema.NewCompiler()
	c.DefaultDraft(jsonschema.Draft2020)
	if err := c.AddResource(docURL, doc); err != nil {
		return nil, err
	}
	d := &Doc{doc: doc, c: c, schemas: map[string]*jsonschema.Schema{}}
	paths, _ := doc["paths"].(map[string]any)
	for p, item := range paths {
		item, _ := item.(map[string]any)
		for _, m := range methods {
			if _, ok := item[m]; ok {
				d.ops = append(d.ops, Op{Method: strings.ToUpper(m), Path: p, re: template(p)})
			}
		}
	}
	sort.Slice(d.ops, func(i, j int) bool {
		if d.ops[i].Path != d.ops[j].Path {
			return d.ops[i].Path < d.ops[j].Path
		}
		return d.ops[i].Method < d.ops[j].Method
	})
	return d, nil
}

// MustParse is Parse for documents embedded in the binary.
func MustParse(data []byte) *Doc {
	d, err := Parse(data)
	if err != nil {
		panic(err)
	}
	return d
}

// Ops lists the documented operations, sorted by path then method.
func (d *Doc) Ops() []Op { return d.ops }

// Find returns the operation that serves method and path. HEAD falls back to
// GET, as Go's servers answer it.
func (d *Doc) Find(method, path string) (Op, bool) {
	for _, m := range []string{method, http.MethodGet} {
		for _, op := range d.ops {
			if op.Method == m && op.re.MatchString(path) {
				return op, true
			}
		}
		if method != http.MethodHead {
			break
		}
	}
	return Op{}, false
}

// Covers reports whether some operation's path matches path, whatever the
// method.
func (d *Doc) Covers(path string) bool {
	for _, op := range d.ops {
		if op.re.MatchString(path) {
			return true
		}
	}
	return false
}

// CheckResponse returns an error unless the response is documented: the
// operation, its status (exact, NXX or default), its content type and, for
// JSON, its body against the schema.
func (d *Doc) CheckResponse(method, path string, status int, contentType string, body []byte) error {
	op, ok := d.Find(method, path)
	if !ok {
		return fmt.Errorf("%s %s: no documented operation", method, path)
	}
	ptr := "/paths/" + escape(op.Path) + "/" + strings.ToLower(op.Method) + "/responses"
	responses, _ := d.at(ptr).(map[string]any)
	code := strconv.Itoa(status)
	key := ""
	for _, k := range []string{code, code[:1] + "XX", code[:1] + "xx", "default"} {
		if _, ok := responses[k]; ok {
			key = k
			break
		}
	}
	if key == "" {
		return fmt.Errorf("%s %s (%s %s): status %d not documented", method, path, op.Method, op.Path, status)
	}
	ptr += "/" + escape(key)
	resp, ptr := d.deref(ptr)
	content, _ := resp["content"].(map[string]any)
	if len(content) == 0 || method == http.MethodHead || status == http.StatusNotModified {
		return nil
	}
	if _, any := content["*/*"]; any && contentType == "" {
		return nil
	}
	mt, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return fmt.Errorf("%s %s: status %d: content type %q: %v", method, path, status, contentType, err)
	}
	media := ""
	for _, k := range []string{mt, strings.SplitN(mt, "/", 2)[0] + "/*", "*/*"} {
		if _, ok := content[k]; ok {
			media = k
			break
		}
	}
	if media == "" {
		return fmt.Errorf("%s %s: status %d: content type %s not documented", method, path, status, mt)
	}
	if mt != "application/json" && !strings.HasSuffix(mt, "+json") {
		return nil
	}
	ptr += "/content/" + escape(media) + "/schema"
	if d.at(ptr) == nil {
		return nil
	}
	sch, err := d.schema(ptr)
	if err != nil {
		return fmt.Errorf("%s %s: schema %s: %v", method, path, ptr, err)
	}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("%s %s: status %d: body is not JSON: %v", method, path, status, err)
	}
	if err := sch.Validate(inst); err != nil {
		return fmt.Errorf("%s %s: status %d: body does not match %s: %v", method, path, status, ptr, err)
	}
	return nil
}

// CompileAll compiles every response schema, so a broken schema or $ref
// fails even where no test reaches it.
func (d *Doc) CompileAll() error {
	for _, op := range d.ops {
		ptr := "/paths/" + escape(op.Path) + "/" + strings.ToLower(op.Method) + "/responses"
		responses, _ := d.at(ptr).(map[string]any)
		for code := range responses {
			resp, rptr := d.deref(ptr + "/" + escape(code))
			if resp == nil {
				return fmt.Errorf("%s %s: response %s: unresolved $ref", op.Method, op.Path, code)
			}
			content, _ := resp["content"].(map[string]any)
			for media := range content {
				sptr := rptr + "/content/" + escape(media) + "/schema"
				if d.at(sptr) == nil {
					continue
				}
				if _, err := d.schema(sptr); err != nil {
					return fmt.Errorf("%s %s: response %s %s: %v", op.Method, op.Path, code, media, err)
				}
			}
		}
	}
	return nil
}

// deref follows a response object's $ref to components.
func (d *Doc) deref(ptr string) (map[string]any, string) {
	for range 8 {
		obj, _ := d.at(ptr).(map[string]any)
		ref, ok := obj["$ref"].(string)
		if !ok || !strings.HasPrefix(ref, "#") {
			return obj, ptr
		}
		ptr = strings.TrimPrefix(ref, "#")
	}
	return nil, ptr
}

func (d *Doc) schema(ptr string) (*jsonschema.Schema, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if s, ok := d.schemas[ptr]; ok {
		return s, nil
	}
	s, err := d.c.Compile(docURL + "#" + fragment(ptr))
	if err != nil {
		return nil, err
	}
	d.schemas[ptr] = s
	return s, nil
}

// at returns the value at a JSON pointer, or nil.
func (d *Doc) at(ptr string) any {
	var v any = d.doc
	for tok := range strings.SplitSeq(strings.TrimPrefix(ptr, "/"), "/") {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[strings.ReplaceAll(strings.ReplaceAll(tok, "~1", "/"), "~0", "~")]
	}
	return v
}

func escape(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "~", "~0"), "/", "~1")
}

// fragment percent-encodes what a URI fragment cannot hold as is.
func fragment(ptr string) string {
	var b strings.Builder
	for _, c := range []byte(ptr) {
		if c <= ' ' || c >= 0x7f || strings.IndexByte(`"%<>\^`+"`"+`{|}`, c) >= 0 {
			fmt.Fprintf(&b, "%%%02X", c)
		} else {
			b.WriteByte(c)
		}
	}
	return b.String()
}

var param = regexp.MustCompile(`\{[^/}]+\}`)

func template(p string) *regexp.Regexp {
	parts := param.Split(p, -1)
	for i := range parts {
		parts[i] = regexp.QuoteMeta(parts[i])
	}
	return regexp.MustCompile("^" + strings.Join(parts, "[^/]+") + "$")
}

// normalize turns YAML's non-string map keys (status codes) into strings.
func normalize(v any) any {
	switch v := v.(type) {
	case map[string]any:
		for k, x := range v {
			v[k] = normalize(x)
		}
		return v
	case map[any]any:
		out := make(map[string]any, len(v))
		for k, x := range v {
			out[fmt.Sprint(k)] = normalize(x)
		}
		return out
	case []any:
		for i, x := range v {
			v[i] = normalize(x)
		}
		return v
	}
	return v
}
