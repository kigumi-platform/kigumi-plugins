package main

import (
	"kigumi.sadman.xyz/kigumi/spec/plugintest"
)

// contracts checks every response the tests get against the plugin
// protocol, the contracts of registry.v1, software-source.v1 and catalog-entity-ui.v1 and the
// plugin's own API document.
var contracts = plugintest.New(testToken).Provides("registry.v1", "software-source.v1", "catalog-entity-ui.v1").
	API(defaultPrefix, openapiDoc, "/openapi.yml").Config("README.md")
