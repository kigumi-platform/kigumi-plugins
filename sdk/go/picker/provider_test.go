package picker_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi/spec"
	"kigumi.sadman.xyz/kigumi/spec/openapitest"
)

// The example provider, which guides/writing-pickers.md shows, answers as the
// contract has it: every answer, the errors too, is checked against it.
func TestExampleProviderFitsTheContract(t *testing.T) {
	b, err := spec.FS.ReadFile("capabilities/picker.v1/openapi.yml")
	if err != nil {
		t.Fatal(err)
	}
	doc := openapitest.MustParse(b)
	h := regionsProvider()
	const base = "/_kigumi/cap/picker.v1/pickers"
	for _, c := range []struct {
		path   string
		status int
		user   bool
	}{
		{base, 200, true},
		{base + "/regions", 200, true},
		{base + "/regions?q=eu&limit=1", 200, true},
		{base + "/regions?q=e&limit=2&cursor=2&cloud=aws,gcp", 200, true},
		{base + "/regions?q=nothing-is-called-this", 200, true},
		{base + "/regions?limit=0", 400, true},
		{base + "/regions?region=eu", 400, true},
		{base + "/regions", 401, false},
		{base + "/zones", 404, true},
		{base + "/regions/values?value=aws/eu-west-1&value=aws/mars-1", 200, true},
		{base + "/regions/values", 400, true},
		{base + "/regions/values?value=aws/eu-west-1", 401, false},
		{base + "/zones/values?value=x", 404, true},
	} {
		req := httptest.NewRequest("GET", c.path, nil)
		if c.user {
			req.Header.Set("X-Kigumi-Identity", "token")
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		body, _ := io.ReadAll(rec.Body)
		if rec.Code != c.status {
			t.Errorf("%s: %d, want %d: %s", c.path, rec.Code, c.status, body)
		}
		path, _, _ := strings.Cut(c.path, "?")
		if err := doc.CheckResponse(http.MethodGet, path, rec.Code, rec.Header().Get("Content-Type"), body); err != nil {
			t.Errorf("%s: %v", c.path, err)
		}
	}
}
