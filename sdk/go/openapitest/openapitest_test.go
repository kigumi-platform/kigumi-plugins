package openapitest

import (
	"strings"
	"testing"
)

const doc = `openapi: 3.1.0
info: {title: t, version: "1"}
paths:
  /things/{name}:
    get:
      responses:
        200:
          description: ok
          content:
            application/json:
              schema: {$ref: "#/components/schemas/Thing"}
        4XX: {$ref: "#/components/responses/Error"}
  /files/{file}:
    get:
      responses:
        "200":
          description: a file
          content:
            text/css: {}
components:
  schemas:
    Thing:
      type: object
      required: [name]
      properties: {name: {type: string}}
  responses:
    Error:
      description: error
      content:
        application/json:
          schema:
            type: object
            required: [error]
`

func TestCheckResponse(t *testing.T) {
	d := MustParse([]byte(doc))
	for _, c := range []struct {
		method, path string
		status       int
		ct, body     string
		err          string
	}{
		{"GET", "/things/a", 200, "application/json", `{"name":"a"}`, ""},
		{"HEAD", "/things/a", 200, "application/json", ``, ""},
		{"GET", "/things/a", 200, "application/json; charset=utf-8", `{"name":1}`, "does not match"},
		{"GET", "/things/a", 404, "application/json", `{"error":{}}`, ""},
		{"GET", "/things/a", 404, "application/json", `{}`, "does not match"},
		{"GET", "/things/a", 503, "application/json", `{}`, "status 503 not documented"},
		{"GET", "/things/a", 200, "text/html", `x`, "content type text/html not documented"},
		{"POST", "/things/a", 200, "application/json", `{}`, "no documented operation"},
		{"GET", "/things/a/b", 200, "application/json", `{}`, "no documented operation"},
		{"GET", "/files/kit.css", 200, "text/css", `body{}`, ""},
	} {
		err := d.CheckResponse(c.method, c.path, c.status, c.ct, []byte(c.body))
		if c.err == "" && err != nil || c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err)) {
			t.Errorf("%s %s %d: %v, want %q", c.method, c.path, c.status, err, c.err)
		}
	}
	if !d.Covers("/files/x") || d.Covers("/nope") {
		t.Error("Covers")
	}
}
