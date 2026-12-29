package main

import (
	"os"
	"testing"

	"kigumi.sadman.xyz/kigumi/spec/plugintest"
)

// contracts checks every response the tests get against the plugin protocol,
// the contracts of catalog-entity-ui.v1 and picker.v1, entity-validator.v1 and the plugin's own API document.
var contracts = plugintest.New(testToken).Provides("catalog-entity-ui.v1", "picker.v1", "entity-validator.v1", "badge.v1", "fact-source.v1").
	API(defaultPrefix, openapiDoc, "/openapi.yml").Config("README.md")

func TestMain(m *testing.M) { os.Exit(contracts.Main(m)) }
