package main

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi/spec/plugintest"
)

// contracts checks every response the tests get against the plugin protocol,
// the contracts of catalog-entity-ui.v1 and picker.v1, entity-validator.v1 and the plugin's own API document.
var contracts = plugintest.New(testToken).Provides("catalog-entity-ui.v1", "picker.v1", "entity-validator.v1").
	API(defaultPrefix, openapiDoc, "/openapi.yml").Config("README.md")

func TestMain(m *testing.M) { os.Exit(contracts.Main(m)) }

// TestRoutesNamed: every route the API names for core's metrics is a path
// and method of its API document.
func TestRoutesNamed(t *testing.T) {
	src, err := os.ReadFile("api.go")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(openapiDoc)
	named := regexp.MustCompile(`route\.Set\(w, "([A-Z]+) (/[^"]*)"\)`).FindAllStringSubmatch(string(src), -1)
	if len(named) < 5 {
		t.Fatalf("found %d named routes", len(named))
	}
	for _, m := range named {
		at := strings.Index(doc, "\n  "+m[2]+":\n")
		if at < 0 {
			t.Errorf("%s %s: no such path in openapi.yml", m[1], m[2])
			continue
		}
		block := doc[at+1:]
		if end := regexp.MustCompile(`\n  /`).FindStringIndex(block[1:]); end != nil {
			block = block[:end[0]+1]
		}
		if !strings.Contains(block, "\n    "+strings.ToLower(m[1])+":") {
			t.Errorf("%s %s: openapi.yml has no %s there", m[1], m[2], m[1])
		}
	}
}
