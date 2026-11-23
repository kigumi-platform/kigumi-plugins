package main

import (
	"net/http"
	"testing"

	openapiroute "kigumi.sadman.xyz/kigumi-plugins/sdk/go/route/openapi"
)

// TestRoutesNamed: every operation of the API document reaches core's
// metrics under its own name, so routing and document cannot drift apart.
func TestRoutesNamed(t *testing.T) {
	must := func(s *server, err error) *server {
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := must(newServer("notifications", testToken, t.TempDir(), "", "http://kigumi.test"))
	problems, err := openapiroute.Check(s, openapiDoc, "/api/m", http.Header{"Authorization": {"Bearer " + testToken}, "X-Forwarded-Prefix": {"/m"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range problems {
		t.Error(p)
	}
}
