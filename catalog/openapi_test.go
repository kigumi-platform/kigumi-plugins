package main

import (
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/facts"
	"kigumi.sadman.xyz/kigumi/spec/plugintest"
)

// contracts checks every response the tests get against the plugin protocol, the contracts of catalog.v1 and picker.v1, and the plugin's own API document.
var contracts = plugintest.New(testToken).Provides("catalog.v1", "picker.v1", statusCapability, facts.Capability).API(fallbackPrefix, openapiDoc, "/openapi.yml").Config("README.md")
